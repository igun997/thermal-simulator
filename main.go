package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"thermal-simulator/internal/bluetooth"
	"thermal-simulator/internal/usbip"
)

const defaultTCP = "127.0.0.1:9100"
const usage = `thermal-sim: Linux receipt printer simulator

  thermal-sim serve [-tcp 127.0.0.1:9100] [-bt 1] [-usb] [-paper 58|80]
  thermal-sim send [-tcp HOST:PORT | -bt MAC -channel 1 | -usb /dev/usb/lp0] [-file FILE|-]
  thermal-sim parse [-format text|png|trace|raw|hex] FILE|-

No arguments starts the simulator. Use COMMAND -h for all options.
USB/IP: sudo modprobe vhci-hcd; sudo modprobe usblp; sudo usbip attach -r 127.0.0.1 -b 1-1
CUPS raw queue: sudo lpadmin -p ThermalSim -E -v socket://127.0.0.1:9100 -m raw`

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"serve"}
	}
	var err error
	switch args[0] {
	case "serve":
		err = serve(args[1:])
	case "send":
		err = sendCommand(args[1:])
	case "parse":
		err = parseCommand(args[1:])
	case "help", "-h", "--help":
		fmt.Println(usage)
	default:
		err = errors.New(usage)
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Fatal(err)
	}
}

func serve(args []string) error {
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	tcp := f.String("tcp", defaultTCP, "raw TCP listen address; empty disables")
	web := f.String("web", "127.0.0.1:8080", "local dashboard address; empty disables")
	bt := f.Int("bt", 0, "register Bluetooth Classic SPP channel 1-30 with BlueZ (0 disables)")
	usb := f.Bool("usb", false, "export USB printer 1-1 via USB/IP on 127.0.0.1:3240")
	gadget := f.String("gadget", "", "USB device-mode endpoint, e.g. /dev/g_printer0")
	paper := f.Int("paper", 58, "paper width: 58 or 80 mm")
	idle := f.Duration("idle", 1200*time.Millisecond, "complete a receipt after this much silence")
	dir := f.String("dir", filepath.Join(cache, "thermal-sim", "jobs"), "dedicated spool, retains the last 100 receipts")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || (*paper != 58 && *paper != 80) || *idle <= 0 || *bt < 0 || *bt > 30 {
		return errors.New("invalid option; see thermal-sim serve -h")
	}
	if *tcp == "" && *bt == 0 && !*usb && *gadget == "" {
		return errors.New("enable at least one printer transport")
	}
	h, err := openHistory(*dir)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var listeners []io.Closer
	var wg sync.WaitGroup
	failures := make(chan error, 4)
	defer func() {
		stop()
		for _, l := range listeners {
			l.Close()
		}
		wg.Wait()
	}()
	spawn := func(run func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := run(); err != nil && ctx.Err() == nil {
				failures <- err
			}
		}()
	}
	listen := func(address string) (net.Listener, error) {
		l, e := net.Listen("tcp", address)
		if e == nil {
			listeners = append(listeners, l)
		}
		return l, e
	}
	streamFor := func(source string) *stream { return newStream(*idle, func(b []byte) { h.save(source, b) }) }
	endpoints := []string{}
	target := ""
	if *tcp != "" {
		l, err := listen(*tcp)
		if err != nil {
			return err
		}
		addr := l.Addr().(*net.TCPAddr)
		target = addr.String()
		if addr.IP.IsUnspecified() {
			target = net.JoinHostPort("127.0.0.1", fmt.Sprint(addr.Port))
		}
		endpoints = append(endpoints, "TCP/IP  "+l.Addr().String())
		spawn(func() error {
			slots := make(chan struct{}, 32)
			for {
				c, e := l.Accept()
				if e != nil {
					return e
				}
				select {
				case slots <- struct{}{}:
					spawn(func() error { defer func() { <-slots }(); readPrinter(ctx, c, streamFor("TCP")); return nil })
				default:
					c.Close()
				}
			}
		})
	}
	var control *bluetooth.Controller
	if *bt != 0 {
		control, err = bluetooth.NewController()
		if err != nil {
			return fmt.Errorf("BlueZ: %w", err)
		}
		listeners = append(listeners, control)
		l, err := bluetooth.Listen(*bt, func(peer string, c io.ReadWriteCloser) {
			log.Printf("Bluetooth connected: %s", peer)
			readPrinter(ctx, c, streamFor("Bluetooth"))
		})
		if err != nil {
			return fmt.Errorf("BlueZ SPP: %w", err)
		}
		listeners = append(listeners, l)
		endpoints = append(endpoints, fmt.Sprintf("Bluetooth  SPP %d", *bt))
	}
	if *usb {
		l, err := listen("127.0.0.1:3240")
		if err != nil {
			return err
		}
		endpoints = append(endpoints, "USB/IP  1-1")
		spawn(func() error {
			s := streamFor("USB")
			defer s.close()
			var reply []byte
			return usbip.Serve(ctx, l, func(data []byte) { reply = s.feed(data) }, func() []byte { b := reply; reply = nil; return b })
		})
	}
	if *gadget != "" {
		dev, err := os.OpenFile(*gadget, os.O_RDWR|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		info, err := dev.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			dev.Close()
			return errors.New("-gadget needs a USB printer character device")
		}
		endpoints = append(endpoints, "USB  "+*gadget)
		spawn(func() error { readPrinter(ctx, dev, streamFor("USB")); return errors.New("USB gadget disconnected") })
	}
	if *web != "" {
		l, err := listen(*web)
		if err != nil {
			return err
		}
		if !l.Addr().(*net.TCPAddr).IP.IsLoopback() {
			return errors.New("dashboard must listen on loopback; use -tcp for LAN printing")
		}
		server := &http.Server{Handler: dashboard(h, *paper, endpoints, target, control), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 45 * time.Second, WriteTimeout: 20 * time.Second}
		listeners = append(listeners, server)
		spawn(func() error { return server.Serve(l) })
		log.Printf("Preview: http://%s", l.Addr())
	}
	for _, e := range endpoints {
		log.Print(e)
	}
	log.Printf("Spool: %s", *dir)
	select {
	case <-ctx.Done():
		return nil
	case e := <-failures:
		return e
	}
}
