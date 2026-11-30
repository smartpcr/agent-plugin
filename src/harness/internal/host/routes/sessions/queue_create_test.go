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
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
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
	if code, body := post(t, h, base+"/prompt", url.Values{"requestId": {"m1"}, "text": {"first"}}); code != http.StatusOK {
		t.Fatalf("first prompt: %d %s", code, body)
	}
	if err := h.tr.WaitRequests(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if code, body := post(t, h, base+"/prompt", url.Values{"requestId": {"m2"}, "text": {"second"}}); code != http.StatusOK {
		t.Fatalf("queued prompt: %d %s", code, body)
	}
	put := func(mid string, v url.Values) (int, string) {
		return send(t, h, http.MethodPut, base+"/inbox/"+mid, v, false)
	}
	del := func(mid string) (int, string) {
		return send(t, h, http.MethodDelete, base+"/inbox/"+mid, url.Values{}, false)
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
	if code, body := post(t, h, base+"/cancel", url.Values{}); code != http.StatusNoContent {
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
// answers the same session (under htmx, HX-Redirect to its page), and an unknown workspace, a directory outside it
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
		return post(t, h, "/sessions", v)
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
	hx := h.form(http.MethodPost, "/sessions", h.token, url.Values{"workspace": {w.ID}, "requestId": {"c1"}, "preset": {"test-preset"}}, false)
	hx.Header.Set("HX-Request", "true")
	hx.AddCookie(h.cookie)
	resp := must(h.client.Do(hx))
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("HX-Redirect") != "/sessions/"+s1 {
		t.Errorf("htmx create: %d HX-Redirect %q, want 204 to /sessions/%s", resp.StatusCode, resp.Header.Get("HX-Redirect"), s1)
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
		code, b := fetch(t, h, "/sessions/"+s1+"/completions/file?q="+url.QueryEscape(q))
		if code != http.StatusOK {
			t.Fatalf("completions %q: %d %s", q, code, b)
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

// Mounted as production mounts it today, with no queue and no file-completion
// backend provided (operator answer deferred-route-backends), session.queue,
// session.unqueue and completions/file answer 503 with Retry-After; a stored
// closed session is not resumed by the refused queue requests, and a live
// session's queued message is left as it was.
func TestBackendsUnavailableUntilProvided(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	h := bareHost(t, model.Turn{Events: []model.Event{model.Text("working")}, Hang: true})
	w := must(h.st.Create(bg, store.Header{ID: "closed", Cwd: t.TempDir()}, store.CreateOptions{}))
	if err := w.Close(bg); err != nil {
		t.Fatal(err)
	}
	c := must(h.cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}}))
	live := "/sessions/" + string(c.Session)
	if code, body := post(t, h, live+"/prompt", url.Values{"requestId": {"m1"}, "text": {"first"}}); code != http.StatusOK {
		t.Fatalf("first prompt: %d %s", code, body)
	}
	if err := h.tr.WaitRequests(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if code, body := post(t, h, live+"/prompt", url.Values{"requestId": {"m2"}, "text": {"second"}}); code != http.StatusOK {
		t.Fatalf("queued prompt: %d %s", code, body)
	}
	unavailable := func(name string, req *http.Request) {
		t.Helper()
		req.AddCookie(h.cookie)
		resp := must(h.client.Do(req))
		body := string(must(io.ReadAll(resp.Body)))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
			t.Errorf("%s: %d (Retry-After %q) %s, want 503 with Retry-After", name, resp.StatusCode, resp.Header.Get("Retry-After"), body)
		}
	}
	for _, base := range []string{"/sessions/closed", live} {
		unavailable("edit "+base, h.form(http.MethodPut, base+"/inbox/m2", h.token, url.Values{"text": {"x"}}, false))
		unavailable("steer "+base, h.form(http.MethodPut, base+"/inbox/m2", h.token, url.Values{"steer": {"true"}}, false))
		unavailable("withdraw "+base, h.form(http.MethodDelete, base+"/inbox/m2", h.token, url.Values{}, false))
		unavailable("files "+base, must(http.NewRequest(http.MethodGet, h.origin+base+"/completions/file?q=", nil)))
	}
	if _, ok := h.reg.Get("closed"); ok {
		t.Error("a refused queue request resumed a closed session")
	}
	a := must1(h.reg.Get(c.Session))
	if err := sessions.InboxQueue().Withdraw(ctx, a, "m2"); err != nil {
		t.Errorf("m2 is no longer queued after the refused requests: %v", err)
	}
	if code, body := post(t, h, live+"/cancel", url.Values{}); code != http.StatusNoContent {
		t.Fatalf("cancel: %d %s", code, body)
	}
	if err := agent.WaitIdle(ctx, a); err != nil {
		t.Fatal(err)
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

// The activator resumes a session that is not live. A refusal the commands map
// below 500 (not found, a writer held elsewhere) is a web.Refusal answering
// that Problem; any other failure is the activator's own. It defers only
// session.prompt, whose commands check before they resume.
func TestActivatorResumes(t *testing.T) {
	broken := errors.New("disk on fire")
	for _, c := range []struct {
		err     error
		refused bool
	}{{nil, false}, {store.ErrNotFound, true}, {store.ErrOwned, true}, {broken, false}} {
		cmds := &resumeCommands{err: c.err}
		act := sessions.Activator(sessions.Deps{
			Commands: func() (conversation.Commands, bool) { return cmds, true },
			Agents:   func() (agent.Registry, bool) { return agent.NewRegistry(root(t)), true },
		})
		if act.Live(bg, "s1") {
			t.Fatal("an empty registry reports s1 live")
		}
		err := act.Resume(bg, "s1")
		_, refused := errors.AsType[web.Refusal](err)
		if !errors.Is(err, c.err) || (c.err == nil && err != nil) || refused != c.refused || len(cmds.asked) != 1 || cmds.asked[0] != "s1" {
			t.Errorf("Resume with %v: %v (refusal %v, asked %v), want refusal %v", c.err, err, refused, cmds.asked, c.refused)
		}
	}
	if err := sessions.Activator(sessions.Deps{}).Resume(bg, "s1"); err == nil {
		t.Error("Resume without conversation commands succeeded")
	}
}

// A stored session whose writer another instance holds is refused at
// activation with 409 session/writer-held, for the queue and the model
// routes alike, and does not become live here.
func TestWriterHeldElsewhereIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh.db")
	h := conversationHostAt(t, path)
	other := must(sqlite.Open(bg, path))
	defer other.Close(bg)
	w := must(other.Create(bg, store.Header{ID: "held", Cwd: t.TempDir()}, store.CreateOptions{}))
	defer w.Close(bg)
	base := "/sessions/held"
	for name, do := range map[string]func() (int, string){
		"queue edit": func() (int, string) {
			return send(t, h, http.MethodPut, base+"/inbox/m1", url.Values{"text": {"x"}}, false)
		},
		"withdraw": func() (int, string) { return send(t, h, http.MethodDelete, base+"/inbox/m1", url.Values{}, false) },
		"model": func() (int, string) {
			return send(t, h, http.MethodPut, base+"/model", url.Values{"route": {string(route)}, "model": {model.ModelName}}, false)
		},
		"rename": func() (int, string) {
			return send(t, h, http.MethodPut, base+"/title", url.Values{"title": {"t"}}, false)
		},
		"cancel live": func() (int, string) { return post(t, h, base+"/cancel", url.Values{}) },
	} {
		code, body := do()
		want := http.StatusConflict
		if code != want || (name != "cancel live" && !strings.Contains(body, web.CodeWriterHeld)) {
			t.Errorf("%s: %d %s, want %d %s", name, code, body, want, web.CodeWriterHeld)
		}
	}
	if _, ok := h.reg.Get("held"); ok {
		t.Error("a session held elsewhere became live")
	}
}

// Continue over HTTP decides from the stored fold before it resumes: on a
// closed session, a repeated Continue answers its first receipt and a refused
// one is 409, and neither makes the session live. The second host has no
// scripted turn, so a resumed turn would fail the test.
func TestContinueChecksBeforeResuming(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "dsh.db")
	failed := model.Turn{Events: []model.Event{model.Error(vocab.CodeServer, "the provider failed")}}
	h1 := conversationHostAt(t, path, failed, model.Reply("retried"))
	create := func() session.ID {
		return must(h1.cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
			Model: agent.ModelSelection{Route: route, Model: model.ModelName}})).Session
	}
	sid, blank := create(), create()
	settle := func(n int) {
		t.Helper()
		if err := h1.tr.WaitRequests(ctx, n); err != nil {
			t.Fatal(err)
		}
		if err := agent.WaitIdle(ctx, must1(h1.reg.Get(sid))); err != nil {
			t.Fatal(err)
		}
	}
	prompt := func(h *rig, id session.ID, v url.Values) (int, string) {
		return post(t, h, "/sessions/"+string(id)+"/prompt", v)
	}
	if code, body := prompt(h1, sid, url.Values{"requestId": {"r1"}, "text": {"hello"}}); code != http.StatusOK {
		t.Fatalf("prompt: %d %s", code, body)
	}
	settle(1)
	code, first := prompt(h1, sid, url.Values{"requestId": {"c1"}, "continue": {"1"}})
	if code != http.StatusOK {
		t.Fatalf("continue: %d %s", code, first)
	}
	settle(2)
	h1.close()

	h2 := conversationHostAt(t, path)
	code, again := prompt(h2, sid, url.Values{"requestId": {"c1"}, "continue": {"1"}})
	if code != http.StatusOK || !strings.Contains(again, `"duplicate":true`) || !strings.Contains(again, `"message":"c1"`) {
		t.Errorf("repeated continue: %d %s, want the first receipt %s as a duplicate", code, again, first)
	}
	for name, id := range map[string]session.ID{"after the retry": sid, "blank": blank} {
		if code, body := prompt(h2, id, url.Values{"requestId": {"c2"}, "continue": {"1"}}); code != http.StatusConflict {
			t.Errorf("continue %s: %d %s, want 409", name, code, body)
		}
	}
	for _, id := range []session.ID{sid, blank} {
		if _, ok := h2.reg.Get(id); ok {
			t.Errorf("session %s became live", id)
		}
	}
}

func must1[T any](v T, ok bool) T {
	if !ok {
		panic("not found")
	}
	return v
}

// A title that normalizes to nothing is refused 422 and appends no title event.
func TestRenameRefusesAnEmptyTitle(t *testing.T) {
	h := conversationHost(t)
	c := must(h.cmds.Create(bg, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}}))
	for _, text := range []string{" ", " \t\u202e "} {
		code, body := send(t, h, http.MethodPut, "/sessions/"+string(c.Session)+"/title", url.Values{"title": {text}}, false)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, web.CodeBadRequest) {
			t.Errorf("rename to %q: %d %s, want 422 %s", text, code, body, web.CodeBadRequest)
		}
	}
	if n := count(t, h.st, c.Session, title.TitleType.Name()); n != 0 {
		t.Errorf("%d title events after refused renames, want 0", n)
	}
}

// Every history selector is checked before any is used: a conflict, a repeat,
// an empty or non-count value, and a limit outside 1..MaxWindow are 400, even
// when the window they would name is empty.
func TestHistorySelectorsAreValidated(t *testing.T) {
	r := root(t)
	st, _ := seed(t, r, "reply")
	q := query.New(st)
	routes := table(t, r, sessions.Deps{Query: func() (*query.Service, bool) { return q, true }}, access.Stores{Sessions: q}, nil)
	get := func(qs string) int {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/s1/events?"+qs, nil))
		return rec.Code
	}
	for _, qs := range []string{"before=0&at=1", "at=1&before=0", "around=1&at=0", "before=1&around=1", "at=1&at=2",
		"at=", "before=x", "around=-1", "limit=0", "limit=501", "limit=1&limit=2", "before=0&limit=0"} {
		if code := get(qs); code != http.StatusBadRequest {
			t.Errorf("events?%s: %d, want 400", qs, code)
		}
	}
	for _, qs := range []string{"", "at=0", "around=1&limit=500", "before=0", "limit=1"} {
		if code := get(qs); code != http.StatusOK {
			t.Errorf("events?%s: %d, want 200", qs, code)
		}
	}
}
