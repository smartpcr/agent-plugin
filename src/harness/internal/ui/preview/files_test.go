package preview_test

import (
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

// workspace is a session directory with a nested file, a hidden one and a
// line to search for; the host lists at most maxEntries entries a level.
func workspace(t *testing.T, maxEntries int) *httptest.Server {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"notes.txt":           "one\n",
		"README.md":           "# Read me\n",
		".env":                "SECRET=1\n",
		"docs/guide.md":       "# Guide\nfind the needle here\n",
		"src/main.go":         "package main\n",
		"src/needle/keep.txt": "x\n",
		"zz-last-is-cut.txt":  "cut\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := deps(root, missing)
	svc := wsfiles.New(local.New(), wsfiles.Config{MaxLines: 3, MaxEntries: maxEntries})
	d.Files = func() (*wsfiles.Service, bool) { return svc, true }
	return serve(t, d)
}

// The browser draws the session's directory a level at a time, hidden
// entries only on request and a cut level marked; search answers name and
// line hits in the list's shape (DH-D-UISIDE-5).
func TestFileBrowserGolden(t *testing.T) {
	srv := workspace(t, 6)
	for _, c := range []struct{ name, path string }{
		{"root", "/sessions/s1/files"},
		{"hidden", "/sessions/s1/files/list?hidden=1"},
		{"docs", "/sessions/s1/files/list?dir=docs"},
		{"search", "/sessions/s1/files/search?q=needle"},
		{"search-none", "/sessions/s1/files/search?q=absent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp, body := get(t, srv, c.path)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s = %d %s", c.path, resp.StatusCode, body)
			}
			// A list fragment is swapped into the browser, beside #pv.
			page := body
			if c.name != "root" {
				page += `<section class="pv" id="pv"></section>`
			}
			if err := kit.Lint(page); err != nil {
				t.Errorf("lint: %v", err)
			}
			golden.Assert(t, "files/"+c.name, body)
		})
	}
}

var getRE = regexp.MustCompile(`<a id="(fb-[a-z]+-\d+)" href="[^"]*" hx-get="([^"]*)" hx-target="([^"]*)"`)

// links are the browser's rows and crumbs by id: where each loads, and into
// which region.
func links(body string) map[string][2]string {
	out := map[string][2]string{}
	for _, m := range getRE.FindAllStringSubmatch(body, -1) {
		out[m[1]] = [2]string{html.UnescapeString(m[2]), m[3]}
	}
	return out
}

// Following the links: a directory row lists its level into #fb-list, a file
// row loads that file's preview into #pv, a line hit opens the file at its
// line, and the crumbs lead back to the root.
func TestFileBrowserLinksReachPreviews(t *testing.T) {
	srv := workspace(t, 6)
	_, root := get(t, srv, "/sessions/s1/files")
	if !strings.Contains(root, `<section class="pv" id="pv"></section>`) || strings.Contains(root, ".env") {
		t.Fatalf("root = %s", root)
	}
	ls := links(root)
	follow := func(id string, from map[string][2]string, target string) string {
		t.Helper()
		l, ok := from[id]
		if !ok || l[1] != target {
			t.Fatalf("%s = %v, want a link into %s", id, l, target)
		}
		resp, body := get(t, srv, l[0])
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d %s", l[0], resp.StatusCode, body)
		}
		return body
	}
	// Entries sort by name: README.md, docs, notes.txt, src, zz-...
	docs := follow("fb-row-1", ls, "#fb-list")
	if !strings.Contains(docs, ">guide.md</a>") {
		t.Fatalf("docs = %s", docs)
	}
	guide := follow("fb-row-0", links(docs), "#pv")
	if !strings.Contains(guide, `id="pv" data-kind="markdown"`) || !strings.Contains(guide, "Guide") {
		t.Fatalf("guide preview = %s", guide)
	}
	back := follow("fb-crumb-0", links(docs), "#fb-list")
	if !strings.Contains(back, ">README.md</a>") {
		t.Fatalf("back = %s", back)
	}
	_, hits := get(t, srv, "/sessions/s1/files/search?q=needle")
	hl := links(hits)
	at := follow("fb-hit-0", hl, "#pv")
	if !strings.Contains(at, `<li value="2">find the needle here</li>`) {
		t.Fatalf("line hit preview = %s", at)
	}
	if dir := follow("fb-hit-1", hl, "#fb-list"); !strings.Contains(dir, ">keep.txt</a>") {
		t.Fatalf("directory hit = %s", dir)
	}
}

// A missing level, a file named as a level and a session with no directory
// are refused as the 40.3 routes refuse them (wsfiles lists a file as missing).
func TestFileBrowserRefusals(t *testing.T) {
	srv := workspace(t, 6)
	for _, c := range []struct {
		path string
		want int
	}{
		{"/sessions/s1/files/list?dir=gone", http.StatusNotFound},
		{"/sessions/s2/files", http.StatusNotFound},
		{"/sessions/s1/files/list?dir=notes.txt", http.StatusNotFound},
	} {
		if resp, body := get(t, srv, c.path); resp.StatusCode != c.want {
			t.Errorf("GET %s = %d, want %d: %s", c.path, resp.StatusCode, c.want, body)
		}
	}
}

// A level's file rows carry an "open beside" form that posts the file's path
// to side.open when the side panel is mounted; directory rows and a host
// without the panel draw none.
func TestFileBrowserOpensBeside(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "a b.md"), []byte("# A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := wsfiles.New(local.New(), wsfiles.Config{})
	for _, beside := range []string{"/sessions/s1/side/tabs", ""} {
		d := deps(root, missing)
		d.Files = func() (*wsfiles.Service, bool) { return svc, true }
		d.Beside = func(sid string) string {
			if sid != "s1" {
				t.Errorf("Beside(%q)", sid)
			}
			return beside
		}
		srv := serve(t, d)
		_, top := get(t, srv, "/sessions/s1/files/list")
		_, docs := get(t, srv, "/sessions/s1/files/list?dir=docs")
		want := `<form class="fb-side" method="post" action="/sessions/s1/side/tabs"><input type="hidden" name="_token" value="form-"><input type="hidden" name="addr" value="docs/a b.md"><button type="submit" class="fb-side-open" aria-label="Open a b.md beside the conversation">&#8677;</button></form>`
		if got := strings.Contains(docs, want); got != (beside != "") {
			t.Errorf("beside %q: the file row's form drawn %v:\n%s", beside, got, docs)
		}
		if strings.Contains(top, "fb-side") {
			t.Errorf("a directory row has an open-beside form:\n%s", top)
		}
	}
}

// The browser's header offers "Open in" where the host gives an address for the
// session's items to who asks, and nothing without one.
func TestFileBrowserHeaderOffersOpenIn(t *testing.T) {
	for _, addr := range []string{"/sessions/s1/open-in", ""} {
		d := deps(t.TempDir(), missing)
		d.OpenIn = func(who ui.Principal, sid string) string {
			if who.Kind != access.KindOwner || sid != "s1" {
				t.Errorf("OpenIn(%+v, %q)", who, sid)
			}
			return addr
		}
		_, body := get(t, serve(t, d), "/sessions/s1/files")
		head, _, _ := strings.Cut(body, `id="fb-list"`)
		if got := strings.Contains(head, `hx-get="/sessions/s1/open-in"`); got != (addr != "") || strings.Contains(body, "fb-openin") != got {
			t.Errorf("address %q: open in drawn %v:\n%s", addr, got, body)
		}
	}
}

// A level holding more entries than the host lists ends with the cut marker;
// which entries were kept is the provider's order, so only the count is fixed.
func TestFileBrowserMarksACutLevel(t *testing.T) {
	_, body := get(t, workspace(t, 2), "/sessions/s1/files/list?hidden=1")
	if !strings.Contains(body, `<p class="fb-cut" role="status">This folder has more entries than are listed.</p>`) || strings.Count(body, `class="fb-row"`) != 2 {
		t.Fatalf("cut level = %s", body)
	}
	_, body = get(t, workspace(t, 6), "/sessions/s1/files/list?hidden=1")
	if strings.Contains(body, "fb-cut") {
		t.Fatalf("whole level marked cut: %s", body)
	}
}
