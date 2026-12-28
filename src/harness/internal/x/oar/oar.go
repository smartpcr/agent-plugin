// Package oar is the oar subagent provider (C219, DH-D-XHOOKS-7, DH-ADR-23,
// DH-ADR-OAR-1): it reaches the coding agents OAR supports by running the
// operator's Node with one embedded script, which imports the operator's own
// @botiverse/oar. dsh ships no OAR code. One delegation is one child process
// tree, owned through package external; it cannot be continued.
//
// The run is outside the host's sandbox: the native agent needs the network and
// the user's login files, so its own permission mode is the only restriction. It
// is reported as such (confined: by-product), an instance states that mode or
// does not load, and a creator the harness holds read-only gets no writing agent.
package oar

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

//go:embed bridge.mjs
var bridgeScript []byte

// Unconfined is the reason of every run's launch plan.
const Unconfined = "x.oar: the OAR bridge and its native agent run outside the sandbox, under the agent's own permission mode"

// Clock is the time a run's limit is measured on.
type Clock interface {
	After(d time.Duration) <-chan time.Time
}

type wallClock struct{}

func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Options are a Runner's configuration and the host seams it starts through.
type Options struct {
	Config Config
	// Registry holds every child's tree while it runs; nil for one of its own.
	Registry *subprocess.Registry
	// Secrets names the host's secret variables, which no child inherits.
	Secrets subprocess.SecretNames
	// Home is the harness home the bridge script is written under.
	Home string
	// Clock is the wall clock when nil.
	Clock Clock
}

// Runner is one OAR instance, a subagent.Runner.
type Runner struct {
	o      Options
	script string

	mu     sync.Mutex
	closed bool
	live   map[*run]struct{}
	// left are the trees that outlived their stop, by process id.
	left []int
}

var _ subagent.Runner = (*Runner)(nil)

var (
	errDeadline = errors.New("x.oar: the run passed its time limit")
	errUnloaded = errors.New("x.oar: the provider was unloaded")
)

// startChild starts the bridge child; tests replace it.
var startChild = external.Start

// New is the Runner of o. A missing Node or OAR is not its concern: each
// delegation then fails, naming it (DH-LIB-OAR-R10).
func New(o Options) (*Runner, error) {
	if err := o.Config.validate(); err != nil {
		return nil, err
	}
	if o.Clock == nil {
		o.Clock = wallClock{}
	}
	if o.Registry == nil {
		o.Registry = subprocess.NewRegistry()
	}
	r := &Runner{o: o, live: map[*run]struct{}{}}
	if o.Home != "" {
		// One file per host process: another dsh on this home may unload first.
		r.script = filepath.Join(home.New(o.Home).Cache(), "oar-bridge", fmt.Sprintf("%s-%d.mjs", o.Config.Name, os.Getpid()))
	}
	return r, nil
}

// Provider is the configured name.
func (r *Runner) Provider() string { return r.o.Config.Name }

// Capabilities: single-run, and it never asks a person.
func (r *Runner) Capabilities() subagent.Capabilities { return subagent.Capabilities{} }

// Start checks the task and the prerequisites, then starts the bridge child and
// returns once the native session has the task. A failure is returned after the
// child's tree is gone, or names the process of one that outlived its stop.
func (r *Runner) Start(ctx context.Context, req subagent.RunRequest) (subagent.Running, error) {
	c := r.o.Config
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("oar: invalid task: it is empty")
	}
	if err := r.admit(req); err != nil {
		return nil, err
	}
	env := c.environ(r.o.Secrets)
	node, pkg, err := c.locate(env)
	if err != nil {
		return nil, err
	}
	dir := req.Cwd
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return nil, fmt.Errorf("oar: the working directory: %w", err)
		}
	}

	rctx, cancel := context.WithCancelCause(ctx)
	out := &run{ctx: rctx, limit: c.MaxDuration, cancel: cancel, settled: make(chan struct{})}
	if err := r.track(out); err != nil {
		cancel(err)
		return nil, err
	}
	// Written only by a tracked run: Close waits for those before it removes the
	// script, and refuses any later one.
	if err := r.writeScript(); err != nil {
		slog.Warn("x.oar: the bridge script cannot be written", "path", r.script, "err", err)
		r.untrack(out)
		return nil, failure(stageBridge, "the bridge script cannot be written under the harness home")
	}
	due := r.o.Clock.After(c.MaxDuration)
	go func() {
		select {
		case <-due:
			cancel(errDeadline)
		case <-out.settled:
		}
	}()
	out.Run, err = startChild(rctx, external.Options{
		Spec: subprocess.Spec{Argv: []string{node, r.script, pkg}, Dir: dir, Env: env, Launch: sandbox.Untrusted(Unconfined)},
		// The lifecycle's own limit is a wall-clock backstop behind due.
		Config:   external.Config{MaxDuration: c.MaxDuration + time.Minute, StopGrace: c.StopGrace},
		Registry: r.o.Registry, AwaitReady: true,
	}, c.drive(req.Prompt, dir, pkg, rand.Text()))
	if err != nil {
		if errors.Is(context.Cause(rctx), errDeadline) {
			err = fmt.Errorf("%w: %w", failure(stageDeadline, "timeout"), err)
		}
		var left *external.CleanupError
		if errors.As(err, &left) {
			r.leave(left.Pid)
			err = fmt.Errorf("%w: %w", failure(stageCleanup, stillThere(left.Pid)), err)
		}
		r.untrack(out)
		return nil, err
	}
	go func() {
		<-out.Done()
		if out.Run.Result().Cleanup == subagent.CleanupFailed {
			r.leave(out.Pid())
		}
		r.untrack(out)
	}()
	return out, nil
}

// admit refuses a run whose limits this provider cannot keep.
func (r *Runner) admit(req subagent.RunRequest) error {
	c := r.o.Config
	switch {
	case req.WriteRoots != nil:
		return errors.New("oar: an isolated run needs the host's sandbox, and an OAR run is outside it")
	case req.Sandbox == sandbox.ReadOnly && postureOf(c.Runtime, c.LaunchArgs) != postureReadOnly:
		return errors.New("oar: the creating agent is read-only, and an OAR run is outside the sandbox: use an instance whose launchArgs make its native agent read-only")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.left) == 0 {
		return nil
	}
	live := r.o.Registry.Live()
	r.left = slices.DeleteFunc(r.left, func(pid int) bool {
		return !slices.ContainsFunc(live, func(p *subprocess.Process) bool { return p.Pid() == pid })
	})
	if len(r.left) > 0 {
		return failure(stageCleanup, fmt.Sprintf("an earlier run's process %d is still there", r.left[0]))
	}
	return nil
}

// leave records a tree that outlived its stop: admit refuses runs until it is gone.
func (r *Runner) leave(pid int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.left = append(r.left, pid)
}

func stillThere(pid int) string { return fmt.Sprintf("process %d is still there", pid) }

func (r *Runner) track(x *run) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return fmt.Errorf("%w: %w", subagent.ErrUnavailable, errUnloaded)
	}
	r.live[x] = struct{}{}
	return nil
}

func (r *Runner) untrack(x *run) {
	r.mu.Lock()
	delete(r.live, x)
	r.mu.Unlock()
	x.cancel(nil)
	close(x.settled)
}

// Close stops every run, waits for each tree and removes the bridge script.
func (r *Runner) Close() error {
	r.mu.Lock()
	r.closed = true
	var live []*run
	for x := range r.live {
		live = append(live, x)
	}
	r.mu.Unlock()
	for _, x := range live {
		x.cancel(errUnloaded)
	}
	for _, x := range live {
		<-x.settled
	}
	if r.script == "" {
		return nil
	}
	err := os.Remove(r.script)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	// The directory goes with the last script in it.
	_ = os.Remove(filepath.Dir(r.script))
	return err
}

// writeScript puts the embedded script in place unless it is there unchanged.
func (r *Runner) writeScript() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.script == "" {
		return errors.New("the harness home is unknown")
	}
	if err := home.EnsurePrivateDir(filepath.Dir(r.script)); err != nil {
		return err
	}
	if old, err := os.ReadFile(r.script); err == nil && bytes.Equal(old, bridgeScript) {
		return nil
	}
	if err := os.Remove(r.script); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := home.CreatePrivateFile(r.script)
	if err != nil {
		return err
	}
	_, err = f.Write(bridgeScript)
	return errors.Join(err, f.Close())
}

// environ is the child's whole environment, so OAR's own probes see what the
// native agent gets (DH-LIB-OAR-R3, -R8).
func (c Config) environ(secrets subprocess.SecretNames) subprocess.Env {
	var add, drop []string
	for name, v := range c.Env {
		if v == nil {
			drop = append(drop, name)
		} else {
			add = append(add, name+"="+*v)
		}
	}
	slices.Sort(add)
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Secrets: secrets, Entries: add})
	return slices.DeleteFunc(env, func(e string) bool {
		name, _, _ := strings.Cut(e, "=")
		return slices.ContainsFunc(drop, func(d string) bool {
			return d == name || runtime.GOOS == "windows" && strings.EqualFold(d, name)
		})
	})
}

// locate finds Node and the package directory; a failure names what is missing
// and where it was looked for.
func (c Config) locate(env subprocess.Env) (node, pkg string, err error) {
	name, where := c.Node, c.Node
	if name == "" {
		name, where = "node", "on PATH"
	}
	prog, err := subprocess.LookupProgram(name, env)
	if err == nil {
		var fi os.FileInfo
		if fi, err = os.Stat(prog.Path); err == nil && fi.IsDir() {
			err = errors.New("it is a directory")
		}
	}
	if err != nil {
		return "", "", failure(stageBridge, "Node.js was not found: "+where)
	}
	if prog.Batch {
		return "", "", failure(stageBridge, "Node.js at "+prog.Path+" is a batch shim: configure the path of node itself")
	}
	dirs := []string{c.Package}
	if c.Package == "" {
		// npm's global packages: beside node.exe on Windows, under lib elsewhere.
		// The workspace is never searched: a repository must not choose this code.
		at := filepath.Dir(prog.Path)
		dirs = []string{filepath.Join(at, "node_modules", "@botiverse", "oar"), filepath.Join(filepath.Dir(at), "lib", "node_modules", "@botiverse", "oar")}
	}
	for _, d := range dirs {
		if fi, err := os.Stat(filepath.Join(d, "package.json")); err == nil && fi.Mode().IsRegular() {
			return prog.Path, d, nil
		}
	}
	return "", "", failure(stageBridge, "the package @botiverse/oar was not found: "+strings.Join(dirs, ", "))
}

// run is one started run; its result names the deadline and a leftover tree.
type run struct {
	*external.Run
	ctx     context.Context
	limit   time.Duration
	cancel  context.CancelCauseFunc
	settled chan struct{}
}

func (x *run) Result() subagent.Result {
	res := x.Run.Result()
	if res.Stop == subagent.StopAborted && errors.Is(context.Cause(x.ctx), errDeadline) {
		res.Stop = subagent.StopError
		res.Diagnostic = diagnostic(stageDeadline, fmt.Sprintf("timeout after %s", x.limit))
	}
	if res.Cleanup == subagent.CleanupFailed {
		res.Diagnostic = strings.TrimPrefix(res.Diagnostic+"; ", "; ") + diagnostic(stageCleanup, stillThere(x.Pid()))
	}
	return res
}
