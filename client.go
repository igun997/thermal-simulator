package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"image/png"
	"io"
	"net"
	"os"
	"time"

	"thermal-simulator/internal/bluetooth"
)

func sample() []byte {
	return []byte("\x1b@\x1ba\x01\x1bE\x01\x1d!\x11KOPI SORE\n\x1d!\x00\x1bE\x00Jl. Merdeka 17, Bandung\n" +
		"\n\x1ba\x00No. 0042        Kasir: Dita\n--------------------------------\n" +
		"2  Kopi susu              36.000\n1  Roti bakar             16.000\n--------------------------------\n" +
		"\x1bE\x01TOTAL                  Rp 52.000\n\x1bE\x00Tunai                     60.000\nKembali                    8.000\n\n" +
		"\x1ba\x01\x1d(k\x07\x001P00042\x1d(k\x03\x001Q0\nTerima kasih!\n\n\n\x1dV\x00")
}

func input(path string) ([]byte, error) {
	if path == "" {
		return sample(), nil
	}
	f := os.Stdin
	if path != "-" {
		var err error
		f, err = os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
	}
	b, err := io.ReadAll(io.LimitReader(f, maxJob+1))
	if len(b) > maxJob {
		return nil, errors.New("input exceeds 4 MiB")
	}
	return b, err
}

func send(ctx context.Context, kind, address string, channel int, data []byte) error {
	var w io.WriteCloser
	var err error
	switch kind {
	case "tcp":
		c, e := new(net.Dialer).DialContext(ctx, "tcp", address)
		if e != nil {
			return e
		}
		if until, ok := ctx.Deadline(); ok {
			c.SetWriteDeadline(until)
		}
		w = c
	case "bt":
		w, err = bluetooth.Dial(ctx, address, channel)
	case "usb":
		info, e := os.Stat(address)
		if e != nil {
			return e
		}
		if info.Mode()&os.ModeCharDevice == 0 {
			return fmt.Errorf("%s is not a character device", address)
		}
		w, err = os.OpenFile(address, os.O_WRONLY, 0)
	default:
		return fmt.Errorf("unknown transport %s", kind)
	}
	if err != nil {
		return err
	}
	_, err = io.Copy(w, bytes.NewReader(data))
	closeErr := w.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func sendCommand(args []string) error {
	f := flag.NewFlagSet("send", flag.ContinueOnError)
	tcp := f.String("tcp", "", "printer HOST:PORT (default 127.0.0.1:9100)")
	bt := f.String("bt", "", "paired Bluetooth Classic printer MAC")
	channel := f.Int("channel", 1, "printer RFCOMM channel")
	usb := f.String("usb", "", "usblp device, e.g. /dev/usb/lp0")
	file := f.String("file", "", "raw file or - for stdin; omit for a sample receipt")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("use -file PATH to send a raw file")
	}
	kind, address := "", ""
	for k, v := range map[string]string{"tcp": *tcp, "bt": *bt, "usb": *usb} {
		if v != "" {
			if kind != "" {
				return errors.New("choose only one of -tcp, -bt, -usb")
			}
			kind, address = k, v
		}
	}
	if kind == "" {
		kind, address = "tcp", defaultTCP
	}
	b, err := input(*file)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err = send(ctx, kind, address, *channel, b); err != nil {
		return err
	}
	fmt.Printf("Sent %d bytes via %s to %s\n", len(b), kind, address)
	return nil
}

func export(w io.Writer, raw []byte, paper int, format string) error {
	switch format {
	case "raw":
		_, err := w.Write(raw)
		return err
	case "hex":
		d := hex.Dumper(w)
		if _, err := d.Write(raw); err != nil {
			return err
		}
		return d.Close()
	case "png", "text", "trace":
		p := render(raw, paper)
		if format == "png" {
			return png.Encode(w, p.img)
		}
		if format == "trace" {
			_, err := io.WriteString(w, p.trace)
			return err
		}
		_, err := io.WriteString(w, p.text)
		return err
	default:
		return errors.New("format must be text, trace, hex, raw or png")
	}
}
func parseCommand(args []string) error {
	f := flag.NewFlagSet("parse", flag.ContinueOnError)
	format := f.String("format", "text", "text, trace, hex, raw or png")
	paper := f.Int("paper", 58, "58 or 80 mm")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 1 || (*paper != 58 && *paper != 80) {
		return errors.New("usage: thermal-sim parse [-paper 58|80] [-format text|trace|hex|png|raw] FILE|- ")
	}
	b, err := input(f.Arg(0))
	if err != nil {
		return err
	}
	return export(os.Stdout, b, *paper, *format)
}
