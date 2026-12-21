package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"sync"
	"time"
)

const maxJob = 4 << 20

type stream struct {
	mu                        sync.Mutex
	idle                      time.Duration
	timer                     *time.Timer
	last                      time.Time
	save                      func([]byte)
	data                      []byte
	scanned                   int
	star, printable, dropping bool
}

func newStream(idle time.Duration, save func([]byte)) *stream { return &stream{idle: idle, save: save} }

func (s *stream) feed(chunk []byte) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = time.Now()
	if s.timer == nil {
		s.timer = time.AfterFunc(s.idle, s.expire)
	} else {
		s.timer.Reset(s.idle)
	}
	if s.dropping {
		return nil
	}
	if len(s.data)+len(chunk) > maxJob {
		log.Printf("receipt exceeds %d bytes; ignoring until idle", maxJob)
		s.data = nil
		s.dropping = true
		return nil
	}
	s.data = append(s.data, chunk...)
	var replies []byte
	for s.scanned < len(s.data) {
		b := s.data[s.scanned:]
		n, kind := command(b, s.star)
		if n > len(b) {
			break
		}
		if kind == "Query" {
			replies = append(replies, status(b[:n])...)
			if s.scanned == 0 {
				s.data = b[n:]
				continue
			}
		} else if kind != "Control" {
			s.printable = true
		}
		if kind == "Star align" {
			s.star = true
		}
		s.scanned += n
		if kind == "Cut" {
			s.save(s.data[:s.scanned:s.scanned])
			s.data = s.data[s.scanned:]
			s.scanned = 0
			s.printable = false
		}
	}
	if len(s.data) == 0 {
		s.data = nil
	}
	return replies
}

func (s *stream) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if remain := s.idle - time.Since(s.last); remain > 0 {
		s.timer.Reset(remain)
		return
	}
	s.flush()
}
func (s *stream) flush() {
	if !s.dropping && (s.printable || s.scanned < len(s.data)) {
		s.save(s.data)
	}
	s.data = nil
	s.scanned = 0
	s.printable = false
	s.dropping = false
}
func (s *stream) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
	}
	s.last = time.Time{}
	s.flush()
}

func readPrinter(ctx context.Context, c io.ReadWriteCloser, s *stream) {
	defer s.close()
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	buf := make([]byte, 32768)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			if reply := s.feed(buf[:n]); len(reply) > 0 {
				if tc, ok := c.(net.Conn); ok {
					tc.SetWriteDeadline(time.Now().Add(5 * time.Second))
				}
				if _, e := c.Write(reply); e != nil {
					log.Print(e)
					return
				}
			}
		}
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, io.EOF) {
				log.Print(err)
			}
			return
		}
	}
}
