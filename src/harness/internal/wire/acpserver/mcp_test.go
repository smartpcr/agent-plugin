package acpserver_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// seam is a sandbox.Service that records the argv of each Prepare and, unless
// err is set, plans a trusted start of it.
type seam struct {
	err   error
	mu    sync.Mutex
	argvs [][]string
}

func (s *seam) Describe(context.Context) []sandbox.Status { return nil }
func (s *seam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *seam) Prepare(_ context.Context, _ sandbox.Policy, argv []string) (sandbox.Launch, error) {
	s.mu.Lock()
	s.argvs = append(s.argvs, argv)
	s.mu.Unlock()
	if s.err != nil {
		return sandbox.Launch{}, s.err
	}
	return sandbox.Trusted("acpserver test: the seam's plan of the stub MCP server"), nil
}

func (s *seam) prepared() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.argvs)
}

// silentEnv makes the test binary a silent MCP server: it reads its input and
// never answers, so the handshake stalls until the server is stopped.
const silentEnv = "ACPSERVER_TEST_SILENT_MCP"

// silentReadEnv names the file the silent server writes once it has read the
// first byte of its first request: from then on the handshake is under way.
const silentReadEnv = "ACPSERVER_TEST_SILENT_MCP_READ"

func TestMain(m *testing.M) {
	if os.Getenv(silentEnv) != "" {
		if err := serveSilently(os.Stdin, os.Getenv(silentReadEnv)); err != nil {
			fmt.Fprintln(os.Stderr, "silent MCP server:", err)
			os.Exit(1)
		}
		return
	}
	m.Run()
}

// serveSilently reads in to its end without answering, and writes the file
// marker after the first byte.
func serveSilently(in io.Reader, marker string) error {
	if _, err := io.ReadFull(in, make([]byte, 1)); err != nil {
		return err
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return err
	}
	_, err := io.Copy(io.Discard, in)
	return err
}

// mcpRig is a connection whose agents may mount MCP servers confined by sm.
func mcpRig(t *testing.T, sm *seam) (*cordis.Context, *acpwire.Client, agent.Registry) {
	t.Helper()
	st := memstore.New()
	root, reg, _ := newRegistryOn(t, st)
	must(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{})))
	must(sandbox.ServiceKey.Provide(root, sandbox.Service(sm)))
	srv := must(acpserver.New(acpserver.Options{Owner: root, Agents: reg, Query: query.New(st), MCPWait: 20 * time.Second}))
	return root, dial(t, srv, nil), reg
}

// agentTools is the tool names declared to the agent of session id.
func agentTools(t *testing.T, root *cordis.Context, reg agent.Registry, id string) []string {
	t.Helper()
	a, ok := reg.Get(session.ID(id))
	if !ok {
		t.Fatalf("no agent for session %s", id)
	}
	svc, _ := tools.Key.Lookup(root)
	v := must(svc.Resolve(context.Background(), tools.Target{Agent: a.Ref(), Scope: a.ScopeKey()}))
	defer v.Release()
	var out []string
	for _, d := range append(tools.Declared(v), tools.Undisclosed(v)...) {
		out = append(out, d.Name())
	}
	return out
}

// session/new mounts the client's stdio MCP servers in the session's agent
// (sdk-acp-typert.md §6.2): when it answers, the server is started confined and
// its tools are declared to that agent alone; closing the session withdraws them.
func TestSessionNewMountsClientMCPServers(t *testing.T) {
	sm := &seam{}
	root, c, reg := mcpRig(t, sm)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	bin := stubmcp.Build(t)
	id := must(c.NewSessionWith(ctx, t.TempDir(), []acpwire.MCPServer{{Name: "stub", Command: bin, Env: []string{"STUB=1"}}}))
	if got := agentTools(t, root, reg, id); !slices.Contains(got, "mcp__stub__echo") {
		t.Fatalf("session/new answered with the agent's tools %v; want mcp__stub__echo mounted", got)
	}
	if sm.prepared() != 1 {
		t.Fatalf("the seam prepared %d plans; want the one confined start", sm.prepared())
	}
	other := must(c.NewSession(ctx, t.TempDir()))
	if got := agentTools(t, root, reg, other); slices.Contains(got, "mcp__stub__echo") {
		t.Fatalf("a session without MCP servers sees %v; the client servers are its sibling's", got)
	}
	must(0, c.CloseSession(ctx, id))
	if got := agentTools(t, root, reg, other); slices.Contains(got, "mcp__stub__echo") {
		t.Fatalf("after close the tools are %v", got)
	}
}

// A client MCP server that fails to start fails session/new with an application
// error whose data.code is acp/mcp-failed, and rolls the creation back: no agent,
// no listed session, nothing left mounted.
func TestSessionNewRollsBackAFailedMCPServer(t *testing.T) {
	sm := &seam{err: errors.New("sandbox/unavailable: no backend")}
	_, c, reg := mcpRig(t, sm)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	_, err := c.NewSessionWith(ctx, t.TempDir(), []acpwire.MCPServer{{Name: "broken", Command: stubmcp.Build(t)}})
	if acpwire.Code(err) != acpwire.CodeApplication || acpwire.DataCode(err) != string(acpserver.CodeMCPFailed) {
		t.Fatalf("session/new with a failing MCP server: %v (code %d, data.code %q); want %d with %s",
			err, acpwire.Code(err), acpwire.DataCode(err), acpwire.CodeApplication, acpserver.CodeMCPFailed)
	}
	if sm.prepared() == 0 {
		t.Fatal("the server was never started; the failure is not the start's")
	}
	if n := len(reg.List()); n != 0 {
		t.Fatalf("%d agents live after the rollback", n)
	}
	if list := must(c.ListSessions(ctx, "")); len(list) != 0 {
		t.Fatalf("session/list after the rollback = %v; want none", list)
	}
	if _, err := c.NewSessionWith(ctx, t.TempDir(), []acpwire.MCPServer{{Name: "rel", Command: "stub"}}); acpwire.Code(err) != -32602 {
		t.Fatalf("a relative command: %v; want invalid params", err)
	}
}

// A client that disconnects while its session's MCP servers are still starting
// ends the wait at once: Serve returns well inside the profile's shutdown budget
// rather than after MCPWait or the server's startup timeout (30s), and the
// half-made session is rolled back.
func TestDisconnectDuringMCPStartupEndsTheWait(t *testing.T) {
	sm := &seam{}
	root, reg, _ := newRegistry(t)
	must(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{})))
	must(sandbox.ServiceKey.Provide(root, sandbox.Service(sm)))
	srv := must(acpserver.New(acpserver.Options{Owner: root, Agents: reg, MCPWait: time.Minute}))
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	t.Cleanup(func() { _ = sw.Close(); _ = cr.Close() })
	served := make(chan error, 1)
	go func() { served <- srv.Serve(context.Background(), acpwire.Info{Name: "dsh"}, sr, sw) }()
	c := acpwire.Dial(cr, cw, nil)
	exe := must(os.Executable())
	marker := filepath.Join(t.TempDir(), "read")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	go func() {
		_, _ = c.NewSessionWith(ctx, t.TempDir(), []acpwire.MCPServer{{Name: "silent", Command: exe, Env: []string{silentEnv + "=1", silentReadEnv + "=" + marker}}})
	}()
	// The server has started and is into the handshake it never answers once it
	// has read its first request byte, however long the host took to start it.
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the MCP server never read its first request")
		case <-time.After(10 * time.Millisecond):
		}
	}
	start := time.Now()
	_ = cw.Close()
	// The bound lies between the fleet's 5-second close timeout, which discarding
	// the half-started server may take, and its 30-second startup timeout, which
	// would end even a wait that ignores the disconnect.
	select {
	case <-served:
	case <-time.After(15 * time.Second):
		t.Fatalf("Serve still waits %s after the disconnect; the MCP wait ignores it", time.Since(start))
	}
	if n := len(reg.List()); n != 0 {
		t.Fatalf("%d agents live after the disconnect", n)
	}
}
