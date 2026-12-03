package engine

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Processes is the production Supervisor (DH-D-PTC-2): one supervised process
// tree per run through world/subprocess, under the launch plan the sandbox
// seam prepares for the hosting session's policy. The tree owner (a job object,
// a control group or a process group) holds every process the script starts.
type Processes struct {
	// Sandbox prepares the launch plan; required.
	Sandbox sandbox.Service
	// Grace is world/subprocess's wait between its own rungs when the engine
	// interrupts the tree; it is raised to the launch's engine grace so the
	// ladder Interrupt starts never kills before the engine would.
	Grace time.Duration
	// Settle bounds the wait for the tree to leave after its forced stop.
	Settle time.Duration
	// Drain bounds the wait for the standard streams after the interpreter
	// exited, so a descendant holding them cannot keep the run open.
	Drain time.Duration
	// Limits are the tree's memory and process caps.
	Limits subprocess.Limits
}

// ErrInterrupted is the stop cause world/subprocess records for the engine's
// interrupt.
var ErrInterrupted = errors.New("the workflow engine stopped the run")

// Launch prepares the plan for l.Argv under l.Policy and starts it. The
// process is started under a context that never ends: the engine owns the
// stop, so neither the hosting call nor the start context ends it behind the
// engine's back.
func (s *Processes) Launch(ctx context.Context, l Launch) (Tree, error) {
	if s.Sandbox == nil {
		return nil, errors.New("workflow.engine: no sandbox seam to plan the script")
	}
	plan, err := s.Sandbox.Prepare(ctx, l.Policy, l.Argv)
	if err != nil {
		return nil, err
	}
	t := &procTree{mode: l.Policy, out: &boundedBuffer{max: l.MaxStdout}, errs: &lineWriter{emit: l.Narrate},
		gone: make(chan struct{}), settle: s.Settle}
	t.gctx, t.gcancel = context.WithCancel(context.Background())
	p, err := subprocess.Start(context.WithoutCancel(ctx), subprocess.Spec{
		Argv: l.Argv, Dir: l.Dir, Env: subprocess.Env(l.Env),
		Stdout: t.out, Stderr: t.errs,
		Stop:  subprocess.StopPlan{Grace: max(s.Grace, l.Grace), Settle: s.Settle},
		Drain: s.Drain, Launch: plan, Limits: s.Limits,
	})
	if err != nil {
		t.gcancel()
		return nil, err
	}
	t.p = p
	go func() {
		if p.TreeGone(t.gctx) == nil {
			close(t.gone)
		}
	}()
	return t, nil
}

type procTree struct {
	p       *subprocess.Process
	mode    sandbox.Policy
	out     *boundedBuffer
	errs    *lineWriter
	gone    chan struct{}
	gctx    context.Context
	gcancel context.CancelFunc
	settle  time.Duration
	once    sync.Once
}

func (t *procTree) Exited() <-chan struct{} { return t.p.Exited() }
func (t *procTree) ExitCode() int           { return t.p.ExitCode() }
func (t *procTree) Gone() <-chan struct{}   { return t.gone }

// Interrupt runs world/subprocess's ladder (close input, terminate, wait,
// kill) in the background; the engine's own grace and kill bound it.
func (t *procTree) Interrupt() error {
	go func() { _ = t.p.Stop(context.Background(), ErrInterrupted) }()
	return nil
}

func (t *procTree) Kill() error { return t.p.Kill() }

func (t *procTree) Survivors() []string {
	if rec := t.p.StopRecord(); rec.Survivors != nil {
		return []string{rec.Survivors.Error()}
	}
	select {
	case <-t.gone:
		return nil
	default:
		return []string{"the tree held by " + t.p.Owner().String() + " is not confirmed gone"}
	}
}

func (t *procTree) Stdout() ([]byte, int64, bool) { return t.out.result() }

func (t *procTree) Sandbox() workflow.Sandbox {
	c := t.p.Confinement()
	s := workflow.Sandbox{Backend: string(c.Backend), Enforcement: string(c.State)}
	if !t.mode.IsZero() {
		s.Mode = string(t.mode.Mode())
	}
	return s
}

// Close releases the tree owner through a last bounded stop (a no-op for a
// tree already gone), ends the gone watch and passes on a last narration line
// that had no newline.
func (t *procTree) Close() {
	t.once.Do(func() {
		settle := t.settle
		if settle <= 0 {
			settle = subprocess.DefaultSettle
		}
		ctx, cancel := context.WithTimeout(context.Background(), settle)
		_ = t.p.Stop(ctx, nil)
		cancel()
		t.gcancel()
		t.errs.flush()
	})
}

// boundedBuffer keeps the first max bytes written and counts them all.
type boundedBuffer struct {
	mu    sync.Mutex
	max   int
	buf   bytes.Buffer
	total int64
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total += int64(len(p))
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (b *boundedBuffer) result() ([]byte, int64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes()), b.total, b.total > int64(b.buf.Len())
}

// lineWriter passes standard error on one line at a time; a line longer than
// maxNarrationLine is passed on in pieces.
type lineWriter struct {
	mu      sync.Mutex
	emit    func(string)
	partial []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			break
		}
		w.send(w.partial[:i])
		w.partial = w.partial[i+1:]
	}
	for len(w.partial) >= maxNarrationLine {
		w.send(w.partial[:maxNarrationLine])
		w.partial = w.partial[maxNarrationLine:]
	}
	w.partial = bytes.Clone(w.partial)
	return len(p), nil
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.partial) > 0 {
		w.send(w.partial)
		w.partial = nil
	}
}

func (w *lineWriter) send(line []byte) {
	if w.emit != nil {
		w.emit(string(bytes.TrimSuffix(line, []byte{'\r'})))
	}
}
