package preview_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/preview"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

var owner = peer{access.OwnerPrincipal()}

// sessions resolves s1; any other session is unknown.
type sessions struct{}

func (sessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// fakeOffice is an office service whose status is st and whose PDF is pdf.
type fakeOffice struct {
	office.Service
	st   office.Status
	pdf  string
	srcs []office.Source
	// before runs between resolving the source and opening it.
	before func()
	pdfs   int
	// probed, when set, is the status the first Current probes to; Status
	// answers st until then, as an engine nothing has probed yet.
	probed *office.Status
}

func (f *fakeOffice) Status() office.Status { return f.st }

func (f *fakeOffice) Current(context.Context) office.Status {
	if f.probed != nil {
		f.st, f.probed = *f.probed, nil
	}
	return f.st
}

func (f *fakeOffice) PDF(ctx context.Context, src office.Source) (office.Result, error) {
	if !f.st.Available() {
		return nil, errors.New("office/unavailable")
	}
	f.srcs = append(f.srcs, src)
	if f.before != nil {
		f.before()
	}
	rc, ver, err := src.Open(ctx)
	if err != nil {
		return nil, err
	}
	_ = rc.Close()
	// As media/office/core: bytes whose version is not the resolved one are
	// refused, never converted (nor cached) under the old version.
	if !src.Version.IsZero() && !ver.Same(src.Version) {
		return nil, herr.Newf(office.ReasonSourceChanged, "changed after it was resolved")
	}
	f.pdfs++
	return result{f.pdf}, nil
}

type result struct{ s string }

func (r result) Open() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(r.s)), nil }
func (r result) Size() int64                  { return int64(len(r.s)) }
func (result) Pages() int                     { return 1 }
func (result) MissingFonts() []string         { return nil }
func (result) FontsIncomplete() bool          { return false }
func (result) Engine() office.EngineInfo      { return office.EngineInfo{} }
func (result) Release()                       {}

var missing = &fakeOffice{st: office.Status{State: office.StateMissing, Reason: "was not found on PATH"}}

// serve answers d's routes as the owner; tabs, when given, is the tab table
// rq.Tab reaches.
func serve(t *testing.T, d preview.Deps, tabs ...web.Tabs) *httptest.Server {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return owner, true }})
	if len(tabs) > 0 {
		routes.SetTabs(tabs[0])
	}
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, preview.Routes(d)...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv
}

func get(t *testing.T, srv *httptest.Server, path string, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("HX-Request", "true")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func deps(root string, off office.Service) preview.Deps {
	svc := wsfiles.New(local.New(), wsfiles.Config{MaxLines: 3})
	d := preview.Deps{
		Files: func() (*wsfiles.Service, bool) { return svc, true },
		Dir: func(id session.ID) (string, error) {
			if id != "s1" {
				return "", errors.New("workdir/unavailable")
			}
			return root, nil
		},
		Limits: preview.Limits{SheetMaxBytes: 64 << 10, PageRows: 4},
	}
	if off != nil {
		d.Office = func() (office.Service, bool) { return off, true }
	}
	return d
}

// xlsx is a two-sheet workbook: shared and inline strings, a number, a
// boolean, a formula and a gap row.
func xlsx(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	parts := map[string]string{
		"xl/workbook.xml": `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets><sheet name="Budget" sheetId="1" r:id="rId1"/><sheet name="Notes" sheetId="2" r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/></Relationships>`,
		"xl/sharedStrings.xml": `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>Item</t></si><si><t>Cost</t></si><si><r><t>Ren</t></r><r><t>t</t></r></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row>` +
			`<row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"><v>1200</v></c></row>` +
			`<row r="4"><c r="A4" t="inlineStr"><is><t>Total</t></is></c><c r="B4"><f>SUM(B2:B3)</f><v>1200</v></c><c r="C4" t="b"><v>1</v></c></row>` +
			`</sheetData></worksheet>`,
		"xl/worksheets/sheet2.xml": `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row r="1"><c r="A1" t="inlineStr"><is><t>&lt;script&gt;x&lt;/script&gt;</t></is></c></row></sheetData></worksheet>`,
	}
	for _, name := range []string{"xl/workbook.xml", "xl/_rels/workbook.xml.rels", "xl/sharedStrings.xml", "xl/worksheets/sheet1.xml", "xl/worksheets/sheet2.xml"} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, parts[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func fixtures(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string][]byte{
		"notes.txt":   []byte("one\ntwo <b>\nthree\nfour\nfive\n"),
		"README.md":   []byte("# Title\n\nSome *text* and `code`.\n\n<script>alert(1)</script>\n"),
		"pixel.png":   {0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'},
		"paper.pdf":   []byte("%PDF-1.4\n%%EOF\n"),
		"table.csv":   []byte("name,qty\n\"a, b\",1\nc,2\nd,3\ne,4\n"),
		"book.xlsx":   xlsx(t),
		"letter.docx": []byte("PK\x03\x04not really a docx"),
		"blob.bin":    {0, 1, 2, 3, 0, 0, 0xff},
		"huge.csv":    bytes.Repeat([]byte("x,y\n"), 20<<10),
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(root, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

var stampRE = regexp.MustCompile(`v=[0-9a-f]{12}`)

func show(p string, extra ...string) string {
	v := url.Values{"path": {p}}
	for i := 0; i+1 < len(extra); i += 2 {
		v.Set(extra[i], extra[i+1])
	}
	return "/sessions/s1/preview?" + v.Encode()
}

// TestPreviewGoldenPerKind is the "Preview HTML per kind" scenario: each kind
// of fixture renders to its committed golden, and an office document without
// LibreOffice shows the typed office/unavailable panel.
func TestPreviewGoldenPerKind(t *testing.T) {
	srv := serve(t, deps(fixtures(t), missing))
	cases := []struct{ name, path string }{
		{"text", show("notes.txt")},
		{"text-more", show("notes.txt", "line", "4", "as", "text")},
		{"markdown", show("README.md")},
		{"image", show("pixel.png")},
		{"pdf", show("paper.pdf")},
		{"csv", show("table.csv")},
		{"xlsx", show("book.xlsx")},
		{"xlsx-sheet2", show("book.xlsx", "sheet", "1")},
		{"office-unavailable", show("letter.docx")},
		{"not-text", show("blob.bin")},
		{"sheet-too-large", show("huge.csv")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp, body := get(t, srv, c.path)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s = %d %s", c.path, resp.StatusCode, body)
			}
			if err := kit.Lint(body); err != nil {
				t.Errorf("lint: %v", err)
			}
			// An image's address carries its file's version, which holds the mtime.
			golden.Assert(t, "kind/"+c.name, stampRE.ReplaceAllString(body, "v=STAMP"))
		})
	}
}

// With no office service loaded at all, the office page says so the same way
// and the PDF route answers 503 office/unavailable.
func TestOfficeUnavailable(t *testing.T) {
	root := fixtures(t)
	for name, off := range map[string]office.Service{"missing": missing, "not-loaded": nil} {
		t.Run(name, func(t *testing.T) {
			srv := serve(t, deps(root, off))
			_, body := get(t, srv, show("letter.docx"))
			if !strings.Contains(body, `data-reason="office/unavailable"`) || !strings.Contains(body, "LibreOffice") || strings.Contains(body, "<dsh-pdf") {
				t.Fatalf("office page = %s", body)
			}
			resp, body := get(t, srv, "/sessions/s1/preview/pdf?path=letter.docx", "Accept", "application/json")
			if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, `"reason":"office/unavailable"`) || resp.Header.Get("Retry-After") == "" {
				t.Fatalf("pdf = %d %s", resp.StatusCode, body)
			}
		})
	}
}

// With LibreOffice present the office page embeds the converted PDF, and the
// PDF route answers the service's bytes for the document read under the fence.
func TestOfficeAvailableConverts(t *testing.T) {
	root := fixtures(t)
	off := &fakeOffice{st: office.Status{State: office.StateAvailable}, pdf: "%PDF-converted"}
	srv := serve(t, deps(root, off))
	_, body := get(t, srv, show("letter.docx"))
	if !strings.Contains(body, `<dsh-pdf class="pv-pdf" src="/sessions/s1/preview/pdf?path=letter.docx">`) || strings.Contains(body, "pv-unavailable") {
		t.Fatalf("office page = %s", body)
	}
	resp, got := get(t, srv, "/sessions/s1/preview/pdf?path=letter.docx")
	if resp.StatusCode != http.StatusOK || got != "%PDF-converted" || resp.Header.Get("Content-Type") != "application/pdf" {
		t.Fatalf("pdf = %d %q %s", resp.StatusCode, got, resp.Header.Get("Content-Type"))
	}
	if len(off.srcs) != 1 || off.srcs[0].Ext != "docx" || !strings.HasSuffix(off.srcs[0].Key, "/letter.docx") {
		t.Fatalf("sources = %+v", off.srcs)
	}
	if resp, _ := get(t, srv, "/sessions/s1/preview/pdf?path=notes.txt"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("pdf of text = %d", resp.StatusCode)
	}
}

// The office engine starts nothing at boot: the first office page probes it,
// so an installed LibreOffice nothing has looked for yet still previews.
func TestOfficePageProbesTheEngine(t *testing.T) {
	root := fixtures(t)
	off := &fakeOffice{st: office.Status{State: office.StateMissing, Reason: "has not been looked for yet"},
		probed: &office.Status{State: office.StateAvailable}, pdf: "%PDF-probed"}
	srv := serve(t, deps(root, off))
	if _, body := get(t, srv, show("letter.docx")); !strings.Contains(body, "<dsh-pdf") || strings.Contains(body, "pv-unavailable") {
		t.Fatalf("office page = %s", body)
	}
}

// A document replaced between the route's Stat and the service's Open is
// refused as office/source-changed: the new bytes carry their own version, so
// they are never converted or cached under the version first resolved.
func TestOfficeReplacedBeforeOpenIsRefused(t *testing.T) {
	root := fixtures(t)
	off := &fakeOffice{st: office.Status{State: office.StateAvailable}, pdf: "%PDF-stale"}
	off.before = func() {
		if err := os.WriteFile(filepath.Join(root, "letter.docx"), []byte("PK\x03\x04a different, longer document"), 0o644); err != nil {
			t.Error(err)
		}
	}
	srv := serve(t, deps(root, off))
	resp, body := get(t, srv, "/sessions/s1/preview/pdf?path=letter.docx", "Accept", "application/json")
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, `"reason":"office/source-changed"`) {
		t.Fatalf("pdf = %d %s", resp.StatusCode, body)
	}
	if off.pdfs != 0 || len(off.srcs) != 1 || off.srcs[0].Version.IsZero() {
		t.Fatalf("converted %d of %+v", off.pdfs, off.srcs)
	}
}

// Bad requests are refused before any file is read: an unknown kind, a
// negative line, a missing file, a directory, a broken workbook and a session
// with no directory.
func TestPreviewRefusals(t *testing.T) {
	root := fixtures(t)
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "broken.xlsx"), []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := serve(t, deps(root, missing))
	for _, c := range []struct {
		path string
		want int
	}{
		{show("notes.txt", "as", "video"), http.StatusBadRequest},
		{show("notes.txt", "line", "0"), http.StatusBadRequest},
		{show(""), http.StatusBadRequest},
		{show("gone.txt"), http.StatusNotFound},
		{show("dir"), http.StatusUnprocessableEntity},
		{show("broken.xlsx"), http.StatusUnprocessableEntity},
		{show("book.xlsx", "sheet", "9"), http.StatusUnprocessableEntity},
	} {
		if resp, body := get(t, srv, c.path); resp.StatusCode != c.want {
			t.Errorf("GET %s = %d, want %d: %s", c.path, resp.StatusCode, c.want, body)
		}
	}
}

func TestKindOf(t *testing.T) {
	for name, want := range map[string]preview.Kind{
		"a.txt": preview.KindText, "Makefile": preview.KindText, "x.MD": preview.KindMarkdown,
		`dir\pic.JPG`: preview.KindImage, "a.pdf": preview.KindPDF, "t.tsv": preview.KindSheet,
		"b.xlsx": preview.KindSheet, "s.pptx": preview.KindOffice, "old.xls": preview.KindOffice,
	} {
		if got := preview.KindOf(name); got != want {
			t.Errorf("KindOf(%q) = %s, want %s", name, got, want)
		}
	}
}
