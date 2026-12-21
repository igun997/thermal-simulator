# thermal-sim

Simulator printer thermal ESC/POS untuk Linux, ditulis ulang dalam Go dari
[mertizci/thermal-printer-simulator](https://github.com/mertizci/thermal-printer-simulator).
Aplikasi POS mengirim byte ke printer virtual. Struk di-render, tiap job disimpan sebagai
byte asli, dan bisa diunduh sebagai PNG atau RAW.

```sh
go build -o thermal-sim .
./thermal-sim serve -usb -bt 1      # TCP 127.0.0.1:9100 + USB/IP + Bluetooth, dashboard di http://127.0.0.1:8080
./thermal-sim send                  # kirim struk contoh ke simulator
./thermal-sim parse -format png job.bin > job.png
```

`serve` tanpa flag hanya membuka TCP dan dashboard. Dashboard hanya menerima akses loopback
dan menyimpan 100 struk terakhir di `~/.cache/thermal-sim/jobs`.

## Simulator (menerima cetak)

| Transport | Cara |
|---|---|
| TCP/IP | `serve -tcp 0.0.0.0:9100` lalu cetak ke `socket://IP:9100` (CUPS raw: `lpadmin -p ThermalSim -E -v socket://127.0.0.1:9100 -m raw`) |
| USB | `serve -usb`, lalu `sudo modprobe vhci-hcd usblp && sudo usbip attach -r 127.0.0.1 -b 1-1`. Printer muncul sebagai `/dev/usb/lp0` |
| Bluetooth | `serve -bt 1`. Printer harus dipair dan di-trust oleh perangkat pengirim (`RequireAuthentication`). Butuh `bluetoothd` dan akses D-Bus system |
| USB gadget | `serve -gadget /dev/g_printer0` untuk board dengan UDC (Raspberry Pi dsb.) |

USB/IP adalah satu-satunya cara membuat printer USB virtual di PC tanpa UDC. Port USB host
tidak bisa berperan sebagai perangkat.

## Mengetes printer fisik

```sh
./thermal-sim send -tcp 192.168.1.50:9100
./thermal-sim send -bt AA:BB:CC:DD:EE:FF -channel 1   # printer sudah dipair
./thermal-sim send -usb /dev/usb/lp0 -file receipt.bin
```

## Cakupan ESC/POS

Teks, code page, bold, underline, ukuran, rata teks, invert, feed, cut, raster `GS v 0`,
bit image `ESC *`, QR `GS ( k`, barcode EAN/Code39/Code128, serta balasan status
(`DLE EOT`, `GS r`, `GS I`, `GS a`). Perintah Star dasar (`ESC GS a`, `ESC d`, status ASB) dikenali.
Perintah yang tidak dikenal dicatat di tab Perintah dan dilewati.

Batas: satu struk maksimal 4 MiB, tinggi pratinjau 16384 dot. USB/IP tidak mendukung
isochronous. Bluetooth hanya Classic SPP/RFCOMM, bukan BLE.
