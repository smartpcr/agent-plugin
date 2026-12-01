package terminal_test

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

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
	root := cordis.New()
	t.Cleanup(root.Dispose)
	f, err := root.Use(terminal.Component, terminal.Config{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	var svc *terminal.Service
	g, err := root.Inject([]string{terminal.Key.Name()}, func(c *cordis.Context) error {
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
	const a, b = session.ID("s-fence-a"), session.ID("s-fence-b")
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
