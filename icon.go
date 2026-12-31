package main

import "image/color"

// digit shapes, 5 wide and 7 tall.
var digitFont = [10][7]byte{
	{0b01110, 0b10001, 0b10011, 0b10101, 0b11001, 0b10001, 0b01110},
	{0b00100, 0b01100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110},
	{0b01110, 0b10001, 0b00001, 0b00110, 0b01000, 0b10000, 0b11111},
	{0b11110, 0b00001, 0b00001, 0b01110, 0b00001, 0b00001, 0b11110},
	{0b00010, 0b00110, 0b01010, 0b10010, 0b11111, 0b00010, 0b00010},
	{0b11111, 0b10000, 0b11110, 0b00001, 0b00001, 0b10001, 0b01110},
	{0b00110, 0b01000, 0b10000, 0b11110, 0b10001, 0b10001, 0b01110},
	{0b11111, 0b00001, 0b00010, 0b00100, 0b01000, 0b01000, 0b01000},
	{0b01110, 0b10001, 0b10001, 0b01110, 0b10001, 0b10001, 0b01110},
	{0b01110, 0b10001, 0b10001, 0b01111, 0b00001, 0b00010, 0b01100},
}

func statusColor(status string) color.RGBA {
	switch status {
	case "over", "exhausted", "signedout":
		return color.RGBA{0xC2, 0x35, 0x2F, 0xFF}
	case "tight":
		return color.RGBA{0xB9, 0x6F, 0x00, 0xFF}
	case "safe":
		return color.RGBA{0x0E, 0x76, 0x6E, 0xFF}
	default:
		return color.RGBA{0x47, 0x5C, 0x6B, 0xFF}
	}
}

// renderTrayIcon draws a 32x32 tile with the weekly percentage on it, so the
// number can be read straight from the taskbar. Returned as RGBA, rows top-down.
func renderTrayIcon(pct int, status string) []byte {
	const size = 32
	px := make([]byte, size*size*4)
	bg := statusColor(status)
	const r = 6
	inCorner := func(x, y int) bool {
		cx, cy := -1, -1
		if x < r {
			cx = r
		} else if x >= size-r {
			cx = size - r - 1
		}
		if y < r {
			cy = r
		} else if y >= size-r {
			cy = size - r - 1
		}
		if cx < 0 || cy < 0 {
			return false
		}
		return (x-cx)*(x-cx)+(y-cy)*(y-cy) > r*r
	}
	set := func(x, y int, c color.RGBA) {
		if x < 0 || y < 0 || x >= size || y >= size {
			return
		}
		i := (y*size + x) * 4
		px[i], px[i+1], px[i+2], px[i+3] = c.R, c.G, c.B, c.A
	}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if !inCorner(x, y) {
				set(x, y, bg)
			}
		}
	}
	white := color.RGBA{255, 255, 255, 255}
	glyph := func(d, ox, oy, sx, sy int) {
		for row, bits := range digitFont[d] {
			for col := 0; col < 5; col++ {
				if bits&(1<<(4-col)) == 0 {
					continue
				}
				for yy := 0; yy < sy; yy++ {
					for xx := 0; xx < sx; xx++ {
						set(ox+col*sx+xx, oy+row*sy+yy, white)
					}
				}
			}
		}
	}
	switch {
	case status == "signedout": // an exclamation mark: the number is out of date
		for x := 14; x < 18; x++ {
			for y := 6; y < 19; y++ {
				set(x, y, white)
			}
			for y := 22; y < 26; y++ {
				set(x, y, white)
			}
		}
	case pct < 0:
		for x := 9; x < 23; x++ { // "no data" dash
			for y := 14; y < 18; y++ {
				set(x, y, white)
			}
		}
	case pct >= 100:
		for i := 0; i < 16; i++ { // a full tile reads as a bar across the top
			for y := 5; y < 8; y++ {
				set(8+i, y, white)
			}
		}
		glyph(1, 2, 11, 2, 2)
		glyph(0, 12, 11, 2, 2)
		glyph(0, 21, 11, 2, 2)
	case pct >= 10:
		glyph(pct/10, 3, 6, 2, 3)
		glyph(pct%10, 17, 6, 2, 3)
	default:
		glyph(pct, 11, 6, 2, 3)
	}
	return px
}
