package soffice_test

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// office.service over the soffice engine: once the reprobe interval has passed,
// a document whose PDF is cached is not served from the cache after LibreOffice
// was removed (DH-LIB-LIBREOFFICEKIT-R12).
func TestServiceReprobesBeforeCacheHit(t *testing.T) {
	bin := fakesoffice.Build(t)
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	loc := filepath.Join(t.TempDir(), "soffice"+filepath.Ext(bin))
	if err := os.WriteFile(loc, b, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(0, 0)
	rec := &recorder{}
	e := newEngine(t, soffice.Options{Locations: []string{loc}, Plan: unconfined(), Now: func() time.Time { return now }}, rec)
	s, err := core.New(core.Options{Engine: e, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	var doc bytes.Buffer
	zw := zip.NewWriter(&doc)
	w, _ := zw.Create("word/document.xml")
	w.Write([]byte("<w:document/>"))
	zw.Close()
	src := office.Source{Key: "report.docx", Ext: office.FormatDOCX, Size: int64(doc.Len()), Version: fs.Version{Meta: "v1"},
		Open: func(context.Context) (io.ReadCloser, fs.Version, error) {
			return io.NopCloser(bytes.NewReader(doc.Bytes())), fs.Version{Meta: "v1"}, nil
		}}
	for range 2 {
		r, err := s.PDF(t.Context(), src)
		if err != nil {
			t.Fatal(err)
		}
		r.Release()
	}
	if err := os.Remove(loc); err != nil {
		t.Fatal(err)
	}
	if r, err := s.PDF(t.Context(), src); err != nil {
		t.Fatalf("within the interval the cached PDF is served: %v", err)
	} else {
		r.Release()
	}
	now = now.Add(soffice.DefaultReprobeInterval)
	if _, err := s.PDF(t.Context(), src); herr.Kind(err) != office.ReasonUnavailable {
		t.Fatalf("after LibreOffice was removed, a cached document = %v, want %s", err, office.ReasonUnavailable)
	}
	if st, _ := rec.last(); st.State != office.StateMissing {
		t.Fatalf("published %+v, want missing", st)
	}
}
