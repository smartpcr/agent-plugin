package host

import (
	"context"
	"errors"
	"fmt"
	"os"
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
}

// verifyError is a start refused because the approved copy moved.
type verifyError struct{ err error }

func (e verifyError) Error() string { return e.err.Error() }
func (e verifyError) Unwrap() error { return e.err }

// run is the supervision loop: start, watch, stop, then restart within the
// budget, fail when it is spent, and wait for an operator restart.
func (p *Plugin) run(ctx context.Context) {
	defer close(p.done)
	attempt := 0
	for {
		p.set(func(d *plugin.Descriptor) { d.Status = plugin.Status{State: plugin.StateStarting} })
		inst, err := p.start(ctx)
		operator := false
		var why string
		if err != nil {
			if ctx.Err() != nil {
				p.closed(nil)
				return
			}
			why = err.Error()
			p.s.Log.Warn("plugin start failed", "plugin", string(p.s.Manifest.Name), "err", err)
			if ve := (verifyError{}); errors.As(err, &ve) {
				p.set(func(d *plugin.Descriptor) {
					d.Status = plugin.Status{State: plugin.StateFailed, Stage: plugin.StageVerify, Reason: plugin.ReasonDigestMismatch, Message: why}
				})
				if !p.waitRestart(ctx) {
					p.closed(nil)
					return
				}
				attempt = 0
				continue
			}
		} else {
			p.running(inst)
			select {
			case <-inst.proc.Exited():
				why = exitText(inst)
			case <-inst.sess.Done():
				// A crash usually closes the output before the exit is reaped.
				select {
				case <-inst.proc.Exited():
					why = exitText(inst)
				case <-time.After(sessionExitWait):
					why = "the protocol session ended"
				}
			case <-p.restart:
				operator, why = true, "restarted by the operator"
			case <-ctx.Done():
				p.closed(p.stop(inst, true))
				return
			}
			if err := p.stop(inst, operator); err != nil {
				p.unconfirmed(err)
				return
			}
			p.quiet(func(d *plugin.Descriptor) { d.LastExit = why })
		}
		if operator {
			attempt = 0
			p.quiet(func(d *plugin.Descriptor) { d.Restarts = 0 })
			continue
		}
		if attempt >= p.s.Budget.MaxRestarts {
			stage := plugin.StageRestart
			if p.s.Budget.MaxRestarts == 0 && err != nil {
				stage = plugin.StageStart
			}
			p.set(func(d *plugin.Descriptor) {
				d.Status = plugin.Status{State: plugin.StateFailed, Stage: stage, Reason: plugin.ReasonUnavailable, Message: why}
			})
			if !p.waitRestart(ctx) {
				p.closed(nil)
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
			p.closed(nil)
			return
		}
	}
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
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		return nil, err
	}
	life, cancel := context.WithCancel(ctx)
	inst := &instance{stderr: subprocess.NewCollector(subprocess.CollectOptions{TailBytes: 4 << 10}), cancel: cancel, in: inW, out: outR}
	proc, err := subprocess.Start(life, subprocess.Spec{
		Argv: p.argv, Dir: p.s.Code, Env: p.env,
		Stdin: inR, Stdout: outW, Stderr: inst.stderr,
		Grace: p.s.CloseTimeout, Launch: plan,
	})
	closeAll(inR, outW)
	if err != nil {
		cancel()
		closeAll(inW, outR)
		return nil, fmt.Errorf("start: %w", err)
	}
	inst.proc = proc
	sess, err := proto.Start(ctx, outR, inW, proto.Config{
		Manifest: p.s.Manifest, Grants: p.s.Entry.Grants, StateDir: p.s.StateDir, Trust: p.s.Trust,
		StartupTimeout: p.s.StartupTimeout, HostVersion: p.s.HostVersion,
		Handlers: p.s.Handlers, OnNotify: p.s.OnNotify, Log: p.s.Log,
	})
	if err != nil {
		err = withStderr(inst, fmt.Errorf("handshake: %w", err))
		if serr := p.stop(inst, false); serr != nil {
			return nil, errors.Join(err, serr)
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
	sctx, cancel := context.WithTimeout(context.Background(), 4*p.s.CloseTimeout)
	defer cancel()
	err := inst.proc.StopTree(sctx, grace)
	if err == nil {
		_ = inst.proc.Wait()
	}
	inst.cancel()
	closeAll(inst.out)
	return err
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

func (p *Plugin) closed(err error) {
	if err != nil {
		p.unconfirmed(err)
		return
	}
	p.set(func(d *plugin.Descriptor) {
		d.Status = plugin.Status{State: plugin.StateClosed}
	})
}

func (p *Plugin) unconfirmed(err error) {
	p.mu.Lock()
	p.stopErr = err
	p.mu.Unlock()
	p.set(func(d *plugin.Descriptor) {
		d.Status = plugin.Status{State: plugin.StateStoppingUnconfirmed, Message: err.Error()}
	})
}

// set changes the descriptor and reports it. Only the loop calls set, so the
// reports reach OnChange in order.
func (p *Plugin) set(change func(*plugin.Descriptor)) {
	p.mu.Lock()
	change(&p.d)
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
}

func exitText(inst *instance) string {
	// Wait would release the tree owner before stop runs, so only the code is read.
	msg := fmt.Sprintf("the process exited with code %d", inst.proc.ExitCode())
	return withStderr(inst, errors.New(msg)).Error()
}

// withStderr adds the tail of the child's standard error to err.
func withStderr(inst *instance, err error) error {
	if b, _ := inst.stderr.Since(0); len(b) > 0 {
		return fmt.Errorf("%w; stderr: %s", err, strings.TrimSpace(string(b)))
	}
	return err
}

func closeAll(files ...*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}
