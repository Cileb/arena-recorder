package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
)

func TestRenderIcons(t *testing.T) {
	out := os.Getenv("ICON_PNG")
	if out == "" {
		t.Skip("set ICON_PNG to render")
	}
	cols := [][3]uint8{{138, 143, 152}, {47, 179, 68}, {229, 72, 77}, {245, 165, 36}}
	sizes := []int{16, 20, 24, 32}
	scale := 8
	img := image.NewRGBA(image.Rect(0, 0, 4*36*scale, 4*36*scale))
	for i := range img.Pix {
		img.Pix[i] = 0x30
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	for row, sz := range sizes {
		for col, c := range cols {
			pix := DotPixels(sz, c[0], c[1], c[2])
			for y := 0; y < sz; y++ {
				for x := 0; x < sz; x++ {
					p := pix[y*sz+x]
					a := float64(p>>24) / 255
					r := uint8(float64(uint8(p>>16))*a + 0x30*(1-a))
					g := uint8(float64(uint8(p>>8))*a + 0x30*(1-a))
					b := uint8(float64(uint8(p))*a + 0x30*(1-a))
					for dy := 0; dy < scale; dy++ {
						for dx := 0; dx < scale; dx++ {
							img.Set(col*36*scale+x*scale+dx, row*36*scale+y*scale+dy, color.RGBA{r, g, b, 255})
						}
					}
				}
			}
		}
	}
	f, _ := os.Create(out)
	defer f.Close()
	_ = png.Encode(f, img)
}
