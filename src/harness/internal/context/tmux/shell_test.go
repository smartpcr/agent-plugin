package tmux_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/tmux"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// childRole re-executes the test binary as the fake bash; caseEnv picks what
// it does, since every probe runs the same tmux.Command.
const (
	childRole = "tmux-probe-child"
	caseEnv   = "FAKE_TMUX_CASE"
)

func TestMain(m *testing.M) {
	if code, ok := launch.ServeIfAsked(os.Args[1:], os.Stderr); ok {
		os.Exit(code)
	}
	if len(os.Args) == 3 && os.Args[1] == childRole {
		os.Exit(child(os.Args[2]))
	}
	os.Exit(m.Run())
}

// child is the fake bash: "answer" prints a reading of the pane its env names,
// "fail" is a missing tmux, "hang" never ends by itself.
func child(command string) int {
	if command != tmux.Command {
		return 2
	}
	switch os.Getenv(caseEnv) {
	case "answer":
		fmt.Println(strings.Join([]string{"work", "2", "editor", os.Getenv("TMUX_PANE"), "l", "/dev/pts/7"}, tmux.Sep))
		return 0
	case "fail":
		fmt.Println("tmux: command not found")
		return 127
	case "hang":
		<-time.After(time.Minute)
	}
	return 2
}

type fakeShell struct{ path string }

func (*fakeShell) Dialect() shellexec.Dialect { return shellexec.Bash }
func (s *fakeShell) Program() shellexec.Program {
	return shellexec.Program{Path: s.path, Edition: "fake", Source: shellexec.SourceConfig}
}
func (*fakeShell) Limits() shellexec.Limits { return shellexec.Limits{Grace: 100 * time.Millisecond} }
func (s *fakeShell) Argv(command string, _ func() (string, error)) ([]string, error) {
	return []string{s.path, childRole, command}, nil
}
func (*fakeShell) Defaults() []string { return nil }
func (*fakeShell) Unset() []string    { return nil }

// hostEnv passes the host environment and the request's entries.
type hostEnv struct{}

func (hostEnv) Environ(_ context.Context, entries []string) (subprocess.Env, error) {
	env := subprocess.Env(os.Environ())
	if dir := os.Getenv(subprocesstest.CoverDirEnv); dir != "" {
		env = append(env, subprocesstest.CoverDirEnv+"="+dir)
	}
	return append(env, entries...), nil
}

// resolver records the sessions it resolved and returns pol or err.
type resolver struct {
	sandbox.Resolver
	pol      sandbox.Policy
	err      error
	sessions []session.ID
}

func (r *resolver) Resolve(_ context.Context, req sandbox.Request) (sandbox.Policy, error) {
	r.sessions = append(r.sessions, req.Session)
	return r.pol, r.err
}

// shells is a registry holding a bash executor that runs the fake.
func shells(t *testing.T) *shellexec.Registry {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The limits are not under test: the stage is this test binary started again,
	// which can take longer than the product's 5 s on a loaded host. The context of
	// TestShellProbeRunsUnderTheSessionPolicy is longer than these limits for the
	// same reason.
	svc, err := local.New(context.Background(), local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	e, err := shellexec.New(&fakeShell{path: exe}, shellexec.Options{Sandbox: svc, Env: hostEnv{}})
	if err != nil {
		t.Fatal(err)
	}
	reg := shellexec.NewRegistry()
	release, err := reg.Register(e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return reg
}

func env(c string) []string { return []string{caseEnv + "=" + c, "TMUX=" + host.TMUX, "TMUX_PANE=%3"} }

// DH-T-CONTEXT-8: the probe runs through the bash executor under the
// session's resolved policy with the contributor's TMUX_PANE; a command that
// failed reports its code, and a hung one ends with the context.
//
//dsh:test DH-T-CONTEXT-8
func TestShellProbeRunsUnderTheSessionPolicy(t *testing.T) {
	reg := shells(t)
	r := &resolver{pol: sandboxtest.Policy(sandbox.DangerFullAccess)}
	p := tmux.ShellProbe{Shells: reg, Resolver: r}
	a := agent.Ref{Session: "s1"}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	ans, err := p.Probe(ctx, a, tmux.Command, env("answer"))
	if err != nil || ans.ExitCode != 0 {
		t.Fatalf("answer: %+v, %v", ans, err)
	}
	if rd, _, ok := tmux.Parse(ans); !ok || rd.Pane != "%3" {
		t.Fatalf("answer %q parsed to %+v", ans.Stdout, rd)
	}
	if len(r.sessions) != 1 || r.sessions[0] != "s1" {
		t.Fatalf("resolved sessions %v", r.sessions)
	}

	if ans, err := p.Probe(ctx, a, tmux.Command, env("fail")); err != nil || ans.ExitCode != 127 {
		t.Fatalf("failed command: %+v, %v", ans, err)
	}

	short, stop := context.WithTimeout(ctx, 500*time.Millisecond)
	defer stop()
	if _, err := p.Probe(short, a, tmux.Command, env("hang")); err == nil {
		t.Fatal("a hung probe returned no error")
	}
}

// DH-T-CONTEXT-8: a probe that cannot run is an error, never an answer.
//
//dsh:test DH-T-CONTEXT-8
func TestShellProbeThatCannotRunIsAnError(t *testing.T) {
	ctx := context.Background()
	a := agent.Ref{Session: "s1"}
	denied := errors.New("sandbox/denied")
	for name, p := range map[string]tmux.ShellProbe{
		"no shells":      {Resolver: &resolver{}},
		"no resolver":    {Shells: shellexec.NewRegistry()},
		"no bash":        {Shells: shellexec.NewRegistry(), Resolver: &resolver{}},
		"policy refused": {Shells: shells(t), Resolver: &resolver{err: denied}},
		"zero policy":    {Shells: shells(t), Resolver: &resolver{}},
	} {
		if ans, err := p.Probe(ctx, a, tmux.Command, env("answer")); err == nil || ans != (tmux.Answer{}) {
			t.Fatalf("%s: %+v, %v", name, ans, err)
		}
	}
	p := tmux.ShellProbe{Shells: shellexec.NewRegistry(), Resolver: &resolver{}}
	if _, err := p.Probe(ctx, agent.Ref{}, tmux.Command, nil); err == nil {
		t.Fatal("a probe without a session ran")
	}
}

// HostFromEnv takes TMUX and TMUX_PANE from the environment; inheriting them
// gives no terminal of the host's own off Linux.
func TestHostFromEnv(t *testing.T) {
	h := tmux.HostFromEnv(func(k string) string {
		return map[string]string{"TMUX": "/tmp/tmux-1/default,1,0", "TMUX_PANE": "%9"}[k]
	})
	if h.TMUX != "/tmp/tmux-1/default,1,0" || h.Pane != "%9" {
		t.Fatalf("host %+v", h)
	}
	if h.TTY != "" && !strings.HasPrefix(h.TTY, "/dev/") {
		t.Fatalf("tty %q", h.TTY)
	}
}
