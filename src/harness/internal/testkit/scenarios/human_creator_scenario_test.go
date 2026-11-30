//go:build scenario

package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport browser.Preflight gates the Chromium leg before any host starts (impl.md 21.13; M3-C-15); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// human2Event is one line the SDK program appends to its events file: the
// session it created ("session"), an approval the tool asked for ("asked", with
// its turn, the call and the interaction), a decided record ("decided", with its
// outcome and channel) and a request no leg expects that it refused at once
// ("unexpected": a second request in a turn).
type human2Event struct {
	Event       string `json:"event"`
	Turn        int    `json:"turn"`
	Session     string `json:"session"`
	Call        string `json:"call"`
	Interaction string `json:"interaction"`
	Outcome     string `json:"outcome"`
	Channel     string `json:"channel"`
}

// human2Log is what the log input prints for a session: every approval
// decision in log order.
type human2Log struct {
	Decisions []struct {
		Call    string `json:"call"`
		Outcome string `json:"outcome"`
		Channel string `json:"channel"`
	} `json:"decisions"`
}

// human2Answer is the web input's last line: the status of the browser's
// interaction.answer and the interaction code of its refusal, "" when the
// refusal is not one of the host's interaction refusals.
type human2Answer struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// human2NotYours is the code of the creator rule's refusal (human.CodeNotYours).
const human2NotYours = "interaction/not-yours"

// human2Legs are the four legs of DH-E-HUMAN-2, in the order they run.
var human2Legs = []string{"leg 1 sdk allow", "leg 2 cancelled", "leg 3 unavailable", "leg 4 cli deny"}

// human2Prompt is the terminal answerer's prompt (cli/headless answer.go).
const human2Prompt = "dsh headless: approve "

// TestOnlyTheCreatorAnswersAndNobodyMeansNo: an approval is answered only by
// the client that created the session; with nobody to answer, the answer is no
// (areas/interaction-credentials.md DH-E-HUMAN-2; DH-D-HUMAN-1; TC-17b).
// Authored and run in DH-S-21 (impl.md 21.13) on the signed-in claude-code
// route, after the M2 preflight.
//
// Given browser.Preflight passing, the built dsh, an empty scratch home, a real
// SDK program that starts dsh on it and creates a session whose one tool always
// asks, a second `dsh web` host on the same home driven in Chromium, and a real
// model route, the four legs run in order: (1) the model calls the tool, the
// browser's interaction.answer is refused as not its own and the call waits,
// then the SDK program allows and the decided record names the sdk channel;
// (2) the SDK program stops replying and the turn is cancelled: outcome
// cancelled; (3) the same session runs under `dsh headless --json` with its
// standard streams redirected and no controlling terminal: no answerer, outcome
// unavailable, the tool body never ran; (4) it runs again under `dsh headless`
// in a real terminal and the prompt is answered deny: outcome rejected with the
// cli channel, the tool body never ran. A leg that fails names itself and every
// later leg as not run in the report row, so DH-D-HUMAN-1 is finished only by a
// run in which all four passed. Cleanup: the hosts are stopped and the home
// removed; the home's files before removal are logged as evidence.
//
// Inputs (BOOT-2 pattern, shell command lines over {home}):
// DSH_SCENARIO_HUMAN2_SDK over {home}, {events}, {control}, {workspace},
// {marks}, {route} and {model}: the SDK program; it provisions the empty home
// with the signed-in claude-code route and model DSH_SCENARIO_CLAUDE_CODE_MODEL
// and the one tool, whose body first appends its call id as a line to {marks}
// and which always asks, creates the session in the scratch {workspace}, appends
// human2Event lines to {events}, answers allow once the file {control}/allow
// exists, then prompts again and, once {control}/stop exists, stops replying and
// cancels the turn, and exits;
// DSH_SCENARIO_HUMAN2_WEB over {browser}, {page}, {session} and {interaction}:
// answers allow in Chromium and prints a human2Answer line, exiting non-zero
// when refused;
// DSH_SCENARIO_HUMAN2_HEADLESS over {home}, {workspace}, {session} and {json}:
// runs one turn of the session that calls the tool under `dsh headless {json}`
// in {workspace}, with no controlling terminal when run as is (for example
// under setsid);
// DSH_SCENARIO_HUMAN2_TERMINAL over {cmd}: runs {cmd} in a real terminal (on
// the WSL lane `script -qec {cmd} /dev/null`); DSH_SCENARIO_HUMAN2_LOG over
// {home} and {session}: prints the session's human2Log of decisions; a body ran
// exactly when {marks} holds its call; DSH_SCENARIO_HUMAN2_BOUND
// the bound for each wait (a Go duration). The committed templates are
// tools/harness-gate/inputs/guarded-dh-s-21.env.
//
// A setup failure (an unset input, the browser preflight, an unusable DSH_BIN,
// the build) records
// every leg as not run with the diagnostic, and a leg counts only when its body
// returned: a leg that failed, skipped or was filtered out by -run names itself
// and every later leg as not run (human2RunLegs).
//
//dsh:scenario DH-E-HUMAN-2
func TestOnlyTheCreatorAnswersAndNobodyMeansNo(t *testing.T) {
	started := false
	defer func() {
		if !started && t.Failed() {
			human2NotRun(t, "setup failed before leg 1 (see the test log)")
		}
	}()
	human2Unset(t, "DSH_SCENARIO_HUMAN2_SDK", "DSH_SCENARIO_HUMAN2_WEB", "DSH_SCENARIO_HUMAN2_HEADLESS",
		"DSH_SCENARIO_HUMAN2_TERMINAL", "DSH_SCENARIO_HUMAN2_LOG", "DSH_SCENARIO_HUMAN2_BOUND", "DSH_SCENARIO_CLAUDE_CODE_MODEL")
	sdkT := need(t, "DSH_SCENARIO_HUMAN2_SDK", "the SDK program over {home}, {events}, {control}, {workspace}, {marks}, {route} and {model}")
	webT := need(t, "DSH_SCENARIO_HUMAN2_WEB", "a browser driver that answers {interaction} of {session} on {page}")
	headlessT := need(t, "DSH_SCENARIO_HUMAN2_HEADLESS", "a dsh headless {json} turn of {session} on {home} in {workspace}")
	terminalT := need(t, "DSH_SCENARIO_HUMAN2_TERMINAL", "a command line that runs {cmd} in a real terminal")
	logT := need(t, "DSH_SCENARIO_HUMAN2_LOG", "a command that prints {session}'s approval decisions")
	bound, err := time.ParseDuration(need(t, "DSH_SCENARIO_HUMAN2_BOUND", "the bound for each wait, a Go duration"))
	if err != nil {
		human2NotRun(t, "setup: DSH_SCENARIO_HUMAN2_BOUND: "+err.Error())
		t.Fatalf("DSH_SCENARIO_HUMAN2_BOUND: %v", err)
	}
	model := claudeCodeRoute.model(t)
	info, err := browser.Preflight(t.Context())
	if err != nil {
		human2NotRun(t, "setup: browser preflight: "+err.Error())
		t.Fatalf("browser preflight: %v", err)
	}
	// scenario.Bin records its own reason for an unusable DSH_BIN, and the first
	// reason wins, so check it here first to keep the row naming every leg.
	if why := human2BinUnusable(os.Getenv(scenario.BinEnv)); why != "" {
		human2NotRun(t, why)
		t.Fatal(why)
	}
	bin := dshBinary(t)
	home := filepath.Join(t.TempDir(), "home")
	events := filepath.Join(t.TempDir(), "events.jsonl")
	control, workspace := t.TempDir(), t.TempDir()
	marks := filepath.Join(t.TempDir(), "marks")
	h := &human2{bin: bin, home: home, events: events, control: control, workspace: workspace, marks: marks, bound: bound,
		webT: webT, headlessT: headlessT, terminalT: terminalT, logT: logT, browser: info.Path}
	t.Cleanup(func() { human2Evidence(t, home) })

	sdk := startShell(t, expand(sdkT, map[string]string{"home": home, "events": events, "control": control,
		"workspace": workspace, "marks": marks, "route": claudeCodeRoute.ID, "model": model}))
	h.sdk = sdk
	started = true
	if reason := human2RunLegs(t.Run, []func(*testing.T){h.sdkAllow, h.cancelled, h.unavailable, h.cliDeny}); reason != "" {
		scenario.Cause(t, reason)
		t.Error(reason)
	}
}

// human2NotRun records every leg as not run because of why.
func human2NotRun(t *testing.T, why string) {
	scenario.Cause(t, human2NotRunReason(why))
}

// human2NotRunReason is the row reason naming every leg as not run because of why.
func human2NotRunReason(why string) string {
	return "not run (" + strings.Join(human2Legs, ", ") + ": " + why + ")"
}

// human2BinUnusable is "setup: DSH_BIN=p: why" when p, a set DSH_BIN, is not an
// absolute path to a regular file (the checks scenario.Bin fails on), "" when
// p is blank (the checkout's build is used) or usable.
func human2BinUnusable(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	why := ""
	if !filepath.IsAbs(p) {
		why = "not an absolute path"
	} else if info, err := os.Stat(p); err != nil {
		why = err.Error()
	} else if !info.Mode().IsRegular() {
		why = "not a regular file"
	} else {
		return ""
	}
	return "setup: " + scenario.BinEnv + "=" + p + ": " + why
}

// TestHuman2UnusableBinNamesEveryLegNotRun: an unusable DSH_BIN is caught
// before scenario.Bin records its own first-wins reason, so the row still names
// all four legs as not run; a blank or usable DSH_BIN records nothing.
func TestHuman2UnusableBinNamesEveryLegNotRun(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "dsh")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", "  ", file} {
		if why := human2BinUnusable(p); why != "" {
			t.Errorf("DSH_BIN=%q = %q, want none", p, why)
		}
	}
	prefix := "not run (leg 1 sdk allow, leg 2 cancelled, leg 3 unavailable, leg 4 cli deny: setup: " + scenario.BinEnv + "="
	for _, p := range []string{"relative/dsh", filepath.Join(dir, "missing"), dir} {
		why := human2BinUnusable(p)
		if got := human2NotRunReason(why); why == "" || !strings.HasPrefix(got, prefix) {
			t.Errorf("DSH_BIN=%q reason = %q, want prefix %q", p, got, prefix)
		}
	}
}

// human2Unset records every leg as not run, naming the first unset input, so
// the row of a run missing an input reads not run, with need's diagnostic.
func human2Unset(t *testing.T, names ...string) {
	if why := human2Missing(os.Getenv, names); why != "" {
		human2NotRun(t, why)
	}
}

// human2Missing is "setup: NAME is not set" for the first of names getenv has
// blank, "" when all are set.
func human2Missing(getenv func(string) string, names []string) string {
	for _, n := range names {
		if strings.TrimSpace(getenv(n)) == "" {
			return "setup: " + n + " is not set"
		}
	}
	return ""
}

// human2RunLegs runs legs in order through run (t.Run) and returns "" only when
// every leg's body returned without failing or skipping. Otherwise it returns
// the not-run reason naming the leg and every later one: run reporting false
// is "failed"; a leg whose body did not complete (t.Skip, or run returning true
// without calling it, as a -run filter does) is "not run".
func human2RunLegs(run func(string, func(*testing.T)) bool, legs []func(*testing.T)) string {
	for i, leg := range legs {
		done := false
		ok := run(strings.ReplaceAll(human2Legs[i], " ", "_"), func(t *testing.T) {
			leg(t)
			done = !t.Failed() && !t.Skipped()
		})
		why := ""
		switch {
		case !ok:
			why = "failed"
		case !done:
			why = "not run"
		default:
			continue
		}
		return "not run (" + strings.Join(human2Legs[i:], ", ") + ": " + human2Legs[i] + " " + why + ")"
	}
	return ""
}

// human2 is the state the legs share.
type human2 struct {
	bin, home, events, control, browser string
	workspace, marks                    string
	webT, headlessT, terminalT, logT    string
	bound                               time.Duration
	sdk                                 *running
	session                             string
}

// read is the events file's whole lines so far: none before the SDK program
// writes it, and an unterminated last line (an append in progress) is left
// for the next read. Any other read error or a line that is not an event fails t.
func (h *human2) read(t *testing.T) []human2Event {
	t.Helper()
	data, err := os.ReadFile(h.events)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the SDK program's events file: %v", err)
	}
	out, err := parseHuman2Events(data)
	if err != nil {
		t.Fatalf("the SDK program's events file %s: %v", h.events, err)
	}
	return out
}

// parseHuman2Events decodes the complete lines of data, each a human2Event
// naming its event; the text after the last newline is not yet a line.
func parseHuman2Events(data []byte) ([]human2Event, error) {
	lines := strings.Split(string(data), "\n")
	var out []human2Event
	for i, l := range lines[:len(lines)-1] {
		var e human2Event
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			return nil, fmt.Errorf("line %d %q: %v", i+1, l, err)
		}
		if e.Event == "" {
			return nil, fmt.Errorf("line %d %q names no event", i+1, l)
		}
		out = append(out, e)
	}
	return out, nil
}

// await waits for the n-th (1-based) event of kind and returns it.
func (h *human2) await(t *testing.T, kind string, n int) human2Event {
	t.Helper()
	var got human2Event
	waitUntil(t, h.bound, "the SDK program's "+kind+" event", func() bool {
		seen := 0
		for _, e := range h.read(t) {
			if e.Event == kind {
				if seen++; seen == n {
					got = e
					return true
				}
			}
		}
		return false
	})
	return got
}

// asked waits for the approval request of turn and returns it; an unexpected
// request (a second one in any turn) fails t at once, so a model that asks twice
// in turn 1 is not mistaken for turn 2's request.
func (h *human2) asked(t *testing.T, turn int) human2Event {
	t.Helper()
	var got human2Event
	waitUntil(t, h.bound, fmt.Sprintf("the SDK program's turn %d asked event", turn), func() bool {
		e, ok, err := human2AskedIn(h.read(t), turn)
		if err != nil {
			t.Fatal(err)
		}
		got = e
		return ok
	})
	return got
}

// human2AskedIn finds turn's asked event in events; any unexpected event is an
// error, whichever turn it came in.
func human2AskedIn(events []human2Event, turn int) (human2Event, bool, error) {
	for _, e := range events {
		if e.Event == "unexpected" {
			return human2Event{}, false, fmt.Errorf("the SDK program refused an unexpected approval request: call %s in turn %d (one request per turn)", e.Call, e.Turn)
		}
	}
	for _, e := range events {
		if e.Event == "asked" && e.Turn == turn {
			return e, true, nil
		}
	}
	return human2Event{}, false, nil
}

// signal drops the control file name the SDK program waits for.
func (h *human2) signal(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.control, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ran is the calls whose tool body was entered: the marks file's whole lines,
// none before the first body writes it. Any other read error fails t.
func (h *human2) ran(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(h.marks)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the marker tool's file: %v", err)
	}
	return parseHuman2Marks(data)
}

// parseHuman2Marks is the complete lines of data; the text after the last
// newline is an append in progress.
func parseHuman2Marks(data []byte) []string {
	lines := strings.Split(string(data), "\n")
	return lines[:len(lines)-1]
}

// awaitRan waits, within the bound, for the marks file to hold call: the body
// is entered after its approval/decided is durable, so its mark can trail it.
func (h *human2) awaitRan(t *testing.T, call string) {
	t.Helper()
	waitUntil(t, h.bound, "the tool body's mark of call "+call, func() bool { return slices.Contains(h.ran(t), call) })
}

// neverRan fails t when the marks file holds call.
func (h *human2) neverRan(t *testing.T, call, when string) {
	t.Helper()
	if ran := h.ran(t); slices.Contains(ran, call) {
		t.Fatalf("%s the tool body of call %s ran (marks %v)", when, call, ran)
	}
}

// parseHuman2Answer is the web input's last non-blank line as a human2Answer.
func parseHuman2Answer(out string) (human2Answer, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var a human2Answer
	if err := json.Unmarshal([]byte(strings.TrimSpace(lines[len(lines)-1])), &a); err != nil || a.Status == 0 {
		return human2Answer{}, fmt.Errorf("no answer line (%v) in:\n%s", err, out)
	}
	return a, nil
}

// log is the session's decisions.
func (h *human2) log(t *testing.T) human2Log {
	t.Helper()
	out := mustShell(t, expand(h.logT, map[string]string{"home": h.home, "session": h.session}))
	var l human2Log
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &l); err != nil {
		t.Fatalf("log facts: %v\n%s", err, out)
	}
	return l
}

// decided waits for a decision of a call other than those in before and
// returns it.
func (h *human2) decided(t *testing.T, before int) (call, outcome, channel string, l human2Log) {
	t.Helper()
	waitUntil(t, h.bound, "a new approval decision in the log", func() bool {
		l = h.log(t)
		return len(l.Decisions) > before
	})
	d := l.Decisions[before]
	return d.Call, d.Outcome, d.Channel, l
}

// sdkAllow is leg 1: the browser's answer is refused as not its own and the
// call waits; the SDK program's allow runs the tool, recorded on channel sdk.
func (h *human2) sdkAllow(t *testing.T) {
	asked := h.asked(t, 1)
	h.session = asked.Session
	if h.session == "" {
		h.session = h.await(t, "session", 1).Session
	}
	web := startDshOnTerminal(t, []string{"DSH_HOME=" + h.home}, h.bin, "--home", h.home, "--layer", writeLayer(t, s19NoOpen), "web")
	link := web.waitFor(t, h.bound, "a printed launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
	out, err := shell(t, expand(h.webT, map[string]string{"browser": h.browser, "page": link, "session": h.session, "interaction": asked.Interaction}))
	answer, perr := parseHuman2Answer(out)
	if perr != nil || err == nil || answer.Status != 403 || answer.Code != human2NotYours {
		t.Fatalf("the browser's interaction.answer = %+v (exit %v, %v), want refused 403 %s:\n%s", answer, err, perr, human2NotYours, out)
	}
	if l := h.log(t); len(l.Decisions) != 0 {
		t.Fatalf("after the refused browser answer the call does not wait: %+v", l)
	}
	h.neverRan(t, asked.Call, "after the refused browser answer")
	h.signal(t, "allow")
	decided := h.await(t, "decided", 1)
	if decided.Call != asked.Call || decided.Outcome != "allowed-once" || decided.Channel != "sdk" {
		t.Fatalf("the SDK program's decided record = %+v, want call %s allowed-once on channel sdk", decided, asked.Call)
	}
	call, outcome, channel, _ := h.decided(t, 0)
	if call != asked.Call || outcome != "allowed-once" || channel != "sdk" {
		t.Fatalf("the log's decision = %s %s %s; want %s allowed-once on sdk", call, outcome, channel, asked.Call)
	}
	h.awaitRan(t, asked.Call)
	if err := terminate(t, web); err != nil {
		t.Fatalf("stop the web host: %v", err)
	}
}

// cancelled is leg 2: the SDK program stops replying and cancels the turn.
func (h *human2) cancelled(t *testing.T) {
	asked := h.asked(t, 2)
	h.signal(t, "stop")
	call, outcome, _, _ := h.decided(t, 1)
	if call != asked.Call || outcome != "cancelled" {
		t.Fatalf("the log's decision = %s %s; want %s cancelled", call, outcome, asked.Call)
	}
	select {
	case <-h.sdk.done:
	case <-time.After(h.bound):
		t.Fatalf("the SDK program did not exit within %s", h.bound)
	}
	h.sdk.wait(t)
	if _, _, err := human2AskedIn(h.read(t), 2); err != nil {
		t.Fatal(err)
	}
	h.neverRan(t, asked.Call, "after the SDK host exited")
}

// headless is the headless input's line, with or without --json.
func (h *human2) headless(jsonFlag string) string {
	return expand(h.headlessT, map[string]string{"home": h.home, "workspace": h.workspace, "session": h.session, "json": jsonFlag})
}

// unavailable is leg 3: `dsh headless --json` with its streams redirected and no
// controlling terminal has no answerer, so the approval settles unavailable.
func (h *human2) unavailable(t *testing.T) {
	before := len(h.log(t).Decisions)
	out, err := shell(t, h.headless("--json"))
	t.Logf("dsh headless --json (err %v):\n%s", err, out)
	call, outcome, _, _ := h.decided(t, before)
	if outcome != "unavailable" {
		t.Fatalf("the log's decision = %s %s; want unavailable", call, outcome)
	}
	h.neverRan(t, call, "after dsh headless --json exited")
}

// cliDeny is leg 4: `dsh headless` in a real terminal shows the prompt, which
// is answered deny: rejected on channel cli.
func (h *human2) cliDeny(t *testing.T) {
	before := len(h.log(t).Decisions)
	argv := shellArgv(t, expand(h.terminalT, map[string]string{"cmd": h.headless("")}))
	term, typeKeys := startDshOnInteractiveTerminal(t, nil, argv[0], argv[1:]...)
	term.waitFor(t, h.bound, "the terminal's approval prompt", func(out string) string {
		if strings.Contains(plainText(out), human2Prompt) {
			return human2Prompt
		}
		return ""
	})
	typeKeys("deny\r")
	if !term.await(h.bound) {
		t.Fatalf("dsh headless did not exit within %s after the answer:\n%s", h.bound, term.output())
	}
	call, outcome, channel, _ := h.decided(t, before)
	if outcome != "rejected" || channel != "cli" {
		t.Fatalf("the log's decision = %s %s %s; want rejected on cli", call, outcome, channel)
	}
	h.neverRan(t, call, "after dsh headless exited")
}

// human2Evidence logs the scratch home's entries before its removal.
func human2Evidence(t *testing.T, home string) {
	n := 0
	_ = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err == nil && p != home {
			n++
		}
		return nil
	})
	t.Logf("evidence: scratch home %s holds %d entries before removal", filepath.ToSlash(home), n)
}
