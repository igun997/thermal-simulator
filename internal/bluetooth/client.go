package bluetooth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// defaultConnectTimeout bounds Dial when ctx has no deadline.
	defaultConnectTimeout = 30 * time.Second
	// defaultWriteTimeout bounds each Write when ctx has no deadline.
	defaultWriteTimeout = 30 * time.Second
	// pollSlice is how often a blocked connect re-checks ctx.
	pollSlice = 50 * time.Millisecond
)

// Dial opens an RFCOMM connection to the device at address (MAC, e.g.
// "AA:BB:CC:DD:EE:FF") on channel, bypassing BlueZ profiles. The device must
// already be paired and listening on that channel.
//
// ctx's deadline bounds the connect. Its deadline and cancellation also bound
// every Write on the returned connection: once it expires, writes fail. Without
// a deadline, connect and each write are limited to 30 seconds.
func Dial(ctx context.Context, address string, channel int) (io.WriteCloser, error) {
	if err := checkChannel(channel); err != nil {
		return nil, err
	}
	mac, err := parseMAC(address)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("bluetooth: dial %s: %w", address, err)
	}
	fd, err := unix.Socket(unix.AF_BLUETOOTH, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.BTPROTO_RFCOMM)
	if err != nil {
		return nil, fmt.Errorf("bluetooth: open RFCOMM socket: %w", err)
	}
	if err := connect(ctx, fd, mac, channel); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("bluetooth: dial %s channel %d: %w", address, channel, err)
	}
	return newRFCOMMConn(ctx, fd), nil
}

// connect starts a non-blocking connect and waits for it in short poll slices,
// so that ctx cancellation and the deadline are honoured.
func connect(ctx context.Context, fd int, mac [6]byte, channel int) error {
	deadline := ctxDeadline(ctx, defaultConnectTimeout)
	err := unix.Connect(fd, &unix.SockaddrRFCOMM{Addr: bdaddr(mac), Channel: uint8(channel)})
	if err == nil {
		return nil
	}
	if !errors.Is(err, unix.EINPROGRESS) {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("connect timed out: %w", context.DeadlineExceeded)
		}
		pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
		n, err := unix.Poll(pfd, int(min(remaining, pollSlice).Milliseconds()))
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return err
		}
		if n == 0 {
			continue
		}
		soErr, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR)
		if err != nil {
			return err
		}
		if soErr != 0 {
			return unix.Errno(soErr)
		}
		return nil
	}
}

// rfcommConn wraps a connected, non-blocking RFCOMM socket. The os.File
// registers with the runtime poller, so deadlines and Close interrupt blocked
// writes.
type rfcommConn struct {
	f   *os.File
	ctx context.Context
}

func newRFCOMMConn(ctx context.Context, fd int) *rfcommConn {
	return &rfcommConn{f: os.NewFile(uintptr(fd), "rfcomm"), ctx: ctx}
}

// Write sends p. It fails with context.DeadlineExceeded or context.Canceled
// once ctx is done; without a ctx deadline each call is capped at 30 seconds.
func (c *rfcommConn) Write(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, fmt.Errorf("bluetooth: write: %w", err)
	}
	_, hasDeadline := c.ctx.Deadline()
	if err := c.f.SetWriteDeadline(ctxDeadline(c.ctx, defaultWriteTimeout)); err != nil {
		return 0, fmt.Errorf("bluetooth: write: %w", err)
	}
	// Cancellation must interrupt a write that is already blocked.
	stop := context.AfterFunc(c.ctx, func() {
		_ = c.f.SetWriteDeadline(time.Now())
	})
	defer stop()

	n, err := c.f.Write(p)
	if err == nil {
		return n, nil
	}
	if ctxErr := c.ctx.Err(); ctxErr != nil {
		return n, fmt.Errorf("bluetooth: write: %w", ctxErr)
	}
	if hasDeadline && errors.Is(err, os.ErrDeadlineExceeded) {
		return n, fmt.Errorf("bluetooth: write: %w", context.DeadlineExceeded)
	}
	return n, fmt.Errorf("bluetooth: write: %w", err)
}

// Close releases the socket. A Write blocked on it returns an error.
func (c *rfcommConn) Close() error {
	return c.f.Close()
}
