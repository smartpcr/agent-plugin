package terminal_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// fenceRig is terminal.service beside the real sandbox resolver.
type fenceRig struct {
	root *cordis.Context
	svc  *terminal.Service
	r    *policy.Resolver
	mode func(session.ID) sandbox.Mode
}

const a, b = session.ID("s-fence-a"), session.ID("s-fence-b")

// newFenceRig is terminal.service beside the real resolver, sessions a and b live.
func newFenceRig(t *testing.T) fenceRig {
	t.Helper()
	ctx := context.Background()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	f, err := root.Use(terminal.Component, terminal.Config{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	// The body runs on the fiber's own goroutine, possibly before Inject returns
	// (cordis doc, Concurrency), so it keeps its own err; svc is read only after
	// g.Wait has settled the fiber.
	var svc *terminal.Service
	g, err := root.Inject([]string{terminal.Key.Name()}, func(c *cordis.Context) error {
		var err error
		svc, err = terminal.Key.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Register("fake", &fakeBackend{prompt: "$ "}); err != nil {
		t.Fatal(err)
	}

	sessions := session.NewService(root, memstore.New(), session.Config{})
	for _, id := range []session.ID{a, b} {
		h, err := sessions.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: string(id)}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close(context.Background()) })
	}
	var resolverOwner *cordis.Context
	h, err := root.Apply("world.sandbox.policy", func(c *cordis.Context) error { resolverOwner = c; return nil })
	if err == nil {
		err = h.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	r, err := policy.New(policy.Config{}, policy.Deps{Owner: resolverOwner, Sessions: sessions})
	if err != nil {
		t.Fatal(err)
	}
	mode := func(s session.ID) sandbox.Mode {
		t.Helper()
		p, err := r.Resolve(ctx, sandbox.Request{Session: s})
		if err != nil {
			t.Fatal(err)
		}
		return p.Mode()
	}

	return fenceRig{root: root, svc: svc, r: r, mode: mode}
}

// Scenario: The mode-change fence (DH-D-EXEC-7, execution.md sec. 6.2).
// Given terminal.service loaded beside the real sandbox resolver and a terminal
// open under session A, When A's mode is set, Then the resolver's ModeChanging
// dispatch is refused with terminal/mode-fenced and A keeps its mode, while
// session B (no terminal) changes freely; once A's terminal is closed, A's
// change goes through.
//
//dsh:test DH-T-EXEC-12
func TestModeChangeIsFencedWhileATerminalIsOpen(t *testing.T) {
	ctx := context.Background()
	g := newFenceRig(t)
	svc, r, mode := g.svc, g.r, g.mode
	info, err := svc.Open(ctx, "fake", terminal.StartRequest{Owner: "agent-1", Session: a, Size: size})
	if err != nil {
		t.Fatal(err)
	}
	if info.Session != a {
		t.Fatalf("Info.Session = %q, want %q", info.Session, a)
	}
	if err := r.SetMode(ctx, a, sandbox.DangerFullAccess); !herr.Has(err, terminal.ReasonModeFenced) {
		t.Fatalf("SetMode with a terminal open = %v, want %s", err, terminal.ReasonModeFenced)
	}
	if got := mode(a); got == sandbox.DangerFullAccess {
		t.Fatalf("a refused change applied: mode %s", got)
	}
	if err := r.SetMode(ctx, b, sandbox.DangerFullAccess); err != nil {
		t.Fatalf("SetMode of a session without terminals: %v", err)
	}

	if err := svc.Close(ctx, "agent-1", info.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.SetMode(ctx, a, sandbox.DangerFullAccess); err != nil {
		t.Fatalf("SetMode after the terminal closed: %v", err)
	}
	if got := mode(a); got != sandbox.DangerFullAccess {
		t.Fatalf("mode after the change = %s", got)
	}
}

// Scenario: The fence is ordered with the launch. Given a mode change of A in
// flight (dispatched, not yet committed) for longer than any settle window,
// When a launch is admitted for A in that window, Then Admit waits for the
// change itself, not a timer, and gets the policy in force once it commits;
// Given a change in flight that another listener then refuses, Then the launch
// gets the unchanged policy and A keeps its mode; and while an admitted launch
// is held, a mode change of A is refused.
//
//dsh:test DH-T-EXEC-12
func TestAdmitOrdersTheLaunchWithAModeChange(t *testing.T) {
	ctx := context.Background()
	g := newFenceRig(t)
	type admitted struct {
		pol sandbox.Policy
		err error
	}
	var (
		mu     sync.Mutex
		refuse error
		got    chan admitted
	)
	barrier := &barrierResolver{Resolver: g.r, entered: make(chan struct{}, 1)}
	exited := make(chan struct{}, 2)
	var admits atomic.Int32
	t.Cleanup(func() {
		for range admits.Load() {
			joinWithin(t, exited)
		}
	})
	if _, err := sandbox.ModeChanging.On(g.root, func(_ *cordis.Context, c sandbox.ModeChange) error {
		mu.Lock()
		ch, err := got, refuse
		got = nil
		mu.Unlock()
		if c.Session != a || ch == nil {
			return nil
		}
		admits.Add(1)
		go func() {
			defer func() { exited <- struct{}{} }()
			pol, release, err := g.svc.Admit(ctx, a, barrier)
			if err == nil {
				release()
			}
			ch <- admitted{pol, err}
		}()
		// The change stays in flight until the launch waits at its barrier.
		select {
		case <-barrier.entered:
		case res := <-ch:
			ch <- res
			t.Error("Admit returned while the mode change was still in flight")
		case <-time.After(10 * time.Second):
			t.Error("Admit never waited for the mode change in flight")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	inFlight := func(err error) chan admitted {
		mu.Lock()
		defer mu.Unlock()
		got, refuse = make(chan admitted, 1), err
		return got
	}

	// Committed: Admit gets the new policy, whatever the change took.
	ch := inFlight(nil)
	if err := g.r.SetMode(ctx, a, sandbox.DangerFullAccess); err != nil {
		t.Fatal(err)
	}
	if res := <-ch; res.err != nil || res.pol.Mode() != sandbox.DangerFullAccess {
		t.Fatalf("Admit during a committed change = %v, %v; want %s", res.pol.Mode(), res.err, sandbox.DangerFullAccess)
	}

	// Aborted: a later listener refuses the change the fence let through.
	ch = inFlight(errors.New("refused by another listener"))
	if err := g.r.SetMode(ctx, a, sandbox.WorkspaceWrite); err == nil {
		t.Fatal("the refused change went through")
	}
	if res := <-ch; res.err != nil || res.pol.Mode() != sandbox.DangerFullAccess {
		t.Fatalf("Admit during an aborted change = %v, %v; want the unchanged %s", res.pol.Mode(), res.err, sandbox.DangerFullAccess)
	}
	if m := g.mode(a); m != sandbox.DangerFullAccess {
		t.Fatalf("the barrier changed the mode to %s", m)
	}

	_, release, err := g.svc.Admit(ctx, a, g.r)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.SetMode(ctx, a, sandbox.ReadOnly); !herr.Has(err, terminal.ReasonModeFenced) {
		t.Fatalf("SetMode while a launch is admitted = %v, want %s", err, terminal.ReasonModeFenced)
	}
	release()
	if err := g.r.SetMode(ctx, a, sandbox.ReadOnly); err != nil {
		t.Fatalf("SetMode after the launch released: %v", err)
	}
}

// barrierResolver tells when Admit waits at its barrier: the SetMode it orders
// itself behind a change in flight with.
type barrierResolver struct {
	sandbox.Resolver
	entered chan struct{}
}

func (r *barrierResolver) SetMode(ctx context.Context, s session.ID, m sandbox.Mode) error {
	r.entered <- struct{}{}
	return r.Resolver.SetMode(ctx, s, m)
}
