package browsercdp

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// deafEnv makes the test binary a browser that never answers: it starts a child
// of its own, writes both pids to the file the variable names, and outlives its
// pipe.
const deafEnv = "BROWSERCDP_TEST_DEAF"

func TestMain(m *testing.M) {
	switch out := os.Getenv(deafEnv); {
	case out == "":
		os.Exit(m.Run())
	case len(os.Args) == 1: // the child
		untilStopped()
	default:
		child := exec.Command(os.Args[0])
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		pids := strconv.Itoa(os.Getpid()) + " " + strconv.Itoa(child.Process.Pid)
		if os.WriteFile(out+".tmp", []byte(pids), 0o600) != nil || os.Rename(out+".tmp", out) != nil {
			os.Exit(3)
		}
		untilStopped()
	}
}

// untilStopped waits to be interrupted; a test that fails to stop the process
// leaves it for five minutes at most.
func untilStopped() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	<-ctx.Done()
}

// A browser that starts and never answers is stopped at startTimeout, its whole
// tree with it, and its profile is gone when Open returns.
func TestDeafBrowserIsStopped(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pids := filepath.Join(t.TempDir(), "pids")
	t.Setenv(deafEnv, pids)
	run := filepath.Join(t.TempDir(), "run")
	p, err := New(Options{Config: Config{Path: self}, RunDir: run,
		Plan: func(context.Context) (sandbox.Launch, error) { return sandbox.Untrusted("a test's browser"), nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	// On a loaded host the browser can be stopped before it has written its pids,
	// which leaves nothing to check: only then is it opened again with a longer
	// limit. Every Open takes its whole limit, so the short one comes first.
	var b []byte
	for _, limit := range []time.Duration{5 * time.Second, time.Minute} {
		p.o.Config.StartTimeout = limit
		if _, err := p.Open(t.Context(), browser.OpenRequest{Mode: browser.ModeLaunch, Guard: allow}); herr.Kind(err) != browser.ReasonUnavailable || !strings.Contains(err.Error(), "did not answer on its pipe") {
			t.Fatalf("open: %v, want %s", err, browser.ReasonUnavailable)
		}
		if b, err = os.ReadFile(pids); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("the browser did not start: %v", err)
	}
	for f := range strings.FieldsSeq(string(b)) {
		pid, _ := strconv.Atoi(f)
		if s := subprocess.PidStart(pid); s != "" {
			t.Errorf("process %d of the browser still runs (%s)", pid, s)
		}
	}
	if left, err := os.ReadDir(p.root.Dir()); err != nil || len(left) != 0 {
		t.Errorf("profiles left: %v, %v", left, err)
	}
}
