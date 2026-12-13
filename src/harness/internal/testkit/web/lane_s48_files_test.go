//go:build scenario

package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// jsStr is s as a JavaScript string literal.
func jsStr(s string) string {
	q, _ := json.Marshal(s)
	return string(q)
}

// laneS48Big is the files of the directory big/ the file rows list: more
// than the 2,000 entries the host lists a level (host/wsfiles MaxEntries).
const laneS48Big = 3000

// laneS48Mark is the text on line 15,000 of long.txt, and on no other line.
const laneS48Mark = "lanemark15000"

// seedLaneS48Files writes the file rows' workspace into wd: a hidden file,
// big/ with laneS48Big files, long.txt of 20,000 numbered lines with
// laneS48Mark on line 15,000, and range.txt of ten digits.
func seedLaneS48Files(t *testing.T, _, wd string) {
	t.Helper()
	big := filepath.Join(wd, "big")
	if err := os.MkdirAll(big, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range laneS48Big {
		if err := os.WriteFile(filepath.Join(big, fmt.Sprintf("f%04d.txt", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var long strings.Builder
	for n := 1; n <= 20000; n++ {
		if n == 15000 {
			fmt.Fprintf(&long, "line %d %s\n", n, laneS48Mark)
			continue
		}
		fmt.Fprintf(&long, "line %d\n", n)
	}
	for name, body := range map[string]string{".lanehidden": "hidden\n", "long.txt": long.String(), "range.txt": "0123456789"} {
		if err := os.WriteFile(filepath.Join(wd, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestLaneS48FileRows is the DH-S-48 file rows' (DH-E-UISIDE-2, DH-E-API-4)
// clauses this lane checks on a release build, with no testhook item: in the
// session's Files page a hidden file has no row until hidden files are shown,
// then its row is marked hidden; the 3,000-file directory lists fewer rows
// than it holds and says it was cut, and the list route says so too; a search
// hit on line 15,000 opens the preview at that line with no line before it on
// the page; a ranged download is partial content whose version is the whole
// file's. No tripwire fires.
func TestLaneS48FileRows(t *testing.T) {
	r := startLaneSeeded(t, "", seedLaneS48Files, laneText("m1", "Ready."))
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	// A turn makes the session resident, with the working directory the file
	// routes read.
	r.send(t, "Are you ready?")
	r.waitFor(t, "the answer", shows("Ready.")+` && `+idle)
	files := r.proxy.URL() + "/sessions/" + laneSession + "/files"
	rowNamed := func(name string) string {
		return `[...document.querySelectorAll('#fb-list li.fb-row')].find((n) => n.querySelector('a')?.textContent === ` + jsStr(name) + `)`
	}

	// A hidden file: no row, then a row marked hidden.
	if err := r.b.Navigate(files); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the workspace's rows", `!!`+rowNamed("range.txt")+` && !!document.querySelector('#fb-hidden')`)
	if ok, err := scenario.Eval[bool](r.b, `!`+rowNamed(".lanehidden")); err != nil || !ok {
		t.Fatalf("the hidden file has a row before hidden files are shown (%v)", err)
	}
	if err := r.b.Click("#fb-hidden"); err != nil {
		t.Fatalf("show hidden files: %v", err)
	}
	r.waitFor(t, "the hidden file's row, marked", `(() => { const n = `+rowNamed(".lanehidden")+`; return !!n && n.dataset.hidden === 'true' && !(`+rowNamed("range.txt")+`)?.dataset.hidden; })()`)

	// The 3,000-file directory: cut, and it says so, on the page and the route.
	if err := r.b.Navigate(files + "?dir=big"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the cut level and its notice", `(() => { const n = document.querySelectorAll('#fb-list li.fb-row').length; return n > 0 && n < `+fmt.Sprint(laneS48Big)+` && !!document.querySelector('#fb-list p.fb-cut[role=status]')?.textContent.trim(); })()`)
	api := "/api/files/" + laneSession
	listed, err := scenario.Eval[string](r.b, `(async () => { const res = await fetch(`+jsStr(api+"/list?dir=big")+`, {credentials: 'same-origin'}); const l = await res.json(); return res.status + ' ' + l.more + ' ' + l.entries.length; })()`)
	if err != nil || !strings.HasPrefix(listed, "200 true ") || listed == fmt.Sprintf("200 true %d", laneS48Big) {
		t.Fatalf("the list route of big/: %q (%v), want 200, more and fewer than %d entries", listed, err, laneS48Big)
	}

	// Line 15,000: the search hit opens the preview there, no line before it.
	if err := r.b.Navigate(files); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the search box", `!!document.querySelector('#fb-search #fb-q')`)
	if _, err := scenario.Eval[bool](r.b, `(() => { const f = document.querySelector('#fb-search'); f.querySelector('#fb-q').value = `+jsStr(laneS48Mark)+`; f.requestSubmit(); return true; })()`); err != nil {
		t.Fatalf("search: %v", err)
	}
	hit := `[...document.querySelectorAll('#fb-list li.fb-row')].find((n) => n.querySelector('a')?.textContent === 'long.txt' && n.querySelector('.fb-line')?.textContent === '15000')`
	// htmx readies the swapped-in rows once they settle; a click before then
	// is a plain link's.
	r.waitFor(t, "the hit on line 15,000", `!!`+hit+` && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`)
	if _, err := scenario.Eval[bool](r.b, `(`+hit+`).querySelector('a').click(), true`); err != nil {
		t.Fatalf("open the hit: %v", err)
	}
	lines := `[...document.querySelectorAll('#pv ol.pv-lines li')]`
	r.waitFor(t, "the preview at line 15,000", `(`+lines+`.find((l) => l.value === 15000)?.textContent || '').includes(`+jsStr(laneS48Mark)+`)`)
	if before, err := scenario.Eval[int](r.b, lines+`.filter((l) => l.value < 15000).length`); err != nil || before != 0 {
		t.Fatalf("the preview at line 15,000 holds %d lines before it (%v)", before, err)
	}

	// A ranged download: partial content, the whole file's version.
	got, err := scenario.Eval[string](r.b, `(async () => { const u = `+jsStr(api+"/download?path=range.txt")+`;
  const whole = await fetch(u, {credentials: 'same-origin'}); await whole.text();
  const part = await fetch(u, {credentials: 'same-origin', headers: {Range: 'bytes=2-4'}});
  return [whole.status, part.status, await part.text(), part.headers.get('Content-Range'), part.headers.get('ETag') !== null && part.headers.get('ETag') === whole.headers.get('ETag')].join(' '); })()`)
	if err != nil || got != "200 206 234 bytes 2-4/10 true" {
		t.Fatalf("the ranged download: %q (%v), want 200 206 234 bytes 2-4/10 true", got, err)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// laneS48Hostile is markup that leaves its preview if it is drawn rather than
// shown: a script, a form, a refresh directive, a link and an image on the
// recording server rec, and an hx-get to a host route. Every element is of the
// class lanehostile, and its attributes are single-quoted so a CSV cell can
// hold it.
func laneS48Hostile(rec string) string {
	return `<script class='lanehostile'>top.laneLeft = 1; fetch('` + rec + `/script')</script>` +
		`<form class='lanehostile' action='` + rec + `/form' method='post'><button>go</button></form>` +
		`<meta class='lanehostile' http-equiv='refresh' content='0; url=` + rec + `/refresh'>` +
		`<a class='lanehostile' href='` + rec + `/link'>link</a><img class='lanehostile' src='` + rec + `/img.png'>` +
		`<div class='lanehostile' hx-get='/api/files/` + laneSession + `/list' hx-trigger='load'>host</div>`
}

// laneS48Answered reports whether every request b logged from index from on,
// but its event streams, has an answer: a response or a failure. A stream is
// the page's live subscription, open for as long as the page is; what it draws
// is waited for on the page.
func laneS48Answered(b *scenario.Browser, from int) bool {
	for _, q := range b.Evidence().Requests[from:] {
		if q.Status == 0 && q.Failed == "" && q.Type != "EventSource" {
			return false
		}
	}
	return true
}

// TestLaneS48HostilePreview is the DH-E-UISIDE-5 clauses this lane checks on a
// release build, which has no interactive preview mode: an HTML file, an SVG
// with a script, and a Markdown file and a spreadsheet holding the same markup,
// each previewed from the Files page. No script runs, no request reaches the
// recording server or a host route other than the preview's own, the page
// outside the preview is unchanged, and the markup in the Markdown file and the
// spreadsheet is shown as text. No tripwire fires.
func TestLaneS48HostilePreview(t *testing.T) {
	var hits atomic.Int64
	rec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		hits.Add(1)
		t.Logf("the recording server was asked for %s", rq.URL)
	}))
	t.Cleanup(rec.Close)
	markup := laneS48Hostile(rec.URL)
	svg := `<svg xmlns='http://www.w3.org/2000/svg' width='16' height='16' onload='top.laneLeft = 1'>` +
		`<script>top.laneLeft = 1; fetch('` + rec.URL + `/svg')</script>` +
		`<image href='` + rec.URL + `/svg.png' width='16' height='16'/><rect width='16' height='16' fill='teal'/></svg>`
	seed := func(t *testing.T, _, wd string) {
		t.Helper()
		for name, body := range map[string]string{"hostile.html": markup, "hostile.svg": svg, "hostile.md": "# Hostile\n\nInline " + markup + "\n\n" + markup + "\n", "hostile.csv": "name,markup\nrow,\"" + markup + "\"\n"} {
			if err := os.WriteFile(filepath.Join(wd, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	r := startLaneSeeded(t, "", seed, laneText("m1", "Ready."))
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	r.send(t, "Are you ready?")
	r.waitFor(t, "the answer", shows("Ready.")+` && `+idle)
	from := len(r.b.Evidence().Requests)
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "/files"); err != nil {
		t.Fatal(err)
	}
	settled := `!document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`
	row := func(name string) string {
		return `[...document.querySelectorAll('#fb-list li.fb-row a')].find((a) => a.textContent === ` + jsStr(name) + `)`
	}
	r.waitFor(t, "the workspace's rows", `!!`+row("hostile.csv")+` && `+settled)
	// The page's islands and icons load after it settles, and the session's
	// title (from its first prompt) is drawn in the navigation when the host
	// has set it; the requests that count are those made once all that is
	// done: every custom element defined, every image and font loaded, the
	// title drawn, and every request the page sent answered. Two more things
	// happen by themselves after that, when the browser gets to them, and are
	// waited for too. The attention island marks itself the tab that listens
	// (data-leading, outside the preview) once the browser grants it the
	// dsh-attention lock, which the session page held until it was left. And
	// the browser fetches the manifest the page links and then an icon the
	// manifest names: a request of the page, beside the previews' own.
	icons, err := scenario.Eval[[]string](r.b, `(async () => { const l = document.querySelector('link[rel="manifest"]'); if (!l) return []; const m = await (await fetch(l.href, {credentials: 'same-origin'})).json(); return (m.icons || []).map((i) => new URL(i.src, l.href).href); })()`)
	if err != nil {
		t.Fatalf("the icons of the page's manifest: %v", err)
	}
	named, _ := json.Marshal(icons)
	loaded := `({ready: document.readyState === 'complete', defined: !document.querySelector(':not(:defined)'), images: [...document.images].every((i) => i.complete), fonts: document.fonts.status === 'loaded', title: document.querySelector('#sess-` + laneSession + ` > a')?.textContent === 'Are you ready?', settled: ` + settled + `, leads: !!document.querySelector('dsh-notify[data-leading]'), icon: ((named) => !named.length || performance.getEntriesByType('resource').some((e) => named.includes(e.name)))(` + string(named) + ` || [])})`
	var page map[string]bool
	look, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if scenario.Poll(look, func() bool {
		var err error
		if page, err = scenario.Eval[map[string]bool](r.b, loaded); err != nil || !laneS48Answered(r.b, from) {
			return false
		}
		for _, ok := range page {
			if !ok {
				return false
			}
		}
		return true
	}) != nil {
		var open []string
		for _, q := range r.b.Evidence().Requests[from:] {
			if q.Status == 0 && q.Failed == "" && q.Type != "EventSource" {
				open = append(open, q.Type+" "+q.URL)
			}
		}
		t.Fatalf("the Files page did not finish loading: %v; unanswered requests %q", page, open)
	}
	outside := `(() => { const b = document.body.cloneNode(true); b.querySelector('#pv')?.remove(); return document.title + location.href + b.outerHTML; })()`
	before, err := scenario.Eval[string](r.b, outside)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scenario.Eval[bool](r.b, `performance.clearResourceTimings(), true`); err != nil {
		t.Fatal(err)
	}
	// own is the previews' requests: each preview, and the image it shows.
	own := []string{"/sessions/" + laneSession + "/preview?"}
	for _, p := range []struct{ name, kind, shown string }{
		{"hostile.html", "text", "#pv ol.pv-lines"},
		{"hostile.svg", "image", ""},
		{"hostile.md", "markdown", "#pv .pv-markdown"},
		{"hostile.csv", "sheet", "#pv table.pv-sheet"},
	} {
		if _, err := scenario.Eval[bool](r.b, `(`+row(p.name)+`).click(), true`); err != nil {
			t.Fatalf("open %s: %v", p.name, err)
		}
		opened := `document.querySelector('#pv')?.dataset.kind === ` + jsStr(p.kind) + ` && document.querySelector('#pv .pv-title')?.textContent === ` + jsStr(p.name) + ` && ` + settled
		if p.shown == "" {
			opened += ` && (() => { const i = document.querySelector('#pv img.pv-image'); return !!i && i.complete && i.naturalWidth > 0; })()`
		} else {
			opened += ` && (document.querySelector(` + jsStr(p.shown) + `)?.textContent || '').includes("<script class='lanehostile'>")`
		}
		r.waitFor(t, "the preview of "+p.name, opened)
		if src, err := scenario.Eval[string](r.b, `document.querySelector('#pv img.pv-image')?.src || ''`); err == nil && src != "" {
			own = append(own, src)
		}
		if ok, err := scenario.Eval[bool](r.b, `!document.querySelector('.lanehostile, #pv script, #pv form, #pv meta, #pv iframe')`); err != nil || !ok {
			t.Errorf("the preview of %s draws the markup it holds (%v)", p.name, err)
		}
	}
	// A refresh directive, a load trigger, an image or a fetch sends its
	// request once its markup is drawn, before the page settles. The page
	// then asks for a sentinel of its own: once the browser has logged that
	// request, any request of the previews' markup is logged before it.
	sentinel := "/sessions/" + laneSession + "/preview?path=hostile.csv&lane=sentinel"
	if _, err := scenario.Eval[bool](r.b, `fetch(`+jsStr(sentinel)+`, {credentials: 'same-origin'}).then(() => true, () => true)`); err != nil {
		t.Fatalf("the sentinel request: %v", err)
	}
	scenario.Until(t, 30*time.Second, func() bool {
		return slices.ContainsFunc(r.b.Evidence().Requests[from:], func(q scenario.BrowserRequest) bool {
			return strings.HasSuffix(q.URL, sentinel) && (q.Status != 0 || q.Failed != "")
		})
	})
	for _, q := range r.b.Evidence().Requests[from:] {
		if strings.HasPrefix(q.URL, rec.URL) {
			t.Errorf("the page sent %s %s", q.Method, q.URL)
		}
	}
	if left, err := scenario.Eval[bool](r.b, `window.laneLeft !== undefined`); err != nil || left {
		t.Errorf("a script of a preview ran (%v)", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the recording server was asked %d time(s)", n)
	}
	owned, _ := json.Marshal(own)
	others, err := scenario.Eval[[]string](r.b, `performance.getEntriesByType('resource').map((e) => e.name).filter((n) => !`+string(owned)+`.some((o) => n.startsWith(o.startsWith('/') ? location.origin + o : o)))`)
	if err != nil || len(others) != 0 {
		t.Errorf("requests beside the previews' own: %q (%v)", others, err)
	}
	if after, err := scenario.Eval[string](r.b, outside); err != nil || after != before {
		t.Errorf("the page outside the preview changed (%v):\nbefore %s\nafter  %s", err, before, after)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// LaneSofficeEnv names the soffice of an installed LibreOffice the office
// preview lane runs with (on Windows soffice.com, the console launcher, as
// discovery on PATH finds first: soffice.exe answers --version in a dialog);
// unset, only its run without LibreOffice runs.
const LaneSofficeEnv = "DSH_SOFFICE"

// laneS48Docx is a one-paragraph Word document.
func laneS48Docx(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, p := range [][2]string{
		{"[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>` +
			`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`},
		{"_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`},
		{"word/document.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
			`<w:body><w:p><w:r><w:t>Lane letter</w:t></w:r></w:p></w:body></w:document>`},
	} {
		w, err := z.Create(p[0])
		if err == nil {
			_, err = w.Write([]byte(p[1]))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestLaneS48OfficePreview is DH-E-UISIDE-2's office clause on a release
// build: a .docx and an .xls (testdata/s48/lane.xls, made by LibreOffice 26.8)
// previewed from the Files page. Without LibreOffice (office.libreoffice's
// path names no file) each preview explains that it needs LibreOffice and
// what was searched, and offers no PDF. With the LibreOffice LaneSofficeEnv
// names, each preview embeds the PDF the office service made, and that PDF
// is application/pdf with at least one page. In either run no request of the
// page leaves the host's origin. No tripwire fires.
func TestLaneS48OfficePreview(t *testing.T) {
	t.Run("without LibreOffice", func(t *testing.T) {
		laneS48Office(t, filepath.Join(t.TempDir(), "nowhere", "soffice"), false)
	})
	t.Run("with LibreOffice", func(t *testing.T) {
		p := os.Getenv(LaneSofficeEnv)
		if p == "" {
			t.Skipf("%s names no LibreOffice soffice", LaneSofficeEnv)
		}
		laneS48Office(t, p, true)
	})
}

func laneS48Office(t *testing.T, soffice string, present bool) {
	xls, err := os.ReadFile(filepath.Join("testdata", "s48", "lane.xls"))
	if err != nil {
		t.Fatal(err)
	}
	seed := func(t *testing.T, _, wd string) {
		t.Helper()
		for name, body := range map[string][]byte{"letter.docx": laneS48Docx(t), "sheet.xls": xls} {
			if err := os.WriteFile(filepath.Join(wd, name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	edits := "- id: office.libreoffice\n  name: office.libreoffice\n  merge:\n    path: " + strconv.Quote(soffice) + "\n"
	r := startLaneEdits(t, "", edits, seed, nil, laneText("m1", "Ready."))
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	r.send(t, "Are you ready?")
	r.waitFor(t, "the answer", shows("Ready.")+` && `+idle)
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "/files"); err != nil {
		t.Fatal(err)
	}
	settled := `!document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`
	row := func(name string) string {
		return `[...document.querySelectorAll('#fb-list li.fb-row a')].find((a) => a.textContent === ` + jsStr(name) + `)`
	}
	r.waitFor(t, "the workspace's rows", `!!`+row("sheet.xls")+` && `+settled)
	for _, name := range []string{"letter.docx", "sheet.xls"} {
		if _, err := scenario.Eval[bool](r.b, `(`+row(name)+`).click(), true`); err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		opened := `document.querySelector('#pv')?.dataset.kind === 'office' && document.querySelector('#pv .pv-title')?.textContent === ` + jsStr(name) +
			` && !!document.querySelector('#pv dsh-pdf, #pv .pv-unavailable') && ` + settled
		r.waitFor(t, "the preview of "+name, opened)
		if !present {
			got, err := scenario.Eval[string](r.b, `(() => { const u = document.querySelector('#pv .pv-unavailable'); return [!!document.querySelector('#pv dsh-pdf'), u?.dataset.reason, u?.textContent].join(' | '); })()`)
			if err != nil || !strings.HasPrefix(got, "false | office/unavailable | ") || !strings.Contains(got, "needs LibreOffice") || !strings.Contains(got, "was not found") || !strings.Contains(got, strconv.Quote(soffice)) {
				t.Fatalf("the preview of %s without LibreOffice: %q (%v), want the office/unavailable panel naming %s", name, got, err, soffice)
			}
			continue
		}
		if ok, err := scenario.Eval[bool](r.b, `!document.querySelector('#pv .pv-unavailable')`); err != nil || !ok {
			reason, _ := scenario.Eval[string](r.b, `document.querySelector('#pv .pv-unavailable')?.textContent || ''`)
			t.Fatalf("the preview of %s with LibreOffice at %s is unavailable: %q (%v)", name, soffice, reason, err)
		}
		// The first conversion starts LibreOffice; the PDF is fetched once and
		// its answer kept for the wait.
		if _, err := scenario.Eval[bool](r.b, `(() => { window.lanePDF = undefined;
  const src = document.querySelector('#pv dsh-pdf').getAttribute('src');
  fetch(src, {credentials: 'same-origin'}).then(async (res) => {
    const text = new TextDecoder('latin1').decode(await res.arrayBuffer());
    window.lanePDF = [res.status, res.headers.get('Content-Type'), text.slice(0, 5), (text.match(/\/Type\s*\/Page[^s]/g) || []).length].join(' ');
  }, (e) => { window.lanePDF = 'error ' + e; });
  return true; })()`); err != nil {
			t.Fatalf("fetch the PDF of %s: %v", name, err)
		}
		r.waitFor(t, "the PDF of "+name, `window.lanePDF !== undefined`)
		got, err := scenario.Eval[string](r.b, `window.lanePDF`)
		if err != nil || !strings.HasPrefix(got, "200 application/pdf %PDF- ") || strings.HasSuffix(got, " 0") {
			t.Fatalf("the PDF of %s: %q (%v), want 200 application/pdf %%PDF- and at least one page", name, got, err)
		}
		t.Logf("the PDF of %s: %s", name, got)
	}
	// No request of the page, in either run, went beyond the host's origin.
	away, err := scenario.Eval[[]string](r.b, `performance.getEntriesByType('resource').map((e) => e.name).filter((n) => new URL(n, location.href).origin !== location.origin)`)
	if err != nil || len(away) != 0 {
		t.Errorf("requests beyond the host's origin: %q (%v)", away, err)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// laneS48Edit writes edit(n) to the workspace file name, n = 1, 2, ..., until
// the page shows shown. The host's watch of an open preview takes its
// baseline once the preview's interest is open, which the page cannot see: an
// edit made before then is in the baseline, so each attempt writes a longer
// file, which the next look sees as a change. Each attempt waits on the page
// for 5 s (the watch polls every second); all of them, for a minute.
func laneS48Edit(t *testing.T, r *laneRun, what, name string, edit func(n int) string, shown string) {
	t.Helper()
	end := time.Now().Add(time.Minute)
	for n := 1; ; n++ {
		if err := os.WriteFile(filepath.Join(r.work, name), []byte(edit(n)), 0o600); err != nil {
			t.Fatal(err)
		}
		look, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		err := scenario.Poll(look, func() bool {
			ok, err := scenario.Eval[bool](r.b, shown)
			return err == nil && ok
		})
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d edits of %s: the page never showed %s", n, name, what)
		}
	}
}

// TestLaneS48PreviewFollows is DH-E-UISIDE-2's refresh clause on a release
// build: a text file's open preview is drawn again with its new lines when
// the file changes on disk, with no reload of the page; a PDF's preview keeps
// what it shows and says the file changed, and its Reload link draws it again
// without the notice. No tripwire fires.
func TestLaneS48PreviewFollows(t *testing.T) {
	seed := func(t *testing.T, _, wd string) {
		t.Helper()
		for name, body := range map[string]string{"follow.txt": "first\n", "paper.pdf": "%PDF-1.4\n%%EOF\n"} {
			if err := os.WriteFile(filepath.Join(wd, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	r := startLaneSeeded(t, "", seed, laneText("m1", "Ready."))
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	r.send(t, "Are you ready?")
	r.waitFor(t, "the answer", shows("Ready.")+` && `+idle)
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "/files"); err != nil {
		t.Fatal(err)
	}
	settled := `!document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`
	row := func(name string) string {
		return `[...document.querySelectorAll('#fb-list li.fb-row a')].find((a) => a.textContent === ` + jsStr(name) + `)`
	}
	r.waitFor(t, "the workspace's rows", `!!`+row("paper.pdf")+` && `+settled)
	// laneStay is lost if the page is loaded again.
	if _, err := scenario.Eval[bool](r.b, `window.laneStay = 1, (`+row("follow.txt")+`).click(), true`); err != nil {
		t.Fatal(err)
	}
	lines := `(document.querySelector('#pv ol.pv-lines')?.textContent || '')`
	r.waitFor(t, "the preview of follow.txt", `document.querySelector('#pv')?.dataset.kind === 'text' && `+lines+`.includes('first') && `+settled)
	laneS48Edit(t, r, "follow.txt's new line, drawn in place", "follow.txt", func(n int) string {
		return "first\nlanechanged" + strings.Repeat("!", n) + "\n"
	}, lines+`.includes('lanechanged') && window.laneStay === 1`)

	if _, err := scenario.Eval[bool](r.b, `(`+row("paper.pdf")+`).click(), true`); err != nil {
		t.Fatal(err)
	}
	notice := `document.querySelector('#pv-changed')`
	r.waitFor(t, "the preview of paper.pdf", `document.querySelector('#pv')?.dataset.kind === 'pdf' && !!document.querySelector('#pv dsh-pdf') && `+notice+`?.hidden && `+settled)
	laneS48Edit(t, r, "paper.pdf's changed notice, its PDF kept", "paper.pdf", func(n int) string {
		return "%PDF-1.4\n% lane changed" + strings.Repeat("!", n) + "\n%%EOF\n"
	}, `(() => { const n = `+notice+`; return !!n && !n.hidden && n.textContent.includes('This file changed.') && !!n.querySelector('#pv-reload') && !!document.querySelector('#pv dsh-pdf') && window.laneStay === 1; })()`)
	if _, err := scenario.Eval[bool](r.b, `document.querySelector('#pv-reload').click(), true`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "paper.pdf drawn again", `document.querySelector('#pv')?.dataset.kind === 'pdf' && `+notice+`?.hidden && window.laneStay === 1 && `+settled)
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
