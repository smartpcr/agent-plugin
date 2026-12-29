package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// recorder keeps every status change the fleet sends and lets a test wait for one.
type recorder struct {
	mu   sync.Mutex
	seen []Status
	ch   chan struct{}
}

func record(f *Fleet) *recorder {
	r := &recorder{ch: make(chan struct{}, 1)}
	f.Watch(func(_ string, s Status) {
		r.mu.Lock()
		r.seen = append(r.seen, s)
		r.mu.Unlock()
		select {
		case r.ch <- struct{}{}:
		default:
		}
	})
	return r
}

func (r *recorder) count(st State) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, s := range r.seen {
		if s.State == st {
			n++
		}
	}
	return n
}

// wait blocks until the entry has been in state st n times.
func (r *recorder) wait(t *testing.T, st State, n int) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for r.count(st) < n {
		select {
		case <-r.ch:
		case <-deadline:
			t.Fatalf("no %d× %s; saw %+v", n, st, r.seen)
		}
	}
}

func closeFleet(t *testing.T, f *Fleet) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := f.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
}

var echo = json.RawMessage(`{"text":"hi"}`)

// TestCrashedServerRestartedWithinBudget is the Stage 6.1 scenario "Crashed
// server restarted within budget": the stub exits on its second call; of three
// calls the second fails server-restarted after one restart, and the third, with
// the budget of 1 spent, leaves the entry failed.
func TestCrashedServerRestartedWithinBudget(t *testing.T) {
	bin := stubmcp.Build(t)
	opts := stubmcp.Options{CrashFrom: 2, CountFile: filepath.Join(t.TempDir(), "calls")}
	f := New(Options{Version: "test"})
	rec := record(f)
	closeFleet(t, f)
	ctx := context.Background()
	err := f.Add(ctx, Entry{
		Name: "stub", Argv: append([]string{bin}, opts.Flags()...),
		Launch:  sandbox.Trusted("fleet test: the stub MCP server built by the test"),
		Restart: Budget{MaxRestarts: 1, InitialDelay: 10 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := f.Status("stub"); st.State != Connected || st.Tools != 1 || st.Confinement == "" {
		t.Fatalf("after Add: %+v", st)
	}

	if res, err := f.Call(ctx, "stub", "echo", echo); err != nil || res.Blocks[0].Text != "hi" {
		t.Fatalf("call 1 = %+v, %v", res, err)
	}
	if _, err := f.Call(ctx, "stub", "echo", echo); conn.KindOf(err) != conn.ServerRestarted {
		t.Fatalf("call 2: %v, want %s", err, conn.ServerRestarted)
	}
	rec.wait(t, Connected, 2)
	if _, err := f.Call(ctx, "stub", "echo", echo); conn.KindOf(err) != conn.ConnectionClosed {
		t.Fatalf("call 3: %v, want %s", err, conn.ConnectionClosed)
	}
	rec.wait(t, Failed, 1)
	if st, _ := f.Status("stub"); st.State != Failed || st.Stage != "restart" {
		t.Fatalf("after budget: %+v", st)
	}
	if n := rec.count(Reconnecting); n != 1 {
		t.Fatalf("restarts = %d, want 1", n)
	}
	if _, err := f.Call(ctx, "stub", "echo", echo); conn.KindOf(err) != conn.ServerUnavailable {
		t.Fatalf("call after failure: %v", err)
	}
}

// TestCallAtRefusesAReplacement: a call bound to a connection's generation is
// refused, with nothing sent to the server, once a restarted connection has
// replaced it, even though the entry is connected again.
func TestCallAtRefusesAReplacement(t *testing.T) {
	bin := stubmcp.Build(t)
	count := filepath.Join(t.TempDir(), "calls")
	opts := stubmcp.Options{CrashFrom: 2, CountFile: count}
	f := New(Options{Version: "test"})
	rec := record(f)
	closeFleet(t, f)
	ctx := context.Background()
	if err := f.Add(ctx, Entry{
		Name: "stub", Argv: append([]string{bin}, opts.Flags()...),
		Launch:  sandbox.Trusted("fleet test: the stub MCP server built by the test"),
		Restart: Budget{MaxRestarts: 1, InitialDelay: 10 * time.Millisecond},
	}); err != nil {
		t.Fatal(err)
	}
	first, _ := f.Status("stub")
	if res, err := f.CallAt(ctx, "stub", first.Generation, "echo", echo); err != nil || res.Blocks[0].Text != "hi" {
		t.Fatalf("call on the current generation = %+v, %v", res, err)
	}
	if _, err := f.CallAt(ctx, "stub", first.Generation, "echo", echo); conn.KindOf(err) != conn.ServerRestarted {
		t.Fatalf("crashing call: %v, want %s", err, conn.ServerRestarted)
	}
	rec.wait(t, Connected, 2)
	now, _ := f.Status("stub")
	if now.State != Connected || now.Generation == first.Generation {
		t.Fatalf("after the restart: %+v, want a new connected generation", now)
	}
	if _, err := f.CallAt(ctx, "stub", first.Generation, "echo", echo); conn.KindOf(err) != conn.ServerUnavailable {
		t.Fatalf("a call bound to the replaced generation: %v, want %s", err, conn.ServerUnavailable)
	}
	if b, err := os.ReadFile(count); err != nil || strings.TrimSpace(string(b)) != "2" {
		t.Fatalf("calls the server received = %q (%v), want 2: the refused call reached it", b, err)
	}
}

func TestHTTPEntryAndRemove(t *testing.T) {
	spec := stubmcp.HTTP(t, stubmcp.Options{Tools: 3})
	f := New(Options{})
	rec := record(f)
	ctx := context.Background()
	if err := f.Add(ctx, Entry{Name: "remote", HTTP: spec.HTTP}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Tools("remote")); n != 4 {
		t.Fatalf("tools = %d, want 4", n)
	}
	if res, err := f.Call(ctx, "remote", "echo", echo); err != nil || res.Blocks[0].Text != "hi" {
		t.Fatalf("call = %+v, %v", res, err)
	}
	if f.Session("remote") == nil {
		t.Fatal("no session for a connected entry")
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := f.Remove(cctx, "remote"); err != nil {
		t.Fatal(err)
	}
	if rec.count(Closed) != 1 {
		t.Fatalf("statuses %+v, want closed", rec.seen)
	}
	if _, ok := f.Status("remote"); ok {
		t.Fatal("removed entry still listed")
	}
}

func TestStartFailureAndInvalidEntries(t *testing.T) {
	f := New(Options{})
	closeFleet(t, f)
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "no-such-server")
	err := f.Add(ctx, Entry{Name: "gone", Argv: []string{missing}, Launch: sandbox.Trusted("fleet test: a missing program")})
	if err == nil {
		t.Fatal("Add of a missing program succeeded")
	}
	if st, _ := f.Status("gone"); st.State != Failed || st.Stage != "start" {
		t.Fatalf("status = %+v", st)
	}
	for _, e := range []Entry{
		{Name: "a__b", HTTP: &conn.HTTP{}},
		{Name: "both", Argv: []string{missing}, HTTP: &conn.HTTP{}},
		{Name: "neither"},
		{Name: "gone", HTTP: &conn.HTTP{}},
	} {
		if err := f.Add(ctx, e); err == nil {
			t.Errorf("Add(%+v) succeeded", e)
		}
	}
}

// A healthy stdio server outlives its start: the startup deadline bounds the
// handshake, not the child, so a call long after StartupTimeout and the stop
// grace have elapsed still reaches the same process. The deadline leaves a loaded
// Windows host time to start the stub, and the stop has the default grace.
func TestStdioServerOutlivesStartup(t *testing.T) {
	const startup = 15 * time.Second
	bin := stubmcp.Build(t)
	f := New(Options{Version: "test"})
	rec := record(f)
	closeFleet(t, f)
	ctx := context.Background()
	err := f.Add(ctx, Entry{
		Name: "stub", Argv: []string{bin},
		Launch:         sandbox.Trusted("fleet test: the stub MCP server built by the test"),
		StartupTimeout: startup,
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(startup + DefaultCloseTimeout + time.Second)
	if st, _ := f.Status("stub"); st.State != Connected {
		t.Fatalf("after startup cleanup: %+v (seen %+v)", st, rec.seen)
	}
	if res, err := f.Call(ctx, "stub", "echo", echo); err != nil || res.Blocks[0].Text != "hi" {
		t.Fatalf("call after startup = %+v, %v", res, err)
	}
	if n := rec.count(Failed) + rec.count(Reconnecting); n != 0 {
		t.Fatalf("the server ended after startup: %+v", rec.seen)
	}
}

// failStops makes the first n process-tree stops of f unconfirmed.
func failStops(f *Fleet, n int) *int {
	var mu sync.Mutex
	failed := new(int)
	real := f.stopTree
	f.stopTree = func(ctx context.Context, p *subprocess.Process, grace time.Duration) error {
		mu.Lock()
		fail := *failed < n
		if fail {
			*failed++
		}
		mu.Unlock()
		if fail {
			return errors.New("test: stop not confirmed")
		}
		return real(ctx, p, grace)
	}
	return failed
}

// TestSentTellsTheWrittenRequest: Entry.Sent hears a tool call's request once
// it is written to the child's standard input.
func TestSentTellsTheWrittenRequest(t *testing.T) {
	bin := stubmcp.Build(t)
	var mu sync.Mutex
	var sent []string
	f := New(Options{Version: "test"})
	closeFleet(t, f)
	ctx := context.Background()
	if err := f.Add(ctx, Entry{
		Name: "stub", Argv: []string{bin},
		Launch: sandbox.Trusted("fleet test: the stub MCP server built by the test"),
		Sent: func(b []byte) {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, string(b))
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Call(ctx, "stub", "echo", echo); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.ContainsFunc(sent, func(m string) bool {
		return strings.Contains(m, `"tools/call"`) && strings.Contains(m, `"echo"`)
	}) {
		t.Fatalf("Sent heard no echo tools/call request: %q", sent)
	}
}

// TestOutputKeepsTheEndedProcess: once the server's process has ended and no
// replacement runs, Output still reports that process's standard error and
// pid, for the failure report of whoever started it.
func TestOutputKeepsTheEndedProcess(t *testing.T) {
	bin := stubmcp.Build(t)
	opts := stubmcp.Options{CrashFrom: 1}
	f := New(Options{Version: "test"})
	rec := record(f)
	closeFleet(t, f)
	ctx := context.Background()
	if err := f.Add(ctx, Entry{
		Name: "stub", Argv: append([]string{bin}, opts.Flags()...),
		Launch:  sandbox.Trusted("fleet test: the stub MCP server built by the test"),
		Restart: Budget{MaxRestarts: 0},
	}); err != nil {
		t.Fatal(err)
	}
	_, running := f.Output("stub")
	if running == 0 {
		t.Fatal("no pid for the running server")
	}
	if _, err := f.Call(ctx, "stub", "echo", echo); err == nil {
		t.Fatal("the crashing call succeeded")
	}
	rec.wait(t, Failed, 1)
	stderr, pid := f.Output("stub")
	if pid != running || !strings.Contains(stderr, "stub-mcp: crashing on a tool call") {
		t.Fatalf("Output after the server ended = %q, %d; want its stderr and pid %d", stderr, pid, running)
	}
}

// DH-ADR-CONNECT-3: a server that ended and whose tree cannot be confirmed
// stopped is not replaced, though budget remains; the entry stays listed as
// stopping-unconfirmed, the name cannot be re-added, and a later Remove that
// confirms the stop forgets it.
func TestUnconfirmedCleanupBlocksReplacement(t *testing.T) {
	bin := stubmcp.Build(t)
	opts := stubmcp.Options{CrashFrom: 1, CountFile: filepath.Join(t.TempDir(), "calls")}
	f := New(Options{Version: "test"})
	failStops(f, 1)
	rec := record(f)
	closeFleet(t, f)
	ctx := context.Background()
	entry := Entry{
		Name: "stub", Argv: append([]string{bin}, opts.Flags()...),
		Launch:  sandbox.Trusted("fleet test: the stub MCP server built by the test"),
		Restart: Budget{MaxRestarts: 3, InitialDelay: 10 * time.Millisecond},
	}
	if err := f.Add(ctx, entry); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Call(ctx, "stub", "echo", echo); err == nil {
		t.Fatal("the crashing call succeeded")
	}
	rec.wait(t, StoppingUnconfirmed, 1)
	time.Sleep(200 * time.Millisecond)
	if n := rec.count(Reconnecting); n != 0 {
		t.Fatalf("restarted over an unconfirmed stop: %+v", rec.seen)
	}
	if err := f.Add(ctx, entry); err == nil {
		t.Fatal("re-added a name whose stop is unconfirmed")
	}
	if _, err := f.Call(ctx, "stub", "echo", echo); conn.KindOf(err) != conn.ServerUnavailable {
		t.Fatalf("call while unconfirmed: %v", err)
	}
	if err := f.Remove(ctx, "stub"); err != nil {
		t.Fatalf("retried Remove: %v", err)
	}
	if _, ok := f.Status("stub"); ok {
		t.Fatal("entry still listed after a confirmed stop")
	}
}

// A Remove whose stop is unconfirmed keeps the entry, and a retry confirms it.
func TestRemoveRetriesUnconfirmedStop(t *testing.T) {
	bin := stubmcp.Build(t)
	f := New(Options{Version: "test"})
	failStops(f, 1)
	closeFleet(t, f)
	ctx := context.Background()
	if err := f.Add(ctx, Entry{Name: "stub", Argv: []string{bin},
		Launch: sandbox.Trusted("fleet test: the stub MCP server built by the test")}); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove(ctx, "stub"); err == nil {
		t.Fatal("Remove confirmed a failed stop")
	}
	if st, ok := f.Status("stub"); !ok || st.State != StoppingUnconfirmed {
		t.Fatalf("after unconfirmed Remove: %+v, %v", st, ok)
	}
	if err := f.Remove(ctx, "stub"); err != nil {
		t.Fatalf("retried Remove: %v", err)
	}
	if _, ok := f.Status("stub"); ok {
		t.Fatal("entry still listed")
	}
}

func TestBackoffCapped(t *testing.T) {
	b := Budget{InitialDelay: time.Second, MaxDelay: 5 * time.Second}
	for attempt, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 4: 5 * time.Second, 9: 5 * time.Second} {
		if got := backoff(b, attempt); got != want {
			t.Errorf("backoff(%d) = %v, want %v", attempt, got, want)
		}
	}
}
