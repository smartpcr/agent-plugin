package preview

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

// coverWorkbook is a one-sheet workbook whose sheet is xl/worksheets/sheet1.xml.
const coverWorkbook = `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="A" r:id="rId1"/></sheets></workbook>`

func coverRels(target string) string {
	return `<Relationships><Relationship Id="rId1" Target="` + target + `"/></Relationships>`
}

func coverSheet(rows string) string {
	return `<worksheet><sheetData>` + rows + `</sheetData></worksheet>`
}

type coverNopCloser struct{ io.Writer }

func (coverNopCloser) Close() error { return nil }

// coverZip packs parts (name, content) in order; a part named in odd is
// stored under a compression method no reader knows.
func coverZip(t *testing.T, parts [][2]string, odd ...string) []byte {
	t.Helper()
	const unknownMethod = 99
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	z.RegisterCompressor(unknownMethod, func(w io.Writer) (io.WriteCloser, error) { return coverNopCloser{w}, nil })
	for _, p := range parts {
		h := &zip.FileHeader{Name: p[0], Method: zip.Deflate}
		for _, o := range odd {
			if o == p[0] {
				h.Method = unknownMethod
			}
		}
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, p[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// coverBook is a workbook whose one sheet holds rows; extra parts follow it.
func coverBook(t *testing.T, rows string, extra ...[2]string) []byte {
	t.Helper()
	parts := [][2]string{
		{"xl/workbook.xml", coverWorkbook},
		{"xl/_rels/workbook.xml.rels", coverRels("worksheets/sheet1.xml")},
		{"xl/worksheets/sheet1.xml", rows},
	}
	return coverZip(t, append(parts, extra...))
}

// A package that is not a readable workbook is refused as an invalid sheet,
// naming the part at fault, whichever part is missing, oversized, stored in
// an unknown way or malformed.
func TestPreviewCoverXLSXRefusesABrokenPackage(t *testing.T) {
	ok := coverSheet(`<row r="1"><c r="A1"><v>1</v></c></row>`)
	cases := []struct {
		name  string
		data  []byte
		limit int64
		cells int
		want  string
	}{
		{"no workbook", coverZip(t, [][2]string{{"xl/_rels/workbook.xml.rels", coverRels("worksheets/sheet1.xml")}}), 1 << 20, 100,
			"the package has no xl/workbook.xml"},
		{"malformed workbook", coverZip(t, [][2]string{{"xl/workbook.xml", "<workbook><sheets>"}}), 1 << 20, 100,
			"xl/workbook.xml: "},
		{"no relationships", coverZip(t, [][2]string{{"xl/workbook.xml", coverWorkbook}}), 1 << 20, 100,
			"the package has no xl/_rels/workbook.xml.rels"},
		{"part over the limit", coverBook(t, ok), 64, 100,
			"xl/workbook.xml is over 64 bytes"},
		{"unknown compression", coverZip(t, [][2]string{{"xl/workbook.xml", coverWorkbook}}, "xl/workbook.xml"), 1 << 20, 100,
			"xl/workbook.xml: "},
		{"no worksheet part", coverZip(t, [][2]string{{"xl/workbook.xml", coverWorkbook}, {"xl/_rels/workbook.xml.rels", coverRels("worksheets/sheet1.xml")}}), 1 << 20, 100,
			"the package has no xl/worksheets/sheet1.xml"},
		{"malformed shared strings", coverBook(t, ok, [2]string{"xl/sharedStrings.xml", `<sst><si><t>a</u></si></sst>`}), 1 << 20, 100,
			"xl/sharedStrings.xml: "},
		{"malformed sheet", coverBook(t, `<worksheet><sheetData></worksheet>`), 1 << 20, 100,
			"xl/worksheets/sheet1.xml: "},
		{"row cut short", coverBook(t, `<worksheet><sheetData><row r="1"><c r="A1"><v>1</v></c>`), 1 << 20, 100,
			"xl/worksheets/sheet1.xml: "},
		{"malformed cell", coverBook(t, coverSheet(`<row r="1"><c r="A1"><v>1</w></c></row>`)), 1 << 20, 100,
			"xl/worksheets/sheet1.xml: "},
		{"malformed element in a row", coverBook(t, coverSheet(`<row r="1"><x><y></x></row>`)), 1 << 20, 100,
			"xl/worksheets/sheet1.xml: "},
		{"malformed cell past the bound", coverBook(t, coverSheet(`<row r="1"><c r="A1"><v>1</v></c><c r="B1"><v>2</w></c></row>`)), 1 << 20, 1,
			"xl/worksheets/sheet1.xml: "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := grid{rows: 10, cells: c.cells}
			_, err := readXLSX(context.Background(), c.data, 0, c.limit, &g)
			if herr.Kind(err) != reasonBadSheet || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v (kind %q), want %s containing %q", err, herr.Kind(err), reasonBadSheet, c.want)
			}
		})
	}
}

// A workbook with no shared strings and a worksheet target absolute in the
// package is read: its inline strings and numbers fill the grid.
func TestPreviewCoverXLSXReadsWithoutSharedStringsFromAnAbsoluteTarget(t *testing.T) {
	data := coverZip(t, [][2]string{
		{"xl/workbook.xml", coverWorkbook},
		{"xl/_rels/workbook.xml.rels", coverRels("/xl/worksheets/sheet1.xml")},
		{"xl/worksheets/sheet1.xml", coverSheet(`<row r="1"><c r="A1" t="inlineStr"><is><t>hi</t></is></c><c r="B1"><v>42</v></c></row>`)},
	})
	g := grid{rows: 10, cells: 100}
	names, err := readXLSX(context.Background(), data, 0, 1<<20, &g)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "A" {
		t.Fatalf("names = %q", names)
	}
	if g.cut || len(g.out) != 1 || len(g.out[0]) != 2 || g.out[0][0].Value != "hi" || g.out[0][1].Value != "42" {
		t.Fatalf("grid = cut %v, %+v", g.cut, g.out)
	}
}

// Within a row, an element that is no cell is skipped, a cell right of the
// widest column is dropped, a shared string past those read is drawn empty
// (each marking the grid cut), and gap rows stop at the row bound.
func TestPreviewCoverXLSXRowEdges(t *testing.T) {
	data := coverBook(t, coverSheet(
		`<row r="1"><x/><c r="A1"><v>1</v></c><c r="ZZZ1"><v>far</v></c><c r="B1" t="s"><v>7</v></c></row>`+
			`<row r="9"><c r="A9"><v>9</v></c></row>`))
	g := grid{rows: 3, cells: 100}
	if _, err := readXLSX(context.Background(), data, 0, 1<<20, &g); err != nil {
		t.Fatal(err)
	}
	if !g.cut || len(g.out) != 3 {
		t.Fatalf("grid = cut %v, %d rows %+v", g.cut, len(g.out), g.out)
	}
	if first := g.out[0]; len(first) != 2 || first[0].Value != "1" || first[1].Value != "" {
		t.Fatalf("first row = %+v", first)
	}
	if len(g.out[1]) != 0 || len(g.out[2]) != 0 {
		t.Fatalf("gap rows = %+v", g.out[1:])
	}
	if got := column("ZZZ1", 0); got != maxCols {
		t.Fatalf("column(ZZZ1) = %d, want %d", got, maxCols)
	}
}

// A row wider than maxCols is cut to it; a row the cell bound cannot hold is
// refused whole.
func TestPreviewCoverGridCutsWideAndFullRows(t *testing.T) {
	g := grid{rows: 5, cells: 1000}
	if !g.add(make([]cell, maxCols+10)) || !g.cut || len(g.out) != 1 || len(g.out[0]) != maxCols {
		t.Fatalf("wide row: cut %v, %d rows", g.cut, len(g.out))
	}
	full := grid{rows: 5, cells: 3}
	if !full.add(make([]cell, 3)) || full.cut {
		t.Fatalf("first row refused: cut %v", full.cut)
	}
	if full.add(make([]cell, 1)) || !full.cut || len(full.out) != 1 || full.used != 3 {
		t.Fatalf("over the bound: cut %v, %d rows, %d used", full.cut, len(full.out), full.used)
	}
}

// A small delimited file is read to its end, uncut.
func TestPreviewCoverDelimitedReadsASmallFileWhole(t *testing.T) {
	g := grid{rows: 10, cells: 100}
	if err := readDelimited(context.Background(), []byte("a,b\nc,d\n"), ',', &g); err != nil {
		t.Fatal(err)
	}
	if g.cut || len(g.out) != 2 || g.out[1][1].Value != "d" {
		t.Fatalf("grid = cut %v, %+v", g.cut, g.out)
	}
}

func coverFiles(cfg wsfiles.Config) *wsfiles.Service { return wsfiles.New(local.New(), cfg) }

func coverWrite(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A TSV file is split on tabs; a file that is gone is refused with the
// reader's not-found reason.
func TestPreviewCoverSheetReadsTSVAndRefusesAMissingFile(t *testing.T) {
	root := t.TempDir()
	coverWrite(t, root, map[string]string{"t.tsv": "a\tb,c\nd\te\n"})
	d, svc := Deps{Limits: Limits{}.withDefaults()}, coverFiles(wsfiles.Config{})
	body, key, err := d.sheet(context.Background(), svc, root, "t.tsv", 0, func(int) string { return "" })
	if err != nil || key != "" {
		t.Fatalf("sheet = %q, %v", key, err)
	}
	if len(body.Rows) != 2 || len(body.Rows[0]) != 2 || body.Rows[0][1].Value != "b,c" || body.Shown != 2 || body.Cut {
		t.Fatalf("body = %+v", body)
	}
	if _, _, err := d.sheet(context.Background(), svc, root, "gone.csv", 0, func(int) string { return "" }); !herr.Has(err, fs.CodeNotFound) {
		t.Fatalf("gone.csv: err = %v", err)
	}
}

// fail answers each typed reason with its status and reason, without the
// request: only an untyped error needs it, to log.
func TestPreviewCoverFailMapsEachReason(t *testing.T) {
	d := Deps{}
	for _, c := range []struct {
		reason herr.Reason
		want   int
	}{
		{fs.CodeInvalidPath, http.StatusBadRequest},
		{fs.CodeTooLarge, http.StatusRequestEntityTooLarge},
		{office.ReasonOutputTooLarge, http.StatusRequestEntityTooLarge},
		{fs.CodePermission, http.StatusForbidden},
		{fs.CodeSandboxDenied, http.StatusForbidden},
		{office.ReasonBusy, http.StatusServiceUnavailable},
		{office.ReasonTimeout, http.StatusServiceUnavailable},
	} {
		p, ok := d.fail(nil, herr.Newf(c.reason, "x")).(*web.Problem)
		if !ok || p.Status != c.want || p.Reason != string(c.reason) {
			t.Errorf("fail(%s) = %+v, want status %d", c.reason, p, c.want)
		}
	}
}

// whole reads only a file that is there and is UTF-8 text without NUL bytes.
func TestPreviewCoverWholeRefusesWhatIsNotText(t *testing.T) {
	root := t.TempDir()
	coverWrite(t, root, map[string]string{"ok.md": "# ok\n", "nul.md": "a\x00b"})
	d, svc := Deps{Limits: Limits{}.withDefaults()}, coverFiles(wsfiles.Config{})
	for _, c := range []struct {
		name, want string
		ok         bool
	}{{"ok.md", "# ok\n", true}, {"nul.md", "", false}, {"gone.md", "", false}} {
		if got, ok := d.whole(context.Background(), svc, root, c.name); got != c.want || ok != c.ok {
			t.Errorf("whole(%s) = %q, %v; want %q, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

// A Markdown file over its bound is paged as text; a line longer than a page
// links to the rest of it from the column the page stopped at.
func TestPreviewCoverPageShowsLargeMarkdownAsTextAndLinksTheRestOfALine(t *testing.T) {
	root := t.TempDir()
	coverWrite(t, root, map[string]string{"big.md": "# a heading\n", "long.txt": strings.Repeat("x", 40) + "\n"})
	d := Deps{Limits: Limits{MarkdownMaxBytes: 4}.withDefaults()}
	pg, err := d.page(context.Background(), ui.Req{Lang: ui.DefaultLang}, coverFiles(wsfiles.Config{}), root, "s1", view{path: "big.md", kind: KindMarkdown, line: 1})
	if err != nil {
		t.Fatal(err)
	}
	if pg.Kind != KindText || !pg.Markdown.IsZero() || pg.Text == nil || len(pg.Text.Lines) != 1 || pg.Text.Lines[0].Text != "# a heading" {
		t.Fatalf("big.md page = kind %s, text %+v", pg.Kind, pg.Text)
	}
	pg, err = d.page(context.Background(), ui.Req{Lang: ui.DefaultLang}, coverFiles(wsfiles.Config{MaxBytes: 8}), root, "s1", view{path: "long.txt", kind: KindText, line: 1})
	if err != nil {
		t.Fatal(err)
	}
	if pg.Text == nil || !strings.Contains(pg.Text.More, "col=") || !strings.Contains(pg.Text.More, "line=1") {
		t.Fatalf("long.txt page = %+v", pg.Text)
	}
}

// The crumbs of an absolute directory keep its leading slash.
func TestPreviewCoverCrumbsKeepALeadingSlash(t *testing.T) {
	cs := browseOf("s1").crumbs("/srv/data", false)
	if len(cs) != 3 || cs[1].Name != "srv" || cs[2].Name != "data" {
		t.Fatalf("crumbs = %+v", cs)
	}
	if !strings.Contains(cs[1].Href, "dir=%2Fsrv") || !strings.Contains(cs[2].Get, "dir=%2Fsrv%2Fdata") {
		t.Fatalf("crumb links = %q, %q", cs[1].Href, cs[2].Get)
	}
}

type coverPeer struct{}

func (coverPeer) ID() string                  { return "owner" }
func (coverPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (coverPeer) Context() context.Context    { return context.Background() }
func (coverPeer) FormToken() string           { return "form-owner" }

// coverSessions resolves s1 alone.
type coverSessions struct{}

func (coverSessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// coverServe answers d's routes as the owner.
func coverServe(t *testing.T, d Deps) *httptest.Server {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: coverSessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return coverPeer{}, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, Routes(d)...)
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

func coverGet(t *testing.T, srv *httptest.Server, p string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+p, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Accept", "application/json")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// coverDeps reads root for session s1 through a fresh reader.
func coverDeps(root string) Deps {
	svc := coverFiles(wsfiles.Config{})
	return Deps{
		Files: func() (*wsfiles.Service, bool) { return svc, true },
		Dir:   func(session.ID) (string, error) { return root, nil },
	}
}

func coverExpect(t *testing.T, srv *httptest.Server, p string, want int) string {
	t.Helper()
	got, body := coverGet(t, srv, p)
	if got != want {
		t.Errorf("GET %s = %d, want %d: %s", p, got, want, body)
	}
	return body
}

// With no file reader every route is 503, and with no working directory for
// the session the preview is 404.
func TestPreviewCoverRoutesRefuseWithoutAReaderOrDirectory(t *testing.T) {
	srv := coverServe(t, Deps{})
	for _, p := range []string{
		"/sessions/s1/preview?path=a.txt",
		"/sessions/s1/preview/pdf?path=a.docx",
		"/sessions/s1/files/list",
		"/sessions/s1/files/search?q=x",
	} {
		coverExpect(t, srv, p, http.StatusServiceUnavailable)
	}
	noDir := coverServe(t, Deps{
		Files: func() (*wsfiles.Service, bool) { return coverFiles(wsfiles.Config{}), true },
		Dir:   func(session.ID) (string, error) { return "", errors.New("workdir/unavailable") },
	})
	coverExpect(t, noDir, "/sessions/s1/preview?path=a.txt", http.StatusNotFound)
}

// A column or worksheet that is no whole number in range is refused.
func TestPreviewCoverShowRefusesABadColumnOrSheet(t *testing.T) {
	root := t.TempDir()
	coverWrite(t, root, map[string]string{"a.txt": "a\n"})
	srv := coverServe(t, coverDeps(root))
	coverExpect(t, srv, "/sessions/s1/preview?path=a.txt&col=-1", http.StatusBadRequest)
	coverExpect(t, srv, "/sessions/s1/preview?path=a.txt&sheet=x", http.StatusBadRequest)
	coverExpect(t, srv, "/sessions/s1/preview?path=a.txt", http.StatusOK)
}

// coverOffice is an available office service whose PDF opens its source,
// after before runs, and answers res.
type coverOffice struct {
	office.Service
	before func()
	res    office.Result
}

func (coverOffice) Current(context.Context) office.Status {
	return office.Status{State: office.StateAvailable}
}

func (o coverOffice) PDF(ctx context.Context, src office.Source) (office.Result, error) {
	if o.before != nil {
		o.before()
	}
	rc, _, err := src.Open(ctx)
	if err != nil {
		return nil, err
	}
	if err := rc.Close(); err != nil {
		return nil, err
	}
	return o.res, nil
}

// coverResult is a converted PDF whose Open answers open.
type coverResult struct {
	office.Result
	open func() (io.ReadCloser, error)
}

func (r coverResult) Open() (io.ReadCloser, error) { return r.open() }
func (coverResult) Release()                       {}

type coverBadReader struct{}

func (coverBadReader) Read([]byte) (int, error) { return 0, errors.New("disk read failed") }

// The PDF of an office document is refused when the document is not a
// regular file, is gone before or while it is converted, or its PDF cannot
// be read; an untyped failure is a logged 500.
func TestPreviewCoverPDFRefusals(t *testing.T) {
	root := t.TempDir()
	coverWrite(t, root, map[string]string{"a.docx": "PK\x03\x04doc"})
	if err := os.Mkdir(filepath.Join(root, "dir.docx"), 0o755); err != nil {
		t.Fatal(err)
	}
	good := coverResult{open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("%PDF-ok")), nil }}
	var logged []string
	serveWith := func(o coverOffice) *httptest.Server {
		d := coverDeps(root)
		d.Office = func() (office.Service, bool) { return o, true }
		d.Log = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
		return coverServe(t, d)
	}
	srv := serveWith(coverOffice{res: good})
	coverExpect(t, srv, "/sessions/s1/preview/pdf?path=gone.docx", http.StatusNotFound)
	coverExpect(t, srv, "/sessions/s1/preview/pdf?path=dir.docx", http.StatusUnprocessableEntity)
	if body := coverExpect(t, srv, "/sessions/s1/preview/pdf?path=a.docx", http.StatusOK); body != "%PDF-ok" {
		t.Fatalf("pdf body = %q", body)
	}

	coverWrite(t, root, map[string]string{"b.docx": "PK\x03\x04doc"})
	removed := serveWith(coverOffice{res: good, before: func() {
		if err := os.Remove(filepath.Join(root, "b.docx")); err != nil {
			t.Error(err)
		}
	}})
	coverExpect(t, removed, "/sessions/s1/preview/pdf?path=b.docx", http.StatusNotFound)

	unopened := serveWith(coverOffice{res: coverResult{open: func() (io.ReadCloser, error) { return nil, errors.New("pdf gone") }}})
	coverExpect(t, unopened, "/sessions/s1/preview/pdf?path=a.docx", http.StatusInternalServerError)
	if len(logged) != 1 || !strings.Contains(logged[0], `route "preview.pdf"`) || !strings.Contains(logged[0], "pdf gone") {
		t.Fatalf("logged = %q", logged)
	}

	unread := serveWith(coverOffice{res: coverResult{open: func() (io.ReadCloser, error) { return io.NopCloser(coverBadReader{}), nil }}})
	coverExpect(t, unread, "/sessions/s1/preview/pdf?path=a.docx", http.StatusInternalServerError)
	if len(logged) != 2 || !strings.Contains(logged[1], "disk read failed") {
		t.Fatalf("logged = %q", logged)
	}
}

// coverSub is a stream subscription on key that renders each region it is
// given at once.
type coverSub struct {
	stream.Subscription
	key     string
	regions []string
	html    []string
}

func (s *coverSub) Context() context.Context { return context.Background() }
func (s *coverSub) Env() ui.Req              { return ui.Req{Lang: ui.DefaultLang} }
func (s *coverSub) Key() string              { return s.key }
func (s *coverSub) Replace(region string, render func() (ui.SafeHTML, error)) {
	h, err := render()
	if err != nil {
		h = ui.SafeHTML{}
		region += " error: " + err.Error()
	}
	s.regions = append(s.regions, region)
	s.html = append(s.html, string(h.HTML()))
}

// The stream's always-on subscription follows nothing; a later page that
// cannot be followed is drawn stale, its reload link keeping its line and
// column.
func TestPreviewCoverLiveFollowsOnlyAKeyedInterest(t *testing.T) {
	l := NewLive(Deps{})
	always := &coverSub{}
	if err := l.Source().Open(always); err != nil || len(always.regions) != 0 {
		t.Fatalf("open always-on = %v, regions %q", err, always.regions)
	}
	sub := &coverSub{key: InterestKeyAt("s1", KindText, "a.txt", 3, 2)}
	l.follow(sub)
	if len(sub.regions) != 1 || sub.regions[0] != "#pv-changed" {
		t.Fatalf("regions = %q", sub.regions)
	}
	h := sub.html[0]
	if !strings.Contains(h, `data-stale="true"`) || !strings.Contains(h, "line=3") || !strings.Contains(h, "col=2") {
		t.Fatalf("notice = %s", h)
	}
}
