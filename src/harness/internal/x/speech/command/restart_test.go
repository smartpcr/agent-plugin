package command_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

// runFunc is command.Options.Run.
type runFunc = func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error)

func launchFailed() error { return herr.New(sandbox.CodeLaunchFailed, "wait for the stage") }

// neverStarted is what subprocess.Run returns for a failed start.
func neverStarted(err error) (subprocess.Result, error) {
	return subprocess.Result{ExitCode: -1}, err
}

// starts is a provider whose run function is scripted, and what its starts saw.
type starts struct {
	p         *command.Provider
	runDir    string
	plans     int
	dirs      []string
	bytes     [][]byte
	deadlines []time.Time
}

// startWith builds a provider whose i-th start (from 0) is script(i).
func startWith(t *testing.T, cfg command.Config, script func(i int) runFunc) *starts {
	t.Helper()
	s := &starts{runDir: t.TempDir()}
	cfg.Args = []string{command.PlaceholderWAV, command.PlaceholderLanguage}
	plan := unconfined()
	var err error
	s.p, err = command.New(command.Options{Config: cfg, RunDir: s.runDir, Env: subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}),
		Plan: func(ctx context.Context, argv, roots []string) (sandbox.Launch, error) {
			s.plans++
			return plan(ctx, argv, roots)
		},
		Run: func(ctx context.Context, spec subprocess.Spec, o subprocess.RunOptions) (subprocess.Result, error) {
			for _, old := range s.dirs {
				if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the recording directory %s is still there at the next start: %v", old, err)
				}
			}
			b, err := os.ReadFile(spec.Argv[1])
			if err != nil || filepath.Dir(spec.Argv[1]) != spec.Dir {
				t.Errorf("the recording %s in %s: %v", spec.Argv[1], spec.Dir, err)
			}
			at, _ := ctx.Deadline()
			i := len(s.dirs)
			s.dirs, s.bytes, s.deadlines = append(s.dirs, spec.Dir), append(s.bytes, b), append(s.deadlines, at)
			return script(i)(ctx, spec, o)
		}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// check fails unless the program was started and planned n times and no
// recording is left.
func (s *starts) check(t *testing.T, n int) {
	t.Helper()
	if len(s.dirs) != n || s.plans != n {
		t.Errorf("%d starts over %d plans, want %d of each", len(s.dirs), s.plans, n)
	}
	if left, err := os.ReadDir(s.runDir); err != nil || len(left) != 0 {
		t.Errorf("the run directory holds %v, %v", left, err)
	}
}

// Scenario: A failed start is tried once more (P-202 (2) to (4)).
func TestCommandStartsAFailedStartOnceMore(t *testing.T) {
	s := startWith(t, command.Config{Command: stub(t)}, func(i int) runFunc {
		if i > 0 {
			return subprocess.Run
		}
		return func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			return neverStarted(launchFailed())
		}
	})
	wav := wave.Silence(time.Second / 4)
	got, err := s.p.Transcribe(t.Context(), wav, "auto")
	if err != nil || got.Text != speechstub.Text {
		t.Fatalf("Transcribe = %+v, %v", got, err)
	}
	s.check(t, 2)
	if t.Failed() {
		return
	}
	if s.dirs[0] == s.dirs[1] || !bytes.Equal(s.bytes[0], wav) || !bytes.Equal(s.bytes[1], wav) {
		t.Errorf("the starts used %q with %d and %d bytes, want two directories holding the same %d bytes", s.dirs, len(s.bytes[0]), len(s.bytes[1]), len(wav))
	}
	if s.deadlines[0].IsZero() || !s.deadlines[0].Equal(s.deadlines[1]) {
		t.Errorf("the starts' deadlines are %v, want one deadline over both", s.deadlines)
	}
}

// Scenario: Nothing else is started again (P-202 (2), (4), (6)). A recording
// that cannot be removed ends the call before a second start (P-202 (3)).
func TestCommandStartsNothingElseAgain(t *testing.T) {
	prog, err := os.Executable() // found, and never run: every case scripts its start
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var s *starts
	// Bounds the cases that wait for the provider to end their call; its cause is
	// not the deadline the provider's own timeout gives.
	bounded, stop := context.WithTimeoutCause(t.Context(), time.Minute, errors.New("the provider did not end the call"))
	defer stop()
	var closing sync.WaitGroup
	t.Cleanup(closing.Wait)
	for name, c := range map[string]struct {
		ctx     context.Context
		timeout time.Duration
		run     runFunc
		want    herr.Reason
	}{
		"non-zero exit": {run: func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			return subprocess.Result{Started: true, ExitCode: 3}, nil
		}, want: speech.ReasonFailed},
		"no text": {run: func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			return subprocess.Result{Started: true}, nil
		}, want: speech.ReasonFailed},
		"exec failed": {run: func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			return neverStarted(herr.New(sandbox.CodeExecFailed, "not a program"))
		}, want: speech.ReasonFailed},
		"survivors": {run: func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			return neverStarted(errors.Join(launchFailed(), herr.New(subprocess.ReasonSurvivors, "1 process left")))
		}, want: speech.ReasonFailed},
		"caller cancels": {ctx: ctx, run: func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			cancel()
			return neverStarted(launchFailed())
		}, want: speech.ReasonFailed},
		"provider closes": {run: func(ctx context.Context, _ subprocess.Spec, _ subprocess.RunOptions) (subprocess.Result, error) {
			closing.Add(1)
			go func() {
				defer closing.Done()
				s.p.Close()
			}()
			<-ctx.Done()
			return neverStarted(launchFailed())
		}, want: speech.ReasonUnavailable},
		"deadline passes": {timeout: 3 * time.Second, run: func(ctx context.Context, _ subprocess.Spec, _ subprocess.RunOptions) (subprocess.Result, error) {
			<-ctx.Done()
			return neverStarted(launchFailed())
		}, want: speech.ReasonTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			s = startWith(t, command.Config{Command: prog, Timeout: c.timeout}, func(int) runFunc { return c.run })
			if c.ctx == nil {
				c.ctx = bounded
			}
			got, err := s.p.Transcribe(c.ctx, wave.Silence(time.Second/4), "auto")
			if outer(err) != c.want || got.Text != "" {
				t.Errorf("Transcribe = %+v, %v; want %s", got, err, c.want)
			}
			s.p.Close() // waits for the close case's own Close
			s.check(t, 1)
		})
	}

	stuck, n := errors.New("the recording is locked"), 0
	p, err := command.New(command.Options{Config: command.Config{Command: prog, Args: []string{command.PlaceholderWAV}}, RunDir: t.TempDir(), Plan: unconfined(),
		Remove: func(string) error { return stuck },
		Run: func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			n++
			return neverStarted(launchFailed())
		}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Transcribe(t.Context(), wave.Silence(time.Second/4), "auto"); outer(err) != speech.ReasonFailed || !errors.Is(err, stuck) || n != 1 {
		t.Errorf("a recording that cannot be removed: %v after %d starts, want speech/failed after 1", err, n)
	}
}
