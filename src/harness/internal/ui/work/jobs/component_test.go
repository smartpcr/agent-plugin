package jobs_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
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
		return jobreg.KillResult{View: v}, nil
	}
	return jobreg.KillResult{}, jobreg.ErrNotFound
}

// TestJobsSectionStopsAJob mounts ui.jobs on a shell and host.web with a
// registry holding a running job of s1 and one of s2: the owner's panel for
// s1 draws its job with Stop and the running count; Stop kills it with the
// user's reason and goes back, after which it is drawn cancelled under
// Finished with no Stop and no count. Another session's job is not found, and
// a non-owner sees nothing and cannot stop (DH-D-UIWORK-7, TC-33 gate half).
func TestJobsSectionStopsAJob(t *testing.T) {
	const origin = "http://dsh.test"
	root, sh := testkit.Tree(t), shell.New()
	reg := &registry{views: []jobreg.View{
		{ID: "j1", Kind: "shell", Label: "npm test", Owner: agent.Ref{Session: "s1"}, Status: jobreg.StatusRunning, Started: time.Unix(10, 0), Progress: "3/9"},
		{ID: "j2", Kind: "shell", Label: "other", Owner: agent.Ref{Session: "s2"}, Status: jobreg.StatusRunning, Started: time.Unix(11, 0)},
	}}
	var who access.Principal = access.OwnerPrincipal()
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{who}, true }})
	for _, err := range []error{
		func() error { _, err := shell.Key.Provide(root, sh); return err }(),
		func() error { _, err := web.Key.Provide(root, routes); return err }(),
		func() error { _, err := jobreg.Key.Provide(root, jobreg.Registry(reg)); return err }(),
		sh.Declare(root, shell.Region{Name: sessionpanel.RegionSection, Kind: shell.List}),
		sh.Declare(root, shell.Region{Name: sessionpanel.RegionIndicator, Kind: shell.List}),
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
	draw := func(p access.Principal, region string) string {
		rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: p.Kind, ID: p.ID}, FormToken: peer{p}.FormToken()}
		return sh.RenderRegion(context.Background(), rq, region, shell.Scope{Session: "s1"}, ui.SafeHTML{}).String()
	}
	post := func(sid, id string) *httptest.ResponseRecorder {
		form := url.Values{"_token": {peer{who}.FormToken()}}
		req := httptest.NewRequest(http.MethodPost, origin+"/sessions/"+sid+"/jobs/"+id+"/stop", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.Header.Set("Referer", origin+"/sessions/"+sid)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	owner := access.OwnerPrincipal()
	body := draw(owner, sessionpanel.RegionSection)
	for _, want := range []string{`id="sp-jobs"`, `data-job="j1" data-status="running"`, "npm test", "3/9",
		`action="/sessions/s1/jobs/j1/stop"`, `data-route="work.job.stop"`, `value="form-` + owner.ID + `"`, `id="job-j1-stop"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the section lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "j2") {
		t.Errorf("s1's section draws s2's job:\n%s", body)
	}
	if ind := draw(owner, sessionpanel.RegionIndicator); !strings.Contains(ind, `data-mark="jobs"`) || !strings.Contains(ind, ">1<") {
		t.Errorf("the indicator does not count one running job: %q", ind)
	}
	other := access.Principal{Kind: "peer", ID: "p2"}
	if s := draw(other, sessionpanel.RegionSection) + draw(other, sessionpanel.RegionIndicator); s != "" {
		t.Errorf("a non-owner sees the jobs: %q", s)
	}

	if rec := post("s1", "j2"); rec.Code != http.StatusNotFound {
		t.Errorf("stopping another session's job answered %d", rec.Code)
	}
	if rec := post("s1", "nope"); rec.Code != http.StatusNotFound {
		t.Errorf("stopping an unknown job answered %d", rec.Code)
	}
	who = other
	if rec := post("s1", "j1"); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("a non-owner's stop answered %d", rec.Code)
	}
	who = owner
	if len(reg.killed) != 0 {
		t.Fatalf("refused stops killed %v", reg.killed)
	}
	rec := post("s1", "j1")
	if rec.Code >= 400 || rec.Header().Get("Location") != "/sessions/s1" {
		t.Fatalf("stop answered %d to %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if len(reg.killed) != 1 || reg.killed[0] != "j1:"+jobs.UserReason {
		t.Fatalf("killed %v", reg.killed)
	}
	body = draw(owner, sessionpanel.RegionSection)
	if !strings.Contains(body, `class="wj-finished"`) || !strings.Contains(body, `data-job="j1" data-status="killed"`) ||
		!strings.Contains(body, "Cancelled") || strings.Contains(body, "/stop") {
		t.Errorf("the stopped job is not drawn cancelled under Finished:\n%s", body)
	}
	if ind := draw(owner, sessionpanel.RegionIndicator); ind != "" {
		t.Errorf("no job runs but the indicator draws %q", ind)
	}
}
