package core

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// trimPage crops the page image im to what is printed on it, through
// attachments.TrimImage (the one decoder of images, DH-D-STORAGE-4): a range
// printed on one page is then an image of the range alone, at its printed
// size. The rasteriser already admitted im at its size under the page limits,
// so it is bounded to exactly those bytes, pixels and sides; cropping only
// shrinks it. A blank page is left as it is.
func trimPage(ctx context.Context, im *office.Image) error {
	f, err := os.Open(im.Path)
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "reading the range image")
	}
	data, err := io.ReadAll(io.LimitReader(f, im.Size+1))
	f.Close()
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "reading the range image")
	}
	out, box, err := attachments.TrimImage(ctx, data, attachments.ImageLimits{
		MaxBytes:  im.Size,
		MaxPixels: int64(im.Width) * int64(im.Height),
		MaxSide:   max(im.Width, im.Height),
	})
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if err != nil {
		return herr.Wrap(office.ReasonInvalidOutput, err, "the range image changed after it was rasterised")
	}
	if box.Dx() == im.Width && box.Dy() == im.Height {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(im.Path), "trim-*.png")
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "trimming the range image")
	}
	_, err = tmp.Write(out)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), im.Path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return herr.Wrap(office.ReasonFailed, err, "trimming the range image")
	}
	im.Width, im.Height, im.Size = box.Dx(), box.Dy(), int64(len(out))
	return nil
}
