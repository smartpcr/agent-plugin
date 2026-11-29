//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_tool_cards_with_honest_states.feature:
// C80, ui.toolcard -- the honest state machine of a tool card (TC-12g, TC-14s,
// flow F5). Proofs: the committed goldens under internal/ui/toolcard/testdata
// (byte equality, no -update path); the pure fold through toolcard.Def; and a
// restart over a real SQLite storage.db in a testkit/temphome home whose writer
// is a separate process hard-killed mid-call, then a host on IPv4 loopback
// (host.listen, host.access, host.web, host.auth, host.routes.sessions and the
// ui.toolcard component on a ui/transcript service) signed in through a launch
// link. Nothing is skipped: a store, a child or a listener that cannot be
// provisioned fails the scenario.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/toolcard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// tchOuterT is the suite's *testing.T: temphome and t.TempDir need a
// testing.TB, which godog's step context does not provide.
var tchOuterT *testing.T

// tchHolderEnv names the home the holder process writes; set only on the
// re-executed test binary (TestE2E_tchKilledToolHolder).
const tchHolderEnv = "DSH_E2E_TOOLCARD_HOLDER_HOME"

// tchHolding is the line the holder prints once its records are durable.
const tchHolding = "TOOLCARD-HOLDER-READY "

const (
	tchCall = "c1"
	tchArgs = `{"command":"ls /home/me/repo/src","cwd":"/home/me/repo"}`
	tchCwd  = "/home/me/repo"
	tchHome = "/home/me"
)

var tchBG = context.Background()

func tchMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// --- the journal evidence of call c1, as tools/core, human/approval and the
// session's closers write it ---

func tchCallDraft() event.Draft {
	return tchMust(event.ToolCall.Draft(event.ToolCallPayload{CallID: tchCall, Name: "shell", Arguments: tchArgs}))
}

func tchAskedDraft() event.Draft {
	return tchMust(approval.AskedType.Draft(approval.Asked{ID: "ap1", Kind: approval.KindApproval, Agent: "root", Tool: "shell", Call: tchCall, Reason: "runs a command"}))
}

func tchDecidedDraft(o approval.Outcome) event.Draft {
	return tchMust(approval.DecidedType.Draft(approval.Decided{ID: "ap1", Tool: "shell", Call: tchCall, Outcome: o, By: approval.By{Principal: "owner"}}))
}

func tchResultDraft(isError bool, meta, text string) event.Draft {
	var src *vocab.Source
	if meta != "" {
		src = &vocab.Source{Kind: "tool", Producers: []string{"tools"}, Data: json.RawMessage(meta)}
	}
	m := tchMust(vocab.RestoreMessage("r1", vocab.RoleTool, src, vocab.ToolResultBlock(tchCall, isError, vocab.TextPart(text))))
	return tchMust(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{Message: m, CallID: tchCall, IsError: isError}))
}

// tchCloserDraft is the closer a session writes for c1 when it reopens a log
// its previous holder died in.
func tchCloserDraft() event.Draft {
	ds := tchMust(surface.Closers(surface.Brackets{Calls: []surface.Call{{ID: tchCall, Name: "shell", Started: true}}}, surface.CauseInterrupted, 9))
	return ds[0]
}

func tchEvents(ds ...event.Draft) []event.Event {
	out := make([]event.Event, len(ds))
	for i, d := range ds {
		out[i] = event.Of(tchMust(d.Stamp(event.Seq(i+1), 0)))
	}
	return out
}

// tchHistories are the journal sequences the state machine names for each
// state the log can record; preparing is the live stream's row and folds from
// no record.
var tchHistories = map[toolcard.State]func() []event.Event{
	toolcard.WaitingApproval: func() []event.Event { return tchEvents(tchCallDraft(), tchAskedDraft()) },
	toolcard.Running: func() []event.Event {
		return tchEvents(tchCallDraft(), tchAskedDraft(), tchDecidedDraft(approval.OutcomeAllowedOnce))
	},
	toolcard.Finished: func() []event.Event {
		return tchEvents(tchCallDraft(), tchResultDraft(false, `{"stage":"shape"}`, "README.md\n/home/me/repo/src/main.go\n<b>not markup</b>"))
	},
	toolcard.Failed: func() []event.Event {
		return tchEvents(tchCallDraft(), tchResultDraft(true, `{"code":"tools/timeout","stage":"body"}`, "tools/timeout: the call ran past its budget"))
	},
	toolcard.Denied: func() []event.Event {
		return tchEvents(tchCallDraft(), tchAskedDraft(), tchDecidedDraft(approval.OutcomeRejected),
			tchResultDraft(true, `{"code":"approval/rejected","stage":"approval","by":"owner"}`, "approval/rejected: the owner rejected the call"))
	},
	toolcard.Cancelled: func() []event.Event {
		return tchEvents(tchCallDraft(), tchResultDraft(true, `{"code":"tools/aborted","stage":"body"}`, "tools/aborted: the turn was cancelled"))
	},
	toolcard.NotStarted: func() []event.Event {
		return tchEvents(tchResultDraft(true, `{"code":"tools/not-started","stage":"resolve"}`, `tools/not-started: "shell" is not a tool of this step`))
	},
	toolcard.OutcomeUnknown: func() []event.Event {
		return tchEvents(tchCallDraft(), tchAskedDraft(), tchDecidedDraft(approval.OutcomeAllowedOnce), tchCloserDraft())
	},
}

// tchFold folds evs through the "tool" node definition as C79 runs it: the
// start first, then its updates.
func tchFold(evs []event.Event) (toolcard.Facts, error) {
	d := toolcard.Def()
	var s transcript.State
	for i, ev := range evs {
		id, role, _, ok := d.Match(ev)
		if !ok || id != tchCall {
			return toolcard.Facts{}, fmt.Errorf("event %d (%s) does not match call %s: %q %v", i, ev.Type(), tchCall, id, ok)
		}
		if (role == transcript.Start) != (i == 0) {
			return toolcard.Facts{}, fmt.Errorf("event %d (%s) has role %v", i, ev.Type(), role)
		}
		s = d.Fold(s, ev)
	}
	var f toolcard.Facts
	return f, json.Unmarshal(s, &f)
}

// tchGoldenDir is internal/ui/toolcard/testdata of this module.
func tchGoldenDir() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, "internal", "ui", "toolcard", "testdata"), nil
		}
		if filepath.Dir(dir) == dir {
			return "", fmt.Errorf("no go.mod above %s", wd)
		}
	}
}

type tchState struct {
	t *testing.T

	// every state pinned
	cards    map[toolcard.State]toolcard.Facts
	rendered map[string]string
	compared int

	// no state without a journal record
	evs   []event.Event
	facts toolcard.Facts

	// restart
	layout home.Layout
	sid    string
	status int
	body   string
}

// --- Scenario: Every state pinned ---

func (s *tchState) cardInEachState() error {
	s.cards = map[toolcard.State]toolcard.Facts{}
	for _, st := range toolcard.States {
		f := toolcard.Facts{Call: tchCall, Name: "shell", Args: tchArgs, State: toolcard.Preparing}
		if st != toolcard.Preparing {
			h, ok := tchHistories[st]
			if !ok {
				return fmt.Errorf("no journal history for state %s", st)
			}
			var err error
			if f, err = tchFold(h()); err != nil {
				return err
			}
			if f.State != st {
				return fmt.Errorf("the history of %s folds to %s", st, f.State)
			}
		}
		f.Cwd, f.Home = tchCwd, tchHome
		s.cards[st] = f
	}
	if len(s.cards) != 9 {
		return fmt.Errorf("%d states, want 9", len(s.cards))
	}
	return nil
}

func (s *tchState) renderedIn(a, b string) error {
	s.rendered = map[string]string{}
	langs := []string{a, b}
	for _, lang := range langs {
		known := false
		for _, l := range ui.Langs {
			known = known || l == lang
		}
		if !known {
			return fmt.Errorf("%q is not a catalogue language (%v)", lang, ui.Langs)
		}
	}
	for st, f := range s.cards {
		for _, lang := range langs {
			h, err := toolcard.HTML(ui.Req{Lang: lang}, f)
			if err != nil {
				return fmt.Errorf("render %s in %s: %w", st, lang, err)
			}
			s.rendered[string(st)+"-"+lang] = h.String() + "\n"
		}
	}
	return nil
}

func (s *tchState) equalsGoldens(rel string) error {
	dir, err := tchGoldenDir()
	if err != nil {
		return err
	}
	if !strings.HasSuffix(filepath.ToSlash(dir), rel) {
		return fmt.Errorf("golden dir %s is not %s", dir, rel)
	}
	var errs []error
	for name, got := range s.rendered {
		want, err := os.ReadFile(filepath.Join(dir, name+".golden"))
		if err != nil {
			errs = append(errs, fmt.Errorf("golden %s: %w", name, err))
			continue
		}
		if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
			errs = append(errs, fmt.Errorf("%s differs from its golden:\n got: %s\nwant: %s", name, got, want))
			continue
		}
		s.compared++
	}
	return errors.Join(errs...)
}

func (s *tchState) goldensCompared(n int) error {
	if s.compared != n {
		return fmt.Errorf("%d goldens compared, want %d", s.compared, n)
	}
	return nil
}

// --- Scenario: No state without a journal record ---

func (s *tchState) askedNoAnswer(call string) error {
	if call != tchCall {
		return fmt.Errorf("the evidence is about %s, not %s", tchCall, call)
	}
	s.evs = tchEvents(tchCallDraft(), tchAskedDraft())
	return nil
}

func (s *tchState) foldRuns(kind string) error {
	if kind != toolcard.Kind {
		return fmt.Errorf("node kind %q, the card's is %q", kind, toolcard.Kind)
	}
	f, err := tchFold(s.evs)
	s.facts = f
	return err
}

func (s *tchState) cardReadsNever(want, never string) error {
	if string(s.facts.State) == never {
		return fmt.Errorf("the card reads %s with no approval answer recorded", never)
	}
	if string(s.facts.State) != want {
		return fmt.Errorf("the card reads %s, want %s", s.facts.State, want)
	}
	if s.facts.Decision != "" || s.facts.Result != nil {
		return fmt.Errorf("the card holds evidence the journal has not recorded: decision %q result %+v", s.facts.Decision, s.facts.Result)
	}
	return nil
}

func (s *tchState) drawnStateNotLabel(want, notState string) error {
	for _, lang := range ui.Langs {
		env := ui.Req{Lang: lang}
		h, err := toolcard.HTML(env, s.facts)
		if err != nil {
			return err
		}
		out := h.String()
		if !strings.Contains(out, `data-state="`+want+`"`) {
			return fmt.Errorf("%s: the drawn card has no data-state=%q:\n%s", lang, want, out)
		}
		running := env.T(msg.ToolcardRunning)
		if strings.Contains(out, `data-state="`+notState+`"`) || strings.Contains(out, ">"+running+"</span>") {
			return fmt.Errorf("%s: the drawn card shows %q:\n%s", lang, running, out)
		}
		if !strings.Contains(out, ">"+env.T(msg.ToolcardWaitingApproval)+"</span>") {
			return fmt.Errorf("%s: the badge is not the waiting-approval label:\n%s", lang, out)
		}
	}
	return nil
}

func (s *tchState) foldedAgain() error { return s.foldRuns(toolcard.Kind) }

func (s *tchState) stillReads(want string) error {
	return s.cardReadsNever(want, string(toolcard.Running))
}

// --- Scenario: Restart shows outcome unknown ---

// killedHolder starts this test binary again as the holder of a new session
// in a fresh temp home; once it has journaled c1's tool/call, approval/asked
// and approval/decided (allowed once) durably, with no tool/result, it is
// killed (SIGKILL / TerminateProcess), so no closer and no orderly close is
// ever written.
func (s *tchState) killedHolder(sid, call, state string) error {
	if call != tchCall || state != string(toolcard.Running) {
		return fmt.Errorf("the holder journals %s as running, not %s as %s", tchCall, call, state)
	}
	s.layout, s.sid = temphome.New(tchShortT{s.t}), sid
	ctx, cancel := context.WithTimeout(tchBG, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestE2E_tchKilledToolHolder$", "-test.count=1")
	cmd.Env = append(os.Environ(), tchHolderEnv+"="+s.layout.Root(), "DSH_E2E_TOOLCARD_HOLDER_SID="+sid)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the holder process: %w", err)
	}
	ready := make(chan string, 1)
	var said strings.Builder
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if rest, ok := strings.CutPrefix(sc.Text(), tchHolding); ok {
				ready <- rest
				break
			}
			said.WriteString(sc.Text() + "\n")
		}
		_, _ = io.Copy(io.Discard, out)
		close(ready)
	}()
	var got string
	select {
	case got = <-ready:
	case <-ctx.Done():
	}
	if got != sid {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("the holder did not report session %s ready (got %q):\n%s%s", sid, got, said.String(), stderr.String())
	}
	if err := cmd.Process.Kill(); err != nil {
		return fmt.Errorf("kill the holder: %w", err)
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState.Success() {
		return fmt.Errorf("the holder exited cleanly instead of being killed:\n%s", stderr.String())
	}
	return nil
}

// tchTerminalEnv names the binary this test binary runs on a pseudo-terminal
// when it is re-executed as the terminal host (init below).
const tchTerminalEnv = "DSH_E2E_TOOLCARD_TERMINAL_HOST"

func init() {
	if bin := os.Getenv(tchTerminalEnv); bin != "" {
		os.Exit(tchHostTerminal(bin, os.Args[1:]))
	}
}

func tchWithoutTerminalHost(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if !strings.HasPrefix(kv, tchTerminalEnv+"=") {
			out = append(out, kv)
		}
	}
	return out
}

var (
	tchLaunchLink = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	tchControl    = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
)

// tchShortT roots a temp home in a short directory of its own: dsh web binds
// its control socket at <home>/run/web-<hash>.sock, and under t.TempDir (named
// after this suite's long test name) that path exceeds the 108-byte limit of a
// Unix socket address.
type tchShortT struct{ *testing.T }

func (t tchShortT) TempDir() string {
	t.Helper()
	dir, err := os.MkdirTemp("", "tch")
	if err != nil {
		t.Fatalf("short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// restartAndFetch restarts the real dsh on the same home: this checkout's
// ./cmd/dsh built into a temp dir (the dshbin package, launcher.Build), started
// by testkit/launcher as `dsh web --port 0 --no-open` in a process tree of its
// own and stopped with it at cleanup. host.launch prints the launch link only
// on a character device (launch/component.go terminal), so dsh runs on a
// pseudo-terminal this test binary hosts, as testkit/scenarios does; the
// link is polled for with testkit/procwait, the owner signs in through it and
// fetches GET /sessions/{sid}.
func (s *tchState) restartAndFetch() error {
	mod, err := dshbin.ModuleDir()
	if err != nil {
		return err
	}
	bin := launcher.Build(s.t, mod, dshbin.DshPackage)
	self, err := os.Executable()
	if err != nil {
		return err
	}
	root := s.layout.Root()
	h := launcher.Spawn(s.t, launcher.Program{
		Argv: []string{self, "--home", root, "web", "--port", "0", "--no-open"},
		Env:  []string{tchTerminalEnv + "=" + bin, "DSH_HOME=" + root},
	})
	s.t.Cleanup(func() { _ = h.Stop() })
	ctx, cancel := context.WithTimeout(tchBG, 2*time.Minute)
	defer cancel()
	var link string
	exited := false
	if err := procwait.Poll(ctx, func() bool {
		link = tchLaunchLink.FindString(tchControl.ReplaceAllString(h.Stderr.String(), ""))
		select {
		case <-h.Process.Exited():
			exited = true
		default:
		}
		return link != "" || exited
	}); err != nil || link == "" {
		return fmt.Errorf("the restarted dsh web printed no launch link (exited=%v, %v):\nstdout:\n%s\nterminal:\n%s",
			exited, err, h.Stdout.String(), tchControl.ReplaceAllString(h.Stderr.String(), ""))
	}
	origin, _, _ := strings.Cut(link, "/?token=")
	if !strings.HasPrefix(origin, "http://127.0.0.1:") {
		return fmt.Errorf("dsh web listens on %s, not IPv4 loopback", origin)
	}
	client := &http.Client{Transport: &http.Transport{}, Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	s.t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Get(link)
	if err != nil {
		return err
	}
	resp.Body.Close()
	var cookie *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.CookieName(origin) {
			cookie = &http.Cookie{Name: ck.Name, Value: ck.Value}
		}
	}
	if cookie == nil {
		return fmt.Errorf("sign-in through the launch link answered %d and set no session cookie", resp.StatusCode)
	}
	req, err := http.NewRequest(http.MethodGet, origin+"/sessions/"+s.sid, nil)
	if err != nil {
		return err
	}
	req.AddCookie(cookie)
	resp, err = client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	s.status, s.body = resp.StatusCode, string(b)
	return err
}
func (s *tchState) pageAnswers(code int) error {
	if s.status != code {
		return fmt.Errorf("GET /sessions/%s answered %d, want %d:\n%s", s.sid, s.status, code, s.body)
	}
	return nil
}

var tchCardTag = regexp.MustCompile(`<div class="tc" data-call="([^"]*)" data-state="([^"]*)"`)

func (s *tchState) cardReads(call, want string) error {
	var states []string
	for _, m := range tchCardTag.FindAllStringSubmatch(s.body, -1) {
		if m[1] == call {
			states = append(states, m[2])
		}
	}
	if len(states) != 1 {
		return fmt.Errorf("the page draws %d cards for %s, want 1:\n%s", len(states), call, s.body)
	}
	if states[0] != want {
		return fmt.Errorf("the card for %s reads %s after the restart, want %s:\n%s", call, states[0], want, s.body)
	}
	card, err := tchCardFragment(s.body, call)
	if err != nil {
		return err
	}
	label := ui.Req{Lang: "en"}.T(msg.ToolcardOutcomeUnknown)
	badge := tchCardBadge.FindStringSubmatch(card)
	if badge == nil {
		return fmt.Errorf("the card for %s has no badge in its header:\n%s", call, card)
	}
	if badge[1] != label {
		return fmt.Errorf("the card for %s shows the %q badge, want %q:\n%s", call, badge[1], label, card)
	}
	if m := tchCancel.FindString(card); m != "" {
		return fmt.Errorf("the card for %s offers a cancel action (%q):\n%s", call, m, card)
	}
	return nil
}

var tchCardBadge = regexp.MustCompile(`^<div class="tc"[^>]*><header class="tc-call"><span class="k-badge"[^>]*>([^<]*)</span>`)

// tchCardFragment cuts the card of call out of body: from its opening
// <div class="tc" data-call="call" to the </div> that closes it, counting the
// nested divs of its arguments and output.
func tchCardFragment(body, call string) (string, error) {
	open := `<div class="tc" data-call="` + call + `"`
	start := strings.Index(body, open)
	if start < 0 {
		return "", fmt.Errorf("the page has no card for %s:\n%s", call, body)
	}
	depth := 0
	for i := start; i < len(body); {
		rest := body[i:]
		switch {
		case strings.HasPrefix(rest, "</div>"):
			depth--
			i += len("</div>")
			if depth == 0 {
				return body[start:i], nil
			}
		case strings.HasPrefix(rest, "<div") && len(rest) > 4 && (rest[4] == ' ' || rest[4] == '>'):
			depth++
			i += 4
		default:
			i++
		}
	}
	return "", fmt.Errorf("the card for %s is never closed:\n%s", call, body[start:])
}

var tchCancel = regexp.MustCompile(`(?i)(/sessions/[^"' >]*/cancel|hx-post="[^"]*cancel|data-action="cancel"|<button[^>]*>\s*cancel)`)

func (s *tchState) noCancelAction() error {
	if m := tchCancel.FindString(s.body); m != "" {
		return fmt.Errorf("the page offers a cancel action (%q):\n%s", m, s.body)
	}
	return nil
}

// TestE2E_tchKilledToolHolder is not a test of its own: it is the holder
// process the restart scenario starts and kills. Unless tchHolderEnv is set it
// returns at once.
func TestE2E_tchKilledToolHolder(t *testing.T) {
	root := os.Getenv(tchHolderEnv)
	if root == "" {
		return
	}
	sid := os.Getenv("DSH_E2E_TOOLCARD_HOLDER_SID")
	st, err := sqlite.OpenHome(tchBG, home.New(root))
	if err != nil {
		t.Fatalf("holder: open storage.db: %v", err)
	}
	r := cordis.New()
	r.Loggers().ClearExporters()
	h, err := session.NewService(r, st, session.Config{}).Create(tchBG, nil,
		session.CreateOptions{Header: session.Header{ID: sid, Cwd: t.TempDir()}})
	if err != nil {
		t.Fatalf("holder: create %s: %v", sid, err)
	}
	// The brackets a driver writes before it runs a call: turn, step, the
	// user's message and the assistant's tool use of c1; then the call is
	// logged, asked and allowed once, and its body is "running" when killed.
	user := tchMust(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("list the sources")))
	use := tchMust(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ToolUseBlock(tchCall, "shell", json.RawMessage(tchArgs))))
	drafts := []event.Draft{
		tchMust(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		tchMust(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		tchMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
		tchMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: use})),
		tchCallDraft(), tchAskedDraft(), tchDecidedDraft(approval.OutcomeAllowedOnce),
	}
	for _, d := range drafts {
		if _, err := h.Append(tchBG, d); err != nil {
			t.Fatalf("holder: append: %v", err)
		}
	}
	if _, err := h.Flush(tchBG); err != nil {
		t.Fatalf("holder: flush: %v", err)
	}
	fmt.Println(tchHolding + sid)
	select {} // held open until killed
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_tool_cards_with_honest_states(ctx *godog.ScenarioContext) {
	s := &tchState{t: tchOuterT}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = tchState{t: tchOuterT}
		return c, nil
	})

	ctx.Step(`^a tool card in each of the nine states, folded from its journal history$`, s.cardInEachState)
	ctx.Step(`^each card is rendered in "([^"]+)" and "([^"]+)"$`, s.renderedIn)
	ctx.Step(`^each rendering equals its committed golden under "([^"]+)"$`, s.equalsGoldens)
	ctx.Step(`^(\d+) goldens were compared$`, s.goldensCompared)

	ctx.Step(`^the journal of call "([^"]+)" records its tool/call and an approval/asked with no approval answer$`, s.askedNoAnswer)
	ctx.Step(`^the fold runs through the "([^"]+)" node definition$`, s.foldRuns)
	ctx.Step(`^the card reads "([^"]+)", never "([^"]+)"$`, s.cardReadsNever)
	ctx.Step(`^the drawn card's state attribute is "([^"]+)" and its badge is not the "([^"]+)" label$`, s.drawnStateNotLabel)
	ctx.Step(`^the same evidence is folded again$`, s.foldedAgain)
	ctx.Step(`^the card still reads "([^"]+)"$`, s.stillReads)

	ctx.Step(`^a stored session "([^"]+)" in a temp home whose last tool entry "([^"]+)" was "([^"]+)" when its process was killed$`, s.killedHolder)
	ctx.Step(`^the built "dsh web --port 0 --no-open" is restarted on the same home and the session page is fetched by the owner signed in through its launch link$`, s.restartAndFetch)
	ctx.Step(`^the page answers (\d+)$`, s.pageAnswers)
	ctx.Step(`^the card for "([^"]+)" reads "([^"]+)"$`, s.cardReads)
	ctx.Step(`^the page offers no cancel action$`, s.noCancelAction)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_tool_cards_with_honest_states(t *testing.T) {
	tchOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_tool_cards_with_honest_states,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_tool_cards_with_honest_states.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
