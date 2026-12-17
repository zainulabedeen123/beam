// Command mkicon draws Beam's icon (white lightning bolt on a blue-violet
// rounded square, the same mark as the Beam window) and writes a multi-size
// .ico file with PNG-compressed images.
//
//	go run ./tools/mkicon installer/beam.ico [preview.png]
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
)

// Bolt outline in a 32x32 design grid (same path as the SVG in ui.html).
var bolt = [][2]float64{{18, 3}, {6, 19}, {15, 19}, {13, 29}, {26, 12}, {17, 12}}

func inPoly(x, y float64, pts [][2]float64) bool {
	in := false
	for i, j := 0, len(pts)-1; i < len(pts); j, i = i, i+1 {
		xi, yi, xj, yj := pts[i][0], pts[i][1], pts[j][0], pts[j][1]
		if (yi > y) != (yj > y) && x < (xj-xi)*(y-yi)/(yj-yi)+xi {
			in = !in
		}
	}
	return in
}

// inRoundRect tests a point in the unit square [0,1] with corner radius r.
func inRoundRect(x, y, r float64) bool {
	if x < 0 || y < 0 || x > 1 || y > 1 {
		return false
	}
	cx := math.Min(math.Max(x, r), 1-r)
	cy := math.Min(math.Max(y, r), 1-r)
	return (x-cx)*(x-cx)+(y-cy)*(y-cy) <= r*r
}

func render(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 6 // supersampling per axis
	pad := 0.03  // small transparent margin like system icons
	top := [3]float64{0x5b, 0x6c, 0xff}
	bot := [3]float64{0x8a, 0x5b, 0xff}
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var r, g, b, a float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					u := (float64(px) + (float64(sx)+0.5)/ss) / float64(size)
					v := (float64(py) + (float64(sy)+0.5)/ss) / float64(size)
					x, y := (u-pad)/(1-2*pad), (v-pad)/(1-2*pad)
					if !inRoundRect(x, y, 0.22) {
						continue
					}
					t := (x + y) / 2
					cr, cg, cb := top[0]+(bot[0]-top[0])*t, top[1]+(bot[1]-top[1])*t, top[2]+(bot[2]-top[2])*t
					// bolt occupies the central ~72% of the tile
					gx, gy := (x-0.14)/0.72*32, (y-0.14)/0.72*32
					if inPoly(gx, gy, bolt) {
						cr, cg, cb = 255, 255, 255
					}
					r, g, b, a = r+cr, g+cg, b+cb, a+1
				}
			}
			if a == 0 {
				continue
			}
			n := float64(ss * ss)
			img.SetNRGBA(px, py, color.NRGBA{uint8(r / a), uint8(g / a), uint8(b / a), uint8(255 * a / n)})
		}
	}
	return img
}

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: mkicon out.ico [preview.png] | mkicon -png SIZE out.png")
	}
	if os.Args[1] == "-png" && len(os.Args) == 4 { // one PNG of any size (Mac icon set)
		var s int
		fmt.Sscan(os.Args[2], &s)
		f, err := os.Create(os.Args[3])
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, render(s)); err != nil {
			log.Fatal(err)
		}
		return
	}
	sizes := []int{16, 20, 24, 32, 40, 48, 64, 128, 256}
	var pngs [][]byte
	for _, s := range sizes {
		var buf bytes.Buffer
		if err := png.Encode(&buf, render(s)); err != nil {
			log.Fatal(err)
		}
		pngs = append(pngs, buf.Bytes())
	}
	var out bytes.Buffer
	binary.Write(&out, binary.LittleEndian, [3]uint16{0, 1, uint16(len(sizes))}) // ICONDIR
	offset := 6 + 16*len(sizes)
	for i, s := range sizes {
		dim := uint8(s)
		if s >= 256 {
			dim = 0 // 0 means 256
		}
		binary.Write(&out, binary.LittleEndian, struct {
			W, H, Colors, Reserved uint8
			Planes, BPP            uint16
			Size, Offset           uint32
		}{dim, dim, 0, 0, 1, 32, uint32(len(pngs[i])), uint32(offset)})
		offset += len(pngs[i])
	}
	for _, p := range pngs {
		out.Write(p)
	}
	if err := os.WriteFile(os.Args[1], out.Bytes(), 0644); err != nil {
		log.Fatal(err)
	}
	if len(os.Args) > 2 {
		os.WriteFile(os.Args[2], pngs[len(pngs)-1], 0644)
	}
}
