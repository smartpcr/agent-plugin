package termtools

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm/usertermtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

const sid = session.ID("s1")

var caller = htools.Run{CallID: "c1", Agent: agent.Ref{Session: sid}}

// trustedSeam plans every start trusted.
type trustedSeam struct{}

func (trustedSeam) Describe(context.Context) []sandbox.Status { return nil }
func (trustedSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (trustedSeam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("termtools test: a shell the test starts"), nil
}

func service(t *testing.T) *terminal.Service {
	t.Helper()
	terms := terminal.New(nil, terminal.Options{})
	t.Cleanup(func() {
		if err := terms.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return terms
}

// echoTools is the tools over an echo program.
func echoTools(t *testing.T, cfg Config, set func(*Deps)) (*Tools, *terminal.Service, *usertermtest.Echo) {
	t.Helper()
	echo := &usertermtest.Echo{PromptText: "$ "}
	terms := service(t)
	dir := t.TempDir()
	wd := workdirtest.New()
	wd.Set(sid, dir, dir)
	deps := Deps{Terminals: terms, Resolver: &sandboxtest.Resolver{}, Sandbox: trustedSeam{}, Workdir: wd, Backends: map[string]terminal.Backend{"echo": echo}}
	if set != nil {
		set(&deps)
	}
	tl, err := New(deps, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tl.Close(context.Background()) })
	return tl, terms, echo
}

func open(t *testing.T, tl *Tools, in OpenIn) OpenOut {
	t.Helper()
	out, err := tl.Open(context.Background(), in, caller)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return out
}

// awaitOutput waits until shown holds for the caller's terminal id, checking
// again after each chunk of its output. The screen has a chunk before the
// attachment does, so no change is missed.
func awaitOutput(t *testing.T, terms *terminal.Service, id, what string, shown func() bool) {
	t.Helper()
	a, err := terms.Attach(ownerOf(caller.Agent), id, 0)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	defer a.Close()
	for deadline := time.After(10 * time.Second); !shown(); {
		select {
		case ev, ok := <-a.C:
			if !ok {
				t.Fatalf("the terminal's output ended before it showed %s", what)
			}
			a.Ack(len(ev.Bytes))
		case <-deadline:
			t.Fatalf("the terminal never showed %s", what)
		}
	}
}

func wantCode(t *testing.T, what string, err error, code herr.Reason) string {
	t.Helper()
	var e *htools.Error
	if !errors.As(err, &e) || e.Code != htools.Code(code) {
		t.Fatalf("%s: %v; want %s", what, err, code)
	}
	return e.Msg
}

func TestTerminalsBelongToTheirCaller(t *testing.T) {
	tl, terms, echo := echoTools(t, Config{}, nil)
	ctx := context.Background()
	out := open(t, tl, OpenIn{Name: "build", Cwd: "sub"})
	got := out.Terminal
	if got.Type != "echo" || got.Name != "build" || got.Control != "agent" || got.Status != "idle" || !strings.HasSuffix(got.Cwd, "sub") || !strings.Contains(out.Screen, "$") {
		t.Fatalf("open = %+v", out)
	}
	if owned := terms.List(terminal.Owner("agent-terminal:" + caller.Agent.String())); len(owned) != 1 {
		t.Fatalf("the caller owns %+v; want its terminal", owned)
	}
	other := htools.Run{CallID: "c2", Agent: agent.Ref{Session: "s2"}}
	_, err := tl.Read(ctx, ReadIn{SessionID: got.SessionID}, other)
	wantCode(t, "another agent's read", err, terminal.ReasonNotFound)
	if l, _ := tl.List(ctx, NoIn{}, other); len(l.Terminals) != 0 {
		t.Fatalf("another agent lists %+v", l)
	}
	_, err = tl.Open(ctx, OpenIn{Type: "fish"}, caller)
	wantCode(t, "an unknown type", err, terminal.ReasonUnknownType)

	if err := tl.Forget(ctx, other.Agent); err != nil || echo.Running() != 1 {
		t.Fatalf("forgetting another agent: %v, %d running; want 1", err, echo.Running())
	}
	if err := tl.Forget(ctx, caller.Agent); err != nil || echo.Running() != 0 {
		t.Fatalf("forgetting the caller: %v, %d running; want 0", err, echo.Running())
	}
	open(t, tl, OpenIn{})
	if err := tl.Close(ctx); err != nil || echo.Running() != 0 {
		t.Fatalf("unload: %v, %d running", err, echo.Running())
	}
	_, err = tl.Open(ctx, OpenIn{}, caller)
	wantCode(t, "an open after the unload", err, terminal.ReasonShutdown)
}

func TestSendTypesTextKeysThenEnterAndBoundsItsResult(t *testing.T) {
	b, err := SendIn{Text: "ls", Keys: "Tab ctrl-c", Submit: true}.bytes(false)
	if err != nil || string(b) != "ls\t\x03\r" {
		t.Fatalf("bytes = %q, %v", b, err)
	}
	tl, _, _ := echoTools(t, Config{MaxResultBytes: 8}, nil)
	ctx := context.Background()
	id := open(t, tl, OpenIn{}).Terminal.SessionID
	for _, in := range []SendIn{{SessionID: id}, {SessionID: id, Keys: "hyper-x"}} {
		_, err := tl.Send(ctx, in, caller)
		wantCode(t, "a send of nothing known", err, CodeInvalidInput)
	}
	out, err := tl.Send(ctx, SendIn{SessionID: id, Text: "0123456789abcdef"}, caller)
	if err != nil || len(out.Output) > 8 || !out.Truncated || !strings.Contains("0123456789abcdef", strings.TrimSpace(out.Output)) || out.Reason != string(terminal.InferredIdle) {
		t.Fatalf("send = %+v, %v; want the newest 8 bytes", out, err)
	}
	_, err = tl.Signal(ctx, SignalIn{SessionID: id, Signal: "kill"}, caller)
	wantCode(t, "an unknown signal", err, CodeInvalidInput)
	if s, err := tl.Signal(ctx, SignalIn{SessionID: id, Signal: "interrupt"}, caller); err != nil || !s.Delivered || s.Target == "" {
		t.Fatalf("signal = %+v, %v", s, err)
	}
}

func TestKeyBytes(t *testing.T) {
	for name, want := range map[string]string{"up": "\x1bOA", "Down": "\x1bOB", "right": "\x1bOC", "left": "\x1bOD", "home": "\x1bOH", "end": "\x1bOF", "delete": "\x1b[3~", "alt-b": "\x1bb"} {
		if got, ok := keyBytes(name, true); !ok || string(got) != want {
			t.Errorf("%s with application cursor keys = %q %v, want %q", name, got, ok, want)
		}
	}
	for name, want := range map[string]string{"escape": "\x1b", "up": "\x1b[A", "home": "\x1b[H", "ENTER": "\r", "f1": "\x1bOP", "F12": "\x1b[24~", "ctrl-a": "\x01", "Ctrl-]": "\x1d", "alt-b": "\x1bb"} {
		if got, ok := keyBytes(name, false); !ok || string(got) != want {
			t.Errorf("%s = %q %v, want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"", "f0", "f13", "ctrl-1", "ctrl-", "alt-é", "shift-a", "x"} {
		if got, ok := keyBytes(name, false); ok {
			t.Errorf("%q = %q, want it refused", name, got)
		}
	}
}

// typedInto is an echo that reports each write to its programs.
type typedInto struct {
	*usertermtest.Echo
	typed chan string
}

type typedConn struct {
	terminal.Conn
	typed chan string
}

func (e typedInto) Start(ctx context.Context, req terminal.StartRequest) (terminal.Conn, error) {
	c, err := e.Echo.Start(ctx, req)
	return typedConn{c, e.typed}, err
}

func (c typedConn) Write(p []byte) (int, error) {
	c.typed <- string(p)
	return c.Conn.Write(p)
}

// A program that turned application cursor keys on gets the arrows in that
// form, from both forms of the send.
func TestSendFollowsTheCursorKeyMode(t *testing.T) {
	typed := make(chan string, 8)
	tl, terms, _ := echoTools(t, Config{}, func(d *Deps) {
		d.Backends = map[string]terminal.Backend{"echo": typedInto{&usertermtest.Echo{PromptText: "$ "}, typed}}
	})
	root, _ := host(t)
	tab, _ := scope.TableKey.Lookup(root)
	sc, err := tab.New(root, "agent s1")
	if err != nil {
		t.Fatal(err)
	}
	reg := local.New(oneAgent{liveAgent{sc}})
	t.Cleanup(reg.Close)
	if err := errors.Join(second(reg.RegisterKind(root, JobKind)), second(reg.AttachController(sc.Ctx(), "test"))); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	owner := ownerOf(caller.Agent)
	id := open(t, tl, OpenIn{}).Terminal.SessionID
	// The echo prints the sequence, as a full-screen program does when it starts.
	if err := terms.Input(owner, id, []byte("\x1b[?1h")); err != nil {
		t.Fatal(err)
	}
	<-typed
	awaitOutput(t, terms, id, "application cursor keys", func() bool { return terms.List(owner)[0].CursorKeys })
	in := SendIn{SessionID: id, Keys: "up home"}
	if _, err := tl.Send(ctx, in, caller); err != nil {
		t.Fatal(err)
	}
	if got := <-typed; got != "\x1bOA\x1bOH" {
		t.Errorf("the send typed %q", got)
	}
	if _, err := tl.sendJob(ctx, reg, in, caller); err != nil {
		t.Fatal(err)
	}
	if got := <-typed; got != "\x1bOA\x1bOH" {
		t.Errorf("the background send typed %q", got)
	}
}

func TestReadPagesFromTheNewestLine(t *testing.T) {
	tl := &Tools{cfg: Config{MaxResultBytes: 100}}
	for _, c := range []struct {
		offset, count int
		want          string
	}{{0, 2, "c\nd"}, {1, 2, "b\nc"}, {3, 9, "a"}, {9, 1, ""}, {0, 0, "a\nb\nc\nd"}} {
		if got := tl.page("a\nb\nc\nd\n\n", c.offset, c.count); got.Text != c.want || got.Total != 4 {
			t.Errorf("page(%d, %d) = %+v, want %q", c.offset, c.count, got, c.want)
		}
	}
	if s, cut := tail("aé", 1); s != "" || !cut {
		t.Errorf("tail split a character: %q %v", s, cut)
	}
}

func TestAPersonsControlLeavesReadAndRelease(t *testing.T) {
	tl, terms, echo := echoTools(t, Config{}, nil)
	ctx := context.Background()
	id := open(t, tl, OpenIn{}).Terminal.SessionID
	if err := terms.TakeOver("user:s1", id); err != nil {
		t.Fatal(err)
	}
	_, err := tl.Send(ctx, SendIn{SessionID: id, Text: "x"}, caller)
	if msg := wantCode(t, "send", err, terminal.ReasonPersonControl); !strings.Contains(msg, ReadName) || !strings.Contains(msg, CloseName) {
		t.Fatalf("the refusal does not say what still works: %q", msg)
	}
	_, err = tl.Signal(ctx, SignalIn{SessionID: id, Signal: "interrupt"}, caller)
	wantCode(t, "signal", err, terminal.ReasonPersonControl)
	if _, err := tl.Read(ctx, ReadIn{SessionID: id}, caller); err != nil {
		t.Fatalf("read: %v", err)
	}
	if l, _ := tl.List(ctx, NoIn{}, caller); len(l.Terminals) != 1 || l.Terminals[0].Control != "person" {
		t.Fatalf("list = %+v; want person control", l)
	}
	if out, err := tl.End(ctx, SessionIn{SessionID: id}, caller); err != nil || out.Status != "released" || echo.Running() != 1 {
		t.Fatalf("close = %+v, %v, %d running; want released and running", out, err, echo.Running())
	}
	_, err = tl.Read(ctx, ReadIn{SessionID: id}, caller)
	wantCode(t, "a read after the release", err, terminal.ReasonNotFound)
}

// A shell keeps the policy it was launched with, so once plan mode clamps the
// session, a terminal opened before takes no input, in either form of the send.
func TestASendIntoATerminalWiderThanTheSessionIsRefused(t *testing.T) {
	r := &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}
	tl, _, _ := echoTools(t, Config{}, func(d *Deps) { d.Resolver = r })
	reg := local.New(noAgents{})
	t.Cleanup(reg.Close)
	ctx := context.Background()
	before := open(t, tl, OpenIn{}).Terminal.SessionID
	release, err := r.Clamp(sid, sandbox.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	in := SendIn{SessionID: before, Text: "echo x > file", Submit: true}
	_, err = tl.Send(ctx, in, caller)
	if msg := wantCode(t, "a send under the clamp", err, CodeWiderMode); !strings.Contains(msg, OpenName) {
		t.Fatalf("the refusal does not say to open a new terminal: %q", msg)
	}
	_, err = tl.sendJob(ctx, reg, in, caller)
	wantCode(t, "a background send under the clamp", err, CodeWiderMode)
	if got, err := tl.Read(ctx, ReadIn{SessionID: before}, caller); err != nil || strings.Contains(got.Text, "echo x") {
		t.Fatalf("read = %+v, %v; want a screen without the refused text", got, err)
	}

	during := open(t, tl, OpenIn{}).Terminal.SessionID
	if _, err := tl.Send(ctx, SendIn{SessionID: during, Text: "ls"}, caller); err != nil {
		t.Fatalf("a send into a terminal opened under the clamp: %v", err)
	}
	release()
	for _, id := range []string{before, during} {
		if _, err := tl.Send(ctx, SendIn{SessionID: id, Text: "ls"}, caller); err != nil {
			t.Fatalf("a send into %s after the clamp: %v", id, err)
		}
	}
}

func TestUserTerminalsAreForTheTopAgentOnly(t *testing.T) {
	var user *userterm.Service
	depth := 0
	set := func(d *Deps) {
		if _, err := d.Terminals.Register("user", &usertermtest.Echo{PromptText: "$ "}); err != nil {
			t.Fatal(err)
		}
		user = userterm.New(d.Terminals, userterm.Options{Type: "user"})
		d.User = func() (*userterm.Service, bool) { return user, true }
		d.Depth = func(agent.Ref) (int, error) { return depth, nil }
	}
	tl, _, _ := echoTools(t, Config{ReadUserTerminals: true}, set)
	ctx := context.Background()
	if _, err := user.Create(ctx, string(sid), "t1", proc.Size{Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	if l, err := tl.UserList(ctx, NoIn{}, caller); err != nil || len(l.Terminals) != 1 || l.Terminals[0].ID != "t1" {
		t.Fatalf("list = %+v, %v", l, err)
	}
	if r, err := tl.UserRead(ctx, UserReadIn{ID: "t1"}, caller); err != nil || !strings.Contains(r.Text, "$") {
		t.Fatalf("read = %+v, %v", r, err)
	}
	_, err := tl.UserRead(ctx, UserReadIn{ID: "t2"}, caller)
	wantCode(t, "an id nobody has", err, userterm.ReasonNotFound)

	depth = 1
	if ok, err := tl.seesUser(caller.Agent); ok || err != nil {
		t.Fatalf("a delegated agent sees them: %v %v", ok, err)
	}
	_, err = tl.UserRead(ctx, UserReadIn{ID: "t1"}, caller)
	wantCode(t, "a delegated agent's read", err, terminal.ReasonNotFound)

	depth = 0
	off, _, _ := echoTools(t, Config{}, set)
	_, err = off.UserList(ctx, NoIn{}, caller)
	wantCode(t, "the list while turned off", err, terminal.ReasonNotFound)
}

// blocked holds a call until the test opens it. The call then goes on as if it
// had not noticed that its context ended meanwhile.
type blocked struct{ entered, open chan struct{} }

func (b blocked) wait() { close(b.entered); <-b.open }

type blockedResolver struct {
	*sandboxtest.Resolver
	blocked
}

func (r blockedResolver) Resolve(ctx context.Context, req sandbox.Request) (sandbox.Policy, error) {
	r.wait()
	return r.Resolver.Resolve(context.WithoutCancel(ctx), req)
}

type blockedWorkdir struct {
	workdir.Lookup
	blocked
}

func (w blockedWorkdir) Access(s session.ID) (workdir.Access, error) {
	w.wait()
	return w.Lookup.Access(s)
}

// An agent that ends, or an unload, while terminal_open still resolves the
// policy or the directory: the open that goes on afterwards starts no shell.
func TestAnOpenOvertakenByItsAgentsEndStartsNoShell(t *testing.T) {
	ends := map[string]struct {
		end  func(*Tools) error
		code herr.Reason
	}{
		"agent":  {func(tl *Tools) error { return tl.Forget(context.Background(), caller.Agent) }, CodeFailed},
		"unload": {func(tl *Tools) error { return tl.Close(context.Background()) }, terminal.ReasonShutdown},
	}
	blocks := map[string]func(*Deps, blocked){
		"policy":  func(d *Deps, b blocked) { d.Resolver = blockedResolver{&sandboxtest.Resolver{}, b} },
		"workdir": func(d *Deps, b blocked) { d.Workdir = blockedWorkdir{d.Workdir, b} },
	}
	for end, e := range ends {
		for at, block := range blocks {
			t.Run(end+" ends during "+at, func(t *testing.T) {
				b := blocked{make(chan struct{}), make(chan struct{})}
				tl, terms, echo := echoTools(t, Config{}, func(d *Deps) { block(d, b) })
				opened := make(chan error, 1)
				var wg sync.WaitGroup
				t.Cleanup(wg.Wait)
				wg.Go(func() {
					_, err := tl.Open(context.Background(), OpenIn{}, caller)
					opened <- err
				})
				<-b.entered
				err := e.end(tl)
				close(b.open)
				if err != nil {
					t.Fatal(err)
				}
				wantCode(t, "the overtaken open", <-opened, e.code)
				if l := terms.List(ownerOf(caller.Agent)); echo.Started() != 0 || len(l) != 0 {
					t.Fatalf("%d shells started, %+v listed; want none", echo.Started(), l)
				}
				if len(tl.opens) != 0 {
					t.Fatalf("%d opens still filed", len(tl.opens))
				}
			})
		}
	}
}

// terminal_open whose first look at the screen fails ends the terminal, whose
// id the model never learns; one a person took over by then goes on as theirs.
func TestAFailedFirstReadLeavesTheAgentNoTerminal(t *testing.T) {
	ctx := context.Background()
	const person = terminal.Owner("person")
	rig := func(t *testing.T, meanwhile func(*terminal.Service, *usertermtest.Echo, string)) (*Tools, *terminal.Service, *usertermtest.Echo) {
		tl, terms, echo := echoTools(t, Config{}, nil)
		tl.read = func(_ terminal.Owner, id string) (string, uint64, error) {
			meanwhile(terms, echo, id)
			return "", 0, herr.New(terminal.ReasonScreenFailed, "broken")
		}
		_, err := tl.Open(ctx, OpenIn{}, caller)
		wantCode(t, "open", err, terminal.ReasonScreenFailed)
		return tl, terms, echo
	}

	t.Run("the agent's", func(t *testing.T) {
		_, terms, echo := rig(t, func(*terminal.Service, *usertermtest.Echo, string) {})
		if l := terms.List(ownerOf(caller.Agent)); echo.Running() != 0 || len(l) != 0 {
			t.Fatalf("%d shells run, %+v listed; want none", echo.Running(), l)
		}
	})
	t.Run("taken over", func(t *testing.T) {
		var id string
		tl, terms, echo := rig(t, func(s *terminal.Service, _ *usertermtest.Echo, opened string) {
			id = opened
			if err := s.TakeOver(person, id); err != nil {
				t.Error(err)
			}
		})
		if err := tl.Forget(ctx, caller.Agent); err != nil || echo.Running() != 1 {
			t.Fatalf("the agent's end: %v, %d shells run; want the person's", err, echo.Running())
		}
		if err := errors.Join(terms.Input(person, id, []byte("x")), terms.Close(ctx, person, id)); err != nil {
			t.Fatalf("the person's use of it: %v", err)
		}
	})
	t.Run("a failed close is retried when the agent ends", func(t *testing.T) {
		tl, _, echo := rig(t, func(_ *terminal.Service, e *usertermtest.Echo, _ string) { e.FailCloses.Store(1) })
		if echo.Running() != 1 {
			t.Fatalf("%d shells run after the failed close", echo.Running())
		}
		if err := tl.Forget(ctx, caller.Agent); err != nil || echo.Running() != 0 {
			t.Fatalf("the agent's end: %v, %d shells run; want none", err, echo.Running())
		}
	})
}

// A close that fails leaves the shell running and its owner filed: the next
// cleanup, by the agent's end or by the unload, finds it and ends it.
func TestAFailedCleanupCanBeRetried(t *testing.T) {
	ctx := context.Background()
	forget := func(tl *Tools) error { return tl.Forget(ctx, caller.Agent) }
	unload := func(tl *Tools) error { return tl.Close(ctx) }
	for name, c := range map[string]struct{ first, again func(*Tools) error }{
		"forget, then forget": {forget, forget},
		"forget, then unload": {forget, unload},
		"unload, then unload": {unload, unload},
		"unload, then forget": {unload, forget},
	} {
		t.Run(name, func(t *testing.T) {
			tl, _, echo := echoTools(t, Config{}, nil)
			open(t, tl, OpenIn{})
			echo.FailCloses.Store(1)
			if err := c.first(tl); err == nil || echo.Running() != 1 {
				t.Fatalf("the failed cleanup: %v, %d shells run; want an error and 1", err, echo.Running())
			}
			if err := c.again(tl); err != nil || echo.Running() != 0 {
				t.Fatalf("the retry: %v, %d shells run; want none", err, echo.Running())
			}
			if len(tl.owners) != 0 {
				t.Fatalf("still filed after the cleanup: %v", tl.owners)
			}
		})
	}
}

// slowClose is an echo whose closes wait for the test.
type slowClose struct {
	*usertermtest.Echo
	blocked
}

type slowConn struct {
	terminal.Conn
	blocked
}

func (s slowClose) Start(ctx context.Context, req terminal.StartRequest) (terminal.Conn, error) {
	c, err := s.Echo.Start(ctx, req)
	if err != nil || s.Started() > 1 {
		return c, err
	}
	return slowConn{c, s.blocked}, nil
}

func (c slowConn) Close(ctx context.Context) error {
	c.wait()
	return c.Conn.Close(ctx)
}

// A terminal opened while the owner's earlier ones are still closing keeps the
// owner filed, so the unload ends it.
func TestAnOpenDuringACleanupStaysFiled(t *testing.T) {
	ctx := context.Background()
	b := blocked{make(chan struct{}), make(chan struct{})}
	echo := &usertermtest.Echo{PromptText: "$ "}
	tl, _, _ := echoTools(t, Config{}, func(d *Deps) { d.Backends = map[string]terminal.Backend{"echo": slowClose{echo, b}} })
	open(t, tl, OpenIn{})
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	forgotten := make(chan error, 1)
	wg.Go(func() { forgotten <- tl.Forget(ctx, caller.Agent) })
	<-b.entered
	_, err := tl.Open(ctx, OpenIn{}, caller)
	close(b.open)
	if ferr := <-forgotten; err != nil || ferr != nil || echo.Running() != 1 {
		t.Fatalf("open: %v; forget: %v; %d shells run, want the later one", err, ferr, echo.Running())
	}
	if err := tl.Close(ctx); err != nil || echo.Running() != 0 {
		t.Fatalf("unload: %v, %d shells run; want none", err, echo.Running())
	}
}
