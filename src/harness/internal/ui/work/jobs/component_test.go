package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/jobs"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type sessions struct{}

func (sessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" && v != "s2" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// registry holds views and kills them as the local registry does: a session
// caller reaches its own jobs only.
type registry struct {
	jobreg.Registry
	mu     sync.Mutex
	views  []jobreg.View
	killed []string
	// out is each job's output; bytes below base[id] left the ring.
	out    map[jobreg.ID]string
	base   map[jobreg.ID]int64
	notify func(jobreg.Event)
}

func (r *registry) find(id jobreg.ID, c jobreg.Caller) (jobreg.View, error) {
	for _, v := range r.views {
		if v.ID != id {
			continue
		}
		if !c.Principal && v.Owner.Session != c.Session {
			return jobreg.View{}, jobreg.ErrForeign
		}
		v.Written = int64(len(r.out[id]))
		return v, nil
	}
	return jobreg.View{}, jobreg.ErrNotFound
}

func (r *registry) Get(id jobreg.ID, c jobreg.Caller) (jobreg.View, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.find(id, c)
}

func (r *registry) ReadAt(id jobreg.ID, from int64, c jobreg.Caller) (jobreg.OutputRead, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, err := r.find(id, c)
	if err != nil {
		return jobreg.OutputRead{}, err
	}
	lossy := from < r.base[id]
	from = max(from, r.base[id])
	return jobreg.OutputRead{From: from, To: v.Written, Text: []byte(r.out[id][from:]), Lossy: lossy, Status: v.Status}, nil
}

func (r *registry) Subscribe(_ *cordis.Context, _ jobreg.Filter, fn func(jobreg.Event)) (*cordis.EffectHandle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notify = fn
	return nil, nil
}

// start adds a running job of session sid and raises its started event.
func (r *registry) start(id jobreg.ID, sid session.ID, label string) {
	r.mu.Lock()
	v := jobreg.View{ID: id, Kind: "shell", Label: label, Owner: agent.Ref{Session: sid}, Status: jobreg.StatusRunning, Started: time.Unix(20, 0)}
	r.views = append(r.views, v)
	fn := r.notify
	r.mu.Unlock()
	if fn != nil {
		fn(jobreg.Event{Kind: jobreg.EventStarted, View: v})
	}
}

func (r *registry) List(c jobreg.Caller) []jobreg.View {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []jobreg.View
	for _, v := range r.views {
		if c.Principal || v.Owner.Session == c.Session {
			out = append(out, v)
		}
	}
	return out
}

func (r *registry) Kill(id jobreg.ID, c jobreg.Caller, reason string) (jobreg.KillResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, v := range r.views {
		if v.ID != id {
			continue
		}
		if !c.Principal && v.Owner.Session != c.Session {
			return jobreg.KillResult{}, jobreg.ErrForeign
		}
		r.killed = append(r.killed, string(id)+":"+reason)
		v.Status = jobreg.StatusKilled
		v.Settled = &jobreg.Settlement{Status: jobreg.StatusKilled, Cause: jobreg.CauseKilled, Reason: reason, At: time.Unix(100, 0)}
		r.views[i] = v
		if r.notify != nil {
			go r.notify(jobreg.Event{Kind: jobreg.EventSettled, View: v})
		}
		return jobreg.KillResult{View: v}, nil
	}
	return jobreg.KillResult{}, jobreg.ErrNotFound
}

const origin = "http://dsh.test"

// app is ui.jobs mounted on a shell, host.web and host.stream over reg; who is
// the peer each request comes from.
type app struct {
	sh     shell.Shell
	routes *web.Routes
	hub    stream.Hub
	who    access.Principal
	// declare declares the session panel's regions, as ui.sessionpanel does.
	declare func() error
}

func mount(t *testing.T, reg *registry) *app {
	t.Helper()
	return mountWith(t, reg, true)
}

// mountWith is mount; without panel the session panel's regions are not
// declared before ui.jobs mounts, and the returned app's declare declares them.
func mountWith(t *testing.T, reg *registry, panel bool) *app {
	t.Helper()
	root, sh, hub := testkit.Tree(t), shell.New(), stream.New()
	a := &app{sh: sh, hub: hub, who: access.OwnerPrincipal()}
	a.declare = func() error {
		return errors.Join(sh.Declare(root, shell.Region{Name: sessionpanel.RegionSection, Kind: shell.List}),
			sh.Declare(root, shell.Region{Name: sessionpanel.RegionIndicator, Kind: shell.List}))
	}
	a.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{a.who}, true }})
	for _, err := range []error{
		func() error { _, err := shell.Key.Provide(root, sh); return err }(),
		func() error { _, err := web.Key.Provide(root, a.routes); return err }(),
		func() error { _, err := stream.Key.Provide(root, hub); return err }(),
		func() error { _, err := jobreg.Key.Provide(root, jobreg.Registry(reg)); return err }(),
		func() error {
			if panel {
				return a.declare()
			}
			return nil
		}(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(jobs.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func env(p access.Principal) ui.Req {
	return ui.Req{Lang: "en", Principal: ui.Principal{Kind: p.Kind, ID: p.ID}, FormToken: peer{p}.FormToken()}
}

func (a *app) draw(p access.Principal, region string) string {
	return a.sh.RenderRegion(context.Background(), env(p), region, shell.Scope{Session: "s1"}, ui.SafeHTML{}).String()
}

func (a *app) post(sid, id string, htmx bool) *httptest.ResponseRecorder {
	form := url.Values{"_token": {peer{a.who}.FormToken()}}
	req := httptest.NewRequest(http.MethodPost, origin+"/sessions/"+sid+"/jobs/"+id+"/stop", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/sessions/"+sid)
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	a.routes.ServeHTTP(rec, req)
	return rec
}

func (a *app) get(path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, origin+path, nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	a.routes.ServeHTTP(rec, req)
	return rec
}

// TestSectionWaitsForThePanel mounts ui.jobs before the session panel has
// declared its regions, as in the web profile, where ui.sessionpanel waits on
// ui.prefs: ui.jobs still loads, and once the regions are declared its section
// and running count are drawn (DH-D-UIWORK-7).
func TestSectionWaitsForThePanel(t *testing.T) {
	reg := &registry{views: []jobreg.View{
		{ID: "j1", Kind: "shell", Label: "npm test", Owner: agent.Ref{Session: "s1"}, Status: jobreg.StatusRunning, Started: time.Unix(10, 0)},
	}}
	a := mountWith(t, reg, false)
	owner := access.OwnerPrincipal()
	if err := a.declare(); err != nil {
		t.Fatal(err)
	}
	// The section is placed once the component sees the regions declared; each
	// placement moves the shell's epoch, so the test waits on that, not the clock.
	deadline := time.After(5 * time.Second)
	for {
		changed := a.sh.Changed()
		body, ind := a.draw(owner, sessionpanel.RegionSection), a.draw(owner, sessionpanel.RegionIndicator)
		if strings.Contains(body, `data-job="j1" data-status="running"`) && strings.Contains(ind, `id="wj-count"`) {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("the panel's regions are declared, but the section is not drawn:\n%s\nindicator:\n%s", body, ind)
		}
	}
}

// TestJobsSectionStopsAJob mounts ui.jobs with a registry holding a running
// job of s1 and one of s2: the owner's panel for s1 draws its job with Stop
// and the running count; Stop kills it with the user's reason and goes back,
// after which it is drawn cancelled under Finished with no Stop and a hidden
// count. Another session's job is not found, and a non-owner sees nothing and
// cannot stop (DH-D-UIWORK-7, TC-33 gate half).
func TestJobsSectionStopsAJob(t *testing.T) {
	reg := &registry{views: []jobreg.View{
		{ID: "j1", Kind: "shell", Label: "npm test", Owner: agent.Ref{Session: "s1"}, Status: jobreg.StatusRunning, Started: time.Unix(10, 0), Progress: "3/9"},
		{ID: "j2", Kind: "shell", Label: "other", Owner: agent.Ref{Session: "s2"}, Status: jobreg.StatusRunning, Started: time.Unix(11, 0)},
	}}
	a := mount(t, reg)
	owner := access.OwnerPrincipal()
	body := a.draw(owner, sessionpanel.RegionSection)
	for _, want := range []string{`id="sp-jobs"`, `data-job="j1" data-status="running"`, "npm test", "3/9",
		`action="/sessions/s1/jobs/j1/stop"`, `hx-post="/sessions/s1/jobs/j1/stop" hx-swap="none"`, `data-route="work.job.stop"`,
		`value="form-` + owner.ID + `"`, `id="job-j1-stop"`, `hx-get="/sessions/s1/jobs/j1/output"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the section lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "j2") {
		t.Errorf("s1's section draws s2's job:\n%s", body)
	}
	if ind := a.draw(owner, sessionpanel.RegionIndicator); !strings.Contains(ind, `id="wj-count" data-mark="jobs"`) || !strings.Contains(ind, ">1<") {
		t.Errorf("the indicator does not count one running job: %q", ind)
	}
	other := access.Principal{Kind: "peer", ID: "p2"}
	if s := a.draw(other, sessionpanel.RegionSection) + a.draw(other, sessionpanel.RegionIndicator); s != "" {
		t.Errorf("a non-owner sees the jobs: %q", s)
	}

	if rec := a.post("s1", "j2", false); rec.Code != http.StatusNotFound {
		t.Errorf("stopping another session's job answered %d", rec.Code)
	}
	if rec := a.post("s1", "nope", false); rec.Code != http.StatusNotFound {
		t.Errorf("stopping an unknown job answered %d", rec.Code)
	}
	a.who = other
	if rec := a.post("s1", "j1", false); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("a non-owner's stop answered %d", rec.Code)
	}
	a.who = owner
	if len(reg.killed) != 0 {
		t.Fatalf("refused stops killed %v", reg.killed)
	}
	rec := a.post("s1", "j1", false)
	if rec.Code >= 400 || rec.Header().Get("Location") != "/sessions/s1" {
		t.Fatalf("stop answered %d to %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if len(reg.killed) != 1 || reg.killed[0] != "j1:"+jobs.UserReason {
		t.Fatalf("killed %v", reg.killed)
	}
	body = a.draw(owner, sessionpanel.RegionSection)
	if !strings.Contains(body, `class="wj-finished"`) || !strings.Contains(body, `data-job="j1" data-status="killed"`) ||
		!strings.Contains(body, "Cancelled") || strings.Contains(body, "/stop") {
		t.Errorf("the stopped job is not drawn cancelled under Finished:\n%s", body)
	}
	if ind := a.draw(owner, sessionpanel.RegionIndicator); !strings.Contains(ind, `id="wj-count"`) || !strings.Contains(ind, " hidden>") {
		t.Errorf("no job runs but the indicator is not a hidden placeholder: %q", ind)
	}
}

type journal struct{ ch chan event.Record }

func (j journal) Events() <-chan event.Record { return j.ch }
func (j journal) Err() error                  { return nil }
func (j journal) Close()                      {}

type wire struct {
	mu  sync.Mutex
	buf strings.Builder
	// wrote is closed by the next Write, so a reader waits on a write, not the clock.
	wrote chan struct{}
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wrote != nil {
		close(w.wrote)
		w.wrote = nil
	}
	return w.buf.Write(p)
}

func (w *wire) Flush() error { return nil }

func (w *wire) raw() string {
	s, _ := w.next()
	return s
}

// next is what the stream wrote so far and a channel closed by its next write.
func (w *wire) next() (string, <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wrote == nil {
		w.wrote = make(chan struct{})
	}
	return strings.ReplaceAll(w.buf.String(), "\ndata: ", "\n"), w.wrote
}

func eventually(t *testing.T, what string, w *wire, cond func(string) bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		raw, wrote := w.next()
		if cond(raw) {
			return
		}
		select {
		case <-wrote:
		case <-deadline:
			t.Fatalf("timed out waiting for %s; the stream wrote:\n%s", what, w.raw())
		}
	}
}

// TestOpenPanelFollowsTheJobs: an open s1 page whose panel drew no job (a
// hidden placeholder) gets the section and the running count drawn out of
// band when a job of s1 starts, and again, cancelled, after Stop from the
// panel, which answers no content instead of navigating. Another session's
// job draws nothing on it; nothing is drawn again by the test itself.
func TestOpenPanelFollowsTheJobs(t *testing.T) {
	old := jobs.Poll
	jobs.Poll = time.Hour // only registry events wake the page
	t.Cleanup(func() { jobs.Poll = old })
	reg := &registry{}
	a := mount(t, reg)
	owner := access.OwnerPrincipal()
	if body := a.draw(owner, sessionpanel.RegionSection); !strings.Contains(body, `id="sp-jobs" hidden`) {
		t.Fatalf("with no job the section is not a hidden placeholder: %q", body)
	}
	w := &wire{}
	c, err := a.hub.Connect(context.Background(), stream.Request{Tab: a.hub.NewTab(owner).ID(), Kind: stream.KindSession,
		Session: "s1", Journal: journal{make(chan event.Record)}, Principal: owner, Env: env(owner), Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	eventually(t, "the stream to open", w, func(string) bool {
		reg.mu.Lock()
		defer reg.mu.Unlock()
		return reg.notify != nil
	})
	reg.start("j9", "s2", "elsewhere")
	reg.start("j7", "s1", "go test ./...")
	eventually(t, "the started job", w, func(raw string) bool {
		return strings.Contains(raw, `id="sp-jobs" aria-label="Background jobs" hx-swap-oob="true"`) &&
			strings.Contains(raw, `data-job="j7" data-status="running"`) && strings.Contains(raw, `id="job-j7-stop"`) &&
			strings.Contains(raw, `id="wj-count" data-mark="jobs" hx-swap-oob="true" title="1 job(s) running">1<`)
	})
	if strings.Contains(w.raw(), "j9") {
		t.Errorf("s2's job reached s1's page:\n%s", w.raw())
	}
	if rec := a.post("s1", "j7", true); rec.Code != http.StatusNoContent {
		t.Fatalf("stop from the panel answered %d: %s", rec.Code, rec.Body)
	}
	eventually(t, "the stopped job", w, func(raw string) bool {
		return strings.Contains(raw, `data-job="j7" data-status="killed"`) &&
			strings.Contains(raw, `id="wj-count" data-mark="jobs" hx-swap-oob="true" hidden>`)
	})
}

// TestStreamOpensOnTheCurrentJobs: a job that starts after the page drew an
// empty panel but before its stream opened (its event woke nobody) is drawn
// as soon as the stream opens, with no later event or poll to reveal it.
func TestStreamOpensOnTheCurrentJobs(t *testing.T) {
	old := jobs.Poll
	jobs.Poll = time.Hour
	t.Cleanup(func() { jobs.Poll = old })
	reg := &registry{}
	a := mount(t, reg)
	owner := access.OwnerPrincipal()
	if body := a.draw(owner, sessionpanel.RegionSection); !strings.Contains(body, `id="sp-jobs" hidden`) {
		t.Fatalf("with no job the section is not a hidden placeholder: %q", body)
	}
	reg.start("j3", "s1", "make")
	w := &wire{}
	c, err := a.hub.Connect(context.Background(), stream.Request{Tab: a.hub.NewTab(owner).ID(), Kind: stream.KindSession,
		Session: "s1", Journal: journal{make(chan event.Record)}, Principal: owner, Env: env(owner), Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	eventually(t, "the job that started before the stream", w, func(raw string) bool {
		return strings.Contains(raw, `data-job="j3" data-status="running"`) &&
			strings.Contains(raw, `id="wj-count" data-mark="jobs" hx-swap-oob="true" title="1 job(s) running">1<`)
	})
}

// TestJobOutputPages: an expanded row reads the job's output tail; earlier
// pages are linked by offset; an offset below the retained ring carries the
// lossy notice and no earlier link; another session's job is not found, a bad
// offset is refused and a non-owner cannot read (DH-D-UIWORK-7).
func TestJobOutputPages(t *testing.T) {
	old := jobs.PageBytes
	jobs.PageBytes = 8
	t.Cleanup(func() { jobs.PageBytes = old })
	reg := &registry{
		views: []jobreg.View{
			{ID: "j1", Kind: "shell", Owner: agent.Ref{Session: "s1"}, Status: jobreg.StatusRunning, Started: time.Unix(10, 0)},
			{ID: "j2", Kind: "shell", Owner: agent.Ref{Session: "s2"}, Status: jobreg.StatusRunning, Started: time.Unix(11, 0)},
		},
		out:  map[jobreg.ID]string{"j1": "0123456789abcdefghij<b>", "j2": "secret"},
		base: map[jobreg.ID]int64{"j1": 4},
	}
	a := mount(t, reg)
	page := func(path string, want ...string) string {
		t.Helper()
		rec := a.get(path)
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s answered %d: %s", path, rec.Code, body)
		}
		for _, s := range want {
			if !strings.Contains(body, s) {
				t.Errorf("%s lacks %q:\n%s", path, s, body)
			}
		}
		return body
	}
	tail := page("/sessions/s1/jobs/j1/output", `data-from="15" data-to="23" data-written="23"`, "hij&lt;b&gt;",
		`hx-get="/sessions/s1/jobs/j1/output?from=7"`)
	if strings.Contains(tail, "wj-later") || strings.Contains(tail, "wj-lossy") {
		t.Errorf("the tail links later output or is lossy:\n%s", tail)
	}
	page("/sessions/s1/jobs/j1/output?from=7", `data-from="7" data-to="15"`, "789abcde",
		`hx-get="/sessions/s1/jobs/j1/output?from=0"`, `hx-get="/sessions/s1/jobs/j1/output?from=15"`)
	lossy := page("/sessions/s1/jobs/j1/output?from=0", `data-from="4" data-to="12"`, "456789ab",
		`class="wj-lossy" role="note">Earlier output was dropped from the buffer; showing from byte 4.`)
	if strings.Contains(lossy, "wj-earlier") {
		t.Errorf("a lossy page links earlier output:\n%s", lossy)
	}
	if rec := a.get("/sessions/s1/jobs/j2/output"); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("another session's output answered %d: %s", rec.Code, rec.Body)
	}
	if rec := a.get("/sessions/s1/jobs/j1/output?from=-1"); rec.Code != http.StatusBadRequest {
		t.Errorf("a negative offset answered %d", rec.Code)
	}
	a.who = access.Principal{Kind: "peer", ID: "p2"}
	if rec := a.get("/sessions/s1/jobs/j1/output"); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("a non-owner's read answered %d", rec.Code)
	}
}

// TestOpenOutputFollowsTheJob is an open row's tail: it asks again while it
// is shown, gets the same poll back while nothing was written, then the bytes
// written after the first fetch, the new tail once they outgrow a page, and a
// last page with no poll when the job ends.
func TestOpenOutputFollowsTheJob(t *testing.T) {
	old := jobs.PageBytes
	jobs.PageBytes = 8
	t.Cleanup(func() { jobs.PageBytes = old })
	reg := &registry{
		views: []jobreg.View{{ID: "j1", Kind: "shell", Owner: agent.Ref{Session: "s1"}, Status: jobreg.StatusRunning, Started: time.Unix(10, 0)}},
		out:   map[jobreg.ID]string{"j1": "hello"},
	}
	a := mount(t, reg)
	poll := regexp.MustCompile(`hx-get="([^"]+)" hx-trigger="intersect delay:2s" hx-target="this" hx-swap="outerHTML"`)
	follow := func(body string) string {
		t.Helper()
		m := poll.FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("the tail of a running job does not follow it while open:\n%s", body)
		}
		return html.UnescapeString(m[1])
	}
	write := func(s string, st jobreg.Status) {
		reg.mu.Lock()
		defer reg.mu.Unlock()
		reg.out["j1"] += s
		reg.views[0].Status = st
	}
	next := follow(a.get("/sessions/s1/jobs/j1/output").Body.String())
	if next != "/sessions/s1/jobs/j1/output?from=0&seen=5" {
		t.Fatalf("follow path %q", next)
	}
	if rec := a.get(next); rec.Code != http.StatusOK || follow(rec.Body.String()) != next {
		t.Fatalf("a poll with nothing new does not arm the same poll: %d %s", rec.Code, rec.Body)
	}
	write("!!", jobreg.StatusRunning)
	rec := a.get(next)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "hello!!") {
		t.Fatalf("bytes written after the fetch: %d\n%s", rec.Code, body)
	}
	next = follow(rec.Body.String())
	write(" world", jobreg.StatusRunning)
	rec = a.get(next)
	if body := rec.Body.String(); !strings.Contains(body, `data-from="5" data-to="13"`) || !strings.Contains(body, "!! world") {
		t.Fatalf("output past a page does not jump to the tail:\n%s", body)
	}
	next = follow(rec.Body.String())
	write(".", jobreg.StatusCompleted)
	rec = a.get(next)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "world.") || strings.Contains(body, "hx-trigger") {
		t.Fatalf("the ended job's last page: %d\n%s", rec.Code, body)
	}
}
