// Package raster is office.Rasterizer (DH-D-MEDIA-3): chosen pages of a PDF as
// PNG images, within fixed limits. No PDF rasteriser is embedded (owner
// default); every page is one LibreOffice export through office.PageExporter,
// so page images, a PDF's included, need LibreOffice.
package raster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The dpi range of office_render.
const (
	MinDPI     = 24
	MaxDPI     = 600
	DefaultDPI = 144
)

// Limits bound one Images call (office.tools configuration).
type Limits = office.ImageLimits

// The default limits.
const (
	DefaultMaxImages         = 20
	DefaultMaxImagePixels    = 8_388_608
	DefaultMaxImageDimension = 8192
	DefaultMaxImageBytes     = 32 << 20
	// DefaultMaxPDFBytes bounds the PDF read for its page sizes.
	DefaultMaxPDFBytes = 100 << 20
)

func withDefaults(l Limits) Limits {
	if l.MaxImages <= 0 {
		l.MaxImages = DefaultMaxImages
	}
	if l.MaxImagePixels <= 0 {
		l.MaxImagePixels = DefaultMaxImagePixels
	}
	if l.MaxImageDimension <= 0 {
		l.MaxImageDimension = DefaultMaxImageDimension
	}
	if l.MaxImageBytes <= 0 {
		l.MaxImageBytes = DefaultMaxImageBytes
	}
	return l
}

// Planned is one image Images will make.
type Planned struct {
	Page          int
	Width, Height int
}

// Plan checks a selection against the page sizes and limits before anything
// is rendered: pages (1-based, no repeats; none means every page) at dpi (0
// means DefaultDPI). Nothing is truncated: a selection over a limit fails.
func Plan(sizes []Size, pages []int, dpi int, l Limits) ([]Planned, error) {
	l = withDefaults(l)
	if dpi == 0 {
		dpi = DefaultDPI
	}
	if dpi < MinDPI || dpi > MaxDPI {
		return nil, herr.Newf(office.ReasonInvalidRequest, "dpi %d is outside %d to %d", dpi, MinDPI, MaxDPI)
	}
	if len(pages) == 0 {
		pages = make([]int, len(sizes))
		for i := range pages {
			pages[i] = i + 1
		}
	}
	if len(pages) > l.MaxImages {
		return nil, herr.Newf(office.ReasonOutputTooLarge, "%d pages chosen; at most %d images per call: choose fewer pages", len(pages), l.MaxImages)
	}
	seen := map[int]bool{}
	var total int64
	plan := make([]Planned, 0, len(pages))
	for _, p := range pages {
		if p < 1 || p > len(sizes) {
			return nil, herr.Newf(office.ReasonInvalidRequest, "page %d does not exist; the document has %d pages", p, len(sizes))
		}
		if seen[p] {
			return nil, herr.Newf(office.ReasonInvalidRequest, "page %d is chosen twice", p)
		}
		seen[p] = true
		w, h := pixels(sizes[p-1].Width, dpi), pixels(sizes[p-1].Height, dpi)
		if w > float64(l.MaxImageDimension) || h > float64(l.MaxImageDimension) {
			return nil, herr.Newf(office.ReasonOutputTooLarge, "page %d at %d dpi is %.0fx%.0f pixels; a side is at most %d: lower dpi", p, dpi, w, h, l.MaxImageDimension)
		}
		if w*h > float64(l.MaxImagePixels) {
			return nil, herr.Newf(office.ReasonOutputTooLarge, "page %d at %d dpi is %.0f pixels; at most %d per image: lower dpi", p, dpi, w*h, l.MaxImagePixels)
		}
		total += int64(w*h) * 4
		if total > l.MaxImageBytes {
			return nil, herr.Newf(office.ReasonOutputTooLarge, "the chosen pages at %d dpi need more than %d image bytes: choose fewer pages or lower dpi", dpi, l.MaxImageBytes)
		}
		plan = append(plan, Planned{Page: p, Width: int(w), Height: int(h)})
	}
	return plan, nil
}

func pixels(points float64, dpi int) float64 {
	return math.Max(1, math.Ceil(points*float64(dpi)/72))
}

// Options configure a Rasterizer.
type Options struct {
	Exporter    office.PageExporter
	Limits      Limits
	MaxPDFBytes int64
}

// Rasterizer is the only office.Rasterizer: one export per chosen page.
type Rasterizer struct {
	exp      office.PageExporter
	limits   Limits
	maxBytes int64
}

var _ office.Rasterizer = (*Rasterizer)(nil)

// New returns a Rasterizer over o.Exporter.
func New(o Options) (*Rasterizer, error) {
	if o.Exporter == nil {
		return nil, fmt.Errorf("office/raster: no page exporter")
	}
	if o.MaxPDFBytes <= 0 {
		o.MaxPDFBytes = DefaultMaxPDFBytes
	}
	return &Rasterizer{exp: o.Exporter, limits: withDefaults(o.Limits), maxBytes: o.MaxPDFBytes}, nil
}

// Images renders pages of the PDF at pdf into a fresh directory under dir,
// removed again when the call fails. lim narrows r's limits for this call.
func (r *Rasterizer) Images(ctx context.Context, pdf, dir string, pages []int, dpi int, lim office.ImageLimits) (imgs []office.Image, err error) {
	limits := r.limits.Narrow(lim)
	b, err := readBounded(pdf, r.maxBytes)
	if err != nil {
		return nil, err
	}
	sizes, err := PageSizes(b)
	if err != nil {
		return nil, herr.Newf(office.ReasonInvalidDocument, "cannot read the page sizes of %q: %v", filepath.Base(pdf), err)
	}
	plan, err := Plan(sizes, pages, dpi, limits)
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp(dir, "pages-")
	if err != nil {
		return nil, herr.Wrap(office.ReasonFailed, err, "preparing the page directory")
	}
	defer func() {
		if err != nil {
			os.RemoveAll(work)
		}
	}()
	in := filepath.Join(work, "document.pdf")
	if err := os.WriteFile(in, b, 0o600); err != nil {
		return nil, herr.Wrap(office.ReasonFailed, err, "copying the PDF")
	}
	defer os.Remove(in)
	var total int64
	for _, p := range plan {
		out := filepath.Join(work, fmt.Sprintf("page-%d.png", p.Page))
		if err := r.exp.ExportPage(ctx, in, out, p.Page, p.Width, p.Height); err != nil {
			return nil, err
		}
		img, err := check(ctx, out, p, limits, limits.MaxImageBytes-total)
		if err != nil {
			return nil, err
		}
		total += img.Size
		imgs = append(imgs, img)
	}
	return imgs, nil
}

// check verifies an exported page is a PNG of the planned size, reading at
// most room bytes of it. The PNG is untrusted output of the engine, so it is
// read through image admission (attachments.AdmitImage, the one decoder of
// untrusted images, DH-D-STORAGE-4) under the page limits; the limits leave a
// page within them as it is, so the size read back is the PNG's own.
func check(ctx context.Context, path string, p Planned, l Limits, room int64) (office.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return office.Image{}, herr.Wrap(office.ReasonInvalidOutput, err, "reading a page image")
	}
	defer f.Close()
	room = max(room, 0)
	data, err := io.ReadAll(io.LimitReader(f, min(room, math.MaxInt64-1)+1))
	if err != nil {
		return office.Image{}, herr.Wrap(office.ReasonInvalidOutput, err, "reading a page image")
	}
	if int64(len(data)) > room {
		return office.Image{}, herr.Newf(office.ReasonOutputTooLarge, "the page images exceed %d bytes", l.MaxImageBytes)
	}
	a, err := attachments.AdmitImage(ctx, data, attachments.ImageLimits{
		MaxBytes:     int64(len(data)),
		MaxPixels:    l.MaxImagePixels,
		MaxSide:      l.MaxImageDimension,
		MaxGIFFrames: 1,
		BudgetPixels: l.MaxImagePixels,
		MaxLongEdge:  l.MaxImageDimension,
		TargetBytes:  len(data),
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return office.Image{}, err
		}
		return office.Image{}, herr.Wrap(office.ReasonInvalidOutput, err, fmt.Sprintf("page %d is not a valid PNG", p.Page))
	}
	if a.MediaType != "image/png" {
		return office.Image{}, herr.Newf(office.ReasonInvalidOutput, "page %d is %s, not a PNG", p.Page, a.MediaType)
	}
	if a.Width != p.Width || a.Height != p.Height {
		return office.Image{}, herr.Newf(office.ReasonInvalidOutput, "page %d is %dx%d, not the %dx%d asked for", p.Page, a.Width, a.Height, p.Width, p.Height)
	}
	return office.Image{Page: p.Page, Width: p.Width, Height: p.Height, Path: path, Size: int64(len(data))}, nil
}

func readBounded(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, herr.Wrap(office.ReasonFailed, err, "opening the PDF")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, herr.Wrap(office.ReasonFailed, err, "reading the PDF")
	}
	if int64(len(b)) > max {
		return nil, herr.Newf(office.ReasonInputTooLarge, "the PDF is over %d bytes", max)
	}
	return b, nil
}
