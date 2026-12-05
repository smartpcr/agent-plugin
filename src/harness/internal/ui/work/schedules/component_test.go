package schedules_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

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
	d := schedules.Deps{Service: func() (*schedule.Service, bool) { return r.svc, r.svc != nil }, Log: t.Logf}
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
		!strings.Contains(rec.Body.String(), `id="schedules" aria-live="polite" hx-swap-oob="true"`) {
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
