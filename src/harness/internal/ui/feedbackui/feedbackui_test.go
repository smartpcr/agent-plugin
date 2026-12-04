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

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/feedbackui"
)

var bg = context.Background()

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return bg }
func (owner) FormToken() string           { return "form-p1" }

type rig struct {
	svc    *feedback.Service
	sid    string
	deps   feedbackui.Deps
	routes *web.Routes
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
	d := feedbackui.Deps{Service: func() (*feedback.Service, bool) { return svc, true },
		Can: feedbackui.AccessCan(func() (access.Service, bool) { return acc, true })}
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true },
		Resolver: access.Stores{Sessions: query.New(st)}})
	if _, err := routes.Handle(testkit.Tree(t), feedbackui.Routes(d)...); err != nil {
		t.Fatal(err)
	}
	return rig{svc: svc, sid: string(h.ID()), deps: d, routes: routes}
}

func (r rig) post(t *testing.T, what string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	form.Set(web.TokenField, "form-p1")
	req := httptest.NewRequest(http.MethodPost, "/sessions/"+r.sid+"/feedback/"+what, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("HX-Request", "true")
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
// principal who may not rate; a rating is saved locally and redraws the
// control; a rating made against a stale version is a 409 that redraws the
// control as the log holds it; an over-long note is a 422 beside the field,
// keeping what was typed and recording nothing; a remark cites the message.
// No request and no lookup leaves the process.
func TestRatingAndRemarkStayLocal(t *testing.T) {
	net := egresstest.New(t)
	r := newRig(t)
	env := ui.Req{Lang: "en", FormToken: "form-p1", Principal: ui.Principal{Kind: access.KindOwner}}
	c, err := r.deps.Control(bg, env, r.sid, 3)
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "control", strings.ReplaceAll(c.String(), "><", ">\n<"))
	guest := env
	guest.Principal = ui.Principal{Kind: "guest", ID: "g1"}
	if c, err := r.deps.Control(bg, guest, r.sid, 3); err != nil || c.String() != "" {
		t.Errorf("a guest sees the control: %q, %v", c, err)
	}

	rec := r.post(t, "ratings", url.Values{"seq": {"3"}, "version": {"0"}, "rating": {"up"}})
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
	if rec.Code != http.StatusConflict || !strings.Contains(body, `<div id="fb-3" class="fb-control" hx-swap-oob="true">`) ||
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

// Recording calls no preview and no upload: the package links nothing that
// exports or sends (H-15 keeps that exit unreachable until 50.8).
func TestPackageReachesNoUploadOrNetwork(t *testing.T) {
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
			for _, bad := range []string{"upload", "egress", "/connect/", "net/http/httputil"} {
				if strings.Contains(p, bad) {
					t.Errorf("%s imports %s", f, p)
				}
			}
		}
	}
}
