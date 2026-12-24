//go:build scenario

package scenarios

import (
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
// command, and the close reports released while the program keeps running. No
// typed command reaches the person's shell history file.
// Preflight (TEC-3): the replay model's layer and browser.Require's checks; an
// input the run lacks records "dropped (environment unavailable: <service>)"
// (D-M5-5), a failing preflight "fail (preflight: <service>)".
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
		m := startScriptedModel(t)

		// One number marks everything this run types or starts.
		mark := strconv.FormatInt(time.Now().UnixNano(), 10)
		program := "86400." + mark
		start := "sleep " + program + " &"
		if runtime.GOOS == "windows" {
			start = `Start-Process -NoNewWindow powershell -ArgumentList '-NoProfile','-Command','Start-Sleep 86400 #` + program + `'`
		}
		// Registered before the host's stop, so it runs after it.
		s.Cleanup(func() {
			for _, pid := range serverPIDs(t, program) {
				t.Errorf("cleanup: the terminal's program (pid %d) outlived the host", pid)
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		})

		_, origin := m5Launch(t, s, drive, nil, writeLayer(t, expand(layer, map[string]string{"endpoint": m.URL})))
		if err := drive.active(t).Viewport(1440, 900); err != nil {
			t.Fatal(err)
		}
		sid := drive.newSessionOn(t, origin, s.Workspace, route, model)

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
		for _, path := range xhooks5Histories(t) {
			if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), mark) {
				t.Errorf("the shell history %s holds a command typed into the agent's terminal", path)
			} else if err != nil && !os.IsNotExist(err) {
				t.Errorf("reading the shell history: %v", err)
			}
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
