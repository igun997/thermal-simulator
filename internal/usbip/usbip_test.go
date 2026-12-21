package usbip

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

type harness struct {
	t       *testing.T
	addr    string
	cancel  context.CancelFunc
	done    chan error
	once    sync.Once
	mu      sync.Mutex
	got     [][]byte
	replies [][]byte
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{t: t, addr: ln.Addr().String(), cancel: cancel, done: make(chan error, 1)}
	go func() { h.done <- Serve(ctx, ln, h.receive, h.reply) }()
	t.Cleanup(h.stop)
	return h
}

func (h *harness) stop() {
	h.once.Do(func() {
		h.cancel()
		select {
		case err := <-h.done:
			if err != nil {
				h.t.Errorf("Serve returned %v after cancel", err)
			}
		case <-time.After(5 * time.Second):
			h.t.Error("Serve did not return after cancel")
		}
	})
}

func (h *harness) receive(p []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.got = append(h.got, bytes.Clone(p))
}

func (h *harness) reply() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.replies) == 0 {
		return nil
	}
	r := h.replies[0]
	h.replies = h.replies[1:]
	return r
}

func (h *harness) queue(s string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replies = append(h.replies, []byte(s))
}

func (h *harness) received() [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.got
}

func (h *harness) dial(t *testing.T) net.Conn {
	t.Helper()
	return dialTo(t, h.addr)
}

func dialTo(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return c
}

func mustWrite(t *testing.T, c net.Conn, b []byte) {
	t.Helper()
	if _, err := c.Write(b); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, c net.Conn, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := io.ReadFull(c, b); err != nil {
		t.Fatalf("reading %d bytes: %v", n, err)
	}
	return b
}

// expectSilence fails if the server sends anything within a short window.
func expectSilence(t *testing.T, c net.Conn) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	defer c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var b [1]byte
	n, err := c.Read(b[:])
	if n > 0 {
		t.Fatalf("unexpected %d bytes from server", n)
	}
	var ne net.Error
	if err == nil || !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("expected silence, got %v", err)
	}
}

// expectClosed fails unless the server closes the connection without sending data.
func expectClosed(t *testing.T, c net.Conn) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	var b [1]byte
	n, err := c.Read(b[:])
	if n > 0 {
		t.Fatalf("got %d unexpected bytes before close", n)
	}
	var ne net.Error
	if err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("connection not closed: %v", err)
	}
}

func opHeader(code uint16) []byte {
	b := make([]byte, opHdrLen)
	binary.BigEndian.PutUint16(b[0:], protoVersion)
	binary.BigEndian.PutUint16(b[2:], code)
	return b
}

// importBus sends an import request. It returns the status and, on success, the device record.
func importBus(t *testing.T, c net.Conn, busid string) (uint32, []byte) {
	t.Helper()
	req := append(opHeader(opReqImport), make([]byte, busIDLen)...)
	copy(req[opHdrLen:], busid)
	mustWrite(t, c, req)
	hdr := mustRead(t, c, opHdrLen)
	if be16(hdr[0:2]) != protoVersion || be16(hdr[2:4]) != opRepImport {
		t.Fatalf("bad import reply header % x", hdr)
	}
	status := be32(hdr[4:8])
	if status != stOK {
		return status, nil
	}
	return status, mustRead(t, c, devStructLen)
}

func attach(t *testing.T, h *harness) net.Conn {
	t.Helper()
	c := h.dial(t)
	if st, _ := importBus(t, c, busID); st != stOK {
		t.Fatalf("import status %d", st)
	}
	return c
}

func attachConfigured(t *testing.T, h *harness) net.Conn {
	t.Helper()
	c := attach(t, h)
	r := doControl(t, c, 900, setupPkt(0x00, 9, 1, 0, 0), nil)
	if r.status != 0 {
		t.Fatalf("SET_CONFIGURATION status %d", r.status)
	}
	return c
}

// importEventually retries import until the previous session has released the device.
func importEventually(t *testing.T, h *harness) net.Conn {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c := h.dial(t)
		st, _ := importBus(t, c, busID)
		if st == stOK {
			return c
		}
		if st != stDevBusy {
			t.Fatalf("import status %d", st)
		}
		if time.Now().After(deadline) {
			t.Fatal("device never released")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type devEntry struct {
	busid          string
	busnum, devnum uint32
	speed          uint32
	vid, pid       uint16
	ifaces         [][]byte
}

func devlist(t *testing.T, c net.Conn) []devEntry {
	t.Helper()
	mustWrite(t, c, opHeader(opReqDevlist))
	hdr := mustRead(t, c, 12)
	if be16(hdr[0:2]) != protoVersion || be16(hdr[2:4]) != opRepDevlist || be32(hdr[4:8]) != stOK {
		t.Fatalf("bad devlist header % x", hdr)
	}
	var out []devEntry
	for i := uint32(0); i < be32(hdr[8:12]); i++ {
		d := mustRead(t, c, devStructLen)
		e := devEntry{
			busid:  string(bytes.TrimRight(d[256:288], "\x00")),
			busnum: be32(d[288:]),
			devnum: be32(d[292:]),
			speed:  be32(d[296:]),
			vid:    be16(d[300:]),
			pid:    be16(d[302:]),
		}
		for j := 0; j < int(d[311]); j++ {
			e.ifaces = append(e.ifaces, mustRead(t, c, ifaceLen))
		}
		out = append(out, e)
	}
	return out
}

func setupPkt(reqType, req byte, value, index, length uint16) []byte {
	s := make([]byte, 8)
	s[0] = reqType
	s[1] = req
	binary.LittleEndian.PutUint16(s[2:], value)
	binary.LittleEndian.PutUint16(s[4:], index)
	binary.LittleEndian.PutUint16(s[6:], length)
	return s
}

func makeSubmit(seq, devid, dir, ep, length uint32, setup, payload []byte) []byte {
	b := make([]byte, urbHdrLen+len(payload))
	putURBHeader(b, urbCmdSubmit, seq, devid, dir, ep)
	binary.BigEndian.PutUint32(b[24:], length)
	binary.BigEndian.PutUint32(b[32:], noPacketCount)
	copy(b[40:48], setup)
	copy(b[urbHdrLen:], payload)
	return b
}

func bulkOutReq(seq uint32, payload []byte) []byte {
	return makeSubmit(seq, devID, dirOut, epOut, uint32(len(payload)), nil, payload)
}

func bulkInReq(seq, length uint32) []byte {
	return makeSubmit(seq, devID, dirIn, epIn, length, nil, nil)
}

func ctrlReq(seq uint32, setup, payload []byte) []byte {
	dir := uint32(dirOut)
	if setup[0]&0x80 != 0 {
		dir = dirIn
	}
	return makeSubmit(seq, devID, dir, 0, uint32(be16le(setup[6:8])), setup, payload)
}

func makeUnlink(seq, devid, target uint32) []byte {
	b := make([]byte, urbHdrLen)
	putURBHeader(b, urbCmdUnlink, seq, devid, 0, 0)
	binary.BigEndian.PutUint32(b[20:], target)
	return b
}

type urbReply struct {
	cmd, seq uint32
	status   int32
	actual   uint32
	data     []byte
}

// readReply reads one RET_SUBMIT or RET_UNLINK. Data follows only for successful IN transfers.
func readReply(t *testing.T, c net.Conn, wantData bool) urbReply {
	t.Helper()
	hdr := mustRead(t, c, urbHdrLen)
	r := urbReply{cmd: be32(hdr[0:4]), seq: be32(hdr[4:8]), status: int32(be32(hdr[20:24]))}
	switch r.cmd {
	case urbRetSubmit:
		r.actual = be32(hdr[24:28])
		if wantData && r.status == 0 && r.actual > 0 {
			r.data = mustRead(t, c, int(r.actual))
		}
	case urbRetUnlink:
	default:
		t.Fatalf("unexpected reply command %d", r.cmd)
	}
	return r
}

func doControl(t *testing.T, c net.Conn, seq uint32, setup, payload []byte) urbReply {
	t.Helper()
	mustWrite(t, c, ctrlReq(seq, setup, payload))
	return readReply(t, c, setup[0]&0x80 != 0)
}

func doBulkOut(t *testing.T, c net.Conn, seq uint32, payload string) urbReply {
	t.Helper()
	mustWrite(t, c, bulkOutReq(seq, []byte(payload)))
	return readReply(t, c, false)
}

func expectStatus(t *testing.T, r urbReply, seq uint32, status int32) {
	t.Helper()
	if r.seq != seq || r.status != status {
		t.Fatalf("reply seq=%d status=%d, want seq=%d status=%d", r.seq, r.status, seq, status)
	}
}

func TestDevlistDescribesPrinter(t *testing.T) {
	h := newHarness(t)
	devs := devlist(t, h.dial(t))
	if len(devs) != 1 {
		t.Fatalf("got %d devices, want 1", len(devs))
	}
	d := devs[0]
	if d.busid != busID || d.busnum != 1 || d.devnum != 2 || d.speed != speedFull {
		t.Errorf("device identity = %+v", d)
	}
	if d.vid != vendorID || d.pid != productID {
		t.Errorf("vid:pid = %04x:%04x", d.vid, d.pid)
	}
	if len(d.ifaces) != 1 || !bytes.Equal(d.ifaces[0], []byte{7, 1, 2, 0}) {
		t.Errorf("interfaces = % x, want printer class 7/1/2", d.ifaces)
	}
}

func TestDevlistWorksWhileDeviceAttached(t *testing.T) {
	h := newHarness(t)
	_ = attach(t, h)
	devs := devlist(t, h.dial(t))
	if len(devs) != 1 || devs[0].busid != busID {
		t.Fatalf("devlist during session = %+v", devs)
	}
}

func TestImportReturnsDeviceRecord(t *testing.T) {
	h := newHarness(t)
	c := h.dial(t)
	st, dev := importBus(t, c, busID)
	if st != stOK {
		t.Fatalf("status %d", st)
	}
	if got := string(bytes.TrimRight(dev[256:288], "\x00")); got != busID {
		t.Errorf("busid = %q", got)
	}
	if be32(dev[288:]) != 1 || be32(dev[292:]) != 2 {
		t.Errorf("busnum/devnum = %d/%d", be32(dev[288:]), be32(dev[292:]))
	}
}

func TestImportUnknownBusIDRejectedAndClosed(t *testing.T) {
	h := newHarness(t)
	c := h.dial(t)
	st, _ := importBus(t, c, "9-9")
	if st != stNoDev {
		t.Fatalf("status %d, want %d", st, stNoDev)
	}
	expectClosed(t, c)
}

func TestImportBusyWhileAttachedThenReleased(t *testing.T) {
	h := newHarness(t)
	a := attach(t, h)
	b := h.dial(t)
	if st, _ := importBus(t, b, busID); st != stDevBusy {
		t.Fatalf("second import status %d, want %d", st, stDevBusy)
	}
	expectClosed(t, b)
	a.Close()
	importEventually(t, h)
}

func TestSessionDisconnectMidPayloadReleasesDevice(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	mustWrite(t, c, makeSubmit(1, devID, dirOut, epOut, 100, nil, make([]byte, 10)))
	c.Close()
	importEventually(t, h)
}

func TestDescriptorTruncatedToRequestedLength(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	want := []byte{18, 1, 0x10, 0x01, 0, 0, 0, 8, 0x6b, 0x1d, 0x04, 0x01, 0x00, 0x01, 1, 2, 3, 1}
	r := doControl(t, c, 1, setupPkt(0x80, 6, 0x0100, 0, 64), nil)
	if r.status != 0 || !bytes.Equal(r.data, want) {
		t.Fatalf("device descriptor = % x (status %d)", r.data, r.status)
	}
	r = doControl(t, c, 2, setupPkt(0x80, 6, 0x0100, 0, 8), nil)
	if r.status != 0 || !bytes.Equal(r.data, want[:8]) {
		t.Fatalf("short device descriptor = % x", r.data)
	}
}

func TestConfigurationDescriptorHasBulkEndpoints(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	want := []byte{
		9, 2, 32, 0, 1, 1, 0, 0xC0, 50,
		9, 4, 0, 0, 2, 7, 1, 2, 0,
		7, 5, 0x01, 2, 64, 0, 0,
		7, 5, 0x82, 2, 64, 0, 0,
	}
	r := doControl(t, c, 1, setupPkt(0x80, 6, 0x0200, 0, 255), nil)
	if r.status != 0 || !bytes.Equal(r.data, want) {
		t.Fatalf("config descriptor = % x", r.data)
	}
}

func TestStringDescriptors(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	r := doControl(t, c, 1, setupPkt(0x80, 6, 0x0300, 0, 255), nil)
	if !bytes.Equal(r.data, []byte{4, 3, 0x09, 0x04}) {
		t.Errorf("language list = % x", r.data)
	}
	s := "Thermal Printer"
	want := []byte{byte(2 + 2*len(s)), 3}
	for _, ch := range s {
		want = append(want, byte(ch), 0)
	}
	r = doControl(t, c, 2, setupPkt(0x80, 6, 0x0302, 0x0409, 255), nil)
	if !bytes.Equal(r.data, want) {
		t.Errorf("string 2 = % x, want % x", r.data, want)
	}
	expectStatus(t, doControl(t, c, 3, setupPkt(0x80, 6, 0x0304, 0, 255), nil), 3, errPipe)
	expectStatus(t, doControl(t, c, 4, setupPkt(0x80, 6, 0x0600, 0, 10), nil), 4, errPipe)
}

func TestDeviceIDHasBigEndianLengthPrefix(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	id := "MFG:Simulator;MDL:Thermal Printer;CMD:ESC/POS;CLS:PRINTER;"
	want := append([]byte{byte((len(id) + 2) >> 8), byte(len(id) + 2)}, id...)
	r := doControl(t, c, 1, setupPkt(0xA1, 0, 0, 0, 1024), nil)
	if !bytes.Equal(r.data, want) {
		t.Fatalf("device id = %q", r.data)
	}
	r = doControl(t, c, 2, setupPkt(0xA1, 0, 0, 0, 4), nil)
	if !bytes.Equal(r.data, want[:4]) {
		t.Fatalf("truncated device id = % x", r.data)
	}
}

func TestPortStatusReportsSelectedNoError(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	r := doControl(t, c, 1, setupPkt(0xA1, 1, 0, 0, 1), nil)
	if r.status != 0 || !bytes.Equal(r.data, []byte{0x18}) {
		t.Fatalf("port status = % x (status %d)", r.data, r.status)
	}
}

func TestUnknownRequestsStall(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	expectStatus(t, doControl(t, c, 1, setupPkt(0xA1, 0x55, 0, 0, 4), nil), 1, errPipe)
	expectStatus(t, doControl(t, c, 2, setupPkt(0x40, 0x01, 0, 0, 0), nil), 2, errPipe)
	expectStatus(t, doControl(t, c, 3, setupPkt(0x01, 11, 1, 1, 0), nil), 3, errPipe)
}

func TestGetStatusAndClearFeatureOnEndpoints(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	r := doControl(t, c, 1, setupPkt(0x80, 0, 0, 0, 2), nil)
	if r.status != 0 || !bytes.Equal(r.data, []byte{0, 0}) {
		t.Fatalf("device GET_STATUS = % x", r.data)
	}
	r = doControl(t, c, 2, setupPkt(0x82, 0, 0, 0x82, 2), nil)
	if r.status != 0 || !bytes.Equal(r.data, []byte{0, 0}) {
		t.Fatalf("endpoint GET_STATUS = % x", r.data)
	}
	expectStatus(t, doControl(t, c, 3, setupPkt(0x02, 1, 0, 0x82, 0), nil), 3, 0)
	expectStatus(t, doControl(t, c, 4, setupPkt(0x02, 1, 0, 0x83, 0), nil), 4, errPipe)
}

func TestDirectionMismatchStallsWithoutDesync(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	mustWrite(t, c, makeSubmit(1, devID, dirIn, 0, 8, setupPkt(0x00, 6, 0x0100, 0, 8), nil))
	expectStatus(t, readReply(t, c, true), 1, errPipe)
	r := doControl(t, c, 2, setupPkt(0x80, 8, 0, 0, 1), nil)
	if r.status != 0 || !bytes.Equal(r.data, []byte{0}) {
		t.Fatalf("GET_CONFIGURATION after mismatch = % x", r.data)
	}
}

func TestControlOutPayloadConsumedOnStall(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	expectStatus(t, doControl(t, c, 1, setupPkt(0x40, 0x01, 0, 0, 4), []byte{1, 2, 3, 4}), 1, errPipe)
	r := doControl(t, c, 2, setupPkt(0x80, 8, 0, 0, 1), nil)
	if r.status != 0 || !bytes.Equal(r.data, []byte{0}) {
		t.Fatalf("GET_CONFIGURATION after vendor OUT = % x", r.data)
	}
}

func TestConfigurationStateMachine(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	if r := doControl(t, c, 1, setupPkt(0x80, 8, 0, 0, 1), nil); !bytes.Equal(r.data, []byte{0}) {
		t.Fatalf("initial configuration = % x", r.data)
	}
	expectStatus(t, doControl(t, c, 2, setupPkt(0x00, 9, 1, 0, 0), nil), 2, 0)
	if r := doControl(t, c, 3, setupPkt(0x80, 8, 0, 0, 1), nil); !bytes.Equal(r.data, []byte{1}) {
		t.Fatalf("configuration after SET = % x", r.data)
	}
	expectStatus(t, doControl(t, c, 4, setupPkt(0x00, 9, 2, 0, 0), nil), 4, errPipe)
}

func TestBulkBeforeConfigurationStallsAndIsNotDelivered(t *testing.T) {
	h := newHarness(t)
	c := attach(t, h)
	expectStatus(t, doBulkOut(t, c, 1, "abc"), 1, errPipe)
	mustWrite(t, c, bulkInReq(2, 64))
	expectStatus(t, readReply(t, c, true), 2, errPipe)
	if got := h.received(); len(got) != 0 {
		t.Fatalf("receive called before configuration: %q", got)
	}
}

func TestBulkOutDeliversPayloadAndQueuesReply(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	h.queue("OK\n")
	r := doBulkOut(t, c, 1, "ESC")
	if r.status != 0 || r.actual != 3 {
		t.Fatalf("OUT reply status=%d actual=%d", r.status, r.actual)
	}
	if got := h.received(); len(got) != 1 || string(got[0]) != "ESC" {
		t.Fatalf("received %q", got)
	}
	mustWrite(t, c, bulkInReq(2, 64))
	r = readReply(t, c, true)
	if r.seq != 2 || string(r.data) != "OK\n" {
		t.Fatalf("IN reply seq=%d data=%q", r.seq, r.data)
	}
}

func TestPendingInCompletedByLaterOut(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	mustWrite(t, c, bulkInReq(1, 64))
	expectSilence(t, c)
	h.queue("OK")
	expectStatus(t, doBulkOut(t, c, 2, "x"), 2, 0)
	r := readReply(t, c, true)
	if r.seq != 1 || string(r.data) != "OK" {
		t.Fatalf("pending IN seq=%d data=%q", r.seq, r.data)
	}
}

func TestPartialInReadsConsumeQueue(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	h.queue("ABCDEF")
	doBulkOut(t, c, 1, "x")
	mustWrite(t, c, bulkInReq(2, 2))
	if r := readReply(t, c, true); r.actual != 2 || string(r.data) != "AB" {
		t.Fatalf("first partial = %d %q", r.actual, r.data)
	}
	mustWrite(t, c, bulkInReq(3, 10))
	if r := readReply(t, c, true); r.actual != 4 || string(r.data) != "CDEF" {
		t.Fatalf("second partial = %d %q", r.actual, r.data)
	}
}

func TestZeroLengthOutIsAckedWithoutReceive(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	mustWrite(t, c, bulkOutReq(1, nil))
	expectStatus(t, readReply(t, c, false), 1, 0)
	if got := h.received(); len(got) != 0 {
		t.Fatalf("receive called for zero-length OUT: %q", got)
	}
}

func TestZeroLengthInIsAckedEmpty(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	mustWrite(t, c, bulkInReq(1, 0))
	r := readReply(t, c, true)
	if r.seq != 1 || r.status != 0 || r.actual != 0 || r.data != nil {
		t.Fatalf("zero IN reply = %+v", r)
	}
}

func TestMaxTransferAccepted(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	payload := make([]byte, maxTransfer)
	r := doBulkOut(t, c, 1, string(payload))
	if r.status != 0 || r.actual != maxTransfer {
		t.Fatalf("max OUT reply status=%d actual=%d", r.status, r.actual)
	}
	if got := h.received(); len(got) != 1 || len(got[0]) != maxTransfer {
		t.Fatalf("receive did not get the full payload")
	}
}

func TestUnlinkPendingInCancelsOnlyThatRequest(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	mustWrite(t, c, bulkInReq(10, 64))
	expectSilence(t, c)
	mustWrite(t, c, makeUnlink(11, devID, 10))
	expectStatus(t, readReply(t, c, true), 10, errConnReset)
	expectStatus(t, readReply(t, c, false), 11, errConnReset)

	h.queue("Z")
	expectStatus(t, doBulkOut(t, c, 12, "x"), 12, 0)
	mustWrite(t, c, bulkInReq(13, 64))
	r := readReply(t, c, true)
	if r.seq != 13 || string(r.data) != "Z" {
		t.Fatalf("after unlink, IN seq=%d data=%q; cancelled IN must not receive data", r.seq, r.data)
	}
}

func TestUnlinkUnknownSeqnumReturnsZero(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	mustWrite(t, c, makeUnlink(1, devID, 99))
	expectStatus(t, readReply(t, c, false), 1, 0)
}

func TestUnlinkWithWrongDeviceReturnsNoDev(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	mustWrite(t, c, makeUnlink(1, 0xdeadbeef, 99))
	expectStatus(t, readReply(t, c, false), 1, errNoDev)
}

func TestPendingInLimitReturnsBusy(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	for i := uint32(1); i <= maxPendingIn; i++ {
		mustWrite(t, c, bulkInReq(i, 64))
	}
	expectSilence(t, c)
	mustWrite(t, c, bulkInReq(100, 64))
	expectStatus(t, readReply(t, c, true), 100, errBusy)

	h.queue("z")
	expectStatus(t, doBulkOut(t, c, 200, "x"), 200, 0)
	r := readReply(t, c, true)
	if r.seq != 1 || string(r.data) != "z" {
		t.Fatalf("oldest pending IN seq=%d data=%q", r.seq, r.data)
	}
}

func TestWrongDeviceIDStallsOutAndKeepsStreamInSync(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	mustWrite(t, c, makeSubmit(1, 0xdeadbeef, dirOut, epOut, 3, nil, []byte("abc")))
	expectStatus(t, readReply(t, c, false), 1, errNoDev)
	expectStatus(t, doBulkOut(t, c, 2, "ok"), 2, 0)
	got := h.received()
	if len(got) != 1 || string(got[0]) != "ok" {
		t.Fatalf("received %q; the mismatched payload must not be delivered", got)
	}
}

func TestSetConfigurationZeroCancelsPendingIn(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	mustWrite(t, c, bulkInReq(1, 64))
	expectSilence(t, c)
	mustWrite(t, c, ctrlReq(2, setupPkt(0x00, 9, 0, 0, 0), nil))
	expectStatus(t, readReply(t, c, true), 1, errConnReset)
	expectStatus(t, readReply(t, c, false), 2, 0)
}

func TestSoftResetClearsQueuedOutput(t *testing.T) {
	h := newHarness(t)
	c := attachConfigured(t, h)
	h.queue("stale")
	expectStatus(t, doBulkOut(t, c, 1, "x"), 1, 0)
	expectStatus(t, doControl(t, c, 2, setupPkt(0x21, 2, 0, 0, 0), nil), 2, 0)
	mustWrite(t, c, bulkInReq(3, 64))
	expectSilence(t, c)

	h.queue("fresh")
	expectStatus(t, doBulkOut(t, c, 4, "y"), 4, 0)
	r := readReply(t, c, true)
	if r.seq != 3 || string(r.data) != "fresh" {
		t.Fatalf("after soft reset, IN seq=%d data=%q", r.seq, r.data)
	}
}

func TestInvalidFramesCloseConnection(t *testing.T) {
	cases := []struct {
		name  string
		frame func() []byte
	}{
		{"length over maximum", func() []byte {
			return makeSubmit(1, devID, dirOut, epOut, maxTransfer+1, nil, nil)
		}},
		{"negative length", func() []byte {
			return makeSubmit(1, devID, dirIn, epIn, 0xffffffff, nil, nil)
		}},
		{"isochronous packet count", func() []byte {
			b := makeSubmit(1, devID, dirIn, epIn, 64, nil, nil)
			binary.BigEndian.PutUint32(b[32:], 4)
			return b
		}},
		{"direction out of range", func() []byte {
			return makeSubmit(1, devID, 2, epIn, 64, nil, nil)
		}},
		{"unknown command", func() []byte {
			b := makeSubmit(1, devID, dirIn, epIn, 64, nil, nil)
			binary.BigEndian.PutUint32(b[0:], 9)
			return b
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			c := attachConfigured(t, h)
			mustWrite(t, c, tc.frame())
			expectClosed(t, c)
			if got := h.received(); len(got) != 0 {
				t.Fatalf("receive called for invalid frame")
			}
		})
	}
}

func TestBadProtocolVersionClosesConnection(t *testing.T) {
	h := newHarness(t)
	c := h.dial(t)
	req := opHeader(opReqDevlist)
	binary.BigEndian.PutUint16(req[0:], 0x0110)
	mustWrite(t, c, req)
	expectClosed(t, c)
}

func TestUnknownOpcodeClosesConnection(t *testing.T) {
	h := newHarness(t)
	c := h.dial(t)
	mustWrite(t, c, opHeader(0x8042))
	expectClosed(t, c)
}

func TestConnectionCapRejectsExtraClient(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < maxConns; i++ {
		h.dial(t)
	}
	expectClosed(t, h.dial(t))
}

func TestContextCancelReturnsNilAndClosesSessions(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, ln, func([]byte) {}, func() []byte { return nil })
	}()
	c := dialTo(t, ln.Addr().String())
	if st, _ := importBus(t, c, busID); st != stOK {
		t.Fatalf("import status %d", st)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v after cancel", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
	expectClosed(t, c)
}

func TestListenerErrorIsReturned(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- Serve(context.Background(), ln, func([]byte) {}, func() []byte { return nil })
	}()
	ln.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve returned nil after listener failure")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return after listener failure")
	}
}

func TestNilCallbacksRejected(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := Serve(context.Background(), ln, nil, func() []byte { return nil }); err == nil {
		t.Error("nil receive accepted")
	}
	if err := Serve(context.Background(), ln, func([]byte) {}, nil); err == nil {
		t.Error("nil reply accepted")
	}
}
