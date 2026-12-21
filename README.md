# thermal-sim

A virtual ESC/POS thermal receipt printer for Linux, written in Go. Point a POS app, a
printing library or a test script at it over **TCP/IP, USB or Bluetooth**, and see exactly
what would have come out of the printer, with no paper, no hardware and no ink.

It is a Go rebuild of [mertizci/thermal-printer-simulator](https://github.com/mertizci/thermal-printer-simulator),
which is a macOS-only Swift app. This version targets Linux and drops the macOS-specific
parts (CUPS auto-install, DHCP bridge, menu bar app).

## What problem this solves

Developing software that prints receipts normally means owning the printer: every layout
tweak, every ESC/POS command, every "does the cut land in the right place" question needs
a real device with paper loaded. That does not scale to a team, does not run in CI, and
makes bugs hard to reproduce.

`thermal-sim` stands in for the printer. It speaks the same transports a real printer
does, answers the status queries that POS software waits for, captures the byte stream,
and renders it as a receipt image you can inspect.

Typical uses:

- **Develop and debug a POS / receipt app** without a printer on your desk.
- **Check the byte stream** your code produces: see each ESC/POS command decoded, with
  offsets, next to the hex.
- **Test each transport** your app supports (a network printer, a USB printer, a Bluetooth
  printer) from one Linux machine.
- **Regression-test receipts in CI**: send a job, compare the rendered PNG or extracted text.
- **Test a real printer** from the command line with the `send` command, using the same raw
  bytes you captured from the simulator.

## How it works

```
  POS app / script                                   thermal-sim
 ┌──────────────┐   TCP :9100          ┌────────────────────────────────────┐
 │              │ ───────────────────▶ │ stream framer                      │
 │  ESC/POS     │   USB (USB/IP) 1-1   │  - splits the byte stream into jobs│   ┌───────────────┐
 │  bytes       │ ───────────────────▶ │  - answers status queries          │──▶│ spool (raw    │
 │              │   Bluetooth SPP      │  - never scans inside raw payloads │   │ .bin per job) │
 └──────────────┘ ───────────────────▶ └────────────────────────────────────┘   └──────┬────────┘
                                                                                        │
                                                         renderer (58/80 mm) ◀──────────┘
                                                         PNG · text · command trace · hex
                                                                  │
                                                      dashboard http://127.0.0.1:8080
```

1. **Receive.** Each transport hands raw bytes to the same stream framer.
2. **Frame.** A receipt ends at a paper cut. If the app never cuts, it ends after a short
   silence (`-idle`, default 1.2 s) or when the connection closes. Command lengths are
   respected, so a `0x1D 0x56` byte pair inside an image or barcode payload is not mistaken
   for a cut.
3. **Answer.** Queries a real printer answers (`DLE EOT`, `GS r`, `GS I`, `GS a`, Star
   status) get a healthy, online, paper-present reply. Many POS libraries refuse to print
   to a printer that stays silent.
4. **Store.** Every job is saved byte-for-byte (the last 100 are kept, files are mode
   `0600`), so you can replay or diff them later.
5. **Render.** The decoder turns the bytes into an image at 384 dots (58 mm) or 576 dots
   (80 mm), plus extracted text and a per-command trace.

## Quick start

Requires Go 1.23+ and Linux.

```sh
go build -o thermal-sim .
./thermal-sim serve                 # TCP on 127.0.0.1:9100, dashboard on http://127.0.0.1:8080
./thermal-sim send                  # print a sample receipt to the simulator
```

Open the dashboard: the receipt shows up immediately. The **Uji cetak TCP** button prints
the same sample through the real TCP path. The dashboard UI is in Indonesian.

If port 8080 is taken, use `-web 127.0.0.1:PORT`.

## Transports

### TCP/IP

```sh
./thermal-sim serve -tcp 0.0.0.0:9100       # listen on the LAN
```

Print to `socket://HOST:9100`, or JetDirect-style raw port 9100 in any POS software.
For CUPS: `sudo lpadmin -p ThermalSim -E -v socket://127.0.0.1:9100 -m raw`. Up to 32
concurrent connections.

### USB (via USB/IP)

Linux can only act as a USB *host* on a normal PC, so a virtual USB printer is exported
over USB/IP and attached back to the same (or another) machine by the kernel:

```sh
./thermal-sim serve -usb
sudo modprobe vhci-hcd usblp
usbip list -r 127.0.0.1                        # shows busid 1-1
sudo usbip attach -r 127.0.0.1 -b 1-1          # a /dev/usb/lp0 device appears
echo -e 'hello\n\x1dV\x00' | sudo tee /dev/usb/lp0 > /dev/null
```

The server needs no root. Only the `modprobe` and `attach` steps do. The device is a
bidirectional printer-class device (07/01/02) that answers the `GET_DEVICE_ID` and
`GET_PORT_STATUS` requests `usblp` makes. Placeholder VID/PID is `1d6b:0104`.

For boards with a USB device controller (Raspberry Pi, etc.), `-gadget /dev/g_printer0`
reads from a real `g_printer` gadget instead.

### Bluetooth (Classic SPP / RFCOMM)

```sh
./thermal-sim serve -bt 1
```

Registers a Serial Port Profile service with BlueZ over D-Bus on RFCOMM channel 1-30.
Needs `bluetoothd`, a powered adapter, and access to the system D-Bus. The sending device
must be paired and trusted (authentication is required, the adapter settings are not
changed). Bluetooth LE is not supported.

You can combine transports: `./thermal-sim serve -tcp 0.0.0.0:9100 -usb -bt 1`.

## Test a real printer

`send` writes raw bytes to a real device, which is handy for comparing a physical printout
with the simulator's rendering of the same job:

```sh
./thermal-sim send -tcp 192.168.1.50:9100
./thermal-sim send -bt AA:BB:CC:DD:EE:FF -channel 1     # printer must be paired
./thermal-sim send -usb /dev/usb/lp0 -file receipt.bin
```

`-file -` reads stdin; with no `-file` it sends a built-in sample receipt (title, items,
totals, QR code, cut). Connections time out after 10 s.

## Decode a captured job offline

```sh
./thermal-sim parse -format png  job.bin > job.png      # also: text, trace, hex, raw
./thermal-sim parse -paper 80 -format trace job.bin
```

The `trace` output lists every command with its byte offset, e.g. `000008  Size  1d 21 11`.
Unknown commands are logged and skipped, not fatal.

## Dashboard

Runs on loopback only (`-web`, default `127.0.0.1:8080`; requests with a non-loopback Host
are refused, and only same-origin requests with a custom header can trigger a test print or
change Bluetooth settings).

- Live list of received jobs with source (TCP / Bluetooth / USB), time and size.
- Receipt preview, with PNG and RAW download.
- Inspector tabs: **Perintah** (decoded command trace), **Teks** (extracted text), **Hex**.
- **Bluetooth panel** (shown when `-bt` is on), talking to BlueZ over D-Bus:
  - switches for *discoverable*, *accepting new pairings*, and *auto-approve pairing*;
  - rename the PC as other devices see it;
  - device list with Paired / Trusted / Connected state, and Trust, Disconnect, Forget buttons;
  - **Scan** (20 s) and **Pair** to start pairing from the PC side;
  - a hint when the adapter's class is "computer" instead of "printer" (setting the class
    needs root: `sudo btmgmt class 6 128`).

  *Auto-approve pairing* registers a BlueZ agent that confirms pairing requests and authorizes
  **only** the Serial Port service (never file transfer, phonebook or audio). Anyone nearby
  can pair while it is on, so turn it off when done. It is off by default and removed when
  the simulator exits.

## Supported commands

| Area | Commands |
|---|---|
| Text | printable text, UTF-8 or code pages (437, 850, 852, 858, 860, 863, 865, 866, 1252) via `ESC t` |
| Style | bold, underline, invert, font A/B, double width/height (`GS !`, `ESC !`), alignment, line spacing, left margin, absolute/relative position |
| Paper | feed lines / dots, cut (`GS V`, `ESC i/m`, Star `ESC d`), cash drawer pulses |
| Graphics | raster `GS v 0`, column bit image `ESC *` |
| Codes | QR (`GS ( k`), EAN, Code 39, Code 128 (sets A/B/C), HRI text |
| Status | `DLE EOT`, `GS r`, `GS I`, `GS a`, Star ASB and `ESC ACK SOH` |

## Limits and known gaps

- One receipt is capped at 4 MiB, and the preview at 16384 dots tall. The raw job is still
  saved when the preview is truncated.
- Only the commands above are rendered. Others (PDF417, user-defined characters, Star
  graphics modes, etc.) are traced and skipped. Fonts are an approximation with a bundled
  monospace face, so glyph shapes differ from a real printer.
- Status replies are always "healthy". There is no fault simulation (paper out, offline).
- USB/IP does not support isochronous transfers, and one client can attach at a time.
- No CUPS queue is installed automatically; create a raw queue manually as shown above.
- Bluetooth `send` is write-only and does not read printer replies. Bluetooth and USB
  attach paths need real hardware or root and are covered by unit tests only.

## Project layout

| Path | Purpose |
|---|---|
| `main.go` | CLI, `serve` lifecycle, listeners |
| `stream.go`, `commands.go` | Job framing, command lengths, status replies |
| `render.go` | ESC/POS renderer (image, text, trace) |
| `history.go` | On-disk spool of raw jobs |
| `dashboard.go`, `web/` | Local web UI |
| `client.go` | `send` and `parse` |
| `internal/usbip/` | USB/IP server and virtual printer device |
| `internal/bluetooth/` | BlueZ SPP server and RFCOMM client |

## Development

```sh
go vet ./... && go test -race ./...
```

## Credits

The idea and feature set come from
[mertizci/thermal-printer-simulator](https://github.com/mertizci/thermal-printer-simulator)
(MIT). This is an independent Go implementation; no code was copied. Printer vendor and
product names belong to their owners.
