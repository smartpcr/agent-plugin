package hooks

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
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

// Command is one hook command. Exactly one of Line and Argv is set.
type Command struct {
	// Line is a shell command line, run by bash as both hook products run it.
	Line string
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
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	name := "dsh-hook-" + rand.Text()
	spec, err := r.spec(ctx, c, name, stdin)
	if err != nil {
		return failed(ctx, err)
	}
	res, err := subprocess.Run(ctx, spec, subprocess.RunOptions{MaxOutput: o.MaxOutput})
	stderr := bytes.ReplaceAll(res.Stderr.Bytes, []byte(name), []byte("bash"))
	switch {
	case !res.Started, herr.Has(err, subprocess.ReasonDeadline), herr.Has(err, subprocess.ReasonCanceled), herr.Has(err, subprocess.ReasonOutputLimit):
		f := failed(ctx, err)
		f.Stderr = text(stderr)
		return f
	}
	if d := noAnswer(res.ExitCode, c.Line != "", bytes.Contains(res.Stderr.Bytes, []byte(name+": "))); d.Failure != "" {
		d.Stderr = text(stderr)
		if d.Stderr != "" {
			d.Detail += ": " + cut(d.Stderr, detailBytes)
		}
		return d
	}
	out := Decode(o.Point, res.ExitCode, res.Stdout.Bytes, stderr)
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
	case herr.Has(err, subprocess.ReasonOutputLimit):
		f = FailureOversize
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		f = FailureTimeout
	case herr.Has(err, subprocess.ReasonCanceled) || ctx.Err() != nil:
		f = FailureKilled
	}
	return Output{Failure: f, Detail: err.Error()}
}

// Exit codes bash gives for a command that gave none itself: 126 and 127 when it
// could not start, 128+n when signal n ended it. A script may also choose them,
// so they count only beside bash's own message. An exit code has 8 bits: above
// that, Git for Windows' bash gives a signal in the next byte.
const (
	shellNoExec   = 126
	shellNotFound = 127
	shellSignal   = 128
	shellMaxExit  = 255
)

// ntStatusError is the lowest Windows error status. A process a console event or
// a fault ended has one as its exit code; no program returns one by itself.
const ntStatusError = 0xC0000000

// noAnswer is the failure an exit code stands for, none when the code is the
// hook's own answer. For a command line, reported says bash itself wrote a
// message: it names every program it could not start or saw killed. Without that
// a hook file whose program is gone would exit 127 and silently stop protecting
// (DH-ADR-XHOOKS-2), and with the code alone a script's own exit 137 would deny.
func noAnswer(code int, shell, reported bool) Output {
	switch {
	case code < 0:
		return Output{Failure: FailureKilled, Detail: "a signal ended the process"}
	case code >= ntStatusError:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("the process ended with status %#x", code)}
	case shell && code > shellMaxExit:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("the shell ended with status %#x", code)}
	case !shell || !reported:
	case code == shellNoExec || code == shellNotFound:
		return Output{Failure: FailureStart, Detail: fmt.Sprintf("the shell could not start the command (exit code %d)", code)}
	case code > shellSignal:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("signal %d ended the command", code-shellSignal)}
	}
	return Output{}
}

// spec plans c's process. name is bash's $0 for a command line, which starts
// every message bash itself writes.
func (r *Runner) spec(ctx context.Context, c Command, name string, stdin []byte) (spec subprocess.Spec, err error) {
	if (c.Line == "") == (len(c.Argv) == 0) {
		return spec, errors.New("a hook command is either a command line or a program with arguments")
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
			return spec, err
		}
		argv = []string{sh.Path, "-c", c.Line, name}
	} else {
		p, err := subprocess.LookupProgram(c.Argv[0], env)
		if err != nil {
			return spec, err
		}
		argv = append([]string{p.Path}, c.Argv[1:]...)
		if p.Batch {
			batch = subprocess.AllowChecked
		}
	}
	launch, err := r.launch(ctx, c, argv)
	if err != nil {
		return spec, err
	}
	return subprocess.Spec{Argv: argv, Dir: c.Dir, Env: env, Stdin: subprocess.StdinData(stdin), Batch: batch, Launch: launch}, nil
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
			o, took := r.Run(ctx, h.Command, h.Stdin, RunOptions{Point: p, Timeout: h.Timeout, MaxOutput: h.MaxOutput})
			if seen != nil {
				seen.Settled(h, o, took)
			}
			out[i] = Answered{Hook: h.Name, OnFailure: h.OnFailure, Output: o}
		})
	}
	wg.Wait()
	return out
}
