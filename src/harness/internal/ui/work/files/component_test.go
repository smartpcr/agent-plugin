package files_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/files"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/deliver/present"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/changes"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

const origin = "http://dsh.test"

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type resolver struct{}

func (resolver) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

type app struct {
	routes *web.Routes
	deps   files.Deps
	held   session.Session
	blobs  *blob.Store
	att    *attachments.Store
	who    access.Principal
	// root holds the presented files' sources.
	root string
}

const patch = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+token=hunter2\n" +
	"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-y\n+z\n"

func mount(t *testing.T) *app {
	t.Helper()
	c := cordis.New()
	c.Loggers().ClearExporters()
	t.Cleanup(c.Dispose)
	sess := session.NewService(c, memstore.New(), session.Config{})
	h, err := sess.Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: "s1"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	a := &app{held: h, who: access.OwnerPrincipal()}
	if a.blobs, err = blob.New(l); err != nil {
		t.Fatal(err)
	}
	if a.att, err = attachments.New(a.blobs, attachments.Config{}); err != nil {
		t.Fatal(err)
	}
	a.deps = files.Deps{
		Sessions:    func() (session.Service, bool) { return sess, true },
		Blobs:       func() (*blob.Store, bool) { return a.blobs, true },
		Attachments: func() (*attachments.Store, bool) { return a.att, true },
		Mask:        func(s string) string { return strings.ReplaceAll(s, "hunter2", "******") },
	}
	a.root = t.TempDir()
	src := ops.New(c, local.New(), nil, ops.Options{})
	a.deps.Source = func() (files.Source, bool) { return src, true }
	a.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: resolver{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{a.who}, true }})
	reg := cordis.New()
	reg.Loggers().ClearExporters()
	t.Cleanup(reg.Dispose)
	if _, err := a.routes.Handle(reg, files.Routes(a.deps, t.Logf)...); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *app) append(t *testing.T, d event.Draft, err error) event.Seq {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	seq, err := a.held.Append(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	return seq.Seq
}

// changed records a git turn whose hunks are patch.
func (a *app) changed(t *testing.T, turn int) event.Seq { return a.changedWith(t, turn, patch) }

// changedWith records a git turn whose hunks are p.
func (a *app) changedWith(t *testing.T, turn int, p string) event.Seq {
	t.Helper()
	ref, err := a.blobs.Put(t.Context(), blob.KindData, strings.NewReader(p), -1)
	if err != nil {
		t.Fatal(err)
	}
	d, err := changes.ChangesType.Draft(changes.Payload{Turn: turn, Dir: "/w", Coverage: changes.CoverageGit,
		Files: []changes.File{{Path: "a.go", Status: "M", Source: "tool", Added: 1, Deleted: 1}, {Path: "b.go", Status: "A", Source: "other", Added: 1}},
		Hunks: ref.String(), HunksBytes: ref.Size})
	return a.append(t, d, err)
}

// presented records a present call of one file with body.
func (a *app) presented(t *testing.T, name, body string) event.Seq {
	t.Helper()
	fr, err := a.att.SaveFile(t.Context(), name, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	path := a.source(t, name, body)
	sum := sha256.Sum256([]byte(body))
	d, err := present.Type.Draft(present.Payload{CallID: "call-1", Files: []present.File{
		{Path: path, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body)), Copy: fr.Ref.String(), Name: fr.Name}}})
	return a.append(t, d, err)
}

// source writes the presented file name's source and answers its path.
func (a *app) source(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(a.root, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (a *app) get(path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, origin+path, nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	a.routes.ServeHTTP(rec, req)
	return rec
}

func (a *app) draw(t *testing.T) string {
	t.Helper()
	cs := files.Contributions(a.deps)
	h, err := cs[0].Render(t.Context(), ui.Req{Principal: ui.Principal{Kind: a.who.Kind, ID: a.who.ID}}, shell.Scope{Session: "s1"}, ui.SafeHTML{})
	if err != nil {
		t.Fatal(err)
	}
	return h.String()
}

// The section lists each turn's changes and each presented file, and opens
// the patch, a preview and the download from the session's own records.
func TestFilesShowChangesAndPresentations(t *testing.T) {
	a := mount(t)
	empty := a.draw(t)
	if !strings.Contains(empty, `id="files-s1"`) || !strings.Contains(empty, " hidden") || !strings.Contains(empty, "every "+files.PollEvery) {
		t.Fatalf("an empty section is not a hidden, polling placeholder:\n%s", empty)
	}
	cs := a.changed(t, 1)
	ps := a.presented(t, "report.txt", "total: 3\nsecret hunter2\n")
	page := html.UnescapeString(a.draw(t))
	for _, want := range []string{`id="files-turn-` + fmt.Sprint(cs) + `"`, "<code>a.go</code>", "<code>b.go</code>", `data-status="A"`,
		"/sessions/s1/files/changes/" + fmt.Sprint(cs) + "?path=b.go", `id="files-card-` + fmt.Sprint(ps) + `-0"`,
		"/sessions/s1/files/presented/" + fmt.Sprint(ps) + "/0/download", `download="report.txt"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("section lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, " hidden") {
		t.Fatalf("a section with files is hidden:\n%s", page)
	}

	all := a.get(fmt.Sprintf("/sessions/s1/files/changes/%d", cs))
	if all.Code != http.StatusOK || !strings.Contains(all.Body.String(), "a/b.go") || !strings.Contains(all.Body.String(), "token=******") ||
		strings.Contains(all.Body.String(), "hunter2") {
		t.Fatalf("review = %d, want the masked whole patch:\n%s", all.Code, all.Body)
	}
	one := a.get(fmt.Sprintf("/sessions/s1/files/changes/%d?path=b.go", cs))
	if one.Code != http.StatusOK || !strings.Contains(html.UnescapeString(one.Body.String()), "+z") || strings.Contains(one.Body.String(), "a/a.go") {
		t.Fatalf("review of b.go = %d, want only its diff:\n%s", one.Code, one.Body)
	}
	pv := a.get(fmt.Sprintf("/sessions/s1/files/presented/%d/0", ps))
	if pv.Code != http.StatusOK || !strings.Contains(pv.Body.String(), "total: 3") || strings.Contains(pv.Body.String(), "hunter2") {
		t.Fatalf("preview = %d, want the masked text:\n%s", pv.Code, pv.Body)
	}
	dl := a.get(fmt.Sprintf("/sessions/s1/files/presented/%d/0/download", ps))
	if dl.Code != http.StatusOK || dl.Body.String() != "total: 3\nsecret hunter2\n" || dl.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("download = %d %q (%v), want the stored bytes", dl.Code, dl.Body, dl.Header())
	}
}

// A route serves only records of its own type in the session's log: a seq
// naming another event, a file past the call's list, or a guest is refused.
func TestFilesServeOnlyTheSessionsRecords(t *testing.T) {
	a := mount(t)
	cs := a.changed(t, 1)
	ps := a.presented(t, "r.txt", "x")
	for path, want := range map[string]int{
		fmt.Sprintf("/sessions/s1/files/changes/%d", ps):              http.StatusNotFound,
		fmt.Sprintf("/sessions/s1/files/presented/%d/0", cs):          http.StatusNotFound,
		fmt.Sprintf("/sessions/s1/files/presented/%d/1/download", ps): http.StatusNotFound,
		"/sessions/s1/files/changes/999":                              http.StatusNotFound,
		"/sessions/s1/files/changes/x":                                http.StatusNotFound,
	} {
		if got := a.get(path).Code; got != want {
			t.Errorf("GET %s = %d, want %d", path, got, want)
		}
	}
	a.who = access.Principal{Kind: "peer", ID: "p2"}
	if got := a.get(fmt.Sprintf("/sessions/s1/files/presented/%d/0/download", ps)).Code; got != http.StatusForbidden {
		t.Fatalf("guest download = %d, want 403", got)
	}
	if got := a.draw(t); got != "" {
		t.Fatalf("a guest is drawn the section:\n%s", got)
	}
}

// The open section polls with its version: 204 while nothing was recorded,
// the redrawn section once a turn changes files.
func TestOpenFilesFollowTheSession(t *testing.T) {
	a := mount(t)
	first := a.get("/sessions/s1/files/section")
	since := between(first.Body.String(), "/sessions/s1/files/section?since=", `"`)
	if since == "" {
		t.Fatalf("section carries no version:\n%s", first.Body)
	}
	if got := a.get("/sessions/s1/files/section?since=" + since).Code; got != http.StatusNoContent {
		t.Fatalf("unchanged poll = %d, want 204", got)
	}
	a.changed(t, 2)
	next := a.get("/sessions/s1/files/section?since=" + since)
	if next.Code != http.StatusOK || !strings.Contains(next.Body.String(), "<code>a.go</code>") {
		t.Fatalf("poll after a change = %d, want the redrawn section:\n%s", next.Code, next.Body)
	}
}

func between(s, from, to string) string {
	_, after, ok := strings.Cut(s, from)
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(after, to)
	return v
}

var (
	bodyRe    = regexp.MustCompile(`(?s)<pre class="wf-body">(.*?)</pre>`)
	moreRe    = regexp.MustCompile(`class="wf-more" href="([^"]+)"`)
	earlierRe = regexp.MustCompile(`class="wf-earlier" href="([^"]+)"`)
)

// TestPatchPagesTheSelectedFile is a review past the first page: the file's
// diff starts after ShowBytes of other files, yet its first page is its own
// start, and following More rejoins it, as the whole patch, exactly.
func TestPatchPagesTheSelectedFile(t *testing.T) {
	defer func(n int64) { files.ShowBytes = n }(files.ShowBytes)
	files.ShowBytes = 64
	a := mount(t)
	var big, small strings.Builder
	big.WriteString("diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,40 +1,40 @@\n")
	for i := range 40 {
		fmt.Fprintf(&big, "+line %d of a\n", i)
	}
	small.WriteString("diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1,9 +1,9 @@\n")
	for i := range 9 {
		fmt.Fprintf(&small, "+line %d of b\n", i)
	}
	cs := a.changedWith(t, 1, big.String()+small.String())
	follow := func(path string) (string, int) {
		var got strings.Builder
		pages := 0
		for next := path; next != ""; pages++ {
			rec := a.get(next)
			body := html.UnescapeString(rec.Body.String())
			m := bodyRe.FindStringSubmatch(body)
			if rec.Code != http.StatusOK || m == nil || m[1] == "" {
				t.Fatalf("page %d of %s = %d, want a part of the patch:\n%s", pages, path, rec.Code, body)
			}
			got.WriteString(m[1])
			next = ""
			if mm := moreRe.FindStringSubmatch(body); mm != nil {
				next = mm[1]
			}
		}
		return got.String(), pages
	}
	got, pages := follow(fmt.Sprintf("/sessions/s1/files/changes/%d?path=b.go", cs))
	if got != small.String() || pages < 2 {
		t.Fatalf("b.go over %d pages:\n%q\nwant\n%q", pages, got, small.String())
	}
	if got, _ := follow(fmt.Sprintf("/sessions/s1/files/changes/%d", cs)); got != big.String()+small.String() {
		t.Fatalf("the whole patch rejoined:\n%q", got)
	}
	if rec := a.get(fmt.Sprintf("/sessions/s1/files/changes/%d?from=-1", cs)); rec.Code != http.StatusBadRequest {
		t.Fatalf("a negative from = %d", rec.Code)
	}
}

// TestEarlierFilesStayReachable is a long session: more changed turns than
// the section keeps, then more unrelated events than it reads. The section
// stays, with Earlier, and following Earlier reaches every turn and the first
// presentation exactly once.
func TestEarlierFilesStayReachable(t *testing.T) {
	defer func(n int) { files.ScanEvents = n }(files.ScanEvents)
	files.ScanEvents = 20
	a := mount(t)
	a.presented(t, "first.txt", "one")
	for turn := 1; turn <= files.KeepTurns+2; turn++ {
		a.changed(t, turn)
	}
	for i := range 3 * files.ScanEvents / 2 {
		d, err := event.TurnStartType.Draft(event.TurnStart{Turn: 100 + i})
		a.append(t, d, err)
		d, err = event.TurnEndType.Draft(event.TurnEnd{Turn: 100 + i, Reason: event.Reason{Kind: event.ReasonCompleted}})
		a.append(t, d, err)
	}
	page := html.UnescapeString(a.draw(t))
	if strings.Contains(page, " hidden") || strings.Contains(page, "wf-turn") || !earlierRe.MatchString(page) {
		t.Fatalf("the section past its window is not a visible Earlier link:\n%s", page)
	}
	seen := map[string]int{}
	turnRe := regexp.MustCompile(`data-turn="(\d+)"`)
	for next, n := earlierRe.FindStringSubmatch(page)[1], 0; next != ""; n++ {
		if n > 10 {
			t.Fatal("Earlier does not reach the log's start")
		}
		rec := a.get(next)
		body := html.UnescapeString(rec.Body.String())
		if rec.Code != http.StatusOK || !strings.Contains(body, `class="wf-history"`) || strings.Contains(body, "hx-trigger") {
			t.Fatalf("earlier page %s = %d:\n%s", next, rec.Code, body)
		}
		for _, m := range turnRe.FindAllStringSubmatch(body, -1) {
			seen["turn "+m[1]]++
		}
		seen["first.txt"] += strings.Count(body, `download="first.txt"`)
		next = ""
		if m := earlierRe.FindStringSubmatch(body); m != nil {
			next = m[1]
		}
	}
	for turn := 1; turn <= files.KeepTurns+2; turn++ {
		if seen[fmt.Sprintf("turn %d", turn)] != 1 {
			t.Errorf("turn %d shown %d times across the earlier pages (%v)", turn, seen[fmt.Sprintf("turn %d", turn)], seen)
		}
	}
	if seen["first.txt"] != 1 {
		t.Errorf("the first presentation shown %d times (%v)", seen["first.txt"], seen)
	}
}

// TestPresentedFileComparesItsSource is a presented file edited, deleted and
// replaced outside the session: the card says which at the next poll, the
// plain download serves the file as it is now, and the kept copy stays the
// presented bytes.
func TestPresentedFileComparesItsSource(t *testing.T) {
	a := mount(t)
	ps := a.presented(t, "report.txt", "v1\n")
	path := filepath.Join(a.root, "report.txt")
	card := regexp.MustCompile(`<li class="wf-card"[^>]*data-origin="([^"]*)"[^>]*>(.*?)</li>`)
	since := regexp.MustCompile(`hx-get="(/sessions/s1/files/section\?since=[^"]+)"`)
	cur := fmt.Sprintf("/sessions/s1/files/presented/%d/0/download", ps)
	look := func(want string, links ...string) string {
		t.Helper()
		page := a.draw(t)
		m := card.FindStringSubmatch(page)
		if m == nil || m[1] != want {
			t.Fatalf("card origin = %v, want %q:\n%s", m, want, page)
		}
		for _, l := range []string{"wf-download", "wf-copy", "wf-source"} {
			if strings.Contains(m[2], `class="`+l+`"`) != slices.Contains(links, l) {
				t.Fatalf("%s card: %s shown = %v, want %v:\n%s", want, l, !slices.Contains(links, l), slices.Contains(links, l), m[2])
			}
		}
		return html.UnescapeString(since.FindStringSubmatch(page)[1])
	}
	body := func(p string, code int, want string) {
		t.Helper()
		rec := a.get(p)
		if rec.Code != code || (code == http.StatusOK && rec.Body.String() != want) {
			t.Fatalf("%s = %d %q, want %d %q", p, rec.Code, rec.Body, code, want)
		}
	}
	poll := look("same", "wf-download")
	body(cur, http.StatusOK, "v1\n")
	if rec := a.get(poll); rec.Code != http.StatusNoContent {
		t.Fatalf("an unchanged poll = %d", rec.Code)
	}
	if err := os.WriteFile(path, []byte("v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := a.get(poll); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-origin="changed"`) {
		t.Fatalf("the poll after an edit = %d:\n%s", rec.Code, rec.Body)
	}
	if page := a.draw(t); !strings.Contains(page, "Changed since presented") {
		t.Fatalf("no changed note:\n%s", page)
	}
	look("changed", "wf-download", "wf-copy", "wf-source")
	body(cur, http.StatusOK, "v2\n")
	body(cur+"?copy=1", http.StatusOK, "v1\n")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	look("missing", "wf-copy", "wf-source")
	body(cur, http.StatusNotFound, "")
	body(cur+"?copy=1", http.StatusOK, "v1\n")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	look("not-file", "wf-copy", "wf-source")
	body(cur, http.StatusConflict, "")
}
