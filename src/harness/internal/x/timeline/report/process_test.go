package report_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	// The event types dsh declares, so the reader of its session log knows them.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	tkmodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// fake is the model of the host: it answers the main loop's requests with the
// queued calls, then with text, and holds every report request open.
type fake struct {
	mu      sync.Mutex
	calls   []string
	reports int
	tools   string
	url     string
}

func newFake(t *testing.T) *fake {
	f := &fake{}
	end := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		if strings.Contains(string(body), "You write a short progress report") {
			f.reports++
			f.mu.Unlock()
			select {
			case <-r.Context().Done():
			case <-end:
			}
			return
		}
		f.tools = string(body)
		call := ""
		if len(f.calls) > 0 {
			call, f.calls = f.calls[0], f.calls[1:]
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if call == "" {
			fmt.Fprint(w, tkmodel.ChatText("ok").Body)
			return
		}
		fmt.Fprint(w, tkmodel.SSE(
			`{"choices":[{"index":0,"delta":{"tool_calls":[`+call+`]}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
			`[DONE]`,
		).Body)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(end) })
	f.url = srv.URL
	return f
}

func (f *fake) queue(tool string, args any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, string(must(json.Marshal(map[string]any{"index": 0, "id": fmt.Sprintf("call-%s-%d", tool, time.Now().UnixNano()), "type": "function",
		"function": map[string]string{"name": tool, "arguments": string(must(json.Marshal(args)))}}))))
}

func (f *fake) sentReports() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reports
}

// hostLayer mounts the task tree and the reports, switched on, on the fake route.
func hostLayer(url string) string {
	return fmt.Sprintf(`- insert:
    - id: route
      name: llm.openai-chat
      config: {route: fake, baseURL: %[1]q, key: "secret://timeline/fake", models: [scripted]}
    - id: catalogue
      name: llm.catalogue
      config:
        default: fake
        entries:
          - {id: fake, route: fake, model: scripted, wire: openai-chat, displayName: Fake, contextWindow: 200000}
    - id: human.secrets
      name: human.secrets
    - id: sleep
      name: tools.testkit-sleep
    - id: timeline.tree
      name: x.timeline.tree
    - id: timeline.reports
      name: x.timeline.reports
      config: {reports: true, route: fake}
- id: cli.headless
  name: cli.headless
  merge:
    route: fake
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]q
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
`, url+"/v1")
}

// seed is a stored session whose one turn ended twenty minutes ago, so that the
// report of level 0 is overdue, and no higher one, when a host resumes it.
func seed(t *testing.T, l home.Layout, dir string) session.ID {
	t.Helper()
	st := must(sqlite.OpenHome(bg, l))
	at := time.Now().Add(-20 * time.Minute).UnixMilli()
	svc := session.NewService(cordis.New(), st, session.Config{Folder: views.New(), Clock: func() int64 { return at }})
	h := must(svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}, Header: session.Header{Cwd: dir}}))
	must(h.Append(bg, must(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))))
	must(h.CloseOpen(bg, surface.CauseInterrupted))
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(bg); err != nil {
		t.Fatal(err)
	}
	return h.ID()
}

// Scenario: Task tree survives a host kill. The real host is killed after the
// model wrote a two-level tree and a report request was sent; the next host on
// the home gives the model the same tree, settles the request as interrupted and
// sends no second report for the interval.
//
//dsh:test DH-T-XINSPECT-9
func TestTaskTreeSurvivesAHostKill(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the dsh binary")
	}
	l := temphome.New(t)
	model := newFake(t)
	temphome.Layer(t, l.Root(), profile.Headless, hostLayer(model.url))
	dir := t.TempDir()
	id := seed(t, l, dir)
	if _, err := secret.NewStore(file.New(l.Secrets(), file.Options{})).Set(bg, secret.MustParse("secret://timeline/fake"), secret.NewValue("not-a-real-key"), ""); err != nil {
		t.Fatal(err)
	}
	path := l.DB()
	start := func(prompt string) *launcher.Host {
		return launcher.Spawn(t, launcher.Program{Argv: []string{dshbin.Path(t, "testhook"), "--home", l.Root(), "headless", "--session", string(id), prompt},
			Env: []string{"DSH_HOME=" + l.Root(), "ANTHROPIC_API_KEY=", "OPENAI_API_KEY="}, Dir: dir})
	}

	tree := timeline.Tree{ID: "plan", Title: "The plan", Tasks: []timeline.Task{
		{ID: "build", Title: "Build", Weight: 3, Status: timeline.Active},
		{ID: "api", Parent: "build", Title: "API", Weight: 2, Status: timeline.Done},
		{ID: "ui", Parent: "build", Title: "UI", Weight: 1, Status: timeline.Pending},
		{ID: "ship", Title: "Ship", Weight: 1, Status: timeline.Pending},
	}}
	model.queue(timeline.TreeTool, tree)
	model.queue("testkit_sleep", map[string]string{})
	h := start("plan the work")
	ctx, cancel := context.WithTimeout(bg, 3*time.Minute)
	defer cancel()
	ended := func() bool {
		select {
		case <-h.Process.Exited():
			return true
		default:
			return false
		}
	}
	ready := func() bool {
		return model.sentReports() == 1 && slices.Contains(types(stored(path, id)), "tree")
	}
	if err := procwait.Poll(ctx, func() bool { return ready() || ended() }); err != nil || !ready() {
		t.Fatalf("no tree and report request (host ended %v, %v), records %q:\n%s\nlast request:\n%s", ended(), err, types(stored(path, id)), h.Stderr.String(), model.tools)
	}
	model.mu.Lock()
	if strings.Contains(model.tools, `"todo_write"`) || !strings.Contains(model.tools, timeline.TasksTool) {
		t.Errorf("the model was offered todo_write, or no task tree:\n%.2000s", model.tools)
	}
	model.mu.Unlock()
	if err := h.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if !h.Await(time.Minute) {
		t.Fatal("the killed host did not exit")
	}

	model.queue(timeline.ReadTool, map[string]string{})
	h = start("go on")
	if !h.Await(2*time.Minute) || h.Process.ExitCode() != 0 {
		t.Fatalf("the restarted host exited %d:\n%s", h.Process.ExitCode(), h.Stderr.String())
	}
	model.mu.Lock()
	last := model.tools
	model.mu.Unlock()
	if !strings.Contains(last, "The plan") || !strings.Contains(last, "shares") {
		t.Errorf("timeline_read did not give the restarted model its tree:\n%.4000s", last)
	}

	recs := stored(path, id)
	if got := types(recs); !slices.Equal(slices.Sorted(slices.Values(got)), []string{"report-attempt", "report-request", "tree"}) {
		t.Fatalf("the log holds %q, want one tree, one report request and its one attempt", got)
	}
	if n := model.sentReports(); n != 1 {
		t.Errorf("%d report requests reached the model, want 1", n)
	}
	for _, r := range recs {
		switch r.Type {
		case timeline.TreeType.Name():
			if p := decode[timeline.TreePayload](t, r); !reflect.DeepEqual(p.Tree, tree) {
				t.Errorf("the stored tree = %+v", p.Tree)
			}
		case timeline.ReportAttemptType.Name():
			if a := decode[timeline.ReportAttempt](t, r); a.Outcome != timeline.OutcomeInterrupted {
				t.Errorf("attempt = %+v, want interrupted", a)
			}
		}
	}

	// The fold of the reopened log is the same tree.
	st := must(sqlite.OpenHome(bg, l))
	defer st.Close(bg)
	reg := views.New()
	tl := must(timeline.New(reg, timeline.Config{}, nil))
	svc := session.NewService(cordis.New(), st, session.Config{Folder: reg})
	s, _, err := svc.Open(bg, nil, id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(bg)
	v, _, err := tl.View(bg, s)
	if err != nil || len(v.Trees) != 1 || !reflect.DeepEqual(v.Trees[0].Tree, tree) {
		t.Errorf("the view after the restart = %+v, %v", v, err)
	}
}
