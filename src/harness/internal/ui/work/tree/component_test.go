package tree_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/tree"
)

const origin = "http://dsh.test"

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type resolver struct{}

func (resolver) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "lead" && v != "rev" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// runtime is a delegation runtime whose one tree is rooted at lead.
type runtime struct{ subagent.Runtime }

func (runtime) Tree(context.Context, session.ID) ([]subagent.Member, error) {
	return []subagent.Member{{Session: "lead"}, {Session: "rev", Creator: "lead", Depth: 1}}, nil
}

type rig struct {
	routes *web.Routes
	deps   tree.Deps
	lead   session.Session
	who    access.Principal
}

func newRig(t *testing.T) *rig {
	t.Helper()
	c := cordis.New()
	c.Loggers().ClearExporters()
	t.Cleanup(c.Dispose)
	sess := session.NewService(c, memstore.New(), session.Config{})
	h, err := sess.Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: "lead"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	r := &rig{lead: h, who: access.OwnerPrincipal(), deps: tree.Deps{
		Sessions: func() (session.Service, bool) { return sess, true },
		Tree:     func() (subagent.Runtime, bool) { return runtime{}, true },
	}}
	r.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: resolver{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{r.who}, true }})
	if _, err := r.routes.Handle(c.Root(), tree.Routes(r.deps, t.Logf)...); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) log(t *testing.T, recs ...any) {
	t.Helper()
	for _, rec := range recs {
		var d event.Draft
		var err error
		switch v := rec.(type) {
		case subagent.Started:
			d, err = subagent.StartedType.Draft(v)
		case subagent.Settled:
			d, err = subagent.SettledType.Draft(v)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.lead.Append(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *rig) get(path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, origin+path, nil))
	return rec
}

func begin(run, child, creator string, depth int) subagent.Started {
	return subagent.Started{Run: run, Child: session.ID(child), Creator: session.ID(creator), Name: child, Provider: subagent.ProviderLocal,
		Kind: subagent.KindSpawn, Depth: depth}
}

// TestSectionShowsTheTreeAndHowEachRunEnded draws the root's ledger in the
// session panel: members nested under their creators, a distinct label per
// ending with its diagnostic, Stop (session.cancel on the member) only on a
// running one, and a poll that keeps running after every member settled
// (DH-D-UIWORK-4).
func TestSectionShowsTheTreeAndHowEachRunEnded(t *testing.T) {
	r := newRig(t)
	r.log(t, begin("r1", "rev", "lead", 1), begin("r2", "deep", "rev", 2), begin("r3", "bad", "lead", 1),
		subagent.Settled{Run: "r3", Child: "bad", Stop: subagent.StopError, Diagnostic: "model refused", Cleanup: subagent.CleanupFailed})
	rec := r.get("/sessions/lead/tree")
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("tree.read: %d %s", rec.Code, body)
	}
	if !regexp.MustCompile(`(?s)id="tree-node-rev"[^>]*>.*<ul class="wt-level"><li class="wt-node" id="tree-node-deep"[^>]*data-depth="2"`).MatchString(body) {
		t.Errorf("deep is not nested under its creator rev:\n%s", body)
	}
	for _, want := range []string{`id="tree-lead"`, `hx-get="/sessions/lead/tree?since=`, `hx-trigger="every 5s"`, `2 running`,
		`id="tree-node-bad" data-session="bad" data-state="error"`, `>Failed<`, `model refused`, `Cleanup failed`,
		`action="/sessions/rev/cancel" data-route="session.cancel"`, `id="tree-deep-stop"`, `name="_token" value="form-` + r.who.ID + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the section lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `id="tree-bad-stop"`) {
		t.Errorf("a settled member offers Stop:\n%s", body)
	}

	r.log(t, subagent.Settled{Run: "r1", Child: "rev", Stop: subagent.StopInterrupted},
		subagent.Settled{Run: "r2", Child: "deep", Stop: subagent.StopCompleted})
	body = r.get("/sessions/lead/tree").Body.String()
	for _, want := range []string{`data-session="rev" data-state="interrupted"`, `>Interrupted<`, `data-session="deep" data-state="completed"`, `>Completed<`} {
		if !strings.Contains(body, want) {
			t.Errorf("after settling, the section lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "/cancel") || !strings.Contains(body, `hx-trigger="every 5s"`) {
		t.Errorf("a settled tree offers Stop or stops polling:\n%s", body)
	}

	r.who = access.Principal{Kind: "guest", ID: "g1"}
	if rec := r.get("/sessions/lead/tree"); rec.Code != http.StatusForbidden {
		t.Errorf("a guest's tree.read: %d", rec.Code)
	}
}

// TestSectionAbsentWithoutSubagents: a session that never delegated draws a
// hidden placeholder that polls; a build with no subagent runtime draws none.
func TestSectionAbsentWithoutSubagents(t *testing.T) {
	r := newRig(t)
	draw := func(d tree.Deps) string {
		t.Helper()
		h, err := tree.Contributions(d)[0].Render(t.Context(), ui.Req{Lang: "en", Principal: ui.Principal{Kind: "owner", ID: r.who.ID}},
			shell.Scope{Session: "lead"}, ui.SafeHTML{})
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}
	if got := draw(r.deps); !strings.Contains(got, `id="tree-lead"`) || !strings.Contains(got, " hidden>") || !strings.Contains(got, `hx-trigger="every 5s"`) {
		t.Errorf("a tree with no member is not a hidden polling placeholder: %q", got)
	}
	r.log(t, begin("r1", "rev", "lead", 1))
	if got := draw(r.deps); !strings.Contains(got, `id="tree-node-rev"`) {
		t.Errorf("the panel does not draw the tree: %q", got)
	}
	none := r.deps
	none.Tree = func() (subagent.Runtime, bool) { return nil, false }
	if got := draw(none); got != "" {
		t.Errorf("a build without a runtime draws %q", got)
	}
}

// TestOpenTreeFindsNewChildren follows the section's own poll, as the page
// does: an empty tree answers 204 until the first child starts, and a settled
// tree, which still polls, shows a child started after every member ended.
func TestOpenTreeFindsNewChildren(t *testing.T) {
	r := newRig(t)
	poll := func(body string) string {
		t.Helper()
		m := regexp.MustCompile(`hx-get="([^"]+)"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("the section does not poll:\n%s", body)
		}
		return html.UnescapeString(m[1])
	}
	first := r.get("/sessions/lead/tree").Body.String()
	if rec := r.get(poll(first)); rec.Code != http.StatusNoContent {
		t.Fatalf("an unchanged empty tree answers %d, want 204", rec.Code)
	}
	r.log(t, begin("r1", "rev", "lead", 1))
	rec := r.get(poll(first))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="tree-node-rev"`) || strings.Contains(rec.Body.String(), " hidden>") {
		t.Fatalf("the first child does not appear: %d\n%s", rec.Code, rec.Body)
	}
	r.log(t, subagent.Settled{Run: "r1", Child: "rev", Stop: subagent.StopCompleted})
	settled := r.get(poll(rec.Body.String())).Body.String()
	if !strings.Contains(settled, `data-running="0"`) {
		t.Fatalf("the tree did not settle:\n%s", settled)
	}
	r.log(t, begin("r2", "late", "lead", 1))
	rec = r.get(poll(settled))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="tree-node-late"`) || !strings.Contains(rec.Body.String(), `id="tree-late-stop"`) {
		t.Fatalf("a child started after the tree settled does not appear: %d\n%s", rec.Code, rec.Body)
	}
}
