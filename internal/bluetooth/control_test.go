package bluetooth

import (
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestDevicePathRejectsInjection(t *testing.T) {
	adapter := dbus.ObjectPath("/org/bluez/hci0")
	got, err := devicePath(adapter, "00:11:22:33:44:55")
	if err != nil || got != "/org/bluez/hci0/dev_00_11_22_33_44_55" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{"", "00:11:22:33:44", "00:11:22:33:44:55/../x", "00:11:22:33:44:55\n", "ZZ:11:22:33:44:55", "001122334455"} {
		if got, err := devicePath(adapter, bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

func TestPrinterClass(t *testing.T) {
	for class, want := range map[uint32]bool{
		0x040680:   true,  // rendering, imaging, printer
		0x007c010c: false, // laptop, what BlueZ reports by default
		0x040600:   false, // imaging but not a printer
		0x000480:   false, // printer bit under another major class
	} {
		if got := isPrinterClass(class); got != want {
			t.Errorf("class %#x: got %v, want %v", class, got, want)
		}
	}
}

func TestAgentAuthorizesOnlySerialPort(t *testing.T) {
	var a agent
	if err := a.AuthorizeService("/org/bluez/hci0/dev_X", "00001101-0000-1000-8000-00805F9B34FB"); err != nil {
		t.Errorf("SPP refused: %v", err)
	}
	for _, uuid := range []string{"00001105-0000-1000-8000-00805f9b34fb", "0000112f-0000-1000-8000-00805f9b34fb", "0000110b-0000-1000-8000-00805f9b34fb", ""} {
		if err := a.AuthorizeService("/org/bluez/hci0/dev_X", uuid); err == nil {
			t.Errorf("service %q authorized", uuid)
		}
	}
}

func TestVisibleHidesUnnamedStrangers(t *testing.T) {
	if visible(Device{}, false) {
		t.Error("unnamed unknown device shown")
	}
	if !visible(Device{}, true) || !visible(Device{Paired: true}, false) || !visible(Device{Status: "pairing"}, false) {
		t.Error("device that matters was hidden")
	}
}

func TestSetAliasValidation(t *testing.T) {
	c := &Controller{}
	for _, bad := range []string{"", "   ", "a\nb", "x\x00y", string(make([]byte, 65))} {
		if err := c.SetAlias(bad); err == nil {
			t.Errorf("alias %q accepted", bad)
		}
	}
}
