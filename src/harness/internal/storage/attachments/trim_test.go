package attachments_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/corpus"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// paper is a w x h PNG of white paper with a gray block over ink, if any.
func paper(t *testing.T, w, h int, ink image.Rectangle) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(img, ink, image.NewUniform(color.Gray{Y: 0x80}), image.Point{}, draw.Src)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// pageLimits bound a trim to the w x h picture data.
func pageLimits(data []byte, w, h int) attachments.ImageLimits {
	return attachments.ImageLimits{MaxBytes: int64(len(data)), MaxPixels: int64(w * h), MaxSide: max(w, h)}
}

// DH-D-MEDIA-7: a page is cropped to its ink; a blank page, or one inked to
// its edges, is returned as it is.
func TestTrimImageCropsBlankPaper(t *testing.T) {
	ink := image.Rect(5, 6, 15, 12)
	data := paper(t, 40, 30, ink)
	out, box, err := attachments.TrimImage(bg, data, pageLimits(data, 40, 30))
	if err != nil || box != ink {
		t.Fatalf("TrimImage = %v, %v; want %v", box, err, ink)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil || img.Bounds().Dx() != 10 || img.Bounds().Dy() != 6 {
		t.Fatalf("the trimmed PNG: %v, %v; want 10x6", img.Bounds(), err)
	}
	for _, d := range [][]byte{paper(t, 40, 30, image.Rectangle{}), paper(t, 40, 30, image.Rect(0, 0, 40, 30))} {
		out, box, err := attachments.TrimImage(bg, d, pageLimits(d, 40, 30))
		if err != nil || box != image.Rect(0, 0, 40, 30) || !bytes.Equal(out, d) {
			t.Fatalf("an untrimmable page: %v, %v; want it unchanged", box, err)
		}
	}
}

// Every refusal carries its reason and comes from the header, before a decode.
func TestTrimImageRefusals(t *testing.T) {
	decodes := countDecodes(t)
	data := paper(t, 40, 30, image.Rect(1, 1, 2, 2))
	for name, tc := range map[string]struct {
		data   []byte
		lim    attachments.ImageLimits
		reason herr.Reason
		msg    string
	}{
		"over the bytes":  {data, pageLimits(data[:len(data)-1], 40, 30), blob.ReasonTooLarge, "bytes"},
		"over the pixels": {data, pageLimits(data, 40, 29), blob.ReasonTooLarge, "pixels"},
		"over a side":     {data, attachments.ImageLimits{MaxBytes: int64(len(data)), MaxPixels: 1 << 20, MaxSide: 39}, blob.ReasonTooLarge, "a side"},
		"a bomb":          {corpus.BombPNG(60000, 60000), attachments.DefaultImageLimits, blob.ReasonTooLarge, "pixels"},
		"not a png":       {corpus.PhotoJPEG(4, 3), attachments.DefaultImageLimits, attachments.ReasonUnsupportedType, "image/jpeg"},
	} {
		if _, _, err := attachments.TrimImage(bg, tc.data, tc.lim); !herr.Has(err, tc.reason) || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: %v, want %s naming %q", name, err, tc.reason, tc.msg)
		}
	}
	if *decodes != 0 {
		t.Fatalf("%d refused images were decoded", *decodes)
	}
	if _, _, err := attachments.TrimImage(bg, data[:40], attachments.DefaultImageLimits); !herr.Has(err, attachments.ReasonInvalidImage) {
		t.Errorf("a cut png: %v", err)
	}
	attachments.SetDecodeFull(t, func(string, []byte) (image.Image, error) { panic("boom") })
	if _, _, err := attachments.TrimImage(bg, data, pageLimits(data, 40, 30)); !herr.Has(err, attachments.ReasonInvalidImage) {
		t.Errorf("a decoder panic: %v", err)
	}
}

// A trim shares the decode gate of admission: while an admission holds every
// pixel, a trim waits, and a cancelled wait is its context's error with no decode.
func TestTrimImageWaitsOnTheDecodeGate(t *testing.T) {
	attachments.SetDecodePixels(t, 1200)
	entered, release := make(chan struct{}, 2), make(chan struct{})
	attachments.SetDecodeFull(t, func(typ string, data []byte) (image.Image, error) {
		entered <- struct{}{}
		<-release
		return attachments.DecodeFull(typ, data)
	})
	var releaseOnce sync.Once
	open := func() { releaseOnce.Do(func() { close(release) }) }
	ctx, cancel := context.WithCancel(bg)
	released := []chan struct{}{make(chan struct{}), make(chan struct{})}
	t.Cleanup(func() {
		cancel()
		open()
		for _, r := range released {
			select {
			case <-r:
			case <-time.After(5 * time.Second):
				t.Error("goroutine not released")
			}
		}
	})
	admitted := make(chan error, 1)
	go func() {
		defer close(released[0])
		_, err := attachments.AdmitImage(bg, corpus.PhotoJPEG(40, 30), attachments.DefaultImageLimits)
		admitted <- err
	}()
	<-entered
	data := paper(t, 40, 30, image.Rect(1, 1, 2, 2))
	trimmed := make(chan error, 1)
	go func() {
		defer close(released[1])
		_, _, err := attachments.TrimImage(ctx, data, pageLimits(data, 40, 30))
		trimmed <- err
	}()
	cancel()
	if err := <-trimmed; !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait: %v", err)
	}
	open()
	if err := <-admitted; err != nil {
		t.Fatal(err)
	}
}
