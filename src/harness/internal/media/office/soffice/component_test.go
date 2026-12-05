package soffice_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// noSeam is a sandbox seam with no backend.
type noSeam struct{}

func (noSeam) Describe(context.Context) []sandbox.Status { return nil }
func (noSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (noSeam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Launch{}, errors.New("sandbox/unavailable: no backend")
}

// Scenario (document-browser-computer.md §5, missing soffice): office.libreoffice
// and office.service as the catalogue mounts them, with LibreOffice's path set to
// a file that does not exist. The host starts; every operation that needs the
// engine, page images included, answers office/unavailable with the fixed text;
// the engine's status reaches office.StatusChanged; a PDF source still renders;
// unloading removes both run directories.
func TestComponentsWithoutLibreOffice(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	_, err := home.Key.Provide(root, layout)
	must(t, err)
	_, err = sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{}))
	must(t, err)
	_, err = sandbox.ServiceKey.Provide(root, sandbox.Service(noSeam{}))
	must(t, err)
	var mu sync.Mutex
	var seen []office.Status
	_, err = office.StatusChanged.On(root, func(_ *cordis.Context, s office.Status) error {
		mu.Lock()
		seen = append(seen, s)
		mu.Unlock()
		return nil
	})
	must(t, err)

	missing := filepath.Join(t.TempDir(), "no-soffice", "soffice")
	use := func(c *cordis.Component, cfg any) *cordis.Fiber {
		f, err := root.Use(c, cfg)
		if err == nil {
			err = f.Wait()
		}
		must(t, err)
		return f
	}
	engine := use(soffice.Component, soffice.Config{Path: missing})
	service := use(core.Component, core.Config{})
	s, err := office.Key.Get(root)
	must(t, err)

	open := func(b []byte) func(context.Context) (io.ReadCloser, fs.Version, error) {
		return func(context.Context) (io.ReadCloser, fs.Version, error) {
			return io.NopCloser(bytes.NewReader(b)), fs.Version{}, nil
		}
	}
	doc := office.Source{Key: "report.docx", Ext: office.FormatDOCX, Size: 4, Open: open([]byte("PK\x03\x04"))}
	_, err = s.PDF(t.Context(), doc)
	if herr.Kind(err) != office.ReasonUnavailable || !strings.Contains(err.Error(), `cannot render "report.docx": LibreOffice was not found`) ||
		!strings.Contains(err.Error(), "do not substitute another converter") {
		t.Fatalf("PDF = %v", err)
	}
	mu.Lock()
	got := append([]office.Status(nil), seen...)
	mu.Unlock()
	if len(got) == 0 || got[len(got)-1].State != office.StateMissing {
		t.Fatalf("office.StatusChanged saw %+v, want the missing engine", got)
	}

	pdf := office.Source{Key: "a.pdf", Ext: office.FormatPDF, Size: int64(len(fakesoffice.PDF)), Open: open([]byte(fakesoffice.PDF))}
	r, err := s.PDF(t.Context(), pdf)
	must(t, err)
	r.Release()
	if _, _, err := s.Images(t.Context(), pdf, nil, 0, t.TempDir(), office.ImageLimits{}); herr.Kind(err) != office.ReasonUnavailable ||
		!strings.Contains(err.Error(), "LibreOffice was not found") {
		t.Fatalf("Images = %v, want %s through the engine's page export", err, office.ReasonUnavailable)
	}

	if inHome, _ := filepath.Glob(filepath.Join(layout.Root(), "*", "office", "*")); len(inHome) != 0 {
		t.Fatalf("run directories %v are inside the harness home, where a sandbox write root is refused", inHome)
	}
	dirs, err := filepath.Glob(filepath.Join(tmp, "*"))
	must(t, err)
	if len(dirs) != 2 {
		t.Fatalf("run directories %v, want the engine's and the service's", dirs)
	}
	service.Dispose()
	engine.Dispose()
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("unloading left %d run directories", len(left))
	}
}

// office.service loaded before any engine, then an engine loaded, unloaded and
// replaced: each call uses the engine bound at that moment, so the mounting
// order does not matter and an unloaded engine is never kept.
func TestServiceFollowsTheBoundEngine(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	// The operator's explicit choice to run LibreOffice unconfined
	// (confinement: off) needs the resolver to allow the office helper kind.
	_, err := sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{UnconfinedKinds: []string{"office"}}))
	must(t, err)
	_, err = sandbox.ServiceKey.Provide(root, sandbox.Service(noSeam{}))
	must(t, err)
	use := func(c *cordis.Component, cfg any) *cordis.Fiber {
		f, err := root.Use(c, cfg)
		if err == nil {
			err = f.Wait()
		}
		must(t, err)
		return f
	}
	use(core.Component, core.Config{})
	s, err := office.Key.Get(root)
	must(t, err)

	var doc bytes.Buffer
	zw := zip.NewWriter(&doc)
	w, _ := zw.Create("word/document.xml")
	w.Write([]byte("<w:document/>"))
	zw.Close()
	src := office.Source{Key: "report.docx", Ext: office.FormatDOCX, Size: int64(doc.Len()),
		Open: func(context.Context) (io.ReadCloser, fs.Version, error) {
			return io.NopCloser(bytes.NewReader(doc.Bytes())), fs.Version{}, nil
		}}
	refused := func(want string) {
		t.Helper()
		if _, err := s.PDF(t.Context(), src); herr.Kind(err) != office.ReasonUnavailable || !strings.Contains(err.Error(), want) {
			t.Fatalf("PDF = %v, want %s saying %q", err, office.ReasonUnavailable, want)
		}
		if st := s.Status(); st.State == office.StateAvailable {
			t.Fatalf("Status = %+v with no usable engine", st)
		}
	}
	refused("no office.libreoffice component is loaded")

	missing := use(soffice.Component, soffice.Config{Path: filepath.Join(t.TempDir(), "soffice")})
	refused("LibreOffice was not found")
	missing.Dispose()
	refused("no office.libreoffice component is loaded")

	use(soffice.Component, soffice.Config{Path: fakesoffice.Build(t), Confinement: "off"})
	r, err := s.PDF(t.Context(), src)
	must(t, err)
	defer r.Release()
	if r.Pages() == 0 || r.Engine().Version == "" {
		t.Fatalf("the replacing engine's result: %d pages, engine %+v", r.Pages(), r.Engine())
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
