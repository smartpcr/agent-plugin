package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// sessionExitWait bounds the wait for the process's exit once its session ended.
const sessionExitWait = 500 * time.Millisecond

// instance is one started process and its session.
type instance struct {
	proc   *subprocess.Process
	sess   *proto.Session
	stderr *subprocess.Collector
	cancel context.CancelFunc
	in     *os.File // the host's end of the child's standard input
	out    *os.File // the host's end of the child's standard output
	// creds are this start's credentials, released once the tree is gone.
	creds Credentials
}

// credentialError is a start refused because its mapped credentials could
// not be acquired.
type credentialError struct{ err error }

func (e credentialError) Error() string { return e.err.Error() }
func (e credentialError) Unwrap() error { return e.err }

// verifyError is a start refused because the approved copy moved.
type verifyError struct{ err error }

func (e verifyError) Error() string { return e.err.Error() }
func (e verifyError) Unwrap() error { return e.err }

// unconfirmedError is a failed start whose cleanup could not confirm the tree
// gone: the supervisor holds inst as the orphan.
type unconfirmedError struct {
	err, stop error
	inst      *instance
}

func (e *unconfirmedError) Error() string { return e.err.Error() }
func (e *unconfirmedError) Unwrap() error { return e.err }

// permanent is the failed status of a start no automatic restart can fix: an
// approved copy that moved, or a handshake the plugin answered with a version
// or identity the host refuses (extensions.md §6.4: only a timeout is retried).
func permanent(err error) (plugin.Status, bool) {
	if ve := (verifyError{}); errors.As(err, &ve) {
		return plugin.Status{State: plugin.StateFailed, Stage: plugin.StageVerify, Reason: plugin.ReasonDigestMismatch, Message: err.Error()}, true
	}
	if ce := (credentialError{}); errors.As(err, &ce) {
		return plugin.Status{State: plugin.StateWaitingCredentials, Reason: plugin.ReasonUnavailable, Message: err.Error()}, true
	}
	var pe *plugin.Error
	if errors.As(err, &pe) && (pe.Code == plugin.ReasonVersionUnsupported || pe.Code == plugin.ReasonIdentityMismatch) {
		return plugin.Status{State: plugin.StateFailed, Stage: plugin.StageHandshake, Reason: pe.Code, Message: err.Error()}, true
	}
	return plugin.Status{}, false
}

// run is the supervision loop: start, watch, stop, then restart within the
// budget, fail when it is spent, and wait for an operator restart. A stop that
// cannot be confirmed holds the instance and starts nothing until a Restart
// confirms it.
func (p *Plugin) run(ctx context.Context) {
	defer close(p.done)
	attempt := 0
	for {
		p.set(func(d *plugin.Descriptor) { d.Status = plugin.Status{State: plugin.StateStarting} })
		inst, err := p.start(ctx)
		// fresh is a stop the plugin did not cause (an operator restart, a
		// revoked credential): graceful, and it spends no restart budget.
		fresh := false
		var why string
		if err != nil {
			if ue := (*unconfirmedError)(nil); errors.As(err, &ue) {
				p.hold(ue.inst, ue.stop)
				if !p.awaitRelease(ctx) {
					return
				}
				attempt = 0
				continue
			}
			if ctx.Err() != nil {
				p.closed()
				return
			}
			why = err.Error()
			p.s.Log.Warn("plugin start failed", "plugin", string(p.s.Manifest.Name), "err", err)
			if st, ok := permanent(err); ok {
				p.set(func(d *plugin.Descriptor) { d.Status = st })
				if !p.waitRestart(ctx) {
					p.closed()
					return
				}
				attempt = 0
				continue
			}
		} else {
			p.running(inst)
			wctx, wcancel := context.WithCancel(ctx)
			hung := p.watchPings(wctx, inst.sess)
			select {
			case <-inst.proc.Exited():
				why = p.exitText(inst)
			case <-inst.sess.Done():
				// A crash usually closes the output before the exit is reaped.
				select {
				case <-inst.proc.Exited():
					why = p.exitText(inst)
				case <-time.After(sessionExitWait):
					why = "the protocol session ended"
				}
			case <-hung:
				why = fmt.Sprintf("hung: %d pings in a row unanswered within %s", PingMisses, p.s.PingTimeout)
			case <-p.restart:
				fresh, why = true, "restarted by the operator"
			case <-inst.creds.Revoked:
				fresh, why = true, "a credential was rotated or unset; restarting on a new acquisition"
			case <-ctx.Done():
			}
			wcancel()
			if ctx.Err() != nil {
				if err := p.stop(inst, true); err != nil {
					p.hold(inst, err)
					return
				}
				p.closed()
				return
			}
			p.quiet(func(d *plugin.Descriptor) { d.LastExit = why })
			if err := p.stop(inst, fresh); err != nil {
				p.hold(inst, err)
				if !p.awaitRelease(ctx) {
					return
				}
				attempt = 0
				continue
			}
		}
		if fresh {
			attempt = 0
			p.quiet(func(d *plugin.Descriptor) { d.Restarts = 0 })
			continue
		}
		if attempt >= p.s.Budget.MaxRestarts {
			// extensions.md §6.3: an exhausted budget sets closed (its tools
			// withdrawn as a set); only an operator Restart starts it again.
			stage := plugin.StageRestart
			if p.s.Budget.MaxRestarts == 0 && err != nil {
				stage = plugin.StageStart
			}
			p.set(func(d *plugin.Descriptor) {
				d.Status = plugin.Status{State: plugin.StateClosed, Stage: stage, Reason: plugin.ReasonUnavailable, Message: why}
				d.Tools, d.Skills = nil, nil
			})
			if !p.waitRestart(ctx) {
				p.closed()
				return
			}
			attempt = 0
			continue
		}
		attempt++
		delay := p.s.Budget.delay(attempt)
		p.set(func(d *plugin.Descriptor) {
			d.Status = plugin.Status{State: plugin.StateRestarting, Attempt: attempt, Next: delay, Message: why}
			d.Restarts = attempt
		})
		t := time.NewTimer(delay)
		select {
		case <-t.C:
		case <-p.restart:
			t.Stop()
			attempt = 0
			p.quiet(func(d *plugin.Descriptor) { d.Restarts = 0 })
		case <-ctx.Done():
			t.Stop()
			p.closed()
			return
		}
	}
}

// watchPings pings sess every PingInterval until ctx or the session ends; the
// returned channel closes after PingMisses unanswered pings in a row.
func (p *Plugin) watchPings(ctx context.Context, sess *proto.Session) <-chan struct{} {
	hung := make(chan struct{})
	go func() {
		t := time.NewTicker(p.s.PingInterval)
		defer t.Stop()
		misses := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-sess.Done():
				return
			case <-t.C:
			}
			pctx, cancel := context.WithTimeout(ctx, p.s.PingTimeout)
			err := sess.Call(pctx, plugin.MethodPing, proto.Empty{}, nil)
			cancel()
			if err == nil {
				misses = 0
				continue
			}
			if ctx.Err() != nil {
				return
			}
			if misses++; misses >= PingMisses {
				close(hung)
				return
			}
		}
	}()
	return hung
}

// hold keeps inst as the orphan whose stop is unconfirmed.
func (p *Plugin) hold(inst *instance, err error) {
	p.mu.Lock()
	p.orphan = inst
	p.mu.Unlock()
	p.unconfirmed(err)
}

// awaitRelease retries the orphan's stop on each operator Restart; true once
// the tree is confirmed gone, false when ctx ended first (Close retries then).
func (p *Plugin) awaitRelease(ctx context.Context) bool {
	for {
		select {
		case <-p.restart:
			if _, err := p.release(ctx); err == nil {
				p.quiet(func(d *plugin.Descriptor) { d.Restarts = 0 })
				return true
			}
		case <-ctx.Done():
			return false
		}
	}
}

// release retries the stop of the orphan, if one is held; held reports whether
// there was one. A stop that still fails republishes stopping-unconfirmed.
func (p *Plugin) release(ctx context.Context) (held bool, err error) {
	p.mu.Lock()
	inst := p.orphan
	p.mu.Unlock()
	if inst == nil {
		return false, nil
	}
	err = p.confirm(ctx, inst, 0)
	p.mu.Lock()
	if err == nil {
		p.orphan = nil
	}
	p.mu.Unlock()
	if err != nil {
		p.unconfirmed(err)
	}
	return true, err
}

// delay is the wait before restart attempt n (1-based).
func (b Budget) delay(n int) time.Duration {
	d := b.InitialDelay
	for i := 1; i < n && d < b.MaxDelay; i++ {
		d *= 2
	}
	if b.MaxDelay > 0 && d > b.MaxDelay {
		d = b.MaxDelay
	}
	return d
}

// waitRestart waits for an operator restart; false when ctx ended first.
func (p *Plugin) waitRestart(ctx context.Context) bool {
	select {
	case <-p.restart:
		p.quiet(func(d *plugin.Descriptor) { d.Restarts = 0 })
		return true
	case <-ctx.Done():
		return false
	}
}

// start verifies the approved copy, starts the process under its plan and runs
// the handshake. The process lives under its own context, ended by stop.
func (p *Plugin) start(ctx context.Context) (*instance, error) {
	if p.s.Entry.Digest != "" {
		if err := manifest.Verify(p.s.Code, p.s.Entry.Digest); err != nil {
			return nil, verifyError{err}
		}
	}
	plan := p.s.Launch
	if p.s.Prepare != nil {
		l, err := p.s.Prepare(ctx, p.argv)
		if err != nil {
			return nil, fmt.Errorf("sandbox: %w", err)
		}
		plan = l
	}
	env := p.env
	var creds Credentials
	if p.s.Acquire != nil {
		c, err := p.s.Acquire(ctx)
		if err != nil {
			return nil, credentialError{err}
		}
		creds = c
		env = subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: append(slices.Clip(p.entries), c.Env...), Secrets: p.s.Secrets})
	}
	// Until a process exists, a failure here frees the credentials itself.
	unheld := func() {
		if creds.Release != nil {
			creds.Release()
		}
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		unheld()
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		unheld()
		return nil, err
	}
	life, cancel := context.WithCancel(ctx)
	inst := &instance{stderr: subprocess.NewCollector(subprocess.CollectOptions{TailBytes: 4 << 10}), cancel: cancel, in: inW, out: outR, creds: creds}
	proc, err := subprocess.Start(life, subprocess.Spec{
		Argv: p.argv, Dir: p.s.Code, Env: env,
		Stdin: inR, Stdout: outW, Stderr: inst.stderr,
		Grace: p.s.CloseTimeout, Launch: plan,
	})
	closeAll(inR, outW)
	if err != nil {
		cancel()
		closeAll(inW, outR)
		unheld()
		return nil, fmt.Errorf("start: %w", err)
	}
	inst.proc = proc
	sess, err := proto.Start(ctx, outR, inW, proto.Config{
		Manifest: p.s.Manifest, Grants: p.s.Entry.Grants, StateDir: p.s.StateDir, Trust: p.s.Trust,
		StartupTimeout: p.s.StartupTimeout, HostVersion: p.s.HostVersion,
		Handlers: p.s.Handlers, OnNotify: p.s.OnNotify, Log: p.s.Log,
	})
	if err != nil {
		err = p.withStderr(inst, fmt.Errorf("handshake: %w", err))
		if serr := p.stop(inst, false); serr != nil {
			return nil, &unconfirmedError{err: errors.Join(err, serr), stop: serr, inst: inst}
		}
		return nil, err
	}
	inst.sess = sess
	return inst, nil
}

// stop ends inst: a graceful stop asks the plugin to shut down first; then the
// tree is stopped and confirmed gone. An error names what survived.
func (p *Plugin) stop(inst *instance, graceful bool) error {
	p.mu.Lock()
	if p.sess == inst.sess {
		p.sess = nil
	}
	p.mu.Unlock()
	if inst.sess != nil {
		if graceful {
			sctx, cancel := context.WithTimeout(context.Background(), p.s.CloseTimeout)
			_ = inst.sess.Shutdown(sctx)
			cancel()
		} else {
			inst.sess.Close()
		}
	}
	closeAll(inst.in)
	grace := time.Duration(0)
	if graceful {
		grace = p.s.CloseTimeout
	}
	return p.confirm(context.Background(), inst, grace)
}

// confirm stops inst's tree and, once it is confirmed gone, frees what the
// instance holds; on an error the instance stays as it is, for a retry.
func (p *Plugin) confirm(ctx context.Context, inst *instance, grace time.Duration) error {
	sctx, cancel := context.WithTimeout(ctx, 4*p.s.CloseTimeout)
	defer cancel()
	if err := p.stopTree(sctx, inst.proc, grace); err != nil {
		return err
	}
	_ = inst.proc.Wait()
	inst.cancel()
	closeAll(inst.out)
	if inst.creds.Release != nil {
		inst.creds.Release()
	}
	return nil
}

func (p *Plugin) running(inst *instance) {
	p.mu.Lock()
	p.sess = inst.sess
	p.mu.Unlock()
	tools := make([]string, 0, len(inst.sess.Tools()))
	for _, t := range inst.sess.Tools() {
		tools = append(tools, t.Name)
	}
	skills := make([]string, 0, len(inst.sess.Skills()))
	for _, s := range inst.sess.Skills() {
		skills = append(skills, s.Name)
	}
	p.set(func(d *plugin.Descriptor) {
		d.Status = plugin.Status{State: plugin.StateRunning}
		d.Confinement = string(inst.proc.Confinement().State)
		d.Pid = inst.proc.Pid()
		d.Tools, d.Skills = tools, skills
	})
}

func (p *Plugin) closed() {
	p.set(func(d *plugin.Descriptor) {
		d.Status = plugin.Status{State: plugin.StateClosed}
	})
}

func (p *Plugin) unconfirmed(err error) {
	p.set(func(d *plugin.Descriptor) {
		d.Status = plugin.Status{State: plugin.StateStoppingUnconfirmed, Message: err.Error()}
	})
}

// set changes the descriptor and reports it. Only the loop calls set (and Close,
// once the loop has ended), so the reports reach OnChange in order.
func (p *Plugin) set(change func(*plugin.Descriptor)) {
	p.mu.Lock()
	change(&p.d)
	p.masked()
	if p.d.Status.State != plugin.StateRunning {
		p.d.Confinement, p.d.Pid = "", 0
	}
	d := p.d.Clone()
	p.mu.Unlock()
	if p.s.OnChange != nil {
		p.s.OnChange(d)
	}
}

// quiet changes the descriptor without a report: the next status carries it.
func (p *Plugin) quiet(change func(*plugin.Descriptor)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(&p.d)
	p.masked()
}

// masked redacts secret values from the descriptor's diagnostics; p.mu held.
func (p *Plugin) masked() {
	p.d.Status.Message = p.s.Mask(p.d.Status.Message)
	p.d.LastExit = p.s.Mask(p.d.LastExit)
}

func (p *Plugin) exitText(inst *instance) string {
	// Wait would release the tree owner before stop runs, so only the code is read.
	msg := fmt.Sprintf("the process exited with code %d", inst.proc.ExitCode())
	return p.withStderr(inst, errors.New(msg)).Error()
}

// withStderr adds the tail of the child's standard error to err, its secret
// values masked: the text reaches logs and descriptors.
func (p *Plugin) withStderr(inst *instance, err error) error {
	if b, _ := inst.stderr.Since(0); len(b) > 0 {
		return fmt.Errorf("%w; stderr: %s", err, p.s.Mask(strings.TrimSpace(string(b))))
	}
	return err
}

func closeAll(files ...*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}
