package sessions_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// A queued follow-up is edited, moved to steering and withdrawn over HTTP
// through the mounted component, whose activator lets the MayResume routes
// through; the message the driver claimed, one already moved, and one
// withdrawn are no longer queued: 409.
func TestQueueEditSteerAndWithdraw(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	h := conversationHost(t, model.Turn{Events: []model.Event{model.Text("working")}, Hang: true})
	c := must(h.cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}}))
	base := "/sessions/" + string(c.Session)
	if code, body := post(t, h.srv, base+"/prompt", url.Values{"requestId": {"m1"}, "text": {"first"}}); code != http.StatusOK {
		t.Fatalf("first prompt: %d %s", code, body)
	}
	if err := h.tr.WaitRequests(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if code, body := post(t, h.srv, base+"/prompt", url.Values{"requestId": {"m2"}, "text": {"second"}}); code != http.StatusOK {
		t.Fatalf("queued prompt: %d %s", code, body)
	}
	put := func(mid string, v url.Values) (int, string) {
		return send(t, h.srv, http.MethodPut, base+"/inbox/"+mid, v, false)
	}
	del := func(mid string) (int, string) {
		return send(t, h.srv, http.MethodDelete, base+"/inbox/"+mid, url.Values{}, false)
	}
	for _, c := range []struct {
		name string
		code int
		do   func() (int, string)
	}{
		{"empty edit", http.StatusUnprocessableEntity, func() (int, string) { return put("m2", url.Values{}) }},
		{"claimed", http.StatusConflict, func() (int, string) { return put("m1", url.Values{"text": {"x"}}) }},
		{"unknown", http.StatusConflict, func() (int, string) { return put("nope", url.Values{"text": {"x"}}) }},
		{"edit", http.StatusOK, func() (int, string) { return put("m2", url.Values{"text": {"second, edited"}}) }},
		{"steer", http.StatusOK, func() (int, string) { return put("m2", url.Values{"steer": {"true"}}) }},
		{"edit after steer", http.StatusConflict, func() (int, string) { return put("m2", url.Values{"text": {"y"}}) }},
		{"withdraw", http.StatusNoContent, func() (int, string) { return del("m2") }},
		{"withdraw again", http.StatusConflict, func() (int, string) { return del("m2") }},
	} {
		if code, body := c.do(); code != c.code {
			t.Errorf("%s: %d %s, want %d", c.name, code, body, c.code)
		}
	}
	a, ok := h.reg.Get(c.Session)
	if !ok {
		t.Fatal("the session is not live")
	}
	if code, body := post(t, h.srv, base+"/cancel", url.Values{}); code != http.StatusNoContent {
		t.Fatalf("cancel: %d %s", code, body)
	}
	if err := agent.WaitIdle(ctx, a); err != nil {
		t.Fatal(err)
	}
	if n := len(h.tr.Requests()); n != 1 {
		t.Errorf("%d model requests, want 1: the withdrawn message never ran", n)
	}
}

// session.create takes a registered workspace's id, a directory inside it and
// a request id: the folder's session joins the workspace, a repeated request id
// answers the same session, and an unknown workspace, a directory outside it
// and a missing request id are refused 422. Its file completions list the
// session's working directory and never leave it.
func TestCreateInWorkspace(t *testing.T) {
	h := conversationHost(t)
	dir := must(workspace.Resolve(t.TempDir()))
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"main.go", "sub/a.go"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("package x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := must(h.ws.Add(bg, dir))
	create := func(v url.Values) (int, string) {
		v.Set("preset", "test-preset")
		return post(t, h.srv, "/sessions", v)
	}
	sessionOf := func(body string) string {
		var out struct{ Session string }
		if err := json.Unmarshal([]byte(body), &out); err != nil || out.Session == "" {
			t.Fatalf("create answer %q: %v", body, err)
		}
		return out.Session
	}
	code, body := create(url.Values{"workspace": {w.ID}, "requestId": {"c1"}})
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	s1 := sessionOf(body)
	if ws, ok, err := h.ws.WorkspaceOf(bg, session.ID(s1)); err != nil || !ok || ws != w.ID {
		t.Errorf("session %s in workspace %q (%v, %v), want %s", s1, ws, ok, err, w.ID)
	}
	if code, body = create(url.Values{"workspace": {w.ID}, "requestId": {"c1"}}); code != http.StatusOK || sessionOf(body) != s1 {
		t.Errorf("repeated request id: %d %s, want session %s", code, body, s1)
	}
	code, body = create(url.Values{"workspace": {w.ID}, "directory": {"sub"}, "requestId": {"c2"}})
	if code != http.StatusOK {
		t.Fatalf("create in sub: %d %s", code, body)
	}
	if sum := must(h.st.Stat(bg, sessionOf(body))); sum.Header.Cwd != filepath.Join(dir, "sub") {
		t.Errorf("sub session cwd %q", sum.Header.Cwd)
	}
	for name, v := range map[string]url.Values{
		"unknown workspace":  {"workspace": {"ws_missing"}, "requestId": {"c3"}},
		"directory above":    {"workspace": {w.ID}, "directory": {".."}, "requestId": {"c4"}},
		"directory absolute": {"workspace": {w.ID}, "directory": {t.TempDir()}, "requestId": {"c5"}},
		"directory missing":  {"workspace": {w.ID}, "directory": {"nowhere"}, "requestId": {"c6"}},
		"no request id":      {"workspace": {w.ID}},
	} {
		if code, body := create(v); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s, want 422", name, code, body)
		}
	}
	get := func(q string) string {
		resp := must(h.srv.Client().Get(h.srv.URL + "/sessions/" + s1 + "/completions/file?q=" + url.QueryEscape(q)))
		defer resp.Body.Close()
		b := string(must(io.ReadAll(resp.Body)))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("completions %q: %d %s", q, resp.StatusCode, b)
		}
		return b
	}
	if body := get(""); !strings.Contains(body, "<li>main.go</li>") || !strings.Contains(body, "<li>sub/</li>") {
		t.Errorf("completions of the folder: %s", body)
	}
	if body := get("sub/a"); !strings.Contains(body, "<li>sub/a.go</li>") || strings.Contains(body, "main.go") {
		t.Errorf("completions of sub/a: %s", body)
	}
	for _, q := range []string{"../", "sub/../../", "/", filepath.ToSlash(dir) + "/"} {
		if body := get(q); strings.Contains(body, "<li>") {
			t.Errorf("completions of %q leave the folder: %s", q, body)
		}
	}
}

// history's before= is exclusive: the window ends before the seq named.
func TestHistoryBeforeIsExclusive(t *testing.T) {
	r := root(t)
	st, _ := seed(t, r, "reply")
	q := query.New(st)
	routes := table(t, r, sessions.Deps{Query: func() (*query.Service, bool) { return q, true }}, access.Stores{Sessions: q}, nil)
	for path, want := range map[string][]string{
		"/sessions/s1/events?before=1&limit=100": {`data-seq="0"`},
		"/sessions/s1/events?before=2&limit=1":   {`data-seq="1"`},
		"/sessions/s1/events?before=0":           nil,
	} {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
		if got := strings.Count(rec.Body.String(), "data-seq="); got != len(want) {
			t.Errorf("GET %s: %d events, want %d:\n%s", path, got, len(want), rec.Body)
		}
		for _, w := range want {
			if !strings.Contains(rec.Body.String(), w) {
				t.Errorf("GET %s lacks %s:\n%s", path, w, rec.Body)
			}
		}
	}
}

type resumeCommands struct {
	conversation.Commands
	err   error
	asked []session.ID
}

func (c *resumeCommands) Resume(_ context.Context, id session.ID) error {
	c.asked = append(c.asked, id)
	return c.err
}

// The activator resumes a session that is not live; a refusal the handler
// answers itself (not found, a writer held elsewhere) lets the request through,
// and any other failure is the activator's.
func TestActivatorResumes(t *testing.T) {
	broken := errors.New("disk on fire")
	for _, c := range []struct {
		err, want error
	}{{nil, nil}, {store.ErrNotFound, nil}, {store.ErrOwned, nil}, {broken, broken}} {
		cmds := &resumeCommands{err: c.err}
		act := sessions.Activator(sessions.Deps{
			Commands: func() (conversation.Commands, bool) { return cmds, true },
			Agents:   func() (agent.Registry, bool) { return agent.NewRegistry(root(t)), true },
		})
		if act.Live(bg, "s1") {
			t.Fatal("an empty registry reports s1 live")
		}
		if err := act.Resume(bg, "s1"); !errors.Is(err, c.want) || (c.want == nil && err != nil) || len(cmds.asked) != 1 || cmds.asked[0] != "s1" {
			t.Errorf("Resume with %v: %v (asked %v), want %v", c.err, err, cmds.asked, c.want)
		}
	}
	if err := sessions.Activator(sessions.Deps{}).Resume(bg, "s1"); err == nil {
		t.Error("Resume without conversation commands succeeded")
	}
}
