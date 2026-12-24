package termtools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm/usertermtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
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
	b, err := SendIn{Text: "ls", Keys: "Tab ctrl-c", Submit: true}.bytes()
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
	for name, want := range map[string]string{"escape": "\x1b", "up": "\x1b[A", "ENTER": "\r", "f1": "\x1bOP", "F12": "\x1b[24~", "ctrl-a": "\x01", "Ctrl-]": "\x1d", "alt-b": "\x1bb"} {
		if got, ok := keyBytes(name); !ok || string(got) != want {
			t.Errorf("%s = %q %v, want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"", "f0", "f13", "ctrl-1", "ctrl-", "alt-é", "shift-a", "x"} {
		if got, ok := keyBytes(name); ok {
			t.Errorf("%q = %q, want it refused", name, got)
		}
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

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 15s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
