//go:build e2e

// Stage 8.5 (Agent Terminal Tools). The prefix of this file's names is att. The web
// host is booted as the wgi suite does; the pull request's proof is read and judged by
// the iwc and wte suites' readers, whose rules P-248 takes over from P-242 and P-224.
package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/terminals"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsconn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

const (
	attFeature = "hooks_review_webhooks_loops_oar_and_agent_terminals_agent_terminal_tools.feature"
	attBundle  = "../../../internal/boot/profile/bundles/x.termtools.yml"
	attPR      = 943
	attHeading = "## WSL proof without a lane (P-248)"
	// attWait bounds one turn or one change of a terminal; a send waits up to 30 s.
	attWait = 90 * time.Second
	// attLayer turns the bundle on over the shipped web profile, with the scripted
	// model's route. The shipped danger-full-access preset asks nobody and runs the
	// shell unconfined, as a test's folder has no sandbox grant on Windows.
	attLayer = `- insert:
    - id: route
      name: x.route
    - id: permissions
      name: permission.presets
      config:
        defaultPreset: danger-full-access
    - id: talk
      name: x.att-talk
    - id: sessions
      name: x.att-sessions
    - id: catalogue
      name: x.att-tools
    - id: signin
      name: x.att-auth
    - id: origin
      name: x.att-listen
- id: host.listen
  name: host.listen
  merge:
    port: 0
- id: host.launch
  name: host.launch
  merge:
    open: false
    print: false
- id: host.conversation
  name: host.conversation
  merge:
    route: ` + ttcFakeRoute + `
    models: [` + fakemodel.ModelName + `]
- id: x.termtools
  disabled: false
`
	attReads = `- id: x.termtools:tools
  name: x.terminal.tools
  merge:
    readUserTerminals: true
`
)

var attSuite struct {
	t  *testing.T
	kw map[string][]string
	pr *mcrSuite // set on first use, so that the first three rows need no gh
}

type attState struct {
	wteState
	host   attHost
	term   string // the model's terminal
	pid    int    // its shell
	read   string
	person *attPerson
	names  []string

	proof iwcBlock
	pins  []attPins
	facts iwcFacts
	base  wteFacts // CoverageDebt on the merge base

	own   []attCommit
	files []string
}

// ---- dsh web with the terminal tools ----

type attHost struct {
	tb       *mapcTB
	model    *fakemodel.Transport
	stderr   *testkit.Buffer
	talk     conversation.Commands
	sessions session.Service
	tools    tools.Service
	auth     auth.Service
	listen   listen.Listener
	session  session.ID
	calls    int
}

// attBoot starts dsh web in this process: the shipped x.termtools.yml as it is, and
// above it the layer an operator writes to turn it on.
func attBoot(tb *mapcTB, layer string) attHost {
	return attBootWith(tb, attBundle, layer, func(rt http.RoundTripper) http.RoundTripper { return rt })
}

// attBootWith is attBoot for another shipped bundle, with the scripted model behind wire
// and more items in the catalog.
func attBootWith(tb *mapcTB, bundle, layer string, wire func(http.RoundTripper) http.RoundTripper, more ...catalog.Item) attHost {
	root := temphome.Short(tb)
	h := attHost{tb: tb, model: fakemodel.NewTransport(tb), stderr: &testkit.Buffer{}}
	operator := filepath.Join(root, "operator.yml")
	temphome.Write(tb, operator, layer)
	talk, sessions, reg := make(chan conversation.Commands, 1), make(chan session.Service, 1), make(chan tools.Service, 1)
	signin, origin := make(chan auth.Service, 1), make(chan listen.Listener, 1)
	app := bootlaunch.NewApp()
	opts := boot.Options{
		Request: bootlaunch.Request{Args: []string{"dsh", profile.Web}, Cwd: root, Home: filepath.Join(root, "home"), Profile: profile.Web,
			Overlays: []string{hrdMust(filepath.Abs(bundle)), operator}, Environ: os.Environ()},
		Profile: mapcWeb(tb),
		Catalog: hrdMust(catalog.Build(append(builtin.Sets(), append([]catalog.Item{ttcRouteItem(wire(h.model)),
			ttcHandOver("x.att-talk", conversation.Key, talk), ttcHandOver("x.att-sessions", session.Key, sessions),
			ttcHandOver("x.att-tools", tools.Key, reg), ttcHandOver("x.att-auth", auth.Key, signin),
			ttcHandOver("x.att-listen", listen.Key, origin)}, more...))...)),
		App: app, Stderr: h.stderr, UserManager: mapcNoScope{}, SystemProxy: egress.NoSystemProxy,
	}
	done := make(chan int, 1)
	go func() { done <- boot.Process(context.Background(), opts) }()
	tb.Cleanup(func() {
		app.Stop(bootlaunch.Requested, output.OK)
		select {
		case status := <-done:
			if status != output.OK {
				tb.Errorf("web stopped with %d:\n%s", status, h.stderr)
			}
		case <-time.After(attWait):
			tb.Errorf("web did not return after the stop:\n%s", h.stderr)
		}
	})
	select {
	case <-app.Ready():
	case status := <-done:
		done <- status
		tb.Fatalf("web ended with %d before it was ready:\n%s", status, h.stderr)
	case <-time.After(attWait):
		tb.Fatalf("web is not ready:\n%s", h.stderr)
	}
	h.talk, h.sessions = hrdMust(ttcReceive(talk, "the conversation commands")), hrdMust(ttcReceive(sessions, "the sessions"))
	h.tools, h.auth = hrdMust(ttcReceive(reg, "the tool registry")), hrdMust(ttcReceive(signin, "sign-in"))
	h.listen = hrdMust(ttcReceive(origin, "the listener"))
	return h
}

func (h *attHost) await(what string, cond func() bool) {
	ctx, cancel := context.WithTimeout(context.Background(), attWait)
	defer cancel()
	if procwait.Poll(ctx, cond) != nil {
		h.tb.Fatalf("timed out waiting for %s:\n%s", what, h.stderr)
	}
}

func (h *attHost) events() []event.Event {
	sess, ok := h.sessions.Get(h.session)
	if !ok {
		h.tb.Fatalf("the session %s is not live", h.session)
	}
	return hrdMust(sess.Read(context.Background(), 0, 10000))
}

// call has the model make one tool call in a turn of its own, and returns the tool's
// result as the session logged it. between are the model's turns after the call and before
// its closing reply.
func (h *attHost) call(name string, args map[string]any, between ...fakemodel.Turn) (text string, failed bool) {
	ctx, cancel := context.WithTimeout(context.Background(), attWait)
	defer cancel()
	if h.session == "" {
		h.session = hrdMust(h.talk.Create(ctx, conversation.CreateRequest{Workspace: h.tb.TempDir()})).Session
	}
	h.calls++
	id := fmt.Sprintf("call_%d", h.calls)
	h.model.Script(fakemodel.Calls(fakemodel.Tool(id, name, string(hrdMust(json.Marshal(args))))))
	h.model.Script(append(between, fakemodel.Reply("done"))...)
	hrdMust(h.talk.Prompt(ctx, conversation.PromptRequest{Session: h.session, RequestID: id, Text: "Go on."}))
	var evs []event.Event
	h.await("the turn that calls "+name, func() bool {
		evs = h.events()
		ends := 0
		for _, e := range evs {
			if e.Type() == event.TurnEndType.Name() {
				ends++
			}
		}
		return ends == h.calls
	})
	for _, e := range evs {
		if e.Type() != event.ToolResult.Name() {
			continue
		}
		if p := hrdMust(event.ToolResult.Decode(e.Record())); p.CallID == id {
			text = mapcResultText(h.tb, p)
			h.tb.Logf("%s %v: error %v: %.600s", name, args, p.IsError, text)
			return text, p.IsError
		}
	}
	h.tb.Fatalf("the turn has no result of %s", name)
	return "", false
}

// ok is a call that must succeed, with its result decoded into out.
func (h *attHost) ok(name string, args map[string]any, out any) {
	text, failed := h.call(name, args)
	if failed {
		h.tb.Fatalf("%s failed: %s", name, text)
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		h.tb.Fatalf("%s returned %q: %v", name, text, err)
	}
}

// ---- the model's terminal ----

type attTerminal struct {
	SessionID string `json:"sessionId"`
	Type      string `json:"type"`
	Control   string `json:"control"`
}

var attPid = regexp.MustCompile(`pid=(\d+)`)

// open has the model open a terminal and ask its shell for the shell's process id.
func (s *attState) open() attTerminal {
	var out struct {
		Terminal attTerminal `json:"terminal"`
	}
	s.host.ok("terminal_open", map[string]any{}, &out)
	s.term = out.Terminal.SessionID
	ask := `echo "pid=$$"`
	switch {
	case out.Terminal.Type == "pwsh":
		ask = `echo "pid=$PID"`
	case runtime.GOOS == "windows":
		ask = `echo "pid=$(cat /proc/$$/winpid)"`
	}
	s.send(ask)
	s.host.await("the shell's process id", func() bool {
		m := attPid.FindStringSubmatch(s.screen())
		if m == nil {
			return false
		}
		s.pid = hrdMust(strconv.Atoi(m[1]))
		return true
	})
	if !subprocesstest.Alive(s.pid) {
		s.tb.Fatalf("the shell %d does not run", s.pid)
	}
	return out.Terminal
}

func (s *attState) send(line string) {
	var out struct{}
	s.host.ok("terminal_send", map[string]any{"sessionId": s.term, "text": line, "submit": true}, &out)
}

func (s *attState) screen() string {
	var out struct {
		Text string `json:"text"`
	}
	s.host.ok("terminal_read", map[string]any{"sessionId": s.term}, &out)
	return out.Text
}

func (s *attState) close(want string) {
	var out struct {
		Status string `json:"status"`
	}
	s.host.ok("terminal_close", map[string]any{"sessionId": s.term}, &out)
	if out.Status != want {
		s.tb.Fatalf("terminal_close reports %q, want %q", out.Status, want)
	}
}

func (s *attState) listed() []attTerminal {
	var out struct {
		Terminals []attTerminal `json:"terminals"`
	}
	s.host.ok("terminal_list", map[string]any{}, &out)
	return out.Terminals
}

func (s *attState) ended() {
	s.host.await(fmt.Sprintf("the shell %d to end", s.pid), func() bool { return subprocesstest.Exited(s.pid) })
}

// attHasLine tells what a command printed from the command line that names it.
func attHasLine(screen, want string) bool {
	return slices.ContainsFunc(strings.Split(screen, "\n"), func(l string) bool { return strings.TrimSpace(l) == want })
}

func (s *attState) opensSendsReads(line string) {
	s.open()
	s.send(line)
	s.read = s.screen()
}

func (s *attState) readHas(want string) {
	if !attHasLine(s.read, want) {
		s.tb.Fatalf("the read has no line %q:\n%s", want, s.read)
	}
}

func (s *attState) closesAll() {
	s.close("closed")
	s.ended()
	if ts := s.listed(); len(ts) != 0 {
		s.tb.Fatalf("terminals are left: %+v", ts)
	}
}

// ---- the person ----

// attPerson is a signed-in browser's socket to the agent's terminal.
type attPerson struct {
	conn    *wsconn.Conn
	mu      sync.Mutex
	control string
}

func (p *attPerson) controls() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.control
}

func (s *attState) watch() {
	client := &http.Client{Jar: hrdMust(cookiejar.New(nil)), Timeout: attWait}
	resp := hrdMust(client.Get(hrdMust(s.host.auth.Mint())))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.tb.Fatalf("signing in answers %s", resp.Status)
	}
	client.Timeout = 0 // the socket outlives a request
	origin := s.host.listen.Origin()
	ctx, cancel := context.WithCancel(context.Background())
	conn, _, err := wsconn.Dial(ctx, "ws"+strings.TrimPrefix(origin, "http")+"/api/terminals/"+string(s.host.session)+"/"+url.PathEscape(userterm.AgentID(s.term))+"/socket?ctl=1",
		wsconn.DialOptions{Client: client, Header: http.Header{"Origin": {origin}}})
	if err != nil {
		cancel()
		s.tb.Fatal(err)
	}
	p, gone := &attPerson{conn: conn}, make(chan struct{})
	go func() {
		defer close(gone)
		for {
			b, err := conn.Receive(ctx)
			if err != nil {
				return
			}
			var c terminals.Control
			if len(b) > 0 && b[0] == terminals.FrameControl && json.Unmarshal(b[1:], &c) == nil {
				p.mu.Lock()
				p.control = c.Control
				p.mu.Unlock()
			}
		}
	}()
	s.tb.Cleanup(func() { cancel(); _ = conn.Close(); <-gone; client.CloseIdleConnections() })
	s.person = p
}

func (s *attState) controlIs(want string) {
	s.host.await("the page to show "+want+" in control", func() bool { return s.person.controls() == want })
	if ts := s.listed(); len(ts) != 1 || ts[0].SessionID != s.term || ts[0].Control != want {
		s.tb.Fatalf("terminal_list shows %+v, want %s under %s", ts, s.term, want)
	}
}

func (s *attState) agentsTerminal() {
	if t := s.open(); t.Control != userterm.ControlAgent {
		s.tb.Fatalf("the new terminal is under %q", t.Control)
	}
	s.watch()
	s.controlIs(userterm.ControlAgent)
}

func (s *attState) types(line string) {
	ctx, cancel := context.WithTimeout(context.Background(), attWait)
	defer cancel()
	s.must(s.person.conn.Send(ctx, append([]byte{terminals.MsgInput}, line+"\r"...)))
}

func (s *attState) sendRefused(code string) {
	text, failed := s.host.call("terminal_send", map[string]any{"sessionId": s.term, "text": "echo refused", "submit": true})
	if !failed || !strings.Contains(text, code) {
		s.tb.Fatalf("terminal_send returned (error %v) %q, want %s", failed, text, code)
	}
}

func (s *attState) readsOn(want string) {
	s.host.await("the person's output on the screen", func() bool { s.read = s.screen(); return attHasLine(s.read, want) })
	if strings.Contains(s.read, "refused") {
		s.tb.Fatalf("the refused text was typed:\n%s", s.read)
	}
}

func (s *attState) releases(want string) {
	s.close(want)
	// The person's shell still answers: a dying one could be alive for a moment.
	mark := filepath.Join(s.tb.TempDir(), "kept")
	s.types("echo kept > '" + mark + "'")
	s.host.await("the person's shell to run a command", func() bool { return wteExists(mark) })
	if !subprocesstest.Alive(s.pid) {
		s.tb.Fatalf("the shell %d ended with the model's close", s.pid)
	}
}

// ---- the catalogue ----

func attNames(h attHost) (names []string) {
	for _, e := range h.tools.Catalogue() {
		names = append(names, e.Name)
	}
	return names
}

func (s *attState) hidden(a, b string) {
	for _, n := range []string{a, b} {
		if slices.Contains(s.names, n) {
			s.tb.Errorf("the catalogue has %s", n)
		}
	}
	if text, failed := s.host.call(a, map[string]any{}); !failed {
		s.tb.Errorf("the model called %s: %s", a, text)
	}
}

func (s *attState) shownWhenAsked() {
	names := attNames(attBoot(s.tb, attLayer+attReads))
	for _, n := range []string{"user_terminal_list", "user_terminal_read"} {
		if !slices.Contains(names, n) {
			s.tb.Errorf("the catalogue has no %s: %v", n, names)
		}
	}
}

// ---- the pull request (P-248) ----

func (s *attState) readPR() {
	if attSuite.pr != nil {
		return
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		s.tb.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	pr := &mcrSuite{t: attSuite.t, root: filepath.Clean(strings.TrimSpace(string(root))), pr: attPR}
	if _, err := pr.gh("auth", "status"); err != nil {
		s.tb.Fatalf("fail (preflight: service:github-test-repo): %v", err)
	}
	pr.head = strings.TrimSpace(hrdMust(pr.gh("pr", "view", fmt.Sprint(attPR), "--repo", mcrSlug, "--json", "headRefOid", "-q", ".headRefOid")))
	if out := hrdMust(pr.git("rev-parse", "--is-shallow-repository")); strings.TrimSpace(out) != "false" {
		s.tb.Fatal("fail (preflight: service:repo-files): the checkout is shallow")
	}
	for _, c := range []string{"refs/remotes/origin/main", pr.head} {
		s.fetched(pr, c, fmt.Sprintf("main refs/pull/%d/head", attPR))
	}
	attSuite.pr = pr
}

func (s *attState) readProof() {
	b, pins, err := attParse(hrdMust(attSuite.pr.description()))
	s.must(err)
	s.proof, s.pins = b, pins
	s.fetched(attSuite.pr, b.h, fmt.Sprintf("refs/pull/%d/head", attPR))
	s.tb.Logf("block %q, H %s", b.heading, b.h)
}

func (s *attState) readProofGit() {
	g, h := attSuite.pr, s.proof.h
	s.facts = hrdMust(iwcFactsOf(g, h, hrdMust(wteFactsOf(g, h, attPkgDir))))
	s.base = wteFacts{debt: map[string]int{}}
	for _, m := range wteDebtRow.FindAllStringSubmatch(hrdMust(g.git("show", s.facts.base+":tools/harness-gate/coverage.go")), -1) {
		s.base.debt[m[1]] = hrdMust(strconv.Atoi(m[2]))
	}
	s.after = hrdMust(wteAfter(g, "origin/main", h, g.head))
	s.tb.Logf("%d changed packages, %d commits after H", len(s.facts.packages), len(s.after))
}

// attPkgDir is P-248 (5)'s package of a changed file: that of its directory, for a
// file under testdata the one above, and ui/msg for its catalogue.
func attPkgDir(file string) string {
	dir, _, _ := strings.Cut(path.Dir(file), "/testdata")
	if strings.HasSuffix(dir, "/ui/msg/catalogue") {
		return path.Dir(dir)
	}
	return dir
}

var (
	attPkgRow = regexp.MustCompile("^\\| `([^`]+)` \\| (\\d+|none|no statements) \\|$")
	// attLane is the name of a WSL lane record or runner log; a refusal log is neither.
	attLane = regexp.MustCompile(`(^|[^\w-])(lanerun-)?wsl-[0-9a-f]{7,40}-\d{8}T`)
	attOldH = regexp.MustCompile("^- \\*\\*H:\\*\\* `([0-9a-f]{40})`, merge base with `origin/main` `([0-9a-f]{40})`")
	// attPinRow is a Pins run: host, package, merge base or not, number, -skip, start, end, exit, failing tests.
	attPinRow = regexp.MustCompile("^\\| (WSL|Windows) \\| \\*Pins\\*: `([^`]+)`( on the merge base)?, run (\\d+)(?:, `-skip '([^'`]+)'`)? \\| (\\S+Z) \\| (\\S+Z) \\| (\\d+) \\| `failing tests: ([^`|]+)` \\|$")
	attSkip   = regexp.MustCompile(`^\^(?:(Test\w+)|\((Test\w+(?:\|Test\w+)+)\))\$$`)
)

// attLatest is desc with its last P-248 block, whatever its heading's level, as a
// level-two section at the end. The block PR #943 merged with is of level three and has
// H and the merge base in one line, which becomes the two lines that iwcParseAs reads.
func attLatest(desc string) string {
	lines := strings.Split(strings.ReplaceAll(desc, "\r\n", "\n"), "\n")
	title := strings.TrimPrefix(attHeading, "## ")
	at, level := -1, 0
	for i, l := range lines {
		if marks, text, ok := strings.Cut(l, " "); ok && len(marks) > 1 && strings.Trim(marks, "#") == "" && strings.HasPrefix(text, title) {
			at, level = i, len(marks)
		}
	}
	if at < 0 || level == 2 {
		return desc
	}
	out := []string{""}
	for i, l := range lines[at:] {
		marks, _, ok := strings.Cut(l, " ")
		heading := ok && marks != "" && strings.Trim(marks, "#") == ""
		if i > 0 && heading && len(marks) <= level {
			break
		}
		if m := attOldH.FindStringSubmatch(l); m != nil {
			out = append(out, "- H: `"+m[1]+"`", "- Merge base with `origin/main`: `"+m[2]+"`")
			continue
		}
		if heading {
			l = l[level-2:]
		}
		out = append(out, l)
	}
	return desc + strings.Join(out, "\n")
}

// attPins is one host's Pins runs, by package and by "<package> on the merge base",
// each in the block's order. ownTests holds the last of each.
type attPins struct {
	wteHostProof
	runs map[string][]attPinRun
}

type attPinRun struct {
	iwcRun
	skip []string
}

// attParse reads the last P-248 block, and of each host its Pins runs.
func attParse(desc string) (iwcBlock, []attPins, error) {
	b, err := iwcParseAs(attLatest(desc), attHeading)
	if err != nil {
		return b, nil, fmt.Errorf("the latest block, of H %q: %w", b.h, err)
	}
	var pins []attPins
	for _, host := range wteHosts {
		sec, err := wteSection(b.text, "### "+host[0])
		if err != nil {
			return b, nil, err
		}
		h, err := attParsePins(host, sec)
		if err != nil {
			return b, nil, fmt.Errorf("%s: %w", host[0], err)
		}
		pins = append(pins, h)
	}
	return b, pins, nil
}

func attParsePins(host [2]string, sec []string) (attPins, error) {
	h := attPins{wteHostProof{name: host[0], goos: host[1], ownTests: map[string]wteRun{}, pins: map[string]wteCount{}, bases: map[string]wteCount{}}, map[string][]attPinRun{}}
	for _, l := range sec {
		if m := wteCountRow.FindStringSubmatch(l); m != nil {
			if _, twice := h.pins[m[1]]; twice {
				return h, fmt.Errorf("%s has two rows of counts", m[1])
			}
			n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
			h.pins[m[1]], h.bases[m[1]] = wteCount{n(2), n(3)}, wteCount{n(5), n(6)}
		}
		if !strings.HasPrefix(l, "|") || !strings.Contains(l, "*Pins*") {
			continue
		}
		m := attPinRow.FindStringSubmatch(l)
		if m == nil || m[1] != h.name {
			return h, fmt.Errorf("the Pins run %q cannot be read", l)
		}
		what := m[2] + m[3]
		r := attPinRun{iwcRun: iwcRun{wteRun: wteRun{label: "*Pins*: `" + m[2] + "`" + m[3] + ", run " + m[4], start: m[6], end: m[7], exit: m[8]}}}
		var err error
		if r.failing, err = iwcFailing(m[9]); err != nil {
			return h, err
		}
		if m[5] != "" {
			if r.skip, err = attSkipped(strings.ReplaceAll(m[5], `\|`, "|")); err != nil {
				return h, err
			}
		}
		out, quoted := wteQuote(sec, r.label)
		if !quoted && (r.exit != "0" || len(r.failing) > 0) {
			return h, fmt.Errorf("%s failed and has no quoted output", r.label)
		}
		for _, o := range out {
			r.out = append(r.out, iwcNumber.ReplaceAllString(o, ""))
		}
		before := h.runs[what]
		if m[4] != strconv.Itoa(len(before)+1) {
			return h, fmt.Errorf("%s is row %d of its runs", r.label, len(before)+1)
		}
		if len(before) > 0 {
			p := before[len(before)-1]
			if r.start <= p.start {
				return h, fmt.Errorf("%s did not start after the run before it", r.label)
			}
			if err := wteDistinct([]wteRun{p.wteRun, r.wteRun}); err != nil {
				return h, err
			}
		}
		h.runs[what] = append(before, r)
		h.ownTests[what] = r.wteRun
	}
	return h, nil
}

// attSkipped is the tests of a -skip pattern, which names whole tests only.
func attSkipped(pattern string) ([]string, error) {
	m := attSkip.FindStringSubmatch(pattern)
	if m == nil {
		return nil, fmt.Errorf("-skip %q does not name whole tests", pattern)
	}
	return slices.Sorted(slices.Values(strings.Split(m[1]+m[2], "|"))), nil
}

// attPackagesOK holds the block's list to the packages and the pins that git gives.
func attPackagesOK(b iwcBlock, f iwcFacts) error {
	errs := []error{b.namesOK(f)}
	named := map[string]string{}
	for _, l := range b.text {
		if m := attPkgRow.FindStringSubmatch(l); m != nil {
			named[iwcInternal+m[1]] = m[2]
		}
	}
	if len(named) != len(f.packages) {
		errs = append(errs, fmt.Errorf("the block lists %d changed packages, git gives %d", len(named), len(f.packages)))
	}
	for _, p := range f.packages {
		for _, host := range wteHosts {
			want := "none"
			if pin, ok := f.pin(p, host[1]); ok {
				want = strconv.Itoa(pin)
			} else if !f.code[p+"@"+host[1]] {
				want = "no statements"
			}
			if named[p] != want {
				errs = append(errs, fmt.Errorf("the block gives %s %q, %s has %q", p, named[p], host[0], want))
			}
		}
	}
	return errors.Join(errs...)
}

// attPinsKept refuses a pin that is "absent from or higher on the merge base", the
// acceptance scenario's words: one that the stage added, or lowered from the merge
// base's value. P-248 (5) says the same: "it adds none and lowers none".
func attPinsKept(f iwcFacts, base wteFacts) error {
	var errs []error
	for _, p := range f.packages {
		for _, host := range wteHosts {
			pin, ok := f.pin(p, host[1])
			if was, had := base.pin(p, host[1]); ok && (!had || was > pin) {
				errs = append(errs, fmt.Errorf("%s has the pin %d in %s, the merge base %d (found %v)", p, pin, host[0], was, had))
			}
		}
	}
	return errors.Join(errs...)
}

func attNoLane(b iwcBlock) error {
	for _, l := range b.text {
		if attLane.MatchString(l) {
			return fmt.Errorf("the block names a WSL lane record: %q", l)
		}
	}
	return nil
}

// attPinsOK is (v), for each host's Pins runs on H.
func attPinsOK(f iwcFacts, pins []attPins, committed time.Time) error {
	var errs []error
	for _, h := range pins {
		if err := f.pinsOK(h.wteHostProof); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", h.name, err))
		}
		for _, rs := range h.runs {
			for _, r := range rs {
				if start, err := time.Parse(time.RFC3339, r.start); err != nil || start.Before(committed) {
					errs = append(errs, fmt.Errorf("%s: %s started at %s, before H's commit at %s (%v)", h.name, r.label, r.start, committed, err))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// attPinRunsOK is (i) for every Pins run on H, the earlier ones included, and the one
// ground (v) leaves for a -skip.
func attPinRunsOK(b iwcBlock, f iwcFacts, pins []attPins) error {
	errs := []error{attShownSkips(b)}
	for _, h := range pins {
		for what, rs := range h.runs {
			pkg, onBase := strings.CutSuffix(what, " on the merge base")
			if !onBase {
				if err := attPinOrder(b, f, iwcHost{name: h.name, goos: h.goos}, pkg, rs); err != nil {
					errs = append(errs, fmt.Errorf("%s, %s: %w", h.name, what, err))
				}
				continue
			}
			var skip []string
			if on := h.runs[pkg]; len(on) > 0 {
				skip = on[len(on)-1].skip
			}
			for _, r := range rs {
				if !slices.Equal(r.skip, skip) {
					errs = append(errs, fmt.Errorf("%s: %s skips %q, the run on H %q", h.name, r.label, r.skip, skip))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// attPinOrder is P-248 (3)'s outside failure in a Pins run: at most three runs, each
// one after a failure that is not the stage's own; when the third fails too, one more
// run that skips exactly the tests that failed in it.
func attPinOrder(b iwcBlock, f iwcFacts, h iwcHost, pkg string, rs []attPinRun) error {
	last := rs[len(rs)-1]
	full := rs
	if len(last.skip) > 0 {
		full = rs[:len(rs)-1]
	}
	if len(full) == 0 || len(full) > 3 {
		return fmt.Errorf("%d runs without -skip, want one to three", len(full))
	}
	var errs []error
	if last.exit != "0" || len(last.failing) > 0 {
		errs = append(errs, fmt.Errorf("%s exits %s with the failing tests %v", last.label, last.exit, last.failing))
	}
	var aside []string
	for i, r := range full {
		third := i == 2
		if len(r.skip) > 0 {
			errs = append(errs, fmt.Errorf("%s skips %q before three runs have failed", r.label, r.skip))
		}
		if err := f.runOK(b, h, "Pins", r.iwcRun, third); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.label, err))
		}
		if (r.exit == "0") != (len(r.failing) == 0) {
			errs = append(errs, fmt.Errorf("%s exits %s with the failing tests %v", r.label, r.exit, r.failing))
		}
		if r.exit == "0" && i < len(rs)-1 {
			errs = append(errs, fmt.Errorf("%s passed, and another run follows it", r.label))
		}
		for _, t := range r.failing {
			if t.pkg != iwcInternal+pkg {
				errs = append(errs, fmt.Errorf("%s has the failing test %s of another package", r.label, t))
			}
			if third {
				aside = append(aside, t.name)
			}
		}
		if at := slices.IndexFunc(r.out, iwcCut.MatchString); at >= 0 {
			errs = append(errs, fmt.Errorf("%s did not run every test: %q", r.label, r.out[at]))
		}
	}
	slices.Sort(aside)
	if !slices.Equal(last.skip, aside) {
		errs = append(errs, fmt.Errorf("%s skips %q, and the tests set aside are %q", last.label, last.skip, aside))
	}
	return errors.Join(errs...)
}

// attShownSkips refuses a command line that leaves tests out: a Pins run shows its
// -skip in its own row, and Tests and Coverage have none.
func attShownSkips(b iwcBlock) error {
	pins := false
	var errs []error
	for _, l := range b.text {
		if !strings.HasPrefix(l, "- *Tests*, ") && !strings.HasPrefix(l, "- *Coverage*, ") && !strings.HasPrefix(l, "- *Pins*, ") {
			continue
		}
		pins = pins || strings.HasPrefix(l, "- *Pins*, ") && strings.Contains(l, " -coverprofile=")
		if strings.Contains(l, "-skip") || strings.Contains(l, "-run") {
			errs = append(errs, fmt.Errorf("the command leaves tests out: %q", l))
		}
	}
	if !pins {
		errs = append(errs, errors.New("the block does not show the Pins command"))
	}
	return errors.Join(errs...)
}

// laterThan settles which of P-248's two cases holds: code followed the first proof
// head, the only one the Windows record counts for, so H is a later one, and the
// judges after this step ask both hosts for runs.
func (s *attState) laterThan(first string) {
	if s.proof.h == first {
		s.tb.Fatalf("H is still %s", first)
	}
	hrdMust(attSuite.pr.git("merge-base", "--is-ancestor", first, s.proof.h))
}

func (s *attState) committedAt() time.Time {
	return hrdMust(time.Parse(time.RFC3339, strings.TrimSpace(hrdMust(attSuite.pr.git("show", "-s", "--format=%cI", s.proof.h)))))
}

// ---- the lane files (P-248 (1), (4)) ----

type attCommit struct {
	id          string
	diff, lanes []string // name-status of the whole commit, and under runs/
}

func (s *attState) readLanes(after string) {
	g := attSuite.pr
	for _, c := range mcrLines(hrdMust(g.git("log", "--first-parent", "--no-merges", "--format=%H", after+".."+g.head))) {
		s.own = append(s.own, attCommit{c, mcrLines(hrdMust(g.git("diff", "--name-status", c+"~1", c))),
			mcrLines(hrdMust(g.git("diff", "--name-status", c+"~1", c, "--", iwcRuns)))})
	}
	s.files = mcrLines(hrdMust(g.git("ls-tree", "-r", "--name-only", g.head+":"+iwcRuns)))
}

func (s *attState) laneBlobs(tab *godog.Table) {
	g := attSuite.pr
	for _, r := range tab.Rows {
		name, want := r.Cells[0].Value, r.Cells[1].Value
		s.names = append(s.names, name)
		if got := strings.TrimSpace(hrdMust(g.git("rev-parse", g.head+":"+iwcRuns+name))); got != want || !slices.Contains(s.files, name) {
			s.tb.Errorf("%s is the blob %s (listed %v), want %s", name, got, slices.Contains(s.files, name), want)
		}
	}
}

// attOneFiling wants one commit that changes lane files, and it to add names only.
func attOneFiling(own []attCommit, names []string) error {
	own = slices.DeleteFunc(slices.Clone(own), func(c attCommit) bool { return len(c.lanes) == 0 })
	if len(own) != 1 {
		return fmt.Errorf("%d commits change lane files, want one: %+v", len(own), own)
	}
	var want []string
	for _, n := range names {
		want = append(want, "A\t"+iwcRuns+n)
	}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(own[0].diff)); !slices.Equal(got, want) {
		return fmt.Errorf("%s changes %q, want %q", own[0].id, got, want)
	}
	return nil
}

func attNoWSL(files []string, commit string) error {
	for _, f := range files {
		if n := path.Base(f); strings.HasPrefix(n, "wsl-"+commit+"-") || strings.HasPrefix(n, "lanerun-wsl-"+commit+"-") {
			return fmt.Errorf("the PR head has the WSL lane file %s", f)
		}
	}
	return nil
}

// ---- godog ----

func InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_agent_terminal_tools(ctx *godog.ScenarioContext) {
	s := &attState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if attSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = attState{wteState: wteState{tb: &mapcTB{TB: attSuite.t}}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.tb == nil {
			return c, err
		}
		if cerr := s.tb.end(); cerr != nil {
			fmt.Printf("  -> error: cleanup: %s\n", strings.SplitN(cerr.Error(), "\n", 2)[0])
			return c, errors.Join(err, fmt.Errorf("cleanup: %w", cerr))
		}
		return c, err
	})
	(&mcrTrace{}).register(ctx, attSuite.kw)
	step := func(text string, f func()) {
		ctx.Step(mapcLit(text), func() error { return s.run(f) })
	}
	step1 := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return s.run(func() { f(a) }) })
	}
	table := func(text string, f func(*godog.Table)) {
		ctx.Step(mapcLit(text), func(tab *godog.Table) error { return s.run(func() { f(tab) }) })
	}
	judge := func(text string, f func() error) { step(text, func() { s.must(f()) }) }

	step("a dsh web host with the x.termtools bundle turned on and a real pseudo-terminal", func() { s.host = attBoot(s.tb, attLayer) })
	step1(`^the model opens a terminal, sends "([^"]*)" and reads it$`, s.opensSendsReads)
	step1(`^the read contains the line "([^"]*)"$`, s.readHas)
	step("after the model closes it no terminal is listed and no shell process is left", s.closesAll)

	step("a terminal that the model opened, which the agent controls", s.agentsTerminal)
	step1(`^a person types "([^"]*)" into it through the browser's socket$`, s.types)
	step("the terminal is under person control", func() { s.controlIs(userterm.ControlPerson) })
	step1(`^a following terminal_send from the model fails "([^"]*)" and types nothing$`, s.sendRefused)
	step1(`^terminal_read still returns the screen, with the line "([^"]*)"$`, s.readsOn)
	step1(`^terminal_close reports "([^"]*)" and the person's shell is still running$`, s.releases)
	step1(`^the shell ends when the person types "([^"]*)"$`, func(line string) { s.types(line); s.ended() })

	step("the tool catalogue is listed", func() { s.names = attNames(s.host) })
	table("it has the model's own terminal tools:", func(tab *godog.Table) {
		for _, r := range tab.Rows {
			if !slices.Contains(s.names, r.Cells[0].Value) {
				s.tb.Errorf("the catalogue has no %s: %v", r.Cells[0].Value, s.names)
			}
		}
	})
	ctx.Step(`^"([^"]*)" and "([^"]*)" are absent$`, func(a, b string) error { return s.run(func() { s.hidden(a, b) }) })
	step("a host whose layer sets readUserTerminals lists both", s.shownWhenAsked)

	step("this stage's pull request #943, read with gh, with origin/main and the PR head fetched", s.readPR)
	step(`its latest "WSL proof without a lane (P-248)" block, which names H`, s.readProof)
	step("the packages H changes, their pins on H and on the merge base, and the commits after H are read from git", s.readProofGit)
	judge("the block names H's merge base, and its packages and pins are those P-248 (5) gives for H", func() error { return attPackagesOK(s.proof, s.facts) })
	judge("no changed package has a pin on H that is absent from the merge base, or higher there, which would be a pin the stage lowered", func() error { return attPinsKept(s.facts, s.base) })
	judge("the block names no WSL lane record of this stage", func() error { return attNoLane(s.proof) })
	judge("every commit after H is a clean merge of main or changes only files under docs/", func() error { return wteAfterOK(s.after) })
	step1(`^H is a later commit than "([0-9a-f]{40})", so its Windows record no longer counts and Windows needs the runs that WSL needs$`, s.laterThan)
	judge("no run on H has a failure of the stage's own, and each started after H was committed", func() error { return s.facts.noOwnFailure(s.proof, s.committedAt()) })
	judge("the last Tests run on H exits 0 with an ok line for every changed package that has tests, but for tests P-242 (4) sets aside", func() error { return s.facts.testsOK(s.proof) })
	table("the last Tests run on H shows a PASS line for each of these tests:", func(tab *godog.Table) {
		var names []string
		for _, r := range tab.Rows {
			names = append(names, r.Cells[0].Value)
		}
		s.must(s.facts.passes(s.proof, names))
	})
	judge(`the last Coverage run on H shows no failed rule, no paid-off pin and no failed test binary of a changed package but for tests set aside there, which "own failures:" names`, func() error { return s.facts.coverageOK(s.proof) })
	judge("every changed package that has statements and no pin has a figure of 85 or more in that run, or a fallback run whose counts reach 85%", func() error { return s.facts.figuresOK(s.proof) })
	judge("every failed Pins run on H, the earlier ones included, failed only in tests P-242 (4) or P-248 (3) sets aside, and no run skips any other test", func() error { return attPinRunsOK(s.proof, s.facts, s.pins) })
	judge("every changed package with a pin has a Pins run on H that exits 0 and whose counts reach the pin or the merge base's figure", func() error { return attPinsOK(s.facts, s.pins, s.committedAt()) })

	step1(`^the PR's own commits after "([^"]*)" and the lane files at the PR head are read from git$`, s.readLanes)
	table("the PR head has these lane files with these blobs:", s.laneBlobs)
	judge("exactly one of those commits changes lane files, and its whole diff adds those three", func() error { return attOneFiling(s.own, s.names) })
	step1(`^no lane file at the PR head, in a subfolder either, is a WSL lane record or runner log of "([^"]*)"$`, func(commit string) { s.must(attNoWSL(s.files, commit)) })
}

func TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_agent_terminal_tools(t *testing.T) {
	kw, err := mcrKeywords(attFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	attSuite.t, attSuite.kw, attSuite.pr = t, kw, nil
	t.Cleanup(func() { attSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "hooks_review_webhooks_loops_oar_and_agent_terminals_agent_terminal_tools",
		ScenarioInitializer: InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_agent_terminal_tools,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{attFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the agent terminal tools scenarios failed")
	}
}

// ---- what the judges of P-248's own rules must take and refuse ----

// attSample is the iwc sample as a P-248 block, with x/worktree pinned at 60 and its
// Pins run in both sections.
func attSample() string {
	s := strings.ReplaceAll(iwcProof(nil, nil, "", "none"), "## No-lane proof (P-242)", attHeading)
	s = strings.Replace(s, "### Windows\n", "- *Pins*, in `src/harness`: `go test -tags= -count=1 -coverprofile=<file> ./internal/<package>`\n\n### Changed packages\n\n| `delegate/subagent` | none |\n| `x/worktree` | 60 |\n\n### Windows\n", 1)
	for _, h := range wteHosts {
		s = strings.Replace(s, "### "+h[0]+"\n", "### "+h[0]+"\n\n| "+h[0]+" | *Pins*: `x/worktree`, run 1 | 2026-12-27T01:00:00Z | 2026-12-27T01:05:00Z | 0 | `failing tests: none` |\n| `x/worktree` | 61 / 100 | 60 | not needed |\n", 1)
	}
	return s
}

// attDeeper puts the last block of desc one heading level down.
func attDeeper(desc string) string {
	at := strings.LastIndex(desc, attHeading)
	return desc[:at] + strings.NewReplacer("\n### Other", "\n### Other", "\n### ", "\n#### ").Replace("#"+desc[at:])
}

const attPinFail = "5:     process_test.go:88: launch took 6s\n6: --- FAIL: TestKill (6.00s)\n7: FAIL\n"

// attPinRuns is attSample with other Pins runs in WSL, an hour apart: one that failed
// for each output given, then, when skip or pass asks for it, one that passed.
func attPinRuns(pass bool, skip string, outs ...string) string {
	rows, quotes := "", ""
	row := func(i int, skip, exit, failing string) {
		rows += fmt.Sprintf("| WSL | *Pins*: `x/worktree`, run %d%s | 2026-12-27T%02d:00:00Z | 2026-12-27T%02d:05:00Z | %s | `failing tests: %s` |\n", i, skip, i, i, exit, failing)
	}
	for i, o := range outs {
		row(i+1, "", "1", "x/worktree: TestKill")
		quotes += fmt.Sprintf("\n*Pins*: `x/worktree`, run %d, WSL:\n\n```text\n%s```\n", i+1, o)
	}
	if skip != "" {
		skip = ", `-skip '" + skip + "'`"
	}
	if pass || skip != "" {
		row(len(outs)+1, skip, "0", "none")
	}
	s := attSample()
	old := "| WSL | *Pins*: `x/worktree`, run 1 | 2026-12-27T01:00:00Z | 2026-12-27T01:05:00Z | 0 | `failing tests: none` |\n"
	at := strings.Index(s, old)
	s = s[:at] + rows + s[at+len(old):]
	at = strings.LastIndex(s, "\n`own failures:")
	entry := "| WSL | `" + iwcH + "` | *Pins* | `x/worktree` | `TestKill` | `" + iwcKill + "` | 3 of 3 |\n"
	return strings.Replace(s[:at]+quotes+s[at:], "\n## Lanes\n", entry+"\n## Lanes\n", 1)
}

func attJudge(desc string, basePins map[string]int) error {
	b, pins, err := attParse(desc)
	if err != nil {
		return err
	}
	sub := iwcInternal + "delegate/subagent"
	has := map[string]bool{sub: true, iwcWT: true}
	f := iwcFacts{wteFacts: wteFacts{base: strings.Repeat("b", 40), packages: []string{sub, iwcWT}, debt: map[string]int{iwcWT: 60},
		code: map[string]bool{sub + "@linux": true, sub + "@windows": true, iwcWT + "@linux": true, iwcWT + "@windows": true}},
		tests:    map[string]map[string]bool{"linux": has, "windows": has},
		diff:     []string{"src/harness/internal/x/worktree/child_test.go"},
		declares: func(file, test string) bool { return file == iwcKill && test == "TestKill" }}
	committed := time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC)
	return errors.Join(attPackagesOK(b, f), attPinsKept(f, wteFacts{debt: basePins}), attNoLane(b), f.noOwnFailure(b, committed),
		f.testsOK(b), f.coverageOK(b), f.figuresOK(b), attPinRunsOK(b, f, pins), attPinsOK(f, pins, committed))
}

func TestAttTheProofIsJudgedByP248(t *testing.T) {
	kept, good := map[string]int{iwcWT: 60}, attSample()
	// Windows, the first section, stands on the merge base's figure.
	onBase := strings.Replace(good, "| `x/worktree` | 61 / 100 | 60 | not needed |",
		"| Windows | *Pins*: `x/worktree` on the merge base, run 1 | 2026-12-27T01:10:00Z | 2026-12-27T01:15:00Z | 0 | `failing tests: none` |\n| `x/worktree` | 59 / 100 | 60 | 118 / 200 |", 1)
	for name, s := range map[string]string{
		"clean runs": good, "the merge base's figure": onBase,
		"a refusal log named":                 strings.Replace(good, "No lane record", "`lockbusy-wsl-6c6435d-20261227T1144Z.txt` stays. No lane record", 1),
		"a pinned package never judged by 85": strings.ReplaceAll(good, "91.0%", "61.0%"),
		"a level-three block":                 strings.Replace(attDeeper(good), "- H: `"+iwcH+"`\n- Merge base with `origin/main`:", "- **H:** `"+iwcH+"`, merge base with `origin/main`", 1),
		"a Pins failure, then a pass":         attPinRuns(true, "", attPinFail),
		"a test set aside in Pins":            attPinRuns(false, "^TestKill$", attPinFail, attPinFail, attPinFail),
	} {
		if err := attJudge(s, kept); err != nil {
			t.Fatalf("%s: the proof is refused: %v", name, err)
		}
	}
	if err := attJudge(good, map[string]int{iwcWT: 59}); err != nil {
		t.Errorf("a pin the stage raised: the proof is refused: %v", err)
	}
	for name, was := range map[string]map[string]int{"a pin the stage added": nil, "a pin the stage lowered": {iwcWT: 61}} {
		if attJudge(good, was) == nil {
			t.Errorf("%s: the proof is accepted", name)
		}
	}
	thrice := attPinRuns(false, "^TestKill$", attPinFail, attPinFail, attPinFail)
	once, own := attPinRuns(true, "", attPinFail), strings.ReplaceAll(attPinFail, "process_test.go", "child_test.go")
	// Each case spoils the last match, which is WSL's where both hosts have it.
	for _, c := range []struct{ name, in, old, new string }{
		{"a package left out of the list", good, "| `delegate/subagent` | none |\n", ""},
		{"another pin", good, "| `x/worktree` | 60 |", "| `x/worktree` | 55 |"},
		{"a pinned package called unpinned", good, "| `x/worktree` | 60 |", "| `x/worktree` | none |"},
		{"a WSL lane record", good, "No lane record", "`wsl-6c6435d-20261227T1300Z.txt`. No lane record"},
		{"a WSL runner log", good, "No lane record", "`lanerun-wsl-6c6435d-20261227T1300Z.txt`. No lane record"},
		{"no Pins run", good, "| WSL | *Pins*", "| WSL | *Other*"},
		{"a failed Pins run", good, "01:05:00Z | 0 |", "01:05:00Z | 1 |"},
		{"a Pins run before H", good, "| 2026-12-27T01:00:00Z", "| 2026-12-25T01:00:00Z"},
		{"counts under the pin that round up to it", good, "61 / 100", "5999 / 10000"},
		{"no counts", good, "61 / 100", "61.0%"},
		{"counts under the merge base", onBase, "118 / 200", "119 / 200"},
		{"a failed run on the merge base", onBase, "01:15:00Z | 0 |", "01:15:00Z | 1 |"},
		{"no WSL section", good, "### WSL", "### Elsewhere"},
		{"a Pins failure with no entry for Pins", once, "| *Pins* | `x/worktree`", "| *Pins* | `x/other`"},
		{"a Pins failure of the stage's own, then a pass", attPinRuns(true, "", own), "", ""},
		{"a Pins failure not quoted", once, "run 1, WSL:", "run 9, WSL:"},
		{"a Pins failure the row does not name", once, "`failing tests: x/worktree: TestKill`", "`failing tests: none`"},
		{"a failed Pins run and no other", attPinRuns(false, "", attPinFail), "", ""},
		{"a fourth Pins run without -skip", attPinRuns(true, "", attPinFail, attPinFail, attPinFail), "", ""},
		{"a -skip after two failures", attPinRuns(false, "^TestKill$", attPinFail, attPinFail), "", ""},
		{"a -skip with no failure", attPinRuns(false, "^TestKill$"), "", ""},
		{"a -skip of another test", thrice, "^TestKill$", "^TestChild$"},
		{"a -skip of one more test", thrice, "^TestKill$", "^(TestChild|TestKill)$"},
		{"a -skip that is no whole name", thrice, "^TestKill$", "Test"},
		{"a panic in the third Pins run", thrice, "7: FAIL", "7: panic: test timed out"},
		{"a -skip in the Pins command", good, "-coverprofile=<file>", "-coverprofile=<file> -skip TestKill"},
		{"a -skip in the Tests command", good, "-race -v", "-race -skip TestKill -v"},
		{"no Pins command", good, "- *Pins*, in", "- Pins, in"},
		{"a -skip on the merge base alone", onBase, "on the merge base, run 1", "on the merge base, run 1, `-skip '^TestKill$'`"},
		{"two rows of counts", good, "| `x/worktree` | 61 / 100 | 60 | not needed |", "| `x/worktree` | 61 / 100 | 60 | not needed |\n| `x/worktree` | 62 / 100 | 60 | not needed |"},
	} {
		i := strings.LastIndex(c.in, c.old)
		if i < 0 {
			t.Fatalf("%s: the sample has no %q", c.name, c.old)
		}
		err := attJudge(c.in[:i]+c.new+c.in[i+len(c.old):], kept)
		if err == nil {
			t.Errorf("%s: the proof is accepted", c.name)
		}
		t.Logf("%s: %v", c.name, err)
	}
}

func TestAttTheLaneFilesAreFiledOnce(t *testing.T) {
	added := []string{"A\t" + iwcRuns + "x", "A\t" + iwcRuns + "y"}
	filed, code := attCommit{"a", added, added}, attCommit{"b", []string{"M\ta.go"}, nil}
	if err := attOneFiling([]attCommit{code, filed}, []string{"y", "x"}); err != nil {
		t.Fatal(err)
	}
	mixed := attCommit{"c", append(slices.Clone(added), "M\ta.go"), added}
	for name, own := range map[string][]attCommit{"none": {code}, "two": {filed, filed}, "one with code": {mixed}} {
		if attOneFiling(own, []string{"x", "y"}) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := attNoWSL([]string{"lockbusy-wsl-6c6435d-1.txt", "wsl-aaaaaaa-1.txt"}, "6c6435d"); err != nil {
		t.Error(err)
	}
	for _, f := range []string{"wsl-6c6435d-1.txt", "interrupted/lanerun-wsl-6c6435d-1.txt"} {
		if attNoWSL([]string{f}, "6c6435d") == nil {
			t.Errorf("%s: accepted", f)
		}
	}
}
