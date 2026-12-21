// Package usbip serves a virtual USB printer over the Linux USB/IP protocol.
//
// A client runs `usbip attach -r HOST -b 1-1` and the kernel's vhci-hcd driver
// presents the device locally; usblp then exposes it as /dev/usb/lpN. Bulk OUT
// data goes to the receive callback. Bulk IN returns bytes produced by reply.
package usbip

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	handshakeTimeout = 5 * time.Second
	writeTimeout     = 10 * time.Second
)

var (
	errProtocol = errors.New("usbip: protocol violation")
	zeroURB     [urbHdrLen]byte
)

// Serve accepts USB/IP connections on ln and serves the printer until ctx is
// cancelled or the listener fails.
//
// receive gets each bulk OUT payload. The slice is only valid during the call
// and is reused afterwards, so receive must copy anything it keeps. reply is
// called after each non-empty OUT; the bytes it returns are queued and handed
// to the next bulk IN request, oldest first. A nil return queues nothing.
//
// Serve returns nil after ctx is cancelled and the listener's error otherwise.
// It closes ln and every open connection before it returns.
func Serve(ctx context.Context, ln net.Listener, receive func([]byte), reply func() []byte) error {
	if receive == nil || reply == nil {
		return errors.New("usbip: receive and reply callbacks are required")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &server{
		receive: receive,
		reply:   reply,
		slots:   make(chan struct{}, maxConns),
		conns:   make(map[net.Conn]struct{}),
	}
	stop := context.AfterFunc(ctx, func() {
		ln.Close()
		srv.closeAll()
	})
	defer stop()

	err := srv.accept(ctx, ln)
	cancel()
	srv.wg.Wait()
	return err
}

type server struct {
	receive  func([]byte)
	reply    func() []byte
	slots    chan struct{} // one token per live connection, at most maxConns
	wg       sync.WaitGroup
	attached atomic.Bool // true while a client holds the device

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
}

func (srv *server) accept(ctx context.Context, ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case srv.slots <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		srv.wg.Add(1)
		go srv.handle(conn)
	}
}

func (srv *server) handle(conn net.Conn) {
	defer srv.wg.Done()
	defer func() { <-srv.slots }()
	defer conn.Close()
	if !srv.track(conn) {
		return
	}
	defer srv.untrack(conn)
	srv.serveConn(conn)
}

func (srv *server) track(conn net.Conn) bool {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.closed {
		return false
	}
	srv.conns[conn] = struct{}{}
	return true
}

func (srv *server) untrack(conn net.Conn) {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	delete(srv.conns, conn)
}

func (srv *server) closeAll() {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	srv.closed = true
	for c := range srv.conns {
		c.Close()
	}
}

// serveConn runs the handshake and, after a successful import, the URB phase.
func (srv *server) serveConn(conn net.Conn) {
	conn.SetReadDeadline(time.Now().Add(handshakeTimeout))
	hdr := make([]byte, opHdrLen)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		return
	}
	if be16(hdr[0:2]) != protoVersion {
		return
	}
	switch be16(hdr[2:4]) {
	case opReqDevlist:
		writeMsg(conn, devListReply())
	case opReqImport:
		srv.importDevice(conn)
	}
}

func devListReply() []byte {
	b := make([]byte, 0, opHdrLen+4+devStructLen+ifaceLen)
	b = appendOpHeader(b, opRepDevlist, stOK)
	b = binary.BigEndian.AppendUint32(b, 1)
	b = append(b, deviceStruct()...)
	return append(b, printerInterface[:]...)
}

func (srv *server) importDevice(conn net.Conn) {
	req := make([]byte, busIDLen)
	if _, err := io.ReadFull(conn, req); err != nil {
		return
	}
	if string(bytes.TrimRight(req, "\x00")) != busID {
		writeMsg(conn, appendOpHeader(nil, opRepImport, stNoDev))
		return
	}
	if !srv.attached.CompareAndSwap(false, true) {
		writeMsg(conn, appendOpHeader(nil, opRepImport, stDevBusy))
		return
	}
	defer srv.attached.Store(false)

	reply := appendOpHeader(make([]byte, 0, opHdrLen+devStructLen), opRepImport, stOK)
	reply = append(reply, deviceStruct()...)
	if writeMsg(conn, reply) != nil {
		return
	}
	conn.SetReadDeadline(time.Time{})
	s := &session{conn: conn, receive: srv.receive, reply: srv.reply}
	s.run()
}

func writeMsg(conn net.Conn, b []byte) error {
	conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err := conn.Write(b)
	return err
}

// session is the URB phase of one attached client. Only its connection
// goroutine touches it, so it needs no locking.
type session struct {
	conn       net.Conn
	receive    func([]byte)
	reply      func() []byte
	configured bool
	out        []byte      // device output not yet returned to the host
	pending    []pendingIn // bulk IN requests waiting for output, oldest first
	inbuf      []byte      // scratch for OUT payloads, reused between URBs
	wbuf       []byte      // scratch for RET_* messages
}

type pendingIn struct {
	seq, length uint32
}

func (s *session) run() {
	hdr := make([]byte, urbHdrLen)
	for {
		if _, err := io.ReadFull(s.conn, hdr); err != nil {
			return
		}
		var err error
		switch be32(hdr[0:4]) {
		case urbCmdSubmit:
			err = s.submit(hdr)
		case urbCmdUnlink:
			err = s.unlink(hdr)
		default:
			err = errProtocol
		}
		if err != nil {
			return
		}
	}
}

func (s *session) submit(hdr []byte) error {
	seq, devid := be32(hdr[4:8]), be32(hdr[8:12])
	dir, ep := be32(hdr[12:16]), be32(hdr[16:20])
	length := be32(hdr[24:28])
	if be32(hdr[32:36]) != noPacketCount || length > maxTransfer {
		return errProtocol
	}
	if dir != dirOut && dir != dirIn {
		return errProtocol
	}
	var payload []byte
	if dir == dirOut && length > 0 {
		payload = s.buffer(int(length))
		if _, err := io.ReadFull(s.conn, payload); err != nil {
			return err
		}
	}
	if devid != devID {
		return s.retSubmit(seq, errNoDev, 0, nil)
	}
	switch {
	case ep == 0:
		return s.control(seq, dir, hdr[40:48], length)
	case dir == dirOut && ep == epOut:
		return s.bulkOut(seq, payload)
	case dir == dirIn && ep == epIn:
		return s.bulkIn(seq, length)
	}
	return s.retSubmit(seq, errPipe, 0, nil)
}

func (s *session) control(seq, dir uint32, setup []byte, length uint32) error {
	if (setup[0]&0x80 != 0) != (dir == dirIn) {
		return s.retSubmit(seq, errPipe, 0, nil)
	}
	data, ok, err := s.handleControl(setup)
	if err != nil {
		return err
	}
	if !ok {
		return s.retSubmit(seq, errPipe, 0, nil)
	}
	if dir == dirOut {
		return s.retSubmit(seq, 0, length, nil)
	}
	if uint32(len(data)) > length {
		data = data[:length]
	}
	return s.retSubmit(seq, 0, uint32(len(data)), data)
}

func (s *session) bulkOut(seq uint32, payload []byte) error {
	if !s.configured {
		return s.retSubmit(seq, errPipe, 0, nil)
	}
	if len(payload) > 0 {
		s.receive(payload)
		if r := s.reply(); len(r) > 0 {
			if len(s.out)+len(r) > maxTransfer {
				return errProtocol
			}
			s.out = append(s.out, r...)
		}
	}
	if err := s.retSubmit(seq, 0, uint32(len(payload)), nil); err != nil {
		return err
	}
	return s.flush()
}

func (s *session) bulkIn(seq, length uint32) error {
	switch {
	case !s.configured:
		return s.retSubmit(seq, errPipe, 0, nil)
	case length == 0:
		return s.retSubmit(seq, 0, 0, nil)
	case len(s.out) > 0:
		return s.sendIn(seq, length)
	case len(s.pending) >= maxPendingIn:
		return s.retSubmit(seq, errBusy, 0, nil)
	}
	s.pending = append(s.pending, pendingIn{seq: seq, length: length})
	return nil
}

// sendIn completes one IN request with up to length bytes of queued output.
func (s *session) sendIn(seq, length uint32) error {
	n := min(int(length), len(s.out))
	data := s.out[:n]
	s.out = s.out[n:]
	if len(s.out) == 0 {
		s.out = nil
	}
	return s.retSubmit(seq, 0, uint32(n), data)
}

// flush hands queued output to parked IN requests, oldest first.
func (s *session) flush() error {
	for len(s.pending) > 0 && len(s.out) > 0 {
		p := s.pending[0]
		s.pending = slices.Delete(s.pending, 0, 1)
		if err := s.sendIn(p.seq, p.length); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) cancelPending() error {
	for _, p := range s.pending {
		if err := s.retSubmit(p.seq, errConnReset, 0, nil); err != nil {
			return err
		}
	}
	s.pending = nil
	return nil
}

func (s *session) unlink(hdr []byte) error {
	seq, devid, target := be32(hdr[4:8]), be32(hdr[8:12]), be32(hdr[20:24])
	if devid != devID {
		return s.send(urbRetUnlink, seq, errNoDev, 0, nil)
	}
	for i, p := range s.pending {
		if p.seq != target {
			continue
		}
		s.pending = slices.Delete(s.pending, i, i+1)
		if err := s.retSubmit(p.seq, errConnReset, 0, nil); err != nil {
			return err
		}
		return s.send(urbRetUnlink, seq, errConnReset, 0, nil)
	}
	return s.send(urbRetUnlink, seq, 0, 0, nil)
}

func (s *session) retSubmit(seq uint32, status int32, actual uint32, data []byte) error {
	return s.send(urbRetSubmit, seq, status, actual, data)
}

// send writes one RET_* message as a single write. actual is only meaningful for RET_SUBMIT.
func (s *session) send(cmd, seq uint32, status int32, actual uint32, data []byte) error {
	b := append(s.wbuf[:0], zeroURB[:]...)
	putURBHeader(b, cmd, seq, 0, 0, 0)
	binary.BigEndian.PutUint32(b[20:], uint32(status))
	binary.BigEndian.PutUint32(b[24:], actual)
	b = append(b, data...)
	s.wbuf = b
	return writeMsg(s.conn, b)
}

// buffer returns an n-byte scratch slice, growing the reusable buffer if needed.
func (s *session) buffer(n int) []byte {
	if cap(s.inbuf) < n {
		s.inbuf = make([]byte, n)
	}
	return s.inbuf[:n]
}
