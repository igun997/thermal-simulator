package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"thermal-simulator/internal/bluetooth"
	"time"
)

func TestFragmentedCommands(t *testing.T) {
	var jobs [][]byte
	s := newStream(time.Hour, func(b []byte) { jobs = append(jobs, b) })
	defer s.close()
	// Both status and cut bytes appear inside a raster payload.
	first := []byte("\x1b@ABC\x1dv0\x00\x06\x00\x01\x00\x10\x04\x01\x1dV\x00\x1dVA\x03")
	second := []byte("XYZ\x1dV\x00")
	for _, v := range bytes.Join([][]byte{first, second}, nil) {
		if r := s.feed([]byte{v}); len(r) != 0 {
			t.Fatalf("unexpected reply %x", r)
		}
	}
	if len(jobs) != 2 || !bytes.Equal(jobs[0], first) || !bytes.Equal(jobs[1], second) {
		t.Fatalf("split: %q", jobs)
	}
	p := render(first, 58)
	if p.text != "ABC\n" || p.img.Bounds().Dx() != 384 || !strings.Contains(p.trace, "Raster") {
		t.Fatalf("%q %s", p.text, p.trace)
	}
}

func TestTCPStatusIdleAndClose(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	jobs := make(chan string, 3)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			readPrinter(ctx, c, newStream(60*time.Millisecond, func(b []byte) { jobs <- string(b) }))
		}
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	io.WriteString(c, "\x10\x04")
	io.WriteString(c, "\x01\x10\x04\x04\x1dr\x01")
	var reply [3]byte
	if _, err = io.ReadFull(c, reply[:]); err != nil || reply != [3]byte{0x16, 0x12, 0} {
		t.Fatalf("%x %v", reply, err)
	}
	for _, want := range []string{"idle", "close"} {
		io.WriteString(c, want)
		if want == "close" {
			c.Close()
		}
		select {
		case got := <-jobs:
			if got != want {
				t.Errorf("got %q want %q", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no receipt")
		}
	}
}

func TestBinaryAndStar(t *testing.T) {
	p := render([]byte("\x1b@\x1b\x1da\x01Star\x1b\x64\x02"), 80)
	if p.text != "Star\n" || !strings.Contains(p.trace, "Cut") || p.img.Bounds().Dx() != 576 {
		t.Fatalf("%q %s", p.text, p.trace)
	}
	p = render([]byte("\x1b@\x1bt\x10\x80\n\x1dv0\x00\xff\xff\xff\xff"), 58)
	if !strings.Contains(p.trace, "Incomplete") || p.text != "€\n" {
		t.Fatalf("%q %s", p.text, p.trace)
	}
}

func TestSpoolRoundTrip(t *testing.T) {
	dir := t.TempDir()
	h, err := openHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("a\x00\x1dV\x01")
	h.save("USB", raw)
	h, err = openHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	items := h.list()
	if len(items) != 1 || items[0].Source != "USB" {
		t.Fatalf("history: %v", items)
	}
	ui := dashboard(h, 58, nil, "", nil)
	w := httptest.NewRecorder()
	ui.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/jobs/"+items[0].ID+"/raw", nil))
	if !bytes.Equal(raw, w.Body.Bytes()) {
		t.Fatalf("round trip: %q", w.Body.Bytes())
	}
	if err := send(context.Background(), "usb", dir+"/missing", 1, raw); err == nil || !os.IsNotExist(err) {
		t.Fatalf("should not create device: %v", err)
	}
}

func TestBluetoothControlsNeedHeader(t *testing.T) {
	h, err := openHistory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ui := dashboard(h, 58, nil, "", &bluetooth.Controller{})
	for _, path := range []string{"/bt/adapter", "/bt/device"} {
		for _, header := range []string{"", "sample"} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"discoverable":true}`))
			if header != "" {
				req.Header.Set("X-Thermal", header)
			}
			w := httptest.NewRecorder()
			ui.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden {
				t.Errorf("%s with header %q: status %d, want 403", path, header, w.Code)
			}
		}
	}
}
