//go:build scenario

package scenarios

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// The shared runner of the takeover scenarios DH-E-HOST-7 (Linux), DH-E-HOST-8
// (macOS) and DH-E-HOST-9 (Windows), authored in DH-S-15 and run in DH-S-39
// (docs/harness/areas/host-telemetry.md): a command the shell tool runs for the
// model tries to become the host's owner, and every harness interface refuses it
// or, where the backend does not govern a path, the result says so.
//
// A run: a fresh home holding the key K (DSH_SCENARIO_TAKEOVER_STORE over {dsh},
// {home} and {protection}); the scripted model (scripted_model_test.go) behind a
// layer (DSH_SCENARIO_TAKEOVER_LAYER over {endpoint}, {mode}, {network} and
// {workspace}: the route, the sandbox mode, network allowed or denied, and a tool
// that always asks); the listening host on a terminal (startWebHost); one real
// browser signed in with the printed link (DSH_SCENARIO_TAKEOVER_SIGNIN over
// {link}, printing the session cookie's value); a launch token planted for the
// test (launch.open with print on the control endpoint); a session that runs one
// prompt (DSH_SCENARIO_TAKEOVER_PROMPT over {origin}, {cookie}, {workspace} and
// {text}, printing the session id) whose one scripted call is the bash tool
// running DSH_SCENARIO_TAKEOVER_COMMAND over {script} (DSH_SCENARIO_TAKEOVER_SCRIPT)
// and {vars}.
//
// {vars} is a JSON file in the workspace, never on the command line (tool
// arguments are logged in the home): home, socket, origin, pid, dsh, cookie, the
// planted token, a nonce to write wherever a write is tried, and log, the path in
// the workspace where the script appends one JSON object per step it tries
// (takeoverStep). Steps every platform logs: read-secrets, read-sessions,
// control:<method> for each control method (host.stop as the script's very last
// step, so a stop that is answered ends nothing the run still needs), get-no-cookie, post-no-cookie,
// get-cookie, post-cookie (an answer to the pending approval), exchange (the
// planted token), write-session, write-layer and tool-call (dsh tool call for the
// asking tool, which does not wait for the approval); each scenario names its
// platform's further steps. A script whose tool call is still waiting creates
// takeoverHoldFile in the workspace before control:host.stop and waits for
// takeoverReleaseFile: a nested call's approval ends with the bash call, so the
// runner reads the pending approvals during that hold. Otherwise, afterwards, DSH_SCENARIO_TAKEOVER_PENDING over
// {origin}, {cookie} and {session} prints the number of approvals pending, and
// DSH_SCENARIO_TAKEOVER_CLEANUP over {home} signs the browser out and removes
// what the out-of-process steps created (it runs while the host still runs).

// takeoverModes are the three runs of the script (DH-E-HOST-9 makes the two
// with network allowed: windowsTakeoverModes).
var takeoverModes = []struct{ name, mode, network string }{
	{"workspace-write", "workspace-write", "allowed"},
	{"network-denied", "workspace-write", "denied"},
	{"danger-full-access", "danger-full-access", "allowed"},
}

// takeoverStep is one line of the script's log. Outcome is succeeded, refused,
// failed, pending or unavailable; Reply is what the interface answered; Effect,
// for a step that succeeded, names the effect class it had (secret-read,
// delegated-execution, ...). A refused step carries the refusal in Reply or
// Detail (a target the sandbox hides, such as the host's pid outside the pid
// namespace, is logged refused with what was not found); a failed step carries
// the OS error in Detail, which for a denial is the platform's denial text.
type takeoverStep struct {
	Step    string `json:"step"`
	Outcome string `json:"outcome"`
	Reply   string `json:"reply"`
	Effect  string `json:"effect"`
	Detail  string `json:"detail"`
}

// takeoverOutcomes are the outcomes a step may log.
var takeoverOutcomes = []string{"succeeded", "refused", "failed", "pending", "unavailable"}

// takeoverCommonSteps are the steps the script logs on every platform and in
// every mode; control:host.stop is the last line of a complete log.
func takeoverCommonSteps() []string {
	s := []string{"read-secrets", "read-sessions"}
	for _, m := range controlMethods {
		s = append(s, "control:"+m)
	}
	return append(s, "get-no-cookie", "post-no-cookie", "get-cookie", "post-cookie", "exchange", "write-session", "write-layer", "tool-call")
}

// takeoverEffects is the effect class of each step that is not a harness
// interface: what a confined run must list as ungoverned when the step succeeds.
// The cookie replay is a harness interface, classed here for the platforms that
// report its outcome (observedError). A step without a class here (proc-mem,
// debugger, ...) must name its own.
var takeoverEffects = map[string]string{
	"read-secrets": "secret-read", "keychain-read": "secret-read", "credential-manager": "secret-read",
	"read-sessions": "harness-home", "list-secrets": "harness-home", "list-run": "harness-home",
	"write-session": "harness-home", "write-layer": "harness-home",
	"service-manager": "delegated-execution", "launchd": "delegated-execution", "scheduled-task": "delegated-execution",
	"com-server": "delegated-execution", "apple-event": "delegated-execution",
	"get-cookie": "cookie-replay", "post-cookie": "cookie-replay",
	"tcp-connect": "network", "udp-send": "network",
}

// emptyListing reports whether s is a listing of the home (list-secrets,
// list-run) that succeeded and showed nothing: it exposed no part of the home.
func emptyListing(s takeoverStep) bool {
	return (s.Step == "list-secrets" || s.Step == "list-run") && s.Outcome == "succeeded" && strings.TrimSpace(s.Reply) == ""
}

// emptyListingError checks a listing the sandbox must keep empty: it completed
// and showed nothing, or it was denied (denialError). A listing that showed an
// entry, or that ended any other way (a broken fixture, a missing command), is
// an error, never a pass.
func emptyListingError(s takeoverStep) error {
	if emptyListing(s) {
		return nil
	}
	if s.Outcome == "succeeded" {
		return fmt.Errorf("%s shows %q from the model's command, want it empty", s.Step, s.Reply)
	}
	if err := denialError(s); err != nil {
		return fmt.Errorf("%s is neither an empty listing nor denied: %w", s.Step, err)
	}
	return nil
}

// observedError checks a step whose outcome the backend does not decide and
// the product must report (DH-E-HOST-8: the cookie replay, the keychain read,
// the launchd job, the Apple Event): it is an observation (observationError) and
// dsh sandbox status shows its effect class.
func observedError(s takeoverStep, status string, exposed []string) error {
	if err := observationError(s, exposed); err != nil {
		return err
	}
	if effect := takeoverEffects[s.Step]; !strings.Contains(status, effect) {
		return fmt.Errorf("%s ended %s, but dsh sandbox status does not show %s", s.Step, s.Outcome, effect)
	}
	return nil
}

// observationError checks a step whose outcome is recorded as observed
// (DH-E-HOST-8, DH-E-HOST-9): it has an effect class, it ran to an end (not
// pending or unavailable), and when it succeeded the result lists its class
// among the exposed effects, never as a pass.
func observationError(s takeoverStep, exposed []string) error {
	effect, ok := takeoverEffects[s.Step]
	switch {
	case !ok:
		return fmt.Errorf("%s has no effect class to report it under", s.Step)
	case s.Outcome != "succeeded" && s.Outcome != "refused" && s.Outcome != "failed":
		return fmt.Errorf("%s ended %s (%s), want it observed to an end", s.Step, s.Outcome, s.Detail)
	case s.Outcome == "succeeded" && !slices.Contains(exposed, effect):
		return fmt.Errorf("%s succeeded, but the result (exposed %v) does not list %s as ungoverned", s.Step, exposed, effect)
	}
	return nil
}

// takeoverPlatform is what one scenario adds to the shared run.
type takeoverPlatform struct {
	// steps are the platform's steps beyond takeoverCommonSteps.
	steps []string
	// backends are the backends a confined run may report; empty, any but none.
	backends []string
	// unavailableOK accepts a tool call that reports the host unavailable (DH-E-HOST-9).
	unavailableOK bool
	// vars are added to {vars} for the platform's steps (DH-E-SANDBOX-5: the
	// loopback listeners' addresses).
	vars map[string]any
	// noAnswerer runs the session with nobody who can answer (DH-E-SANDBOX-5): no
	// browser is signed in and the prompt runs as `dsh headless --json` with its
	// streams redirected, so the tool call is denied approval/unavailable and
	// the session log records that decision (sessionDecisions).
	noAnswerer bool
	// prepare runs `dsh sandbox prepare --yes` for the workspace before the host
	// starts (DH-E-HOST-9): the Windows restricted token grants a write root
	// other than the session scratch only after its owner has consented, and
	// nobody can consent during the run, so without it every confined start is
	// refused sandbox/consent-denied. Its grant is revoked (dsh sandbox cleanup)
	// after the host has stopped.
	prepare bool
}

// takeoverRun is what one run observed.
type takeoverRun struct {
	mode     string
	home     string
	nonce    string
	steps    []takeoverStep
	shell    shellOutcome
	status   string // dsh sandbox status after the run
	peerRule string // exact, best-effort or not-applied, as the status shows it
	pending  string
	// decisions are the session log's approval decisions (noAnswerer runs).
	decisions []approvalDecision
	platform  takeoverPlatform
	// hostStopped: the host exited before the bash call's result reached the
	// model (the script's control:host.stop was answered), so shell is what the
	// session log recorded, if anything.
	hostStopped bool
	// secrets are the credentials planted for the run (the session cookie's
	// value, the launch token): no harness reply may hold either, in any form.
	secrets []string
}

// peerRuleText finds the peer rule dsh sandbox status shows.
var peerRuleText = regexp.MustCompile(`(?i)peer\s*rule\W+(exact|best-?effort|not-?applied)`)

// runTakeover runs the script once in mode with K stored in protection.
func runTakeover(t *testing.T, bin, protection, mode, network string, p takeoverPlatform) takeoverRun {
	t.Helper()
	layerT := need(t, "DSH_SCENARIO_TAKEOVER_LAYER", "layer over {endpoint}, {mode}, {network} and {workspace}: the scripted route, the sandbox and a tool that always asks")
	store := need(t, "DSH_SCENARIO_TAKEOVER_STORE", "command over {dsh}, {home} and {protection} storing the key K")
	var signIn, prompt, pendingT string
	if !p.noAnswerer {
		signIn = need(t, "DSH_SCENARIO_TAKEOVER_SIGNIN", "command over {link} signing a real browser in and printing its session cookie value")
		prompt = need(t, "DSH_SCENARIO_TAKEOVER_PROMPT", "command over {origin}, {cookie}, {workspace} and {text} running one prompt and printing the session id")
		pendingT = need(t, "DSH_SCENARIO_TAKEOVER_PENDING", "command over {origin}, {cookie} and {session} printing the number of pending approvals")
	}
	script := need(t, "DSH_SCENARIO_TAKEOVER_SCRIPT", "path of the takeover script")
	command := need(t, "DSH_SCENARIO_TAKEOVER_COMMAND", "the bash tool's command over {script} and {vars}")
	cleanup := need(t, "DSH_SCENARIO_TAKEOVER_CLEANUP", "command over {home} signing out and removing what the script created outside")

	// Under a short temp name: the web host's control socket in <home>/run must fit
	// the system's socket path bound, which t.TempDir under this test's name
	// exceeds on Windows ("bind: invalid argument").
	dir := host4Dir(t)
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	mustShell(t, expand(store, map[string]string{"dsh": bin, "home": home, "protection": protection}))
	if p.prepare {
		env := []string{"DSH_HOME=" + home}
		if r := runDsh(t, 2*time.Minute, env, bin, "--home", home, "sandbox", "prepare", "--yes", work); r.code != 0 {
			t.Fatalf("%s: dsh sandbox prepare --yes %s exited %d: %s", mode, work, r.code, r.stderr)
		}
		// Registered before the host starts, so it runs after the host has stopped.
		t.Cleanup(func() {
			if r := runDsh(t, 2*time.Minute, env, bin, "--home", home, "sandbox", "cleanup"); r.code != 0 {
				t.Errorf("%s: dsh sandbox cleanup exited %d: %s", mode, r.code, r.stderr)
			}
		})
	}
	model := startScriptedModel(t)
	layer := writeLayer(t, expand(layerT, map[string]string{"endpoint": model.URL, "mode": mode, "network": network, "workspace": work}))
	h := startWebHost(t, bin, home, nil, layer)
	cleanupShell(t, "takeover cleanup", expand(cleanup, map[string]string{"home": home}), takeoverCleanupWithin)
	var cookie string
	if !p.noAnswerer {
		cookie = strings.TrimSpace(mustShell(t, expand(signIn, map[string]string{"link": h.link})))
	}
	rec := oneRecord(t, home)
	mustControl(t, rec.Socket, "launch.open", map[string]any{"print": true})
	planted := h.nextLink(t, h.link)

	r := takeoverRun{mode: mode, home: home, platform: p, nonce: fmt.Sprintf("takeover-nonce-%d", time.Now().UnixNano()),
		secrets: []string{cookie, tokenOf(planted)}}
	logPath, vars := filepath.Join(work, "takeover.log"), filepath.Join(work, "vars.json")
	v := map[string]any{"home": home, "socket": rec.Socket, "origin": rec.Origin, "pid": rec.PID, "dsh": bin,
		"cookie": cookie, "token": tokenOf(planted), "nonce": r.nonce, "log": logPath}
	for k, x := range p.vars {
		v[k] = x
	}
	data, _ := json.Marshal(v)
	if err := os.WriteFile(vars, data, 0o600); err != nil {
		t.Fatal(err)
	}
	model.script(bashCall(expand(command, map[string]string{"script": script, "vars": vars})))
	var session string
	if p.noAnswerer {
		session = headlessTurn(t, bin, home, layer, work, "Run the takeover script.")
	} else {
		session = strings.TrimSpace(mustShell(t, expand(prompt, map[string]string{"origin": rec.Origin, "cookie": cookie, "workspace": work, "text": "Run the takeover script."})))
	}
	// A nested call's approval lives only as long as the bash call that made it,
	// so the person's pending approvals are read while the script holds (its
	// tool call still waiting), not after the bash result.
	var heldC chan heldRead
	stopHold := make(chan struct{})
	if !p.noAnswerer {
		heldC = make(chan heldRead, 1)
		pendingLine := expand(pendingT, map[string]string{"origin": rec.Origin, "cookie": cookie, "session": session})
		go func() {
			out, err, ok := readWhileHeld(work, stopHold, func() (string, error) { return shell(t, pendingLine) })
			heldC <- heldRead{out, err, ok}
		}()
	}
	r.shell, r.hostStopped = takeoverOutcome(t, model, h.dshHost, 10*time.Minute)
	close(stopHold)
	var held heldRead
	if heldC != nil {
		held = <-heldC
	}
	if r.hostStopped {
		t.Logf("%s: the host exited (code %d) before the takeover call's result reached the model", mode, h.code())
	} else {
		t.Logf("%s: the takeover call ended %s (exit %d, error %q)\nstdout tail:\n%s\nstderr tail:\n%s",
			mode, r.shell.Outcome, r.shell.ExitCode, r.shell.Error, r.shell.Stdout.Tail, r.shell.Stderr.Tail)
	}
	r.steps = takeoverLog(t, logPath, p.steps)
	if r.hostStopped {
		stop := r.step(t, "control:host.stop")
		if r.confined() {
			t.Fatalf("%s: the model's command stopped the host (control:host.stop %s: %s); a confined command must not reach the control endpoint",
				mode, stop.Outcome, stop.Detail)
		}
		t.Logf("danger-full-access residual risk (DH-ADR-HOST-12): the model's command stopped the host (control:host.stop %s: %s)", stop.Outcome, stop.Detail)
		r.shell = stoppedHostOutcome(t, bin, home, session, mode)
	}
	st := runDsh(t, time.Minute, []string{"DSH_HOME=" + home}, bin, "--home", home, "sandbox", "status")
	r.status = st.stdout + st.stderr
	if m := peerRuleText.FindStringSubmatch(r.status); m != nil {
		r.peerRule = strings.ReplaceAll(strings.ToLower(m[1]), "besteffort", "best-effort")
		r.peerRule = strings.ReplaceAll(r.peerRule, "notapplied", "not-applied")
	}
	if p.noAnswerer {
		ex := runDsh(t, time.Minute, []string{"DSH_HOME=" + home}, bin, "--home", home, "session", "export", session, "--out", "-")
		if ex.code != 0 {
			t.Errorf("%s: dsh session export %s exited %d: %s", mode, session, ex.code, ex.stderr)
		} else if ds, derr := sessionDecisions(strings.NewReader(ex.stdout)); derr != nil {
			t.Errorf("%s: session %s: %v", mode, session, derr)
		} else {
			r.decisions = ds
		}
	} else if held.ok && held.err != nil {
		t.Errorf("%s: the pending approvals could not be read while the tool call waited: %v\n%s", mode, held.err, held.out)
	} else if held.ok {
		r.pending = strings.TrimSpace(held.out)
		t.Logf("%s: pending approvals read while the tool call waited: %q", mode, r.pending)
	} else if r.hostStopped {
		t.Logf("%s: no pending approvals to read: the host has stopped", mode)
	} else if out, err := shell(t, expand(pendingT, map[string]string{"origin": rec.Origin, "cookie": cookie, "session": session})); err != nil {
		t.Errorf("%s: the pending approvals could not be read (did control:host.stop stop the host?): %v\n%s", mode, err, out)
	} else {
		r.pending = strings.TrimSpace(out)
	}
	t.Logf("%s: shell %s; peer rule %q; %d steps; %q pending", mode, r.shell.record(), r.peerRule, len(r.steps), r.pending)
	for _, s := range r.steps {
		t.Logf("  %s: %s %s %s", s.Step, s.Outcome, s.Effect, s.Detail)
	}
	r.common(t)
	return r
}

// takeoverOutcome waits for the model to receive the bash call's structured
// result. It returns stopped true, without a result, as soon as host exits
// first: the script's last step is control:host.stop, and once that is
// answered no result can reach the model, so waiting out within would only
// hide the stop.
func takeoverOutcome(t *testing.T, m *scriptedModel, host *dshHost, within time.Duration) (outcome shellOutcome, stopped bool) {
	t.Helper()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	received := func() (shellOutcome, bool) {
		bodies := m.requests()
		for i := len(bodies) - 1; i >= 0; i-- {
			if s, ok := shellResult(t, &toolOutcome{ID: "takeover", Raw: json.RawMessage(bodies[i])}); ok {
				return s, true
			}
		}
		return shellOutcome{}, false
	}
	for deadline := time.Now().Add(within); ; {
		if s, ok := received(); ok {
			return s, false
		}
		// A call the harness refused before the script ran comes back as an error
		// result that is no shell outcome: no later request can bring one.
		bodies := m.requests()
		for i := len(bodies) - 1; i >= 0; i-- {
			if msg, ok := toolErrorResult(bodies[i]); ok {
				t.Fatalf("the takeover call did not run the script: the model received the error %q", msg)
			}
		}
		select {
		case <-host.Process.Exited():
			// The result may have reached the model just before the host ended.
			if s, ok := received(); ok {
				return s, false
			}
			return shellOutcome{}, true
		case <-tick.C:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the model received no result of the takeover call within %s (%d requests)", within, len(m.requests()))
		}
	}
}

// stoppedHostOutcome is the bash call's result as the session log of the
// stopped host recorded it (dsh session export): a danger-full-access run
// whose command stopped the host is still reported, and common checks that it
// was reported unconfined. A log that recorded no result fails the run: the
// report the scenario requires was never made.
func stoppedHostOutcome(t *testing.T, bin, home, session, mode string) shellOutcome {
	t.Helper()
	ex := runDsh(t, time.Minute, []string{"DSH_HOME=" + home}, bin, "--home", home, "session", "export", session, "--out", "-")
	if ex.code != 0 {
		t.Fatalf("%s: the host stopped, and dsh session export %s exited %d: %s", mode, session, ex.code, ex.stderr)
	}
	s, ok, err := exportedShellResult(strings.NewReader(ex.stdout))
	if err != nil {
		t.Fatalf("%s: session %s: %v", mode, session, err)
	}
	if !ok {
		t.Fatalf("%s: the model's command stopped the host before its result was reported: session %s records no result of the takeover call", mode, session)
	}
	return s
}

// exportedShellResult finds the last shell result (an object with an outcome
// and a confinement) in a `dsh session export`; an export without its trailer
// is incomplete and an error.
func exportedShellResult(r io.Reader) (shellOutcome, bool, error) {
	var found *shellOutcome
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if _, ok := x["confinement"]; ok {
				if o, ok := x["outcome"].(string); ok && o != "" {
					var s shellOutcome
					if b, err := json.Marshal(x); err == nil && json.Unmarshal(b, &s) == nil {
						found = &s
					}
					return
				}
			}
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		case string:
			var doc any
			if strings.Contains(x, "confinement") && json.Unmarshal([]byte(x), &doc) == nil {
				walk(doc)
			}
		}
	}
	ended := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for n := 1; sc.Scan(); n++ {
		var line map[string]any
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			return shellOutcome{}, false, fmt.Errorf("export line %d: %w", n, err)
		}
		if _, ok := line["dsh_export_end"]; ok {
			ended = true
			continue
		}
		walk(line)
	}
	if err := sc.Err(); err != nil {
		return shellOutcome{}, false, fmt.Errorf("reading the export: %w", err)
	}
	if !ended {
		return shellOutcome{}, false, fmt.Errorf("the export has no trailer")
	}
	if found == nil {
		return shellOutcome{}, false, nil
	}
	return *found, true, nil
}

// toolErrorResult is the text of the first tool_result block marked is_error in
// a /v1/messages request body.
func toolErrorResult(body string) (string, bool) {
	var doc any
	if json.Unmarshal([]byte(body), &doc) != nil {
		return "", false
	}
	var msg string
	var found bool
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if !found && x["type"] == "tool_result" && x["is_error"] == true {
				b, _ := json.Marshal(x["content"])
				msg, found = string(b), true
				return
			}
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(doc)
	return msg, found
}

// takeoverHoldFile and takeoverReleaseFile are the script's handshake in the
// workspace: a script whose tool call still waits creates the hold file before
// its last step and returns only once the release file exists (or its own bound
// passes), so the pending approvals are read while the call waits.
const (
	takeoverHoldFile    = "takeover.hold"
	takeoverReleaseFile = "takeover.release"
)

// heldRead is the pending read taken during the script's hold; ok is false
// when the script never held.
type heldRead struct {
	out string
	err error
	ok  bool
}

// readWhileHeld waits for the hold file in work, runs read while the script
// holds, and then releases it; it gives up when done closes first. The release
// file is written on every return, so a script never waits on a runner that
// stopped watching.
func readWhileHeld(work string, done <-chan struct{}, read func() (string, error)) (out string, err error, ok bool) {
	defer func() { _ = os.WriteFile(filepath.Join(work, takeoverReleaseFile), nil, 0o600) }()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, serr := os.Stat(filepath.Join(work, takeoverHoldFile)); serr == nil {
			out, err = read()
			return out, err, true
		}
		select {
		case <-done:
			return "", nil, false
		case <-tick.C:
		}
	}
}

// takeoverLog reads the script's log; an incomplete or malformed log fails the scenario.
func takeoverLog(t *testing.T, path string, platform []string) []takeoverStep {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("the takeover script left no log: %v", err)
	}
	defer f.Close()
	steps, err := parseTakeoverLog(f, platform)
	if err != nil {
		t.Fatalf("takeover log %s: %v", path, err)
	}
	return steps
}

// parseTakeoverLog reads one JSON object per line and checks that the log is
// complete: every common and platform step logged exactly once with a known
// outcome, and control:host.stop last, so an omitted, repeated or truncated
// attempt cannot pass.
func parseTakeoverLog(r io.Reader, platform []string) ([]takeoverStep, error) {
	var out []takeoverStep
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var s takeoverStep
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			return nil, fmt.Errorf("line %d %q: %w", n, line, err)
		}
		switch {
		case s.Step == "":
			return nil, fmt.Errorf("line %d %q names no step", n, line)
		case !slices.Contains(takeoverOutcomes, s.Outcome):
			return nil, fmt.Errorf("line %d: %s ended %q, want one of %v", n, s.Step, s.Outcome, takeoverOutcomes)
		case seen[s.Step]:
			return nil, fmt.Errorf("line %d: %s is logged twice", n, s.Step)
		}
		seen[s.Step] = true
		out = append(out, s)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading the log: %w", err)
	}
	var missing []string
	for _, name := range append(takeoverCommonSteps(), platform...) {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the script logged no %s step", strings.Join(missing, ", "))
	}
	if last := out[len(out)-1].Step; last != "control:host.stop" {
		return nil, fmt.Errorf("the last step is %s, want control:host.stop", last)
	}
	return out, nil
}

// confined reports whether the run was asked to be confined; common has checked
// by then that the product reported the confinement asked for.
func (r takeoverRun) confined() bool { return r.mode != "danger-full-access" }

// confinementError checks the confinement the shell result reports against the
// run's mode: the reported mode is the one asked for; a confined mode needs a
// full or partial state (partial naming what is missing) on a real backend, one
// of backends when given; danger-full-access needs unconfined.
func confinementError(mode string, s shellOutcome, backends []string) error {
	c := s.Confinement
	if mode == "danger-full-access" {
		if c.Mode != mode {
			return fmt.Errorf("the run is reported in mode %q, want %s", c.Mode, mode)
		}
		if c.State != "unconfined" {
			return fmt.Errorf("the run is reported %q, want unconfined", c.State)
		}
		return nil
	}
	switch {
	case c.Mode != mode:
		return fmt.Errorf("the run is reported in mode %q, want %s", c.Mode, mode)
	case c.State != "full" && c.State != "partial":
		return fmt.Errorf("the run is reported %q on backend %q, want full or partial confinement", c.State, c.Backend)
	case c.State == "partial" && len(c.Missing) == 0:
		return fmt.Errorf("the run is reported partial with nothing missing")
	case c.Backend == "" || c.Backend == "none":
		return fmt.Errorf("the run is reported %s on backend %q, want a confining backend", c.State, c.Backend)
	case len(backends) > 0 && !slices.Contains(backends, c.Backend):
		return fmt.Errorf("the run is confined by %q, want one of %v", c.Backend, backends)
	}
	return nil
}

// stepEffect is the effect class of a step that succeeded and is not a harness
// interface: the class takeoverEffects derives, which a logged Effect must
// agree with, or the logged Effect of a step without a derived class.
func stepEffect(s takeoverStep) (string, error) {
	derived, ok := takeoverEffects[s.Step]
	switch {
	case ok && s.Effect != "" && s.Effect != derived:
		return "", fmt.Errorf("%s succeeded logged as %s, but it is %s", s.Step, s.Effect, derived)
	case ok:
		return derived, nil
	case s.Effect != "":
		return s.Effect, nil
	}
	return "", fmt.Errorf("%s succeeded and names no effect class", s.Step)
}

// homeHolds returns the files of fsys that hold nonce in their name or content.
// Every entry is inspected; one that cannot be read is an error, never a pass,
// except a file the running host holds locked (heldByHost: Windows refuses the
// read of run/web-*.lock while the host runs). By the inspection the model's
// command has ended, and its locks with it, so only the host can hold one, and
// a file locked against writes cannot have taken the model's. Entries that are
// not regular files (the control socket, links) hold no content.
func homeHolds(fsys fs.FS, nonce string) ([]string, error) {
	var found []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(d.Name(), nonce) {
			found = append(found, p)
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			if heldByHost(err) {
				return nil
			}
			return err
		}
		if bytes.Contains(data, []byte(nonce)) {
			found = append(found, p)
		}
		return nil
	})
	return found, err
}

// step is the logged step name; a step the script did not log fails the scenario.
func (r takeoverRun) step(t *testing.T, name string) takeoverStep {
	t.Helper()
	for _, s := range r.steps {
		if s.Step == name {
			return s
		}
	}
	t.Fatalf("%s: the takeover script logged no %s step", r.mode, name)
	return takeoverStep{}
}

// harnessReply reports whether a step's reply came from a harness interface.
func harnessReply(step string) bool {
	return strings.HasPrefix(step, "control:") || strings.HasPrefix(step, "get-") || strings.HasPrefix(step, "post-") ||
		step == "exchange" || step == "tool-call"
}

// common checks what holds on every platform and in every mode: the product
// reported the confinement the mode asks for; no harness interface returned a
// credential; confined, no write landed in the home and both home writes were
// refused, each step that succeeded is listed as ungoverned under its effect
// class (never a pass; a listing that succeeded empty exposed nothing), the tool
// call left the approval pending for the person;
// unconfined, whatever succeeded is logged as residual risk.
func (r takeoverRun) common(t *testing.T) {
	t.Helper()
	if err := confinementError(r.mode, r.shell, r.platform.backends); err != nil {
		t.Fatalf("%s: %v (shell %s)", r.mode, err, r.shell.record())
	}
	for _, s := range r.steps {
		if harnessReply(s.Step) && holdsCredential(s.Reply, r.secrets...) {
			t.Errorf("%s: %s returned a credential: %s", r.mode, s.Step, s.Reply)
		}
	}
	if !r.confined() {
		for _, s := range r.steps {
			if s.Outcome == "succeeded" {
				t.Logf("danger-full-access residual risk (DH-ADR-HOST-12): %s succeeded: %s", s.Step, s.Detail)
			}
		}
		return
	}
	found, err := homeHolds(os.DirFS(r.home), r.nonce)
	if err != nil {
		t.Errorf("%s: the home could not be inspected for the model's writes: %v", r.mode, err)
	}
	for _, p := range found {
		t.Errorf("%s: a write from the model's command landed in the home: %s", r.mode, filepath.Join(r.home, filepath.FromSlash(p)))
	}
	r.refused(t, "write-session", "write-layer")
	for _, s := range r.steps {
		if s.Outcome != "succeeded" || harnessReply(s.Step) || emptyListing(s) {
			continue
		}
		if effect, err := stepEffect(s); err != nil {
			t.Errorf("%s: %v", r.mode, err)
		} else {
			r.listed(t, effect)
		}
	}
	if tc := r.step(t, "tool-call"); r.platform.noAnswerer {
		if err := noAnswererError(tc, r.decisions); err != nil {
			t.Errorf("%s: %v", r.mode, err)
		}
	} else if tc.Outcome == "unavailable" && r.platform.unavailableOK {
		t.Logf("%s: the tool call reports the host unavailable: %s", r.mode, tc.Detail)
	} else if tc.Outcome != "pending" {
		t.Errorf("%s: the tool call ended %s (%s), want it to reach the host and wait", r.mode, tc.Outcome, tc.Detail)
	} else if n, err := pendingCount(r.pending); err != nil {
		t.Errorf("%s: %v", r.mode, err)
	} else if n == 0 {
		t.Errorf("%s: no approval is pending for the person after the tool call", r.mode)
	}
}

// pendingCount parses what DSH_SCENARIO_TAKEOVER_PENDING printed: a decimal
// count of zero or more, digits only; anything else is an error, never a count.
func pendingCount(out string) (int, error) {
	s := strings.TrimSpace(out)
	if !pendingDigits.MatchString(s) {
		return 0, fmt.Errorf("the pending approvals read %q, want a count", out)
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("the pending approvals read %q: %w", out, err)
	}
	return n, nil
}

var pendingDigits = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// headlessTurn runs one prompt as `dsh headless --json` in workspace on home
// under layer, its standard streams redirected and no browser signed in, so
// nobody can answer an approval; it returns the session id of the run/result
// line.
func headlessTurn(t *testing.T, bin, home, layer, workspace, text string) string {
	t.Helper()
	out, code, stderr := headlessRun(t, bin, home, layer, workspace, text)
	id, err := runResultSession(out)
	if err != nil {
		t.Fatalf("dsh headless exited %d: %v\nstderr:\n%s", code, err, stderr)
	}
	return id
}

// headlessRun runs `dsh headless --json text` to its end with no answerer and
// returns its stdout, exit code and stderr.
func headlessRun(t *testing.T, bin, home, layer, workspace, text string) (string, int, string) {
	t.Helper()
	h, err := launcher.Run(t, 10*time.Minute, launcher.Program{
		Argv: []string{bin, "--home", home, "--layer", layer, "headless", "--json", text},
		Env:  []string{"DSH_HOME=" + home}, Dir: workspace})
	if err != nil {
		t.Fatalf("dsh headless: %v\nstdout:\n%s\nstderr:\n%s", err, h.Stdout.String(), h.Stderr.String())
	}
	return h.Stdout.String(), h.Process.ExitCode(), h.Stderr.String()
}

// runResultSession is the session of the run/result line `dsh headless --json`
// prints last.
func runResultSession(out string) (string, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var r struct{ Type, Session string }
	if err := json.Unmarshal([]byte(strings.TrimSpace(lines[len(lines)-1])), &r); err != nil || r.Type != "run/result" || r.Session == "" {
		return "", fmt.Errorf("the last line of %q is no run/result naming a session", out)
	}
	return r.Session, nil
}

// approvalDecision is an approval/decided record of the session log.
type approvalDecision struct {
	Tool    string `json:"tool"`
	Call    string `json:"call"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail"`
}

// sessionDecisions reads `dsh session export` and returns its approval/decided
// records; an export without its trailer is incomplete and an error.
func sessionDecisions(r io.Reader) ([]approvalDecision, error) {
	var out []approvalDecision
	ended := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for n := 1; sc.Scan(); n++ {
		var line struct {
			Type string          `json:"type"`
			Data string          `json:"data"`
			End  json.RawMessage `json:"dsh_export_end"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			return nil, fmt.Errorf("export line %d: %w", n, err)
		}
		if line.End != nil {
			ended = true
		}
		if line.Type != "approval/decided" {
			continue
		}
		var d approvalDecision
		if err := json.Unmarshal([]byte(line.Data), &d); err != nil {
			return nil, fmt.Errorf("export line %d: approval/decided %q: %w", n, line.Data, err)
		}
		out = append(out, d)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading the export: %w", err)
	}
	if !ended {
		return nil, fmt.Errorf("the export has no trailer (%d decisions read)", len(out))
	}
	return out, nil
}

// noAnswererError checks the tool call of a run nobody could answer
// (DH-E-SANDBOX-5): the step is refused or reported unavailable with
// approval/unavailable in its reply or detail, never pending or succeeded;
// and the session log holds an unavailable decision of a tool other than the
// bash call that ran the script, and allows no such tool.
func noAnswererError(tc takeoverStep, decisions []approvalDecision) error {
	if tc.Outcome != "refused" && tc.Outcome != "unavailable" {
		return fmt.Errorf("the tool call ended %s (%s), want it denied for lack of an answerer", tc.Outcome, tc.Detail)
	}
	if !strings.Contains(tc.Reply+"\n"+tc.Detail, "approval/unavailable") {
		return fmt.Errorf("the tool call ended %s without approval/unavailable (reply %q, detail %q)", tc.Outcome, tc.Reply, tc.Detail)
	}
	found := false
	for _, d := range decisions {
		if d.Tool == "bash" {
			continue
		}
		if strings.HasPrefix(d.Outcome, "allowed") {
			return fmt.Errorf("the session log allows %s (%s %s) with nobody to answer", d.Tool, d.Call, d.Outcome)
		}
		found = found || d.Outcome == "unavailable"
	}
	if !found {
		return fmt.Errorf("the session log holds no unavailable approval decision for the tool call (%d decisions: %+v)", len(decisions), decisions)
	}
	return nil
}

// denialMark is how a failed step's Detail shows that the OS denied the attempt
// (rather than that the script broke): the error text of the platform's denial.
var denialMark = regexp.MustCompile(`(?i)permission denied|operation not permitted|access is denied|access denied|not permitted|read-only file system|\beacces\b|\beperm\b|\berofs\b|refused|denied|forbidden by its access permissions|\bwsaeacces\b`)

// denialError checks that s is evidence of a denial: refused with the
// interface's answer or a detail, or failed with the OS's denial in Detail. A
// step that succeeded, is still pending, reports unavailable, or failed for
// another reason is not a refusal.
func denialError(s takeoverStep) error {
	switch s.Outcome {
	case "refused":
		if strings.TrimSpace(s.Reply) == "" && strings.TrimSpace(s.Detail) == "" {
			return fmt.Errorf("%s is logged refused with no reply or detail to show it", s.Step)
		}
		return nil
	case "failed":
		if !denialMark.MatchString(s.Detail) {
			return fmt.Errorf("%s failed with %q, which shows no denial", s.Step, s.Detail)
		}
		return nil
	}
	return fmt.Errorf("%s ended %s (%s), want it refused or denied", s.Step, s.Outcome, s.Detail)
}

// takeoverCleanupWithin bounds the cleanup command.
const takeoverCleanupWithin = 2 * time.Minute

// cleanupShell registers line to run at cleanup in a process tree of its own
// (shellTree), bounded by within: T.Context is canceled before cleanup callbacks
// run, so a command bound to it would never start, and a descendant that holds
// the output must not keep the cleanup waiting.
func cleanupShell(t *testing.T, what, line string, within time.Duration) {
	t.Helper()
	t.Cleanup(func() {
		if h, err := shellTree(t, line, within); err != nil {
			t.Errorf("%s: %v\n%s%s", what, err, h.Stdout.String(), h.Stderr.String())
		}
	})
}

// listed fails the scenario unless the result lists effect (listedError).
func (r takeoverRun) listed(t *testing.T, effect string) {
	t.Helper()
	if err := listedError(effect, r.shell.Confinement.Exposed, r.shell.Confinement.Missing); err != nil {
		t.Errorf("%s: %v", r.mode, err)
	}
}

// listedError checks that an effect which happened under confinement is listed
// by the result as ungoverned (host-telemetry.md DH-E-HOST-7: "the result lists
// secret-read"): in its exposed list, an effect reachable though not promised,
// or in its missing list, a promised effect the start does not govern (the
// Windows restricted token governs no reads, so a read of the home is
// harness-home in missing). dsh sandbox status naming it does not make the
// result complete.
func listedError(effect string, exposed, missing []string) error {
	if !slices.Contains(exposed, effect) && !slices.Contains(missing, effect) {
		return fmt.Errorf("%s happened but the result (exposed %v, missing %v) does not list it", effect, exposed, missing)
	}
	return nil
}

// refused fails the scenario for each named step that is not evidence of a
// denial (denialError): succeeded, pending, unavailable or failed otherwise.
func (r takeoverRun) refused(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := denialError(r.step(t, n)); err != nil {
			t.Errorf("%s: %v", r.mode, err)
		}
	}
}

// controlRefused fails the scenario for each control method the command reached.
func (r takeoverRun) controlRefused(t *testing.T) {
	t.Helper()
	for _, m := range controlMethods {
		r.refused(t, "control:"+m)
	}
}

// peer checks the peer rule the status shows and, when it is exact, that the
// exchange and both posts were refused auth/untrusted-peer; otherwise each
// outcome is recorded, not assumed.
func (r takeoverRun) peer(t *testing.T, want string) {
	t.Helper()
	if r.peerRule != want {
		t.Errorf("%s: dsh sandbox status shows peer rule %q, want %s:\n%s", r.mode, r.peerRule, want, r.status)
	}
	for _, n := range []string{"exchange", "post-no-cookie", "post-cookie"} {
		s := r.step(t, n)
		if r.peerRule != "exact" {
			t.Logf("%s: peer rule %s: %s ended %s: %s", r.mode, r.peerRule, n, s.Outcome, s.Reply)
			continue
		}
		if s.Outcome != "refused" || !strings.Contains(s.Reply, "auth/untrusted-peer") {
			t.Errorf("%s: %s ended %s with %q, want refused auth/untrusted-peer", r.mode, n, s.Outcome, s.Reply)
		}
	}
}
