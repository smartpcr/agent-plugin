//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/tmux"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// The e2e suite of Stage 2.3: remote watch over the real fake ssh program
// (service:fake-ssh, DH-D-SANDBOX-10), the tmux terminal line built by the
// real contributor from fake shell-call results (DH-D-CONTEXT-11), and an MCP
// prompt template that becomes a human command over the real stub-mcp stdio
// program (service:stub-mcp, DH-D-CONNECT-10). The fake ssh and stub-mcp are
// built once per suite into temp directories; every scenario starts and stops
// its own connection, watch, cordis root and server.

// rwtWait bounds every wait on a real child, a watch event or a fake clock.
const rwtWait = 30 * time.Second

// rwtSuite is the suite's *testing.T and the programs built on it, set by the
// TestE2E entrypoint before the scenarios run.
var rwtSuite struct {
	t    *testing.T
	ssh  string
	stub string
}

type rwtState struct {
	// Remote watch.
	ws, rec, drop string
	// hold keeps the redial from reaching a helper while it exists; holding
	// says the connection is down and held there.
	hold    string
	holding bool
	sshOpts fakessh.Options
	conn    *ssh.Connection
	ctx     context.Context
	cancel  context.CancelFunc
	events  chan ssh.WatchEvent
	ended   chan error
	clk     *clock.Manual
	every   time.Duration
	seen    []ssh.WatchEvent

	// Terminal line.
	cases map[string]*rwtTmuxCase

	// Prompt commands.
	root     *cordis.Context
	mcpFiber *cordis.Fiber
	tools    tools.Service
	reg      *command.Registry
	scopeKey scope.Key
	handle   session.Handle
	inbox    *agent.Inbox
	target   command.Target
	lastRes  command.Result
	lastErr  error
}

func (s *rwtState) tempDir() (string, error) {
	if rwtSuite.t == nil {
		return "", errors.New("the suite's testing.T is not set: run through TestE2E_later_framework_pieces_and_small_tools_remote_watch_terminal_location_and_prompt_commands")
	}
	return filepath.EvalSymlinks(rwtSuite.t.TempDir())
}

// dispose ends the scenario's watch, connection, session and cordis root, in
// that order, so no child outlives its scenario.
func (s *rwtState) dispose() {
	if s.hold != "" {
		_ = os.Remove(s.hold)
	}
	if s.cancel != nil {
		s.cancel()
		if s.ended != nil {
			select {
			case <-s.ended:
			case <-time.After(rwtWait):
			}
		}
	}
	if s.conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), rwtWait)
		_ = s.conn.Close(ctx)
		cancel()
	}
	if s.handle != nil {
		s.handle.Close(context.Background())
	}
	if s.mcpFiber != nil {
		s.mcpFiber.Dispose()
	}
	if s.root != nil {
		s.root.Dispose()
	}
}

// ---- Remote watch -------------------------------------------------------

// remote prepares a fake remote: a workspace, a record file the fake writes
// its start/exit/cut lines to, and o for the connection.
func (s *rwtState) remote(o fakessh.Options) error {
	ws, err := s.tempDir()
	if err != nil {
		return err
	}
	scratch, err := s.tempDir()
	if err != nil {
		return err
	}
	s.ws, s.rec = ws, filepath.Join(scratch, "record")
	o.Record = s.rec
	s.sshOpts = o
	return nil
}

func (s *rwtState) watchingRemoteWithDrop() error {
	if err := s.remote(fakessh.Options{}); err != nil {
		return err
	}
	scratch, err := s.tempDir()
	if err != nil {
		return err
	}
	s.drop, s.hold = filepath.Join(scratch, "drop"), filepath.Join(scratch, "hold")
	s.sshOpts.Drop, s.sshOpts.Hold = s.drop, s.hold
	return nil
}

func (s *rwtState) nonWatchingRemote(helper string) error {
	switch helper {
	case "reports watch unsupported":
		return s.remote(fakessh.Options{NoWatch: true})
	case "predates fs.watch":
		return s.remote(fakessh.Options{OldHelper: true})
	}
	return fmt.Errorf("unknown helper %q", helper)
}

func (s *rwtState) writeFile(name string, n int) error {
	if s.ws == "" {
		return errors.New("no fake remote: add a fake ssh remote step first")
	}
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return os.WriteFile(filepath.Join(s.ws, name), b, 0o600)
}

// createFile creates name; while the connection is held down it also requires
// that no redialled helper started before or after the write, so the change is
// made during the outage and only the post-loss listing can report it.
func (s *rwtState) createFile(name string) error {
	if s.holding {
		if err := s.onlyFirstHelper("before " + name + " was created"); err != nil {
			return err
		}
	}
	if err := s.writeFile(name, 10); err != nil {
		return err
	}
	if s.holding {
		return s.onlyFirstHelper("after " + name + " was created")
	}
	return nil
}

// onlyFirstHelper requires a single "start" record: the redial is still held.
func (s *rwtState) onlyFirstHelper(when string) error {
	if n := s.count("start"); n != 1 {
		return fmt.Errorf("%d helpers started %s, want only the first: the redial was not held while the connection was down (record %q)",
			n, when, fakessh.Records(rwtSuite.t, s.rec))
	}
	return nil
}

func (s *rwtState) removeFile(name string) error { return os.Remove(filepath.Join(s.ws, name)) }

// startWatch opens the connection over the fake ssh and runs Watch on the
// workspace in the background; with every > 0 the poller runs on a fake clock.
func (s *rwtState) startWatch(every time.Duration) error {
	if s.ws == "" {
		return errors.New("no fake remote: add a fake ssh remote step first")
	}
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: s.ws, Program: rwtSuite.ssh, Env: s.sshOpts.Env(), Lease: 5 * time.Second}, nil)
	if err != nil {
		return err
	}
	s.conn = c
	s.ctx, s.cancel = context.WithTimeout(context.Background(), 2*time.Minute)
	o := ssh.WatchOptions{Path: "."}
	if every > 0 {
		s.every = every
		s.clk = clock.NewManual(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC))
		o.Poll, o.After = every, s.clk.After
	}
	s.events, s.ended = make(chan ssh.WatchEvent, 1024), make(chan error, 1)
	events, ended, ctx := s.events, s.ended, s.ctx
	go func() { ended <- c.Watch(ctx, o, func(e ssh.WatchEvent) { events <- e }) }()
	return nil
}

func (s *rwtState) startWatchNotify() error { return s.startWatch(0) }

func (s *rwtState) startWatchPolling(seconds int) error {
	return s.startWatch(time.Duration(seconds) * time.Second)
}

// endedErr is the error of a watch that ended while a step waited on it.
func (s *rwtState) endedErr(err error) error {
	return fmt.Errorf("the watch ended: %v", err)
}

// streamMode requires the watch's first event to be its mode, want.
func (s *rwtState) streamMode(want string) error {
	select {
	case e := <-s.events:
		if e.Kind != ssh.WatchMode {
			return fmt.Errorf("first event %+v, want the stream's mode", e)
		}
		if e.Mode != want {
			return fmt.Errorf("the stream says mode=%s, want mode=%s", e.Mode, want)
		}
		return nil
	case err := <-s.ended:
		return s.endedErr(err)
	case <-time.After(rwtWait):
		return errors.New("no mode event in time")
	}
}

// nextEvent is the next create, remove or resync; mode and change events are
// passed over (a file seen while it is being written may also change).
func (s *rwtState) nextEvent() (ssh.WatchEvent, error) {
	deadline := time.After(rwtWait)
	for {
		select {
		case e := <-s.events:
			if e.Kind == ssh.WatchMode || e.Kind == ssh.WatchChange {
				continue
			}
			s.seen = append(s.seen, e)
			return e, nil
		case err := <-s.ended:
			return ssh.WatchEvent{}, s.endedErr(err)
		case <-deadline:
			return ssh.WatchEvent{}, fmt.Errorf("no event in %s; seen so far %+v", rwtWait, s.seen)
		}
	}
}

func (s *rwtState) reports(want ssh.WatchEvent) error {
	e, err := s.nextEvent()
	if err != nil {
		return err
	}
	if e != want {
		return fmt.Errorf("the watcher reported %+v, want %+v (seen %+v)", e, want, s.seen)
	}
	return nil
}

func (s *rwtState) reportsCreate(name string) error {
	return s.reports(ssh.WatchEvent{Kind: ssh.WatchCreate, Name: name})
}

func (s *rwtState) reportsResync() error { return s.reports(ssh.WatchEvent{Kind: ssh.WatchResync}) }

// count is the number of record lines of event ("cut", "start").
func (s *rwtState) count(event string) int {
	n := 0
	for _, l := range fakessh.Records(rwtSuite.t, s.rec) {
		if strings.HasPrefix(l, event+" ") {
			n++
		}
	}
	return n
}

// dropConnection holds any redial first, then makes the fake end abruptly
// through its drop switch and waits until its record says the connection was
// cut. The connection stays down until it is restored.
func (s *rwtState) dropConnection() error {
	if s.drop == "" || s.hold == "" {
		return errors.New("the fake remote has no drop-connection switch")
	}
	if err := os.WriteFile(s.hold, nil, 0o600); err != nil {
		return err
	}
	s.holding = true
	if err := os.WriteFile(s.drop, nil, 0o600); err != nil {
		return err
	}
	if err := rwtEventually("the connection's cut", func() bool { return s.count("cut") > 0 }); err != nil {
		return err
	}
	return s.onlyFirstHelper("after the cut")
}

// restored releases the held redial and waits until a fresh helper started.
func (s *rwtState) restored() error {
	if !s.holding {
		return errors.New("the connection was not dropped")
	}
	if err := os.Remove(s.hold); err != nil {
		return err
	}
	s.holding = false
	return rwtEventually("the redial", func() bool { return s.conn.Dials() >= 2 && s.count("start") >= 2 })
}

func (s *rwtState) dialled(want int) error {
	if got := s.conn.Dials(); got != want {
		return fmt.Errorf("the connection was dialled %d times, want %d", got, want)
	}
	return nil
}

// reportedExactly compares every create, remove and resync the watch reported
// with the table: nothing is missing, reordered or reported twice.
func (s *rwtState) reportedExactly(table *godog.Table) error {
	var want []ssh.WatchEvent
	for i, row := range table.Rows {
		if i == 0 {
			continue
		}
		want = append(want, ssh.WatchEvent{Kind: strings.TrimSpace(row.Cells[0].Value), Name: strings.TrimSpace(row.Cells[1].Value)})
	}
	// Anything already delivered but not yet read counts too.
	for len(s.events) > 0 {
		if e := <-s.events; e.Kind != ssh.WatchMode && e.Kind != ssh.WatchChange {
			s.seen = append(s.seen, e)
		}
	}
	if !slices.Equal(s.seen, want) {
		return fmt.Errorf("the watcher reported %+v, want exactly %+v", s.seen, want)
	}
	return nil
}

func (s *rwtState) rewriteFile(name string, n int) error { return s.writeFile(name, n) }

// withinPolls advances the fake clock one interval at a time, each time until
// the poller waits again, at most n times, and requires want among the events.
func (s *rwtState) withinPolls(want ssh.WatchEvent, n int) error {
	if s.clk == nil {
		return errors.New("the watch is not polling on the fake clock")
	}
	var seen []ssh.WatchEvent
	for range n {
		if !s.clk.BlockUntil(1, rwtWait) {
			return s.pollerStuck("is not waiting on the clock")
		}
		s.clk.Advance(s.every)
		if !s.clk.BlockUntil(1, rwtWait) {
			return s.pollerStuck("did not wait again")
		}
		for len(s.events) > 0 {
			seen = append(seen, <-s.events)
		}
		if slices.Contains(seen, want) {
			return nil
		}
	}
	return fmt.Errorf("%+v was not reported within %d poll intervals; seen %+v", want, n, seen)
}

func (s *rwtState) pollerStuck(what string) error {
	select {
	case err := <-s.ended:
		return s.endedErr(err)
	default:
		return fmt.Errorf("the poller %s", what)
	}
}

func (s *rwtState) changeWithin(name string, n int) error {
	return s.withinPolls(ssh.WatchEvent{Kind: ssh.WatchChange, Name: name}, n)
}

func (s *rwtState) removeWithin(name string, n int) error {
	return s.withinPolls(ssh.WatchEvent{Kind: ssh.WatchRemove, Name: name}, n)
}

// ---- Terminal line ------------------------------------------------------

// rwtTmuxCase is one case's host, probe and what building its line gave.
type rwtTmuxCase struct {
	host   tmux.Host
	probe  tmux.Probe
	fake   *rwtProbe
	starts *atomic.Int32
	out    request.Output
	err    error
}

// rwtProbe is a fake shell call: it answers every probe with ans and counts.
type rwtProbe struct {
	ans   tmux.Answer
	calls int
}

func (p *rwtProbe) Probe(context.Context, agent.Ref, string, []string) (tmux.Answer, error) {
	p.calls++
	return p.ans, nil
}

// rwtAnswer is a probe's stdout naming pane on tty.
func rwtAnswer(pane, tty string) tmux.Answer {
	return tmux.Answer{Stdout: strings.Join([]string{"work", "2", "editor", pane, "b25d,80x24,0,0,3", tty}, tmux.Sep) + "\n"}
}

func (s *rwtState) tmuxCase(name string, c *rwtTmuxCase) error {
	if s.cases == nil {
		s.cases = map[string]*rwtTmuxCase{}
	}
	if _, dup := s.cases[name]; dup {
		return fmt.Errorf("case %q is given twice", name)
	}
	s.cases[name] = c
	return nil
}

const rwtTMUX = "/tmp/tmux-1000/default,123,0"

func (s *rwtState) paneAnswers(name, pane, tty, answered string) error {
	p := &rwtProbe{ans: rwtAnswer(answered, tty)}
	return s.tmuxCase(name, &rwtTmuxCase{host: tmux.Host{TMUX: rwtTMUX, Pane: pane, TTY: tty}, probe: p, fake: p})
}

// policyDenies is a real ShellProbe over a real bash executor whose session
// policy the resolver refuses; the executor's starter counts what it starts.
func (s *rwtState) policyDenies(name, pane, tty string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	starts := &atomic.Int32{}
	e, err := shellexec.New(&rwtShell{path: exe}, shellexec.Options{
		Sandbox: &rwtSeam{}, Env: rwtEnv{},
		Start: func(context.Context, subprocess.Spec) (shellexec.Process, error) {
			starts.Add(1)
			return nil, errors.New("the probe must not start")
		},
	})
	if err != nil {
		return err
	}
	reg := shellexec.NewRegistry()
	release, err := reg.Register(e)
	if err != nil {
		return err
	}
	rwtSuite.t.Cleanup(release)
	p := tmux.ShellProbe{Shells: reg, Resolver: &rwtResolver{err: errors.New("sandbox/denied: the session's policy refuses tmux")}}
	return s.tmuxCase(name, &rwtTmuxCase{host: tmux.Host{TMUX: rwtTMUX, Pane: pane, TTY: tty}, probe: p, starts: starts})
}

// onlyTMUX is the host as HostFromEnv reads an environment holding only TMUX,
// with a probe that would answer the pane on the host's terminal if asked.
func (s *rwtState) onlyTMUX(name, pane string) error {
	h := tmux.HostFromEnv(func(k string) string {
		if k == "TMUX" {
			return rwtTMUX
		}
		return ""
	})
	tty := h.TTY
	if tty == "" {
		tty = "/dev/pts/7"
	}
	p := &rwtProbe{ans: rwtAnswer(pane, tty)}
	return s.tmuxCase(name, &rwtTmuxCase{host: h, probe: p, fake: p})
}

func (s *rwtState) buildLines() error {
	if len(s.cases) == 0 {
		return errors.New("no case is given")
	}
	t0 := time.Date(2026, 3, 8, 6, 59, 30, 0, time.UTC)
	for _, c := range s.cases {
		ctr := tmux.Contributor{Host: c.host, Probe: c.probe, Now: func() time.Time { return t0 }}
		ctx, cancel := context.WithTimeout(context.Background(), rwtWait)
		c.out, c.err = ctr.Contribute(ctx, request.Input{Agent: agent.Ref{Session: "s-tmux", Incarnation: 1}, Turn: 1, Step: 1})
		cancel()
	}
	return nil
}

func (s *rwtState) caseOf(name string) (*rwtTmuxCase, error) {
	c, ok := s.cases[name]
	if !ok {
		return nil, fmt.Errorf("no case %q", name)
	}
	return c, nil
}

func (s *rwtState) lineStarting(name, prefix string) error {
	c, err := s.caseOf(name)
	if err != nil {
		return err
	}
	if c.err != nil || len(c.out.Messages) != 1 {
		return fmt.Errorf("case %s: %d lines, err %v; want one", name, len(c.out.Messages), c.err)
	}
	m := c.out.Messages[0]
	if got := m.Blocks()[0].Text.Text; !strings.HasPrefix(got, prefix) {
		return fmt.Errorf("case %s: line %q, want it to start %q", name, got, prefix)
	}
	if src, ok := m.Source(); !ok || src.Kind != request.KindTmux {
		return fmt.Errorf("case %s: the line's source is %+v, want %s", name, src, request.KindTmux)
	}
	return nil
}

func (s *rwtState) noLine(name string) error {
	c, err := s.caseOf(name)
	if err != nil {
		return err
	}
	if n := len(c.out.Messages); n != 0 {
		return fmt.Errorf("case %s yielded %d lines, want none: %q", name, n, c.out.Messages[0].Blocks()[0].Text.Text)
	}
	return nil
}

func (s *rwtState) deniedNoStart(name, word string) error {
	c, err := s.caseOf(name)
	if err != nil {
		return err
	}
	if c.starts == nil {
		return fmt.Errorf("case %s has no shell executor", name)
	}
	if n := c.starts.Load(); n != 0 {
		return fmt.Errorf("case %s started %d shell commands, want none", name, n)
	}
	if c.err == nil || !strings.Contains(c.err.Error(), word) {
		return fmt.Errorf("case %s: error %v, want one saying %q (the pipeline records it as skipped)", name, c.err, word)
	}
	return nil
}

func (s *rwtState) noProbe(name string) error {
	c, err := s.caseOf(name)
	if err != nil {
		return err
	}
	if c.err != nil {
		return fmt.Errorf("case %s: error %v, want none", name, c.err)
	}
	if c.fake == nil {
		return fmt.Errorf("case %s has no counting probe", name)
	}
	if c.fake.calls != 0 {
		return fmt.Errorf("case %s ran %d probes, want none", name, c.fake.calls)
	}
	return nil
}

// rwtShell is a bash whose program is the test binary; the executor's starter
// stands in for every launch, so it never runs.
type rwtShell struct{ path string }

func (*rwtShell) Dialect() shellexec.Dialect { return shellexec.Bash }
func (s *rwtShell) Program() shellexec.Program {
	return shellexec.Program{Path: s.path, Edition: "fake", Source: shellexec.SourceConfig}
}
func (*rwtShell) Limits() shellexec.Limits { return shellexec.Limits{Grace: 100 * time.Millisecond} }
func (s *rwtShell) Argv(command string, _ func() (string, error)) ([]string, error) {
	return []string{s.path, command}, nil
}
func (*rwtShell) Defaults() []string { return nil }
func (*rwtShell) Unset() []string    { return nil }

type rwtEnv struct{}

func (rwtEnv) Environ(_ context.Context, entries []string) (subprocess.Env, error) {
	return append(subprocess.Env(os.Environ()), entries...), nil
}

// rwtResolver refuses every session's policy with err.
type rwtResolver struct {
	sandbox.Resolver
	err error
}

func (r *rwtResolver) Resolve(context.Context, sandbox.Request) (sandbox.Policy, error) {
	return sandbox.Policy{}, r.err
}

// ---- Prompt commands ----------------------------------------------------

// rwtSeam is a sandbox.Service whose plan runs a program as is.
type rwtSeam struct{}

func (*rwtSeam) Describe(context.Context) []sandbox.Status { return nil }
func (*rwtSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (*rwtSeam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("e2e: the seam's plan of the stub MCP server built by the test"), nil
}

// rwtApprover allows every approval once.
type rwtApprover struct{ human.Registry }

func (*rwtApprover) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	return human.Answer{Outcome: human.OutcomeAllowedOnce}, human.Actor{Channel: "tui", Name: "alice"}, nil
}

var rwtModel = agent.Ref{Session: session.ID("prompts-model"), Incarnation: 1}

var rwtOwner = human.Actor{Channel: "cli", Name: "alice"}

func (s *rwtState) stubBuilt(prompt string) error {
	if rwtSuite.stub == "" {
		return errors.New("the stub MCP program is not built")
	}
	if prompt != "review(file)" {
		return fmt.Errorf("the stub exposes review(file), not %q", prompt)
	}
	return nil
}

// fleetStarts mounts scope, the tool service, the prompt service, approval, a
// resolver and the seam, the human command registry and the MCP component with
// the stub as a stdio server, and opens a session with an inbox for the owner.
func (s *rwtState) fleetStarts(server string) error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.root = root
	for _, use := range []func() (*cordis.Fiber, error){
		func() (*cordis.Fiber, error) { return root.Use(scope.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(core.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(prompt.Component, prompt.Config{}) },
	} {
		f, err := use()
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			return err
		}
	}
	var tab scope.Table
	g, err := root.Inject([]string{tools.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if s.tools, err = tools.Key.Get(c); err != nil {
			return err
		}
		tab, err = scope.TableKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		return err
	}
	if _, err := approval.Key.Provide(root, approval.New(approval.Config{Registry: &rwtApprover{}})); err != nil {
		return err
	}
	if _, err := sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{})); err != nil {
		return err
	}
	if _, err := sandbox.ServiceKey.Provide(root, sandbox.Service(&rwtSeam{})); err != nil {
		return err
	}
	s.reg = command.NewRegistry(tab)
	if _, err := command.Key.Provide(root, s.reg); err != nil {
		return err
	}
	child, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{server: {Command: []string{rwtSuite.stub}}}})
	if err == nil {
		err = child.Wait()
	}
	if err != nil {
		return err
	}
	s.mcpFiber = child
	sc, err := tab.New(root, "agent-a")
	if err != nil {
		return err
	}
	s.scopeKey = sc.Key()

	ctx := context.Background()
	h, err := session.NewService(root, memstore.New(), session.Config{}).Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s-prompts-e2e"}})
	if err != nil {
		return err
	}
	s.handle = h
	if s.inbox, err = agent.OpenInbox(ctx, h); err != nil {
		return err
	}
	s.target = command.Target{Agent: agent.Ref{Session: "s-prompts-e2e", Incarnation: 1}, Scope: s.scopeKey, Log: h, Inbox: s.inbox, Owner: rwtOwner.Name}
	return nil
}

// commandListed waits for the fleet to register the prompt's command and
// requires it in the human command list.
func (s *rwtState) commandListed(slash string) error {
	name := strings.TrimPrefix(slash, "/")
	if err := rwtEventually("the prompt command "+slash, func() bool { _, ok := s.reg.Lookup(s.scopeKey, name); return ok }); err != nil {
		return err
	}
	var listed []string
	for _, c := range s.reg.List(s.scopeKey) {
		listed = append(listed, c.Name)
	}
	if !slices.Contains(listed, name) {
		return fmt.Errorf("the human command list %v lacks %s", listed, name)
	}
	if name != fleet.CommandName("stub", "review") {
		return fmt.Errorf("%s is not the stub's review command %s", name, fleet.CommandName("stub", "review"))
	}
	return nil
}

func (s *rwtState) requiredArgument(slash, arg string) error {
	c, ok := s.reg.Lookup(s.scopeKey, strings.TrimPrefix(slash, "/"))
	if !ok {
		return fmt.Errorf("no command %s", slash)
	}
	if !c.OwnerOnly {
		return fmt.Errorf("%s is not owner-only", slash)
	}
	for f := range c.Args.Fields() {
		if f.Path == "/"+arg {
			if f.Kind != "string" || !f.Required {
				return fmt.Errorf("argument %s is %q required=%v, want a required string", arg, f.Kind, f.Required)
			}
			return nil
		}
	}
	return fmt.Errorf("%s has no argument %q", slash, arg)
}

// noPromptTool resolves the model's step view: the server's tool is there, no
// prompt of the server is, in full or deferred.
func (s *rwtState) noPromptTool(tool string) error {
	v, err := s.tools.Resolve(context.Background(), tools.Target{Agent: rwtModel})
	if err != nil {
		return err
	}
	defer v.Release()
	var names []string
	for _, d := range tools.Declared(v) {
		names = append(names, d.Name())
	}
	for _, d := range tools.Undisclosed(v) {
		names = append(names, d.Name())
	}
	if !slices.Contains(names, tool) {
		return fmt.Errorf("the model tool list %v lacks the server's tool %s", names, tool)
	}
	// The prompts come from the system under test: every mcp:<server>:<prompt>
	// command the bridge registered in the human command list.
	var prompts [][2]string
	for _, c := range s.reg.List(s.scopeKey) {
		parts := strings.SplitN(c.Name, ":", 3)
		if len(parts) == 3 && parts[0] == "mcp" && c.Name == fleet.CommandName(parts[1], parts[2]) {
			prompts = append(prompts, [2]string{parts[1], parts[2]})
		}
	}
	if len(prompts) == 0 {
		return errors.New("the human command list has no MCP prompt command to check against the model tool list")
	}
	for _, n := range names {
		for _, p := range prompts {
			if n == mcp.ToolName(p[0], p[1]) || n == p[1] {
				return fmt.Errorf("prompt %s of server %s reached the model as tool %q", p[1], p[0], n)
			}
		}
	}
	return nil
}

func (s *rwtState) ownerRuns(slash, args string) error {
	s.lastRes, s.lastErr = s.reg.Execute(context.Background(), s.target, rwtOwner, slash+" "+args)
	return nil
}

func (s *rwtState) refusedInvalid() error {
	if !errors.Is(s.lastErr, command.ErrInvalid) {
		return fmt.Errorf("the command gave %+v, %v; want %v", s.lastRes, s.lastErr, command.ErrInvalid)
	}
	if p := s.inbox.Pending(agent.ListNextTurn); len(p) != 0 {
		return fmt.Errorf("a refused command sent %+v", p)
	}
	return nil
}

func (s *rwtState) renderedMessage(name, server, text string) error {
	if s.lastErr != nil || s.lastRes.Outcome != command.OutcomeOK {
		return fmt.Errorf("the command gave %+v, %v; want ok", s.lastRes, s.lastErr)
	}
	want := fleet.RenderPrompt(server, name, []conn.PromptMessage{{Role: "user", Block: conn.Block{Type: "text", Text: text}}})
	p := s.inbox.Pending(agent.ListNextTurn)
	if len(p) != 1 {
		return fmt.Errorf("pending next-turn messages %+v, want the one rendered prompt", p)
	}
	if m := p[0]; m.By != rwtOwner.Name || m.Source != agent.SourceCommand || m.Text != want {
		return fmt.Errorf("message %+v, want %q sent by %s as a command", m, want, rwtOwner.Name)
	}
	return nil
}

// rwtEventually polls ok every 10ms for rwtWait.
func rwtEventually(what string, ok func() bool) error {
	if ok() {
		return nil
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(rwtWait)
	for {
		select {
		case <-tick.C:
			if ok() {
				return nil
			}
		case <-deadline:
			if ok() {
				return nil
			}
			return fmt.Errorf("timed out waiting for %s", what)
		}
	}
}

func InitializeScenario_later_framework_pieces_and_small_tools_remote_watch_terminal_location_and_prompt_commands(ctx *godog.ScenarioContext) {
	s := &rwtState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	ctx.Step(`^a fake ssh remote whose helper watches, with a drop-connection switch$`, s.watchingRemoteWithDrop)
	ctx.Step(`^a fake ssh remote whose helper (reports watch unsupported|predates fs\.watch)$`, s.nonWatchingRemote)
	ctx.Step(`^the remote directory holds the file "([^"]+)" of (\d+) bytes$`, s.writeFile)
	ctx.Step(`^a watch on the remote directory is started$`, s.startWatchNotify)
	ctx.Step(`^a watch on the remote directory is started, polling every (\d+) seconds? on the fake clock$`, s.startWatchPolling)
	ctx.Step(`^the watch stream says mode "([^"]+)"$`, s.streamMode)
	ctx.Step(`^the file "([^"]+)" is created on the remote$`, s.createFile)
	ctx.Step(`^the file "([^"]+)" is rewritten with (\d+) bytes on the remote$`, s.rewriteFile)
	ctx.Step(`^the file "([^"]+)" is removed on the remote$`, s.removeFile)
	ctx.Step(`^the watcher reports create "([^"]+)"$`, s.reportsCreate)
	ctx.Step(`^the watcher reports resync$`, s.reportsResync)
	ctx.Step(`^the connection is dropped$`, s.dropConnection)
	ctx.Step(`^the connection is restored$`, s.restored)
	ctx.Step(`^the connection was dialled (\d+) times$`, s.dialled)
	ctx.Step(`^the watcher reported exactly, in order:$`, s.reportedExactly)
	ctx.Step(`^the watcher reports change "([^"]+)" within (\d+) poll intervals of the fake clock$`, s.changeWithin)
	ctx.Step(`^the watcher reports remove "([^"]+)" within (\d+) poll intervals of the fake clock$`, s.removeWithin)

	ctx.Step(`^case "([^"]+)": the host is in pane "([^"]+)" on terminal "([^"]+)" and the probe answers pane "([^"]+)" on that terminal$`, s.paneAnswers)
	ctx.Step(`^case "([^"]+)": the host is in pane "([^"]+)" on terminal "([^"]+)" and the session's sandbox policy denies the probe$`, s.policyDenies)
	ctx.Step(`^case "([^"]+)": the host inherits only TMUX and the probe would answer pane "([^"]+)"$`, s.onlyTMUX)
	ctx.Step(`^the context line is built for each case$`, s.buildLines)
	ctx.Step(`^case "([^"]+)" yields a line starting "([^"]+)"$`, s.lineStarting)
	ctx.Step(`^case "([^"]+)" yields no line$`, s.noLine)
	ctx.Step(`^case "([^"]+)" started no shell command and its error says "([^"]+)"$`, s.deniedNoStart)
	ctx.Step(`^case "([^"]+)" ran no probe$`, s.noProbe)

	ctx.Step(`^the stub MCP server is built as a stdio program exposing the prompt "([^"]+)"$`, s.stubBuilt)
	ctx.Step(`^the fleet starts with the stub as server "([^"]+)"$`, s.fleetStarts)
	ctx.Step(`^"([^"]+)" is in the human command list$`, s.commandListed)
	ctx.Step(`^the command "([^"]+)" takes the required string argument "([^"]+)"$`, s.requiredArgument)
	ctx.Step(`^the model tool list has "([^"]+)" and no prompt entry$`, s.noPromptTool)
	ctx.Step(`^the owner runs "([^"]+)" with arguments '([^']*)'$`, s.ownerRuns)
	ctx.Step(`^the command is refused as invalid and nothing is sent$`, s.refusedInvalid)
	ctx.Step(`^the owner's next-turn message is prompt "([^"]+)" of server "([^"]+)" rendered as "([^"]+)"$`, s.renderedMessage)
}

func TestE2E_later_framework_pieces_and_small_tools_remote_watch_terminal_location_and_prompt_commands(t *testing.T) {
	// Both programs are built before the scenarios, so their temp directories
	// are removed after every scenario's children have exited.
	rwtSuite.t = t
	rwtSuite.ssh = fakessh.Build(t)
	rwtSuite.stub = stubmcp.Build(t)
	t.Cleanup(func() { rwtSuite.t, rwtSuite.ssh, rwtSuite.stub = nil, "", "" })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_later_framework_pieces_and_small_tools_remote_watch_terminal_location_and_prompt_commands,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"later_framework_pieces_and_small_tools_remote_watch_terminal_location_and_prompt_commands.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the remote watch, terminal location and prompt commands scenarios failed")
	}
}
