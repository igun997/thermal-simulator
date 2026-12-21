package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"unicode/utf8"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/code128"
	"github.com/boombuler/barcode/code39"
	"github.com/boombuler/barcode/ean"
	"github.com/boombuler/barcode/qr"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/text/encoding/charmap"
)

const maxHeight = 16384

type preview struct {
	img         *image.Gray
	text, trace string
}
type style struct {
	align, w, h, spacing, margin     int
	bold, under, small, invert       bool
	page                             *charmap.Charmap
	qrSize, barHeight, barWidth, hri int
}

func defaults() style { return style{w: 1, h: 1, spacing: 30, qrSize: 4, barHeight: 90, barWidth: 2} }

var mono = func() *opentype.Font {
	f, err := opentype.Parse(gomono.TTF)
	if err != nil {
		panic(err)
	}
	return f
}()
var pages = map[byte]*charmap.Charmap{0: charmap.CodePage437, 2: charmap.CodePage850, 3: charmap.CodePage860, 4: charmap.CodePage863, 5: charmap.CodePage865, 16: charmap.Windows1252, 17: charmap.CodePage866, 18: charmap.CodePage852, 19: charmap.CodePage858}

type paper struct {
	style
	line, sheet, cell   *image.Gray
	pen                 font.Drawer
	x, y, height, width int
	text, trace         strings.Builder
	qrData              []byte
}

func blank(w, h int) *image.Gray {
	im := image.NewGray(image.Rect(0, 0, w, h))
	draw.Draw(im, im.Bounds(), image.White, image.Point{}, draw.Src)
	return im
}
func (p *paper) advance(dots int) {
	target := min(p.y+dots, maxHeight)
	if old := p.sheet.Rect.Dy(); target > old {
		next := blank(p.width, min(maxHeight, max(target, old*2)))
		copy(next.Pix, p.sheet.Pix)
		p.sheet = next
	}
	p.y = target
}
func (p *paper) left(width int) int {
	gap := max(0, p.width-width-p.margin)
	switch p.align {
	case 1:
		return p.margin + gap/2
	case 2:
		return p.margin + gap
	}
	return p.margin
}
func (p *paper) flush(force bool) {
	if p.x == 0 && !force {
		return
	}
	left, top := p.left(p.x), p.y
	p.advance(max(p.height, p.spacing))
	draw.Draw(p.sheet, image.Rect(left, top, left+p.x, top+p.height), p.line, image.Point{}, draw.Src)
	draw.Draw(p.line, image.Rect(0, 0, p.x, p.height), image.White, image.Point{}, draw.Src)
	p.x, p.height = 0, 0
	p.text.WriteByte('\n')
}
func (p *paper) glyph(r rune) {
	w, h := 12, 24
	if p.small {
		w, h = 9, 17
	}
	w *= p.w
	h *= p.h
	if p.x+w+p.margin > p.width {
		p.flush(false)
	}
	if r != ' ' || p.under || p.invert {
		draw.Draw(p.cell, p.cell.Bounds(), image.White, image.Point{}, draw.Src)
		p.pen.Dot = fixed.P(0, 19)
		p.pen.DrawString(string(r))
		if p.bold {
			p.pen.Dot = fixed.P(1, 19)
			p.pen.DrawString(string(r))
		}
		for y := range h {
			for x := range w {
				black := p.cell.GrayAt(x*12/w, y*24/h).Y < 165 || p.under && y >= h-p.h
				if black != p.invert {
					p.line.SetGray(p.x+x, y, color.Gray{})
				}
			}
		}
	}
	p.x += w
	p.height = max(p.height, h)
	p.text.WriteRune(r)
}
func (p *paper) write(b []byte) {
	page := p.page
	if page == nil && !utf8.Valid(b) {
		page = charmap.CodePage437
	}
	for len(b) > 0 && p.y < maxHeight {
		r, n := rune(b[0]), 1
		if page != nil {
			r = page.DecodeByte(b[0])
		} else if b[0] >= 128 {
			r, n = utf8.DecodeRune(b)
		}
		p.glyph(r)
		b = b[n:]
	}
}
func (p *paper) raster(b []byte) {
	p.flush(false)
	w, h := u16(b[4:]), u16(b[6:])
	sx, sy := 1+int(b[3]&1), 1+int((b[3]>>1)&1)
	left, top := p.left(w*8*sx), p.y
	p.advance(h * sy)
	for y := top; y < p.y; y++ {
		for x := range min(w*8*sx, p.width-left) {
			bit := x / sx
			if b[8+(y-top)/sy*w+bit/8]&(0x80>>(bit%8)) != 0 {
				p.sheet.SetGray(left+x, y, color.Gray{})
			}
		}
	}
}
func (p *paper) stripe(b []byte) {
	stride := 1
	if b[2]&32 != 0 {
		stride = 3
	}
	scale := 1
	if b[2]&1 == 0 {
		scale = 2
	}
	for x := 0; x < u16(b[3:]) && p.x < p.width; x++ {
		for y := range stride * 8 {
			if b[5+x*stride+y/8]&(0x80>>(y%8)) != 0 {
				for dx := range scale {
					p.line.SetGray(p.x+dx, y, color.Gray{})
				}
			}
		}
		p.x += scale
	}
	p.height = max(p.height, 8*stride)
}
func (p *paper) symbol(code barcode.Barcode, err error) {
	if err != nil {
		fmt.Fprintln(&p.trace, "  ", err)
		return
	}
	p.flush(false)
	w, h := code.Bounds().Dx(), code.Bounds().Dy()
	if h == 1 {
		w = min(p.width, w*p.barWidth)
		h = p.barHeight
	} else {
		w *= min(p.qrSize, p.width/w)
		h = w
	}
	scaled, err := barcode.Scale(code, w, h)
	if err != nil {
		fmt.Fprintln(&p.trace, "  ", err)
		return
	}
	left, top := p.left(w), p.y
	p.advance(h + 8)
	draw.Draw(p.sheet, image.Rect(left, top+4, left+w, top+h+4), scaled, image.Point{}, draw.Src)
}
func (p *paper) barcode(b []byte) {
	kind := b[2]
	data := b[3 : len(b)-1]
	if kind >= 65 {
		kind -= 65
		data = b[4:]
	}
	value := string(data)
	switch kind {
	case 2, 3:
		p.symbol(ean.Encode(value))
	case 4:
		p.symbol(code39.Encode(value, false, false))
	case 8:
		if len(value) >= 2 && value[0] == '{' && strings.ContainsRune("ABC", rune(value[1])) {
			value = value[2:]
			if data[1] == 'C' {
				var digits strings.Builder
				for _, v := range data[2:] {
					if v > 99 {
						p.trace.WriteString("   Unsupported Code C switch\n")
						return
					}
					digits.WriteByte('0' + v/10)
					digits.WriteByte('0' + v%10)
				}
				value = digits.String()
			}
		}
		p.symbol(code128.Encode(value))
	default:
		fmt.Fprintln(&p.trace, "   Unsupported barcode")
		return
	}
	if p.hri != 0 {
		p.write([]byte(value))
		p.flush(false)
	}
}
func (p *paper) function(b []byte) {
	if len(b) < 8 || !bytes.HasPrefix(b, []byte("\x1d(k")) || b[5] != 49 {
		return
	}
	switch b[6] {
	case 67:
		p.qrSize = min(16, max(1, int(b[7])))
	case 80:
		p.qrData = b[8:]
	case 81:
		if len(p.qrData) > 2953 {
			p.trace.WriteString("   QR too long\n")
			return
		}
		p.symbol(qr.Encode(string(p.qrData), qr.M, qr.Auto))
	}
}

func render(raw []byte, mm int) preview {
	width := 384
	if mm == 80 {
		width = 576
	}
	face, err := opentype.NewFace(mono, &opentype.FaceOptions{Size: 19, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		panic(err)
	}
	defer face.Close()
	p := paper{style: defaults(), cell: blank(12, 24), width: width, line: blank(width, 192), sheet: blank(width, 512), y: 12}
	p.pen = font.Drawer{Dst: p.cell, Src: image.Black, Face: face}
	star := false
	for pos := 0; pos < len(raw); {
		if p.y >= maxHeight || p.trace.Len() > 128<<10 {
			p.trace.WriteString("Preview limit reached; download raw data for full job.\n")
			break
		}
		b := raw[pos:]
		n, kind := command(b, star)
		if n > len(b) {
			fmt.Fprintf(&p.trace, "%06x  Incomplete command (%d bytes)\n", pos, len(b))
			break
		}
		b = b[:n]
		fmt.Fprintf(&p.trace, "%06x  %-16s % x", pos, kind, b[:min(n, 10)])
		if n > 10 {
			fmt.Fprintf(&p.trace, " … (%d bytes)", n)
		}
		p.trace.WriteByte('\n')
		pos += n
		v := int(b[n-1])
		on := v&1 != 0
		switch kind {
		case "Text":
			p.write(b)
		case "Tab":
			for range 8 {
				p.glyph(' ')
				if p.x%96 == 0 {
					break
				}
			}
		case "Line":
			p.flush(true)
		case "Reset":
			p.flush(false)
			p.style = defaults()
			p.qrData = nil
		case "Star align":
			star = true
			p.align = v & 3
		case "Align":
			p.align = v & 3
		case "Bold on":
			p.bold = true
		case "Bold off":
			p.bold = false
		case "Bold":
			p.bold = on
		case "Underline":
			p.under = v&3 != 0
		case "Font":
			p.small = on
		case "Style":
			if b[0] == 29 && b[1] == 'B' {
				p.invert = on
			}
		case "Mode":
			p.small = on
			p.bold = v&8 != 0
			p.under = v&128 != 0
			p.h = 1 + ((v >> 4) & 1)
			p.w = 1 + ((v >> 5) & 1)
		case "Size":
			p.w = 1 + ((v >> 4) & 7)
			p.h = 1 + (v & 7)
		case "Spacing":
			p.spacing = v
		case "Default spacing":
			p.spacing = 30
		case "Position":
			switch b[1] {
			case 'L':
				p.margin = min(width-12, u16(b[2:]))
			case '$':
				p.x = min(width, u16(b[2:]))
			case '\\':
				p.x = max(0, min(width, p.x+int(int16(u16(b[2:])))))
			}
		case "Code page":
			p.page = pages[byte(v)]
		case "Feed lines":
			p.flush(false)
			p.advance(v * p.spacing)
		case "Feed dots":
			p.flush(false)
			p.advance(v)
		case "Raster":
			p.raster(b)
		case "Bit image":
			p.stripe(b)
		case "Function":
			p.function(b)
		case "Barcode style":
			switch b[1] {
			case 'w':
				p.barWidth = max(1, v)
			case 'h':
				p.barHeight = max(1, v)
			case 'H':
				p.hri = v & 3
			}
		case "Barcode":
			p.barcode(b)
		case "Cut":
			p.flush(false)
			if n == 4 {
				p.advance(v)
			}
			p.advance(10)
			for x := 0; x < width; x += 8 {
				draw.Draw(p.sheet, image.Rect(x, p.y-5, x+4, p.y-4), image.Black, image.Point{}, draw.Src)
			}
		}
	}
	p.flush(false)
	p.advance(12)
	return preview{p.sheet.SubImage(image.Rect(0, 0, width, p.y)).(*image.Gray), p.text.String(), p.trace.String()}
}
