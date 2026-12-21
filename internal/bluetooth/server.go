package bluetooth

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/godbus/dbus/v5"
)

const (
	sppUUID             = "00001101-0000-1000-8000-00805f9b34fb"
	bluezService        = "org.bluez"
	profileManagerPath  = dbus.ObjectPath("/org/bluez")
	profileManagerIface = "org.bluez.ProfileManager1"
	profileIface        = "org.bluez.Profile1"
	profilePathPrefix   = "/com/thermalsim/bluetooth/spp"
)

var profileSeq atomic.Uint64

// Listen registers an SPP server profile on RFCOMM channel with BlueZ and
// returns once BlueZ has accepted the registration.
//
// The profile requires an authenticated (paired and encrypted) link. For each
// connected device, accept runs in its own goroutine with the device's MAC
// (upper-case, colon-separated) and the connection. The caller owns conn and
// must Close it when done. Closing the returned Closer unregisters the profile
// and closes all open connections.
func Listen(channel int, accept func(peer string, conn io.ReadWriteCloser)) (io.Closer, error) {
	if err := checkChannel(channel); err != nil {
		return nil, err
	}
	if accept == nil {
		return nil, errors.New("bluetooth: Listen needs an accept callback")
	}

	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("bluetooth: connect to system bus: %w", err)
	}
	path := dbus.ObjectPath(fmt.Sprintf("%s%d", profilePathPrefix, profileSeq.Add(1)))
	p := newProfile(accept)
	if err := bus.Export(p, path, profileIface); err != nil {
		bus.Close()
		return nil, fmt.Errorf("bluetooth: export Profile1 object: %w", err)
	}

	opts := map[string]dbus.Variant{
		"Name":                  dbus.MakeVariant("Thermal printer SPP"),
		"Role":                  dbus.MakeVariant("server"),
		"Channel":               dbus.MakeVariant(uint16(channel)),
		"RequireAuthentication": dbus.MakeVariant(true),
		"AutoConnect":           dbus.MakeVariant(false),
	}
	err = bus.Object(bluezService, profileManagerPath).
		Call(profileManagerIface+".RegisterProfile", 0, path, sppUUID, opts).
		Store()
	if err != nil {
		bus.Close()
		return nil, fmt.Errorf("bluetooth: RegisterProfile on channel %d (is bluetoothd running and the adapter powered?): %w", channel, err)
	}
	return &listener{bus: bus, path: path, profile: p}, nil
}

type listener struct {
	bus     *dbus.Conn
	path    dbus.ObjectPath
	profile *profile
	once    sync.Once
}

// Close unregisters the profile from BlueZ, closes every open connection and
// drops the system bus connection. Subsequent calls return nil.
func (l *listener) Close() error {
	var err error
	l.once.Do(func() {
		l.profile.shutdown()
		unregErr := l.bus.Object(bluezService, profileManagerPath).
			Call(profileManagerIface+".UnregisterProfile", 0, l.path).
			Store()
		if unregErr != nil {
			unregErr = fmt.Errorf("bluetooth: UnregisterProfile: %w", unregErr)
		}
		err = errors.Join(unregErr, l.bus.Close())
	})
	return err
}
