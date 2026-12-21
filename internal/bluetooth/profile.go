package bluetooth

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

var errProfileReleased = errors.New("bluetooth: profile released")

// profile implements org.bluez.Profile1 and tracks every connection BlueZ has
// handed over, so that RequestDisconnection and Release can tear them down.
type profile struct {
	accept func(peer string, conn io.ReadWriteCloser)

	mu     sync.Mutex
	conns  map[dbus.ObjectPath]map[*peerConn]struct{}
	closed bool
}

func newProfile(accept func(peer string, conn io.ReadWriteCloser)) *profile {
	return &profile{
		accept: accept,
		conns:  make(map[dbus.ObjectPath]map[*peerConn]struct{}),
	}
}

// NewConnection is called by BlueZ for each connected device. Ownership of fd
// passes to the profile: it is closed when the accepted connection is closed,
// when BlueZ requests disconnection of the device, or on Release.
//
// The methods return *dbus.Error, not error: godbus silently skips exported
// methods without that return type, and bluetoothd then sees UnknownMethod.
func (p *profile) NewConnection(device dbus.ObjectPath, fd dbus.UnixFD, _ map[string]dbus.Variant) *dbus.Error {
	if err := p.adopt(device, int(fd)); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

// RequestDisconnection is called by BlueZ to drop every link from device.
func (p *profile) RequestDisconnection(device dbus.ObjectPath) *dbus.Error {
	p.mu.Lock()
	victims := make([]*peerConn, 0, len(p.conns[device]))
	for c := range p.conns[device] {
		victims = append(victims, c)
	}
	p.mu.Unlock()
	for _, c := range victims {
		c.Close()
	}
	return nil
}

// Release is called by BlueZ when the profile is unregistered.
func (p *profile) Release() *dbus.Error {
	p.shutdown()
	return nil
}

func (p *profile) adopt(device dbus.ObjectPath, fd int) error {
	peer, err := deviceAddress(device)
	if err != nil {
		unix.Close(fd)
		return err
	}
	// Non-blocking mode lets os.File.Close unblock a pending Read.
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return fmt.Errorf("bluetooth: set RFCOMM socket non-blocking: %w", err)
	}
	pc := &peerConn{File: os.NewFile(uintptr(fd), "rfcomm:"+peer), p: p, device: device}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		pc.Close()
		return errProfileReleased
	}
	set := p.conns[device]
	if set == nil {
		set = make(map[*peerConn]struct{})
		p.conns[device] = set
	}
	set[pc] = struct{}{}
	p.mu.Unlock()

	go p.accept(peer, pc)
	return nil
}

// shutdown closes every tracked connection and refuses new ones.
func (p *profile) shutdown() {
	p.mu.Lock()
	p.closed = true
	var victims []*peerConn
	for _, set := range p.conns {
		for c := range set {
			victims = append(victims, c)
		}
	}
	p.mu.Unlock()
	for _, c := range victims {
		c.Close()
	}
}

func (p *profile) forget(device dbus.ObjectPath, c *peerConn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	set := p.conns[device]
	delete(set, c)
	if len(set) == 0 {
		delete(p.conns, device)
	}
}

// peerConn is one RFCOMM link handed to the accept callback. Close is
// idempotent and removes the link from the profile's tracking.
type peerConn struct {
	*os.File
	p      *profile
	device dbus.ObjectPath
	once   sync.Once
	err    error
}

func (c *peerConn) Close() error {
	c.once.Do(func() {
		c.p.forget(c.device, c)
		c.err = c.File.Close()
	})
	return c.err
}
