package hooks_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
)

// limit is the time bound of the hung hooks of the stage's scenarios.
const limit = 2 * time.Second

// stub is a hook that plays o, started without a shell.
func stub(bin string, o stubhook.Options) hooks.Command {
	return hooks.Command{Argv: append([]string{bin}, o.Args()...), Unconfined: true}
}

// line is stub as a shell command line, every word quoted.
func line(bin string, o stubhook.Options) hooks.Command {
	words := append([]string{bin}, o.Args()...)
	for i, w := range words {
		words[i] = "'" + w + "'"
	}
	return hooks.Command{Line: strings.Join(words, " "), Unconfined: true}
}

// gitBash is a Runner.Shell that also finds, on Windows, the bash beside the git
// on PATH: a Git installed elsewhere than %ProgramFiles% is set in configuration.
func gitBash(t *testing.T) func(shellexec.Host) (shellexec.Program, error) {
	t.Helper()
	return func(h shellexec.Host) (shellexec.Program, error) {
		p, err := bash.Find("", h)
		if err == nil || runtime.GOOS != "windows" {
			return p, err
		}
		g, ok := h.Search("git", nil)
		if !ok {
			return p, err
		}
		return bash.Find(filepath.Join(filepath.Dir(filepath.Dir(g)), "bin", "bash.exe"), h)
	}
}

// TestRunner runs the runner's cases against one build of the stub.
func TestRunner(t *testing.T) {
	bin := stubhook.Build(t)
	for name, test := range map[string]func(*testing.T, string){
		"outcomes at PreToolUse":        outcomes,
		"a hung hook and its child":     hungWithChild,
		"a cancelled hook":              cancelled,
		"input and environment":         inputAndEnvironment,
		"a confined hook":               confinedNeverFallsBack,
		"bounded runs, duplicates once": fireBounds,
	} {
		t.Run(name, func(t *testing.T) { test(t, bin) })
	}
}

// The process outcomes at PreToolUse with no onFailure: what each decides, both
// started directly and through the shell a hook file's command line uses.
func outcomes(t *testing.T, bin string) {
	for _, c := range []struct {
		name    string
		o       stubhook.Options
		bin     string
		want    hooks.Decision
		failure hooks.Failure
		reason  string
	}{
		{name: "exit 0 with JSON", o: stubhook.Options{Stdout: `{"systemMessage":"seen"}`}, want: hooks.None},
		{name: "exit 2", o: stubhook.Options{Exit: 2, Stderr: "not that"}, want: hooks.Deny, reason: "not that"},
		{name: "exit 7", o: stubhook.Options{Exit: 7, Stderr: "broke"}, want: hooks.None},
		{name: "missing", bin: stubhook.Missing(t), want: hooks.Deny, failure: hooks.FailureStart, reason: "hooks/start-failed"},
		{name: "killed", o: stubhook.Options{Die: true}, want: hooks.Deny, failure: hooks.FailureKilled, reason: "hooks/killed"},
		{name: "output bound", o: stubhook.Options{Flood: 5000}, want: hooks.Deny, failure: hooks.FailureOversize, reason: "hooks/output-bound"},
	} {
		for form, build := range map[string]func(string, stubhook.Options) hooks.Command{"program": stub, "shell": line} {
			t.Run(c.name+"/"+form, func(t *testing.T) {
				b := bin
				if c.bin != "" {
					b = c.bin
				}
				got := (&hooks.Runner{Shell: gitBash(t)}).Fire(t.Context(), hooks.PreToolUse,
					[]hooks.Hook{{Name: "guard", Command: build(b, c.o), Stdin: []byte("{}"), MaxOutput: 4096}}, 0, nil)
				m := hooks.Merge(hooks.PreToolUse, got, 0)
				if out := got[0].Output; m.Decision != c.want || out.Failure != c.failure || !strings.Contains(m.Reason, c.reason) {
					t.Fatalf("decision %s (%s), output %+v", m.Decision, m.Reason, out)
				}
				if c.want == hooks.Deny && !strings.Contains(m.Reason, `"guard"`) {
					t.Fatalf("the denial %q does not name the hook", m.Reason)
				}
			})
		}
	}
}

// hungTree runs test with a runner whose time limit passes once the hook that
// records to rec is running, however long its start took, and checks that the
// hook and its child are gone afterwards.
func hungTree(t *testing.T, test func(t *testing.T, r *hooks.Runner, rec string)) {
	t.Helper()
	rec := filepath.Join(t.TempDir(), "rec")
	test(t, whenRunning(t, rec), rec)
	runs := stubhook.Records(t, rec)
	if len(runs) != 1 || runs[0].Child == 0 {
		t.Fatalf("runs %+v", runs)
	}
	procwait.Until(t.Context(), t, func() bool {
		return !subprocesstest.Alive(runs[0].PID) && !subprocesstest.Alive(runs[0].Child)
	})
}

// recorded reports whether a stub has written its record to rec.
func recorded(rec string) bool {
	b, _ := os.ReadFile(rec)
	return strings.HasSuffix(string(b), "\n")
}

// whenRunning is a runner whose limit passes when a stub has recorded to rec; the
// hook must have been given the limit the test configured.
func whenRunning(t *testing.T, rec string) *hooks.Runner {
	var waits sync.WaitGroup
	t.Cleanup(waits.Wait)
	return (&hooks.Runner{Shell: gitBash(t)}).WithLimit(func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		if d != limit {
			t.Errorf("the hook's limit is %v, want %v", d, limit)
		}
		ctx, cancel := context.WithCancelCause(ctx)
		waits.Go(func() {
			_ = procwait.Poll(ctx, func() bool { return recorded(rec) })
			cancel(context.DeadlineExceeded)
		})
		return ctx, func() { cancel(nil) }
	})
}

// A hung hook and the child it started are gone when the run returns, and it
// denies by default.
func hungWithChild(t *testing.T, bin string) {
	hungTree(t, func(t *testing.T, r *hooks.Runner, rec string) {
		h := hooks.Hook{Name: "slow", Command: stub(bin, stubhook.Options{Record: rec, Hang: true, Child: true}), Timeout: limit}
		got := r.Fire(t.Context(), hooks.PreToolUse, []hooks.Hook{h}, 0, nil)
		if f := got[0].Output.Failure; f != hooks.FailureTimeout {
			t.Fatalf("failure %q (%s)", f, got[0].Output.Detail)
		}
		if m := hooks.Merge(hooks.PreToolUse, got, 0); m.Decision != hooks.Deny || !strings.Contains(m.Reason, "hooks/timeout") {
			t.Fatalf("by default: %s (%s)", m.Decision, m.Reason)
		}
	})
	// The runner's own clock ends a hung hook too.
	out, took := new(hooks.Runner).Run(t.Context(), stub(bin, stubhook.Options{Hang: true}), nil, hooks.RunOptions{Point: hooks.PreToolUse, Timeout: limit})
	if out.Failure != hooks.FailureTimeout || took < limit {
		t.Fatalf("%+v after %v", out, took)
	}
}

func cancelled(t *testing.T, bin string) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out, _ := new(hooks.Runner).Run(ctx, stub(bin, stubhook.Options{}), nil, hooks.RunOptions{Point: hooks.PreToolUse})
	if out.Failure != hooks.FailureKilled {
		t.Fatalf("%+v", out)
	}
}

// The child gets the event bytes as given, its directory, the added variables,
// and neither a secret of the host nor a bash start-up file.
func inputAndEnvironment(t *testing.T, bin string) {
	dir := t.TempDir()
	rec := filepath.Join(dir, "rec")
	r := &hooks.Runner{Shell: gitBash(t), Host: func() []string {
		return append(os.Environ(), "BASH_ENV="+filepath.Join(dir, "startup"), "GITHUB_TOKEN=ghp_x")
	}}
	c := line(bin, stubhook.Options{Record: rec})
	c.Line = `test -z "$BASH_ENV$GITHUB_TOKEN" && ` + c.Line
	c.Dir, c.Env = dir, []string{"CLAUDE_PROJECT_DIR=" + dir}
	out, took := r.Run(t.Context(), c, []byte("{\"a\":1}\n"), hooks.RunOptions{Point: hooks.PreToolUse})
	if out.Exit == nil || *out.Exit != 0 || took <= 0 {
		t.Fatalf("%+v after %v", out, took)
	}
	got := stubhook.Records(t, rec)
	if len(got) != 1 || got[0].Stdin != "{\"a\":1}\n" || got[0].Project != dir {
		t.Fatalf("runs %+v", got)
	}
	a, _ := os.Stat(got[0].Dir)
	b, _ := os.Stat(dir)
	if !os.SameFile(a, b) {
		t.Fatalf("ran in %s, want %s", got[0].Dir, dir)
	}
}

// A hook runs unconfined only when its source says so: without a sandbox seam,
// or when the seam refuses, a confined one does not start.
func confinedNeverFallsBack(t *testing.T, bin string) {
	rec := filepath.Join(t.TempDir(), "rec")
	c := stub(bin, stubhook.Options{Record: rec})
	c.Unconfined, c.Session = false, "s1"
	var asked session.ID
	refuse := func(_ context.Context, id session.ID, _ []string) (sandbox.Launch, error) {
		asked = id
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no backend")
	}
	for _, r := range []*hooks.Runner{{}, {Confine: refuse}} {
		if out, _ := r.Run(t.Context(), c, nil, hooks.RunOptions{Point: hooks.PreToolUse}); out.Failure != hooks.FailureStart || !strings.Contains(out.Detail, string(sandbox.CodeUnavailable)) {
			t.Fatalf("%+v", out)
		}
	}
	if runs := stubhook.Records(t, rec); asked != "s1" || len(runs) != 0 {
		t.Fatalf("asked for %q, ran %+v", asked, runs)
	}
}

func TestARunThatCannotBePlannedFailsToStart(t *testing.T) {
	noShell := &hooks.Runner{Shell: func(shellexec.Host) (shellexec.Program, error) {
		return shellexec.Program{}, herr.New("test/no-bash", "no bash here")
	}}
	for name, c := range map[string]hooks.Command{
		"no command":   {Unconfined: true},
		"two commands": {Line: "x", Argv: []string{"x"}, Unconfined: true},
		"two shells":   {Line: "x", PowerShell: "x", Unconfined: true},
		"no shell":     {Line: "x", Unconfined: true},
	} {
		if out, _ := noShell.Run(t.Context(), c, nil, hooks.RunOptions{Point: hooks.PreToolUse}); out.Failure != hooks.FailureStart {
			t.Errorf("%s: %+v", name, out)
		}
	}
}

// log is an Observer that counts the runs under way.
type log struct {
	mu        sync.Mutex
	now, most int
	settled   []string
}

func (l *log) Started(hooks.Hook) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now++
	l.most = max(l.most, l.now)
}

func (l *log) Settled(h hooks.Hook, _ hooks.Output, _ time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now--
	l.settled = append(l.settled, h.Name)
}

func fireBounds(t *testing.T, bin string) {
	var hs []hooks.Hook
	for _, name := range []string{"a", "b", "c", "d"} {
		hs = append(hs, hooks.Hook{Name: name, Command: stub(bin, stubhook.Options{Stdout: `{"systemMessage":"` + name + `"}`})})
	}
	again := hs[0]
	again.Name = "a again"
	var l log
	got := new(hooks.Runner).Fire(t.Context(), hooks.Stop, append(hs, again), 2, &l)
	var order []string
	for _, a := range got {
		order = append(order, a.Hook+"="+a.Output.Notice)
	}
	if strings.Join(order, " ") != "a=a b=b c=c d=d" || len(l.settled) != 4 || l.most > 2 || l.now != 0 {
		t.Fatalf("answers %v, settled %v, at most %d at once", order, l.settled, l.most)
	}
}
