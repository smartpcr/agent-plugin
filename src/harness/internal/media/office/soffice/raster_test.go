package soffice_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/raster"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// pageRecords are the fake's "page" lines without the pid: "<page> <w>x<h>".
func pageRecords(t *testing.T, record string) []string {
	t.Helper()
	var out []string
	for _, l := range fakesoffice.Records(t, record) {
		if f := strings.Fields(l); len(f) == 4 && f[0] == "page" {
			out = append(out, f[2]+" "+f[3])
		}
	}
	return out
}

func conversions(t *testing.T, record string) int {
	t.Helper()
	n := 0
	for _, l := range fakesoffice.Records(t, record) {
		if strings.HasPrefix(l, "convert ") {
			n++
		}
	}
	return n
}

// TestPageImages: the fake engine executable as the per-page exporter over a
// committed multi-page PDF (DH-T-LIBREOFFICEKIT-5, DH-T-MEDIA-2).
func TestPageImages(t *testing.T) {
	bin := fakesoffice.Build(t)
	pdf, err := filepath.Abs("../raster/testdata/three-pages.pdf")
	if err != nil {
		t.Fatal(err)
	}
	setup := func(t *testing.T, fo fakesoffice.Options, l raster.Limits) (*soffice.Engine, *raster.Rasterizer, string) {
		fo.Record = filepath.Join(t.TempDir(), "record")
		e := newEngine(t, soffice.Options{Config: soffice.Config{Path: bin}, Env: subprocess.Env(fo.Env()), Plan: unconfined()}, &recorder{})
		r, err := raster.New(raster.Options{Exporter: e, Limits: l})
		if err != nil {
			t.Fatal(err)
		}
		return e, r, fo.Record
	}

	// The PNG run draws the first page of what it is given, so a page other
	// than the first comes out only when the PDF run cut it out first.
	t.Run("two engine runs per chosen page, cut then drawn, in order", func(t *testing.T) {
		_, r, record := setup(t, fakesoffice.Options{}, raster.Limits{})
		imgs, err := r.Images(t.Context(), pdf, t.TempDir(), []int{3, 1}, 24, office.ImageLimits{})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := pageRecords(t, record), []string{"3 100x134", "1 204x264"}; !slices.Equal(got, want) {
			t.Fatalf("the engine exported %v, want %v", got, want)
		}
		if len(imgs) != 2 || imgs[0].Page != 3 || imgs[1].Width != 204 {
			t.Fatalf("images = %+v", imgs)
		}
		if n := conversions(t, record); n != 4 {
			t.Fatalf("%d engine runs, want 4", n)
		}
	})
	t.Run("limits refuse before any engine run", func(t *testing.T) {
		for name, l := range map[string]raster.Limits{
			"count":  {MaxImages: 2},
			"side":   {MaxImageDimension: 263},
			"pixels": {MaxImagePixels: 204*264 - 1},
			"bytes":  {MaxImageBytes: 2 * 204 * 264 * 4},
		} {
			_, r, record := setup(t, fakesoffice.Options{}, l)
			if _, err := r.Images(t.Context(), pdf, t.TempDir(), nil, 24, office.ImageLimits{}); herr.Kind(err) != office.ReasonOutputTooLarge {
				t.Errorf("%s: Images = %v, want %s", name, err, office.ReasonOutputTooLarge)
			}
			if n := conversions(t, record); n != 0 {
				t.Errorf("%s: %d engine runs before the refusal", name, n)
			}
		}
	})
	t.Run("a PNG of another size is invalid output", func(t *testing.T) {
		_, r, _ := setup(t, fakesoffice.Options{WrongPNGSize: true}, raster.Limits{})
		if _, err := r.Images(t.Context(), pdf, t.TempDir(), []int{2}, 24, office.ImageLimits{}); herr.Kind(err) != office.ReasonInvalidOutput {
			t.Fatalf("Images = %v, want %s", err, office.ReasonInvalidOutput)
		}
	})
	t.Run("a release before 7.4 cannot export one page", func(t *testing.T) {
		_, r, record := setup(t, fakesoffice.Options{Version: "LibreOffice 7.3.7.2 30(Build:2)"}, raster.Limits{})
		_, err := r.Images(t.Context(), pdf, t.TempDir(), []int{1}, 24, office.ImageLimits{})
		if herr.Kind(err) != office.ReasonUnavailable || !strings.Contains(err.Error(), "older than 7.4.0") {
			t.Fatalf("Images = %v", err)
		}
		if n := conversions(t, record); n != 0 {
			t.Fatalf("%d engine runs", n)
		}
	})
	t.Run("bad requests", func(t *testing.T) {
		e, _, _ := setup(t, fakesoffice.Options{}, raster.Limits{})
		dir := t.TempDir()
		for _, c := range [][2]string{{"a.docx", "a.png"}, {"a.pdf", "a.jpg"}} {
			if err := e.ExportPage(t.Context(), filepath.Join(dir, c[0]), filepath.Join(dir, c[1]), 1, 10, 10); herr.Kind(err) != office.ReasonInvalidRequest {
				t.Errorf("%v: ExportPage = %v", c, err)
			}
		}
		if err := e.ExportPage(t.Context(), filepath.Join(dir, "a.pdf"), filepath.Join(dir, "a.png"), 0, 10, 10); herr.Kind(err) != office.ReasonInvalidRequest {
			t.Errorf("page 0: ExportPage = %v", err)
		}
	})

	// Scenario: page images of a PDF source through office.service.
	t.Run("service images", func(t *testing.T) {
		e, r, record := setup(t, fakesoffice.Options{}, raster.Limits{})
		s, err := core.New(core.Options{Engine: e, Rasterizer: r, Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		b, err := os.ReadFile(pdf)
		if err != nil {
			t.Fatal(err)
		}
		src := office.Source{Key: "three.pdf", Ext: office.FormatPDF, Size: int64(len(b)),
			Open: func(context.Context) (io.ReadCloser, fs.Version, error) {
				return io.NopCloser(bytes.NewReader(b)), fs.Version{}, nil
			}}
		imgs, res, err := s.Images(t.Context(), src, []int{2}, 48, t.TempDir(), office.ImageLimits{})
		if err != nil {
			t.Fatal(err)
		}
		defer res.Release()
		if len(imgs) != 1 || imgs[0].Width != 528 || imgs[0].Height != 408 || res.Pages() != 3 {
			t.Fatalf("images = %+v, pages = %d", imgs, res.Pages())
		}
		if got := pageRecords(t, record); !slices.Equal(got, []string{"2 528x408"}) {
			t.Fatalf("the engine exported %v", got)
		}
		if _, _, err := s.Images(t.Context(), src, []int{9}, 48, t.TempDir(), office.ImageLimits{}); herr.Kind(err) != office.ReasonInvalidRequest {
			t.Fatalf("page 9 = %v", err)
		}
		none, _ := core.New(core.Options{Engine: e, Dir: t.TempDir()})
		t.Cleanup(func() { none.Close() })
		if _, _, err := none.Images(t.Context(), src, nil, 0, t.TempDir(), office.ImageLimits{}); herr.Kind(err) != office.ReasonUnavailable {
			t.Fatalf("no rasterizer = %v", err)
		}
	})
}
