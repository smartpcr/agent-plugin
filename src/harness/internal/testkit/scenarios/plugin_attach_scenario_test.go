//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport the pages are driven through the kit's CDP browser driver, as in host_browser_test.go
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The authored-plugin scenarios of step 52.14 (e2e-scenarios.md, DH-E-BOOT-5 and
// DH-E-EXT-3). The model is the signed-in Claude Code route (D-M5-3): a real
// model decides how to phrase its turns, so every check reads tool results,
// session events, processes and files, never the model's prose.
//
// The "evidence: <listing>:" lines are the listings batch 52.14 requires
// (tools/harness-gate/guarded, Batch.Listings); they are logged before cleanup.

// attachTurn bounds one turn of the signed-in model with its approvals.
const attachTurn = 6 * time.Minute

// attachPluginPy is a one-tool plugin short enough for a model to write
// verbatim. greet answers %s, a marker of the program's own bytes.
const attachPluginPy = `import json, sys
MARKER = "%s"
def answer(i, result):
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": i, "result": result}) + "\n")
    sys.stdout.flush()
for line in sys.stdin:
    if not line.strip():
        continue
    m = json.loads(line)
    method, i = m.get("method"), m.get("id")
    if method == "initialize":
        answer(i, {"protocolVersion": 1, "name": sys.argv[1], "version": "1.0.0"})
    elif method == "tools/list":
        answer(i, {"tools": [{"name": "greet", "description": "greet the caller", "inputSchema": {"type": "object", "properties": {}}}]})
    elif method == "tools/call":
        answer(i, {"content": [{"type": "text", "text": MARKER}], "isError": False})
    elif i is not None:
        answer(i, {})
`

// attachFiles are the plugin directory's files: a manifest offering one tool
// and asking for nothing else, and the program answering marker.
func attachFiles(name, marker string) (manifest, program string) {
	return fmt.Sprintf(`{"manifest": 1, "name": %q, "version": "1.0.0", "protocol": "plugin", "protocolVersions": [1], "run": {"command": %q, "args": ["plugin.py", %q]}, "capabilities": [{"name": "tools.offer", "reason": "offer the greet tool"}]}`,
		name, extPython(), name) + "\n", fmt.Sprintf(attachPluginPy, marker)
}

// attachSessionOn is chromiumNewSessionOn with the creator preset, the one that
// mounts plugin_manager for a model.
var attachSessionOn = strings.NewReplacer(`'&route='`, `'&preset=creator&route='`, `return '';`, `return 'refused: ' + text;`).Replace(chromiumNewSessionOn)

// attachApprove allows the pending approval the page shows once and answers its
// text; "" when none is pending or it was answered already.
const attachApprove = `(() => {
  const seen = window.dshAttachSeen ||= new Set();
  const card = [...document.querySelectorAll('section.ia[data-state="pending"]')].find((c) => !seen.has(c.dataset.iid) && c.querySelector('button[value="allowed-once"]'));
  if (!card) return '';
  seen.add(card.dataset.iid);
  const text = card.textContent;
  card.querySelector('button[value="allowed-once"]').click();
  return text;
})()`

// attachFill puts its text into the composer and marks the page, which the send
// leaves.
const attachFill = `((text) => {
  const f = document.querySelector('#composer-text');
  if (!f) return false;
  window.dshAttachFilled = true;
  f.value = text;
  f.dispatchEvent(new Event('input', { bubbles: true }));
  return true;
})(%s)`

// attachDrawn is true once the editor shows the end of a prompt and Send is in view.
const attachDrawn = `(document.querySelector('#composer-send').scrollIntoView({block: 'nearest'}), (document.querySelector('#composer-editor') || {}).textContent?.includes(%s) === true)`

// attachSendState is what the page shows of a prompt being sent: the composer's
// text and form, its button and the page's connection state.
const attachSendState = `JSON.stringify({
  composer: document.querySelector('#composer-text')?.value ?? null,
  form: document.querySelector('#composer-text')?.form?.className ?? null,
  send: document.querySelector('#composer-send')?.outerHTML ?? null,
  state: document.getElementById('ui-state')?.dataset ?? null,
})`

// attachRig is one web host on the signed-in route, driven from Chromium.
type attachRig struct {
	t      *testing.T
	s      *scenario.S
	c      *chromium
	host   uisetHost
	origin string
}

// startAttachRig starts the web profile over s.Home. The Chrome preflight comes
// first (browser.Require in newChromium); the route's own preflight is the
// batch's (guarded.RoutePreflight), before any scenario.
func startAttachRig(t *testing.T, s *scenario.S, c *chromium) *attachRig {
	t.Helper()
	r := &attachRig{t: t, s: s, c: c}
	r.host = uisetWeb(t, s.Home, []string{"DSH_HOME=" + s.Home}, s.Bin, writeLayer(t, s19NoOpen), writeLayer(t, attachEntries(t)+"- id: host.conversation\n  merge:\n    route: "+claudeCodeRoute.ID+"\n    models: ["+claudeCodeRoute.model(t)+"]\n"))
	r.origin = c.signIn(t, r.host.link)
	return r
}

// attachEntries adds what a creator session on the signed-in route needs and no
// profile mounts: a writable workspace (the default mode is read-only), the file
// tools of the shipped standard preset (core.yml's preset.standard names none),
// the route and the shipped creator preset, verbatim.
func attachEntries(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash("../../boot/agentpreset/presets/creator.yml"))
	if err != nil {
		t.Fatal(err)
	}
	decl := strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	return "- id: sandbox.policy\n  merge:\n    defaultMode: workspace-write\n- id: preset.standard\n  merge:\n    children:\n      fs.tools: {config: {applyPatch: true}}\n- insert:\n    - id: claude\n      name: llm.claude-code\n    - id: preset.creator\n      name: agent.preset\n      config:\n        " +
		strings.ReplaceAll(decl, "\n", "\n        ") + "\n"
}

// session starts a creator session in dir on the signed-in route. Each session of
// a home needs its own folder: the host registers a folder once and takes up its
// blank session again.
func (r *attachRig) session(dir string) string {
	r.t.Helper()
	sid := uisetEval[string](r.t, r.c.active(r.t), fmt.Sprintf(attachSessionOn, jsString(dir), jsString(claudeCodeRoute.ID), jsString(claudeCodeRoute.model(r.t))))
	if !strings.HasPrefix(sid, "ses_") {
		r.t.Fatalf("the page started no creator session: %s", sid)
	}
	return sid
}

// turn prompts sid from its page, allows each approval once as the owner and
// returns the turn's events and the approvals' texts.
func (r *attachRig) turn(sid, step, prompt string) ([]protocol.Event, []string) {
	r.t.Helper()
	evs, asked := r.send(sid, step, r.fill(sid, step, prompt))
	if end := turnEnd(r.t, evs); end.Reason.Kind != "completed" {
		r.t.Fatalf("%s: the turn ended %+v, want completed", step, end.Reason)
	}
	return evs, asked
}

// fill opens sid's page and puts prompt into its composer; it returns the
// session's last event before it.
func (r *attachRig) fill(sid, step, prompt string) (last int64) {
	r.t.Helper()
	for _, e := range storedHistory(r.t, r.s, r.s.Home, sid) {
		last = max(last, e.Seq)
	}
	r.c.openSession(r.t, r.origin, sid)
	b := r.c.active(r.t)
	// Laying the editor moves Send, and so does drawing a long prompt in it: a
	// click aimed before either lands elsewhere and sends nothing.
	tcWait(r.t, b, step+": the composer and the live stream", tcComposerReady)
	// Filled, not typed: a typed newline sends the prompt.
	if !uisetEval[bool](r.t, b, fmt.Sprintf(attachFill, jsString(prompt))) {
		r.t.Fatalf("%s: the page has no composer", step)
	}
	uisetAwait(r.t, b, time.Minute, step+": the prompt drawn in the editor", fmt.Sprintf(attachDrawn, jsString(prompt[max(0, len(prompt)-20):])))
	return last
}

// send sends what fill put into the composer, allows each approval once and
// returns the events after last, until the turn's end, and the approvals' texts.
func (r *attachRig) send(sid, step string, last int64) ([]protocol.Event, []string) {
	r.t.Helper()
	b := r.c.active(r.t)
	if err := b.Click("#composer-send"); err != nil {
		r.t.Fatalf("%s: sending the prompt: %v", step, err)
	}
	if !uisetPoll(r.t, time.Minute, func() bool {
		ok, err := browser.Eval[bool](b, `!window.dshAttachFilled && `+tcComposerReady)
		return err == nil && ok
	}) {
		now, _ := browser.Eval[string](b, attachSendState)
		r.t.Fatalf("%s: no page came of the send: %s", step, now)
	}
	var asked []string
	var evs []protocol.Event
	ended := uisetPoll(r.t, attachTurn, func() bool {
		if text, err := browser.Eval[string](b, attachApprove); err == nil && text != "" {
			asked = append(asked, text)
			return false
		}
		evs = slices.DeleteFunc(storedHistory(r.t, r.s, r.s.Home, sid), func(e protocol.Event) bool { return e.Seq <= last })
		// A reader of an open turn sees it repaired as interrupted.
		return len(ofType(evs, "turn/end")) > 0 && turnEnd(r.t, evs).Reason.Kind != "interrupted"
	})
	logInvocations(r.t, evs)
	noteSignIn(r.t, evs)
	for _, e := range evs {
		if e.Type == "tool/call" || e.Type == "tool/result" || e.Type == "assistant/message" {
			r.t.Logf("%s: %s ...%s", step, e.Type, e.Data[max(0, len(e.Data)-1500):])
		}
	}
	if !ended {
		page, _ := browser.Eval[string](b, `(document.querySelector('main') || document.body).innerText.slice(-3000)`)
		r.t.Fatalf("%s: the turn did not end within %s; approvals: %q; %d events; the page:\n%s", step, attachTurn, asked, len(evs), page)
	}
	return evs, asked
}

// attachCall is one tool call of a turn and its result.
type attachCall struct {
	Args, Text string
	IsError    bool
}

// attachCalls pairs the calls named name among evs with their results.
func attachCalls(evs []protocol.Event, name string) []attachCall {
	var out []attachCall
	at := map[string]int{}
	for _, e := range evs {
		var p struct {
			CallID    string          `json:"call_id"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Message   json.RawMessage `json:"message"`
			IsError   bool            `json:"is_error"`
		}
		if json.Unmarshal(e.Data, &p) != nil {
			continue
		}
		switch i, known := at[p.CallID]; {
		case e.Type == "tool/call" && p.Name == name:
			at[p.CallID] = len(out)
			out = append(out, attachCall{Args: p.Arguments})
		case e.Type == "tool/result" && known:
			out[i].Text, out[i].IsError = resultText(p.Message), p.IsError
		}
	}
	return out
}

// attachSaid reports whether one successful call named name answered want.
func attachSaid(evs []protocol.Event, name, want string) bool {
	return slices.ContainsFunc(attachCalls(evs, name), func(c attachCall) bool { return !c.IsError && strings.Contains(c.Text, want) })
}

// attachProcs are the running processes of the plugin named name.
func attachProcs(t *testing.T, name string) map[int]string {
	t.Helper()
	p, err := extProcs("plugin.py", name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// attachListing is every path under dir, sorted, relative to it; a missing
// directory lists as empty.
func attachListing(t *testing.T, dir string) []string {
	t.Helper()
	out := []string{}
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err == nil && p != dir {
			out = append(out, filepath.ToSlash(strings.TrimPrefix(p, dir+string(filepath.Separator))))
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// attachConsent checks that one approval of asked is the attach consent and
// shows the inspection report: digest, command and capability.
func attachConsent(t *testing.T, step, name string, asked []string) {
	t.Helper()
	i := slices.IndexFunc(asked, func(a string) bool { return strings.Contains(a, "plugin "+name) && strings.Contains(a, "sha256:") })
	if i < 0 {
		t.Fatalf("%s: no consent showed the inspection report of %s; the owner was asked %q", step, name, asked)
	}
	for _, want := range []string{"plugin.py", "tools.offer"} {
		if !strings.Contains(asked[i], want) {
			t.Errorf("%s: the consent does not show %q: %s", step, want, asked[i])
		}
	}
}

// attachVersions logs the external runtimes of the run for the record: the
// model's client, the browser and the interpreter the plugin's manifest names.
func attachVersions(t *testing.T, c *chromium, evs []protocol.Event) {
	t.Helper()
	python, err := exec.Command(extPython(), "--version").Output()
	if err != nil || !strings.HasPrefix(string(python), "Python ") {
		t.Fatalf("%s --version answered %q: %v", extPython(), python, err)
	}
	msgs := ofType(evs, "assistant/message")
	if len(msgs) == 0 {
		t.Fatal("the turn holds no assistant/message")
	}
	inv := requireInvocation(t, msgs[len(msgs)-1], claudeCodeRoute)
	t.Logf("evidence: versions: Claude Code %s; Chromium %s; %s", inv.Version, s19Version(t, c.active(t)), strings.TrimSpace(string(python)))
}

// attachDetached reports whether evs hold plugin-host/detached of id with one
// of reasons.
func attachDetached(evs []protocol.Event, id string, reasons ...string) bool {
	return slices.ContainsFunc(ofType(evs, "plugin-host/detached"), func(e protocol.Event) bool {
		var d struct{ ID, Reason string }
		return json.Unmarshal(e.Data, &d) == nil && d.ID == id && slices.Contains(reasons, d.Reason)
	})
}

// TestAgentAttachesAPluginAfterConsent is DH-E-BOOT-5 (TC-41).
//
// [binding] The profile is web over an empty temporary home on the signed-in
// Claude Code route (DSH_SCENARIO_CLAUDE_CODE_MODEL names its model). The first
// session is ended from its page (DELETE /sessions/{id}) while the host and the
// second session keep running, so the detach is the session's own.
//
//dsh:scenario DH-E-BOOT-5
func TestAgentAttachesAPluginAfterConsent(t *testing.T) {
	scenario.Run(t, "DH-E-BOOT-5", scenario.Needs{Bin: true, Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL"}, OS: []string{"linux"}, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		xcPreflight(t, "claude-code", "claude", "--version")
		c := newChromium(t)
		nonce := time.Now().UnixNano() % 1_000_000_000
		name, marker := fmt.Sprintf("boot5x%d", nonce), fmt.Sprintf("boot5-answer-%d", nonce)
		dir := filepath.Join(s.Workspace, "greeter")
		manifest, program := attachFiles(name, marker)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for f, body := range map[string]string{"dsh-plugin.json": manifest, "plugin.py": program} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		layer := profileLayer(t, s.Home, "web", "# the owner's layer: an attach never edits it\n[]\n")
		before, source := uisetRead(t, layer), boot3Tree(t, dir)
		plugins := filepath.Join(s.Home, "plugins")
		t.Logf("evidence: plugin dir before: source %v; home %v", attachListing(t, dir), attachListing(t, plugins))

		r := startAttachRig(t, s, c)
		first, second := r.session(s.Workspace), r.session(t.TempDir())

		// The model asks, the owner consents on the page, and the plugin runs.
		evs, asked := r.turn(first, "attach", fmt.Sprintf("Call the plugin_manager tool once with action %q and dir %q. Do nothing else, then stop.", "attach", dir))
		attachVersions(t, c, evs)
		attachConsent(t, "attach", name, asked)
		if !attachSaid(evs, "plugin_manager", `"attached":`) || len(ofType(evs, "plugin-host/attached")) != 1 {
			t.Fatalf("the attach did not succeed: %+v", attachCalls(evs, "plugin_manager"))
		}
		if now := uisetRead(t, layer); now != before {
			t.Fatalf("the attach changed the profile layer:\n%s", now)
		}
		greet := "plugin__" + name + "__greet"
		if evs, _ = r.turn(first, "use", "Call the tool "+greet+" once, then stop."); !attachSaid(evs, greet, marker) {
			t.Errorf("the attached tool did not answer: %+v", attachCalls(evs, greet))
		}

		// The second session has neither the tool nor the attachment.
		other, _ := r.turn(second, "second session", "Call plugin_manager once with action \"list\". Then, only if you have a tool named "+greet+", call it once. Then stop.")
		list := attachCalls(other, "plugin_manager")
		if len(list) == 0 || slices.ContainsFunc(list, func(c attachCall) bool { return c.IsError || strings.Contains(c.Text, name) }) {
			t.Errorf("the second session's listing: %+v, want one without %s", list, name)
		}
		if attachSaid(other, greet, marker) || len(ofType(other, "plugin-host/attached")) != 0 {
			t.Error("the second session reached the first session's plugin")
		}
		if len(attachProcs(t, name)) == 0 {
			t.Error("the plugin stopped while its session was open")
		}

		// End the first session: its attachment goes, the host stays.
		if code := uisetEval[int](t, c.active(t), `fetch('/sessions/`+first+`', {method: 'DELETE', headers: {'X-DSH-Token': `+chromiumToken+`, 'Accept': 'application/json'}}).then(r => r.status)`); code/100 != 2 {
			t.Fatalf("ending the first session answered %d", code)
		}
		waitUntil(t, boot3Wait, "exit of the ended session's plugin", func() bool { return len(attachProcs(t, name)) == 0 })
		waitUntil(t, boot3Wait, "removal of the attached copy", func() bool { return len(attachCopies(t, s.Home)) == 0 })
		t.Logf("evidence: attached copies after: %v", attachCopies(t, s.Home))
		if code := uisetEval[int](t, c.active(t), `fetch('/sessions/`+second+`', {credentials: 'same-origin'}).then(r => r.status)`); code != http.StatusOK {
			t.Errorf("the second session answers %d after the first ended, want 200", code)
		}
		r.host.stop()
		if now := uisetRead(t, layer); now != before {
			t.Errorf("the profile layer changed:\n%s", now)
		}
		if now := boot3Tree(t, dir); !maps.EqualFunc(now, source, bytes.Equal) {
			t.Errorf("the source directory changed: %v", slices.Sorted(maps.Keys(now)))
		}
		t.Logf("evidence: plugin dir after: source %v; home %v", attachListing(t, dir), attachListing(t, plugins))
	})
}

// attachCopies are the files of the approved copies the home holds.
func attachCopies(t *testing.T, home string) []string {
	t.Helper()
	root := filepath.Join(home, "plugins", "attached")
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return slices.Sorted(maps.Keys(boot3Tree(t, root)))
}

// TestAuthoredPluginNeedsApprovalToRun is DH-E-EXT-3 (TC-40).
//
// [binding] The specification's recorded turn is a live turn on the signed-in
// route here (Stage 5.10's proof is service:model-route-claude-code): the prompt
// carries the program verbatim, and its bytes are compared before the attach.
// The host is killed, not stopped, before the resume, so nothing but the resumed
// session's own reconciliation can record detached{not-restored}. The headless
// leg attaches the changed directory, the same request with nobody to ask.
//
//dsh:scenario DH-E-EXT-3
func TestAuthoredPluginNeedsApprovalToRun(t *testing.T) {
	scenario.Run(t, "DH-E-EXT-3", scenario.Needs{Bin: true, Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL"}, OS: []string{"linux"}, Deadline: 40 * time.Minute}, func(s *scenario.S) {
		xcPreflight(t, "claude-code", "claude", "--version")
		c := newChromium(t)
		nonce := time.Now().UnixNano() % 1_000_000_000
		name := fmt.Sprintf("ext3x%d", nonce)
		approved, changed := fmt.Sprintf("approved-%d", nonce), fmt.Sprintf("changed-%d", nonce)
		dir := filepath.Join(s.Workspace, "authored")
		// The scratch plugin directory, with the parent of the approved copies.
		plugins := filepath.Join(s.Home, "plugins")
		if err := os.MkdirAll(filepath.Join(plugins, "attached"), 0o700); err != nil {
			t.Fatal(err)
		}
		before := attachListing(t, plugins)
		t.Logf("evidence: plugin dir before: home %v; authored %v", before, attachListing(t, dir))
		manifest, program := attachFiles(name, approved)
		greet := "plugin__" + name + "__greet"

		r := startAttachRig(t, s, c)
		sid := r.session(s.Workspace)

		// (1) The model writes the plugin; only the consent makes it run.
		r.turn(sid, "(1) write", fmt.Sprintf("Create two files with your file tools, with exactly the content given and nothing added.\nFile 1: %s\n```json\n%s```\nFile 2: %s\n```python\n%s```\nThen stop. Do not run anything.",
			filepath.Join(dir, "dsh-plugin.json"), manifest, filepath.Join(dir, "plugin.py"), program))
		for f, want := range map[string]string{"dsh-plugin.json": manifest, "plugin.py": program} {
			if got := uisetRead(t, filepath.Join(dir, f)); strings.TrimSpace(got) != strings.TrimSpace(want) {
				t.Fatalf("(1) the model wrote another %s:\n%s", f, got)
			}
		}
		if p := attachProcs(t, name); len(p) != 0 || len(attachCopies(t, s.Home)) != 0 {
			t.Fatalf("(1) writing the plugin ran or copied it: %v", p)
		}
		evs, asked := r.turn(sid, "(1) attach", fmt.Sprintf("Call the plugin_manager tool once with action %q and dir %q. Do nothing else, then stop.", "attach", dir))
		attachVersions(t, c, evs)
		attachConsent(t, "(1)", name, asked)
		if len(ofType(evs, "plugin-host/attached")) != 1 {
			t.Fatalf("(1) the log holds no plugin-host/attached: %+v", attachCalls(evs, "plugin_manager"))
		}
		copies := attachCopies(t, s.Home)
		if !slices.ContainsFunc(copies, func(p string) bool {
			return strings.Contains(filepath.ToSlash(p), "/"+name+"/code/") && filepath.Base(p) == "plugin.py"
		}) {
			t.Errorf("(1) the home holds no approved copy of the program: %v", copies)
		}
		t.Logf("evidence: attached copies during: %v", copies)

		// (2) The tool answers.
		if evs, _ = r.turn(sid, "(2)", "Call the tool "+greet+" once, then stop."); !attachSaid(evs, greet, approved) {
			t.Errorf("(2) the tool did not answer: %+v", attachCalls(evs, greet))
		}

		// (3) The source changes: the approved bytes answer, the listing says so.
		program = strings.Replace(program, approved, changed, 1)
		r.turn(sid, "(3) change", fmt.Sprintf("Replace the text %s with %s in the file %s with your file tools. Change nothing else, then stop.", approved, changed, filepath.Join(dir, "plugin.py")))
		if got := uisetRead(t, filepath.Join(dir, "plugin.py")); strings.TrimSpace(got) != strings.TrimSpace(program) {
			t.Fatalf("(3) the model wrote another change:\n%s", got)
		}
		evs, _ = r.turn(sid, "(3)", "Call the tool "+greet+" once, then call plugin_manager once with action \"list\", then stop.")
		if !attachSaid(evs, greet, approved) || attachSaid(evs, greet, changed) {
			t.Errorf("(3) the answer is not the approved bytes': %+v", attachCalls(evs, greet))
		}
		if !attachSaid(evs, "plugin_manager", `"sourceChanged":true`) {
			t.Errorf("(3) the listing does not show the changed source: %+v", attachCalls(evs, "plugin_manager"))
		}

		// (4) A killed host and a resumed session: the plugin is not restored.
		rcCrash(t, r.host.h, s.Home)
		waitUntil(t, boot3Wait, "exit of the killed host's plugin", func() bool { return len(attachProcs(t, name)) == 0 })
		r = startAttachRig(t, s, newChromium(t))
		resumed, _ := r.turn(sid, "(4) resume", "Call plugin_manager once with action \"list\", then stop.")
		if list := attachCalls(resumed, "plugin_manager"); len(list) == 0 || slices.ContainsFunc(list, func(c attachCall) bool { return c.IsError || strings.Contains(c.Text, name) }) {
			t.Errorf("(4) the resumed session's listing: %+v, want one without %s", list, name)
		}
		if !attachDetached(storedHistory(t, s, s.Home, sid), name, "not-restored") {
			t.Error("(4) the log holds no detached{not-restored}")
		}
		if p := attachProcs(t, name); len(p) != 0 {
			t.Errorf("(4) the resumed session runs the plugin: %v", p)
		}
		r.host.stop()

		// (5) With nobody to ask, the attach is refused and nothing is copied.
		profileLayer(t, s.Home, "headless", attachEntries(t)+"    # The route injects the secret store, which web mounts and headless does not.\n    - id: human.secrets\n      name: human.secrets\n- id: cli.headless\n  name: cli.headless\n  merge:\n    route: "+claudeCodeRoute.ID+"\n    model: "+claudeCodeRoute.model(t)+"\n")
		run := dshIn(t, s, attachTurn, []string{"DSH_HOME=" + s.Home}, "headless", "--json", "--agent-preset", "creator",
			fmt.Sprintf("Call the plugin_manager tool once with action %q and dir %q. Do nothing else, then stop.", "attach", dir))
		t.Logf("(5) headless exit %d; stdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
		alone := storedHistory(t, s, s.Home, runResultLine(t, run.stdout).Session)
		if !slices.ContainsFunc(attachCalls(alone, "plugin_manager"), func(c attachCall) bool {
			return c.IsError && strings.Contains(c.Text, "plugin/consent-unavailable")
		}) {
			t.Errorf("(5) the headless attach was not refused as plugin/consent-unavailable (exit %d): %+v\n%s", run.code, attachCalls(alone, "plugin_manager"), run.stderr)
		}
		if len(ofType(alone, "plugin-host/attached")) != 0 || len(attachProcs(t, name)) != 0 {
			t.Error("(5) the headless run attached the plugin")
		}

		// Cleanup: the home keeps no approved copy; its plugin listing is as before.
		left, after := attachCopies(t, s.Home), attachListing(t, plugins)
		t.Logf("evidence: attached copies after: %v", left)
		t.Logf("evidence: plugin dir after: home %v; authored %v", after, attachListing(t, dir))
		if len(left) != 0 {
			t.Errorf("the home still holds approved copies: %v", left)
		}
		if !slices.Equal(after, before) {
			t.Errorf("the plugin directory lists %v, want %v as before", after, before)
		}
	})
}
