package command_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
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
	if s := p.Status(); s.State != speech.StateReady || !strings.HasPrefix(s.Confinement, command.ConfinementRequired+": ") || !strings.Contains(s.Confinement, "network") {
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
	bin, rec := stub(t), filepath.Join(t.TempDir(), "record")
	p := newProvider(t, t.TempDir(), command.Config{Command: bin, Output: "json:text", Languages: []string{"en", "zh"}},
		speechstub.Options{Text: "  bonjour  ", JSONField: "text", Record: rec})
	got, err := p.Transcribe(context.Background(), wave.Silence(time.Second/4), "zh")
	if err != nil || got.Text != "bonjour" {
		t.Fatalf("Transcribe = %+v, %v", got, err)
	}
	if lines := speechstub.Records(t, rec); len(lines) != 1 || !strings.Contains(lines[0], " zh ") {
		t.Fatalf("records = %q", lines)
	}
	for name, o := range map[string]struct {
		output string
		stub   speechstub.Options
	}{
		"missing JSON field": {"json:missing", speechstub.Options{JSONField: "text"}},
		"null JSON field":    {"json:text", speechstub.Options{JSONField: "text", Blank: true}},
		"blank JSON field":   {"json:text", speechstub.Options{JSONField: "text", Text: "   "}},
		"blank text":         {"text", speechstub.Options{Blank: true}},
	} {
		p = newProvider(t, t.TempDir(), command.Config{Command: bin, Output: o.output}, o.stub)
		if got, err := p.Transcribe(context.Background(), wave.Silence(time.Second/4), "auto"); outer(err) != speech.ReasonFailed || got.Text != "" {
			t.Errorf("%s: Transcribe = %+v, %v; want speech/failed", name, got, err)
		}
	}
}

// Output that is not the configured JSON is the transcript all the same, so the
// failure, which reaches the log, quotes none of it.
func TestCommandErrorQuotesNoOutput(t *testing.T) {
	p := newProvider(t, t.TempDir(), command.Config{Output: "json:text"}, speechstub.Options{Text: "Zebra"})
	_, err := p.Transcribe(context.Background(), wave.Silence(time.Second/4), "auto")
	if outer(err) != speech.ReasonFailed {
		t.Fatalf("plain text for json:text: %v", err)
	}
	// encoding/json quotes the character it stopped at, here the text's first.
	if _, ok := errors.AsType[*json.SyntaxError](err); ok || strings.Contains(err.Error(), "Z") {
		t.Fatalf("the error quotes the output: %v", err)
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
	entered, release := make(chan struct{}, 3), make(chan struct{})
	held := func(ctx context.Context, _, _ []string) (sandbox.Launch, error) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return sandbox.Launch{}, errors.New("held")
	}
	p, err := command.New(command.Options{Config: command.Config{Command: prog, Args: []string{command.PlaceholderWAV}, MaxPending: 1},
		RunDir: t.TempDir(), Plan: held})
	if err != nil {
		t.Fatal(err)
	}
	wav := wave.Silence(time.Second / 4)
	done, finished := make(chan error, 1), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() { letGo(); <-finished })
	go func() {
		defer close(finished)
		_, err := p.Transcribe(context.Background(), wav, "auto")
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("the first recording ended before its plan: %v", err)
	}
	// A second recording admitted by mistake would wait for the first.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := p.Transcribe(ctx, wav, "auto"); outer(err) != speech.ReasonBusy {
		t.Errorf("second recording with a full queue: %v", err)
	}
	letGo()
	if err := <-done; outer(err) != speech.ReasonUnavailable {
		t.Errorf("first recording: %v", err)
	}
	// The token is given back: a later recording is admitted again.
	if _, err := p.Transcribe(t.Context(), wav, "auto"); outer(err) != speech.ReasonUnavailable {
		t.Errorf("recording after the queue drained: %v", err)
	}
	select {
	case <-entered:
	default:
		t.Error("the recording after the queue drained never reached its plan")
	}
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

// A recording that cannot be removed fails the call: no text is returned while
// audio may survive.
func TestCommandCleanupFailureFails(t *testing.T) {
	runDir, stuck := t.TempDir(), errors.New("the recording is locked")
	var removed []string
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})
	p, err := command.New(command.Options{
		Config: command.Config{Command: stub(t), Args: []string{command.PlaceholderWAV}},
		RunDir: runDir, Env: env, Plan: unconfined(),
		Remove: func(dir string) error { removed = append(removed, dir); return stuck },
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Transcribe(context.Background(), wave.Silence(time.Second/4), "auto")
	if outer(err) != speech.ReasonFailed || !errors.Is(err, stuck) || got.Text != "" {
		t.Fatalf("Transcribe = %+v, %v; want speech/failed wrapping the removal error", got, err)
	}
	if len(removed) != 1 || filepath.Dir(removed[0]) != runDir || !strings.Contains(err.Error(), removed[0]) {
		t.Fatalf("removed %q under %q; error %v", removed, runDir, err)
	}
}

// Cancelling a running recognition stops the program and removes the recording;
// a cancelled queued call never starts one.
func TestCommandCancelStopsTheRecogniser(t *testing.T) {
	runDir, rec, wav := t.TempDir(), filepath.Join(t.TempDir(), "record"), wave.Silence(time.Second/4)
	p := newProvider(t, runDir, command.Config{MaxPending: 2}, speechstub.Options{Sleep: time.Minute, Record: rec})
	ctx, cancel := context.WithCancel(t.Context())
	done, finished := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() { cancel(); <-finished })
	go func() {
		defer close(finished)
		_, err := p.Transcribe(ctx, wav, "auto")
		done <- err
	}()
	procwait.Until(t.Context(), t, func() bool { return len(speechstub.Records(t, rec)) == 1 })
	fields := strings.Fields(speechstub.Records(t, rec)[0])
	pid, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil {
		t.Fatalf("record %q: %v", fields, err)
	}

	queued, drop := context.WithCancel(t.Context())
	drop()
	if _, err := p.Transcribe(queued, wav, "auto"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled queued call: %v", err)
	}

	cancel()
	if err := <-done; !herr.Has(err, subprocess.ReasonCanceled) || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled running call: %v", err)
	}
	procwait.Until(t.Context(), t, func() bool { return subprocesstest.Exited(pid) })
	if n := len(speechstub.Records(t, rec)); n != 1 {
		t.Errorf("the recogniser ran %d times; the queued call must not start it", n)
	}
	if left, err := os.ReadDir(runDir); err != nil || len(left) != 0 {
		t.Errorf("run directory after cancel = %v, %v", left, err)
	}
}

// seam is a sandbox.Service that records the policies it is asked to plan and
// fails each call with the next error in fail.
type seam struct {
	policies []sandbox.Policy
	fail     []error
}

func (s *seam) Describe(context.Context) []sandbox.Status { return nil }
func (s *seam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *seam) Prepare(_ context.Context, p sandbox.Policy, _ []string) (sandbox.Launch, error) {
	s.policies = append(s.policies, p)
	if len(s.fail) > 0 {
		err := s.fail[0]
		s.fail = s.fail[1:]
		return sandbox.Launch{}, err
	}
	return sandbox.Trusted("speech planner test seam"), nil
}

// The production planner asks for a read-only helper whose one write root is
// the recording's own directory, with no network (DH-T-XCUA-8).
func TestSandboxPlannerConfinesTheRecogniser(t *testing.T) {
	bin, runDir, wav := stub(t), t.TempDir(), wave.Silence(time.Second/4)
	transcribe := func(plan command.Planner) error {
		p, err := command.New(command.Options{Config: command.Config{Command: bin, Args: []string{command.PlaceholderWAV}},
			RunDir: runDir, Env: subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}), Plan: plan})
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Transcribe(context.Background(), wav, "auto")
		return err
	}

	r, s := &sandboxtest.Resolver{}, &seam{}
	if err := transcribe(command.SandboxPlanner(r, s, command.ConfinementRequired)); err != nil {
		t.Fatal(err)
	}
	h := r.Helpers()
	if len(h) != 1 || h[0].Kind != command.HelperKind || h[0].Network || h[0].Unconfined || !h[0].Owned || h[0].Require != "" ||
		len(h[0].WriteRoots) != 1 || filepath.Dir(h[0].WriteRoots[0]) != runDir {
		t.Fatalf("helper requests = %+v", h)
	}
	pol := s.policies[0]
	if pol.Mode() != sandbox.WorkspaceWrite || pol.Network() || len(pol.WriteRoots()) != 1 ||
		pol.WriteRoots()[0] != (sandbox.WriteRoot{Path: h[0].WriteRoots[0], Source: sandbox.SourceHelperOwned}) {
		t.Fatalf("planned policy: mode %s network %v roots %+v", pol.Mode(), pol.Network(), pol.WriteRoots())
	}

	// Strict asks for full confinement and does not give up the network denial.
	unenforceable := herr.New(sandbox.CodeNetworkUnenforceable, "no network denial here")
	r, s = &sandboxtest.Resolver{}, &seam{fail: []error{unenforceable}}
	if err := transcribe(command.SandboxPlanner(r, s, command.ConfinementStrict)); outer(err) != speech.ReasonUnavailable || !herr.Has(err, sandbox.CodeNetworkUnenforceable) {
		t.Errorf("strict on a backend that cannot deny the network: %v", err)
	}
	if h := r.Helpers(); len(h) != 1 || h[0].Require != sandbox.RequireFull {
		t.Errorf("strict helper requests = %+v", h)
	}
	// Required runs with what the backend governs.
	r, s = &sandboxtest.Resolver{}, &seam{fail: []error{unenforceable}}
	if err := transcribe(command.SandboxPlanner(r, s, command.ConfinementRequired)); err != nil {
		t.Errorf("required on a backend that cannot deny the network: %v", err)
	}
	if h := r.Helpers(); len(h) != 2 || h[0].Network || !h[1].Network {
		t.Errorf("required helper requests = %+v", h)
	}

	// Nothing falls back to an unconfined plan.
	for name, plan := range map[string]command.Planner{
		"no resolver":        command.SandboxPlanner(nil, &seam{}, command.ConfinementRequired),
		"no seam":            command.SandboxPlanner(&sandboxtest.Resolver{}, nil, command.ConfinementRequired),
		"off, kind unlisted": command.SandboxPlanner(&sandboxtest.Resolver{}, &seam{}, command.ConfinementOff),
	} {
		if err := transcribe(plan); outer(err) != speech.ReasonUnavailable || !herr.Has(err, sandbox.CodeUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if left, err := os.ReadDir(runDir); err != nil || len(left) != 0 {
		t.Errorf("run directory = %v, %v", left, err)
	}
}

// Close cancels a running and a queued call, returns only once both have ended
// with the program stopped and no recording left, and admits nothing after:
// the component removes the run directory right after it (unload).
func TestCloseDrainsAdmittedCalls(t *testing.T) {
	runDir, rec, wav := t.TempDir(), filepath.Join(t.TempDir(), "record"), wave.Silence(time.Second/4)
	p := newProvider(t, runDir, command.Config{MaxPending: 2}, speechstub.Options{Sleep: time.Minute, Record: rec})
	errs, finished := make(chan error, 2), make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := p.Transcribe(t.Context(), wav, "auto")
			errs <- err
		}()
	}
	go func() { wg.Wait(); close(finished) }()
	t.Cleanup(func() { p.Close(); <-finished })
	procwait.Until(t.Context(), t, func() bool { return len(speechstub.Records(t, rec)) == 1 })
	fields := strings.Fields(speechstub.Records(t, rec)[0])
	pid, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil {
		t.Fatalf("record %q: %v", fields, err)
	}

	// What Close drained is checked before the calls' answers are read: their
	// programs and recordings are gone when it returns.
	p.Close()
	exited := subprocesstest.Exited(pid)
	left, readErr := os.ReadDir(runDir)
	for range 2 {
		if err := <-errs; !herr.Has(err, speech.ReasonUnavailable) {
			t.Errorf("a call cut by Close: %v, want speech/unavailable", err)
		}
	}
	if !exited {
		t.Errorf("the recogniser %d outlived Close", pid)
	}
	if readErr != nil || len(left) != 0 {
		t.Errorf("run directory after Close = %v, %v", left, readErr)
	}
	if _, err := p.Transcribe(t.Context(), wav, "auto"); !herr.Has(err, speech.ReasonUnavailable) {
		t.Errorf("a call after Close: %v, want speech/unavailable", err)
	}
	if n := len(speechstub.Records(t, rec)); n != 1 {
		t.Errorf("the recogniser ran %d times, want only the call Close cut", n)
	}
}
