package tools

import (
	"context"

	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// StreamOf and Budget expose stream and budget to the external tests.
var (
	StreamOf = stream
	Budget   = budget
)

// RunBash runs the bash tool's call body on deps outside the pipeline, so a
// test can hand it a call the pipeline never would (no session).
func RunBash(ctx context.Context, deps Deps, in In, run htools.Run) (Result, error) {
	return (&shell{name: BashName, dialect: shellexec.Bash, deps: deps}).run(ctx, in, run)
}

// RunWithEnv runs a persistent call as if the pipeline issued env as its
// script environment.
func (p *Persistent) RunWithEnv(ctx context.Context, in PersistentIn, run htools.Run, env []string) (PersistentResult, error) {
	return p.run(ctx, in, run, env)
}

// RunDir is the directory the command files are written to.
func (p *Persistent) RunDir() string { return p.runDir }

// FailCloses makes closing an owner's shell fail with err until restore.
func (p *Persistent) FailCloses(err error) (restore func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	prev := p.closeTerminal
	p.closeTerminal = func(context.Context, terminal.Owner, string) error { return err }
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.closeTerminal = prev
	}
}

// OnEnqueue calls f each time a call takes its place in its owner's queue.
func (p *Persistent) OnEnqueue(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enqueued = f
}
