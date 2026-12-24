//go:build scenario

package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

const (
	// svcReplayModel is the TEC-3 name of the replay model provider: the scripted
	// endpoint (scripted_model_test.go), reached with no real model route.
	svcReplayModel = "replay-model"
	// xhooks5Turn bounds one scripted turn; a send waits up to 30 s of it.
	xhooks5Turn = 3 * time.Minute
	// xhooks5Page bounds one change of the page.
	xhooks5Page = time.Minute

	// xhooks5Tab is the agent terminal's tab in the side panel.
	xhooks5Tab = `#aside .side-tab[data-tab^="aterm:"]`
	// xhooks5Frame is the frame the terminal island runs in.
	xhooks5Frame = `#aside dsh-terminal > iframe:not([hidden])`
	// xhooks5Island is the island itself.
	xhooks5Island = `document.querySelector('` + xhooks5Frame + `')?.contentDocument?.querySelector('dsh-terminal')`
)

var xhooks5SessionID = regexp.MustCompile(`"sessionId":\s*"([^"]+)"`)

// TestPersonTakesControlOfAnAgentTerminal is the DH-E-XHOOKS-5 scenario
// (docs/harness/areas/x-hooks-mods-terminal.md §DH-E-XHOOKS-5; DH-D-XHOOKS-8,
// C220; implementation-plan Stage 8.5 authors it, step 58.14 runs it on
// linux-wsl and windows-host in Stage 11.5, e2e-scenarios M5-TC-51).
//
// Given the web profile with x.terminal.tools on, a real browser, and the
// scripted model endpoint, whose model opens a terminal, starts a program that
// keeps running and later sends again,
// When a person opens the terminal's tab, clicks into it and scrolls, then types
// a command, and the model sends, reads, lists and closes,
// Then the click and the scrolling leave control with the agent, whose next send
// works; after the typed command the page and terminal_list show the person in
// control, the send fails terminal/person-control, the read shows the person's
// command, and the close reports released while the program keeps running. The
// person's shell history files are, once the terminal and the host have ended,
// what they were before the host started: a shell can write its history on exit.
// Preflight (TEC-3): browser.Require's checks, and the replay model provider: the
// scripted endpoint starts and answers, dsh accepts the layer and composes it
// with the endpoint and x.terminal.tools on, and a session on the route and
// model reaches the endpoint. An input the run lacks records "dropped
// (environment unavailable: <service>)" (D-M5-5), a failing preflight "fail
// (preflight: <service>)".
// Cleanup: the person closes the terminal in the browser and no process of it
// remains; the host is stopped and the home removed by the scenario's cleanups.
//
// Inputs: DSH_BROWSER, when the browser is not installed at a known path;
// DSH_SCENARIO_XHOOKS5_LAYER, the text of a layer template over {endpoint} that
// registers DSH_SCENARIO_XHOOKS5_ROUTE on the scripted endpoint with a
// scenario-local key, stacks x.termtools with "disabled: false" and permits the
// terminal_* tools without a question; DSH_SCENARIO_XHOOKS5_MODEL.
//
//dsh:scenario DH-E-XHOOKS-5
func TestPersonTakesControlOfAnAgentTerminal(t *testing.T) {
	scenario.Run(t, "DH-E-XHOOKS-5", scenario.Needs{Bin: true, OS: []string{"linux", "windows"}, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		layer := m5Input(t, svcReplayModel, "DSH_SCENARIO_XHOOKS5_LAYER", "a layer template over {endpoint} with the route and x.termtools on")
		route := m5Input(t, svcReplayModel, "DSH_SCENARIO_XHOOKS5_ROUTE", "the route the layer registers on the scripted endpoint")
		model := m5Input(t, svcReplayModel, "DSH_SCENARIO_XHOOKS5_MODEL", "a model of that route")
		drive := m5Chromium(t, s)
		m, layerFile := xhooks5Replay(t, s, layer)

		// One number marks everything this run types or starts.
		mark := strconv.FormatInt(time.Now().UnixNano(), 10)
		program := "86400." + mark
		start := "sleep " + program + " &"
		if runtime.GOOS == "windows" {
			start = `Start-Process -NoNewWindow powershell -ArgumentList '-NoProfile','-Command','Start-Sleep 86400 #` + program + `'`
		}
		// Both cleanups are registered before the host's stop, so they run after it,
		// the history's last: no shell of this run is left to write one.
		histories := xhooks5Histories(t)
		before, err := xhooks5ReadHistories(histories)
		if err != nil {
			t.Fatalf("reading the shell history before the run: %v", err)
		}
		s.Cleanup(func() {
			after, err := xhooks5ReadHistories(histories)
			if err != nil {
				t.Errorf("reading the shell history after the run: %v", err)
				return
			}
			for _, change := range xhooks5HistoryChanges(before, after, mark) {
				t.Error(change)
			}
		})
		s.Cleanup(func() {
			for _, pid := range serverPIDs(t, program) {
				t.Errorf("cleanup: the terminal's program (pid %d) outlived the host", pid)
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		})

		_, origin := m5Launch(t, s, drive, nil, layerFile)
		if err := drive.active(t).Viewport(1440, 900); err != nil {
			t.Fatal(err)
		}
		sid := xhooks5Session(t, m, drive, origin, s.Workspace, route, model)

		opened := xhooks5Results(t, m, drive, "Open a terminal.", scriptedCall{Name: "terminal_open", Args: map[string]any{"name": "build"}, Tag: "open"})["open"]
		id := xhooks5SessionID.FindStringSubmatch(opened.Text)
		if opened.Error || id == nil {
			t.Fatalf("terminal_open answered %s", opened.Text)
		}
		send := func(tag, line string) scriptedCall {
			return scriptedCall{Name: "terminal_send", Args: map[string]any{"sessionId": id[1], "text": line, "submit": true}, Tag: tag}
		}
		if r := xhooks5Results(t, m, drive, "Start the program.", send("start", start))["start"]; r.Error {
			t.Fatalf("starting the program: %s", r.Text)
		}
		if !pollUntil(xhooks5Page, 500*time.Millisecond, func() bool { return len(serverPIDs(t, program)) > 0 }) {
			t.Fatal("the terminal's program does not run")
		}

		// The person looks: a click into the terminal and scrolling take nothing.
		if err := drive.active(t).Navigate(origin + "/sessions/" + sid + "?side=" + neturl.QueryEscape("aterm:"+id[1])); err != nil {
			t.Fatal(err)
		}
		drive.awaitTrue(t, xhooks5Page, "the agent's terminal in its tab", `document.querySelector('`+xhooks5Tab+`') && `+xhooks5Island+`?.dataset.state === 'connected'`)
		if err := drive.active(t).Click(xhooks5Frame); err != nil {
			t.Fatalf("clicking into the terminal: %v", err)
		}
		var ok bool
		drive.eval(t, `(() => { const term = `+xhooks5Island+`.term; term.focus(); term.scrollToTop(); term.scrollToBottom(); return true; })()`, &ok)
		if r := xhooks5Results(t, m, drive, "Go on.", send("watched", "echo model-"+mark))["watched"]; r.Error || !strings.Contains(r.Text, "model-"+mark) {
			t.Fatalf("a watched terminal refused the model's send: %s", r.Text)
		}
		drive.awaitTrue(t, xhooks5Page, "control with the agent after a click and scrolling", xhooks5Island+`?.dataset.control === 'agent'`)

		// The person types: control is theirs.
		typed := "person-" + mark
		drive.eval(t, `(`+xhooks5Island+`.term.input(`+jsString("echo "+typed+"\r")+`, true), true)`, &ok)
		drive.awaitTrue(t, xhooks5Page, "the person in control after typing", xhooks5Island+`?.dataset.control === 'person'`)
		ref := map[string]any{"sessionId": id[1]}
		got := xhooks5Results(t, m, drive, "Go on.", send("send", "echo refused-"+mark),
			scriptedCall{Name: "terminal_read", Args: ref, Tag: "read"},
			scriptedCall{Name: "terminal_list", Args: map[string]any{}, Tag: "list"},
			scriptedCall{Name: "terminal_close", Args: ref, Tag: "close"})
		if r := got["send"]; !r.Error || !strings.Contains(r.Text, "terminal/person-control") {
			t.Errorf("the model's send answered %s, want terminal/person-control", r.Text)
		}
		if r := got["read"]; r.Error || !strings.Contains(r.Text, typed) || strings.Contains(r.Text, "refused-"+mark) {
			t.Errorf("terminal_read answered %s, want the screen with %s and without the refused text", r.Text, typed)
		}
		if r := got["list"]; r.Error || !strings.Contains(r.Text, `"person"`) {
			t.Errorf("terminal_list answered %s, want the person in control", r.Text)
		}
		if r := got["close"]; r.Error || !strings.Contains(r.Text, "released") {
			t.Errorf("terminal_close answered %s, want released", r.Text)
		}
		if len(serverPIDs(t, program)) == 0 {
			t.Error("the program ended when the model released the terminal")
		}
		t.Logf("evidence: terminal %s: send %q; close %q", id[1], got["send"].Text, got["close"].Text)

		// The terminal is the person's now, so they close it.
		drive.awaitTrue(t, xhooks5Page, "the tab's close button", `document.querySelector('`+xhooks5Tab+` .side-close')`)
		if err := drive.active(t).Click(xhooks5Tab + " .side-close"); err != nil {
			t.Fatalf("closing the terminal: %v", err)
		}
		// A busy terminal asks first: answer once per question, after htmx wired it.
		drive.awaitTrue(t, xhooks5Page, "the terminal closed", `(() => {
  const b = document.querySelector('#aside .side-busy-close');
  if (b) {
    b.dataset.seen ||= Date.now();
    if (!b.dataset.answered && Date.now() - b.dataset.seen > 500) { b.dataset.answered = '1'; b.click(); }
    return false;
  }
  return !document.querySelector('`+xhooks5Tab+`');
})()`)
		if !pollUntil(xhooks5Page, 500*time.Millisecond, func() bool { return len(serverPIDs(t, program)) == 0 }) {
			t.Errorf("processes of the terminal remain after the person closed it: %v", serverPIDs(t, program))
		}
	})
}

// xhooks5Replay is the replay model provider's preflight before the host starts:
// it starts the scripted endpoint and checks the layer over it with dsh itself.
// It returns the endpoint and the layer's file.
func xhooks5Replay(t *testing.T, s *scenario.S, layer string) (*scriptedModel, string) {
	t.Helper()
	if !strings.Contains(layer, "{endpoint}") {
		m5Preflight(t, svcReplayModel, errors.New("DSH_SCENARIO_XHOOKS5_LAYER does not name {endpoint}, so no route of it reaches the scripted endpoint"))
	}
	m, err := tryScriptedModel(t)
	m5Preflight(t, svcReplayModel, err)
	m5Preflight(t, svcReplayModel, scriptedModelAnswers(m.URL))
	file := writeLayer(t, expand(layer, map[string]string{"endpoint": m.URL}))
	dsh := func(home string, args ...string) string {
		r, err := tryDsh(t, 2*time.Minute, nil, s.Bin, append([]string{"--home", home, "config"}, args...)...)
		if err == nil && r.code != 0 {
			err = fmt.Errorf("dsh config %s refuses the layer (exit %d): %s", args[0], r.code, r.stderr)
		}
		m5Preflight(t, svcReplayModel, err)
		return r.stdout
	}
	dsh(s.TempDir(), "validate", "--profile", "web", file)
	// config show composes the layer of a home, so the file is one's user layer.
	home := s.TempDir()
	config := filepath.Join(home, "config")
	text, err := os.ReadFile(file)
	if err == nil {
		err = os.Mkdir(config, 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(config, "layer.yml"), text, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	m5Preflight(t, svcReplayModel, xhooks5Composed(dsh(home, "show", "web", "--json"), m.URL))
	return m, file
}

// scriptedModelAnswers asks the endpoint at url for its models and for one reply
// without tools, which consumes no scripted call.
func scriptedModelAnswers(url string) error {
	c := &http.Client{Timeout: 30 * time.Second}
	for _, ask := range []struct {
		path, want string
		do         func(url string) (*http.Response, error)
	}{
		{"/models", `"data"`, c.Get},
		{"/v1/messages", "message_stop", func(url string) (*http.Response, error) {
			return c.Post(url, "application/json", strings.NewReader(`{"messages":[]}`))
		}},
	} {
		resp, err := ask.do(url + ask.path)
		if err != nil {
			return fmt.Errorf("the scripted endpoint: %w", err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), ask.want) {
			return fmt.Errorf("the scripted endpoint answered %s with %s and no %s: %.200q (%v)", ask.path, resp.Status, ask.want, body, err)
		}
	}
	return nil
}

// xhooks5Composed reads `dsh config show --json`: why the composed tree cannot run the
// scenario on endpoint, nil when it can.
func xhooks5Composed(doc, endpoint string) error {
	var tree struct {
		Issues  []string `json:"issues"`
		Entries []struct {
			ID           string          `json:"id"`
			Name         string          `json:"name"`
			Disabled     bool            `json:"disabled"`
			DisabledExpr string          `json:"disabledExpr"`
			Config       json.RawMessage `json:"config"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(doc), &tree); err != nil {
		return fmt.Errorf("dsh config show --json: %w", err)
	}
	if len(tree.Issues) > 0 {
		return fmt.Errorf("the layer composes with issues: %s", strings.Join(tree.Issues, "; "))
	}
	off := map[string]bool{}
	for _, e := range tree.Entries {
		off[e.ID] = e.Disabled || e.DisabledExpr != ""
	}
	// An entry's id starts with those of its groups, and a disabled group
	// disables it.
	on := func(id string) bool {
		for i := range id + ":" {
			if (i == len(id) || id[i] == ':') && off[id[:i]] {
				return false
			}
		}
		return true
	}
	var tools, routed bool
	for _, e := range tree.Entries {
		if !on(e.ID) {
			continue
		}
		tools = tools || e.Name == "x.terminal.tools"
		routed = routed || strings.Contains(string(e.Config), endpoint)
	}
	switch {
	case !tools:
		return errors.New("the layer does not turn x.terminal.tools on")
	case !routed:
		return errors.New("no enabled entry of the layer uses the scripted endpoint")
	}
	return nil
}

// xhooks5Session is the last part of the replay model's preflight: a session on
// route and model whose first turn reaches the scripted endpoint.
func xhooks5Session(t *testing.T, m *scriptedModel, drive *chromium, origin, dir, route, model string) string {
	t.Helper()
	var sid string
	err := drive.tryEval(fmt.Sprintf(chromiumNewSessionOn, jsString(dir), jsString(route), jsString(model)), &sid)
	if err == nil && sid == "" {
		err = fmt.Errorf("the host refuses a session on route %q, model %q", route, model)
	}
	m5Preflight(t, svcReplayModel, err)
	drive.openSession(t, origin, sid)
	from := len(m.requests())
	drive.prompt(t, "Hello.")
	if !pollUntil(xhooks5Turn, 200*time.Millisecond, func() bool {
		for _, body := range m.requests()[from:] {
			if strings.Contains(body, `"tools"`) {
				return true
			}
		}
		return false
	}) {
		m5Preflight(t, svcReplayModel, fmt.Errorf("no turn on route %q, model %q reached the scripted endpoint within %s", route, model, xhooks5Turn))
	}
	return sid
}

// xhooks5Results scripts calls, sends prompt from the page and returns each
// call's result as the model received it, by its tag.
func xhooks5Results(t *testing.T, m *scriptedModel, drive *chromium, prompt string, calls ...scriptedCall) map[string]connectResult {
	t.Helper()
	from := len(m.requests())
	m.script(calls...)
	drive.prompt(t, prompt)
	out := map[string]connectResult{}
	if !pollUntil(xhooks5Turn, 200*time.Millisecond, func() bool {
		for _, body := range m.requests()[from:] {
			for tag, r := range connectResults(t, m, body) {
				out[tag] = r
			}
		}
		for _, c := range calls {
			if _, ok := out[c.Tag]; !ok {
				return false
			}
		}
		return true
	}) {
		t.Fatalf("%q: the model received %d results within %s, want those of %d calls", prompt, len(out), xhooks5Turn, len(calls))
	}
	return out
}

// xhooks5Histories are the history files of the person's shells: bash, and
// PowerShell's PSReadLine on Windows.
func xhooks5Histories(t *testing.T) []string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{filepath.Join(home, ".bash_history")}
	if runtime.GOOS == "windows" {
		config, err := os.UserConfigDir()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.Join(config, "Microsoft", "Windows", "PowerShell", "PSReadLine", "ConsoleHost_history.txt"))
	}
	return out
}

// xhooks5ReadHistories reads the history files that exist; a missing one has no
// entry, which tells it from an empty one.
func xhooks5ReadHistories(paths []string) (map[string]string, error) {
	out := map[string]string{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[path] = string(data)
	}
	return out, nil
}

// xhooks5HistoryChanges names each history file created, changed or removed
// between two readings, and says whether it now holds this run's mark. It never
// quotes a file: a history can hold secrets.
func xhooks5HistoryChanges(before, after map[string]string, mark string) []string {
	var out []string
	for path, now := range after {
		was, existed := before[path]
		if existed && was == now {
			continue
		}
		what := "changed"
		if !existed {
			what = "was created"
		}
		out = append(out, fmt.Sprintf("the shell history %s %s during the run (%d to %d bytes; holds a command of this run: %t)", path, what, len(was), len(now), strings.Contains(now, mark)))
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			out = append(out, fmt.Sprintf("the shell history %s was removed during the run", path))
		}
	}
	return out
}
