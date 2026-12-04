package docks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/docks"
)

var bg = context.Background()

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return bg }
func (owner) FormToken() string           { return "form-p1" }

// resumer is the host's activator over the session service: a stored session
// is resumed by opening it, and the handle is closed at cleanup.
type resumer struct {
	t        *testing.T
	sessions session.Service
	resumed  *int
}

func (a resumer) Live(_ context.Context, sid string) bool {
	_, ok := a.sessions.Get(session.ID(sid))
	return ok
}

func (a resumer) Resume(ctx context.Context, sid string) error {
	if a.Live(ctx, sid) {
		return nil
	}
	h, _, err := a.sessions.Open(ctx, nil, session.ID(sid), session.OpenOptions{})
	if err != nil {
		return err
	}
	*a.resumed++
	a.t.Cleanup(func() { _ = h.Close(bg) })
	return nil
}

type rig struct {
	sid     string
	h       session.Handle
	deps    docks.Deps
	routes  *web.Routes
	plan    *plan.Controller
	goal    *goal.Service
	q       *query.Service
	resumed *int
}

var env = ui.Req{Lang: "en", FormToken: "form-p1", Principal: ui.Principal{Kind: access.KindOwner}}

// newRig is the plan controller and the goal service over a SQLite session
// store with one live session, and the docks routes on a router whose only
// peer is the owner, under the default access service (the owner only).
func newRig(t *testing.T) rig {
	t.Helper()
	st, err := sqlite.OpenHome(bg, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	sessions := session.NewService(root, st, session.Config{Folder: reg})
	pc, err := plan.New(reg, sessions)
	if err != nil {
		t.Fatal(err)
	}
	gs, err := goal.New(goal.Config{}, reg, sessions)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := views.Ensure(reg, todo.FoldView()); err != nil {
		t.Fatal(err)
	}
	h, err := sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-docks"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	acc := access.NewService(root)
	d := docks.Deps{
		Plan:     func() (*plan.Controller, bool) { return pc, true },
		Goal:     func() (*goal.Service, bool) { return gs, true },
		Views:    func() (*views.Registry, bool) { return reg, true },
		Sessions: func() (docks.Sessions, bool) { return sessions, true },
		Can: func(ctx context.Context, p access.Principal, route, sid string) bool {
			return acc.Decide(ctx, p, route, []access.Resource{{Kind: access.ResourceSession, ID: sid}}).Allowed
		},
	}
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true },
		Resolver: access.Stores{Sessions: query.New(st)}})
	resumed := new(int)
	routes.SetActivator(resumer{t: t, sessions: sessions, resumed: resumed})
	if _, err := routes.Handle(testkit.Tree(t), docks.Routes(d)...); err != nil {
		t.Fatal(err)
	}
	return rig{sid: string(h.ID()), h: h, deps: d, routes: routes, plan: pc, goal: gs, q: query.New(st), resumed: resumed}
}

func (r rig) do(t *testing.T, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var body *strings.Reader
	if form != nil {
		form.Set(web.TokenField, "form-p1")
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequest(method, "/sessions/"+r.sid+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, req)
	return rec
}

// last is sid's last committed record of type typ.
func (r rig) last(t *testing.T, typ string) (event.Event, bool) {
	t.Helper()
	evs, err := r.h.Read(bg, 0, int(r.h.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Type() == typ {
			return evs[i], true
		}
	}
	return event.Event{}, false
}

func (r rig) goalView(t *testing.T) goal.View {
	t.Helper()
	v, _, err := r.goal.Get(bg, agent.Ref{Session: session.ID(r.sid)})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// DH-T-UICONV-22 (plan half): the plan dock shows the mode and toggles it
// through plan.set, which appends plan/mode by the UI; the committed record
// redraws the region out of band in another connection; a principal who may
// not set the mode sees no control.
func TestPlanModeIsVisibleAndControllable(t *testing.T) {
	r := newRig(t)
	h, err := r.deps.Region(bg, env, r.sid)
	if err != nil {
		t.Fatal(err)
	}
	if s := h.String(); !strings.Contains(s, `data-active="false"`) || !strings.Contains(s, "Enter plan mode") {
		t.Fatalf("the plan dock before: %s", s)
	}
	rec := r.do(t, http.MethodPut, "/plan-mode", url.Values{"active": {"true"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-active="true"`) || !strings.Contains(rec.Body.String(), "Leave plan mode") {
		t.Fatalf("plan.set on: %d %s", rec.Code, rec.Body)
	}
	st, err := r.plan.State(bg, session.ID(r.sid))
	if err != nil || !st.Active || st.By != plan.ByUI {
		t.Fatalf("plan state after plan.set: %+v, %v", st, err)
	}
	ev, ok := r.last(t, plan.ModeType())
	if !ok {
		t.Fatal("plan.set appended no plan/mode")
	}
	oob, err := r.deps.Redraw(bg, env, r.sid, ev)
	if err != nil || !strings.Contains(oob.String(), `hx-swap-oob="true"`) || !strings.Contains(oob.String(), `data-active="true"`) {
		t.Fatalf("the plan/mode redraw: %q, %v", oob, err)
	}
	if rec := r.do(t, http.MethodPut, "/plan-mode", url.Values{"active": {"false"}}); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `data-active="false"`) {
		t.Fatalf("plan.set off: %d %s", rec.Code, rec.Body)
	}
	guest := env
	guest.Principal = ui.Principal{Kind: "guest", ID: "g1"}
	if h, err := r.deps.Region(bg, guest, r.sid); err != nil || strings.Contains(h.String(), "docks-plan-toggle") || strings.Contains(h.String(), "goal-edit") {
		t.Fatalf("a guest sees a control: %s, %v", h, err)
	}
}

// DH-T-UICONV-22 (goal half): a goal is set, paused, resumed, edited and
// cleared through the strip, each change at the revision the strip drew; a
// change at a revision another tab changed first is a 409 that redraws the
// region as the log holds it, and a pause of a paused goal a 409 too.
func TestGoalStripIsVisibleAndControllable(t *testing.T) {
	r := newRig(t)
	if h, _ := r.deps.Region(bg, env, r.sid); !strings.Contains(h.String(), "No goal.") {
		t.Fatalf("the goal dock before: %s", h)
	}
	// A new goal's form sends the blank rounds field the page drew.
	rec := r.do(t, http.MethodPut, "/goal", url.Values{"id": {""}, "revision": {"0"}, "objective": {"ship the docks"}, "maxRounds": {""}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ship the docks") || !strings.Contains(rec.Body.String(), `data-phase="active"`) {
		t.Fatalf("goal.edit (new): %d %s", rec.Code, rec.Body)
	}
	v := r.goalView(t)
	at := func(v goal.View) url.Values {
		return url.Values{"id": {v.ID}, "revision": {strconv.FormatInt(v.Revision, 10)}}
	}
	stale := at(v)
	if rec := r.do(t, http.MethodPost, "/goal/pause", at(v)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-phase="paused"`) {
		t.Fatalf("goal.pause: %d %s", rec.Code, rec.Body)
	}
	if _, ok := r.last(t, goal.ChangeType()); !ok {
		t.Fatal("goal.pause appended no goal/change")
	}
	rec = r.do(t, http.MethodPost, "/goal/resume", stale)
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, "changed elsewhere first") || !strings.Contains(body, `data-phase="paused"`) {
		t.Fatalf("a stale resume: %d %s", rec.Code, body)
	}
	v = r.goalView(t)
	if rec := r.do(t, http.MethodPost, "/goal/pause", at(v)); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "does not apply") {
		t.Fatalf("pausing a paused goal: %d %s", rec.Code, rec.Body)
	}
	if rec := r.do(t, http.MethodPost, "/goal/resume", at(v)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-phase="active"`) {
		t.Fatalf("goal.resume: %d %s", rec.Code, rec.Body)
	}
	v = r.goalView(t)
	form := at(v)
	form.Set("objective", "ship the docks, tested")
	form.Set("maxRounds", "7")
	if rec := r.do(t, http.MethodPut, "/goal", form); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ship the docks, tested") ||
		!strings.Contains(rec.Body.String(), "of 7") {
		t.Fatalf("goal.edit: %d %s", rec.Code, rec.Body)
	}
	ev, _ := r.last(t, goal.ChangeType())
	if oob, err := r.deps.Redraw(bg, env, r.sid, ev); err != nil || !strings.Contains(oob.String(), `hx-swap-oob="true"`) || !strings.Contains(oob.String(), "tested") {
		t.Fatalf("the goal/change redraw: %q, %v", oob, err)
	}
	if rec := r.do(t, http.MethodDelete, "/goal", at(r.goalView(t))); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No goal.") {
		t.Fatalf("goal.clear: %d %s", rec.Code, rec.Body)
	}
}

// DH-T-UICONV-22 (task half): the task list is the session's last todo_write,
// redrawn out of band by its record; any other record redraws nothing; a
// session the store does not hold draws the region idle.
func TestTaskListFollowsTheLastWrite(t *testing.T) {
	r := newRig(t)
	d, err := todo.WriteType.Draft(todo.WritePayload{CallID: "c1", Todos: []todo.Item{
		{Content: "read the plan", Status: todo.Completed}, {Content: "draw the docks", Status: todo.InProgress}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Append(bg, d); err != nil {
		t.Fatal(err)
	}
	ev, _ := r.last(t, todo.WriteType.Name())
	oob, err := r.deps.Redraw(bg, env, r.sid, ev)
	if err != nil {
		t.Fatal(err)
	}
	s := oob.String()
	if !strings.Contains(s, `<li data-status="completed">read the plan <span class="task-status">done</span>`) ||
		!strings.Contains(s, `<li data-status="in_progress">draw the docks <span class="task-status">in progress</span>`) {
		t.Fatalf("the task list: %s", s)
	}
	other := event.Of(event.Record{Seq: ev.Seq() + 1, Type: "feedback/remark"})
	if h, err := r.deps.Redraw(bg, env, r.sid, other); err != nil || h.String() != "" {
		t.Fatalf("a %s record redraws %q, %v", other.Type(), h, err)
	}
	if h, err := r.deps.Region(bg, env, "s-elsewhere"); err != nil || !strings.Contains(h.String(), "docks-idle") {
		t.Fatalf("a session the store does not hold: %s, %v", h, err)
	}
	none := r.deps
	none.Plan = func() (*plan.Controller, bool) { return nil, false }
	if h, _ := none.Region(bg, env, r.sid); !strings.Contains(h.String(), "Not available in this build.") {
		t.Fatalf("without a plan controller: %s", h)
	}
}

// A stored session that is not live (a host restarted, a session not yet
// resumed) shows its steering controls as its log holds them, before any
// prompt: the dock reads the stored plan and goal, and a change resumes the
// session once (web.MayResume) and acts on it.
func TestColdSessionIsSteerableBeforeItsFirstPrompt(t *testing.T) {
	r := newRig(t)
	if rec := r.do(t, http.MethodPut, "/goal", url.Values{"objective": {"ship the docks"}}); rec.Code != http.StatusOK {
		t.Fatalf("goal.edit: %d %s", rec.Code, rec.Body)
	}
	if err := r.h.Close(bg); err != nil {
		t.Fatal(err)
	}
	if rec := r.do(t, http.MethodGet, "/docks", nil); rec.Code != http.StatusOK {
		t.Fatalf("conversation.docks of the stored session: %d %s", rec.Code, rec.Body)
	}
	h, err := r.deps.Region(bg, env, r.sid)
	s := h.String()
	switch {
	case err != nil:
		t.Fatal(err)
	case strings.Contains(s, "docks-idle"):
		t.Fatalf("the stored session's region is idle: %s", s)
	case !strings.Contains(s, `data-active="false"`) || !strings.Contains(s, `id="docks-plan-toggle"`):
		t.Fatalf("no plan control on the stored session: %s", s)
	case !strings.Contains(s, "ship the docks") || !strings.Contains(s, `id="docks-goal-save"`):
		t.Fatalf("the stored goal is not drawn with its controls: %s", s)
	case *r.resumed != 0:
		t.Fatalf("drawing the region resumed the session %d times", *r.resumed)
	}
	rec := r.do(t, http.MethodPut, "/plan-mode", url.Values{"active": {"true"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-active="true"`) {
		t.Fatalf("plan.set on the stored session: %d %s", rec.Code, rec.Body)
	}
	if *r.resumed != 1 {
		t.Fatalf("plan.set resumed the session %d times, want once", *r.resumed)
	}
	if st, err := r.plan.State(bg, session.ID(r.sid)); err != nil || !st.Active || st.By != plan.ByUI {
		t.Fatalf("plan state after the resume: %+v, %v", st, err)
	}
}
