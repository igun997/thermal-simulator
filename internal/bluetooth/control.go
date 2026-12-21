package bluetooth

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	objectManager   = "org.freedesktop.DBus.ObjectManager"
	propertiesIface = "org.freedesktop.DBus.Properties"
	adapterIface    = "org.bluez.Adapter1"
	deviceIface     = "org.bluez.Device1"
	agentManager    = "org.bluez.AgentManager1"
	agentIface      = "org.bluez.Agent1"
	agentPath       = dbus.ObjectPath("/com/thermalsim/bluetooth/agent")
	scanDuration    = 20 * time.Second
	pairTimeout     = 40 * time.Second
	maxAliasLen     = 64
)

var errRejected = dbus.NewError("org.bluez.Error.Rejected", nil)

// Adapter is the local Bluetooth controller as BlueZ reports it.
type Adapter struct {
	Address      string `json:"address"`
	Alias        string `json:"alias"`
	Powered      bool   `json:"powered"`
	Discoverable bool   `json:"discoverable"`
	Pairable     bool   `json:"pairable"`
	Discovering  bool   `json:"discovering"`
	Class        uint32 `json:"class"`
	// PrinterClass is true when the class of device says "imaging / printer",
	// which is what many Android printing apps filter their device list on.
	PrinterClass bool `json:"printerClass"`
}

// Device is a remote device BlueZ knows about.
type Device struct {
	Address   string `json:"address"`
	Name      string `json:"name"`
	Paired    bool   `json:"paired"`
	Bonded    bool   `json:"bonded"`
	Trusted   bool   `json:"trusted"`
	Connected bool   `json:"connected"`
	// Status is "pairing" while a pairing started from here is running, or the
	// error of the last attempt. Empty otherwise.
	Status string `json:"status,omitempty"`
}

// State is a snapshot for the dashboard.
type State struct {
	Adapter    Adapter  `json:"adapter"`
	Devices    []Device `json:"devices"`
	AutoAccept bool     `json:"autoAccept"`
}

// Controller reads and changes adapter and device state through BlueZ.
type Controller struct {
	bus *dbus.Conn

	mu      sync.Mutex
	agent   bool
	status  map[string]string
	scan    *time.Timer
	closing bool
}

// NewController connects to the system bus. It changes nothing until asked.
func NewController() (*Controller, error) {
	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("bluetooth: connect to system bus: %w", err)
	}
	c := &Controller{bus: bus, status: map[string]string{}}
	if _, _, err := c.snapshot(); err != nil {
		bus.Close()
		return nil, err
	}
	return c, nil
}

type managed = map[dbus.ObjectPath]map[string]map[string]dbus.Variant

func (c *Controller) objects() (managed, error) {
	var objs managed
	err := c.bus.Object(bluezService, "/").Call(objectManager+".GetManagedObjects", 0).Store(&objs)
	if err != nil {
		return nil, fmt.Errorf("bluetooth: list BlueZ objects: %w", err)
	}
	return objs, nil
}

func prop[T any](props map[string]dbus.Variant, name string) (v T) {
	if raw, ok := props[name]; ok {
		v, _ = raw.Value().(T)
	}
	return v
}

// isPrinterClass reports whether a class of device is major "imaging" with the
// printer minor bit set.
func isPrinterClass(class uint32) bool {
	return (class>>8)&0x1f == 6 && class&0x80 != 0
}

// visible keeps devices that matter: anything bonded or in use, and discovered
// devices that announce a real name. Unnamed LE advertisers are noise.
func visible(d Device, hasName bool) bool {
	return d.Paired || d.Bonded || d.Trusted || d.Connected || d.Status != "" || hasName
}

func (c *Controller) snapshot() (dbus.ObjectPath, State, error) {
	objs, err := c.objects()
	if err != nil {
		return "", State{}, err
	}
	var st State
	var adapterPath dbus.ObjectPath
	for path, ifaces := range objs {
		if props, ok := ifaces[adapterIface]; ok && (adapterPath == "" || path < adapterPath) {
			adapterPath = path
			class := prop[uint32](props, "Class")
			st.Adapter = Adapter{
				Address:      prop[string](props, "Address"),
				Alias:        prop[string](props, "Alias"),
				Powered:      prop[bool](props, "Powered"),
				Discoverable: prop[bool](props, "Discoverable"),
				Pairable:     prop[bool](props, "Pairable"),
				Discovering:  prop[bool](props, "Discovering"),
				Class:        class,
				PrinterClass: isPrinterClass(class),
			}
		}
	}
	if adapterPath == "" {
		return "", State{}, errors.New("bluetooth: no adapter found (is bluetoothd running?)")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st.AutoAccept = c.agent
	st.Devices = []Device{}
	for path, ifaces := range objs {
		props, ok := ifaces[deviceIface]
		if !ok || !strings.HasPrefix(string(path), string(adapterPath)+"/") {
			continue
		}
		addr := prop[string](props, "Address")
		d := Device{
			Address:   addr,
			Name:      prop[string](props, "Alias"),
			Paired:    prop[bool](props, "Paired"),
			Bonded:    prop[bool](props, "Bonded"),
			Trusted:   prop[bool](props, "Trusted"),
			Connected: prop[bool](props, "Connected"),
			Status:    c.status[addr],
		}
		_, named := props["Name"]
		if visible(d, named) {
			st.Devices = append(st.Devices, d)
		}
	}
	sort.Slice(st.Devices, func(i, j int) bool {
		a, b := st.Devices[i], st.Devices[j]
		if a.Connected != b.Connected {
			return a.Connected
		}
		if a.Paired != b.Paired {
			return a.Paired
		}
		return a.Address < b.Address
	})
	return adapterPath, st, nil
}

// State returns the adapter, the visible devices and the auto-accept flag.
func (c *Controller) State() (State, error) {
	_, st, err := c.snapshot()
	return st, err
}

func (c *Controller) setProp(path dbus.ObjectPath, iface, name string, value any) error {
	err := c.bus.Object(bluezService, path).
		Call(propertiesIface+".Set", 0, iface, name, dbus.MakeVariant(value)).Store()
	if err != nil {
		return fmt.Errorf("bluetooth: set %s: %w", name, err)
	}
	return nil
}

// SetDiscoverable makes the adapter visible to other devices indefinitely, or
// hides it.
func (c *Controller) SetDiscoverable(on bool) error {
	path, _, err := c.snapshot()
	if err != nil {
		return err
	}
	if on {
		if err := c.setProp(path, adapterIface, "DiscoverableTimeout", uint32(0)); err != nil {
			return err
		}
	}
	return c.setProp(path, adapterIface, "Discoverable", on)
}

// SetPairable allows or refuses new pairings.
func (c *Controller) SetPairable(on bool) error {
	path, _, err := c.snapshot()
	if err != nil {
		return err
	}
	return c.setProp(path, adapterIface, "Pairable", on)
}

// SetAlias renames the adapter as other devices see it.
func (c *Controller) SetAlias(alias string) error {
	alias = strings.TrimSpace(alias)
	if alias == "" || len(alias) > maxAliasLen || strings.ContainsFunc(alias, func(r rune) bool { return r < 32 || r == 127 }) {
		return fmt.Errorf("bluetooth: name must be 1-%d printable characters", maxAliasLen)
	}
	path, _, err := c.snapshot()
	if err != nil {
		return err
	}
	return c.setProp(path, adapterIface, "Alias", alias)
}

var macPattern = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}$`)

// devicePath builds the BlueZ object path for a MAC. The strict pattern keeps
// anything but six hex pairs out of a D-Bus object path.
func devicePath(adapter dbus.ObjectPath, address string) (dbus.ObjectPath, error) {
	if !macPattern.MatchString(address) {
		return "", fmt.Errorf("bluetooth: %q is not a Bluetooth address", address)
	}
	return dbus.ObjectPath(string(adapter) + "/dev_" + strings.ToUpper(strings.ReplaceAll(address, ":", "_"))), nil
}

// DeviceAction runs one of: trust, untrust, disconnect, remove, pair.
// Pair returns at once; its outcome shows in State as Paired or Status.
func (c *Controller) DeviceAction(address, action string) error {
	adapter, _, err := c.snapshot()
	if err != nil {
		return err
	}
	path, err := devicePath(adapter, address)
	if err != nil {
		return err
	}
	obj := c.bus.Object(bluezService, path)
	switch action {
	case "trust", "untrust":
		return c.setProp(path, deviceIface, "Trusted", action == "trust")
	case "disconnect":
		return obj.Call(deviceIface+".Disconnect", 0).Store()
	case "remove":
		c.mu.Lock()
		delete(c.status, strings.ToUpper(address))
		c.mu.Unlock()
		return c.bus.Object(bluezService, adapter).Call(adapterIface+".RemoveDevice", 0, path).Store()
	case "pair":
		return c.pair(strings.ToUpper(address), path)
	}
	return fmt.Errorf("bluetooth: unknown action %q", action)
}

func (c *Controller) pair(address string, path dbus.ObjectPath) error {
	c.mu.Lock()
	if c.status[address] == "pairing" {
		c.mu.Unlock()
		return errors.New("bluetooth: pairing already in progress")
	}
	c.status[address] = "pairing"
	c.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pairTimeout)
		defer cancel()
		err := c.bus.Object(bluezService, path).CallWithContext(ctx, deviceIface+".Pair", 0).Store()
		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			c.status[address] = "pairing failed: " + err.Error()
			return
		}
		delete(c.status, address)
		go c.setTrusted(path)
	}()
	return nil
}

func (c *Controller) setTrusted(path dbus.ObjectPath) {
	if err := c.setProp(path, deviceIface, "Trusted", true); err != nil {
		log.Print(err)
	}
}

// Scan looks for nearby devices for a short, fixed time.
func (c *Controller) Scan() error {
	adapter, _, err := c.snapshot()
	if err != nil {
		return err
	}
	obj := c.bus.Object(bluezService, adapter)
	if err := obj.Call(adapterIface+".StartDiscovery", 0).Store(); err != nil {
		var dbusErr dbus.Error
		if errors.As(err, &dbusErr) && dbusErr.Name == "org.bluez.Error.InProgress" {
			return nil
		}
		return fmt.Errorf("bluetooth: scan: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.scan != nil {
		c.scan.Stop()
	}
	c.scan = time.AfterFunc(scanDuration, func() {
		c.mu.Lock()
		closing := c.closing
		c.mu.Unlock()
		if !closing {
			obj.Call(adapterIface+".StopDiscovery", 0).Store()
		}
	})
	return nil
}

// SetAutoAccept registers or removes an agent that accepts pairing requests
// and SPP connections without a prompt. It never authorizes other services
// (file transfer, phonebook, audio).
func (c *Controller) SetAutoAccept(on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	mgr := c.bus.Object(bluezService, "/org/bluez")
	if on == c.agent {
		return nil
	}
	if on {
		if err := c.bus.Export(agent{}, agentPath, agentIface); err != nil {
			return fmt.Errorf("bluetooth: export agent: %w", err)
		}
		if err := mgr.Call(agentManager+".RegisterAgent", 0, agentPath, "DisplayYesNo").Store(); err != nil {
			c.bus.Export(nil, agentPath, agentIface)
			return fmt.Errorf("bluetooth: register agent: %w", err)
		}
		if err := mgr.Call(agentManager+".RequestDefaultAgent", 0, agentPath).Store(); err != nil {
			mgr.Call(agentManager+".UnregisterAgent", 0, agentPath).Store()
			c.bus.Export(nil, agentPath, agentIface)
			return fmt.Errorf("bluetooth: become default agent: %w", err)
		}
		c.agent = true
		return nil
	}
	err := mgr.Call(agentManager+".UnregisterAgent", 0, agentPath).Store()
	c.bus.Export(nil, agentPath, agentIface)
	c.agent = false
	return err
}

// Close removes the agent, stops scanning and drops the bus connection.
func (c *Controller) Close() error {
	c.mu.Lock()
	c.closing = true
	if c.scan != nil {
		c.scan.Stop()
	}
	c.mu.Unlock()
	err := c.SetAutoAccept(false)
	return errors.Join(err, c.bus.Close())
}

// agent implements org.bluez.Agent1 with auto-accept policy.
type agent struct{}

func (agent) Release() *dbus.Error { return nil }
func (agent) Cancel() *dbus.Error  { return nil }
func (agent) RequestPinCode(device dbus.ObjectPath) (string, *dbus.Error) {
	log.Printf("Bluetooth pairing %s: PIN 0000", device)
	return "0000", nil
}
func (agent) DisplayPinCode(dbus.ObjectPath, string) *dbus.Error { return nil }
func (agent) RequestPasskey(device dbus.ObjectPath) (uint32, *dbus.Error) {
	log.Printf("Bluetooth pairing %s: passkey 0", device)
	return 0, nil
}
func (agent) DisplayPasskey(dbus.ObjectPath, uint32, uint16) *dbus.Error { return nil }
func (agent) RequestConfirmation(device dbus.ObjectPath, passkey uint32) *dbus.Error {
	log.Printf("Bluetooth pairing %s: accepted passkey %06d", device, passkey)
	return nil
}
func (agent) RequestAuthorization(device dbus.ObjectPath) *dbus.Error {
	log.Printf("Bluetooth pairing %s: accepted", device)
	return nil
}
func (agent) AuthorizeService(device dbus.ObjectPath, uuid string) *dbus.Error {
	if strings.EqualFold(uuid, sppUUID) {
		log.Printf("Bluetooth %s: authorized serial port", device)
		return nil
	}
	log.Printf("Bluetooth %s: refused service %s", device, uuid)
	return errRejected
}
