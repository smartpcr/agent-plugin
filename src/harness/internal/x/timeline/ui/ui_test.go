package timelineui_test

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
	timelineui "github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline/ui"
)

const origin = "http://dsh.test"

var (
	bg    = context.Background()
	guest = access.Principal{Kind: "guest", ID: "guest"}
	plan  = timeline.Tree{ID: "plan", Title: "Ship <b>it</b>", Tasks: []timeline.Task{
		{ID: "a", Title: "Design", Weight: 1, Status: timeline.Done},
		{ID: "b", Title: "Build <i>", Weight: 3, Status: timeline.Active},
		{ID: "b1", Parent: "b", Title: "Wire", Weight: 1, Status: timeline.Active},
	}}
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return bg }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type resolver struct{}

func (resolver) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// app is x.timeline.ui over a real session store, shell and router.
type app struct {
	t        *testing.T
	sh       shell.Shell
	routes   *web.Routes
	hub      stream.Hub
	sessions session.Service
	tree     *timeline.Service
	cards    *transcript.Service
	who      access.Principal
}

func mount(t *testing.T) *app {
	t.Helper()
	db := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	t.Cleanup(func() { _ = db.Close(bg) })
	root := testkit.Tree(t)
	t.Cleanup(func() { root.Dispose() })
	reg := views.New()
	a := &app{t: t, sh: shell.New(), hub: stream.New(), who: access.OwnerPrincipal(),
		sessions: session.NewService(root, db, session.Config{Folder: reg}), tree: must(timeline.New(reg, timeline.Config{}, nil))}
	a.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: resolver{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{a.who}, true }})
	must(views.Key.Provide(root, reg))
	must(session.Key.Provide(root, a.sessions))
	must(shell.Key.Provide(root, a.sh))
	must(web.Key.Provide(root, a.routes))
	must(stream.Key.Provide(root, a.hub))
	must(timeline.Key.Provide(root, a.tree))
	q := query.New(db)
	a.cards = transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
	must(transcript.Key.Provide(root, a.cards))
	for _, name := range []string{sessionpanel.RegionSection, shell.RegionMain} {
		if err := a.sh.Declare(root, shell.Region{Name: name, Kind: shell.List}); err != nil {
			t.Fatal(err)
		}
	}
	if err := must(root.Use(timelineui.Component, cordis.None{})).Wait(); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *app) session(id string) session.Handle {
	a.t.Helper()
	h := must(a.sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}}))
	a.t.Cleanup(func() { _ = h.Close(bg) })
	return h
}

// planned is a session with the plan.
func (a *app) planned(id string) session.Handle {
	a.t.Helper()
	h := a.session(id)
	must(a.tree.Write(bg, h, "c1", plan))
	return h
}

func (a *app) send(method, path, kind string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, origin+path, bytes.NewReader(body))
	if method != http.MethodGet {
		req.Header.Set("Content-Type", kind)
		req.Header.Set("Origin", origin)
	}
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: "zone", Value: "Asia/Tokyo"})
	rec := httptest.NewRecorder()
	a.routes.ServeHTTP(rec, req)
	return rec
}

func (a *app) get(path string) *httptest.ResponseRecorder {
	return a.send(http.MethodGet, path, "", nil)
}

func (a *app) edit(id string, form url.Values) *httptest.ResponseRecorder {
	form.Set("_token", peer{a.who}.FormToken())
	return a.send(http.MethodPost, "/x/timeline/"+id+"/edit", "application/x-www-form-urlencoded", []byte(form.Encode()))
}

func (a *app) load(id string, file []byte, asCopy bool) *httptest.ResponseRecorder {
	a.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("_token", peer{a.who}.FormToken())
	_, _ = must(w.CreateFormFile("file", "tree.json")).Write(file)
	if asCopy {
		_ = w.WriteField("copy", "true")
	}
	_ = w.Close()
	return a.send(http.MethodPost, "/x/timeline/"+id+"/import", w.FormDataContentType(), b.Bytes())
}

func (a *app) draw(region, id string) string {
	rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: a.who.Kind, ID: a.who.ID}, FormToken: peer{a.who}.FormToken()}
	return a.sh.RenderRegion(bg, rq, region, shell.Scope{Session: id}, ui.SafeHTML{}).String()
}

func (a *app) view(h session.Session) timeline.View {
	a.t.Helper()
	v, _, err := a.tree.View(bg, h)
	if err != nil {
		a.t.Fatal(err)
	}
	return v
}

func want(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("answered %d, want %d: %s", rec.Code, status, rec.Body)
	}
}

func has(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("no %q in:\n%s", w, body)
		}
	}
}

func hasNot(t *testing.T, body string, bad ...string) {
	t.Helper()
	for _, w := range bad {
		if strings.Contains(body, w) {
			t.Errorf("%q in:\n%s", w, body)
		}
	}
}

// Each write of the tree is its own card with the progress it recorded: a later
// write, removing the tree and reopening the page change no earlier card.
func TestACardKeepsTheProgressOfItsWrite(t *testing.T) {
	a := mount(t)
	h := a.planned("s1")
	cards := func(lang string) []string {
		t.Helper()
		page := must(a.cards.Page(bg, ui.Req{Lang: lang}, "s1")).Main.String()
		return strings.Split(page, `<section class="tl-card">`)[1:]
	}
	first := cards("en")
	if len(first) != 1 {
		t.Fatalf("%d cards after one write", len(first))
	}
	has(t, first[0], `Ship &lt;b&gt;it&lt;/b&gt;`, `value="25"`, "Tasks: 1 of 3 done", "Wire")
	hasNot(t, first[0], "<b>it", "<form", "<button")

	done := timeline.Tree{ID: plan.ID, Title: plan.Title, Tasks: append([]timeline.Task(nil), plan.Tasks...)}
	for i := range done.Tasks {
		done.Tasks[i].Status = timeline.Done
	}
	must(a.tree.Write(bg, h, "c2", done))
	must(h.Append(bg, must(timeline.RemoveType.Draft(timeline.TreeRef{Tree: plan.ID}))))
	if n := len(a.view(h).Trees); n != 0 {
		t.Fatalf("%d trees after the removal", n)
	}
	both := cards("en")
	if len(both) != 2 {
		t.Fatalf("%d cards after two writes", len(both))
	}
	has(t, both[0], `value="25"`, "Tasks: 1 of 3 done", "Wire")
	has(t, both[1], `value="100"`, "Tasks: 3 of 3 done")
	hasNot(t, both[1], "tl-active")
	has(t, cards("zh")[0], "已完成 1 / 3")
}

func TestDrawnTree(t *testing.T) {
	a := mount(t)
	a.planned("s1")
	a.session("s2")
	strip, panel, route := a.draw(shell.RegionMain, "s1"), a.draw(sessionpanel.RegionSection, "s1"), a.get("/x/timeline/s1")
	want(t, route, http.StatusOK)
	for _, body := range []string{strip, panel, route.Body.String()} {
		has(t, body, "Ship &lt;b&gt;it&lt;/b&gt;", "25%")
		hasNot(t, body, "<b>it")
	}
	has(t, strip, "Wire")
	has(t, panel, "Build &lt;i&gt;", `<ul class="tl-tasks"><li class="tl-task" data-task="b1"`, "/x/timeline/s1/export?tree=plan", `action="/x/timeline/s1/import"`, "not a stop")
	// A session with no tree has no strip, and its section still takes a file.
	strip, panel = a.draw(shell.RegionMain, "s2"), a.draw(sessionpanel.RegionSection, "s2")
	has(t, strip, `id="timeline-strip"`, "hidden></section>")
	hasNot(t, strip, "<p>")
	has(t, panel, `id="sp-timeline"`, `action="/x/timeline/s2/import"`, `type="file"`)
	hasNot(t, panel, "hidden>", "tl-tree", "not a stop")
}

func TestEdit(t *testing.T) {
	a := mount(t)
	h := a.planned("s1")
	want(t, a.edit("s1", url.Values{"kind": {"priority"}, "tree": {"plan"}, "task": {"b"}, "priority": {"top"}}), http.StatusNoContent)
	want(t, a.edit("s1", url.Values{"kind": {"pause"}, "tree": {"plan"}, "task": {"b"}}), http.StatusNoContent)
	rec := a.edit("s1", url.Values{"kind": {"discuss"}, "tree": {"plan"}, "task": {"b"}, "text": {"why <u>?"}})
	want(t, rec, http.StatusOK)
	hasNot(t, rec.Body.String(), "why", "hx-preserve")
	v := a.view(h)
	if got := v.Trees[0].Tasks[1].Priority; got != timeline.Top {
		t.Errorf("the priority is %q", got)
	}
	if len(v.Discussions) != 2 || v.Discussions[1].Text != "why <u>?" {
		t.Errorf("the discussions are %+v", v.Discussions)
	}
	has(t, a.draw(sessionpanel.RegionSection, "s1"), "why &lt;u&gt;?", `data-priority="top"`, `data-kind="pause"`)

	want(t, a.edit("s1", url.Values{"kind": {"priority"}, "tree": {"plan"}, "task": {"none"}, "priority": {"top"}}), http.StatusNotFound)
	want(t, a.edit("s1", url.Values{"kind": {"stop"}, "tree": {"plan"}, "task": {"b"}}), http.StatusBadRequest)
	if got := a.view(h); !reflect.DeepEqual(got, v) {
		t.Errorf("a refused edit changed the log: %+v", got)
	}

	_ = h.Close(bg)
	rec = a.edit("s1", url.Values{"kind": {"pause"}, "tree": {"plan"}, "task": {"b"}})
	want(t, rec, http.StatusConflict)
	want(t, a.load("s1", []byte("{}"), false), http.StatusConflict)
	want(t, a.get("/x/timeline/s1"), http.StatusOK) // a stored session is still read
}

func TestGuest(t *testing.T) {
	a := mount(t)
	h := a.planned("s1")
	before := a.view(h)
	a.who = guest
	for _, path := range []string{"", "/reports", "/export?tree=plan"} {
		want(t, a.get("/x/timeline/s1"+path), http.StatusForbidden)
	}
	want(t, a.edit("s1", url.Values{"kind": {"pause"}, "tree": {"plan"}, "task": {"b"}}), http.StatusForbidden)
	want(t, a.load("s1", []byte("{}"), false), http.StatusForbidden)
	for _, region := range []string{shell.RegionMain, sessionpanel.RegionSection} {
		hasNot(t, a.draw(region, "s1"), "timeline", "Ship")
	}
	if got := a.view(h); !reflect.DeepEqual(got, before) {
		t.Errorf("a guest changed the log: %+v", got)
	}
}

func TestExportImport(t *testing.T) {
	a := mount(t)
	from, to := a.planned("s1"), a.session("s2")
	has(t, a.draw(sessionpanel.RegionSection, "s2"), `action="/x/timeline/s2/import"`)
	rec := a.get("/x/timeline/s1/export?tree=plan")
	want(t, rec, http.StatusOK)
	has(t, rec.Header().Get("Content-Disposition"), "attachment", "timeline-plan.json")
	if !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("the export is not JSON: %s", rec.Body)
	}
	want(t, a.load("s2", rec.Body.Bytes(), false), http.StatusNoContent)
	if got, was := a.view(to).Trees[0].Tree, a.view(from).Trees[0].Tree; !reflect.DeepEqual(got, was) {
		t.Errorf("imported %+v, want %+v", got, was)
	}
	want(t, a.load("s2", rec.Body.Bytes(), true), http.StatusNoContent)
	if n := len(a.view(to).Trees); n != 2 {
		t.Errorf("%d trees after a copy, want 2", n)
	}
	want(t, a.load("s2", []byte(`{"format":"other"}`), false), http.StatusBadRequest)
	want(t, a.load("s2", bytes.Repeat([]byte(" "), 9<<20), false), http.StatusRequestEntityTooLarge)
	want(t, a.get("/x/timeline/s1/export?tree=none"), http.StatusNotFound)
}

func TestReportsByDay(t *testing.T) {
	a := mount(t)
	h := a.planned("s1")
	add := func(end time.Time, body string) {
		t.Helper()
		d, err := timeline.ReportType.Draft(timeline.Report{RequestSeq: 1, Level: 1, Start: end.Add(-30 * time.Minute).UnixMilli(), End: end.UnixMilli(), Body: body})
		if err == nil {
			_, err = h.Append(bg, d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// 16:00 UTC is already the next day in the viewer's Tokyo.
	add(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC), "first <s>day")
	add(time.Date(2026, 3, 1, 16, 0, 0, 0, time.UTC), "second day")
	add(time.Date(2026, 3, 1, 17, 0, 0, 0, time.UTC), "second day later")

	rec := a.get("/x/timeline/s1/reports")
	want(t, rec, http.StatusOK)
	body := rec.Body.String()
	has(t, body, `datetime="2026-03-02"`, "2026-03-02 01:00", `rel="prev" href="/x/timeline/s1/reports?day=2026-03-01"`)
	hasNot(t, body, "first", `rel="next"`)
	if strings.Index(body, "second day later") > strings.Index(body, "second day<") {
		t.Errorf("the older report is first:\n%s", body)
	}
	body = a.get("/x/timeline/s1/reports?day=2026-03-01").Body.String()
	has(t, body, "first &lt;s&gt;day", `rel="next" href="/x/timeline/s1/reports?day=2026-03-02"`)
	hasNot(t, body, "second day", `rel="prev"`)
	want(t, a.get("/x/timeline/s1/reports?day=yesterday"), http.StatusBadRequest)
}

type journal struct{ ch chan event.Record }

func (j journal) Events() <-chan event.Record { return j.ch }
func (journal) Err() error                    { return nil }
func (journal) Close()                        {}

type wire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}
func (*wire) Flush() error { return nil }

func (w *wire) take() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.buf.String()
	w.buf.Reset()
	return s
}

// TestOpenPageFollows: an open page is sent the strip and the section again after
// a committed timeline event.
func TestOpenPageFollows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := mount(t)
		h := a.session("s1")
		w := &wire{}
		c, err := a.hub.Connect(bg, stream.Request{Tab: a.hub.NewTab(a.who).ID(), Kind: stream.KindSession, Session: "s1",
			Journal: journal{make(chan event.Record)}, Principal: a.who, Writer: w,
			Env: ui.Req{Lang: "en", Principal: ui.Principal{Kind: a.who.Kind, ID: a.who.ID}, FormToken: "form-"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		synctest.Wait()
		hasNot(t, w.take(), "tl-tree")
		must(a.tree.Write(bg, h, "c1", plan))
		synctest.Wait()
		has(t, w.take(), `id="timeline-strip"`, `id="sp-timeline"`, `hx-swap-oob="true"`, "25%")
	})
}
