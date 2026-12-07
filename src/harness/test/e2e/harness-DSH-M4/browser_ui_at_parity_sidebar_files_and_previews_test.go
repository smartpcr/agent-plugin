//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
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
	"time"

	"github.com/cucumber/godog"
	_ "modernc.org/sqlite"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/preview"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

// Stage 8.5 (implementation-plan.md), sidebar files and previews (DH-S-43):
//
//   - Archive and undo persist (service:dsh-process): on the real dsh web, the
//     sidebar's archive, undo and delete (ui/nav's row menu over
//     host/routes/workspaces and host/routes/sessions) persist in the host's
//     modernc SQLite store. The host and its owner client are those of the
//     Stage 8.1 suite (uhpState.startHost); the requests carry htmx's headers
//     where the sidebar sends them.
//   - Preview HTML per kind (golden): ui/preview's routes, served by host/web
//     over host/wsfiles and the local filesystem, draw a fixture of every kind;
//     each page must equal the committed testdata/ui/preview/<name>.golden, and
//     with an office service reporting no LibreOffice the office page is the
//     typed office/unavailable panel and its PDF route a 503.
//   - Sidebar state in Chromium (service:chromium, TC-31 browser half): the
//     probe testdata/ui/sidebar_state_probe.go.txt is overlaid into
//     internal/ui/nav (go test -overlay; the source tree is untouched) and run
//     as a child go test under the scenario tag. Over the session page with
//     ui.nav loaded it opens headless Chromium, finishes one of two running
//     sessions and reports every row as drawn; the steps assert on that. The
//     browser is DSH_BROWSER, else the machine's Chrome; a failed preflight
//     fails the scenario, never skips it.

var sfpOuterT *testing.T

const (
	sfpNavDir    = "internal/ui/nav"
	sfpNavName   = "TestE2ESFPSidebarState"
	sfpNavFile   = "zz_e2e_sfp_sidebar_test.go"
	sfpNavSource = "testdata/ui/sidebar_state_probe.go.txt"

	sfpGoldenDir = "testdata/ui/preview"
	sfpSession   = "s1"
)

type sfpState struct {
	uhpState
	sids   []string
	status int
	body   string

	// Preview HTML per kind.
	work     string
	off      office.Service
	previews []sfpPreview
	srv      *httptest.Server
	cleanups []func()

	// Sidebar state in Chromium.
	info      browser.Info
	page      string
	running   string
	finishing string
	nav       sfpSidebarOut
}

type sfpPreview struct {
	golden, path, query, kind string
	status                    int
	body                      string
}

type sfpRow struct {
	Present bool   `json:"present"`
	Status  string `json:"status"`
	Spinner bool   `json:"spinner"`
	Spin    string `json:"spin"`
	Drawn   bool   `json:"drawn"`
	Still   bool   `json:"still"`
}

type sfpSidebarOut struct {
	Reached      []string          `json:"reached"`
	Before       map[string]sfpRow `json:"before"`
	After        map[string]sfpRow `json:"after"`
	Live         bool              `json:"live"`
	SameDocument bool              `json:"sameDocument"`
	Finished     bool              `json:"finished"`
}

// webWithThreeSessions starts dsh web with a session in each of three
// workspaces (a workspace's blank session is reused, so one per workspace).
func (s *sfpState) webWithThreeSessions() error {
	if err := s.startHost(uhpBin); err != nil {
		return err
	}
	s.sids = []string{s.sid, s.other}
	dir := filepath.Join(s.root, "workspace3")
	var ws struct {
		ID string `json:"id"`
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := s.c.postJSON("/workspaces", url.Values{"path": {dir}}, &ws); err != nil {
		return err
	}
	third, err := s.newSession(ws.ID, "sfp-3")
	if err != nil {
		return err
	}
	s.sids = append(s.sids, third)
	if third == s.sid || third == s.other {
		return fmt.Errorf("the third session is an earlier one (%s)", third)
	}
	return nil
}

// sidebar sends what htmx sends from the sidebar: the owner's token and origin,
// HX-Request, and HTML accepted.
func (s *sfpState) sidebar(method, path string) error {
	code, body, err := s.c.request(method, path, nil, "text/html", map[string]string{"HX-Request": "true"})
	s.status, s.body = code, string(body)
	return err
}

func (s *sfpState) archivesFirst() error {
	return s.sidebar(http.MethodPost, "/sessions/"+s.sids[0]+"/archive")
}

func (s *sfpState) undoPath() string { return "/sessions/" + s.sids[0] + "/archive" }

func (s *sfpState) noticeOffersUndo() error {
	if s.status != http.StatusOK || !strings.Contains(s.body, "Session archived.") ||
		!strings.Contains(s.body, `hx-delete="`+s.undoPath()+`"`) {
		return fmt.Errorf("the archive answered %d:\n%s", s.status, s.body)
	}
	return nil
}

// undoes follows the notice's undo form: its hx-delete path.
func (s *sfpState) undoes() error { return s.sidebar(http.MethodDelete, s.undoPath()) }

func (s *sfpState) noticeRestored() error {
	if s.status != http.StatusOK || !strings.Contains(s.body, "Session restored.") {
		return fmt.Errorf("the undo answered %d:\n%s", s.status, s.body)
	}
	return nil
}

func (s *sfpState) deletesSecond() error {
	code, body, err := s.c.send(http.MethodDelete, "/sessions/"+s.sids[1], nil)
	if err != nil {
		return err
	}
	if code != http.StatusNoContent {
		return fmt.Errorf("DELETE /sessions/%s answered %d: %s", s.sids[1], code, body)
	}
	return nil
}

func (s *sfpState) stops() error {
	err := s.host.Stop()
	s.host = nil
	return err
}

func (s *sfpState) open() (*sql.DB, error) {
	return sql.Open("sqlite", home.New(filepath.Join(s.root, "home")).DB())
}

// storeShows reads the reopened store: the second session deleted (gone, or
// marked deleting for the collector) and the first and third active.
func (s *sfpState) storeShows() error {
	db, err := s.open()
	if err != nil {
		return err
	}
	defer db.Close()
	active := map[string]bool{}
	rows, err := db.Query(`SELECT id FROM sessions WHERE state = 'active'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		active[id] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(active) != 2 || !active[s.sids[0]] || !active[s.sids[2]] || active[s.sids[1]] {
		return fmt.Errorf("active sessions %v, want %s and %s with %s deleted", active, s.sids[0], s.sids[2], s.sids[1])
	}
	var state string
	switch err := db.QueryRow(`SELECT state FROM sessions WHERE id = ?`, s.sids[1]).Scan(&state); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case state != "deleting":
		return fmt.Errorf("the deleted session reads %q", state)
	}
	return nil
}

func (s *sfpState) firstNotArchived() error {
	db, err := s.open()
	if err != nil {
		return err
	}
	defer db.Close()
	var archive string
	err = db.QueryRow(`SELECT f.archive FROM session_flags f JOIN sessions s ON s.uid = f.session WHERE s.id = ?`, s.sids[0]).Scan(&archive)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("the first session has no flags row: the archive never reached the store")
	}
	if err != nil {
		return err
	}
	if archive != "" {
		return fmt.Errorf("the first session's archive mark is %q after the undo", archive)
	}
	return nil
}

// --- Preview HTML per kind -------------------------------------------------------

// sfpPeer admits every request as the owner.
type sfpPeer struct{}

func (sfpPeer) ID() string                  { return "p1" }
func (sfpPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (sfpPeer) Context() context.Context    { return context.Background() }
func (sfpPeer) FormToken() string           { return "form-p1" }

// sfpSessions resolves sfpSession; any other session is unknown.
type sfpSessions struct{}

func (sfpSessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != sfpSession {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// sfpNoOffice is an office service whose LibreOffice is missing; converting
// through it is a test failure.
type sfpNoOffice struct {
	office.Service
	reason string
}

func (o sfpNoOffice) Status() office.Status {
	return office.Status{State: office.StateMissing, Reason: o.reason}
}

func (o sfpNoOffice) Current(context.Context) office.Status {
	return o.Status()
}

func (sfpNoOffice) PDF(context.Context, office.Source) (office.Result, error) {
	return nil, errors.New("the preview converted although LibreOffice is missing")
}

// sfpWorkbook is a two-sheet workbook: shared and inline strings, a number, a
// boolean, a formula, a gap row, and markup in a cell of the second sheet.
func sfpWorkbook() ([]byte, error) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	parts := [][2]string{
		{"xl/workbook.xml", `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets><sheet name="Budget" sheetId="1" r:id="rId1"/><sheet name="Notes" sheetId="2" r:id="rId2"/></sheets></workbook>`},
		{"xl/_rels/workbook.xml.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/></Relationships>`},
		{"xl/sharedStrings.xml", `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>Item</t></si><si><t>Cost</t></si><si><r><t>Ren</t></r><r><t>t</t></r></si></sst>`},
		{"xl/worksheets/sheet1.xml", `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row>` +
			`<row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"><v>1200</v></c></row>` +
			`<row r="4"><c r="A4" t="inlineStr"><is><t>Total</t></is></c><c r="B4"><f>SUM(B2:B3)</f><v>1200</v></c><c r="C4" t="b"><v>1</v></c></row>` +
			`</sheetData></worksheet>`},
		{"xl/worksheets/sheet2.xml", `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row r="1"><c r="A1" t="inlineStr"><is><t>&lt;script&gt;x&lt;/script&gt;</t></is></c></row></sheetData></worksheet>`},
	}
	for _, p := range parts {
		w, err := z.Create(p[0])
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(w, p[1]); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// fixtures writes a file of every preview kind into a scratch workspace:
// text, Markdown with a script, an image, a PDF, a CSV and a workbook, an
// office document, a binary file and a CSV over the sheet bound.
func (s *sfpState) fixtures() error {
	book, err := sfpWorkbook()
	if err != nil {
		return err
	}
	s.work = sfpOuterT.TempDir()
	files := map[string][]byte{
		"notes.txt":   []byte("one\ntwo <b>\nthree\nfour\nfive\n"),
		"README.md":   []byte("# Title\n\nSome *text* and `code`.\n\n<script>alert(1)</script>\n"),
		"pixel.png":   {0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'},
		"paper.pdf":   []byte("%PDF-1.4\n%%EOF\n"),
		"table.csv":   []byte("name,qty\n\"a, b\",1\nc,2\nd,3\ne,4\n"),
		"book.xlsx":   book,
		"letter.docx": []byte("PK\x03\x04not really a docx"),
		"blob.bin":    {0, 1, 2, 3, 0, 0, 0xff},
		"huge.csv":    bytes.Repeat([]byte("x,y\n"), 20<<10),
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(s.work, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (s *sfpState) noLibreOffice(reason string) error {
	s.off = sfpNoOffice{reason: reason}
	return nil
}

// serve mounts ui/preview's routes on host/web over the local filesystem,
// every request the owner's, on a loopback test server.
func (s *sfpState) serve() error {
	svc := wsfiles.New(local.New(), wsfiles.Config{MaxLines: 3})
	d := preview.Deps{
		Files: func() (*wsfiles.Service, bool) { return svc, true },
		Dir: func(id session.ID) (string, error) {
			if id != sfpSession {
				return "", errors.New("workdir/unavailable")
			}
			return s.work, nil
		},
		Office: func() (office.Service, bool) { return s.off, s.off != nil },
		Limits: preview.Limits{SheetMaxBytes: 64 << 10, PageRows: 4},
		Log:    sfpOuterT.Logf,
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.cleanups = append(s.cleanups, root.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sfpSessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return sfpPeer{}, true }})
	f, err := root.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, preview.Routes(d)...)
		return err
	})
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, f.Dispose)
	if err := f.Wait(); err != nil {
		return err
	}
	s.srv = httptest.NewServer(routes)
	s.cleanups = append(s.cleanups, s.srv.Close)
	origin = s.srv.URL
	return nil
}

func (s *sfpState) get(path string, hdr ...string) (int, http.Header, string, error) {
	req, err := http.NewRequest(http.MethodGet, s.srv.URL+path, nil)
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("HX-Request", "true")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := s.srv.Client().Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b), err
}

func (s *sfpState) opensEach(t *godog.Table) error {
	if s.work == "" || s.off == nil {
		return errors.New("no fixtures or no office service")
	}
	if err := s.serve(); err != nil {
		return err
	}
	if len(t.Rows) < 2 {
		return errors.New("the table names no fixture")
	}
	for _, r := range t.Rows[1:] {
		if len(r.Cells) != 4 {
			return fmt.Errorf("a table row has %d cells", len(r.Cells))
		}
		p := sfpPreview{golden: r.Cells[0].Value, path: r.Cells[1].Value, query: r.Cells[2].Value, kind: r.Cells[3].Value}
		v, err := url.ParseQuery(p.query)
		if err != nil {
			return err
		}
		v.Set("path", p.path)
		var hdr http.Header
		p.status, hdr, p.body, err = s.get("/sessions/" + sfpSession + "/preview?" + v.Encode())
		if err != nil {
			return err
		}
		if ct := hdr.Get("Content-Type"); p.status == http.StatusOK && !strings.HasPrefix(ct, "text/html") {
			return fmt.Errorf("the preview of %s answered %q", p.golden, ct)
		}
		s.previews = append(s.previews, p)
	}
	return nil
}

var sfpKindRE = regexp.MustCompile(`^<section class="pv" id="pv" data-kind="([a-z]+)"`)

func (s *sfpState) answeredKinds() error {
	if len(s.previews) == 0 {
		return errors.New("no preview was opened")
	}
	for _, p := range s.previews {
		if p.status != http.StatusOK {
			return fmt.Errorf("the preview of %s answered %d: %s", p.golden, p.status, p.body)
		}
		m := sfpKindRE.FindStringSubmatch(p.body)
		if m == nil || m[1] != p.kind {
			return fmt.Errorf("the preview of %s is drawn as kind %v, want %q:\n%s", p.golden, m, p.kind, p.body)
		}
	}
	return nil
}

func (s *sfpState) lintClean() error {
	for _, p := range s.previews {
		if err := kit.Lint(p.body); err != nil {
			return fmt.Errorf("the preview of %s: %w", p.golden, err)
		}
	}
	return nil
}

// sfpStampRE is an image address's version token, which holds the file's mtime.
var sfpStampRE = regexp.MustCompile(`v=[0-9a-f]{12}`)

func (s *sfpState) equalGoldens() error {
	if len(s.previews) == 0 {
		return errors.New("no preview was opened")
	}
	var errs []error
	for _, p := range s.previews {
		got := sfpStampRE.ReplaceAllString(p.body, "v=STAMP")
		if err := ccfGolden(filepath.Join(sfpGoldenDir, p.golden+".golden"), got); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *sfpState) officePreview() (sfpPreview, error) {
	for _, p := range s.previews {
		if p.kind == string(preview.KindOffice) {
			return p, nil
		}
	}
	return sfpPreview{}, errors.New("no office document was previewed")
}

func (s *sfpState) officeUnavailable(reason string) error {
	p, err := s.officePreview()
	if err != nil {
		return err
	}
	if !strings.Contains(p.body, `<div class="pv-unavailable" role="status" data-reason="`+reason+`">`) ||
		!strings.Contains(p.body, `<p class="pv-code">`+reason+`</p>`) {
		return fmt.Errorf("the office preview shows no %s panel:\n%s", reason, p.body)
	}
	if strings.Contains(p.body, "<dsh-pdf") || strings.Contains(p.body, "/preview/pdf") {
		return fmt.Errorf("the office preview embeds a PDF without LibreOffice:\n%s", p.body)
	}
	return nil
}

func (s *sfpState) officePDF503(reason string) error {
	p, err := s.officePreview()
	if err != nil {
		return err
	}
	code, hdr, body, err := s.get("/sessions/"+sfpSession+"/preview/pdf?path="+url.QueryEscape(p.path), "Accept", "application/json")
	if err != nil {
		return err
	}
	if code != http.StatusServiceUnavailable || !strings.Contains(body, `"reason":"`+reason+`"`) || hdr.Get("Retry-After") == "" {
		return fmt.Errorf("the office PDF route answered %d (Retry-After %q): %s", code, hdr.Get("Retry-After"), body)
	}
	return nil
}

// --- Sidebar state in Chromium ------------------------------------------------------

func (s *sfpState) preflight() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the sidebar scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

func (s *sfpState) pageOpen(page, running, finishing string) error {
	if page != sfpSession {
		return fmt.Errorf("the probe's site opens %s, not %s", sfpSession, page)
	}
	s.page, s.running, s.finishing = page, running, finishing
	return nil
}

func (s *sfpState) finishes(id string) error {
	if s.info.Path == "" || s.page == "" {
		return errors.New("no browser or no open session page")
	}
	if id != s.finishing {
		return fmt.Errorf("session %s is not the one set to finish (%s)", id, s.finishing)
	}
	err := ccfProbe(sfpNavSource, sfpNavDir, sfpNavFile, sfpNavName,
		[]string{"SFP_RUNNING=" + s.running, "SFP_FINISHING=" + s.finishing, browser.EnvBrowser + "=" + s.info.Path}, &s.nav)
	if err != nil {
		return fmt.Errorf("the probe stopped after %v: %w", s.nav.Reached, err)
	}
	if !s.nav.Finished {
		return fmt.Errorf("the probe stopped after %v", s.nav.Reached)
	}
	return nil
}

// spinning is a row drawn running with its ring, turning unless the browser
// asks for reduced motion.
func sfpSpinning(r sfpRow) bool {
	want := "nav-spin"
	if r.Still {
		want = "none"
	}
	return r.Present && r.Status == "running" && r.Spinner && r.Drawn && r.Spin == want
}

func (s *sfpState) spinningBefore(a, b string) error {
	for _, id := range []string{a, b} {
		if r := s.nav.Before[id]; !sfpSpinning(r) {
			return fmt.Errorf("before the finish the row of %s was %+v, want running with its spinner", id, r)
		}
	}
	return nil
}

func (s *sfpState) unreadAfter(id string) error {
	r := s.nav.After[id]
	if !r.Present || r.Status != "unread" || r.Spinner {
		return fmt.Errorf("after the finish the row of %s is %+v, want unread without a spinner", id, r)
	}
	return nil
}

func (s *sfpState) stillSpinning(id string) error {
	if r := s.nav.After[id]; !sfpSpinning(r) {
		return fmt.Errorf("after the other finished the row of %s is %+v, want still running with its spinner", id, r)
	}
	return nil
}

func (s *sfpState) noReload() error {
	if !s.nav.Live || !s.nav.SameDocument {
		return fmt.Errorf("stream live %v, same document %v", s.nav.Live, s.nav.SameDocument)
	}
	return nil
}

func InitializeScenario_browser_ui_at_parity_sidebar_files_and_previews(ctx *godog.ScenarioContext) {
	s := &sfpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = sfpState{}
		s.ctx, s.cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if err != nil && s.host != nil {
			sfpOuterT.Logf("dsh web output:\n%s", uhpRedact(uhpPlain(s.host.Stdout.String()+s.host.Stderr.String())))
		}
		s.close()
		for i := len(s.cleanups) - 1; i >= 0; i-- {
			s.cleanups[i]()
		}
		return c, nil
	})
	ctx.Step(`^dsh web on a temp home with three sessions$`, s.webWithThreeSessions)
	ctx.Step(`^the owner archives the first session from the sidebar$`, s.archivesFirst)
	ctx.Step(`^the answer is a notice offering undo$`, s.noticeOffersUndo)
	ctx.Step(`^the owner undoes the archive from the notice$`, s.undoes)
	ctx.Step(`^the answer is a notice that the session is restored$`, s.noticeRestored)
	ctx.Step(`^the owner deletes the second session$`, s.deletesSecond)
	ctx.Step(`^dsh web stops$`, s.stops)
	ctx.Step(`^the store reopened shows one deleted and two active sessions$`, s.storeShows)
	ctx.Step(`^the first session is not archived$`, s.firstNotArchived)

	ctx.Step(`^a session whose workspace holds a fixture file of each preview kind$`, s.fixtures)
	ctx.Step(`^the office service reports LibreOffice (.+)$`, s.noLibreOffice)
	ctx.Step(`^the owner opens the preview of each fixture:$`, s.opensEach)
	ctx.Step(`^every preview answers 200 with the kind in its table row$`, s.answeredKinds)
	ctx.Step(`^every preview passes the kit lint$`, s.lintClean)
	ctx.Step(`^every preview equals its committed golden$`, s.equalGoldens)
	ctx.Step(`^the office preview shows the unavailable message with reason "([^"]*)" and embeds no PDF$`, s.officeUnavailable)
	ctx.Step(`^the office PDF route answers 503 with reason "([^"]*)"$`, s.officePDF503)

	ctx.Step(`^Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight$`, s.preflight)
	ctx.Step(`^the session page of "([^"]*)" is open in Chromium with sessions "([^"]*)" and "([^"]*)" running beside it$`, s.pageOpen)
	ctx.Step(`^session "([^"]*)" finishes its turn while the page is open$`, s.finishes)
	ctx.Step(`^before the finish the rows of "([^"]*)" and "([^"]*)" showed the running spinner$`, s.spinningBefore)
	ctx.Step(`^the row of "([^"]*)" shows unread without a spinner$`, s.unreadAfter)
	ctx.Step(`^the row of "([^"]*)" still shows running with its spinner$`, s.stillSpinning)
	ctx.Step(`^the rows changed over the live stream without a reload$`, s.noReload)
}

func TestE2E_browser_ui_at_parity_sidebar_files_and_previews(t *testing.T) {
	sfpOuterT, uhpOuterT, ccfOuterT = t, t, t
	mod := filepath.Join("..", "..", "..")
	uhpBin = launcher.Build(t, mod, "./cmd/dsh")
	uhpTermHost = launcher.Build(t, mod, "./internal/testkit/web/testdata/termhost")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_sidebar_files_and_previews,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_sidebar_files_and_previews.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("sidebar files and previews scenarios failed")
	}
}
