package bluetooth

import (
	"bufio"
	"os/exec"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// privateBus starts a throwaway dbus-daemon so Profile1 is exercised the way
// bluetoothd calls it: over a bus, with the RFCOMM socket passed as a fd.
// Calling the Go methods directly cannot catch a method godbus refuses to export.
func privateBus(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon not installed")
	}
	cmd := exec.Command(path, "--session", "--nofork", "--print-address")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	addr, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(addr)
}

func busConn(t *testing.T, addr string) *dbus.Conn {
	t.Helper()
	c, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestProfile1MethodsAreCallableOverTheBus(t *testing.T) {
	addr := privateBus(t)
	service, bluez := busConn(t, addr), busConn(t, addr)

	p, got := newTestProfile()
	const path = dbus.ObjectPath("/com/thermalsim/test/spp")
	if err := service.Export(p, path, profileIface); err != nil {
		t.Fatal(err)
	}
	target := bluez.Object(service.Names()[0], path)

	fd, peer := peerPair(t)
	call := target.Call(profileIface+".NewConnection", 0, testDevice, dbus.UnixFD(fd), map[string]dbus.Variant{})
	if call.Err != nil {
		t.Fatalf("NewConnection over the bus: %v", call.Err)
	}
	a := receive(t, got)
	{
		if a.peer != "AA:BB:CC:DD:EE:FF" {
			t.Errorf("peer = %q", a.peer)
		}
		defer a.conn.Close()
		if _, err := peer.Write([]byte("hi")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 2)
		if _, err := a.conn.Read(buf); err != nil || string(buf) != "hi" {
			t.Fatalf("read %q, %v", buf, err)
		}
	}

	if err := target.Call(profileIface+".RequestDisconnection", 0, testDevice).Err; err != nil {
		t.Errorf("RequestDisconnection over the bus: %v", err)
	}
	if err := target.Call(profileIface+".Release", 0).Err; err != nil {
		t.Errorf("Release over the bus: %v", err)
	}
}
