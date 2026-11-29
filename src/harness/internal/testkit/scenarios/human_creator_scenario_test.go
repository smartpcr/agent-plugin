//go:build scenario

package scenarios

import (
	"bufio"
	"encoding/json"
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
// the call and the interaction), a decided record ("decided", with its outcome
// and channel) and a tool body that ran ("ran").
type human2Event struct {
	Event       string `json:"event"`
	Session     string `json:"session"`
	Call        string `json:"call"`
	Interaction string `json:"interaction"`
	Outcome     string `json:"outcome"`
	Channel     string `json:"channel"`
}

// human2Log is what the log input prints for a session: every approval
// decision in log order and the calls whose tool body ran.
type human2Log struct {
	Decisions []struct {
		Call    string `json:"call"`
		Outcome string `json:"outcome"`
		Channel string `json:"channel"`
	} `json:"decisions"`
	Ran []string `json:"ran"`
}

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
// DSH_SCENARIO_HUMAN2_SDK over {home}, {events} and {control}: the SDK program;
// it appends human2Event lines to {events}, answers allow once the file
// {control}/allow exists, then prompts again and, once {control}/stop exists,
// stops replying and cancels the turn, and exits;
// DSH_SCENARIO_HUMAN2_WEB over {browser}, {page}, {session} and {interaction}:
// answers allow in Chromium and exits non-zero, printing the error, when refused;
// DSH_SCENARIO_HUMAN2_HEADLESS over {home}, {session} and {json}: runs one turn
// of the session that calls the tool under `dsh headless {json}`, with no
// controlling terminal when run as is (for example under setsid);
// DSH_SCENARIO_HUMAN2_TERMINAL over {cmd}: runs {cmd} in a real terminal (on
// the WSL lane `script -qec {cmd} /dev/null`); DSH_SCENARIO_HUMAN2_LOG over
// {home} and {session}: prints the session's human2Log; DSH_SCENARIO_HUMAN2_BOUND
// the bound for each wait (a Go duration).
//
//dsh:scenario DH-E-HUMAN-2
func TestOnlyTheCreatorAnswersAndNobodyMeansNo(t *testing.T) {
	sdkT := need(t, "DSH_SCENARIO_HUMAN2_SDK", "the SDK program over {home}, {events} and {control}")
	webT := need(t, "DSH_SCENARIO_HUMAN2_WEB", "a browser driver that answers {interaction} of {session} on {page}")
	headlessT := need(t, "DSH_SCENARIO_HUMAN2_HEADLESS", "a dsh headless {json} turn of {session} on {home}")
	terminalT := need(t, "DSH_SCENARIO_HUMAN2_TERMINAL", "a command line that runs {cmd} in a real terminal")
	logT := need(t, "DSH_SCENARIO_HUMAN2_LOG", "a command that prints {session}'s approval decisions and ran tool bodies")
	bound, err := time.ParseDuration(need(t, "DSH_SCENARIO_HUMAN2_BOUND", "the bound for each wait, a Go duration"))
	if err != nil {
		t.Fatalf("DSH_SCENARIO_HUMAN2_BOUND: %v", err)
	}
	info := browser.Require(t)
	bin := dshBinary(t)
	home := filepath.Join(t.TempDir(), "home")
	events := filepath.Join(t.TempDir(), "events.jsonl")
	control := t.TempDir()
	h := &human2{bin: bin, home: home, events: events, control: control, bound: bound,
		webT: webT, headlessT: headlessT, terminalT: terminalT, logT: logT, browser: info.Path}
	t.Cleanup(func() { human2Evidence(t, home) })

	sdk := startShell(t, expand(sdkT, map[string]string{"home": home, "events": events, "control": control}))
	h.sdk = sdk
	legs := []func(*testing.T){h.sdkAllow, h.cancelled, h.unavailable, h.cliDeny}
	for i, leg := range legs {
		if !t.Run(strings.ReplaceAll(human2Legs[i], " ", "_"), leg) {
			scenario.Cause(t, "not run ("+strings.Join(human2Legs[i:], ", ")+": "+human2Legs[i]+" failed)")
			return
		}
	}
}

// human2 is the state the legs share.
type human2 struct {
	bin, home, events, control, browser string
	webT, headlessT, terminalT, logT    string
	bound                               time.Duration
	sdk                                 *running
	session                             string
}

// read is the events file's lines so far.
func (h *human2) read() []human2Event {
	f, err := os.Open(h.events)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []human2Event
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e human2Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

// await waits for the n-th (1-based) event of kind and returns it.
func (h *human2) await(t *testing.T, kind string, n int) human2Event {
	t.Helper()
	var got human2Event
	waitUntil(t, h.bound, "the SDK program's "+kind+" event", func() bool {
		seen := 0
		for _, e := range h.read() {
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

// signal drops the control file name the SDK program waits for.
func (h *human2) signal(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.control, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// log is the session's decisions and ran tool bodies.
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
	asked := h.await(t, "asked", 1)
	h.session = asked.Session
	if h.session == "" {
		h.session = h.await(t, "session", 1).Session
	}
	web := startDshOnTerminal(t, []string{"DSH_HOME=" + h.home}, h.bin, "--home", h.home, "--layer", writeLayer(t, s19NoOpen), "web")
	link := web.waitFor(t, h.bound, "a printed launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
	out, err := shell(t, expand(h.webT, map[string]string{"browser": h.browser, "page": link, "session": h.session, "interaction": asked.Interaction}))
	if err == nil || !strings.Contains(out, "interaction/not-yours") {
		t.Fatalf("the browser's interaction.answer was not refused as not its own (err %v):\n%s", err, out)
	}
	if l := h.log(t); len(l.Decisions) != 0 || slices.Contains(l.Ran, asked.Call) {
		t.Fatalf("after the refused browser answer the call does not wait: %+v", l)
	}
	h.signal(t, "allow")
	decided := h.await(t, "decided", 1)
	if decided.Call != asked.Call || decided.Outcome != "allowed-once" || decided.Channel != "sdk" {
		t.Fatalf("the SDK program's decided record = %+v, want call %s allowed-once on channel sdk", decided, asked.Call)
	}
	call, outcome, channel, l := h.decided(t, 0)
	if call != asked.Call || outcome != "allowed-once" || channel != "sdk" || !slices.Contains(l.Ran, asked.Call) {
		t.Fatalf("the log's decision = %s %s %s, ran %v; want %s allowed-once on sdk and the tool body run", call, outcome, channel, l.Ran, asked.Call)
	}
	if err := terminate(t, web); err != nil {
		t.Fatalf("stop the web host: %v", err)
	}
}

// cancelled is leg 2: the SDK program stops replying and cancels the turn.
func (h *human2) cancelled(t *testing.T) {
	asked := h.await(t, "asked", 2)
	h.signal(t, "stop")
	call, outcome, _, l := h.decided(t, 1)
	if call != asked.Call || outcome != "cancelled" || slices.Contains(l.Ran, asked.Call) {
		t.Fatalf("the log's decision = %s %s, ran %v; want %s cancelled and the tool body not run", call, outcome, l.Ran, asked.Call)
	}
	select {
	case <-h.sdk.done:
	case <-time.After(h.bound):
		t.Fatalf("the SDK program did not exit within %s", h.bound)
	}
	h.sdk.wait(t)
}

// headless is the headless input's line, with or without --json.
func (h *human2) headless(jsonFlag string) string {
	return expand(h.headlessT, map[string]string{"home": h.home, "session": h.session, "json": jsonFlag})
}

// unavailable is leg 3: `dsh headless --json` with its streams redirected and no
// controlling terminal has no answerer, so the approval settles unavailable.
func (h *human2) unavailable(t *testing.T) {
	before := len(h.log(t).Decisions)
	out, err := shell(t, h.headless("--json"))
	t.Logf("dsh headless --json (err %v):\n%s", err, out)
	call, outcome, _, l := h.decided(t, before)
	if outcome != "unavailable" || slices.Contains(l.Ran, call) {
		t.Fatalf("the log's decision = %s %s, ran %v; want unavailable and the tool body not run", call, outcome, l.Ran)
	}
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
	call, outcome, channel, l := h.decided(t, before)
	if outcome != "rejected" || channel != "cli" || slices.Contains(l.Ran, call) {
		t.Fatalf("the log's decision = %s %s %s, ran %v; want rejected on cli and the tool body not run", call, outcome, channel, l.Ran)
	}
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
