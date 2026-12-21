// Package bluetooth serves and dials Bluetooth Classic SPP (RFCOMM) on Linux.
//
// Listen registers an SPP server profile with BlueZ (org.bluez.ProfileManager1)
// and hands every paired device's RFCOMM socket to a callback. Dial opens a
// direct RFCOMM socket to a device by MAC address, bypassing BlueZ profiles.
package bluetooth

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	minChannel = 1
	maxChannel = 30
)

func checkChannel(channel int) error {
	if channel < minChannel || channel > maxChannel {
		return fmt.Errorf("bluetooth: RFCOMM channel %d outside %d-%d", channel, minChannel, maxChannel)
	}
	return nil
}

// parseMAC converts a 48-bit Bluetooth address such as "AA:BB:CC:DD:EE:FF"
// (or "AA-BB-..." in any case) into its six bytes in display order.
func parseMAC(address string) ([6]byte, error) {
	var mac [6]byte
	hw, err := net.ParseMAC(address)
	if err != nil || len(hw) != 6 {
		return mac, fmt.Errorf("bluetooth: %q is not a 48-bit Bluetooth address", address)
	}
	copy(mac[:], hw)
	return mac, nil
}

// bdaddr returns mac in the little-endian order the kernel expects in
// sockaddr_rc.rc_bdaddr.
func bdaddr(mac [6]byte) [6]uint8 {
	var out [6]uint8
	for i := range mac {
		out[i] = mac[5-i]
	}
	return out
}

// deviceAddress extracts the upper-case MAC from a BlueZ device object path
// such as /org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF.
func deviceAddress(device dbus.ObjectPath) (string, error) {
	path := string(device)
	name := path[strings.LastIndexByte(path, '/')+1:]
	if !strings.HasPrefix(path, "/org/bluez/") || !strings.HasPrefix(name, "dev_") {
		return "", fmt.Errorf("bluetooth: %q is not a BlueZ device path", path)
	}
	parts := strings.Split(strings.TrimPrefix(name, "dev_"), "_")
	if len(parts) != 6 {
		return "", fmt.Errorf("bluetooth: %q has no 48-bit address", path)
	}
	var mac [6]byte
	for i, part := range parts {
		b, err := hex.DecodeString(part)
		if err != nil || len(b) != 1 {
			return "", fmt.Errorf("bluetooth: %q has no 48-bit address", path)
		}
		mac[i] = b[0]
	}
	return fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", mac[0], mac[1], mac[2], mac[3], mac[4], mac[5]), nil
}

// ctxDeadline returns the context's deadline, or now+fallback when it has none.
func ctxDeadline(ctx context.Context, fallback time.Duration) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return d
	}
	return time.Now().Add(fallback)
}
