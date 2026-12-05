package schedules_test

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/schedules"
)

const origin = "http://dsh.test"

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type rig struct {
	routes *web.Routes
	svc    *schedule.Service
	who    access.Principal
	now    time.Time
}

// newRig mounts the routes over a schedule service on a real home database.
func newRig(t *testing.T) *rig {
	t.Helper()
	h, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	st, err := schedule.Open(context.Background(), h, schedule.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{svc: schedule.NewService(st, nil), who: access.OwnerPrincipal()}
	r.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{r.who}, true }})
	c := cordis.New()
	c.Loggers().ClearExporters()
	t.Cleanup(c.Dispose)
	d := schedules.Deps{Service: func() (*schedule.Service, bool) { return r.svc, r.svc != nil }, Log: t.Logf,
		Now: func() time.Time {
			if r.now.IsZero() {
				return time.Now()
			}
			return r.now
		}}
	if _, err := r.routes.Handle(c.Root(), schedules.Routes(d)...); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) send(method, path string, form url.Values) *httptest.ResponseRecorder {
	form.Set("_token", peer{r.who}.FormToken())
	req := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, req)
	return rec
}

func (r *rig) get(path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, origin+path, nil))
	return rec
}

func (r *rig) only(t *testing.T) schedule.Schedule {
	t.Helper()
	ss, err := r.svc.Store().List(t.Context(), schedule.Caller{}, schedule.Query{})
	if err != nil || len(ss) != 1 {
		t.Fatalf("schedules: %v, %v; want one", ss, err)
	}
	s, err := r.svc.Store().Get(t.Context(), schedule.Caller{}, ss[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func daily(title string) url.Values {
	return url.Values{"title": {title}, "prompt": {"summarise the inbox"}, "kind": {"daily"}, "clock": {"09:30"},
		"zone": {"Europe/Berlin"}, "target": {"new_once"}}
}

// TestScheduleCreateEditPauseResumeDelete drives the schedules through the
// owner's routes: an invalid rule refused beside its field with nothing
// stored, a create, the page listing it, an edit, pause and resume each
// compare-and-set, a stale save answered 409 with the typed values kept and
// the form moved to the current revision, delete, and a guest refused
// (DH-D-UIWORK-9, DH-T-UIWORK-20).
func TestScheduleCreateEditPauseResumeDelete(t *testing.T) {
	r := newRig(t)

	bad := daily("standup")
	bad.Set("kind", "cron")
	bad.Set("expr", "61 * * * *")
	rec := r.send(http.MethodPost, "/schedules", bad)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `id="schedule-form" hx-swap-oob="true"`) ||
		!regexp.MustCompile(`</fieldset>|ws-field-error`).MatchString(rec.Body.String()) || !strings.Contains(rec.Body.String(), `value="61 * * * *"`) {
		t.Fatalf("an invalid cron expression: %d\n%s", rec.Code, rec.Body)
	}
	if !regexp.MustCompile(`(?s)class="ws-timing".*ws-field-error.*</fieldset>`).MatchString(rec.Body.String()) {
		t.Errorf("the timing error is not beside the timing fields:\n%s", rec.Body)
	}
	if ss, _ := r.svc.Store().List(t.Context(), schedule.Caller{}, schedule.Query{}); len(ss) != 0 {
		t.Fatalf("a refused create stored %v", ss)
	}

	if rec := r.send(http.MethodPost, "/schedules", daily("standup")); rec.Code != http.StatusNoContent || rec.Header().Get("HX-Redirect") != "/schedules" {
		t.Fatalf("create: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	s := r.only(t)
	if s.Author != schedule.AuthorHuman || s.Timing.Clock != "09:30" || s.Target.Kind != schedule.TargetNewOnce || s.NextAt.IsZero() {
		t.Fatalf("stored %+v", s)
	}
	page := r.get("/schedules").Body.String()
	for _, want := range []string{`data-schedule="` + string(s.ID) + `" data-status="active"`, ">standup</a>", `id="schedule-` + string(s.ID) + `-pause"`, "Next run: "} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q:\n%s", want, page)
		}
	}
	if got := r.get("/schedules?status=paused").Body.String(); strings.Contains(got, `data-schedule="`) {
		t.Errorf("the paused filter lists an active row:\n%s", got)
	}
	if got := r.get("/schedules/" + string(s.ID)).Body.String(); !strings.Contains(got, `value="09:30"`) || !strings.Contains(got, "summarise the inbox") {
		t.Errorf("the editor is not filled:\n%s", got)
	}

	rev := func(v int64) string { return strconv.FormatInt(v, 10) }
	edit := daily("standup at ten")
	edit.Del("target")
	edit.Set("clock", "10:00")
	edit.Set("revision", rev(s.Revision))
	if rec := r.send(http.MethodPut, "/schedules/"+string(s.ID), edit); rec.Code != http.StatusNoContent {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	if s2 := r.only(t); s2.Title != "standup at ten" || s2.Timing.Clock != "10:00" || s2.Revision == s.Revision {
		t.Fatalf("after update %+v", s2)
	}

	// The first browser saves from the revision it drew, now stale.
	stale := daily("from the first tab")
	stale.Del("target")
	stale.Set("revision", rev(s.Revision))
	rec = r.send(http.MethodPut, "/schedules/"+string(s.ID), stale)
	cur := r.only(t)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `value="from the first tab"`) ||
		!strings.Contains(rec.Body.String(), `name="revision" value="`+rev(cur.Revision)+`"`) || !strings.Contains(rec.Body.String(), "changed elsewhere") {
		t.Fatalf("a stale save: %d\n%s", rec.Code, rec.Body)
	}
	if cur.Title != "standup at ten" {
		t.Fatalf("a stale save wrote %q", cur.Title)
	}

	if rec := r.send(http.MethodPost, "/schedules/"+string(s.ID)+"/pause", url.Values{"revision": {rev(s.Revision)}}); rec.Code != http.StatusConflict ||
		!regexp.MustCompile(`id="schedules"[^>]* hx-swap-oob="true"`).MatchString(rec.Body.String()) {
		t.Fatalf("a stale pause: %d %s", rec.Code, rec.Body)
	}
	rec = r.send(http.MethodPost, "/schedules/"+string(s.ID)+"/pause", url.Values{"revision": {rev(cur.Revision)}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-status="paused"`) || !strings.Contains(rec.Body.String(), `-resume"`) {
		t.Fatalf("pause: %d %s", rec.Code, rec.Body)
	}
	if p := r.only(t); p.Status != schedule.StatusPaused || !p.NextAt.IsZero() {
		t.Fatalf("after pause %+v", p)
	}
	rec = r.send(http.MethodPost, "/schedules/"+string(s.ID)+"/resume", url.Values{"revision": {rev(r.only(t).Revision)}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-status="active"`) {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body)
	}

	r.who = access.Principal{Kind: "guest", ID: "g1"}
	if rec := r.send(http.MethodDelete, "/schedules/"+string(s.ID), url.Values{}); rec.Code != http.StatusForbidden {
		t.Fatalf("a guest's delete: %d %s", rec.Code, rec.Body)
	}
	r.who = access.OwnerPrincipal()
	rec = r.send(http.MethodDelete, "/schedules/"+string(s.ID), url.Values{"revision": {rev(r.only(t).Revision)}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Deleted. 0 queued message(s) withdrawn.") || strings.Contains(rec.Body.String(), `data-schedule="`) {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := r.get("/schedules/" + string(s.ID)); rec.Code != http.StatusNotFound {
		t.Fatalf("a deleted schedule's editor: %d", rec.Code)
	}
}

// TestScheduleListUnavailable draws an error panel, never an empty list,
// when the service is not running (§7).
func TestScheduleListUnavailable(t *testing.T) {
	r := newRig(t)
	r.svc = nil
	rec := r.get("/schedules")
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `class="ws-unavailable" role="alert"`) || strings.Contains(body, "No schedules.") {
		t.Fatalf("the page without a service: %d\n%s", rec.Code, body)
	}
}

func (r *rig) create(t *testing.T, title string, tm schedule.Timing) schedule.Schedule {
	t.Helper()
	s, err := r.svc.Store().Create(t.Context(), schedule.Caller{}, schedule.CreateRequest{Title: title, Prompt: "p",
		Timing: tm, Target: schedule.Target{Kind: schedule.TargetNewOnce}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestScheduleChangeNeedsRevision refuses a pause, resume or delete that
// names no revision, or revision 0 (which the store reads as unconditional),
// and leaves the schedule as it was.
func TestScheduleChangeNeedsRevision(t *testing.T) {
	r := newRig(t)
	s := r.create(t, "standup", schedule.Timing{Kind: schedule.KindEvery, Ms: 120_000})
	for _, rev := range []url.Values{{}, {"revision": {"0"}}} {
		for _, c := range []struct{ method, path string }{
			{http.MethodPost, "/schedules/" + string(s.ID) + "/pause"},
			{http.MethodPost, "/schedules/" + string(s.ID) + "/resume"},
			{http.MethodDelete, "/schedules/" + string(s.ID)},
		} {
			if rec := r.send(c.method, c.path, rev); rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s %s with %v: %d %s", c.method, c.path, rev, rec.Code, rec.Body)
			}
		}
	}
	if got := r.only(t); got.Status != schedule.StatusActive || got.Revision != s.Revision {
		t.Fatalf("a change without a revision moved the schedule: %+v", got)
	}
}

// TestIntervalKeepsSecondsOnEdit edits the title of a 90-second interval
// through the form the editor draws, on a store clock that moved on since the
// schedule was made: the interval stays 90 seconds and its anchor and next run
// stay where they were; a changed minutes field sets whole minutes.
func TestIntervalKeepsSecondsOnEdit(t *testing.T) {
	r := newRig(t)
	clock := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	r.svc.Store().Now = func() time.Time { return clock }
	s := r.create(t, "poll", schedule.Timing{Kind: schedule.KindEvery, Ms: 90_000})
	clock = clock.Add(40 * time.Second)
	page := r.get("/schedules/" + string(s.ID)).Body.String()
	if !strings.Contains(page, `name="ms" value="90000"`) || !strings.Contains(page, `name="minutes" min="1" value="1"`) {
		t.Fatalf("the editor does not carry the exact interval:\n%s", page)
	}
	form := url.Values{"title": {"poll faster"}, "prompt": {"p"}, "kind": {"every"}, "minutes": {"1"}, "ms": {"90000"},
		"revision": {strconv.FormatInt(s.Revision, 10)}}
	if rec := r.send(http.MethodPut, "/schedules/"+string(s.ID), form); rec.Code != http.StatusNoContent {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	got := r.only(t)
	if got.Title != "poll faster" || got.Timing.Ms != 90_000 || got.Timing.Anchor != s.Timing.Anchor || !got.NextAt.Equal(s.NextAt) {
		t.Fatalf("a title edit changed the timing: %+v next %v, was %+v next %v", got.Timing, got.NextAt, s.Timing, s.NextAt)
	}
	form.Set("minutes", "2")
	form.Set("revision", strconv.FormatInt(got.Revision, 10))
	if rec := r.send(http.MethodPut, "/schedules/"+string(s.ID), form); rec.Code != http.StatusNoContent {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	if got := r.only(t); got.Timing.Ms != 120_000 || !got.NextAt.Equal(clock.Add(2*time.Minute)) {
		t.Fatalf("minutes 2 stored %d ms, next %v", got.Timing.Ms, got.NextAt)
	}
}

// TestListReadsPastTheFirstWindow lists more schedules than one store window:
// a search finds a match past it, and the unfiltered page continues there.
func TestListReadsPastTheFirstWindow(t *testing.T) {
	r := newRig(t)
	for i := range schedules.PageLimit + 30 {
		r.create(t, "filler "+strconv.Itoa(i), schedule.Timing{Kind: schedule.KindEvery, Ms: 120_000})
	}
	needle := r.create(t, "the needle", schedule.Timing{Kind: schedule.KindEvery, Ms: 120_000})
	if got := r.get("/schedules?q=needle").Body.String(); !strings.Contains(got, `data-schedule="`+string(needle.ID)+`"`) || strings.Contains(got, "No schedules.") {
		t.Fatalf("the search misses a match past the first window:\n%s", got)
	}
	first := r.get("/schedules").Body.String()
	if n := strings.Count(first, `class="ws-row"`); n != schedules.PageLimit || !strings.Contains(first, `id="schedules-more" data-size="sm" href="/schedules?from=100"`) {
		t.Fatalf("the first page: %d rows\n%s", n, first)
	}
	next := r.get("/schedules?from=100").Body.String()
	if n := strings.Count(next, `class="ws-row"`); n != 31 || !strings.Contains(next, string(needle.ID)) || strings.Contains(next, `id="schedules-more"`) {
		t.Fatalf("the next page: %d rows\n%s", n, next)
	}
}

// TestOpenListFollowsChanges is the open page's poll: nothing while the
// store's revision is the one drawn, the list redrawn when another writer
// (here the service, as a firing or another process would) moved it.
func TestOpenListFollowsChanges(t *testing.T) {
	r := newRig(t)
	s := r.create(t, "standup", schedule.Timing{Kind: schedule.KindEvery, Ms: 120_000})
	page := r.get("/schedules").Body.String()
	m := regexp.MustCompile(`data-rev="(\d+)" hx-get="(/schedules/rows[^"]*)" hx-trigger="every 5s"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the list does not poll:\n%s", page)
	}
	poll := strings.ReplaceAll(m[2], "&amp;", "&")
	if rec := r.get(poll); rec.Code != http.StatusNoContent {
		t.Fatalf("an unchanged poll: %d %s", rec.Code, rec.Body)
	}
	if _, _, err := r.svc.Edit(t.Context(), schedule.Caller{}, schedule.EditRequest{ID: s.ID, Action: schedule.ActionPause, ExpectedRevision: s.Revision}); err != nil {
		t.Fatal(err)
	}
	rec := r.get(poll)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `data-status="paused"`) || strings.Contains(body, "Next run: ") ||
		strings.Contains(body, `data-rev="`+m[1]+`"`) {
		t.Fatalf("a poll after a foreign pause: %d\n%s", rec.Code, body)
	}
}

// TestPreviewExplainsTheDraft checks a draft before it is saved, on a fixed
// clock: a cron rule across New York's spring change skips the missing
// 02:30 and shows the next three in the rule's zone; an invalid rule answers
// why; nothing is stored.
func TestPreviewExplainsTheDraft(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC)
	form := url.Values{"title": {"t"}, "prompt": {"p"}, "kind": {"cron"}, "expr": {"30 2 * * *"}, "zone": {"America/New_York"}}
	rec := r.send(http.MethodPost, "/schedules/preview", form)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `id="schedule-preview"`) {
		t.Fatalf("preview: %d %s", rec.Code, body)
	}
	for _, want := range []string{`datetime="2026-03-09T06:30:00Z">2026-03-09 02:30 EDT (-04:00)`, `datetime="2026-03-10T06:30:00Z"`, `datetime="2026-03-11T06:30:00Z"`,
		`data-note="gap">02:30 does not exist on 2026-03-08: that occurrence is skipped.`} {
		if !strings.Contains(body, want) {
			t.Errorf("preview lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "2026-03-08 ") {
		t.Errorf("preview shows the skipped spring-forward day:\n%s", body)
	}
	// A wall time clear of the gap meets no change: no note.
	form.Set("expr", "30 4 * * *")
	if body := r.send(http.MethodPost, "/schedules/preview", form).Body.String(); strings.Contains(body, "data-note") || !strings.Contains(body, "2026-03-08 04:30 EDT (-04:00)") {
		t.Errorf("a rule the change does not touch:\n%s", body)
	}
	// The autumn overlap: 01:30 comes twice and fires once, at the earlier
	// (daylight) pass; the offset change shows in the offsets themselves.
	r.now = time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	form.Set("expr", "30 1 * * *")
	body = r.send(http.MethodPost, "/schedules/preview", form).Body.String()
	for _, want := range []string{`datetime="2026-11-01T05:30:00Z">2026-11-01 01:30 EDT (-04:00)`, `datetime="2026-11-02T06:30:00Z">2026-11-02 01:30 EST (-05:00)`,
		`data-note="overlap">01:30 occurs twice on 2026-11-01: it fires once, at the earlier time.`} {
		if !strings.Contains(body, want) {
			t.Errorf("the overlap's preview lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "2026-11-01T06:30:00Z") {
		t.Errorf("the overlap fires twice:\n%s", body)
	}
	// An elapsed-time rule keeps counting real time across the change.
	every := url.Values{"title": {"t"}, "prompt": {"p"}, "kind": {"every"}, "minutes": {"720"}, "zone": {"America/New_York"}}
	if body := r.send(http.MethodPost, "/schedules/preview", every).Body.String(); !strings.Contains(body, `data-note="elapsed">This rule counts real time; its local time shifts by -1h after 2026-11-01.`) ||
		!strings.Contains(body, "2026-11-01 07:00 EST (-05:00)") {
		t.Errorf("an elapsed-time rule's preview:\n%s", body)
	}
	// An RRULE in a named zone, and a zone whose change is half an hour, are
	// explained the same way, and their occurrences shown in the rule's zone
	// (an RRULE names it only in its DTSTART, not in the zone field).
	r.now = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	rrule := url.Values{"title": {"t"}, "prompt": {"p"}, "kind": {"rrule"}, "expr": {"DTSTART;TZID=America/New_York:20260101T023000\nRRULE:FREQ=DAILY"}}
	if body := r.send(http.MethodPost, "/schedules/preview", rrule).Body.String(); !strings.Contains(body, `data-note="gap">02:30 does not exist on 2026-03-08: that occurrence is skipped.`) ||
		!strings.Contains(body, `datetime="2026-03-02T07:30:00Z">2026-03-02 02:30 EST (-05:00)`) || strings.Contains(body, "UTC (+00:00)") {
		t.Errorf("an RRULE's preview lacks its gap or its zone:\n%s", body)
	}
	r.now = time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	howe := url.Values{"title": {"t"}, "prompt": {"p"}, "kind": {"daily"}, "clock": {"02:15"}, "zone": {"Australia/Lord_Howe"}}
	if body := r.send(http.MethodPost, "/schedules/preview", howe).Body.String(); !strings.Contains(body, `data-note="gap">02:15 does not exist on 2026-10-04: that occurrence is skipped.`) ||
		!strings.Contains(body, `datetime="2026-09-01T15:45:00Z">2026-09-02 02:15 &#43;1030 (&#43;10:30)`) {
		t.Errorf("a half-hour change's preview lacks its gap or its zone:\n%s", body)
	}
	r.now = time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC)
	form.Set("expr", "61 * * * *")
	if body := r.send(http.MethodPost, "/schedules/preview", form).Body.String(); !strings.Contains(body, `class="ws-field-error"`) || strings.Contains(body, "<time") {
		t.Errorf("an invalid rule's preview:\n%s", body)
	}
	if ss, _ := r.svc.Store().List(t.Context(), schedule.Caller{}, schedule.Query{}); len(ss) != 0 {
		t.Fatalf("a preview stored %v", ss)
	}
	if page := r.get("/schedules/new").Body.String(); !strings.Contains(page, `hx-post="/schedules/preview" hx-trigger="change"`) {
		t.Errorf("the editor does not ask for a preview on change:\n%s", page)
	}
}

// TestActionKeepsTheListQuery pauses a row on a searched continuation page:
// the action posts the page's query, and the list it answers is that page,
// not the unfiltered first one.
func TestActionKeepsTheListQuery(t *testing.T) {
	r := newRig(t)
	for i := range schedules.PageLimit + 5 {
		r.create(t, "match "+strconv.Itoa(i), schedule.Timing{Kind: schedule.KindEvery, Ms: 120_000})
	}
	r.create(t, "other", schedule.Timing{Kind: schedule.KindEvery, Ms: 120_000})
	page := html.UnescapeString(r.get("/schedules?q=match&from=100").Body.String())
	m := regexp.MustCompile(`hx-post="(/schedules/([^/"]+)/pause\?[^"]*)"`).FindStringSubmatch(page)
	if m == nil || !strings.Contains(m[1], "q=match") || !strings.Contains(m[1], "from=100") {
		t.Fatalf("the pause does not carry the page's query:\n%s", page)
	}
	s, err := r.svc.Store().Get(t.Context(), schedule.Caller{}, schedule.ID(m[2]))
	if err != nil {
		t.Fatal(err)
	}
	rec := r.send(http.MethodPost, m[1], url.Values{"revision": {strconv.FormatInt(s.Revision, 10)}})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Count(body, `class="ws-row"`) != 5 || strings.Contains(body, ">other<") ||
		!strings.Contains(body, `data-schedule="`+m[2]+`" data-status="paused"`) {
		t.Fatalf("the pause answered %d with another page:\n%s", rec.Code, body)
	}
}
