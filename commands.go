package main

import (
	"bytes"
	"encoding/binary"
)

func u16(p []byte) int { return int(binary.LittleEndian.Uint16(p)) }

// command is shared by the live framer and the offline renderer. A required
// length larger than the input means wait for more, never scan inside payloads.
func command(b []byte, star bool) (int, string) {
	switch b[0] {
	case '\n':
		return 1, "Line"
	case '\t':
		return 1, "Tab"
	case '\x10', '\x1b', '\x1c', '\x1d':
	default:
		if b[0] < 32 {
			return 1, "Control"
		}
		i := 1
		for i < len(b) && b[i] >= 32 {
			i++
		}
		return i, "Text"
	}
	if len(b) < 2 {
		return 2, ""
	}
	switch string(b[:2]) {
	case "\x10\x04", "\x1dr", "\x1dI", "\x1da", "\x1b\x06":
		return 3, "Query"
	case "\x1b\x1e":
		return 4, "Query"
	case "\x10\x14":
		return 5, "Drawer"
	case "\x1b@":
		return 2, "Reset"
	case "\x1b\x1d":
		if len(b) < 3 {
			return 3, ""
		}
		switch b[2] {
		case 'a':
			return 4, "Star align"
		case 'W':
			return 5, "Star area"
		}
		return 3, "Star command"
	case "\x1ba":
		return 3, "Align"
	case "\x1b!":
		return 3, "Mode"
	case "\x1bE":
		if star {
			return 2, "Bold on"
		}
		return 3, "Bold"
	case "\x1bF":
		return 2, "Bold off"
	case "\x1b-":
		return 3, "Underline"
	case "\x1bt":
		return 3, "Code page"
	case "\x1bM":
		return 3, "Font"
	case "\x1b3":
		return 3, "Spacing"
	case "\x1b2":
		return 2, "Default spacing"
	case "\x1bd":
		if star {
			return 3, "Cut"
		}
		return 3, "Feed lines"
	case "\x1bJ":
		return 3, "Feed dots"
	case "\x1bp":
		return 5, "Drawer"
	case "\x1bi", "\x1bm":
		return 2, "Cut"
	case "\x1b$", "\x1b\\", "\x1dL", "\x1dW":
		return 4, "Position"
	case "\x1b ", "\x1bR", "\x1bG", "\x1b{", "\x1bV", "\x1bT", "\x1bU", "\x1c!", "\x1c-", "\x1cC", "\x1dB", "\x1df":
		return 3, "Style"
	case "\x1b*":
		if len(b) < 5 {
			return 5, ""
		}
		stride := 1
		if b[2]&32 != 0 {
			stride = 3
		}
		return 5 + stride*u16(b[3:]), "Bit image"
	case "\x1d!":
		return 3, "Size"
	case "\x1dV":
		if len(b) < 3 {
			return 3, ""
		}
		if b[2] >= 65 && b[2] <= 68 {
			return 4, "Cut"
		}
		return 3, "Cut"
	case "\x1dv":
		if len(b) < 8 {
			return 8, ""
		}
		return 8 + u16(b[4:])*u16(b[6:]), "Raster"
	case "\x1d(", "\x1c(", "\x1b(":
		if len(b) < 5 {
			return 5, ""
		}
		return 5 + u16(b[3:]), "Function"
	case "\x1dh", "\x1dw", "\x1dH":
		return 3, "Barcode style"
	case "\x1dk":
		if len(b) < 4 {
			return 4, ""
		}
		if b[2] >= 65 {
			return 4 + int(b[3]), "Barcode"
		}
		if n := bytes.IndexByte(b[3:], 0); n >= 0 {
			return n + 4, "Barcode"
		}
		return len(b) + 1, ""
	}
	return 2, "Unknown"
}

func status(b []byte) []byte {
	n := b[len(b)-1]
	switch string(b[:2]) {
	case "\x10\x04":
		if n == 1 {
			return []byte{0x16}
		}
		return []byte{0x12}
	case "\x1dr":
		return []byte{0}
	case "\x1da":
		if n != 0 {
			return []byte{0x14, 0, 0, 0x0f}
		}
	case "\x1b\x06", "\x1b\x1e":
		if n != 0 {
			return []byte{0x23, 6, 0, 0, 0, 0, 0, 0, 0}
		}
	case "\x1dI":
		switch n {
		case 65:
			return []byte("_1.00\x00")
		case 66:
			return []byte("_Thermal\x00")
		case 67:
			return []byte("_Simulator\x00")
		case 68:
			return []byte("_SIM00001\x00")
		default:
			return []byte{1}
		}
	}
	return nil
}
