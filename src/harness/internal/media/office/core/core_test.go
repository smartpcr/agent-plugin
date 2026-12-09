package core

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// engine is an in-process office.Engine: it counts calls, can hold each call
// until gate closes, and writes out with write.
type engine struct {
	mu       sync.Mutex
	calls    int
	status   office.Status
	gate     chan struct{}
	started  chan struct{}
	canceled atomic.Bool
	currents atomic.Int32
	probed   atomic.Int32 // freshness checks that have returned
	// probe, when set, holds each freshness check until it closes or the
	// check's context ends; probing is told when one is held.
	probe, probing chan struct{}
	// linger, when set, holds a cancelled call until it closes.
	linger chan struct{}
	write  func(out string) error
	ranges []office.Range // under mu
	// rangePages is the pages a range prints on (zero: one), under mu.
	rangePages int
}

func newEngine() *engine {
	return &engine{status: office.Status{State: office.StateAvailable, Generation: 1,
		Engine: office.EngineInfo{Provider: "fake", Path: "/fake/soffice", Version: "24.2.0"}},
		started: make(chan struct{}, 16)}
}

func (e *engine) Info() office.EngineInfo { return e.Status().Engine }
func (e *engine) Status() office.Status   { e.mu.Lock(); defer e.mu.Unlock(); return e.status }

// Current counts each freshness check the service makes.
func (e *engine) Current(ctx context.Context) office.Status {
	e.currents.Add(1)
	defer e.probed.Add(1)
	if e.probe != nil {
		e.probing <- struct{}{}
		select {
		case <-e.probe:
		case <-ctx.Done():
		}
	}
	return e.Status()
}

func (e *engine) set(s office.Status) { e.mu.Lock(); e.status = s; e.mu.Unlock() }
func (e *engine) ToPDF(ctx context.Context, in, out string) error {
	return e.run(ctx, out)
}
func (e *engine) Convert(ctx context.Context, in, out string, _ office.Format, _ string) error {
	return e.run(ctx, out)
}
func (e *engine) Recalculate(ctx context.Context, in, out string, _ office.Format) error {
	return e.run(ctx, out)
}

func (e *engine) RenderRange(ctx context.Context, in, out string, r office.Range) error {
	e.mu.Lock()
	e.ranges = append(e.ranges, r)
	pages := max(e.rangePages, 1)
	e.mu.Unlock()
	if e.write == nil {
		return os.WriteFile(out, []byte(fakesoffice.PDFPages(pages)), 0o600)
	}
	return e.run(ctx, out)
}

func (e *engine) count() int { e.mu.Lock(); defer e.mu.Unlock(); return e.calls }

func (e *engine) run(ctx context.Context, out string) error {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	e.started <- struct{}{}
	if e.gate != nil {
		select {
		case <-e.gate:
		case <-ctx.Done():
			e.canceled.Store(true)
			if e.linger != nil {
				<-e.linger
			}
			return context.Cause(ctx)
		}
	}
	if e.write != nil {
		return e.write(out)
	}
	return os.WriteFile(out, []byte(fakesoffice.PDF), 0o600)
}

// docx is a ZIP of n entries; declared, when set, is each entry's declared size.
func docx(t *testing.T, n int, declared uint64, salt string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for i := range n {
		body := []byte(salt + fmt.Sprint(i))
		if declared > 0 {
			w, err := zw.CreateRaw(&zip.FileHeader{Name: fmt.Sprintf("e%d", i), Method: zip.Store,
				CompressedSize64: uint64(len(body)), UncompressedSize64: declared})
			if err != nil {
				t.Fatal(err)
			}
			w.Write(body)
			continue
		}
		w, _ := zw.Create(fmt.Sprintf("e%d", i))
		w.Write(body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// source is an authorised source over body that counts its opens.
func source(key string, ext office.Format, body []byte, v fs.Version, opens *atomic.Int32) office.Source {
	return office.Source{Key: key, Ext: ext, Size: int64(len(body)), Version: v,
		Open: func(context.Context) (io.ReadCloser, fs.Version, error) {
			opens.Add(1)
			return io.NopCloser(bytes.NewReader(body)), v, nil
		}}
}

func newService(t *testing.T, c Config, e office.Engine) *Service {
	t.Helper()
	s, err := New(Options{Config: c, Engine: e, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func until(t *testing.T, ok func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	procwait.Until(ctx, t, ok)
}

// spawn runs f on a goroutine the test waits for when it ends.
func spawn(t *testing.T, f func()) {
	done := make(chan struct{})
	t.Cleanup(func() { <-done })
	go func() { defer close(done); f() }()
}

func (s *Service) locked(f func() bool) func() bool {
	return func() bool { s.mu.Lock(); defer s.mu.Unlock(); return f() }
}

func read(t *testing.T, r office.Result) string {
	t.Helper()
	rc, err := r.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return string(b)
}

// scratchless reports whether the run directory holds nothing but the cache.
func scratchless(s *Service) bool {
	entries, _ := os.ReadDir(s.dir)
	return len(entries) == 1 && entries[0].Name() == "cache"
}

// DH-T-MEDIA-1: reader, queue and source-byte bounds refuse before the source
// is opened; a wait past queueWait ends as office/busy.
func TestAdmissionRefusesBeforeOpen(t *testing.T) {
	refused := func(t *testing.T, s *Service, src office.Source, opens *atomic.Int32, want herr.Reason) {
		t.Helper()
		if _, err := s.PDF(t.Context(), src); herr.Kind(err) != want {
			t.Fatalf("PDF = %v, want %s", err, want)
		}
		if opens.Load() != 0 {
			t.Fatalf("a refused call opened its source %d times", opens.Load())
		}
	}
	hold := func(t *testing.T, c Config) (*Service, *engine, chan error) {
		e := newEngine()
		e.gate = make(chan struct{})
		s := newService(t, c, e)
		var opens atomic.Int32
		done := make(chan error, 1)
		spawn(t, func() {
			r, err := s.PDF(context.Background(), source("held.docx", office.FormatDOCX, docx(t, 1, 0, "held"), fs.Version{}, &opens))
			if r != nil {
				r.Release()
			}
			done <- err
		})
		<-e.started
		t.Cleanup(func() {
			close(e.gate)
			if err := <-done; err != nil {
				t.Errorf("held call = %v", err)
			}
		})
		return s, e, done
	}

	t.Run("input over maxInputBytes", func(t *testing.T) {
		s := newService(t, Config{MaxInputBytes: 10}, newEngine())
		var opens atomic.Int32
		refused(t, s, source("big.docx", office.FormatDOCX, make([]byte, 11), fs.Version{}, &opens), &opens, office.ReasonInputTooLarge)
	})
	t.Run("readers", func(t *testing.T) {
		s, _, _ := hold(t, Config{MaxReaders: 1})
		var opens atomic.Int32
		refused(t, s, source("b.docx", office.FormatDOCX, docx(t, 1, 0, "b"), fs.Version{}, &opens), &opens, office.ReasonBusy)
	})
	t.Run("source bytes", func(t *testing.T) {
		s, _, _ := hold(t, Config{MaxSourceBytes: 200, MaxInputBytes: 200})
		var opens atomic.Int32
		refused(t, s, source("b.docx", office.FormatDOCX, make([]byte, 150), fs.Version{}, &opens), &opens, office.ReasonBusy)
	})
	t.Run("queue and queueWait", func(t *testing.T) {
		s, _, _ := hold(t, Config{MaxConcurrent: 1, MaxQueued: 1, QueueWait: 300 * time.Millisecond})
		var opensB, opensC atomic.Int32
		waited := make(chan error, 1)
		spawn(t, func() {
			_, err := s.PDF(context.Background(), source("b.docx", office.FormatDOCX, docx(t, 1, 0, "b"), fs.Version{}, &opensB))
			waited <- err
		})
		until(t, s.locked(func() bool { return s.queued == 1 }))
		refused(t, s, source("c.docx", office.FormatDOCX, docx(t, 1, 0, "c"), fs.Version{}, &opensC), &opensC, office.ReasonBusy)
		if err := <-waited; herr.Kind(err) != office.ReasonBusy {
			t.Fatalf("queued call = %v, want office/busy after queueWait", err)
		}
	})
}

// DH-T-MEDIA-1 and -2: two readers of the same bytes at different paths share
// one job; one reader's cancellation leaves the other's result intact.
func TestSharingAndCancellation(t *testing.T) {
	e := newEngine()
	e.gate = make(chan struct{})
	s := newService(t, Config{}, e)
	body := docx(t, 2, 0, "same")
	var opens atomic.Int32
	ctxA, cancelA := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	spawn(t, func() {
		_, err := s.PDF(ctxA, source("a/one.docx", office.FormatDOCX, body, fs.Version{}, &opens))
		errA <- err
	})
	<-e.started
	type answer struct {
		r   office.Result
		err error
	}
	b := make(chan answer, 1)
	spawn(t, func() {
		r, err := s.PDF(context.Background(), source("b/two.docx", office.FormatDOCX, body, fs.Version{}, &opens))
		b <- answer{r, err}
	})
	until(t, s.locked(func() bool {
		joined := false
		for _, j := range s.jobs {
			joined = j.readers == 2
		}
		return joined
	}))
	cancelA()
	if err := <-errA; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled reader = %v", err)
	}
	close(e.gate)
	got := <-b
	if got.err != nil || read(t, got.r) != fakesoffice.PDF || got.r.Pages() != 1 || got.r.Engine().Version != "24.2.0" {
		t.Fatalf("remaining reader = %v (pages %v)", got.err, got.r)
	}
	got.r.Release()
	if e.count() != 1 || e.canceled.Load() {
		t.Fatalf("engine ran %d times (cancelled %v), want one shared run", e.count(), e.canceled.Load())
	}
	if !scratchless(s) {
		t.Fatal("a scratch directory outlived its job")
	}

	t.Run("the last reader's cancellation cancels the job", func(t *testing.T) {
		e := newEngine()
		e.gate = make(chan struct{})
		defer close(e.gate)
		s := newService(t, Config{}, e)
		ctx, cancel := context.WithCancel(context.Background())
		errC := make(chan error, 1)
		spawn(t, func() {
			_, err := s.PDF(ctx, source("c.docx", office.FormatDOCX, body, fs.Version{}, &opens))
			errC <- err
		})
		<-e.started
		cancel()
		if err := <-errC; !errors.Is(err, context.Canceled) {
			t.Fatalf("PDF = %v", err)
		}
		until(t, e.canceled.Load)
		until(t, func() bool { return scratchless(s) })
	})
}

// DH-T-MEDIA-2: a cache hit still opens the source once; a changed generation
// drops cached results, and a held result outlives its eviction.
func TestCache(t *testing.T) {
	e := newEngine()
	s := newService(t, Config{}, e)
	body := docx(t, 1, 0, "cached")
	v := fs.Version{Meta: "size=1;mtime=1"}
	var opens atomic.Int32
	src := source("doc.docx", office.FormatDOCX, body, v, &opens)
	r1, err := s.PDF(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.PDF(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	r3, err := s.PDF(t.Context(), source("elsewhere.docx", office.FormatDOCX, body, fs.Version{}, &opens))
	if err != nil {
		t.Fatal(err)
	}
	if e.count() != 1 || opens.Load() != 3 {
		t.Fatalf("engine ran %d times and sources opened %d times, want 1 and 3", e.count(), opens.Load())
	}
	r2.Release()
	r3.Release()

	e.mu.Lock()
	e.status.Generation++
	e.mu.Unlock()
	r4, err := s.PDF(t.Context(), src)
	if err != nil || e.count() != 2 {
		t.Fatalf("after a new generation: %v, engine ran %d times, want 2", err, e.count())
	}
	if read(t, r1) != fakesoffice.PDF {
		t.Fatal("a held result became unreadable when the cache dropped it")
	}
	path := r1.(*result).e.path
	r1.Release()
	r1.Release()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a dropped result's file survived its release: %v", err)
	}
	r4.Release()

	t.Run("bounded by entries", func(t *testing.T) {
		s := newService(t, Config{MaxCachedEntries: 1}, newEngine())
		var opens atomic.Int32
		a, _ := s.PDF(t.Context(), source("a.docx", office.FormatDOCX, docx(t, 1, 0, "a"), fs.Version{}, &opens))
		b, _ := s.PDF(t.Context(), source("b.docx", office.FormatDOCX, docx(t, 1, 0, "b"), fs.Version{}, &opens))
		a.Release()
		b.Release()
		if files, _ := os.ReadDir(filepath.Join(s.dir, "cache")); len(files) != 1 {
			t.Fatalf("cache holds %d files, want 1", len(files))
		}
	})
}

func TestSourceChanged(t *testing.T) {
	e := newEngine()
	s := newService(t, Config{}, e)
	src := office.Source{Key: "doc.docx", Ext: office.FormatDOCX, Size: 4, Version: fs.Version{Meta: "v1"},
		Open: func(context.Context) (io.ReadCloser, fs.Version, error) {
			return io.NopCloser(bytes.NewReader(docx(t, 1, 0, "x"))), fs.Version{Meta: "v2"}, nil
		}}
	if _, err := s.Convert(t.Context(), src, office.Target{Format: office.FormatODT}); herr.Kind(err) != office.ReasonSourceChanged {
		t.Fatalf("Convert = %v", err)
	}
	if e.count() != 0 {
		t.Fatal("the engine ran on a changed source")
	}
}

// DH-T-LIBREOFFICEKIT-2: archive limits and the signature are checked before
// the engine starts.
func TestInputChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		body []byte
		want herr.Reason
	}{
		"too many entries":       {docx(t, 5, 0, "x"), office.ReasonInputTooLarge},
		"declared size too big":  {docx(t, 2, 600, "x"), office.ReasonInputTooLarge},
		"not a zip":              {[]byte("plain text, not a document"), office.ReasonInvalidDocument},
		"a zip header, no zip":   {[]byte("PK\x03\x04 and nothing else"), office.ReasonInvalidDocument},
		"declared input too big": {nil, office.ReasonInputTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEngine()
			s := newService(t, Config{MaxArchiveEntries: 4, MaxUncompressedBytes: 1000, MaxInputBytes: 1 << 10}, e)
			var opens atomic.Int32
			src := source("doc.docx", office.FormatDOCX, tc.body, fs.Version{}, &opens)
			if tc.body == nil {
				// The caller declared a small size; the stream is larger.
				src = source("doc.docx", office.FormatDOCX, make([]byte, 2<<10), fs.Version{}, &opens)
				src.Size = 10
			}
			if _, err := s.Recalculate(t.Context(), src, office.FormatXLSX); herr.Kind(err) != tc.want {
				t.Fatalf("Recalculate = %v, want %s", err, tc.want)
			}
			if e.count() != 0 || !scratchless(s) {
				t.Fatalf("engine ran %d times; scratch left: %v", e.count(), !scratchless(s))
			}
		})
	}
}

// The output is one regular file within maxOutputBytes with the signature of
// its format (DH-T-MEDIA-5's service half).
func TestOutputChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		write func(out string) error
		want  herr.Reason
	}{
		"oversized":     {func(out string) error { return os.WriteFile(out, bytes.Repeat([]byte("%PDF-"), 100), 0o600) }, office.ReasonOutputTooLarge},
		"mis-signed":    {func(out string) error { return os.WriteFile(out, []byte("<html>"), 0o600) }, office.ReasonInvalidOutput},
		"missing":       {func(string) error { return nil }, office.ReasonInvalidOutput},
		"a directory":   {func(out string) error { return os.Mkdir(out, 0o700) }, office.ReasonInvalidOutput},
		"no page tree":  {func(out string) error { return os.WriteFile(out, []byte("%PDF-1.7\n%%EOF\n"), 0o600) }, office.ReasonInvalidOutput},
		"engine failed": {func(string) error { return herr.New(office.ReasonFailed, "LibreOffice exited 1") }, office.ReasonFailed},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEngine()
			e.write = tc.write
			s := newService(t, Config{MaxOutputBytes: 64}, e)
			var opens atomic.Int32
			if _, err := s.PDF(t.Context(), source("d.docx", office.FormatDOCX, docx(t, 1, 0, "d"), fs.Version{}, &opens)); herr.Kind(err) != tc.want {
				t.Fatalf("PDF = %v, want %s", err, tc.want)
			}
			if !scratchless(s) {
				t.Fatal("the scratch directory survived a failed job")
			}
		})
	}
}

// A PDF source whose page tree cannot be read is refused rather than reported
// as having no pages.
func TestUnreadablePDFSource(t *testing.T) {
	s := newService(t, Config{}, nil)
	var opens atomic.Int32
	_, err := s.PDF(t.Context(), source("d.pdf", office.FormatPDF, []byte("%PDF-1.7\n%%EOF\n"), fs.Version{}, &opens))
	if herr.Kind(err) != office.ReasonInvalidDocument || !scratchless(s) {
		t.Fatalf("PDF = %v, want %s", err, office.ReasonInvalidDocument)
	}
}

// With no engine the service still answers: office/unavailable, and a PDF
// source still renders.
func TestNoEngine(t *testing.T) {
	s := newService(t, Config{}, nil)
	if st := s.Status(); st.Available() {
		t.Fatalf("Status = %+v", st)
	}
	var opens atomic.Int32
	_, err := s.Convert(t.Context(), source("w/report.docx", office.FormatDOCX, docx(t, 1, 0, "r"), fs.Version{}, &opens), office.Target{Format: office.FormatPDF})
	if herr.Kind(err) != office.ReasonUnavailable || opens.Load() != 0 {
		t.Fatalf("Convert = %v (opened %d)", err, opens.Load())
	}
	r, err := s.PDF(t.Context(), source("w/paper.pdf", office.FormatPDF, []byte(fakesoffice.PDF), fs.Version{}, &opens))
	if err != nil || r.Pages() != 1 || read(t, r) != fakesoffice.PDF || r.MissingFonts() == nil || len(r.MissingFonts()) != 0 {
		t.Fatalf("PDF of a PDF = %v", err)
	}
	r.Release()
	if _, err := s.PDF(t.Context(), source("w/notes.txt", "txt", []byte("x"), fs.Version{}, &opens)); herr.Kind(err) != office.ReasonUnsupportedFormat {
		t.Fatalf("PDF of a txt = %v", err)
	}
	if _, err := New(Options{Dir: "relative"}); err == nil {
		t.Fatal("New accepted a relative run directory")
	}
}

// A layer writes office.service's durations as text (timeout: 5s); decoding it
// as a number-only time.Duration failed the entry, and with it office.tools.
func TestConfigDurationsAreText(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"maxConcurrent":1,"timeout":"5s","queueWait":"2m"}`), &c); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if c.Timeout != 5*time.Second || c.QueueWait != 2*time.Minute || c.MaxConcurrent != 1 {
		t.Fatalf("decoded %+v", c)
	}
	if err := json.Unmarshal([]byte(`{"timeout":"soon"}`), &c); err == nil {
		t.Fatal(`timeout "soon" decoded, want an error`)
	}
}

// pageRast is a rasteriser that draws page 1 of any PDF and records each call.
type pageRast struct {
	mu    sync.Mutex
	calls []string
}

func (p *pageRast) Images(_ context.Context, pdf, dir string, pages []int, dpi int, lim office.ImageLimits) ([]office.Image, error) {
	p.mu.Lock()
	p.calls = append(p.calls, fmt.Sprintf("%s %v %d %d", filepath.Ext(pdf), pages, dpi, lim.MaxImages))
	p.mu.Unlock()
	out := filepath.Join(dir, "page-1.png")
	data := fakesoffice.RangeImage(120, 160)
	if err := os.WriteFile(out, data, 0o600); err != nil {
		return nil, err
	}
	return []office.Image{{Page: 1, Width: 120, Height: 160, Path: out, Size: int64(len(data))}}, nil
}

func (p *pageRast) count() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.calls) }

// DH-T-MEDIA-16: a range is one PDF job keyed by its range and one rasterised
// page. A missing sheet is office/range before the engine is probed or started,
// on a service that never probed; a bad range or a source that is not xlsx is
// refused before the source is opened; a print of more than one page is refused
// and nothing is rasterised.
func TestRangeIsOnePageImage(t *testing.T) {
	e := newEngine()
	rast := &pageRast{}
	s, err := New(Options{Engine: e, Rasterizer: rast, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	var opens atomic.Int32
	wb := fakesoffice.Workbook("", fakesoffice.Sheet{Name: "Summary"}, fakesoffice.Sheet{Name: "Data"})
	book := source("book.xlsx", office.FormatXLSX, wb, fs.Version{}, &opens)
	dir := t.TempDir()
	lim := office.ImageLimits{MaxImages: 2}

	_, _, err = s.Range(t.Context(), book, office.Range{Sheet: "Missing", Cells: "A1:B2"}, 0, dir, lim)
	if herr.Kind(err) != office.ReasonRange || !strings.Contains(err.Error(), `no sheet "Missing"`) {
		t.Fatalf("Range(Missing!A1:B2) = %v, want %s", err, office.ReasonRange)
	}
	if n, c := e.currents.Load(), len(e.ranges); n != 0 || c != 0 || rast.count() != 0 {
		t.Fatalf("a missing sheet probed the engine %d times, rendered %d ranges and rasterised %d", n, c, rast.count())
	}
	if !scratchless(s) {
		t.Fatal("the range check left scratch files")
	}

	data := office.Range{Sheet: "Data", Cells: "A1:Z200"}
	area := fakesoffice.RangeArea(120, 160)
	for range 2 {
		imgs, r, err := s.Range(t.Context(), book, data, 96, dir, lim)
		if err != nil {
			t.Fatalf("Range = %v", err)
		}
		if len(imgs) != 1 || imgs[0].Page != 1 || r.Pages() != 1 || imgs[0].Width != area.Dx() || imgs[0].Height != area.Dy() {
			t.Fatalf("Range = %+v of a %d-page PDF, want page 1 of one trimmed to %v", imgs, r.Pages(), area.Size())
		}
		f, err := os.Open(imgs[0].Path)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := png.DecodeConfig(f)
		f.Close()
		if err != nil || cfg.Width != area.Dx() || cfg.Height != area.Dy() {
			t.Fatalf("the image file is %dx%d (%v), want %v", cfg.Width, cfg.Height, err, area.Size())
		}
		r.Release()
	}
	e.mu.Lock()
	ranges := slices.Clone(e.ranges)
	e.rangePages = 3
	e.mu.Unlock()
	if want := []office.Range{data}; !slices.Equal(ranges, want) {
		t.Fatalf("engine rendered %v, want %v (the repeat from the cache)", ranges, want)
	}
	if want := []string{".pdf [1] 96 2", ".pdf [1] 96 2"}; !slices.Equal(rast.calls, want) {
		t.Fatalf("rasterised %q, want %q", rast.calls, want)
	}
	_, _, err = s.Range(t.Context(), book, office.Range{Sheet: "Data", Cells: "C3"}, 96, dir, lim)
	if herr.Kind(err) != office.ReasonRange || !strings.Contains(err.Error(), "printed on 3 pages") || rast.count() != 2 {
		t.Fatalf("a three-page print = %v after %d rasterisings, want %s and none", err, rast.count(), office.ReasonRange)
	}

	opens.Store(0)
	for name, c := range map[string]struct {
		src  office.Source
		r    office.Range
		want herr.Reason
	}{
		"no cell":   {book, office.Range{Sheet: "Data", Cells: "A0"}, office.ReasonRange},
		"too large": {book, office.Range{Cells: "A1:Z10000"}, office.ReasonRange},
		"not xlsx":  {source("doc.docx", office.FormatDOCX, docx(t, 1, 0, "doc"), fs.Version{}, &opens), data, office.ReasonUnsupportedFormat},
	} {
		if _, _, err := s.Range(t.Context(), c.src, c.r, 0, dir, lim); herr.Kind(err) != c.want {
			t.Errorf("%s: Range = %v, want %s", name, err, c.want)
		}
	}
	if opens.Load() != 0 {
		t.Fatalf("a refused range opened its source %d times", opens.Load())
	}
}
