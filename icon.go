package main

import "math"

// DotPixels draws an anti-aliased colored dot as 32-bit ARGB pixels (top-down).
func DotPixels(size int, cr, cg, cb uint8) []uint32 {
	pix := make([]uint32, size*size)
	center := float64(size) / 2
	radius := float64(size) * 0.40
	edge := math.Max(1, float64(size)/14)
	const ss = 4
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var a, r, g, b float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					px := float64(x) + (float64(sx)+0.5)/ss
					py := float64(y) + (float64(sy)+0.5)/ss
					d := math.Hypot(px-center, py-center)
					if d > radius {
						continue
					}
					shade := 1.0
					if d > radius-edge {
						shade = 0.72
					}
					a++
					r += float64(cr) * shade
					g += float64(cg) * shade
					b += float64(cb) * shade
				}
			}
			if a == 0 {
				continue
			}
			alpha := uint32(a / (ss * ss) * 255)
			pix[y*size+x] = alpha<<24 | uint32(r/a)<<16 | uint32(g/a)<<8 | uint32(b/a)
		}
	}
	return pix
}
