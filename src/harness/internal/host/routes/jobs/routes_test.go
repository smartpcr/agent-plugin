package jobs_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

var (
	owner = peer{access.OwnerPrincipal()}
	guest = peer{access.Principal{Kind: "guest", ID: "g1"}}
)

// fakeJobs is a registry of fixed jobs: a principal reaches all, an agent its
// session's.
type fakeJobs struct {
	jobreg.Registry
	mu      sync.Mutex
	views   map[jobreg.ID]jobreg.View
	output  map[jobreg.ID]string
	reasons []string
}

func newFakeJobs() *fakeJobs {
	f := &fakeJobs{views: map[jobreg.ID]jobreg.View{}, output: map[jobreg.ID]string{}}
	for _, j := range []struct{ id, sid, out string }{{"shell-1", "s1", "hello world"}, {"shell-2", "s2", "other"}} {
		f.views[jobreg.ID(j.id)] = jobreg.View{ID: jobreg.ID(j.id), Kind: "shell", Owner: agent.Ref{Session: session.ID(j.sid)}, Status: jobreg.StatusRunning, Written: int64(len(j.out))}
		f.output[jobreg.ID(j.id)] = j.out
	}
	return f
}

func (f *fakeJobs) visible(id jobreg.ID, c jobreg.Caller) (jobreg.View, error) {
	v, ok := f.views[id]
	if !ok {
		return v, jobreg.Errorf(jobreg.CodeNotFound, "%s", id)
	}
	if !c.Principal && v.Owner.Session != c.Session {
		return v, jobreg.Errorf(jobreg.CodeForeign, "%s", id)
	}
	return v, nil
}

func (f *fakeJobs) List(c jobreg.Caller) (out []jobreg.View) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id := range f.views {
		if v, err := f.visible(id, c); err == nil {
			out = append(out, v)
		}
	}
	return out
}

func (f *fakeJobs) Get(id jobreg.ID, c jobreg.Caller) (jobreg.View, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.visible(id, c)
}

func (f *fakeJobs) ReadAt(id jobreg.ID, from int64, c jobreg.Caller) (jobreg.OutputRead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, err := f.visible(id, c)
	if err != nil {
		return jobreg.OutputRead{}, err
	}
	out := f.output[id]
	from = min(from, int64(len(out)))
	return jobreg.OutputRead{From: from, To: int64(len(out)), Text: []byte(out[from:]), Status: v.Status}, nil
}

func (f *fakeJobs) Kill(id jobreg.ID, c jobreg.Caller, reason string) (jobreg.KillResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, err := f.visible(id, c)
	if err != nil {
		return jobreg.KillResult{}, err
	}
	f.reasons = append(f.reasons, reason)
	v.Status = jobreg.StatusKilled
	v.Settled = &jobreg.Settlement{Status: jobreg.StatusKilled, Cause: jobreg.CauseKilled, Reason: reason}
	f.views[id] = v
	return jobreg.KillResult{View: v}, nil
}

type env struct {
	srv *httptest.Server
	tok string
}

func newEnv(t *testing.T, d jobs.Deps, p peer) *env {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return p, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, jobs.Routes(d)...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	e := &env{srv: srv, tok: p.FormToken()}
	origin = e.srv.URL
	return e
}

func (e *env) do(t *testing.T, method, path string, fields url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if method != http.MethodGet {
		if fields == nil {
			fields = url.Values{}
		}
		fields.Set(web.TokenField, e.tok)
		body = strings.NewReader(fields.Encode())
	}
	req, err := http.NewRequest(method, e.srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	req.Header.Set("Accept", "application/json")
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestRosterOutputAndCancel is DH-T-API-22's job half: a roster holds only the
// jobs a session can see, output is read from an offset, and a kill carries
// the person's reason.
func TestRosterOutputAndCancel(t *testing.T) {
	reg := newFakeJobs()
	e := newEnv(t, jobs.Deps{Jobs: func() (jobreg.Registry, bool) { return reg, true }}, owner)

	status, body := e.do(t, http.MethodGet, "/api/jobs?session=s1", nil)
	var roster []jobs.View
	if status != http.StatusOK || json.Unmarshal([]byte(body), &roster) != nil || len(roster) != 1 || roster[0].ID != "shell-1" {
		t.Fatalf("session roster = %d %s, want shell-1 only", status, body)
	}
	if status, body = e.do(t, http.MethodGet, "/api/jobs", nil); status != http.StatusOK || !strings.Contains(body, "shell-2") {
		t.Fatalf("owner roster = %d %s, want every job", status, body)
	}

	status, body = e.do(t, http.MethodGet, "/api/jobs/shell-1?from=6", nil)
	var got struct{ Output jobs.Output }
	if status != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.Output.Text != "world" || got.Output.From != 6 {
		t.Fatalf("output from 6 = %d %s, want world", status, body)
	}
	if status, _ = e.do(t, http.MethodGet, "/api/jobs/shell-1?from=-1", nil); status != http.StatusBadRequest {
		t.Fatalf("a negative offset = %d, want 400", status)
	}

	if status, body = e.do(t, http.MethodPost, "/api/jobs/shell-1/cancel", nil); status != http.StatusOK || !strings.Contains(body, `"status":"killed"`) {
		t.Fatalf("cancel = %d %s", status, body)
	}
	if status, _ = e.do(t, http.MethodPost, "/api/jobs/shell-2/cancel", url.Values{"reason": {"too slow"}}); status != http.StatusOK {
		t.Fatalf("cancel with a reason = %d", status)
	}
	if want := []string{jobs.UserReason, "too slow"}; strings.Join(reg.reasons, "|") != strings.Join(want, "|") {
		t.Fatalf("kill reasons = %q, want %q", reg.reasons, want)
	}
	if status, _ = e.do(t, http.MethodPost, "/api/jobs/nope/cancel", nil); status != http.StatusNotFound {
		t.Fatalf("cancel of an unknown job = %d, want 404", status)
	}
}

// A non-owner reaches no job, and a tree without the registry answers 503.
func TestGuestAndMissingRegistry(t *testing.T) {
	reg := newFakeJobs()
	g := newEnv(t, jobs.Deps{Jobs: func() (jobreg.Registry, bool) { return reg, true }}, guest)
	if status, _ := g.do(t, http.MethodGet, "/api/jobs", nil); status != http.StatusForbidden {
		t.Fatalf("guest roster = %d, want 403", status)
	}
	if len(reg.reasons) != 0 {
		t.Fatal("a guest reached the registry")
	}
	none := newEnv(t, jobs.Deps{Jobs: func() (jobreg.Registry, bool) { return nil, false }}, owner)
	if status, _ := none.do(t, http.MethodGet, "/api/jobs", nil); status != http.StatusServiceUnavailable {
		t.Fatalf("roster with no registry = %d, want 503", status)
	}
}
