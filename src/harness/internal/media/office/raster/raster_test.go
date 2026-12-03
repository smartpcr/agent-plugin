package raster_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/raster"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const fixture = "testdata/three-pages.pdf"

// The fixture's pages: inherited MediaBox, inherited Rotate 90 and an indirect
// MediaBox with Rotate 0; an object inside a stream is not a page.
var fixtureSizes = []raster.Size{{Width: 612, Height: 792}, {Width: 792, Height: 612}, {Width: 300, Height: 400}}

func TestPageSizes(t *testing.T) {
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	got, err := raster.PageSizes(b)
	if err != nil || !slices.Equal(got, fixtureSizes) {
		t.Fatalf("PageSizes = %v, %v; want %v", got, err, fixtureSizes)
	}
}

// A PDF 1.5 file whose catalog, page tree and pages are all packed in a
// FlateDecode object stream, with a cross-reference stream for a trailer.
func TestPageSizesInObjectStreams(t *testing.T) {
	b, err := os.ReadFile("testdata/object-streams.pdf")
	if err != nil {
		t.Fatal(err)
	}
	want := []raster.Size{{Width: 595, Height: 842}, {Width: 842, Height: 595}}
	if got, err := raster.PageSizes(b); err != nil || !slices.Equal(got, want) {
		t.Fatalf("PageSizes = %v, %v; want %v", got, err, want)
	}
}

func TestPageSizesRefuses(t *testing.T) {
	for name, doc := range map[string]string{
		"not a PDF":   "PK\x03\x04",
		"no catalog":  "%PDF-1.7\n1 0 obj << /Type /Page >> endobj\n",
		"no tree":     "%PDF-1.7\n1 0 obj << /Type /Catalog >> endobj\ntrailer << /Root 1 0 R >>",
		"missing obj": "%PDF-1.7\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\ntrailer << /Root 1 0 R >>",
		"lzw objstm":  "%PDF-1.7\n5 0 obj << /Type /ObjStm /N 1 /First 4 /Filter /LZWDecode /Length 1 >>\nstream\nx\nendstream\nendobj\ntrailer << /Root 1 0 R >>",
		"bad objstm":  "%PDF-1.7\n5 0 obj << /Type /ObjStm /N 2 /First 4 /Length 9 >>\nstream\n1 0 <<>>\nendstream\nendobj\ntrailer << /Root 1 0 R >>",
		// first+off overflows int; the check must not wrap to admit the offset.
		"max-int objstm offset": "%PDF-1.7\n5 0 obj << /Type /ObjStm /N 1 /First 22 /Length 26 >>\nstream\n1 9223372036854775807 <<>>\nendstream\nendobj\ntrailer << /Root 1 0 R >>",
		"huge objstm /First":    "%PDF-1.7\n5 0 obj << /Type /ObjStm /N 1 /First 99999999999999999999 /Length 6 >>\nstream\n1 0 <<>>\nendstream\nendobj\ntrailer << /Root 1 0 R >>",
		"huge objstm /N":        "%PDF-1.7\n5 0 obj << /Type /ObjStm /N 99999999999999999999 /First 4 /Length 6 >>\nstream\n1 0 <<>>\nendstream\nendobj\ntrailer << /Root 1 0 R >>",
		"cycle":                 "%PDF-1.7\n1 0 obj << /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [2 0 R] >> endobj\ntrailer << /Root 1 0 R >>",
		"no MediaBox":           "%PDF-1.7\n1 0 obj << /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [3 0 R] >> endobj\n3 0 obj << /Type /Page >> endobj\ntrailer << /Root 1 0 R >>",
		"empty box":             "%PDF-1.7\n1 0 obj << /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [3 0 R] >> endobj\n3 0 obj << /Type /Page /MediaBox [0 0 0 9] >> endobj\ntrailer << /Root 1 0 R >>",
		"no pages":              "%PDF-1.7\n1 0 obj << /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [] >> endobj\ntrailer << /Root 1 0 R >>",
		"bad kid":               "%PDF-1.7\n1 0 obj << /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [7] >> endobj\ntrailer << /Root 1 0 R >>",
	} {
		if got, err := raster.PageSizes([]byte(doc)); err == nil {
			t.Errorf("%s: PageSizes = %v, want an error", name, got)
		}
	}
}

func TestPlan(t *testing.T) {
	small := raster.Limits{MaxImages: 2, MaxImagePixels: 10_000, MaxImageDimension: 120, MaxImageBytes: 70_000}
	// At 24 dpi the pages are 204x264, 264x204 and 100x134 pixels.
	for _, c := range []struct {
		name  string
		pages []int
		dpi   int
		l     raster.Limits
		want  herr.Reason
		say   string
	}{
		{"dpi low", nil, 23, raster.Limits{}, office.ReasonInvalidRequest, "outside 24 to 600"},
		{"dpi high", nil, 601, raster.Limits{}, office.ReasonInvalidRequest, "outside 24 to 600"},
		{"no page 0", []int{0}, 24, raster.Limits{}, office.ReasonInvalidRequest, "page 0 does not exist"},
		{"no page 4", []int{4}, 24, raster.Limits{}, office.ReasonInvalidRequest, "has 3 pages"},
		{"twice", []int{1, 1}, 24, raster.Limits{}, office.ReasonInvalidRequest, "chosen twice"},
		{"count", nil, 24, small, office.ReasonOutputTooLarge, "at most 2 images"},
		{"side", []int{1}, 24, small, office.ReasonOutputTooLarge, "a side is at most 120"},
		{"pixels", []int{3}, 24, raster.Limits{MaxImagePixels: 10_000}, office.ReasonOutputTooLarge, "at most 10000 per image"},
		{"total bytes", []int{3, 2}, 24, raster.Limits{MaxImageBytes: 100 * 134 * 4}, office.ReasonOutputTooLarge, "image bytes"},
	} {
		if _, err := raster.Plan(fixtureSizes, c.pages, c.dpi, c.l); herr.Kind(err) != c.want || !strings.Contains(fmt.Sprint(err), c.say) {
			t.Errorf("%s: Plan = %v, want %s saying %q", c.name, err, c.want, c.say)
		}
	}
	plan, err := raster.Plan(fixtureSizes, []int{3, 1}, 0, raster.Limits{})
	want := []raster.Planned{{Page: 3, Width: 600, Height: 800}, {Page: 1, Width: 1224, Height: 1584}}
	if err != nil || !slices.Equal(plan, want) {
		t.Fatalf("Plan at the default dpi = %v, %v; want %v", plan, err, want)
	}
	if plan, err := raster.Plan(fixtureSizes, nil, 24, raster.Limits{}); err != nil || len(plan) != 3 {
		t.Fatalf("no pages chosen = %v, %v; want every page", plan, err)
	}
}

// exporter is an in-process PageExporter that writes PNGs and counts calls.
type exporter struct {
	calls []int
	grow  int // pixels added to the width asked for
	err   error
}

func (e *exporter) ExportPage(_ context.Context, in, out string, page, w, h int) error {
	e.calls = append(e.calls, page)
	if e.err != nil {
		return e.err
	}
	if filepath.Dir(in) != filepath.Dir(out) {
		return errors.New("in and out in different directories")
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w+e.grow, h))); err != nil {
		return err
	}
	return os.WriteFile(out, buf.Bytes(), 0o600)
}

func TestImages(t *testing.T) {
	pdf, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("chosen pages in order, one export each", func(t *testing.T) {
		exp := &exporter{}
		r, _ := raster.New(raster.Options{Exporter: exp})
		dir := t.TempDir()
		imgs, err := r.Images(t.Context(), pdf, dir, []int{3, 1}, 24, office.ImageLimits{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(exp.calls, []int{3, 1}) || len(imgs) != 2 {
			t.Fatalf("exported %v, made %d images", exp.calls, len(imgs))
		}
		if i := imgs[0]; i.Page != 3 || i.Width != 100 || i.Height != 134 || i.Size <= 0 || !strings.HasPrefix(i.Path, dir) {
			t.Fatalf("first image = %+v", i)
		}
		entries, _ := os.ReadDir(filepath.Dir(imgs[0].Path))
		if len(entries) != 2 {
			t.Fatalf("page directory holds %d entries, want the two PNGs", len(entries))
		}
	})
	t.Run("limits refuse before any export", func(t *testing.T) {
		for name, l := range map[string]raster.Limits{
			"count":  {MaxImages: 1},
			"side":   {MaxImageDimension: 200},
			"pixels": {MaxImagePixels: 50_000},
			"bytes":  {MaxImageBytes: 300_000},
		} {
			exp := &exporter{}
			r, _ := raster.New(raster.Options{Exporter: exp, Limits: l})
			dir := t.TempDir()
			if _, err := r.Images(t.Context(), pdf, dir, []int{1, 2}, 24, office.ImageLimits{}); herr.Kind(err) != office.ReasonOutputTooLarge {
				t.Errorf("%s: Images = %v, want %s", name, err, office.ReasonOutputTooLarge)
			}
			if entries, _ := os.ReadDir(dir); len(exp.calls) != 0 || len(entries) != 0 {
				t.Errorf("%s: %d exports and %d entries before the refusal", name, len(exp.calls), len(entries))
			}
		}
	})
	t.Run("an image not of the planned size is refused", func(t *testing.T) {
		r, _ := raster.New(raster.Options{Exporter: &exporter{grow: 1}})
		dir := t.TempDir()
		if _, err := r.Images(t.Context(), pdf, dir, []int{2}, 24, office.ImageLimits{}); herr.Kind(err) != office.ReasonInvalidOutput {
			t.Fatalf("Images = %v, want %s", err, office.ReasonInvalidOutput)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("a failed call left %d entries", len(entries))
		}
	})
	t.Run("engine errors pass through", func(t *testing.T) {
		boom := herr.New(office.ReasonTimeout, "slow")
		r, _ := raster.New(raster.Options{Exporter: &exporter{err: boom}})
		if _, err := r.Images(t.Context(), pdf, t.TempDir(), nil, 24, office.ImageLimits{}); !errors.Is(err, boom) {
			t.Fatalf("Images = %v, want %v", err, boom)
		}
	})
	t.Run("an unreadable PDF", func(t *testing.T) {
		r, _ := raster.New(raster.Options{Exporter: &exporter{}, MaxPDFBytes: 10})
		if _, err := r.Images(t.Context(), pdf, t.TempDir(), nil, 24, office.ImageLimits{}); herr.Kind(err) != office.ReasonInputTooLarge {
			t.Fatalf("over MaxPDFBytes = %v", err)
		}
		bad := filepath.Join(t.TempDir(), "bad.pdf")
		os.WriteFile(bad, []byte("%PDF-1.7\nnothing"), 0o600)
		r, _ = raster.New(raster.Options{Exporter: &exporter{}})
		if _, err := r.Images(t.Context(), bad, t.TempDir(), nil, 24, office.ImageLimits{}); herr.Kind(err) != office.ReasonInvalidDocument {
			t.Fatalf("no page tree = %v", err)
		}
		if _, err := r.Images(t.Context(), filepath.Join(t.TempDir(), "gone.pdf"), t.TempDir(), nil, 24, office.ImageLimits{}); herr.Kind(err) != office.ReasonFailed {
			t.Fatalf("missing file = %v", err)
		}
	})
	if _, err := raster.New(raster.Options{}); err == nil {
		t.Fatal("New accepted no exporter")
	}
}
