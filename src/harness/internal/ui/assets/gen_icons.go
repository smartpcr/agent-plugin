//go:build ignore

// gen_icons draws the web app's install icons and writes its manifest
// (DH-D-WEBAPP-4): the favicon's mark, the prompt chevron and underscore on the
// dark tile, at 192, 512 and 180 (Apple touch) pixels, and a maskable 512 whose
// mark lies inside the central safe zone. It is the recorded source of those
// files; after a run, update their manifest rows in assets.go.
//
//	go run gen_icons.go
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

var (
	tile = color.NRGBA{0x1f, 0x29, 0x37, 0xff}
	ink  = color.NRGBA{0xf9, 0xfa, 0xfb, 0xff}
)

// The favicon's mark in its 24-unit box: three strokes of width 2, round caps.
var strokes = [][4]float64{{7.5, 8.5, 11, 12}, {11, 12, 7.5, 15.5}, {13, 15.5, 16.5, 15.5}}

// draw is a size-pixel icon: the tile, rounded by radius units of 24 (0 for a
// full-bleed square), and the mark scaled by scale about the centre. Each pixel
// is the coverage of a 4x4 sample grid.
func draw(size int, radius, scale float64) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	unit := float64(size) / 24
	const n = 4
	for y := range size {
		for x := range size {
			var inTile, inMark float64
			for sy := range n {
				for sx := range n {
					u := (float64(x) + (float64(sx)+0.5)/n) / unit
					v := (float64(y) + (float64(sy)+0.5)/n) / unit
					if insideRounded(u, v, radius) {
						inTile++
						mu, mv := 12+(u-12)/scale, 12+(v-12)/scale
						if onMark(mu, mv) {
							inMark++
						}
					}
				}
			}
			a, m := inTile/(n*n), 0.0
			if inTile > 0 {
				m = inMark / inTile
			}
			mix := func(b, f uint8) uint8 { return uint8(math.Round(float64(b)*(1-m) + float64(f)*m)) }
			img.SetNRGBA(x, y, color.NRGBA{mix(tile.R, ink.R), mix(tile.G, ink.G), mix(tile.B, ink.B), uint8(math.Round(a * 255))})
		}
	}
	return img
}

func insideRounded(u, v, r float64) bool {
	if u < 0 || v < 0 || u > 24 || v > 24 {
		return false
	}
	cx, cy := math.Min(math.Max(u, r), 24-r), math.Min(math.Max(v, r), 24-r)
	return (u-cx)*(u-cx)+(v-cy)*(v-cy) <= r*r
}

func onMark(u, v float64) bool {
	for _, s := range strokes {
		dx, dy := s[2]-s[0], s[3]-s[1]
		t := math.Max(0, math.Min(1, ((u-s[0])*dx+(v-s[1])*dy)/(dx*dx+dy*dy)))
		px, py := s[0]+t*dx-u, s[1]+t*dy-v
		if px*px+py*py <= 1 {
			return true
		}
	}
	return false
}

type icon struct {
	name          string
	size          int
	radius, scale float64
	purpose       string // "" for an icon the manifest does not list
}

func main() {
	dir := filepath.Join("files", "brand")
	type entry struct {
		Src     string `json:"src"`
		Sizes   string `json:"sizes"`
		Type    string `json:"type"`
		Purpose string `json:"purpose"`
	}
	var listed []entry
	for _, ic := range []icon{
		{"icon-192.png", 192, 5, 1, "any"},
		{"icon-512.png", 512, 5, 1, "any"},
		// The maskable icon's safe zone is the central circle of radius 40%:
		// the mark, scaled to 60%, lies inside it on a full-bleed tile.
		{"icon-maskable-512.png", 512, 0, 0.6, "maskable"},
		{"apple-touch-icon.png", 180, 0, 1, ""},
	} {
		var b bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&b, draw(ic.size, ic.radius, ic.scale)); err != nil {
			panic(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ic.name), b.Bytes(), 0o644); err != nil {
			panic(err)
		}
		sum := sha256.Sum256(b.Bytes())
		h := hex.EncodeToString(sum[:])
		fmt.Printf("%s %s %d\n", ic.name, h, b.Len())
		if ic.purpose != "" {
			// Relative to the manifest's own address under the assets mount.
			listed = append(listed, entry{h[:16] + "-" + ic.name, fmt.Sprintf("%dx%d", ic.size, ic.size), "image/png", ic.purpose})
		}
	}
	m, err := json.MarshalIndent(map[string]any{
		"name": "dsh", "short_name": "dsh", "id": "../", "start_url": "../", "scope": "../",
		"display": "standalone", "background_color": "#1f2937", "theme_color": "#1f2937", "icons": listed,
	}, "", "  ")
	if err != nil {
		panic(err)
	}
	m = append(m, '\n')
	if err := os.WriteFile(filepath.Join(dir, "app.webmanifest"), m, 0o644); err != nil {
		panic(err)
	}
	sum := sha256.Sum256(m)
	fmt.Printf("app.webmanifest %s %d\n", hex.EncodeToString(sum[:]), len(m))
}
