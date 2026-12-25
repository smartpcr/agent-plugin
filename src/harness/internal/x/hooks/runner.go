package hooks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// The defaults of §6.2.
const (
	DefaultTimeout   = 600 * time.Second
	DefaultMaxOutput = 65_536
	DefaultParallel  = 4
)

// Command is one hook command. Exactly one of Line, PowerShell and Argv is set.
type Command struct {
	// Line is a shell command line, run by bash as both hook products run it.
	Line string
	// PowerShell is a command line run by pwsh, which is looked up on the child's
	// PATH.
	PowerShell string
	// Argv is a program and its arguments, started without a shell; a program
	// that is no absolute path is looked up on the child's PATH.
	Argv []string
	// Dir is the working directory and Env the variables added to the scrubbed
	// environment, which also lacks bash's start-up file variables.
	Dir string
	Env []string
	// Unconfined runs the command as the user (confine: none). Otherwise it runs
	// under Session's sandbox policy.
	Unconfined bool
	Session    session.ID
}

// RunOptions bound one run and name the point it answers for.
type RunOptions struct {
	Point Point
	// Timeout and MaxOutput take the defaults when they are not positive.
	Timeout   time.Duration
	MaxOutput int
	// Raw returns what the command wrote to standard output in Output.Context and
	// reads no hook answer in it; Point is not used (a webhook rule's command).
	Raw bool
}

// Confine plans argv under a session's sandbox policy.
type Confine func(ctx context.Context, id session.ID, argv []string) (sandbox.Launch, error)

// Runner runs hook commands, one process each. A nil Confine refuses every
// confined command: a hook never falls back to running unconfined.
type Runner struct {
	Confine Confine
	// Shell finds the bash program for a Line; nil is bash.Find.
	Shell func(shellexec.Host) (shellexec.Program, error)
	// Host is the environment the child's is built from; nil is os.Environ.
	Host func() []string

	// limit bounds one run; nil is context.WithTimeout. Tests end a hung hook
	// with it once the hook is known to be running.
	limit func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

// Run runs c with stdin and decodes its answer. It returns once the process and
// its descendants are gone. A command that gave no answer is Output.Failure.
func (r *Runner) Run(ctx context.Context, c Command, stdin []byte, o RunOptions) (Output, time.Duration) {
	start := time.Now()
	out := r.run(ctx, c, stdin, o)
	return out, time.Since(start)
}

func (r *Runner) run(ctx context.Context, c Command, stdin []byte, o RunOptions) Output {
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.MaxOutput <= 0 {
		o.MaxOutput = DefaultMaxOutput
	}
	// The bound also covers planning the sandbox, which happens before Run.
	limit := context.WithTimeout
	if r.limit != nil {
		limit = r.limit
	}
	ctx, cancel := limit(ctx, o.Timeout)
	defer cancel()
	// The first byte past the bound ends the hook, which may hang after it.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	name := shellName()
	spec, watched, err := r.spec(ctx, c, name, stdin)
	if err != nil {
		return failed(ctx, err)
	}
	// A program neither run by a shell nor watched by one has no reports to tell
	// from its own bytes.
	if c.Line == "" && c.PowerShell == "" && !watched {
		name = ""
	}
	stdout, errout := &capture{bound: o.MaxOutput, over: stop}, &capture{bound: o.MaxOutput, over: stop, name: name}
	spec.Stdout, spec.Stderr = stdout, errout
	res, err := subprocess.Run(ctx, spec, subprocess.RunOptions{})
	answer, tooLong := stdout.done()
	raw, tooLoud := errout.done()
	stderr, said := raw, shellReport{}
	if name != "" {
		stderr, said = readShell(name, raw)
	}
	switch {
	case tooLong || tooLoud:
		return Output{Failure: FailureOversize, Detail: fmt.Sprintf("the hook wrote more than %d bytes to one stream", o.MaxOutput), Stderr: text(stderr)}
	case !res.Started, herr.Has(err, subprocess.ReasonDeadline), herr.Has(err, subprocess.ReasonCanceled):
		f := failed(ctx, err)
		f.Stderr = text(stderr)
		return f
	}
	if d := noAnswer(res.ExitCode, c.Line != "", watched, said); d.Failure != "" {
		d.Stderr = text(stderr)
		if d.Stderr != "" {
			d.Detail += ": " + cut(d.Stderr, detailBytes)
		}
		return d
	}
	var out Output
	if o.Raw {
		out = Output{Exit: &res.ExitCode, Context: string(answer), Stderr: strings.TrimSpace(string(stderr))}
	} else {
		out = Decode(o.Point, res.ExitCode, answer, stderr)
	}
	if err != nil {
		// It answered, but a descendant could not be confirmed gone.
		out.Detail = strings.TrimPrefix(out.Detail+"; "+err.Error(), "; ")
	}
	return out
}

// detailBytes bounds the standard error quoted in a failure's detail.
const detailBytes = 500

// failed is the failure of a run that ended with err.
func failed(ctx context.Context, err error) Output {
	f := FailureStart
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		f = FailureTimeout
	case herr.Has(err, subprocess.ReasonCanceled) || ctx.Err() != nil:
		f = FailureKilled
	}
	return Output{Failure: f, Detail: err.Error()}
}

// spec plans c's process. name is bash's $0 for a command line and for shellWatch,
// which starts every message bash itself writes, and every report of a PowerShell
// line. watched says that shellWatch runs
// the hook: a sandbox may stand between it and this process, on a system that has
// signals.
func (r *Runner) spec(ctx context.Context, c Command, name string, stdin []byte) (spec subprocess.Spec, watched bool, err error) {
	forms := 0
	for _, set := range []bool{c.Line != "", c.PowerShell != "", len(c.Argv) > 0} {
		if set {
			forms++
		}
	}
	if forms != 1 {
		return spec, false, errors.New("a hook command is either a command line or a program with arguments")
	}
	host := os.Environ
	if r.Host != nil {
		host = r.Host
	}
	env := subprocess.BuildEnv(host(), subprocess.EnvOptions{Deny: bash.Unset, Entries: c.Env})
	var argv []string
	var batch subprocess.BatchPolicy
	if c.Line != "" {
		sh, err := r.shell(env)
		if err != nil {
			return spec, false, err
		}
		argv = append([]string{sh.Path}, shellArgs(c.Line, name)...)
	} else {
		if c.PowerShell != "" {
			c.Argv = powershellArgv(c.PowerShell, name)
		}
		p, err := subprocess.LookupProgram(c.Argv[0], env)
		if err != nil {
			return spec, false, err
		}
		argv = append([]string{p.Path}, c.Argv[1:]...)
		if p.Batch {
			batch = subprocess.AllowChecked
		}
	}
	var noBash error
	if !c.Unconfined && runtime.GOOS != "windows" {
		sh, err := r.shell(env)
		if watched, noBash = err == nil, err; watched {
			argv = append([]string{sh.Path, "-c", shellWatch, name}, argv...)
		}
	}
	launch, err := r.launch(ctx, c, argv)
	if err != nil {
		return spec, false, err
	}
	// A sandbox may turn a signal into an exit code (bubblewrap does), and the plan
	// does not say which one confines the hook: with nothing to tell the two apart,
	// it does not start. Under an unconfined session policy the stage becomes the
	// program itself, whose end this process sees.
	if st := launch.Stage(); noBash != nil && st != nil && launch.Policy().Mode() != sandbox.DangerFullAccess {
		err := fmt.Errorf("a confined hook needs bash to tell a signal from an exit code: %w", noBash)
		return spec, false, errors.Join(err, st.Release(context.WithoutCancel(ctx)))
	}
	return subprocess.Spec{Argv: argv, Dir: c.Dir, Env: env, Stdin: subprocess.StdinData(stdin), Batch: batch, Launch: launch}, watched, nil
}

func (r *Runner) launch(ctx context.Context, c Command, argv []string) (sandbox.Launch, error) {
	if c.Unconfined {
		return sandbox.Untrusted("hook source declared confine: none"), nil
	}
	if r.Confine == nil {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox seam is mounted, so a confined hook cannot start")
	}
	return r.Confine(ctx, c.Session, argv)
}

// shell is the bash for command lines.
func (r *Runner) shell(env subprocess.Env) (shellexec.Program, error) {
	h := shellexec.LocalHost(env)
	if r.Shell != nil {
		return r.Shell(h)
	}
	return bash.Find("", h)
}

// Hook is one hook of an event: its command, its input in its dialect's
// framing, and its bounds.
type Hook struct {
	Name string
	// Source, Dialect and Matcher say where the hook was configured, for its
	// record.
	Source, Dialect, Matcher string

	Command   Command
	Stdin     []byte
	Timeout   time.Duration
	MaxOutput int
	OnFailure OnFailure
	// Prepare, when set, gives the input in place of Stdin just before the start,
	// within Timeout; done runs once the hook has ended.
	Prepare func(context.Context) (stdin []byte, done func(), err error)
	// Broken says why the hook cannot run: it then fails as one that did not start.
	Broken string
}

// key identifies hooks that would do the same thing twice.
func (h Hook) key() string {
	h.Name, h.Source, h.Dialect, h.Matcher = "", "", "", ""
	return fmt.Sprintf("%#v", h)
}

// Observer is told of each run, for the session's record: Started before the
// process starts, Settled with its answer. The calls may overlap.
type Observer interface {
	Started(h Hook)
	Settled(h Hook, o Output, took time.Duration)
}

// Fire runs the hooks of one event, at most parallel at a time (0 is
// DefaultParallel), and returns their answers in the given order. Identical
// hooks run once, under the first one's name.
func (r *Runner) Fire(ctx context.Context, p Point, hooks []Hook, parallel int, seen Observer) []Answered {
	if parallel <= 0 {
		parallel = DefaultParallel
	}
	once := map[string]bool{}
	var run []Hook
	for _, h := range hooks {
		if k := h.key(); !once[k] {
			once[k] = true
			run = append(run, h)
		}
	}
	out := make([]Answered, len(run))
	slots := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, h := range run {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if seen != nil {
				seen.Started(h)
			}
			o, took := r.one(ctx, p, h)
			if seen != nil {
				seen.Settled(h, o, took)
			}
			out[i] = Answered{Hook: h.Name, OnFailure: h.OnFailure, Output: o}
		})
	}
	wg.Wait()
	return out
}

// one prepares and runs h.
func (r *Runner) one(ctx context.Context, p Point, h Hook) (Output, time.Duration) {
	if h.Broken != "" {
		return Output{Failure: FailureStart, Detail: h.Broken}, 0
	}
	start := time.Now()
	if h.Prepare != nil {
		if h.Timeout <= 0 {
			h.Timeout = DefaultTimeout
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, h.Timeout)
		defer cancel()
		stdin, done, err := h.Prepare(ctx)
		if err != nil {
			return failed(ctx, err), time.Since(start)
		}
		defer done()
		h.Stdin = stdin
	}
	o, _ := r.Run(ctx, h.Command, h.Stdin, RunOptions{Point: p, Timeout: h.Timeout, MaxOutput: h.MaxOutput})
	return o, time.Since(start)
}
