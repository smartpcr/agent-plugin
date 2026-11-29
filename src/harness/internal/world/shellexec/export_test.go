package shellexec

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// FakeTree stands in for a started tree: it records the Spec it was started
// with, writes Stdout to the spec's stdout, exits with Code and reports Owner
// and Limits. No OS process is started.
type FakeTree struct {
	Code   int
	Stdout string
	Owner  subprocess.Owner
	Limits subprocess.LimitsReport

	mu      sync.Mutex
	specs   []subprocess.Spec
	stopped int
}

// Start is the fake's Starter (Options.Start).
func (f *FakeTree) Start(_ context.Context, s subprocess.Spec) (Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs = append(f.specs, s)
	return &fakeProcess{tree: f, spec: s}, nil
}

// Specs are the Specs the fake was started with, in order.
func (f *FakeTree) Specs() []subprocess.Spec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]subprocess.Spec(nil), f.specs...)
}

// Stopped is how many times a started tree was stopped.
func (f *FakeTree) Stopped() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped
}

type fakeProcess struct {
	tree *FakeTree
	spec subprocess.Spec
}

func (p *fakeProcess) Wait() error {
	if p.spec.Stdout != nil {
		_, _ = io.WriteString(p.spec.Stdout, p.tree.Stdout)
	}
	for _, w := range []subprocess.OutputMode{p.spec.Stdout, p.spec.Stderr} {
		if c, ok := w.(io.Closer); ok {
			_ = c.Close()
		}
	}
	return nil
}

func (p *fakeProcess) ExitCode() int { return p.tree.Code }

func (p *fakeProcess) Confinement() sandbox.Confinement {
	return sandbox.Confinement{State: sandbox.StateUnconfined, Backend: sandbox.BackendNone}
}

func (p *fakeProcess) StopTree(context.Context, time.Duration) error {
	p.tree.mu.Lock()
	defer p.tree.mu.Unlock()
	p.tree.stopped++
	return nil
}

func (p *fakeProcess) Owner() subprocess.Owner { return p.tree.Owner }

func (p *fakeProcess) Limits() subprocess.LimitsReport { return p.tree.Limits }
