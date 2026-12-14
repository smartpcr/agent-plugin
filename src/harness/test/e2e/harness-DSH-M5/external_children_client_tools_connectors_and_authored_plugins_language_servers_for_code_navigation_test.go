//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp/stdio"
	lsptool "github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stublsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// The e2e suite of Stage 5.5 (DH-D-CONNECT-5, C193): the lsp tool over
// lsp.service over an lsp.stdio provider whose server is the real stub-lsp
// program (service:stub-children), built once into a temp directory and set as
// the server's command, never found on PATH. Each scenario has its own temp
// workspace, message log and provider; what the server read is taken from the
// stub's log, and process exit from the operating system (procwait).

// lsnFixture's line 5 calls Target, declared on line 3 at character column 6.
const lsnFixture = "package a\n\nfunc Target() {}\n\nfunc use() { Target() }\n"

// lsnWait bounds every wait on a real child process.
const lsnWait = 30 * time.Second

var lsnSession = agent.Ref{Session: session.ID("lsp-e2e"), Incarnation: 1}

// lsnSuite is the suite's *testing.T and the stub-lsp program built on it, set by
// the TestE2E entrypoint before the scenarios run.
var lsnSuite struct {
	t   *testing.T
	bin string
}

type lsnState struct {
	root     string
	log      string
	count    string
	clk      *clock.Manual
	idle     time.Duration
	elapsed  time.Duration
	provider *stdio.Provider
	tool     *lsptool.Tool

	outputs []string
	// The position the non-BMP scenario asked for: one-based line and character.
	line, col int
	prefix    string
}

func (s *lsnState) dispose() {
	if s.provider != nil {
		ctx, cancel := context.WithTimeout(context.Background(), lsnWait)
		defer cancel()
		_ = s.provider.Close(ctx)
	}
}

func (s *lsnState) tempDir() (string, error) {
	if lsnSuite.t == nil {
		return "", errors.New("the suite's testing.T is not set: run through TestE2E_external_children_client_tools_connectors_and_authored_plugins_language_servers_for_code_navigation")
	}
	return filepath.EvalSymlinks(lsnSuite.t.TempDir())
}

// workspace makes the scenario's temp project root holding name with text.
func (s *lsnState) workspace(name, text string) error {
	root, err := s.tempDir()
	if err != nil {
		return err
	}
	scratch, err := s.tempDir()
	if err != nil {
		return err
	}
	s.root, s.log, s.count = root, filepath.Join(scratch, "messages.log"), filepath.Join(scratch, "count")
	return os.WriteFile(filepath.Join(root, name), []byte(text), 0o600)
}

func (s *lsnState) fixtureWorkspace(name string) error { return s.workspace(name, lsnFixture) }

// fileWithLine writes name whose line n is line, after n-1 filler lines.
func (s *lsnState) fileWithLine(name string, n int, doc *godog.DocString) error {
	line := strings.TrimRight(doc.Content, "\r\n")
	if strings.ContainsAny(line, "\r\n") {
		return fmt.Errorf("the line must be one line, got %q", line)
	}
	if n < 2 {
		return fmt.Errorf("line %d leaves no room for the package clause", n)
	}
	text := "package a\n" + strings.Repeat("\n", n-2) + line + "\n"
	return s.workspace(name, text)
}

// start mounts the provider on the stub program with o, cfg and clk, and the
// lsp tool over a router holding it.
func (s *lsnState) start(o stublsp.Options, cfg stdio.ServerConfig, clk lsp.Clock) error {
	if s.root == "" {
		return errors.New("no workspace: add a workspace step first")
	}
	if s.provider != nil {
		return errors.New("stublsp is already mounted")
	}
	if lsnSuite.bin == "" {
		return errors.New("stub-lsp is not built")
	}
	o.LogFile = s.log
	cfg.Command, cfg.Args = lsnSuite.bin, o.Flags()
	cfg.ExtensionToLanguage = map[string]string{".go": "go"}
	s.provider = stdio.NewProvider("stub", cfg, stdio.Options{Clock: clk,
		Plan: func(context.Context, stdio.ServerConfig, []string) (sandbox.Launch, error) {
			return sandbox.Trusted("e2e: the stub language server reads only its temp workspace"), nil
		}})
	svc := lsp.NewRouter(lsp.Config{})
	if err := svc.Register(s.provider); err != nil {
		return err
	}
	wd := workdirtest.New()
	wd.Set(lsnSession.Session, s.root, s.root)
	s.tool = lsptool.New(svc, lsptool.Config{}, lsptool.Options{Workdir: wd,
		Files: func() (fs.BoundedOpener, bool) { return local.New(), true }})
	return nil
}

func (s *lsnState) plainStub() error { return s.start(stublsp.Options{}, stdio.ServerConfig{}, nil) }

func (s *lsnState) crashingStub(n int) error {
	return s.start(stublsp.Options{CrashOn: n, CountFile: s.count}, stdio.ServerConfig{}, nil)
}

func (s *lsnState) idleStub(minutes int) error {
	s.clk = clock.NewManual(time.Unix(0, 0))
	s.idle = time.Duration(minutes) * time.Minute
	return s.start(stublsp.Options{}, stdio.ServerConfig{IdleTimeout: s.idle}, s.clk)
}

// call runs the lsp tool once, as the model would.
func (s *lsnState) call(in lsptool.In) (string, error) {
	if s.tool == nil {
		return "", errors.New("stublsp is not mounted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), lsnWait)
	defer cancel()
	out, err := s.tool.Run(ctx, in, tools.Run{CallID: fmt.Sprintf("c%d", len(s.outputs)+1), Agent: lsnSession})
	if err != nil {
		return "", fmt.Errorf("lsp %s: %w", in.Operation, err)
	}
	s.outputs = append(s.outputs, out)
	return out, nil
}

// symbolColumn is the one-based character column of the first whole-word sym on
// line n of name, read from the workspace.
func (s *lsnState) symbolColumn(name string, n int, sym string) (int, string, error) {
	b, err := os.ReadFile(filepath.Join(s.root, name))
	if err != nil {
		return 0, "", err
	}
	lines := strings.Split(string(b), "\n")
	if n < 1 || n > len(lines) {
		return 0, "", fmt.Errorf("%s has no line %d", name, n)
	}
	line := lines[n-1]
	i := strings.Index(line, sym)
	if i < 0 {
		return 0, "", fmt.Errorf("line %d of %s has no %q: %q", n, name, sym, line)
	}
	return utf8.RuneCountInString(line[:i]) + 1, line[:i], nil
}

func (s *lsnState) definitionAt(name string, n int, sym string) error {
	col, prefix, err := s.symbolColumn(name, n, sym)
	if err != nil {
		return err
	}
	s.line, s.col, s.prefix = n, col, prefix
	_, err = s.call(lsptool.In{Operation: "definition", FilePath: name, Line: n, Character: col})
	return err
}

func (s *lsnState) twoDefinitions(sym string, n int, name string) error {
	for i := range 2 {
		if err := s.definitionAt(name, n, sym); err != nil {
			return fmt.Errorf("definition call %d: %w", i+1, err)
		}
	}
	return nil
}

func (s *lsnState) bothAnswer(loc string) error {
	if len(s.outputs) != 2 {
		return fmt.Errorf("%d definition calls answered, want 2", len(s.outputs))
	}
	for i, out := range s.outputs {
		if !lsnHasLine(out, loc) {
			return fmt.Errorf("definition call %d answered\n%s\nwant the location line %q", i+1, out, loc)
		}
	}
	return nil
}

func lsnHasLine(out, want string) bool {
	for l := range strings.Lines(out) {
		if strings.TrimRight(l, "\r\n") == want {
			return true
		}
	}
	return false
}

// lsnMessage is one message the stub read, as its log holds it.
type lsnMessage struct {
	Method string `json:"method"`
	Params struct {
		TextDocument struct {
			URI     string `json:"uri"`
			Version int    `json:"version"`
			Text    string `json:"text"`
		} `json:"textDocument"`
		Position lsp.Position `json:"position"`
	} `json:"params"`
}

// lsnRun is one server process: its pid and the messages it read, in order.
type lsnRun struct {
	pid  int
	msgs []lsnMessage
}

// runs reads the stub's log: one run per process.
func (s *lsnState) runs() ([]lsnRun, error) {
	f, err := os.Open(s.log)
	if err != nil {
		return nil, fmt.Errorf("the stub wrote no log: %w", err)
	}
	defer f.Close()
	var out []lsnRun
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<22)
	for sc.Scan() {
		var head struct {
			PID int `json:"pid"`
		}
		if err := json.Unmarshal(sc.Bytes(), &head); err != nil {
			return nil, fmt.Errorf("log line %q: %w", sc.Text(), err)
		}
		if head.PID != 0 {
			out = append(out, lsnRun{pid: head.PID})
			continue
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("a message before any pid line: %q", sc.Text())
		}
		var m lsnMessage
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			return nil, fmt.Errorf("log line %q: %w", sc.Text(), err)
		}
		out[len(out)-1].msgs = append(out[len(out)-1].msgs, m)
	}
	return out, sc.Err()
}

func lsnMethods(r lsnRun) string {
	ms := make([]string, len(r.msgs))
	for i, m := range r.msgs {
		ms[i] = m.Method
	}
	return strings.Join(ms, ",")
}

func (s *lsnState) startedTimes(n int) error {
	runs, err := s.runs()
	if err != nil {
		return err
	}
	if len(runs) != n {
		return fmt.Errorf("the server was started %d times, want %d", len(runs), n)
	}
	return nil
}

// gone waits for pid to exit, bounded by lsnWait.
func lsnGone(pid int) error {
	ctx, cancel := context.WithTimeout(context.Background(), lsnWait)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool { return !subprocesstest.Alive(pid) }); err != nil {
		return fmt.Errorf("server process %d is still running: %w", pid, err)
	}
	return nil
}

func (s *lsnState) firstGone() error {
	runs, err := s.runs()
	if err != nil {
		return err
	}
	if len(runs) < 2 {
		return fmt.Errorf("%d server processes, want a crashed one and its replacement", len(runs))
	}
	if got := lsnMethods(runs[0]); !strings.HasSuffix(got, "textDocument/didOpen,textDocument/definition") {
		return fmt.Errorf("the first server's last request was not the crashing definition: %s", got)
	}
	return lsnGone(runs[0].pid)
}

// resent proves the restarted server was sent the retried query's document
// once, before the definition, with the version and text the crashed server
// last held.
//
// It does not prove that the open-document table is replayed. Every lsp call
// opens and closes its own document, so at the crash the table holds only this
// document, and Client.sync re-opens it on a fresh server with the same message
// whether or not Client.replay ran. A second document held open by a concurrent
// call does not help with a real server: its exit fails both pending calls
// together, and each retry syncs its own document in an order the test cannot
// fix. Replay therefore stays an open acceptance item of this scenario
// (docs/stories/harness-DSH-M5/implementation-plan.md, Stage 5.5).
func (s *lsnState) resent(name string) error {
	runs, err := s.runs()
	if err != nil {
		return err
	}
	if len(runs) != 2 {
		return fmt.Errorf("%d server processes, want 2", len(runs))
	}
	want, err := os.ReadFile(filepath.Join(s.root, name))
	if err != nil {
		return err
	}
	var before *lsnMessage
	for i := range runs[0].msgs {
		if m := &runs[0].msgs[i]; m.Method == "textDocument/didOpen" {
			before = m
		}
	}
	if before == nil {
		return fmt.Errorf("the first server was never sent %s: %s", name, lsnMethods(runs[0]))
	}
	got := lsnMethods(runs[1])
	if !strings.HasPrefix(got, "initialize,initialized,textDocument/didOpen,textDocument/definition") {
		return fmt.Errorf("the restarted server was not sent the open document before the definition: %s", got)
	}
	open := runs[1].msgs[2]
	if !strings.HasSuffix(open.Params.TextDocument.URI, "/"+name) || open.Params.TextDocument.URI != before.Params.TextDocument.URI {
		return fmt.Errorf("the re-sent document is %q, want %q", open.Params.TextDocument.URI, before.Params.TextDocument.URI)
	}
	if open.Params.TextDocument.Version != before.Params.TextDocument.Version {
		return fmt.Errorf("the re-sent version is %d, want the table's %d", open.Params.TextDocument.Version, before.Params.TextDocument.Version)
	}
	if open.Params.TextDocument.Text != string(want) {
		return fmt.Errorf("the re-sent text is %q, want %q", open.Params.TextDocument.Text, want)
	}
	if n := strings.Count(got, "textDocument/didOpen"); n != 1 {
		return fmt.Errorf("the restarted server was sent %d didOpens: %s", n, got)
	}
	return nil
}

func (s *lsnState) running(n int) error {
	if s.provider == nil {
		return errors.New("stublsp is not mounted")
	}
	if got := s.provider.Status().Running; got != n {
		return fmt.Errorf("the provider reports %d running servers, want %d", got, n)
	}
	return nil
}

// eventually waits for the provider to report n running servers.
func (s *lsnState) eventuallyRunning(n int) error {
	ctx, cancel := context.WithTimeout(context.Background(), lsnWait)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool { return s.provider.Status().Running == n }); err != nil {
		return s.running(n)
	}
	return nil
}

func (s *lsnState) startedBy(sym string, n int, name string) error {
	if err := s.definitionAt(name, n, sym); err != nil {
		return err
	}
	runs, err := s.runs()
	if err != nil {
		return err
	}
	if len(runs) != 1 || !subprocesstest.Alive(runs[0].pid) {
		return fmt.Errorf("want one live server after the call, got %+v", runs)
	}
	return s.running(1)
}

// armed waits for the client's idle timer on the fake clock.
func (s *lsnState) armed() error {
	if s.clk == nil {
		return errors.New("no fake clock: add the idle-timeout step first")
	}
	if !s.clk.BlockUntil(1, lsnWait) {
		return errors.New("the client armed no idle timer after the call")
	}
	return nil
}

// stillRunningAfter advances the fake clock by secs, short of the idle timeout:
// the timer stays pending and the server stays up.
func (s *lsnState) stillRunningAfter(secs int) error {
	if err := s.armed(); err != nil {
		return err
	}
	d := time.Duration(secs) * time.Second
	if d >= s.idle {
		return fmt.Errorf("%s is not short of the %s idle timeout", d, s.idle)
	}
	s.clk.Advance(d)
	s.elapsed += d
	if w := s.clk.Waiters(); w != 1 {
		return fmt.Errorf("%d timers pending %s into a %s idle timeout, want the idle timer", w, s.elapsed, s.idle)
	}
	runs, err := s.runs()
	if err != nil {
		return err
	}
	if !subprocesstest.Alive(runs[0].pid) {
		return fmt.Errorf("the server exited %s into a %s idle timeout", s.elapsed, s.idle)
	}
	return s.running(1)
}

// idleFor moves the fake clock until minutes have passed since the last request.
func (s *lsnState) idleFor(minutes int) error {
	if err := s.armed(); err != nil {
		return err
	}
	total := time.Duration(minutes) * time.Minute
	if total < s.elapsed {
		return fmt.Errorf("%s already passed", s.elapsed)
	}
	s.clk.Advance(total - s.elapsed)
	s.elapsed = total
	return nil
}

func (s *lsnState) serverGone() error {
	runs, err := s.runs()
	if err != nil {
		return err
	}
	if len(runs) != 1 {
		return fmt.Errorf("%d server processes, want the one that went idle", len(runs))
	}
	return lsnGone(runs[0].pid)
}

func (s *lsnState) askedToLeave() error {
	runs, err := s.runs()
	if err != nil {
		return err
	}
	if got := lsnMethods(runs[0]); !strings.HasSuffix(got, "shutdown,exit") {
		return fmt.Errorf("the idle server was not asked to shut down and exit: %s", got)
	}
	return nil
}

// lsnUTF16 counts the UTF-16 code units of text: two for a rune beyond the BMP.
func lsnUTF16(text string) int {
	n := 0
	for _, r := range text {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func (s *lsnState) sentUTF16() error {
	runs, err := s.runs()
	if err != nil {
		return err
	}
	var defs []lsnMessage
	for _, r := range runs {
		for _, m := range r.msgs {
			if m.Method == "textDocument/definition" {
				defs = append(defs, m)
			}
		}
	}
	if len(defs) != 1 {
		return fmt.Errorf("the stub read %d definition requests, want 1", len(defs))
	}
	runes := utf8.RuneCountInString(s.prefix)
	want := lsnUTF16(s.prefix)
	if want == runes {
		return fmt.Errorf("the line holds no character beyond the BMP before the symbol: %q", s.prefix)
	}
	got := defs[0].Params.Position
	if got.Line != s.line-1 || got.Character != want {
		return fmt.Errorf("position sent = %+v, want line %d character %d (UTF-16; %d characters)", got, s.line-1, want, runes)
	}
	return nil
}

func (s *lsnState) mapsBack() error {
	if len(s.outputs) != 1 {
		return fmt.Errorf("%d calls answered, want 1", len(s.outputs))
	}
	want := fmt.Sprintf("a.go:%d:%d", s.line, s.col)
	if !lsnHasLine(s.outputs[0], want) {
		return fmt.Errorf("definition answered\n%s\nwant the location line %q", s.outputs[0], want)
	}
	return nil
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_language_servers_for_code_navigation(ctx *godog.ScenarioContext) {
	s := &lsnState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.dispose()
		return c, nil
	})

	ctx.Step(`^a temporary workspace with the navigation fixture "([^"]*)"$`, s.fixtureWorkspace)
	ctx.Step(`^a temporary workspace file "([^"]*)" whose line (\d+) is:$`, s.fileWithLine)
	ctx.Step(`^stublsp$`, s.plainStub)
	ctx.Step(`^stublsp that crashes on navigation request (\d+)$`, s.crashingStub)
	ctx.Step(`^stublsp with an idle timeout of (\d+) minutes? on the fake clock$`, s.idleStub)

	ctx.Step(`^two definition calls run for "([^"]*)" on line (\d+) of "([^"]*)"$`, s.twoDefinitions)
	ctx.Step(`^both definition calls answer "([^"]*)"$`, s.bothAnswer)
	ctx.Step(`^the language server was started exactly (\d+) times$`, s.startedTimes)
	ctx.Step(`^the first server process is gone$`, s.firstGone)
	ctx.Step(`^the restarted server was re-sent the document "([^"]*)" before the definition, with the table's version and text$`, s.resent)
	ctx.Step(`^the provider reports (\d+) running servers?$`, s.eventuallyRunning)

	ctx.Step(`^a definition call for "([^"]*)" on line (\d+) of "([^"]*)" has started the server$`, s.startedBy)
	ctx.Step(`^the server is still running after (\d+) seconds without a request$`, s.stillRunningAfter)
	ctx.Step(`^no request arrives for (\d+) minutes$`, s.idleFor)
	ctx.Step(`^the server process is gone$`, s.serverGone)
	ctx.Step(`^the idle server was asked to shut down and exit$`, s.askedToLeave)

	ctx.Step(`^definition is requested at the character column of "([^"]*)" on line (\d+) of "([^"]*)"$`,
		func(sym string, n int, name string) error { return s.definitionAt(name, n, sym) })
	ctx.Step(`^the UTF-16 offset sent to stublsp counts each emoji as 2 units$`, s.sentUTF16)
	ctx.Step(`^the returned location maps back to the same line and character column$`, s.mapsBack)
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_language_servers_for_code_navigation(t *testing.T) {
	lsnSuite.t, lsnSuite.bin = t, stublsp.Build(t)
	t.Cleanup(func() { lsnSuite.t, lsnSuite.bin = nil, "" })
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_language_servers_for_code_navigation",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_language_servers_for_code_navigation,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"external_children_client_tools_connectors_and_authored_plugins_language_servers_for_code_navigation.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the language servers for code navigation scenarios failed")
	}
}
