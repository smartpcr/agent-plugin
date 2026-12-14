// Package engine is workflow.engine (C129, DH-D-PTC-2, DH-D-PTC-3): the one
// provider of workflow.Service. It owns every run: it validates the request,
// writes the script and its args into a private run directory, appends and
// flushes workflow/run-start, starts the interpreter through its Supervisor and
// runs one goroutine per run that selects on the script's exit, the budget, the
// hosting call's context and cancel requests. Every path runs the one stop
// sequence: revoke the hosting call's token (Request.Revoke, which is
// tools.Run.RevokeScriptEnv), interrupt the tree, wait the grace, kill the tree,
// wait up to the settle bound, remove the run directory, append
// workflow/run-end, close Done (ptc-workflow.md sec. 6.3, INV-11).
package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// The workflow variables of the script environment (ptc-workflow.md sec. 6.1).
const (
	EnvRun         = "DSH_WORKFLOW_RUN"
	EnvArgs        = "DSH_WORKFLOW_ARGS"
	EnvMaxParallel = "DSH_WORKFLOW_MAX_PARALLEL"
)

// Config is workflow/engine.Config; zero fields take the defaults.
type Config struct {
	MaxConcurrentAgents int           `json:"maxConcurrentAgents,omitempty"`
	MaxTotalAgents      int           `json:"maxTotalAgents,omitempty"`
	DefaultRuntime      time.Duration `json:"defaultRuntime,omitempty"`
	MaxRuntime          time.Duration `json:"maxRuntime,omitempty"`
	// Grace is the stop ladder's wait between the interrupt and the kill.
	Grace          time.Duration `json:"grace,omitempty"`
	SettleTimeout  time.Duration `json:"settleTimeout,omitempty"`
	MaxScriptBytes int           `json:"maxScriptBytes,omitempty"`
	MaxArgsBytes   int           `json:"maxArgsBytes,omitempty"`
	MaxStdoutBytes int           `json:"maxStdoutBytes,omitempty"`
	NarrationLines int           `json:"narrationLines,omitempty"`
}

// The defaults; the numbers without an upstream default are the spec's
// proposals.
const (
	DefaultMaxTotalAgents = 1000
	DefaultRuntime        = 30 * time.Minute
	DefaultMaxRuntime     = 4 * time.Hour
	DefaultGrace          = 5 * time.Second
	DefaultSettleTimeout  = 30 * time.Second
	DefaultMaxScriptBytes = 256 << 10
	DefaultMaxArgsBytes   = 1 << 20
	DefaultMaxStdoutBytes = 64 << 20
	DefaultNarrationLines = 2000
	// maxNarrationLine bounds one narration line.
	maxNarrationLine = 4096
	// stderrTail is how many narration lines a result carries.
	stderrTail = 20
)

// WithDefaults is c with every zero field set.
func (c Config) WithDefaults() Config {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	dur := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.MaxConcurrentAgents, 4)
	def(&c.MaxTotalAgents, DefaultMaxTotalAgents)
	dur(&c.DefaultRuntime, DefaultRuntime)
	dur(&c.MaxRuntime, DefaultMaxRuntime)
	dur(&c.Grace, DefaultGrace)
	dur(&c.SettleTimeout, DefaultSettleTimeout)
	def(&c.MaxScriptBytes, DefaultMaxScriptBytes)
	def(&c.MaxArgsBytes, DefaultMaxArgsBytes)
	def(&c.MaxStdoutBytes, DefaultMaxStdoutBytes)
	def(&c.NarrationLines, DefaultNarrationLines)
	c.DefaultRuntime = min(c.DefaultRuntime, c.MaxRuntime)
	return c
}

// Interpreter is one way to run a script: Argv followed by the script file.
type Interpreter struct {
	Name string
	// Argv is the absolute program and its leading arguments.
	Argv []string
	// Ext is the script file's extension (".sh", ".ps1").
	Ext string
}

// Options are what the engine runs with.
type Options struct {
	// Supervisor starts the script's tree; required.
	Supervisor Supervisor
	// RunRoot holds one private directory per run; required.
	RunRoot string
	// Interpreters are those that resolved on this machine; the first is the
	// default.
	Interpreters []Interpreter
	// Clock is nil for the wall clock.
	Clock Clock
	// OnNarrate receives every narration line live (workflow.Narrated).
	OnNarrate func(id workflow.RunID, line string)
}

// Engine is the workflow service.
type Engine struct {
	cfg  Config
	opt  Options
	clk  Clock
	mu   sync.Mutex
	runs map[workflow.RunID]*run
	shut bool
	// admitting counts the starts admitted before Close set shut and not yet
	// registered, so Close cannot miss a run that is about to start.
	admitting sync.WaitGroup
}

var _ workflow.Service = (*Engine)(nil)

// New is an engine; it removes run directories a crashed host left in RunRoot.
func New(cfg Config, o Options) (*Engine, error) {
	if o.Supervisor == nil || o.RunRoot == "" {
		return nil, errors.New("workflow.engine: a supervisor and a run root are required")
	}
	if err := os.MkdirAll(o.RunRoot, 0o700); err != nil {
		return nil, fmt.Errorf("workflow.engine: run root: %w", err)
	}
	if left, err := os.ReadDir(o.RunRoot); err == nil {
		for _, d := range left {
			_ = os.RemoveAll(filepath.Join(o.RunRoot, d.Name()))
		}
	}
	clk := o.Clock
	if clk == nil {
		clk = realClock{}
	}
	return &Engine{cfg: cfg.WithDefaults(), opt: o, clk: clk, runs: map[workflow.RunID]*run{}}, nil
}

// Config is the configuration in force.
func (e *Engine) Config() Config { return e.cfg }

// Interpreters is the names that resolved, the default first.
func (e *Engine) Interpreters() []string {
	out := make([]string, 0, len(e.opt.Interpreters))
	for _, i := range e.opt.Interpreters {
		out = append(out, i.Name)
	}
	return out
}

func (e *Engine) interpreter(name string) (Interpreter, bool) {
	if name == "" && len(e.opt.Interpreters) > 0 {
		return e.opt.Interpreters[0], true
	}
	i := slices.IndexFunc(e.opt.Interpreters, func(i Interpreter) bool { return i.Name == name })
	if i < 0 {
		return Interpreter{}, false
	}
	return e.opt.Interpreters[i], true
}

// validate refuses a request before anything exists.
func (e *Engine) validate(req workflow.Request) (Interpreter, error) {
	if req.Log == nil || req.Hosting == "" || req.Owner.IsZero() {
		return Interpreter{}, workflow.Errorf(workflow.CodeUnavailable, "a run needs a hosting call, its owner and its session")
	}
	if is := req.Meta.Validate(); len(is) > 0 {
		return Interpreter{}, &workflow.Error{Code: workflow.CodeInvalidMeta, Issues: is}
	}
	switch {
	case strings.TrimSpace(req.Script.Text) == "":
		return Interpreter{}, workflow.Errorf(workflow.CodeInvalidScript, "the script is empty")
	case len(req.Script.Text) > e.cfg.MaxScriptBytes:
		return Interpreter{}, workflow.Errorf(workflow.CodeInvalidScript, "the script is %d bytes, above %d", len(req.Script.Text), e.cfg.MaxScriptBytes)
	case len(req.Args) > e.cfg.MaxArgsBytes:
		return Interpreter{}, workflow.Errorf(workflow.CodeInvalidScript, "args are %d bytes, above %d", len(req.Args), e.cfg.MaxArgsBytes)
	case req.Budget < 0 || req.Budget > e.cfg.MaxRuntime:
		return Interpreter{}, workflow.Errorf(workflow.CodeInvalidScript, "the budget may only lower %s", e.cfg.MaxRuntime)
	case req.MaxAgents < 0 || req.MaxAgents > e.cfg.MaxTotalAgents:
		return Interpreter{}, workflow.Errorf(workflow.CodeInvalidScript, "maxAgents may only lower %d", e.cfg.MaxTotalAgents)
	}
	in, ok := e.interpreter(req.Script.Interpreter)
	if !ok {
		return Interpreter{}, workflow.Errorf(workflow.CodeUnknownInterpreter, "%q did not resolve here; have %v", req.Script.Interpreter, e.Interpreters())
	}
	return in, nil
}

// Check is validate's refusal of req, nil when Start would take it.
func (e *Engine) Check(req workflow.Request) error {
	_, err := e.validate(req)
	return err
}

func newID() workflow.RunID {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return workflow.RunID("wf-" + hex.EncodeToString(b[:]))
}

// runParent is where a run's directory goes: a place the confined script
// reads without widening its policy. A workspace-write confiner may hide the
// host's temporary directory (bubblewrap mounts a private /tmp and binds back
// only the write roots), so under workspace-write the directory goes below the
// session's scratch root, else below its first write root; a read-only or
// unconfined script reads RunRoot as it is. Below a workspace root the
// directory is hidden.
func (e *Engine) runParent(p sandbox.Policy) (dir, prefix string) {
	if p.IsZero() || p.Mode() != sandbox.WorkspaceWrite {
		return e.opt.RunRoot, ""
	}
	roots := p.WriteRoots()
	for _, r := range roots {
		if r.Source == sandbox.SourceScratch {
			return r.Path, "dsh-workflow-"
		}
	}
	if len(roots) > 0 {
		return roots[0].Path, ".dsh-workflow-"
	}
	return e.opt.RunRoot, ""
}

// Start validates req, records the run and starts its script. An error means
// no run exists and nothing was logged; a script that cannot start is a run
// that ended failed with workflow/start-failed.
func (e *Engine) Start(ctx context.Context, req workflow.Request) (workflow.Run, error) {
	in, err := e.validate(req)
	if err != nil {
		return nil, err
	}
	budget := req.Budget
	if budget == 0 {
		budget = e.cfg.DefaultRuntime
	}
	maxAgents := e.cfg.MaxTotalAgents
	if req.MaxAgents > 0 {
		maxAgents = req.MaxAgents
	}
	e.mu.Lock()
	if e.shut {
		e.mu.Unlock()
		return nil, workflow.Errorf(workflow.CodeUnavailable, "the engine is unloading")
	}
	e.admitting.Add(1)
	e.mu.Unlock()
	defer e.admitting.Done()

	id := newID()
	parent, prefix := e.runParent(req.Policy)
	dir := filepath.Join(parent, prefix+string(id))
	script := filepath.Join(dir, "workflow"+in.Ext)
	argsFile := ""
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, workflow.Errorf(workflow.CodeUnavailable, "run directory: %v", err)
	}
	werr := os.WriteFile(script, []byte(req.Script.Text), 0o600)
	if werr == nil && len(req.Args) > 0 {
		argsFile = filepath.Join(dir, "args.json")
		werr = os.WriteFile(argsFile, req.Args, 0o600)
	}
	if werr != nil {
		_ = os.RemoveAll(dir)
		return nil, workflow.Errorf(workflow.CodeUnavailable, "run directory: %v", werr)
	}
	sum := sha256.Sum256([]byte(req.Script.Text))
	limits := workflow.Limits{MaxAgents: maxAgents, MaxConcurrent: e.cfg.MaxConcurrentAgents, BudgetMs: budget.Milliseconds()}
	d, err := workflow.RunStartType.Draft(workflow.RunStart{RunID: id, HostingCall: req.Hosting, Meta: req.Meta,
		Interpreter: in.Name, ScriptSHA256: hex.EncodeToString(sum[:]), ScriptOrigin: req.Script.Origin,
		Dir: req.Dir, Limits: limits, Sandbox: sandboxOf(req), Background: req.JobID != "", JobID: req.JobID})
	if err == nil {
		if _, err = req.Log.Append(ctx, d); err == nil {
			_, err = req.Log.Flush(ctx)
		}
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, workflow.Errorf(workflow.CodeRecordFailed, "workflow/run-start: %v", err)
	}

	r := &run{e: e, ctx: ctx, req: req, dir: dir, budget: budget, done: make(chan struct{}), cancelC: make(chan struct{}),
		slots: make(chan struct{}, e.cfg.MaxConcurrentAgents), stopping: make(chan struct{}), maxAgents: maxAgents, open: map[int]*slot{},
		info: workflow.Info{ID: id, Owner: req.Owner, Hosting: req.Hosting, Meta: req.Meta, Interpreter: in.Name,
			State: workflow.StateStarting, Started: e.clk.Now()}}
	env := slices.Clone(req.Env)
	env = append(env, req.ScriptEnv...)
	env = append(env, EnvRun+"="+string(id), EnvMaxParallel+"="+strconv.Itoa(e.cfg.MaxConcurrentAgents))
	if argsFile != "" {
		env = append(env, EnvArgs+"="+argsFile)
	}
	e.mu.Lock()
	e.runs[id] = r
	e.mu.Unlock()
	tree, err := e.opt.Supervisor.Launch(ctx, Launch{Run: id, Argv: append(slices.Clone(in.Argv), script), Dir: req.Dir,
		Env: env, Policy: req.Policy, MaxStdout: e.cfg.MaxStdoutBytes, Narrate: r.narrate, Grace: e.cfg.Grace})
	if err != nil {
		// A stop during the start (the sandbox plan honours ctx) is a cancel,
		// not a start failure.
		if ctx.Err() != nil {
			r.settle(workflow.StopCancelled, workflow.CodeCancelled, context.Cause(ctx), workflow.Cleanup{State: workflow.CleanupComplete})
			return r, nil
		}
		r.settle(workflow.StopFailed, workflow.CodeStartFailed, err, workflow.Cleanup{State: workflow.CleanupComplete})
		return r, nil
	}
	r.mu.Lock()
	r.tree, r.info.State = tree, workflow.StateRunning
	r.mu.Unlock()
	go r.loop(ctx)
	return r, nil
}

// Lookup is a copy of run id while the engine holds it.
func (e *Engine) Lookup(id workflow.RunID) (workflow.Info, bool) {
	e.mu.Lock()
	r, ok := e.runs[id]
	e.mu.Unlock()
	if !ok {
		return workflow.Info{}, false
	}
	return r.Info(), true
}

// List is a copy of every held run of owner.
func (e *Engine) List(owner agent.Ref) []workflow.Info {
	e.mu.Lock()
	rs := make([]*run, 0, len(e.runs))
	for _, r := range e.runs {
		if r.req.Owner.Session == owner.Session {
			rs = append(rs, r)
		}
	}
	e.mu.Unlock()
	out := make([]workflow.Info, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Info())
	}
	slices.SortFunc(out, func(a, b workflow.Info) int { return a.Started.Compare(b.Started) })
	return out
}

// Cancel stops run id when by is its owner.
func (e *Engine) Cancel(_ context.Context, by agent.Ref, id workflow.RunID, cause error) error {
	e.mu.Lock()
	r, ok := e.runs[id]
	e.mu.Unlock()
	if !ok {
		return workflow.Errorf(workflow.CodeNoRun, "no live run %s", id)
	}
	if r.req.Owner.Session != by.Session {
		return workflow.Errorf(workflow.CodeNotOwner, "run %s belongs to %s", id, r.req.Owner.Session)
	}
	r.Cancel(cause)
	return nil
}

// ErrPolicyChanged is the cause of a run whose session's sandbox policy
// narrowed while it ran (DH-ADR-PTC-6).
var ErrPolicyChanged = errors.New("policy-changed: the session's sandbox mode narrowed during the run")

// PolicyNarrowed cancels with ErrPolicyChanged every live run of session whose
// captured sandbox mode is wider than to; a widening, or the same mode, reaches
// no running process. It returns how many runs it cancelled.
func (e *Engine) PolicyNarrowed(session string, to sandbox.Mode) int {
	e.mu.Lock()
	var hit []*run
	for _, r := range e.runs {
		if string(r.req.Owner.Session) != session || r.req.Policy.IsZero() {
			continue
		}
		if r.req.Policy.Mode().Wider(to) {
			hit = append(hit, r)
		}
	}
	e.mu.Unlock()
	for _, r := range hit {
		r.Cancel(ErrPolicyChanged)
	}
	return len(hit)
}

// ErrUnload is the cause of the runs the engine stops when it unloads.
var ErrUnload = errors.New("the workflow engine is unloading")

// Close refuses new runs, waits for the starts admitted before it to register
// their runs (so none launches after the snapshot), cancels every held run and
// waits until each settled or ctx ends.
func (e *Engine) Close(ctx context.Context) error {
	e.mu.Lock()
	e.shut = true
	e.mu.Unlock()
	admitted := make(chan struct{})
	go func() { e.admitting.Wait(); close(admitted) }()
	select {
	case <-admitted:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	e.mu.Lock()
	rs := make([]*run, 0, len(e.runs))
	for _, r := range e.runs {
		rs = append(rs, r)
	}
	e.mu.Unlock()
	for _, r := range rs {
		r.Cancel(ErrUnload)
	}
	for _, r := range rs {
		select {
		case <-r.done:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	return nil
}

// sandboxOf is what run-start says of the sandbox: the policy's mode; the
// confirmed backend and enforcement are known only once the script started
// and go to run-end.
func sandboxOf(req workflow.Request) workflow.Sandbox {
	if req.Policy.IsZero() {
		return workflow.Sandbox{}
	}
	return workflow.Sandbox{Mode: string(req.Policy.Mode())}
}

func (e *Engine) drop(id workflow.RunID) {
	e.mu.Lock()
	delete(e.runs, id)
	e.mu.Unlock()
}
