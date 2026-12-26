// Package command is x.speech.command (DH-D-XCUA-4, C206): one host-local
// speech provider over a recognition program the operator installs. It keeps a
// bounded queue and runs one recording at a time: it writes the bytes to an
// owner-only file in a fresh directory under its run directory, starts the
// configured program through internal/world/subprocess with the {wav} and
// {language} placeholders filled, under a read-only policy whose only write
// root is that directory and with the network denied (confinementNotes names
// the two confinements that leave it reachable), reads bounded output as
// the transcript, and removes the directory before it returns. A start the
// sandbox reports as failed is made once more, never a third time (P-202); a
// program that ran is never started again. Nothing is
// fetched: no program or model is ever downloaded, and nothing is kept.
package command

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
)

// HelperKind is the sandbox helper kind the recogniser runs as.
const HelperKind = "speech"

// The placeholders Config.Args may hold.
const (
	PlaceholderWAV      = "{wav}"
	PlaceholderLanguage = "{language}"
)

// The confinement settings, with the meaning A16 gives them for the office engine.
const (
	ConfinementRequired = "required"
	ConfinementStrict   = "strict"
	ConfinementOff      = "off"
)

// Defaults of Config.
const (
	DefaultID             = "local"
	DefaultTimeout        = 120 * time.Second
	DefaultMaxPending     = 4
	DefaultMaxOutputBytes = 64 << 10
	OutputText            = "text"
)

// Config is x.speech.command's configuration; a zero field is its default.
type Config struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	// Command is the recognition program: an absolute path or a name on PATH.
	Command string `json:"command"`
	// Args are its arguments; {wav} and {language} are filled per run.
	Args      []string `json:"args"`
	Languages []string `json:"languages,omitempty"`
	// Output is "text" (the whole standard output) or "json:<field>".
	Output         string        `json:"output,omitempty"`
	Timeout        time.Duration `json:"timeout,omitempty"`
	MaxPending     int           `json:"maxPending,omitempty"`
	MaxOutputBytes int           `json:"maxOutputBytes,omitempty"`
	Confinement    string        `json:"confinement,omitempty"`
}

// WithDefaults fills the unset fields and checks the rest.
func (c Config) WithDefaults() (Config, error) {
	if c.ID == "" {
		c.ID = DefaultID
	}
	if c.Name == "" {
		c.Name = c.ID
	}
	if len(c.Languages) == 0 {
		c.Languages = []string{speech.AutoLanguage}
	}
	if c.Output == "" {
		c.Output = OutputText
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	if c.MaxPending <= 0 {
		c.MaxPending = DefaultMaxPending
	}
	if c.MaxOutputBytes <= 0 {
		c.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if c.Confinement == "" {
		c.Confinement = ConfinementRequired
	}
	switch {
	case strings.TrimSpace(c.Command) == "":
		return c, fmt.Errorf("x.speech.command: command is required")
	case !hasWAV(c.Args):
		return c, fmt.Errorf("x.speech.command: args must pass the recording as %s", PlaceholderWAV)
	case c.Output != OutputText && jsonField(c.Output) == "":
		return c, fmt.Errorf("x.speech.command: output %q is not text or json:<field>", c.Output)
	case c.Confinement != ConfinementRequired && c.Confinement != ConfinementStrict && c.Confinement != ConfinementOff:
		return c, fmt.Errorf("x.speech.command: confinement %q is not required, strict or off", c.Confinement)
	}
	return c, nil
}

func hasWAV(args []string) bool {
	for _, a := range args {
		if strings.Contains(a, PlaceholderWAV) {
			return true
		}
	}
	return false
}

func jsonField(output string) string {
	f, ok := strings.CutPrefix(output, "json:")
	if !ok {
		return ""
	}
	return f
}

// Planner returns the sandbox plan of one run: argv is the command and
// writeRoots the only directories it may write.
type Planner func(ctx context.Context, argv, writeRoots []string) (sandbox.Launch, error)

// Options are what a Provider is built over.
type Options struct {
	Config Config
	// RunDir is the owner-only directory recordings are written under.
	RunDir string
	// Env is the child environment and the PATH looked in; nil is BuildEnv of
	// the host environment.
	Env subprocess.Env
	// LookPath finds a program on Env's PATH; nil is subprocess.Lookup.
	LookPath func(name string, env subprocess.Env) (string, error)
	// Plan is the sandbox plan seam; nil refuses every run as unavailable.
	Plan Planner
	// Remove deletes a recording's directory; nil is removeAll.
	Remove func(dir string) error
	// Run starts the program and waits for it; nil is subprocess.Run.
	Run func(ctx context.Context, spec subprocess.Spec, o subprocess.RunOptions) (subprocess.Result, error)
}

// Provider is the command speech.Provider.
type Provider struct {
	o       Options
	pending chan struct{} // one token per admitted call, queued or running
	running chan struct{} // one recognition at a time
	// stop is cancelled by Close, which then waits on calls: every admitted
	// call, queued or running, ends (its program stopped, its recording
	// removed) before Close returns, and none is admitted after.
	stop   context.Context
	halt   context.CancelFunc
	mu     sync.Mutex
	closed bool
	calls  sync.WaitGroup
}

var _ speech.Provider = (*Provider)(nil)

// New checks o and returns the provider.
func New(o Options) (*Provider, error) {
	cfg, err := o.Config.WithDefaults()
	if err != nil {
		return nil, err
	}
	o.Config = cfg
	if o.RunDir == "" || !filepath.IsAbs(o.RunDir) {
		return nil, fmt.Errorf("x.speech.command: run directory %q is not absolute", o.RunDir)
	}
	if o.Env == nil {
		o.Env = subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})
	}
	if o.LookPath == nil {
		o.LookPath = subprocess.Lookup
	}
	if o.Remove == nil {
		o.Remove = removeAll
	}
	if o.Run == nil {
		o.Run = subprocess.Run
	}
	stop, halt := context.WithCancel(context.Background())
	return &Provider{o: o, pending: make(chan struct{}, cfg.MaxPending), running: make(chan struct{}, 1), stop: stop, halt: halt}, nil
}

// Info implements speech.Provider.
func (p *Provider) Info() speech.Info {
	c := p.o.Config
	return speech.Info{ID: c.ID, Name: c.Name, Location: speech.HostLocal, Languages: append([]string(nil), c.Languages...)}
}

// confinementNotes explain each confinement for the settings fragment, the
// network above all: what the child may reach when it cannot be denied.
var confinementNotes = map[string]string{
	ConfinementStrict:   "strict: read-only with the network denied; where the sandbox cannot deny the network the program does not run",
	ConfinementRequired: "required: read-only with the network denied where the sandbox can deny it; where it cannot (Windows) the program can reach the network",
	ConfinementOff:      "off: the program runs unconfined and can reach the network and your files",
}

// Status implements speech.Provider: ready when the program is found; its
// Confinement is the configured mode and what it means for the network.
func (p *Provider) Status() speech.Status {
	mode := p.o.Config.Confinement
	s := speech.Status{State: speech.StateReady, Confinement: cmp.Or(confinementNotes[mode], mode)}
	if _, err := p.program(); err != nil {
		s.State, s.Reason = speech.StateUnavailable, err.Error()
	}
	return s
}

// program is the absolute path of the configured command.
func (p *Provider) program() (string, error) {
	c := p.o.Config.Command
	if filepath.IsAbs(c) {
		if fi, err := os.Stat(c); err != nil || !fi.Mode().IsRegular() {
			return "", herr.Newf(speech.ReasonUnavailable, "the recognition program %q was not found", c)
		}
		return c, nil
	}
	path, err := p.o.LookPath(c, p.o.Env)
	if err != nil {
		return "", herr.Newf(speech.ReasonUnavailable, "the recognition program %q was not found on PATH", c)
	}
	return path, nil
}

// Transcribe implements speech.Provider.
func (p *Provider) Transcribe(ctx context.Context, wav []byte, language string) (speech.Transcript, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return speech.Transcript{}, herr.Newf(speech.ReasonUnavailable, "speech provider %q is unloaded", p.o.Config.ID)
	}
	p.calls.Add(1)
	p.mu.Unlock()
	defer p.calls.Done()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(p.stop, func() {
		cancel(herr.Newf(speech.ReasonUnavailable, "speech provider %q was unloaded", p.o.Config.ID))
	})()
	select {
	case p.pending <- struct{}{}:
		defer func() { <-p.pending }()
	default:
		return speech.Transcript{}, herr.Newf(speech.ReasonBusy, "speech provider %q already has %d recordings waiting", p.o.Config.ID, p.o.Config.MaxPending)
	}
	select {
	case p.running <- struct{}{}:
		defer func() { <-p.running }()
	case <-ctx.Done():
		return speech.Transcript{}, context.Cause(ctx)
	}
	return p.run(ctx, wav, language)
}

// Close cancels every admitted call, queued or running, waits until each has
// ended (its program stopped, its recording removed or its call failed for that)
// and admits no more:
// after it the run directory can be removed with nothing writing to it.
func (p *Provider) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.halt()
	p.calls.Wait()
}

// removeWaits are the waits between attempts to remove a recording another
// program, such as a virus scanner, holds open for a moment: under a second.
var removeWaits = []time.Duration{
	20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond,
	160 * time.Millisecond, 320 * time.Millisecond, 320 * time.Millisecond,
}

// removeAll is os.RemoveAll, tried again after each of removeWaits. It takes no
// context: a cancelled call removes its recording all the same.
func removeAll(dir string) error {
	err := os.RemoveAll(dir)
	for _, wait := range removeWaits {
		if err == nil {
			return nil
		}
		time.Sleep(wait)
		err = os.RemoveAll(dir)
	}
	return err
}

// run transcribes one recording. When the first start fails as once reports and
// the call is still wanted, it starts the program a second time, with a new
// recording directory and a new plan; the configured timeout is one deadline
// over both starts.
func (p *Provider) run(ctx context.Context, wav []byte, language string) (speech.Transcript, error) {
	prog, err := p.program()
	if err != nil {
		return speech.Transcript{}, err
	}
	if p.o.Plan == nil {
		return speech.Transcript{}, herr.New(speech.ReasonUnavailable, "no sandbox plan is configured for the recognition program")
	}
	if err := os.MkdirAll(p.o.RunDir, 0o700); err != nil {
		return speech.Transcript{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.o.Config.Timeout)
	defer cancel()
	t, startFailed, err := p.once(ctx, prog, wav, language)
	if startFailed && ctx.Err() == nil {
		t, startFailed, err = p.once(ctx, prog, wav, language)
	}
	switch {
	case !startFailed:
		return t, err
	case ctx.Err() != nil:
		return speech.Transcript{}, p.ended(ctx, false, err)
	}
	return speech.Transcript{}, herr.Wrap(speech.ReasonUnavailable, err, "the recognition program could not be started, twice")
}

// once writes the recording to a new directory, starts the program on it once
// and removes the directory. startFailed says the sandbox could not start the
// program and left nothing of it running, the one failure run may repeat; err is
// then the start's own error.
func (p *Provider) once(ctx context.Context, prog string, wav []byte, language string) (t speech.Transcript, startFailed bool, err error) {
	c := p.o.Config
	dir, err := os.MkdirTemp(p.o.RunDir, "speech-")
	if err != nil {
		return speech.Transcript{}, false, err
	}
	// A recording that cannot be removed fails the call, whatever the program
	// answered: nothing of the audio may outlive it.
	defer func() {
		if rmErr := p.o.Remove(dir); rmErr != nil {
			t, startFailed, err = speech.Transcript{}, false, herr.Wrap(speech.ReasonFailed, errors.Join(rmErr, err),
				fmt.Sprintf("the recording under %s could not be removed", dir))
		}
	}()
	file := filepath.Join(dir, "recording.wav")
	if err := os.WriteFile(file, wav, 0o600); err != nil {
		return speech.Transcript{}, false, err
	}
	argv := []string{prog}
	for _, a := range c.Args {
		argv = append(argv, strings.NewReplacer(PlaceholderWAV, file, PlaceholderLanguage, language).Replace(a))
	}
	launch, err := p.o.Plan(ctx, argv, []string{dir})
	switch {
	case err != nil && ctx.Err() != nil:
		return speech.Transcript{}, false, p.ended(ctx, false, err)
	case err != nil:
		return speech.Transcript{}, false, herr.Wrap(speech.ReasonUnavailable, err, "the recognition program cannot be confined")
	}
	start := time.Now()
	r, err := p.o.Run(ctx, subprocess.Spec{Argv: argv, Dir: dir, Env: p.o.Env, Launch: launch},
		subprocess.RunOptions{MaxOutput: c.MaxOutputBytes})
	took := time.Since(start).Seconds()
	switch {
	case err != nil && !r.Started && herr.Has(err, sandbox.CodeLaunchFailed) && !herr.Has(err, subprocess.ReasonSurvivors):
		return speech.Transcript{}, true, err
	case err != nil:
		return speech.Transcript{}, false, p.ended(ctx, r.Started, err)
	case r.ExitCode != 0:
		return speech.Transcript{}, false, herr.Newf(speech.ReasonFailed, "the recognition program exited %d", r.ExitCode)
	}
	text, err := p.parse(r.Stdout.Bytes)
	if err != nil {
		return speech.Transcript{}, false, err
	}
	return speech.Transcript{Text: text, RecognitionSeconds: took}, false, nil
}

// ended gives a run that did not finish its reason. A program that started says
// itself in err what ended it; for one that did not, err is only the failed
// start and the context says whether the deadline or an unload was behind it.
func (p *Provider) ended(ctx context.Context, started bool, err error) error {
	why := err
	if cause := context.Cause(ctx); !started && cause != nil {
		why = errors.Join(cause, err)
	}
	switch {
	case herr.Has(why, subprocess.ReasonDeadline), !started && errors.Is(context.Cause(ctx), context.DeadlineExceeded):
		return herr.Wrap(speech.ReasonTimeout, why, fmt.Sprintf("the recognition program ran past %s", p.o.Config.Timeout))
	case herr.Has(why, speech.ReasonUnavailable):
		return herr.Wrap(speech.ReasonUnavailable, why, "the recognition program was stopped")
	}
	return herr.Wrap(speech.ReasonFailed, why, "the recognition program did not finish")
}

// parse reads the transcript from the program's output; output with no text in
// it is a failure, not an empty transcript.
func (p *Provider) parse(out []byte) (string, error) {
	field := jsonField(p.o.Config.Output)
	if field == "" {
		text := strings.TrimSpace(string(out))
		if text == "" {
			return "", herr.New(speech.ReasonFailed, "the recognition program printed no text")
		}
		return text, nil
	}
	var obj map[string]json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&obj); err != nil {
		// The decoder's error quotes the output, which is the transcript.
		return "", herr.New(speech.ReasonFailed, "the recognition program's output is not a JSON object")
	}
	var text string
	if raw, ok := obj[field]; !ok || json.Unmarshal(raw, &text) != nil {
		return "", herr.Newf(speech.ReasonFailed, "the recognition program's output has no text field %q", field)
	}
	if text = strings.TrimSpace(text); text == "" {
		return "", herr.Newf(speech.ReasonFailed, "the recognition program's text field %q is empty", field)
	}
	return text, nil
}

// SandboxPlanner is the production Planner: the helper policy r issues for kind
// "speech" (read-only plus the write roots, no network), then seam's confining
// plan, as the office engine plans soffice. Strict asks for full confinement;
// off asks r for an unconfined helper, which it grants only when the operator
// listed the kind. Required on a backend that cannot deny the network (Windows)
// runs with what the backend governs. A nil r or seam refuses; nothing falls
// back to an unconfined plan.
func SandboxPlanner(r sandbox.Resolver, seam sandbox.Service, confinement string) Planner {
	return func(ctx context.Context, argv, roots []string) (sandbox.Launch, error) {
		if r == nil {
			return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox policy resolver is mounted")
		}
		req := sandbox.HelperRequest{Kind: HelperKind, WriteRoots: roots, Owned: true}
		switch confinement {
		case ConfinementStrict:
			req.Require = sandbox.RequireFull
		case ConfinementOff:
			req.Unconfined, req.WriteRoots = true, nil
		}
		pol, err := r.ForHelper(ctx, req)
		if err != nil {
			return sandbox.Launch{}, err
		}
		if req.Unconfined {
			return sandbox.Helper(pol, HelperKind)
		}
		if seam == nil {
			return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox seam is mounted, so the recognition program cannot run confined")
		}
		l, err := seam.Prepare(ctx, pol, argv)
		if err != nil && confinement != ConfinementStrict && herr.Kind(err) == sandbox.CodeNetworkUnenforceable {
			req.Network = true
			if pol, err = r.ForHelper(ctx, req); err != nil {
				return sandbox.Launch{}, err
			}
			return seam.Prepare(ctx, pol, argv)
		}
		return l, err
	}
}
