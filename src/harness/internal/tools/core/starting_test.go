package core_test

import (
	"context"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

type resolved struct {
	v   tools.StepView
	err error
}

func resolveAsync(svc tools.Service, ctx context.Context) <-chan resolved {
	out := make(chan resolved, 1)
	go func() {
		v, err := svc.Resolve(ctx, tools.Target{Agent: me})
		out <- resolved{v, err}
	}()
	return out
}

// A step resolved while a plugin is starting sees the tools it files once its
// start ends, not a view fixed before they existed.
func TestResolveWaitsForAStartingPluginsTools(t *testing.T) {
	clk := clock.NewManual(epoch)
	e := newEnv(t)
	svc := e.pipeline(t, core.Config{Clock: clk, StartWait: time.Minute})
	done := svc.(tools.Starter).Starting()
	out := resolveAsync(svc, context.Background())
	block(t, clk, 1)
	e.register(t, e.root, addTool(&trace{}))
	done()
	r := recv(t, out, "the view")
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer r.v.Release()
	if _, ok := r.v.Lookup("add"); !ok {
		t.Fatal("the view lacks the tool the starting plugin filed")
	}
	done() // idempotent: a second done must not unbalance the count
	if _, err := svc.Resolve(context.Background(), tools.Target{Agent: me}); err != nil {
		t.Fatal(err)
	}
}

// A plugin that never finishes starting holds a step no longer than StartWait.
func TestResolveStopsWaitingForAStartAfterTheBound(t *testing.T) {
	clk := clock.NewManual(epoch)
	e := newEnv(t)
	svc := e.pipeline(t, core.Config{Clock: clk, StartWait: 30 * time.Second})
	defer svc.(tools.Starter).Starting()()
	out := resolveAsync(svc, context.Background())
	block(t, clk, 1)
	clk.Advance(30 * time.Second)
	if r := recv(t, out, "the view"); r.err != nil {
		t.Fatal(r.err)
	} else {
		r.v.Release()
	}
}

// A cancelled step stops waiting for a start at once.
func TestResolveWaitingForAStartEndsWithTheContext(t *testing.T) {
	e := newEnv(t)
	svc := e.pipeline(t, core.Config{StartWait: time.Hour})
	defer svc.(tools.Starter).Starting()()
	ctx, cancel := context.WithCancel(context.Background())
	out := resolveAsync(svc, ctx)
	cancel()
	if r := recv(t, out, "the view"); r.err == nil {
		r.v.Release()
		t.Fatal("Resolve answered a cancelled context with a view")
	}
}
