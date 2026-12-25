package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

var demoBlue = color.RGBA{0x3b, 0x82, 0xf6, 0xff}

// demoScreenshot draws the screenshot the demo's agent says it took: a
// window with a spinner and a loading bar.
func demoScreenshot(accent color.RGBA) []byte {
	const w, h = 960, 600
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill := func(x0, y0, x1, y1 int, c color.RGBA) {
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				img.SetRGBA(x, y, c)
			}
		}
	}
	bg := color.RGBA{0x17, 0x1a, 0x21, 0xff}
	bar := color.RGBA{0x22, 0x27, 0x31, 0xff}
	muted := color.RGBA{0x33, 0x3a, 0x48, 0xff}
	fill(0, 0, w, h, bg)
	fill(0, 0, w, 44, bar)
	for i, c := range []color.RGBA{{0xef, 0x44, 0x44, 0xff}, {0xf5, 0x9e, 0x0b, 0xff}, {0x22, 0xc5, 0x5e, 0xff}} {
		cx, cy := 24+i*22, 22
		for y := cy - 6; y <= cy+6; y++ {
			for x := cx - 6; x <= cx+6; x++ {
				if (x-cx)*(x-cx)+(y-cy)*(y-cy) <= 36 {
					img.SetRGBA(x, y, c)
				}
			}
		}
	}
	fill(0, 44, 200, h, bar)
	for i := range 6 {
		fill(24, 80+i*40, 150-i%3*20, 92+i*40, muted)
	}
	// The spinner: three quarters of a ring.
	cx, cy := 580, 270
	for y := cy - 48; y <= cy+48; y++ {
		for x := cx - 48; x <= cx+48; x++ {
			d := math.Hypot(float64(x-cx), float64(y-cy))
			if d < 38 || d > 46 {
				continue
			}
			c := muted
			if a := math.Atan2(float64(y-cy), float64(x-cx)); a > -math.Pi/2 {
				c = accent
			}
			img.SetRGBA(x, y, c)
		}
	}
	fill(420, 360, 740, 370, muted)
	fill(420, 360, 610, 370, accent)
	fill(470, 392, 690, 404, muted)
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
