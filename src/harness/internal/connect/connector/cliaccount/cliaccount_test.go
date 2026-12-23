package cliaccount_test

import (
	"context"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/cliaccount"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
)

var abs = map[bool]string{true: `C:\opt\vendor\bin\vendor.exe`, false: "/opt/vendor/bin/vendor"}[runtime.GOOS == "windows"]

// Operations of one CLI run one at a time; two CLIs may overlap.
func TestOperationsAreSerializedPerRegistration(t *testing.T) {
	var mu sync.Mutex
	inFlight, overlaps := map[string]int{}, 0
	started := make(chan string, 4)
	gate := make(chan struct{})
	s := cliaccount.New(cliaccount.Limits{}, func(ctx context.Context, c cliaccount.Command, out io.Writer) error {
		mu.Lock()
		if inFlight[c.Argv[1]]++; inFlight[c.Argv[1]] > 1 {
			overlaps++
		}
		mu.Unlock()
		started <- c.Argv[1]
		<-gate
		mu.Lock()
		inFlight[c.Argv[1]]--
		mu.Unlock()
		return nil
	})
	for _, n := range []string{"alpha", "beta"} {
		if err := s.Register(cliaccount.Registration{Name: n, Path: abs}); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for _, n := range []string{"alpha", "alpha", "alpha", "beta"} {
		wg.Go(func() {
			if _, err := s.Run(context.Background(), n, []string{n}, false); err != nil {
				t.Error(err)
			}
		})
	}
	// Both CLIs are inside the runner at once, each holding its own lock.
	if a, b := <-started, <-started; a == b {
		t.Fatalf("the first two operations were both %s, want one per CLI", a)
	}
	close(gate)
	wg.Wait()
	if len(started) != 2 || overlaps != 0 {
		t.Fatalf("%d more operations ran, %d overlapped; want 2 and none", len(started), overlaps)
	}
}

// A command queued behind another of the same CLI gives up when its context
// ends, without reaching the runner.
func TestQueuedOperationIsCancellable(t *testing.T) {
	calls := make(chan struct{}, 4)
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	s := cliaccount.New(cliaccount.Limits{}, func(ctx context.Context, c cliaccount.Command, out io.Writer) error {
		calls <- struct{}{}
		<-release
		return nil
	})
	if err := s.Register(cliaccount.Registration{Name: "alpha", Path: abs}); err != nil {
		t.Fatal(err)
	}
	held := make(chan error, 1)
	go func() { _, err := s.Run(context.Background(), "alpha", nil, true); held <- err }()
	<-calls
	ctx, cancel := context.WithCancelCause(context.Background())
	stop := herr.New(cliaccount.ReasonTimeout, "the caller gave up")
	queued := make(chan error, 1)
	go func() { _, err := s.Run(ctx, "alpha", nil, false); queued <- err }()
	cancel(stop)
	if err := <-queued; err != stop {
		t.Fatalf("queued run returned %v; want the caller's cause", err)
	}
	free()
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("the cancelled run reached the runner")
	}
}

// A command whose process tree is not confirmed gone fails, and the CLI's
// next command first stops that tree again: while it still cannot, the
// command is refused without starting; once it can, commands run again.
func TestUnconfirmedTreeBlocksNextCommand(t *testing.T) {
	runs, retries := 0, 0
	survivors := herr.New("subprocess/tree-survivors", "pid 42 is left")
	s := cliaccount.New(cliaccount.Limits{}, func(ctx context.Context, c cliaccount.Command, out io.Writer) error {
		runs++
		if runs > 1 {
			return nil
		}
		return &cliaccount.Unconfirmed{Err: survivors, Retry: func(context.Context) error {
			if retries++; retries == 1 {
				return survivors
			}
			return nil
		}}
	})
	if err := s.Register(cliaccount.Registration{Name: "alpha", Path: abs}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := s.Run(ctx, "alpha", nil, false); !herr.Has(err, cliaccount.ReasonTreeSurvivors) {
		t.Fatalf("first run = %v; want %s", err, cliaccount.ReasonTreeSurvivors)
	}
	if v := s.Accounts(ctx); v[0].Phase != connector.Failed || v[0].Problem != string(cliaccount.ReasonTreeSurvivors) {
		t.Fatalf("account = %+v; want failed with %s", v[0], cliaccount.ReasonTreeSurvivors)
	}
	if _, err := s.Run(ctx, "alpha", nil, false); !herr.Has(err, cliaccount.ReasonTreeSurvivors) || runs != 1 {
		t.Fatalf("run while the tree survives = %v after %d runs; want %s and no start", err, runs, cliaccount.ReasonTreeSurvivors)
	}
	if _, err := s.Run(ctx, "alpha", nil, false); err != nil || runs != 2 || retries != 2 {
		t.Fatalf("run after the tree is gone = %v (%d runs, %d retries); want success, 2 and 2", err, runs, retries)
	}
}

// A command past its deadline is stopped, and stdout over the cap stops the
// command; both limits are per registration.
func TestDeadlinesAndStdoutCap(t *testing.T) {
	s := cliaccount.New(cliaccount.Limits{CommandTimeout: time.Hour}, func(ctx context.Context, c cliaccount.Command, out io.Writer) error {
		switch c.Argv[1] {
		case "hang":
			<-ctx.Done()
			return ctx.Err()
		case "flood":
			for {
				if _, err := out.Write(make([]byte, 64)); err != nil {
					return err
				}
			}
		}
		return nil
	})
	err := s.Register(cliaccount.Registration{Name: "vendor", Path: abs,
		Limits: cliaccount.Limits{CommandTimeout: 20 * time.Millisecond, InteractiveTimeout: 40 * time.Millisecond, MaxStdoutBytes: 100}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, interactive := range []bool{false, true} {
		start := time.Now()
		if _, err := s.Run(ctx, "vendor", []string{"hang"}, interactive); !herr.Has(err, cliaccount.ReasonTimeout) {
			t.Fatalf("hang = %v, want %s", err, cliaccount.ReasonTimeout)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("the deadline took %s", d)
		}
	}
	if _, err := s.Run(ctx, "vendor", []string{"flood"}, false); !herr.Has(err, cliaccount.ReasonOutputTooLarge) {
		t.Fatalf("flood = %v, want %s", err, cliaccount.ReasonOutputTooLarge)
	}
	if v := s.Accounts(ctx); len(v) != 1 || v[0].Phase != connector.Failed || v[0].Problem != string(cliaccount.ReasonOutputTooLarge) {
		t.Fatalf("accounts = %+v, want failed with %s", v, cliaccount.ReasonOutputTooLarge)
	}
	if out, err := s.Run(ctx, "vendor", []string{"ok"}, false); err != nil || len(out) != 0 {
		t.Fatalf("ok = %q, %v", out, err)
	}
}

// Links are offered only for exact or wildcard host matches; registrations
// are validated; path text is per dialect; a bare-name failure gets a hint.
func TestHostsDialectsAndHint(t *testing.T) {
	s := cliaccount.New(cliaccount.Limits{}, nil)
	for _, bad := range []cliaccount.Registration{
		{Name: "Vendor", Path: abs}, {Name: "vendor", Path: "vendor"},
		{Name: "vendor", Path: abs, Hosts: []string{"*"}}, {Name: "vendor", Path: abs, Hosts: []string{"evil.com/x"}},
	} {
		if err := s.Register(bad); !herr.Has(err, cliaccount.ReasonBadRegistration) {
			t.Errorf("register %+v = %v, want %s", bad, err, cliaccount.ReasonBadRegistration)
		}
	}
	if err := s.Register(cliaccount.Registration{Name: "vendor", Path: abs, Hosts: []string{"login.vendor.com", "*.vendor.dev"}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Links("vendor", []string{"https://login.vendor.com/device", "https://a.b.vendor.dev/x",
		"https://vendor.dev/x", "https://login.vendor.com.evil.com/", "http://login.vendor.com/", "https://evil.com/?login.vendor.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "https://login.vendor.com/device https://a.b.vendor.dev/x" {
		t.Fatalf("links = %v", got)
	}
	for d, want := range map[shellexec.Dialect]string{shellexec.Bash: "'" + abs + "'", shellexec.Pwsh: "& '" + abs + "'"} {
		if text, _ := s.PathText("vendor", d); !strings.Contains(text, want) {
			t.Errorf("%s text = %q, want %s", d, text, want)
		}
	}
	if got := s.RuntimeText([]shellexec.Dialect{shellexec.Bash, shellexec.Pwsh}); strings.Count(got, abs) != 2 {
		t.Errorf("runtime text = %q, want the path once per dialect", got)
	}
	if got := s.RuntimeText(nil); got != "" {
		t.Errorf("runtime text with no shell = %q, want none", got)
	}
	if h := s.Hint(shellexec.Bash, "vendor auth login", 127, "bash: line 1: vendor: command not found\n"); !strings.Contains(h, abs) {
		t.Fatalf("bash hint = %q, want the absolute path", h)
	}
	pwshMissing := "vendor: The term 'vendor' is not recognized as a name of a cmdlet, function, script file, or executable program."
	if h := s.Hint(shellexec.Pwsh, "vendor auth login", 1, pwshMissing); !strings.Contains(h, abs) {
		t.Fatalf("pwsh hint = %q, want the absolute path", h)
	}
	// A CLI that is on PATH and failed is not missing: no hint.
	for _, c := range []struct {
		d       shellexec.Dialect
		command string
		code    int
		stderr  string
	}{
		{shellexec.Bash, "vendor auth login", 0, ""},
		{shellexec.Bash, "vendor auth status", 1, "You are not logged into any hosts. Run vendor auth login.\n"},
		{shellexec.Pwsh, "vendor auth status", 1, "You are not logged into any hosts. Run vendor auth login.\n"},
		{shellexec.Bash, "vendor auth status; missing", 127, "bash: line 1: missing: command not found\n"},
		{shellexec.Bash, "other x", 127, "bash: line 1: other: command not found\n"},
	} {
		if h := s.Hint(c.d, c.command, c.code, c.stderr); h != "" {
			t.Errorf("%s %q exit %d: hint = %q, want none", c.d, c.command, c.code, h)
		}
	}
	if _, err := s.Run(context.Background(), "nope", nil, false); !herr.Has(err, cliaccount.ReasonUnknownCLI) {
		t.Fatalf("unknown = %v", err)
	}
}
