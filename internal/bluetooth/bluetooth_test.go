package bluetooth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

const (
	testDevice  = dbus.ObjectPath("/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF")
	otherDevice = dbus.ObjectPath("/org/bluez/hci0/dev_11_22_33_44_55_66")
	ioTimeout   = 5 * time.Second
)

// peerPair returns a socket fd for the package under test and the non-blocking
// peer end, which reads and writes through the poller so deadlines work.
func peerPair(t *testing.T) (int, *os.File) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		if err := unix.SetNonblock(fd, true); err != nil {
			unix.Close(fds[0])
			unix.Close(fds[1])
			t.Fatal(err)
		}
	}
	peer := os.NewFile(uintptr(fds[1]), "peer")
	t.Cleanup(func() { peer.Close() })
	return fds[0], peer
}

// expectEOF fails unless peer sees end of stream, which means the other end
// was closed and no fd is still open on it.
func expectEOF(t *testing.T, peer *os.File) {
	t.Helper()
	if err := peer.SetReadDeadline(time.Now().Add(ioTimeout)); err != nil {
		t.Fatal(err)
	}
	n, err := peer.Read(make([]byte, 1))
	if n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("peer read = %d, %v; want EOF", n, err)
	}
}

type accepted struct {
	peer string
	conn io.ReadWriteCloser
}

func newTestProfile() (*profile, chan accepted) {
	ch := make(chan accepted, 8)
	p := newProfile(func(peer string, conn io.ReadWriteCloser) {
		ch <- accepted{peer, conn}
	})
	return p, ch
}

func receive(t *testing.T, ch chan accepted) accepted {
	t.Helper()
	select {
	case a := <-ch:
		return a
	case <-time.After(ioTimeout):
		t.Fatal("accept callback not called")
		return accepted{}
	}
}

func readFull(t *testing.T, r io.Reader, n int) []byte {
	t.Helper()
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	return buf
}

func TestParseMAC(t *testing.T) {
	valid := map[string][6]byte{
		"AA:BB:CC:DD:EE:FF": {0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff},
		"aa:bb:cc:dd:ee:ff": {0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff},
		"00-11-22-33-44-55": {0x00, 0x11, 0x22, 0x33, 0x44, 0x55},
	}
	for in, want := range valid {
		got, err := parseMAC(in)
		if err != nil || got != want {
			t.Errorf("parseMAC(%q) = %x, %v; want %x", in, got, err, want)
		}
	}
	invalid := []string{
		"",
		"AA:BB:CC:DD:EE",
		"AA:BB:CC:DD:EE:FF:00:11", // EUI-64 is 8 bytes, not a BR/EDR address
		"AA:BB:CC:DD:EE:GG",
		"AABBCCDDEEFF",
		" AA:BB:CC:DD:EE:FF",
		"AA:BB:CC:DD:EE:FF ",
	}
	for _, in := range invalid {
		if _, err := parseMAC(in); err == nil {
			t.Errorf("parseMAC(%q) succeeded; want error", in)
		}
	}
}

func TestBdaddrIsLittleEndian(t *testing.T) {
	mac := [6]byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55}
	want := [6]uint8{0x55, 0x44, 0x33, 0x22, 0x11, 0x00}
	if got := bdaddr(mac); got != want {
		t.Fatalf("bdaddr = %x; want %x", got, want)
	}
	if bdaddr(bdaddr(mac)) != mac {
		t.Fatal("bdaddr is not its own inverse")
	}
}

func TestDeviceAddress(t *testing.T) {
	valid := map[dbus.ObjectPath]string{
		"/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF": "AA:BB:CC:DD:EE:FF",
		"/org/bluez/hci1/dev_0a_1b_2c_3d_4e_5f": "0A:1B:2C:3D:4E:5F",
	}
	for path, want := range valid {
		got, err := deviceAddress(path)
		if err != nil || got != want {
			t.Errorf("deviceAddress(%q) = %q, %v; want %q", path, got, err, want)
		}
	}
	invalid := []dbus.ObjectPath{
		"",
		"/org/bluez/hci0",
		"/org/bluez/hci0/AA_BB_CC_DD_EE_FF",
		"/org/bluez/hci0/dev_AA_BB_CC_DD_EE",
		"/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF_00",
		"/org/bluez/hci0/dev_AA_BB_CC_DD_EE_F",
		"/org/bluez/hci0/dev_AAA_BB_CC_DD_EE_FF",
		"/org/bluez/hci0/dev_AA__CC_DD_EE_FF",
		"/org/bluez/hci0/dev_ZZ_BB_CC_DD_EE_FF",
		"/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF/sub",
		"/com/example/hci0/dev_AA_BB_CC_DD_EE_FF",
	}
	for _, path := range invalid {
		if got, err := deviceAddress(path); err == nil {
			t.Errorf("deviceAddress(%q) = %q; want error", path, got)
		}
	}
}

func TestCheckChannel(t *testing.T) {
	for _, ch := range []int{1, 30} {
		if err := checkChannel(ch); err != nil {
			t.Errorf("checkChannel(%d) = %v", ch, err)
		}
	}
	for _, ch := range []int{-1, 0, 31, 256} {
		if err := checkChannel(ch); err == nil {
			t.Errorf("checkChannel(%d) succeeded; want error", ch)
		}
	}
}

func TestCtxDeadline(t *testing.T) {
	before := time.Now()
	got := ctxDeadline(context.Background(), time.Minute)
	if got.Before(before.Add(time.Minute)) || got.After(time.Now().Add(time.Minute)) {
		t.Fatalf("fallback deadline %v not ~1m from now", got)
	}
	want := time.Now().Add(time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), want)
	defer cancel()
	if got := ctxDeadline(ctx, time.Hour); !got.Equal(want) {
		t.Fatalf("ctx deadline = %v; want %v", got, want)
	}
}

func TestListenRejectsBadArgumentsBeforeTouchingBus(t *testing.T) {
	noop := func(string, io.ReadWriteCloser) {}
	for _, ch := range []int{0, 31} {
		if l, err := Listen(ch, noop); err == nil || l != nil {
			t.Errorf("Listen(%d) = %v, %v; want error", ch, l, err)
		}
	}
	if l, err := Listen(1, nil); err == nil || l != nil {
		t.Errorf("Listen with nil accept = %v, %v; want error", l, err)
	}
}

func TestDialRejectsBadArgumentsBeforeConnecting(t *testing.T) {
	ctx := context.Background()
	if _, err := Dial(ctx, "not-a-mac", 1); err == nil {
		t.Error("Dial with bad MAC succeeded")
	}
	if _, err := Dial(ctx, "AA:BB:CC:DD:EE:FF", 0); err == nil {
		t.Error("Dial with channel 0 succeeded")
	}
	if _, err := Dial(ctx, "AA:BB:CC:DD:EE:FF", 31); err == nil {
		t.Error("Dial with channel 31 succeeded")
	}
}

func TestDialFailsFastOnCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Dial(ctx, "AA:BB:CC:DD:EE:FF", 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Dial with canceled ctx = %v; want context.Canceled", err)
	}
}

func TestAdoptRejectsBadDevicePathAndClosesFD(t *testing.T) {
	fd, peer := peerPair(t)
	p, _ := newTestProfile()
	if err := p.NewConnection("/org/bluez/hci0/dev_XX", dbus.UnixFD(fd), nil); err == nil {
		t.Fatal("NewConnection with bad device path succeeded")
	}
	expectEOF(t, peer)
	if len(p.conns) != 0 {
		t.Fatalf("rejected connection was tracked: %v", p.conns)
	}
}

func TestNewConnectionDeliversBidirectionalConnection(t *testing.T) {
	fd, peer := peerPair(t)
	p, ch := newTestProfile()
	if err := p.NewConnection(testDevice, dbus.UnixFD(fd), map[string]dbus.Variant{}); err != nil {
		t.Fatal(err)
	}
	a := receive(t, ch)
	if a.peer != "AA:BB:CC:DD:EE:FF" {
		t.Fatalf("peer = %q", a.peer)
	}

	if _, err := peer.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if got := readFull(t, a.conn, 4); string(got) != "ping" {
		t.Fatalf("server read %q", got)
	}
	if _, err := a.conn.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	if got := readFull(t, peer, 4); string(got) != "pong" {
		t.Fatalf("peer read %q", got)
	}

	if err := a.conn.Close(); err != nil {
		t.Fatal(err)
	}
	expectEOF(t, peer)
	if len(p.conns) != 0 {
		t.Fatalf("closed connection still tracked: %v", p.conns)
	}
}

func TestCloseIsIdempotentAndUntracks(t *testing.T) {
	fd, _ := peerPair(t)
	p, ch := newTestProfile()
	if err := p.NewConnection(testDevice, dbus.UnixFD(fd), nil); err != nil {
		t.Fatal(err)
	}
	a := receive(t, ch)
	if err := a.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.conn.Close(); err != nil {
		t.Fatalf("second Close = %v; want nil", err)
	}
	if _, err := a.conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Read after Close = %v; want ErrClosed", err)
	}
}

func TestRequestDisconnectionClosesOnlyThatDevice(t *testing.T) {
	fdA, peerA := peerPair(t)
	fdB, peerB := peerPair(t)
	p, ch := newTestProfile()
	if err := p.NewConnection(testDevice, dbus.UnixFD(fdA), nil); err != nil {
		t.Fatal(err)
	}
	if err := p.NewConnection(otherDevice, dbus.UnixFD(fdB), nil); err != nil {
		t.Fatal(err)
	}
	connByPeer := map[string]io.ReadWriteCloser{}
	for range 2 {
		a := receive(t, ch)
		connByPeer[a.peer] = a.conn
	}
	connA := connByPeer["AA:BB:CC:DD:EE:FF"]
	connB := connByPeer["11:22:33:44:55:66"]
	if connA == nil || connB == nil {
		t.Fatalf("missing connection: %v", connByPeer)
	}

	if err := p.RequestDisconnection(testDevice); err != nil {
		t.Fatal(err)
	}
	expectEOF(t, peerA)
	if _, err := connA.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("disconnected conn Read = %v; want ErrClosed", err)
	}

	if _, err := peerB.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if got := readFull(t, connB, 1); !bytes.Equal(got, []byte("x")) {
		t.Fatalf("other device read %q", got)
	}
	connB.Close()
	expectEOF(t, peerB)
}

func TestRequestDisconnectionClosesAllConnectionsOfDevice(t *testing.T) {
	fd1, peer1 := peerPair(t)
	fd2, peer2 := peerPair(t)
	p, ch := newTestProfile()
	for _, fd := range []int{fd1, fd2} {
		if err := p.NewConnection(testDevice, dbus.UnixFD(fd), nil); err != nil {
			t.Fatal(err)
		}
	}
	receive(t, ch)
	receive(t, ch)
	if err := p.RequestDisconnection(testDevice); err != nil {
		t.Fatal(err)
	}
	expectEOF(t, peer1)
	expectEOF(t, peer2)
	if len(p.conns) != 0 {
		t.Fatalf("tracked after disconnect: %v", p.conns)
	}
}

func TestRequestDisconnectionUnknownDeviceIsNoop(t *testing.T) {
	p, _ := newTestProfile()
	if err := p.RequestDisconnection(testDevice); err != nil {
		t.Fatalf("RequestDisconnection on unknown device = %v", err)
	}
}

func TestReleaseClosesConnectionsAndRefusesNew(t *testing.T) {
	fd1, peer1 := peerPair(t)
	p, ch := newTestProfile()
	if err := p.NewConnection(testDevice, dbus.UnixFD(fd1), nil); err != nil {
		t.Fatal(err)
	}
	a := receive(t, ch)
	if err := p.Release(); err != nil {
		t.Fatal(err)
	}
	expectEOF(t, peer1)
	if _, err := a.conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Read after Release = %v; want ErrClosed", err)
	}

	fd2, peer2 := peerPair(t)
	err := p.NewConnection(testDevice, dbus.UnixFD(fd2), nil)
	if err == nil || !strings.Contains(err.Error(), errProfileReleased.Error()) {
		t.Fatalf("NewConnection after Release = %v; want %v", err, errProfileReleased)
	}
	expectEOF(t, peer2)
}

func TestRFCOMMWriteDeliversBytes(t *testing.T) {
	fd, peer := peerPair(t)
	c := newRFCOMMConn(context.Background(), fd)
	defer c.Close()
	if n, err := c.Write([]byte("hello")); err != nil || n != 5 {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if got := readFull(t, peer, 5); string(got) != "hello" {
		t.Fatalf("peer read %q", got)
	}
}

func TestRFCOMMWriteFailsAfterCancel(t *testing.T) {
	fd, peer := peerPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := newRFCOMMConn(ctx, fd)
	defer c.Close()
	n, err := c.Write([]byte("x"))
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("Write after cancel = %d, %v; want 0, Canceled", n, err)
	}
	if err := peer.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("peer received bytes after cancel: %v", err)
	}
}

func TestRFCOMMBlockedWriteUnblockedByCancel(t *testing.T) {
	fd, _ := peerPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	c := newRFCOMMConn(ctx, fd)
	defer c.Close()

	// The peer never reads, so the socket buffer fills and Write blocks.
	payload := make([]byte, 16<<20)
	errc := make(chan error, 1)
	go func() {
		_, err := c.Write(payload)
		errc <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked Write = %v; want Canceled", err)
		}
	case <-time.After(ioTimeout):
		t.Fatal("blocked Write not released by cancel")
	}
}

func TestRFCOMMBlockedWriteHonoursDeadline(t *testing.T) {
	fd, _ := peerPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	c := newRFCOMMConn(ctx, fd)
	defer c.Close()

	errc := make(chan error, 1)
	go func() {
		_, err := c.Write(make([]byte, 16<<20))
		errc <- err
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("blocked Write = %v; want DeadlineExceeded", err)
		}
	case <-time.After(ioTimeout):
		t.Fatal("blocked Write not released by deadline")
	}
}

func TestRFCOMMCloseReleasesFD(t *testing.T) {
	fd, peer := peerPair(t)
	c := newRFCOMMConn(context.Background(), fd)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	expectEOF(t, peer)
	if _, err := c.Write([]byte("x")); err == nil {
		t.Fatal("Write after Close succeeded")
	}
}
