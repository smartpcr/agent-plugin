package core

import (
	"image"
	"image/png"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// trimPage crops the page image im to what is printed on it: the smallest
// rectangle holding every pixel that is not blank paper (near white, or
// transparent). A range printed on one page is then an image of the range
// alone, at the range's printed size. A blank page is left as it is. The image
// was already admitted by the rasteriser's limits; cropping only shrinks it.
func trimPage(im *office.Image) error {
	f, err := os.Open(im.Path)
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "reading the range image")
	}
	src, err := png.Decode(f)
	f.Close()
	if err != nil {
		return herr.Wrap(office.ReasonInvalidOutput, err, "decoding the range image")
	}
	b := src.Bounds()
	box := image.Rectangle{Min: b.Max, Max: b.Min}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if r, g, bl, a := src.At(x, y).RGBA(); a == 0 || min(r, g, bl) >= 0xFA00 {
				continue
			}
			box.Min.X, box.Min.Y = min(box.Min.X, x), min(box.Min.Y, y)
			box.Max.X, box.Max.Y = max(box.Max.X, x+1), max(box.Max.Y, y+1)
		}
	}
	sub, ok := src.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if box.Empty() || box == b || !ok {
		return nil
	}
	out, err := os.CreateTemp(filepath.Dir(im.Path), "trim-*.png")
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "trimming the range image")
	}
	err = png.Encode(out, sub.SubImage(box))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(out.Name(), im.Path)
	}
	if err != nil {
		os.Remove(out.Name())
		return herr.Wrap(office.ReasonFailed, err, "trimming the range image")
	}
	fi, err := os.Stat(im.Path)
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "trimming the range image")
	}
	im.Width, im.Height, im.Size = box.Dx(), box.Dy(), fi.Size()
	return nil
}
