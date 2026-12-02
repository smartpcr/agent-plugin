package mcp_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// A replacement generation is all or nothing: a tool set the registry refuses
// (here a name collision) leaves the previous generation published, the failure
// readable through Err, and a later Sync retries the same generation. Every
// registry change, from the first publication on, shows the server's tools
// whole and assembles the instructions of exactly the generation in the view:
// no change observes tools without their instructions (DH-ADR-CONNECT-4).
func TestBridgeReplacementIsAtomic(t *testing.T) {
	root, svc, ps := promptEnv(t)
	if _, err := approval.Key.Provide(root, approval.New(approval.Config{Registry: &approver{}})); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var gaps []string
	changes := 0
	if _, err := tools.Changed.On(root, func(*cordis.Context, tools.ChangedArgs) error {
		mu.Lock()
		defer mu.Unlock()
		changes++
		if gap := consistent(svc, ps); gap != "" {
			gaps = append(gaps, gap)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	srv := stubmcp.New(stubmcp.Options{})
	f := fleet.New(fleet.Options{Version: "test"})
	ctx := context.Background()
	hs := httpServer(t, srv)
	if err := f.Add(ctx, fleet.Entry{Name: "stub", HTTP: hs}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, Prompt: ps, DeferAbove: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	eventually(t, "the bootstrap", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__echo") })

	squat, err := svc.Register(root, tools.Dynamic(tools.DynamicSpec{
		Name: "mcp__stub__late", Description: "Holds the name.", Origin: "test", Schema: json.RawMessage(`{"type":"object"}`),
		Run: func(context.Context, json.RawMessage, tools.Run) (json.RawMessage, error) {
			return json.RawMessage(`"x"`), nil
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	srv.AddTool(conn.Tool{Name: "late", Description: "Collides.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, json.RawMessage) (conn.Result, error) { return conn.Result{}, nil })
	if err := f.Resync(ctx, "stub"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the refusal", func() bool { return b.Err("stub") != nil })
	if full, _ := declared(t, svc); !slices.Equal(full, []string{"mcp__stub__echo", "mcp__stub__late"}) {
		t.Fatalf("after a refused replacement %v: the previous generation must stay", full)
	}
	if err := b.Sync("stub"); err == nil {
		t.Fatal("a retried Sync of the refused generation reported success")
	}

	squat.Dispose()
	if err := b.Sync("stub"); err != nil || b.Err("stub") != nil {
		t.Fatalf("retry after the collision cleared: %v / %v", err, b.Err("stub"))
	}
	l := &log{}
	if res := call(t, svc, l, "mcp__stub__late", `{}`); res.IsError {
		t.Fatalf("the replacement's late tool %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if changes < 4 {
		t.Fatalf("%d registry changes; the publication, the squat, its removal and the swap each notify", changes)
	}
	if len(gaps) > 0 {
		t.Fatalf("changes observed a torn generation: %v", gaps)
	}
}

// DH-ADR-CONNECT-4: a step view keeps its generation whole. A view resolved
// before two replacements still assembles its own tools' instructions, though
// two newer generations have been published since.
func TestHeldViewKeepsInstructionsAcrossReplacements(t *testing.T) {
	root, svc, ps := promptEnv(t)
	srv := stubmcp.New(stubmcp.Options{})
	f := fleet.New(fleet.Options{Version: "test"})
	ctx := context.Background()
	if err := f.Add(ctx, fleet.Entry{Name: "stub", HTTP: httpServer(t, srv)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, Prompt: ps, DeferAbove: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	eventually(t, "the bootstrap", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__echo") })
	held, err := svc.Resolve(ctx, tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	for _, tool := range []string{"b", "c"} {
		srv.AddTool(conn.Tool{Name: tool, Description: "Added.", InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(context.Context, json.RawMessage) (conn.Result, error) { return conn.Result{}, nil })
		if err := f.Resync(ctx, "stub"); err != nil {
			t.Fatal(err)
		}
		eventually(t, "generation "+tool, func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__"+tool) })
	}
	runtime.GC()
	runtime.GC()
	a, err := ps.Assemble(ctx, prompt.Input{View: held})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range a.Sections {
		if s.Name == mcp.SectionName("stub") && strings.Contains(s.Text, stubmcp.Instructions) {
			return
		}
	}
	t.Fatalf("the held view lost its instructions: %+v", a.Sections)
}

// consistent resolves a view and assembles the prompt over it: the stub's
// tools must be there, and with them its instructions.
func consistent(svc tools.Service, ps *prompt.Service) string {
	v, err := svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		return err.Error()
	}
	defer v.Release()
	if _, ok := v.Lookup("mcp__stub__echo"); !ok {
		return "echo withdrawn"
	}
	a, err := ps.Assemble(context.Background(), prompt.Input{View: v})
	if err != nil {
		return err.Error()
	}
	for _, s := range a.Sections {
		if s.Name == mcp.SectionName("stub") && strings.Contains(s.Text, stubmcp.Instructions) {
			return ""
		}
	}
	return "tools without their instructions"
}

// DH-ADR-CONNECT-3: while a crashed server waits for its restart, its last
// generation stays declared; the call in flight fails with the MCP code, not
// tools/failed; once the budget is spent the entry fails and its tools leave.
func TestBridgeKeepsGenerationWhileReconnecting(t *testing.T) {
	root, svc := newService(t)
	bin := stubmcp.Build(t)
	opts := stubmcp.Options{CrashFrom: 2, CountFile: filepath.Join(t.TempDir(), "calls")}
	f := fleet.New(fleet.Options{Version: "test"})
	ctx := context.Background()
	if err := f.Add(ctx, fleet.Entry{Name: "stub", Argv: append([]string{bin}, opts.Flags()...),
		Launch:  sandbox.Trusted("bridge test: the stub MCP server built by the test"),
		Restart: fleet.Budget{MaxRestarts: 1, InitialDelay: 2 * time.Second, MaxDelay: 2 * time.Second},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	has := func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__echo") }
	eventually(t, "the bootstrap", has)

	l := &log{}
	if res := call(t, svc, l, "mcp__stub__echo", `{"text":"one"}`); res.IsError {
		t.Fatalf("call 1 %+v", res)
	}
	res := call(t, svc, l, "mcp__stub__echo", `{"text":"two"}`)
	if !res.IsError || res.Code != tools.Code(conn.ServerRestarted) || !strings.Contains(res.Text, "unknown") {
		t.Fatalf("call 2 %+v, want %s", res, conn.ServerRestarted)
	}
	eventually(t, "the restart delay", func() bool { st, _ := f.Status("stub"); return st.State == fleet.Reconnecting })
	time.Sleep(200 * time.Millisecond) // the bridge has seen the reconnecting status
	if st, _ := f.Status("stub"); st.State != fleet.Reconnecting {
		t.Fatalf("status %+v: the 2s restart delay ended before the check", st)
	}
	if !has() {
		t.Fatal("the last generation was withdrawn while the server reconnects")
	}
	eventually(t, "the restart", func() bool { st, _ := f.Status("stub"); return st.State == fleet.Connected })

	if res := call(t, svc, l, "mcp__stub__echo", `{"text":"three"}`); !res.IsError || res.Code != tools.Code(conn.ConnectionClosed) {
		t.Fatalf("call 3 %+v, want %s", res, conn.ConnectionClosed)
	}
	eventually(t, "the withdrawal after the budget", func() bool { return !has() })
}

func httpServer(t *testing.T, srv *conn.Server) *conn.HTTP {
	t.Helper()
	hs := httptest.NewServer(srv.HTTPHandler())
	t.Cleanup(hs.Close)
	return &conn.HTTP{URL: hs.URL, Client: hs.Client()}
}
