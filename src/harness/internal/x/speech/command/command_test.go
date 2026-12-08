package command_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

// outer is the error's own reason: the outermost herr code.
func outer(err error) herr.Reason {
	var e *herr.Error
	if !errors.As(err, &e) {
		return ""
	}
	return herr.Reason(e.Reason())
}

// unconfined is the test plan: the helper kind is listed as unconfined, as an
// operator with confinement off would list it.
func unconfined() command.Planner {
	return command.SandboxPlanner(&sandboxtest.Resolver{UnconfinedKinds: []string{command.HelperKind}}, nil, command.ConfinementOff)
}

func stub(t *testing.T) string {
	t.Helper()
	return speechstub.Build(t)
}

func newProvider(t *testing.T, runDir string, cfg command.Config, o speechstub.Options) *command.Provider {
	t.Helper()
	if cfg.Command == "" {
		cfg.Command = stub(t)
	}
	if cfg.Args == nil {
		cfg.Args = []string{command.PlaceholderWAV, command.PlaceholderLanguage}
	}
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: o.Env()})
	p, err := command.New(command.Options{Config: cfg, RunDir: runDir, Env: env, Plan: unconfined()})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Scenario: Command recogniser transcribes, nothing kept.
func TestCommandRecogniserTranscribesNothingKept(t *testing.T) {
	home := temphome.New(t)
	rec := filepath.Join(t.TempDir(), "record")
	p := newProvider(t, filepath.Join(home.Run(), "speech"), command.Config{}, speechstub.Options{Record: rec})
	if s := p.Status(); s.State != speech.StateReady || s.Confinement != command.ConfinementRequired {
		t.Fatalf("Status = %+v", s)
	}
	reg, err := core.New(core.Config{DefaultProvider: command.DefaultID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(p); err != nil {
		t.Fatal(err)
	}
	got, err := reg.Transcribe(context.Background(), speech.Request{WAV: wave.Silence(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != speechstub.Text || got.AudioSeconds != 1 {
		t.Fatalf("Transcript = %+v", got)
	}
	lines := speechstub.Records(t, rec)
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "transcribe ") || !strings.Contains(lines[0], " auto ") {
		t.Fatalf("records = %q", lines)
	}
	// The recording was written under the run directory and is gone.
	if wav := strings.Fields(lines[0])[1]; !strings.HasPrefix(wav, home.Run()) {
		t.Errorf("recording %q was not under the run directory %q", wav, home.Run())
	}
	err = filepath.WalkDir(home.Root(), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".wav") || strings.HasPrefix(string(b), "RIFF") || strings.Contains(string(b), speechstub.Text) {
			t.Errorf("%s survives the transcription", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCommandJSONOutputAndLanguage(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "record")
	p := newProvider(t, t.TempDir(), command.Config{Output: "json:text", Languages: []string{"en", "zh"}},
		speechstub.Options{Text: "  bonjour  ", JSONField: "text", Record: rec})
	got, err := p.Transcribe(context.Background(), wave.Silence(time.Second/4), "zh")
	if err != nil || got.Text != "bonjour" {
		t.Fatalf("Transcribe = %+v, %v", got, err)
	}
	if lines := speechstub.Records(t, rec); len(lines) != 1 || !strings.Contains(lines[0], " zh ") {
		t.Fatalf("records = %q", lines)
	}
	p = newProvider(t, t.TempDir(), command.Config{Output: "json:missing"}, speechstub.Options{JSONField: "text"})
	if _, err := p.Transcribe(context.Background(), wave.Silence(time.Second/4), "auto"); outer(err) != speech.ReasonFailed {
		t.Fatalf("missing JSON field: %v", err)
	}
}

func TestCommandFailures(t *testing.T) {
	ctx, wav, bin := context.Background(), wave.Silence(time.Second/4), stub(t)

	missing := newProvider(t, t.TempDir(), command.Config{Command: filepath.Join(t.TempDir(), "no-such-recogniser")}, speechstub.Options{})
	if s := missing.Status(); s.State != speech.StateUnavailable || !strings.Contains(s.Reason, "no-such-recogniser") {
		t.Errorf("missing program: Status = %+v", s)
	}
	if _, err := missing.Transcribe(ctx, wav, "auto"); outer(err) != speech.ReasonUnavailable {
		t.Errorf("missing program: %v", err)
	}

	onPath := newProvider(t, t.TempDir(), command.Config{Command: "no-such-recogniser-on-path"}, speechstub.Options{})
	if s := onPath.Status(); s.State != speech.StateUnavailable {
		t.Errorf("missing on PATH: Status = %+v", s)
	}

	fails := newProvider(t, t.TempDir(), command.Config{Command: bin}, speechstub.Options{Exit: 3})
	if _, err := fails.Transcribe(ctx, wav, "auto"); outer(err) != speech.ReasonFailed {
		t.Errorf("exit 3: %v", err)
	}

	noisy := newProvider(t, t.TempDir(), command.Config{Command: bin, MaxOutputBytes: 16}, speechstub.Options{Noise: 1024})
	if _, err := noisy.Transcribe(ctx, wav, "auto"); outer(err) != speech.ReasonFailed {
		t.Errorf("output over the limit: %v", err)
	}

	slow := newProvider(t, t.TempDir(), command.Config{Command: bin, Timeout: time.Second}, speechstub.Options{Sleep: time.Minute})
	if _, err := slow.Transcribe(ctx, wav, "auto"); outer(err) != speech.ReasonTimeout {
		t.Errorf("past the timeout: %v", err)
	}

	unplanned, err := command.New(command.Options{Config: command.Config{Command: bin, Args: []string{command.PlaceholderWAV}}, RunDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unplanned.Transcribe(ctx, wav, "auto"); outer(err) != speech.ReasonUnavailable {
		t.Errorf("no plan: %v", err)
	}
}

func TestCommandQueueIsBounded(t *testing.T) {
	prog := filepath.Join(t.TempDir(), "recogniser")
	if err := os.WriteFile(prog, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	// The plan seam holds the running recording until release closes.
	entered, release := make(chan struct{}, 1), make(chan struct{})
	held := func(context.Context, []string, []string) (sandbox.Launch, error) {
		entered <- struct{}{}
		<-release
		return sandbox.Launch{}, errors.New("held")
	}
	p, err := command.New(command.Options{Config: command.Config{Command: prog, Args: []string{command.PlaceholderWAV}, MaxPending: 1},
		RunDir: t.TempDir(), Plan: held})
	if err != nil {
		t.Fatal(err)
	}
	wav := wave.Silence(time.Second / 4)
	done := make(chan error, 1)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		<-done
	})
	go func() {
		_, err := p.Transcribe(context.Background(), wav, "auto")
		done <- err
	}()
	<-entered
	if _, err := p.Transcribe(context.Background(), wav, "auto"); outer(err) != speech.ReasonBusy {
		t.Errorf("second recording with a full queue: %v", err)
	}
	close(release)
	if err := <-done; outer(err) != speech.ReasonUnavailable {
		t.Errorf("first recording: %v", err)
	}
	done <- nil
	// The token is given back: a later recording is admitted again.
	if _, err := p.Transcribe(context.Background(), wav, "auto"); outer(err) != speech.ReasonUnavailable {
		t.Errorf("recording after the queue drained: %v", err)
	}
	<-entered
}

func TestCommandConfig(t *testing.T) {
	for name, cfg := range map[string]command.Config{
		"no command":       {Args: []string{"{wav}"}},
		"no wav":           {Command: "r", Args: []string{"{language}"}},
		"bad output":       {Command: "r", Args: []string{"{wav}"}, Output: "xml"},
		"bad confinement":  {Command: "r", Args: []string{"{wav}"}, Confinement: "maybe"},
		"empty json field": {Command: "r", Args: []string{"{wav}"}, Output: "json:"},
	} {
		if _, err := cfg.WithDefaults(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	c, err := command.Config{Command: "r", Args: []string{"--in={wav}"}}.WithDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "local" || c.Output != "text" || c.Timeout != 120*time.Second || c.MaxPending != 4 || c.MaxOutputBytes != 64<<10 ||
		c.Confinement != "required" || len(c.Languages) != 1 || c.Languages[0] != speech.AutoLanguage {
		t.Errorf("defaults = %+v", c)
	}
	if _, err := command.New(command.Options{Config: c, RunDir: "relative"}); err == nil {
		t.Error("relative run directory accepted")
	}
}
