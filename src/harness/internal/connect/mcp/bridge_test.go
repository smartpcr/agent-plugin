package mcp_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

type log struct {
	mu  sync.Mutex
	evs []event.Event
}

func (l *log) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := event.Seq(len(l.evs) + 1)
	rec, err := d.Stamp(seq, int64(seq))
	if err != nil {
		return event.Receipt{}, err
	}
	l.evs = append(l.evs, event.Of(rec))
	return event.Receipt{Seq: seq}, nil
}

func (l *log) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.evs)), nil
}

func (l *log) count(typ string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, ev := range l.evs {
		if ev.Type() == typ {
			n++
		}
	}
	return n
}

func newService(t *testing.T, cfg ...core.Config) (*cordis.Context, tools.Service) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	var tab scope.Table
	if err == nil {
		var g *cordis.Fiber
		g, err = root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
			tab, err = scope.TableKey.Get(c)
			return err
		})
		if err == nil {
			err = g.Wait()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	c := core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}}
	// MCP calls ask (the bridge's unknown-effects policy): by default an
	// approver allows every ask once.
	c.Approval = approval.New(approval.Config{Registry: &approver{}})
	if len(cfg) > 0 {
		c.Approval = cfg[0].Approval
	}
	return root, core.NewWith(root, tab, c)
}

var ag = agent.Ref{Session: session.ID("bridge"), Incarnation: 1}

// declared resolves a step view and returns its declared and undisclosed names.
func declared(t *testing.T, svc tools.Service) (full, deferred []string) {
	t.Helper()
	v, err := svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	for _, d := range tools.Declared(v) {
		full = append(full, d.Name())
	}
	for _, d := range tools.Undisclosed(v) {
		deferred = append(deferred, d.Name())
	}
	slices.Sort(full)
	slices.Sort(deferred)
	return full, deferred
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// DH-D-CONNECT-2: a connected server's tools are registered as
// mcp__<server>__<tool>; a model call takes the guarded pipeline, which logs
// one tool/result, and reaches the server once; a tool-list change replaces
// the set as a new generation without moving a resolved step; a removed entry
// withdraws its tools.
func TestBridgeRegistersFleetToolsThroughThePipeline(t *testing.T) {
	root, svc := newService(t)
	var ticks atomic.Int32
	srv := stubmcp.New(stubmcp.Options{})
	srv.AddTool(conn.Tool{Name: "tick", Description: "Counts.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, json.RawMessage) (conn.Result, error) {
			ticks.Add(1)
			return conn.Result{Blocks: []conn.Block{{Type: "text", Text: "ticked"}}}, nil
		})
	hs := httptest.NewServer(srv.HTTPHandler())
	t.Cleanup(hs.Close)

	f := fleet.New(fleet.Options{Version: "test"})
	ctx := context.Background()
	if err := f.Add(ctx, fleet.Entry{Name: "stub", HTTP: &conn.HTTP{URL: hs.URL, Client: hs.Client()}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, DeferAbove: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	// No Sync: New bridges the entries already in the fleet.
	eventually(t, "the bootstrap", func() bool {
		full, _ := declared(t, svc)
		return slices.Equal(full, []string{"mcp__stub__echo", "mcp__stub__tick"})
	})

	v1, err := svc.Resolve(ctx, tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	defer v1.Release()
	l := &log{}
	res, err := svc.ExecuteBatch(ctx, tools.Batch{View: v1, Log: l, Calls: []tools.CallRequest{
		{ID: "c1", Name: "mcp__stub__echo", Arguments: `{"text":"hi"}`},
		{ID: "c2", Name: "mcp__stub__tick", Arguments: `{}`},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Results[0]; r.IsError || !strings.Contains(r.Text, "hi") {
		t.Fatalf("echo %+v", r)
	}
	if r := res.Results[1]; r.IsError || !strings.Contains(r.Text, "ticked") {
		t.Fatalf("tick %+v", r)
	}
	if n := l.count("tool/result"); n != 2 {
		t.Fatalf("logged %d tool/result events for two calls", n)
	}
	if n := ticks.Load(); n != 1 {
		t.Fatalf("the server ran tick %d times", n)
	}

	srv.AddTool(conn.Tool{Name: "late", Description: "Added later.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, json.RawMessage) (conn.Result, error) { return conn.Result{}, nil })
	if err := f.Resync(ctx, "stub"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the late tool", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__late") })
	if _, ok := v1.Lookup("mcp__stub__late"); ok {
		t.Fatal("a generation replacement moved a resolved step")
	}

	if err := f.Remove(ctx, "stub"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the withdrawal", func() bool { full, _ := declared(t, svc); return len(full) == 0 })
}

// holdService holds the first RegisterSet of a set named under prefix until
// release is closed, so the bridge is busy while a test changes the fleet.
type holdService struct {
	tools.Service
	prefix           string
	entered, release chan struct{}
	once             sync.Once
}

func (h *holdService) RegisterSet(ctx *cordis.Context, ds []*tools.Declaration) (*cordis.EffectHandle, error) {
	if len(ds) > 0 && strings.HasPrefix(ds[0].Name(), h.prefix) {
		h.once.Do(func() { close(h.entered); <-h.release })
	}
	return h.Service.RegisterSet(ctx, ds)
}

func (h *holdService) ReplaceSet(ctx *cordis.Context, old, ds []*tools.Declaration) (*cordis.EffectHandle, error) {
	return h.Service.(tools.Replacer).ReplaceSet(ctx, old, ds)
}

// An entry removed and added again under its name, with other tools, while the
// bridge is busy is a new registration: the bridge sees only its connected
// status, and publishes the new declarations rather than keeping the old ones
// for a generation number the earlier registration also used.
func TestBridgeRepublishesAnEntryAddedAgainUnderItsName(t *testing.T) {
	root, inner := newService(t)
	svc := &holdService{Service: inner, prefix: "mcp__z__", entered: make(chan struct{}), release: make(chan struct{})}
	serve := func(o stubmcp.Options) *conn.HTTP {
		hs := httptest.NewServer(stubmcp.New(o).HTTPHandler())
		t.Cleanup(hs.Close)
		return &conn.HTTP{URL: hs.URL, Client: hs.Client()}
	}
	ctx := context.Background()
	f := fleet.New(fleet.Options{Version: "test"})
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	if err := f.Add(ctx, fleet.Entry{Name: "s", HTTP: serve(stubmcp.Options{})}); err != nil {
		t.Fatal(err)
	}
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, DeferAbove: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	eventually(t, "the first registration", func() bool { full, _ := declared(t, inner); return slices.Equal(full, []string{"mcp__s__echo"}) })

	if err := f.Add(ctx, fleet.Entry{Name: "z", HTTP: serve(stubmcp.Options{})}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-svc.entered:
	case <-time.After(10 * time.Second):
		close(svc.release)
		t.Fatal("the bridge never published z")
	}
	if err := f.Remove(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if err := f.Add(ctx, fleet.Entry{Name: "s", HTTP: serve(stubmcp.Options{Tools: 2})}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second registration's connection", func() bool { st, _ := f.Status("s"); return st.State == fleet.Connected })
	close(svc.release)

	want := []string{"mcp__s__echo", "mcp__s__tool_000", "mcp__s__tool_001", "mcp__z__echo"}
	eventually(t, "the second registration's tools", func() bool { full, _ := declared(t, inner); return slices.Equal(full, want) })
}

// A server listing more than DeferAbove tools is declared Deferred, for
// tool_search to disclose (DH-D-TOOLS-6).
func TestBridgeDefersLargeToolSets(t *testing.T) {
	root, svc := newService(t)
	f := fleet.New(fleet.Options{Version: "test"})
	ctx := context.Background()
	spec := stubmcp.HTTP(t, stubmcp.Options{Tools: 5})
	if err := f.Add(ctx, fleet.Entry{Name: "big", HTTP: spec.HTTP}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, DeferAbove: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	eventually(t, "the bootstrap", func() bool { _, d := declared(t, svc); return len(d) > 0 })
	full, deferred := declared(t, svc)
	if len(full) != 0 || len(deferred) != 6 || deferred[0] != "mcp__big__echo" {
		t.Fatalf("full %v deferred %v", full, deferred)
	}
}
