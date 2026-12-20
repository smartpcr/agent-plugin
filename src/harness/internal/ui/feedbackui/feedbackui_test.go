package feedbackui_test

import (
	"context"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/feedbackui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/remoteimage"
)

var bg = context.Background()

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return bg }
func (owner) FormToken() string           { return "form-p1" }

type rig struct {
	svc      *feedback.Service
	sid      string
	deps     feedbackui.Deps
	routes   *web.Routes
	q        *query.Service
	sessions session.Service
	folds    *views.Registry
}

// newRig is human.feedback over a SQLite session store with one live session,
// and the feedback routes on a router whose only peer is the owner, under the
// default access service (the owner only).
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
	if f, err := root.Apply("views", func(c *cordis.Context) error { _, err := views.Key.Provide(c, reg); return err }); err != nil || f.Wait() != nil {
		t.Fatal(err)
	}
	// The upload fold registers before the first session folds (the registry
	// seals then), so a test may stand C176 up over this rig.
	if _, err := views.Ensure(reg, upload.Fold()); err != nil {
		t.Fatal(err)
	}
	sessions := session.NewService(root, st, session.Config{Folder: reg})
	if _, err := session.Key.Provide(root, sessions); err != nil {
		t.Fatal(err)
	}
	if f, err := root.Use(feedback.Component, feedback.Config{}); err != nil || f.Wait() != nil {
		t.Fatalf("human.feedback: %v", err)
	}
	svc, err := feedback.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	h, err := sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-fb"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	acc := access.NewService(root)
	// The required assistant-message check: the session's assistant message
	// is at seq 3; any other seq names none.
	message := func(_ context.Context, _ session.ID, seq event.Seq) (string, error) {
		if seq != 3 {
			return "", remoteimage.ErrNoMessage
		}
		return "the answer", nil
	}
	d := feedbackui.Deps{Service: func() (*feedback.Service, bool) { return svc, true },
		Can: feedbackui.AccessCan(func() (access.Service, bool) { return acc, true }), Message: message}
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true },
		Resolver: access.Stores{Sessions: query.New(st)}})
	if _, err := routes.Handle(testkit.Tree(t), feedbackui.Routes(d)...); err != nil {
		t.Fatal(err)
	}
	return rig{svc: svc, sid: string(h.ID()), deps: d, routes: routes, q: query.New(st), sessions: sessions, folds: reg}
}

// records is sid's committed records of type typ, in order, read through a
// follower as another connection's stream reads them (head is the next seq).
func (r rig) records(t *testing.T, typ string) []event.Event {
	t.Helper()
	head, err := r.q.Head(bg, session.ID(r.sid))
	if err != nil {
		t.Fatal(err)
	}
	f, err := r.q.Follow(bg, session.ID(r.sid), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []event.Event
	for {
		select {
		case rec, ok := <-f.Events():
			if !ok {
				t.Fatalf("the follower ended: %v", f.Err())
			}
			if rec.Type == typ {
				out = append(out, event.Of(rec))
			}
			if rec.Seq+1 >= head {
				return out
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("the follower did not reach seq %d", head)
		}
	}
}

func (r rig) post(t *testing.T, what string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return r.submit(t, what, form, true)
}

// submit posts form to the feedback route what, as htmx posts it when hx is set
// and as a form without script otherwise.
func (r rig) submit(t *testing.T, what string, form url.Values, hx bool) *httptest.ResponseRecorder {
	t.Helper()
	form.Set(web.TokenField, "form-p1")
	req := httptest.NewRequest(http.MethodPost, "/sessions/"+r.sid+"/feedback/"+what, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, req)
	return rec
}

// get is GET path through the routes, as htmx asks it when hx is set and as a
// navigation without script otherwise.
func (r rig) get(t *testing.T, path string, hx bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, req)
	return rec
}

func (r rig) rating(t *testing.T) feedback.Item {
	t.Helper()
	items, err := r.svc.List(bg, session.ID(r.sid))
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Kind == feedback.KindRating {
			return it
		}
	}
	return feedback.Item{}
}

// DH-T-UICHAT-16 (the gate half of 41.6): the control is absent for a
// principal who may not rate, and holds no form: its link fetches the forms
// (feedback.form); a rating is saved locally and redraws the forms; a rating
// made against a stale version is a 409 that redraws the forms as the log
// holds them; an over-long note is a 422 beside the field, keeping what was
// typed and recording nothing; a remark cites the message. No request and no
// lookup leaves the process.
func TestRatingAndRemarkStayLocal(t *testing.T) {
	net := egresstest.New(t)
	r := newRig(t)
	env := ui.Req{Lang: "en", FormToken: "form-p1", Principal: ui.Principal{Kind: access.KindOwner}}
	c, err := r.deps.Control(bg, env, r.sid, 3)
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "control", strings.ReplaceAll(c.String(), "><", ">\n<"))
	if strings.Contains(c.String(), "<form") || !strings.Contains(c.String(), `hx-get="/sessions/`+r.sid+`/feedback?seq=3"`) {
		t.Errorf("the control draws a form or links to no forms: %s", c)
	}
	rec := r.get(t, "/sessions/"+r.sid+"/feedback?seq=3", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("the forms: %d %s", rec.Code, rec.Body)
	}
	golden.Assert(t, "form", strings.ReplaceAll(rec.Body.String(), "><", ">\n<"))
	guest := env
	guest.Principal = ui.Principal{Kind: "guest", ID: "g1"}
	if c, err := r.deps.Control(bg, guest, r.sid, 3); err != nil || c.String() != "" {
		t.Errorf("a guest sees the control: %q, %v", c, err)
	}

	rec = r.post(t, "ratings", url.Values{"seq": {"3"}, "version": {"0"}, "rating": {"up"}})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `value="up" aria-pressed="true"`) || !strings.Contains(body, `name="version" value="1"`) ||
		!strings.Contains(body, "Nothing was sent.") {
		t.Fatalf("rate up: %d %s", rec.Code, body)
	}
	if it := r.rating(t); it.Ref != 3 || it.Current.Rating != feedback.Up || it.Current.By != (feedback.By{Principal: "owner", Channel: "web"}) {
		t.Errorf("stored rating = %+v", it)
	}

	rec = r.post(t, "ratings", url.Values{"seq": {"3"}, "version": {"0"}, "rating": {"down"}})
	body = rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, `<div id="fb-3" class="fb-control" data-open="true" hx-swap-oob="true">`) ||
		!strings.Contains(body, `value="up" aria-pressed="true"`) || !strings.Contains(body, "changed elsewhere first") {
		t.Errorf("a stale rating: %d %s", rec.Code, body)
	}

	long := strings.Repeat("n", r.svc.Limits().MaxNoteBytes+1)
	rec = r.post(t, "ratings", url.Values{"seq": {"3"}, "version": {"1"}, "rating": {"down"}, "note": {long}})
	body = rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, `aria-invalid="true">`+long+`</textarea>`) ||
		!strings.Contains(body, "Too long: at most "+strconv.Itoa(r.svc.Limits().MaxNoteBytes)+" bytes.") {
		t.Errorf("an over-long note: %d %.400s", rec.Code, body)
	}
	if it := r.rating(t); it.Current.Version != 1 || it.Current.Rating != feedback.Up {
		t.Errorf("a refused change was recorded: %+v", it.Current)
	}

	if rec = r.post(t, "ratings", url.Values{"seq": {"3"}, "version": {"1"}, "rating": {"none"}}); rec.Code != http.StatusOK ||
		strings.Contains(rec.Body.String(), `aria-pressed="true"`) || r.rating(t).State() != feedback.StateWithdrawn {
		t.Errorf("clearing the rating: %d %s", rec.Code, rec.Body)
	}

	if rec = r.post(t, "remarks", url.Values{"seq": {"3"}, "category": {"bug"}, "text": {""}}); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "Write 1 to") {
		t.Errorf("an empty remark: %d %s", rec.Code, rec.Body)
	}
	if rec = r.post(t, "remarks", url.Values{"seq": {"3"}, "category": {"bug"}, "text": {"the table is cut off"}}); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "Nothing was sent.") {
		t.Errorf("a remark: %d %s", rec.Code, rec.Body)
	}
	items, _ := r.svc.List(bg, session.ID(r.sid))
	var remarks []feedback.Item
	for _, it := range items {
		if it.Kind == feedback.KindRemark {
			remarks = append(remarks, it)
		}
	}
	if len(remarks) != 1 || remarks[0].Ref != 3 || remarks[0].Current.Category != "bug" || remarks[0].Current.Text != "the table is cut off" {
		t.Errorf("remarks = %+v", remarks)
	}
	if n := len(net.Requests()) + len(net.Lookups()); n != 0 {
		t.Errorf("%d network attempts, want none", n)
	}
}

// DH-T-UICHAT-16 (second connection): a committed rating record redraws the
// control of the message it rates out of band in another connection following
// the session, with the log's state and its forms closed; a removal redraws it
// unrated; a remark and a principal who may not rate redraw nothing. The forms
// that connection opens next carry its own form token and the log's version.
func TestCommittedRatingRedrawsAnotherConnection(t *testing.T) {
	r := newRig(t)
	if rec := r.post(t, "ratings", url.Values{"seq": {"3"}, "version": {"0"}, "rating": {"up"}}); rec.Code != http.StatusOK {
		t.Fatalf("rate up: %d %s", rec.Code, rec.Body)
	}
	if rec := r.post(t, "remarks", url.Values{"seq": {"3"}, "category": {"idea"}, "text": {"more tables"}}); rec.Code != http.StatusOK {
		t.Fatalf("remark: %d %s", rec.Code, rec.Body)
	}
	other := ui.Req{Lang: "en", FormToken: "form-p2", Principal: ui.Principal{Kind: access.KindOwner}}
	puts := r.records(t, feedback.MessagePutType.Name())
	if len(puts) != 1 {
		t.Fatalf("%d rating records, want 1", len(puts))
	}
	got, err := r.deps.Redraw(bg, other, r.sid, puts[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<div id="fb-3" class="fb-control" hx-swap-oob="true">`, `<span class="fb-rated" data-rating="up">Helpful</span>`,
		`hx-get="/sessions/` + r.sid + `/feedback?seq=3"`} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("the other connection's redraw has no %s:\n%s", want, got)
		}
	}
	if strings.Contains(got.String(), "<form") {
		t.Errorf("the other connection's redraw opens the forms:\n%s", got)
	}
	if strings.Contains(got.String(), "fb-status") {
		t.Errorf("the other connection is told the outcome of a change it did not make:\n%s", got)
	}
	guest := other
	guest.Principal = ui.Principal{Kind: "guest", ID: "g1"}
	if got, err := r.deps.Redraw(bg, guest, r.sid, puts[0]); err != nil || got.String() != "" {
		t.Errorf("a guest's connection redraws %q, %v", got, err)
	}
	for _, rec := range r.records(t, feedback.RecordType.Name()) {
		if got, err := r.deps.Redraw(bg, other, r.sid, rec); err != nil || got.String() != "" {
			t.Errorf("a remark redraws %q, %v", got, err)
		}
	}

	if rec := r.post(t, "ratings", url.Values{"seq": {"3"}, "version": {"1"}, "rating": {"none"}}); rec.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body)
	}
	dels := r.records(t, feedback.MessageDeleteType.Name())
	if len(dels) != 1 {
		t.Fatalf("%d removal records, want 1", len(dels))
	}
	got, err = r.deps.Redraw(bg, other, r.sid, dels[0])
	if err != nil || !strings.Contains(got.String(), `hx-swap-oob="true"`) || strings.Contains(got.String(), "fb-rated") {
		t.Errorf("the removal redraws %v:\n%s", err, got)
	}
	form, err := r.deps.Form(bg, other, r.sid, 3)
	if err != nil || !strings.Contains(form.String(), `name="version" value="2"`) || !strings.Contains(form.String(), `name="_token" value="form-p2"`) ||
		strings.Contains(form.String(), `aria-pressed="true"`) {
		t.Errorf("the forms after the removal %v:\n%s", err, form)
	}
}

// DH-T-UICHAT-16 (the forms route): GET feedback.form answers the forms of an
// assistant message in place of its control for htmx, and as a page linking
// back to the session without script, where a change redirects back to that
// page; a seq naming no assistant message is a
// 404 and a missing or malformed one a 400, before any form is drawn.
func TestFormRoute(t *testing.T) {
	r := newRig(t)
	path := "/sessions/" + r.sid + "/feedback?seq=3"
	rec := r.get(t, path, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(body, `<div id="fb-3" class="fb-control" data-open="true">`) ||
		strings.Count(body, "<form") != 2 || strings.Contains(body, "fb-back") {
		t.Errorf("the forms for htmx: %d %s", rec.Code, body)
	}
	rec = r.get(t, path, false)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || strings.Count(body, "<form") != 2 || !strings.Contains(body, `<a class="fb-back" href="/sessions/`+r.sid+`">`) {
		t.Errorf("the forms without script: %d %s", rec.Code, body)
	}
	// A change posted without script redirects to the forms' page (post,
	// redirect, get), which links back to the session; it is not a bare
	// fragment.
	for what, form := range map[string]url.Values{
		"ratings": {"seq": {"3"}, "version": {"0"}, "rating": {"up"}},
		"remarks": {"seq": {"3"}, "category": {"bug"}, "text": {"cut off"}},
	} {
		rec = r.submit(t, what, form, false)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != path || strings.Contains(rec.Body.String(), "<form") {
			t.Errorf("POST %s without script: %d %q %s", what, rec.Code, rec.Header().Get("Location"), rec.Body)
		}
	}
	if it := r.rating(t); it.Current.Rating != feedback.Up {
		t.Errorf("the rating posted without script was not kept: %+v", it.Current)
	}
	rec = r.get(t, rec.Header().Get("Location"), false)
	if body = rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `value="up" aria-pressed="true"`) ||
		!strings.Contains(body, `<a class="fb-back" href="/sessions/`+r.sid+`">`) {
		t.Errorf("the forms after a change without script: %d %s", rec.Code, body)
	}
	for q, code := range map[string]int{"?seq=4": http.StatusNotFound, "?seq=x": http.StatusBadRequest, "": http.StatusBadRequest} {
		if rec := r.get(t, "/sessions/"+r.sid+"/feedback"+q, true); rec.Code != code || strings.Contains(rec.Body.String(), "<form") {
			t.Errorf("GET feedback%s: %d, want %d: %s", q, rec.Code, code, rec.Body)
		}
	}
}

// Recording calls no preview and no upload: no file links anything that
// exports or sends, and only the session form (session.go) reaches C176 --
// session/upload and the panel's upload section -- the one send exit, which
// needs the owner's confirmation of a preview (C182).
func TestPackageReachesNoUploadOrNetwork(t *testing.T) {
	c176 := map[string]bool{
		"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload":  true,
		"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel": true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		pf, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range pf.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if c176[p] && f == "session.go" {
				continue
			}
			for _, bad := range []string{"upload", "egress", "/connect/", "net/http/httputil"} {
				if strings.Contains(p, bad) {
					t.Errorf("%s imports %s", f, p)
				}
			}
		}
	}
}
