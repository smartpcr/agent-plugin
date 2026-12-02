package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/shellpty"
)

// PersistentName is the persistent tools' component (C115, DH-D-EXEC-10).
const PersistentName = "shellexec.tools-persistent"

// The persistent outcomes and shell states.
const (
	OutcomeExited      = "exited"
	OutcomeTimedOut    = "timed-out"
	OutcomeCancelled   = "cancelled"
	OutcomeShellExited = "shell-exited"

	ShellStarted = "started" // the call opened a new shell
	ShellKept    = "kept"    // the shell outlives the call
	ShellReset   = "reset"   // the shell was closed; the next call starts fresh
)

// PersistentConfig configures one persistent tool (UP-CFG-dsh-tool-*-persistent).
type PersistentConfig struct {
	// Backend is the shell: bash or pwsh; it is also the tool's name.
	Backend string `json:"backend"`
	// Path is the shell program; empty looks it up on PATH.
	Path        string        `json:"path,omitempty"`
	Timeout     time.Duration `json:"timeout,omitempty"`     // 300s
	MaxTimeout  time.Duration `json:"maxTimeout,omitempty"`  // 600s
	OutputBytes int           `json:"outputBytes,omitempty"` // 16,000
	Description string        `json:"description,omitempty"`
	// Grace is how long an interrupted command has to reach the prompt (3s).
	Grace time.Duration `json:"grace,omitempty"`
	// OpenTimeout bounds starting a call's shell (30s); it is not part of the
	// command's timeout.
	OpenTimeout time.Duration `json:"openTimeout,omitempty"`
	// RunDir is where command files are delivered; empty is dsh/run under the
	// user cache directory. It must be readable inside the sandbox, so it is
	// never under /tmp or $XDG_RUNTIME_DIR, which confined modes replace.
	RunDir string `json:"runDir,omitempty"`
}

func (c PersistentConfig) withDefaults() PersistentConfig {
	if c.Timeout <= 0 {
		c.Timeout = 300 * time.Second
	}
	if c.MaxTimeout <= 0 {
		c.MaxTimeout = 600 * time.Second
	}
	c.Timeout = min(c.Timeout, c.MaxTimeout)
	if c.OutputBytes <= 0 {
		c.OutputBytes = 16000
	}
	if c.Grace <= 0 {
		c.Grace = 3 * time.Second
	}
	if c.OpenTimeout <= 0 {
		c.OpenTimeout = 30 * time.Second
	}
	return c
}

// PersistentDeps are what the persistent tool runs with.
type PersistentDeps struct {
	Terminals *terminal.Service // required
	Resolver  sandbox.Resolver  // required
	Sandbox   sandbox.Service   // required: plans each shell under its owner's policy
	Workdir   workdir.Lookup    // the shell's starting directory; nil is the host's
	// Env is the shell's environment; nil is the host's, scrubbed (subprocess.BuildEnv).
	Env subprocess.Env
}

// PersistentIn is the input of a persistent tool.
type PersistentIn struct {
	Command   string `json:"command" dsh:"required" jsonschema:"the command to run in the persistent shell"`
	TimeoutMs int64  `json:"timeoutMs,omitempty" dsh:"min=0" jsonschema:"optional timeout in milliseconds"`
	Restart   bool   `json:"restart,omitempty" jsonschema:"close the shell and start a fresh one before running the command"`
}

// PersistentResult is the structured outcome of one persistent command.
type PersistentResult struct {
	Shell   string `json:"shell"`
	Command string `json:"command"`
	// Outcome is exited, timed-out, cancelled or shell-exited.
	Outcome string `json:"outcome"`
	// ExitCode is the command's status; -1 when no end line was read.
	ExitCode int `json:"exitCode"`
	// Cwd is the shell's directory after the command (the end line's).
	Cwd string `json:"cwd,omitempty"`
	// Output is the screen text between the start and end lines, its tail when
	// longer than OutputBytes.
	Output    string `json:"output"`
	Truncated bool   `json:"truncated,omitempty"`
	// ShellState is started, kept or reset.
	ShellState string `json:"shellState"`
	Stop       *Stop  `json:"stop,omitempty"`
	Notice     string `json:"notice,omitempty"`
	TimeoutMs  int64  `json:"timeoutMs"`
	DurationMs int64  `json:"durationMs"`
}

// Persistent is one persistent shell tool: a shell per owner (the calling
// agent), opened on its first call and kept between calls, with the owner's
// calls run one at a time in arrival order.
type Persistent struct {
	cfg     PersistentConfig
	deps    PersistentDeps
	dialect shellpty.Dialect
	typ     string
	runDir  string
	release func()

	mu     sync.Mutex
	owners map[terminal.Owner]*ownerShell
	closed bool
	// closeTerminal is deps.Terminals.Close; tests make it fail.
	closeTerminal func(context.Context, terminal.Owner, string) error
	enqueued      func() // test hook: a call took its place in its owner's queue
}

type ownerShell struct {
	tail chan struct{} // closed when the owner's last queued call is done
	id   string        // the open terminal; "" none
	// doomed: the shell was reset but its close failed. It is never used
	// again; each call retries the close and refuses until it succeeds.
	doomed bool
	// secrets are the script tokens of every call the owner made, masked in
	// all its later output too: a shell variable, a file or a background job
	// can keep a revoked token and print it in a later call (tools.md: a token
	// is never written to the session log). Kept until the owner ends.
	secrets []string
	// life ends when the owner does (Forget, Close): its queued and running
	// calls, and an open in flight, are cancelled.
	life context.Context
	end  context.CancelCauseFunc
}

type policyKey struct{}

// NewPersistent registers the shell backend with deps.Terminals.
func NewPersistent(deps PersistentDeps, cfg PersistentConfig) (*Persistent, error) {
	cfg = cfg.withDefaults()
	if deps.Terminals == nil || deps.Resolver == nil || deps.Sandbox == nil {
		return nil, errors.New("shellexec.tools-persistent: the terminal service, the policy resolver and the sandbox are required")
	}
	d := shellpty.Dialect(cfg.Backend)
	if d != shellpty.Bash && d != shellpty.Pwsh {
		return nil, fmt.Errorf("shellexec.tools-persistent: backend %q is not bash or pwsh", cfg.Backend)
	}
	env := deps.Env
	if env == nil {
		env = subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})
	}
	parent := cfg.RunDir
	if parent == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return nil, fmt.Errorf("shellexec.tools-persistent: no run directory: %w", err)
		}
		parent = filepath.Join(cache, "dsh", "run")
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, "dsh-run-")
	if err != nil {
		return nil, err
	}
	p := &Persistent{cfg: cfg, deps: deps, dialect: d, typ: "persistent-" + string(d), runDir: dir, owners: map[terminal.Owner]*ownerShell{}}
	p.closeTerminal = deps.Terminals.Close
	b, err := shellpty.New(shellpty.Config{Dialect: d, Path: cfg.Path, Env: env, RunDir: dir, Plan: p.plan})
	if err == nil {
		p.release, err = deps.Terminals.Register(p.typ, b)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	// Every shell of this tool gets the run directory as $DSH_RUN_DIR and a
	// confined one sees the host read-only, so the directory is search-only:
	// a shell reaches a call's files by the name typed to it, but cannot list
	// the directory to find another owner's call and its sidecar (deliver).
	if err := os.Chmod(dir, runDirMode); err != nil {
		p.release()
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return p, nil
}

// runDirMode is the run directory's mode: write and search, no read.
const runDirMode = 0o300

// plan is the shell's launch plan under the policy the opening call resolved.
func (p *Persistent) plan(ctx context.Context, _ terminal.StartRequest, argv []string) (sandbox.Launch, error) {
	pol, ok := ctx.Value(policyKey{}).(sandbox.Policy)
	if !ok {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "a persistent shell starts only from a call")
	}
	return p.deps.Sandbox.Prepare(ctx, pol, argv)
}

// Declaration is the model-facing tool.
func (p *Persistent) Declaration() *htools.Declaration {
	return htools.Define(htools.Spec[PersistentIn, PersistentResult]{
		Name:        p.cfg.Backend,
		Description: p.description(),
		Run:         p.Run,
		// queue wait + command (MaxTimeout), shell open, interrupt and probe.
		Timeout:         p.cfg.MaxTimeout + p.cfg.OpenTimeout + 2*p.cfg.Grace + 5*time.Second,
		Grace:           min(2*p.cfg.Grace+2*time.Second, htools.MaxGrace),
		BoundsOwnOutput: true,
		Effects:         []htools.Effect{htools.EffectFiles, htools.EffectProcess, htools.EffectNetwork},
		HostsScripts:    htools.HostsCall,
	})
}

func (p *Persistent) description() string {
	if p.cfg.Description != "" {
		return p.cfg.Description
	}
	return fmt.Sprintf("Run a %s command in your persistent shell, under the session's sandbox policy. The shell starts in the session's working directory on your first call;"+
		" the directory, variables and functions carry to your next calls, which run one at a time in order. restart starts a fresh shell first."+
		" timeoutMs: default %d, at most %d; it counts from the call's arrival, including waiting for your earlier calls; a command past it is interrupted, and the result says whether the shell was kept or reset."+
		" The result is JSON: outcome, exitCode, cwd, output (its tail when cut), shellState.", p.cfg.Backend, p.cfg.Timeout.Milliseconds(), p.cfg.MaxTimeout.Milliseconds())
}

// Run runs in.Command in the owner's shell, with the call's script environment
// when the pipeline issued one.
func (p *Persistent) Run(ctx context.Context, in PersistentIn, run htools.Run) (PersistentResult, error) {
	env, _ := run.ScriptEnv()
	return p.run(ctx, in, run, env)
}

func (p *Persistent) run(ctx context.Context, in PersistentIn, run htools.Run, env []string) (PersistentResult, error) {
	if run.Agent.Session == "" {
		return PersistentResult{}, herr.New(sandbox.CodeUnavailable, "a shell command needs a session")
	}
	owner := terminal.Owner(run.Agent.String())
	budget := time.Duration(min(in.TimeoutMs, p.cfg.MaxTimeout.Milliseconds())) * time.Millisecond
	if budget <= 0 {
		budget = p.cfg.Timeout
	}
	// The budget runs from the call's arrival, so waiting behind the owner's
	// earlier calls counts against it: the call ends within the tool's
	// declared Timeout as timed-out, not cut by the pipeline as cancelled.
	// Opening the shell does not count; it has its own bound (OpenTimeout),
	// which the declared Timeout includes.
	start := time.Now()
	res := PersistentResult{Shell: p.cfg.Backend, Command: in.Command, ExitCode: -1, ShellState: ShellKept, TimeoutMs: budget.Milliseconds()}
	qctx, qcancel := context.WithDeadlineCause(ctx, start.Add(budget), errBudget)
	done, life, err := p.enqueue(qctx, owner)
	qcancel()
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, errBudget) {
			return p.queuedOut(owner, budget, start, res), nil
		}
		return PersistentResult{}, err
	}
	defer done()
	remaining := budget - time.Since(start)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(life, func() { cancel(context.Cause(life)) })()
	if remaining <= 0 {
		return p.queuedOut(owner, budget, start, res), nil
	}
	if in.Restart {
		if err := p.reset(ctx, owner); err != nil {
			return PersistentResult{}, err
		}
	}
	octx, ocancel := context.WithTimeoutCause(ctx, p.cfg.OpenTimeout, errOpenTimeout)
	id, started, err := p.shell(octx, owner, run)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(octx), errOpenTimeout) {
		err = herr.Wrap(terminal.ReasonSetupFailed, err, fmt.Sprintf("the shell did not start within %s", p.cfg.OpenTimeout))
	}
	ocancel()
	if err != nil {
		return PersistentResult{}, err
	}
	if started {
		res.ShellState = ShellStarted
	}
	secrets := p.remember(owner, env) // before the shell sees the token
	nonce, err := p.deliver(in.Command, env)
	if err != nil {
		return PersistentResult{}, err
	}
	defer p.discard(nonce)
	// The output is read from here on, also by the recovery after an interrupt.
	from, err := p.deps.Terminals.Mark(owner, id)
	if err != nil {
		p.forget(ctx, owner)
		return PersistentResult{}, err
	}
	until := ended(nonce, p.prompt())
	out, err := p.deps.Terminals.Send(ctx, owner, id, terminal.SendRequest{
		Input:   []byte(shellpty.RunLine(p.dialect, nonce)),
		Until:   until,
		Timeout: remaining,
		From:    from,
		// Only the end line settles a command; a prompt, a read or silence do not.
		UntilOnly: true,
	})
	switch {
	case err != nil && ctx.Err() != nil:
		res.Outcome, res.Stop = OutcomeCancelled, &Stop{Reason: StopCancelled, BudgetMs: budget.Milliseconds(), Cause: errText(context.Cause(ctx))}
		out = p.recover(ctx, run, owner, id, nonce, from, &res)
	case err != nil:
		if herr.Has(err, terminal.ReasonScreenFailed) {
			p.forget(ctx, owner) // a shell whose screen cannot be read is not reused
		}
		return PersistentResult{}, err
	case out.Ready == terminal.SessionExit:
		res.Outcome, res.ShellState = OutcomeShellExited, ShellReset
		p.forget(ctx, owner)
	case out.Ready != terminal.Completed:
		res.Outcome, res.Stop = OutcomeTimedOut, &Stop{Reason: StopTimeout, BudgetMs: budget.Milliseconds()}
		out = p.recover(ctx, run, owner, id, nonce, from, &res)
	default:
		res.Outcome = OutcomeExited
	}
	p.parse(out, nonce, secrets, &res)
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

var (
	// errBudget is the cause when a call's budget ends while it is queued.
	errBudget = errors.New("the call's timeout passed while it waited for the owner's earlier calls")
	// errOpenTimeout is the cause when the shell does not open in OpenTimeout.
	errOpenTimeout = errors.New("the shell did not open in time")
)

// queuedOut is the timed-out result of a call whose budget ended while it
// waited behind the owner's earlier calls: the command did not run. The shell
// is kept when the owner has one open, else the next call starts one.
func (p *Persistent) queuedOut(owner terminal.Owner, budget time.Duration, start time.Time, res PersistentResult) PersistentResult {
	p.mu.Lock()
	open := false
	if st := p.owners[owner]; st != nil {
		open = st.id != "" && !st.doomed
	}
	p.mu.Unlock()
	res.ShellState = ShellKept
	if !open {
		res.ShellState = ShellReset
	}
	res.Outcome, res.Stop = OutcomeTimedOut, &Stop{Reason: StopTimeout, BudgetMs: budget.Milliseconds()}
	res.Notice = "the timeout passed while the call waited for your earlier calls; the command was not run"
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

// enqueue waits for the owner's earlier calls; done lets the next one run.
// life is the owner's lifetime.
func (p *Persistent) enqueue(ctx context.Context, owner terminal.Owner) (done func(), life context.Context, err error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, nil, herr.New(terminal.ReasonShutdown, "the persistent shell tool has unloaded")
	}
	st := p.ownerLocked(owner)
	prev, mine := st.tail, make(chan struct{})
	st.tail = mine
	hook := p.enqueued
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	if prev != nil {
		select {
		case <-prev:
		case <-ctx.Done():
			go func() { <-prev; close(mine) }()
			return nil, nil, context.Cause(ctx)
		case <-st.life.Done():
			go func() { <-prev; close(mine) }()
			return nil, nil, context.Cause(st.life)
		}
	}
	if err := context.Cause(st.life); err != nil {
		close(mine)
		return nil, nil, err
	}
	return func() { close(mine) }, st.life, nil
}

func (p *Persistent) ownerLocked(owner terminal.Owner) *ownerShell {
	st := p.owners[owner]
	if st == nil {
		st = &ownerShell{}
		st.life, st.end = context.WithCancelCause(context.Background())
		p.owners[owner] = st
	}
	return st
}

// shell is the owner's open shell, opened now under the session's policy when
// it has none.
func (p *Persistent) shell(ctx context.Context, owner terminal.Owner, run htools.Run) (id string, started bool, err error) {
	p.mu.Lock()
	st := p.ownerLocked(owner)
	id, doomed := st.id, st.doomed
	p.mu.Unlock()
	if doomed {
		if err := p.forget(ctx, owner); err != nil {
			return "", false, herr.Wrap(terminal.ReasonSetupFailed, err, "the previous shell was reset but could not be closed; it is not reused")
		}
		id = ""
	}
	if id != "" {
		return id, false, nil
	}
	// Admit orders the policy and the launch against a mode change (the fence).
	pol, release, err := p.deps.Terminals.Admit(ctx, run.Agent.Session, p.deps.Resolver)
	if err != nil {
		return "", false, err
	}
	defer release()
	if err := pol.Validate(); err != nil {
		return "", false, err
	}
	// The shell outlives this call, but the endpoint directory is the
	// service's, the same for every later call that hands it a script
	// environment, so the shell is opened able to reach it (DH-D-SANDBOX-7).
	if d := run.ScriptDir(); d != "" {
		if pol, err = pol.WithEndpoint(d); err != nil {
			return "", false, err
		}
	}
	var dir string
	if p.deps.Workdir != nil {
		a, err := p.deps.Workdir.Access(run.Agent.Session)
		if err != nil {
			return "", false, err
		}
		if dir, err = a.Path(); err != nil {
			return "", false, err
		}
	}
	info, err := p.deps.Terminals.Open(context.WithValue(ctx, policyKey{}, pol), p.typ,
		terminal.StartRequest{Owner: owner, Session: run.Agent.Session, Size: proc.Size{Cols: 160, Rows: 40}, Dir: dir})
	if err != nil {
		return "", false, err
	}
	p.mu.Lock()
	p.ownerLocked(owner).id = info.ID
	p.mu.Unlock()
	return info.ID, true, nil
}

// deliver writes the command file and its sidecar of per-call values (the
// call's script environment, when the pipeline issued one) into a 0700
// directory of the call's own, and returns the run name `<dir>/<file>` typed
// to the owner's shell. Both parts are random and the run directory cannot be
// listed, so only the shell the name is typed to can reach the files: the
// sidecar's script token stays scoped to its call even while a read-only
// shell, which cannot remove the sidecar, runs the command.
func (p *Persistent) deliver(command string, env []string) (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	dir := hex.EncodeToString(b[:16])
	nonce := dir + "/" + hex.EncodeToString(b[16:])
	if err := os.Mkdir(filepath.Join(p.runDir, dir), 0o700); err != nil {
		return "", err
	}
	f := filepath.Join(p.runDir, filepath.FromSlash(nonce))
	if len(env) > 0 {
		if err := os.WriteFile(f+".env", []byte(p.sidecar(env)), 0o600); err != nil {
			p.discard(nonce)
			return "", err
		}
	}
	if err := os.WriteFile(f, []byte(command+"\n"), 0o600); err != nil {
		p.discard(nonce)
		return "", err
	}
	return nonce, nil
}

// sidecar is env in the form __dsh_run reads: K=V lines for pwsh, a sourced
// script for bash that exports each value and names them in __dsh_vars. PATH
// is not among them: __dsh_run unsets every value after the command.
func (p *Persistent) sidecar(env []string) string {
	var b strings.Builder
	var names []string
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if p.dialect == shellpty.Pwsh {
			fmt.Fprintf(&b, "%s=%s\n", k, v)
			continue
		}
		names = append(names, k)
		fmt.Fprintf(&b, "export %s='%s'\n", k, strings.ReplaceAll(v, "'", `'\''`))
	}
	if p.dialect == shellpty.Bash {
		fmt.Fprintf(&b, "__dsh_vars='%s'\n", strings.Join(names, " "))
	}
	return b.String()
}

func (p *Persistent) discard(nonce string) {
	f := filepath.Join(p.runDir, filepath.FromSlash(nonce))
	_ = os.Remove(f)
	_ = os.Remove(f + ".env")
	_ = os.Remove(filepath.Dir(f))
}

func (p *Persistent) prompt() string {
	if p.dialect == shellpty.Pwsh {
		return strings.TrimSpace(shellpty.PwshPrompt)
	}
	return strings.TrimSpace(shellpty.BashPrompt)
}

// ended matches the screen once the end line is out and the shell is back at
// its prompt, so nothing of this command reaches the next call's text.
func ended(nonce, prompt string) func(string) bool {
	tag := shellpty.EndTag + nonce + " "
	return func(text string) bool {
		i := strings.LastIndex(text, "\n"+tag)
		return i >= 0 && strings.HasSuffix(text[i:], "\n"+prompt)
	}
}

// recover interrupts the timed-out or cancelled command. The shell is kept
// only when it proves it reads commands again (DH-ADR-EXEC-6): the command's
// end line and the prompt, or else a probe __dsh_run of an empty file whose
// fresh nonce's end line and prompt follow within Grace. A prompt alone is not
// proof: a foreground program can print one and swallow the next command.
// A shell that does neither is closed. The call's script authority is revoked
// first.
//
// The interrupt is read from the command's mark, so the output it printed
// before the interrupt is kept in the result.
func (p *Persistent) recover(ctx context.Context, call htools.Run, owner terminal.Owner, id, nonce string, from terminal.Mark, res *PersistentResult) terminal.Result {
	call.RevokeScriptEnv()
	run := context.WithoutCancel(ctx)
	out, err := p.deps.Terminals.Send(run, owner, id, terminal.SendRequest{
		Input: []byte{0x03}, Until: ended(nonce, p.prompt()), Timeout: p.cfg.Grace, From: from, UntilOnly: true,
	})
	if err == nil && (out.Ready == terminal.Completed || p.probe(run, owner, id)) {
		res.Notice = "the command was interrupted; the shell was kept"
		return out
	}
	res.ShellState = ShellReset
	res.Notice = "the command was interrupted and the shell did not return to its prompt; it was closed and the next call starts a fresh shell"
	if err := p.forget(run, owner); err != nil {
		res.Notice = "the command was interrupted and the shell did not return to its prompt; closing it failed (" + err.Error() + "), so it is not reused and the next call retries the close"
	}
	return out
}

// probe runs an empty command and reports whether its end line and the prompt
// came back within Grace.
func (p *Persistent) probe(ctx context.Context, owner terminal.Owner, id string) bool {
	nonce, err := p.deliver("", nil)
	if err != nil {
		return false
	}
	defer p.discard(nonce)
	out, err := p.deps.Terminals.Send(ctx, owner, id, terminal.SendRequest{
		Input: []byte(shellpty.RunLine(p.dialect, nonce)), Until: ended(nonce, p.prompt()), Timeout: p.cfg.Grace, UntilOnly: true,
	})
	return err == nil && out.Ready == terminal.Completed
}

// reset closes the owner's shell for restart.
func (p *Persistent) reset(ctx context.Context, owner terminal.Owner) error {
	return p.forget(ctx, owner)
}

// forget closes and drops the owner's shell. A failed close marks it doomed:
// it stays known, is never sent to again, and the next call retries the close.
func (p *Persistent) forget(ctx context.Context, owner terminal.Owner) error {
	p.mu.Lock()
	st := p.owners[owner]
	id := ""
	if st != nil {
		id = st.id
	}
	closeTerminal := p.closeTerminal
	p.mu.Unlock()
	if id == "" {
		return nil
	}
	if err := closeTerminal(context.WithoutCancel(ctx), owner, id); err != nil && !herr.Has(err, terminal.ReasonNotFound) {
		p.mu.Lock()
		if st.id == id {
			st.doomed = true
		}
		p.mu.Unlock()
		return err
	}
	p.mu.Lock()
	if st.id == id {
		st.id, st.doomed = "", false
	}
	p.mu.Unlock()
	return nil
}

// remember adds the call's script token in env to the owner's secrets and
// returns them all: this call's output is masked for every token the owner's
// calls were given, not only its own.
func (p *Persistent) remember(owner terminal.Owner, env []string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.ownerLocked(owner)
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, htools.EnvToken+"="); ok && v != "" && !slices.Contains(st.secrets, v) {
			st.secrets = append(st.secrets, v)
		}
	}
	return slices.Clone(st.secrets)
}

// parse fills the result from the text between the start and end lines. The
// end line is read on its own: when the output outgrew the screen history and
// the start line is gone, the retained text before the end line is the tail.
//
// The call's secrets are masked in everything returned (DH-D-EXEC-7's rule for
// one-shot calls), before the tail is cut so no fragment survives.
func (p *Persistent) parse(out terminal.Result, nonce string, secrets []string, res *PersistentResult) {
	text := out.Text
	for _, v := range secrets {
		text = strings.ReplaceAll(text, v, subprocess.MaskText)
	}
	lines := strings.Split(text, "\n")
	from, to := -1, len(lines)
	for i, l := range lines {
		if from < 0 && l == shellpty.StartTag+nonce {
			from = i + 1
		}
		if rest, ok := strings.CutPrefix(l, shellpty.EndTag+nonce+" "); ok {
			to = i
			code, cwd, _ := strings.Cut(rest, " ")
			if n, err := strconv.Atoi(code); err == nil {
				res.ExitCode = n
			}
			res.Cwd = cwd
		}
	}
	if from < 0 || from > to {
		if !out.Truncated {
			return
		}
		from, res.Truncated = 0, true
	}
	if to < len(lines) && to > from && lines[to-1] == "" {
		to-- // the end line's leading newline
	}
	text = strings.Join(lines[from:to], "\n")
	if to == len(lines) && len(lines) > from && strings.TrimSpace(lines[len(lines)-1]) == p.prompt() {
		text = strings.Join(lines[from:len(lines)-1], "\n")
	}
	if len(text) > p.cfg.OutputBytes {
		i := len(text) - p.cfg.OutputBytes
		for i < len(text) && !utf8.RuneStart(text[i]) {
			i++
		}
		text, res.Truncated = text[i:], true
	}
	res.Output = text
}

// Forget closes the shell of an owner that ended. Its queued and running
// calls, and a shell still opening, are cancelled and awaited first, so no
// shell of the owner is left behind.
func (p *Persistent) Forget(ctx context.Context, owner terminal.Owner) error {
	p.mu.Lock()
	st := p.owners[owner]
	p.mu.Unlock()
	if st == nil {
		return nil
	}
	return p.end(ctx, owner, st, errors.New("the shell's owner has ended"))
}

// end cancels st's calls, awaits them and closes its shell.
func (p *Persistent) end(ctx context.Context, owner terminal.Owner, st *ownerShell, cause error) error {
	st.end(herr.Wrap(terminal.ReasonShutdown, cause, "persistent shell"))
	p.mu.Lock()
	tail := st.tail
	p.mu.Unlock()
	if tail != nil {
		select {
		case <-tail:
		case <-ctx.Done():
			return errors.Join(errors.New("persistent shell: a call did not settle"), context.Cause(ctx))
		}
	}
	err := p.forget(ctx, owner)
	p.mu.Lock()
	if p.owners[owner] == st && st.id == "" {
		delete(p.owners, owner)
	}
	p.mu.Unlock()
	return err
}

// Close ends every owner as Forget does, unregisters the backend and removes
// the run directory; it is the tool's unload.
func (p *Persistent) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	owners := make(map[terminal.Owner]*ownerShell, len(p.owners))
	for o, st := range p.owners {
		owners[o] = st
	}
	p.mu.Unlock()
	errs := make(chan error, len(owners))
	for o, st := range owners {
		go func() { errs <- p.end(ctx, o, st, errors.New("the persistent shell tool has unloaded")) }()
	}
	all := []error{}
	for range owners {
		all = append(all, <-errs)
	}
	p.release()
	_ = os.Chmod(p.runDir, 0o700) // listable again, so it can be removed
	all = append(all, os.RemoveAll(p.runDir))
	return errors.Join(all...)
}

// PersistentComponent is shellexec.tools-persistent: one persistent tool (its
// config's backend) over the terminal service. An owner's shell is closed when
// its agent is disposed, and every shell when the component unloads.
var PersistentComponent = cordis.Define(PersistentName, func(ctx *cordis.Context, cfg PersistentConfig) error {
	terms, err := terminal.Key.Get(ctx)
	if err != nil {
		return err
	}
	resolver, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	sb, err := sandbox.ServiceKey.Get(ctx)
	if err != nil {
		return err
	}
	wd, err := workdir.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = MountPersistent(ctx, svc, PersistentDeps{Terminals: terms, Resolver: resolver, Sandbox: sb, Workdir: wd}, cfg)
	return err
}, cordis.WithInject(terminal.Key.Name(), sandbox.ResolverKey.Name(), sandbox.ServiceKey.Name(), workdir.Key.Name(), htools.Key.Name()))

// MountPersistent builds the tool, closes it when ctx's scope unloads, closes
// an owner's shell when its agent is disposed and registers the tool in svc.
func MountPersistent(ctx *cordis.Context, svc htools.Service, deps PersistentDeps, cfg PersistentConfig) (*Persistent, error) {
	p, err := NewPersistent(deps, cfg)
	if err != nil {
		return nil, err
	}
	if _, err := ctx.Effect(PersistentName, func() (cordis.Disposer, error) {
		return func() error {
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return p.Close(cctx)
		}, nil
	}); err != nil {
		_ = p.Close(context.Background())
		return nil, err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		return p.Forget(context.Background(), terminal.Owner(n.Ref.String()))
	}); err != nil {
		return nil, err
	}
	d := p.Declaration()
	if err := d.Err(); err != nil {
		return nil, err
	}
	if _, err := svc.RegisterSet(ctx, []*htools.Declaration{d}); err != nil {
		return nil, err
	}
	return p, nil
}

// PersistentItem is the shellexec.tools-persistent catalogue item.
func PersistentItem() catalog.Item {
	return catalog.Item{Name: PersistentName, Component: PersistentComponent, Config: reflect.TypeFor[PersistentConfig]()}
}
