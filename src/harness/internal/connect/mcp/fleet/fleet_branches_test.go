package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// These tests reach the fleet's and the prompt bridge's branches that the
// package's other tests leave unreached: lookups of names that are unknown or
// not connected, the Register remover, a start whose handshake fails, a
// Prepared plan, re-listing, a restart that cannot start, and the rendering of
// results and prompts.

var trusted = sandbox.Trusted("fleet test: the stub MCP server built by the test")

// curInstance is the entry's current connection.
func curInstance(t *testing.T, f *Fleet, name string) (*server, *instance) {
	t.Helper()
	s := f.get(name)
	if s == nil {
		t.Fatalf("no server %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil {
		t.Fatalf("%q is not connected", name)
	}
	return s, s.cur
}

func toolNames(ts []conn.Tool) []string {
	var out []string
	for _, tl := range ts {
		out = append(out, tl.Name)
	}
	return out
}

func TestFleetBranchUnknownNameIsRefusedEverywhere(t *testing.T) {
	f := New(Options{})
	ctx := context.Background()
	if st, ok := f.Status("nope"); ok {
		t.Fatalf("Status of an unknown name = %+v", st)
	}
	if ts := f.Tools("nope"); ts != nil {
		t.Fatalf("Tools of an unknown name = %+v", ts)
	}
	if f.Session("nope") != nil {
		t.Fatal("Session of an unknown name")
	}
	if stderr, pid := f.Output("nope"); stderr != "" || pid != 0 {
		t.Fatalf("Output of an unknown name = %q, %d", stderr, pid)
	}
	if names := f.Names(); len(names) != 0 {
		t.Fatalf("Names of an empty fleet = %q", names)
	}
	if err := f.Remove(ctx, "nope"); err == nil || !strings.Contains(err.Error(), `no server "nope"`) {
		t.Fatalf("Remove of an unknown name: %v", err)
	}
	if err := f.Resync(ctx, "nope"); err == nil || !strings.Contains(err.Error(), `no server "nope"`) {
		t.Fatalf("Resync of an unknown name: %v", err)
	}
	if _, err := f.Call(ctx, "nope", "echo", echo); conn.KindOf(err) != conn.ServerUnavailable {
		t.Fatalf("Call of an unknown name: %v, want %s", err, conn.ServerUnavailable)
	}
}

// An entry whose first start failed stays listed, but offers no tools, no
// session, no output and no re-listing.
func TestFleetBranchFailedEntryOffersNothing(t *testing.T) {
	f := New(Options{})
	closeFleet(t, f)
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "no-such-server")
	if err := f.Add(ctx, Entry{Name: "gone", Argv: []string{missing}, Launch: trusted}); err == nil {
		t.Fatal("Add of a missing program succeeded")
	}
	if names := f.Names(); !slices.Equal(names, []string{"gone"}) {
		t.Fatalf("Names = %q, want the failed entry listed", names)
	}
	if ts := f.Tools("gone"); ts != nil {
		t.Fatalf("Tools of a failed entry = %+v", ts)
	}
	if f.Session("gone") != nil {
		t.Fatal("Session of a failed entry")
	}
	if stderr, pid := f.Output("gone"); stderr != "" || pid != 0 {
		t.Fatalf("Output of an entry that never launched = %q, %d", stderr, pid)
	}
	if err := f.Resync(ctx, "gone"); conn.KindOf(err) != conn.ServerUnavailable {
		t.Fatalf("Resync of a failed entry: %v, want %s", err, conn.ServerUnavailable)
	}
}

// Names are sorted; an HTTP entry has no process, so no output; a stopped
// watcher hears nothing more while another still does.
func TestFleetBranchHTTPNamesOutputAndWatchStop(t *testing.T) {
	f := New(Options{})
	closeFleet(t, f)
	ctx := context.Background()
	for _, name := range []string{"beta", "alpha"} {
		if err := f.Add(ctx, Entry{Name: name, HTTP: stubmcp.HTTP(t, stubmcp.Options{}).HTTP}); err != nil {
			t.Fatal(err)
		}
	}
	if names := f.Names(); !slices.Equal(names, []string{"alpha", "beta"}) {
		t.Fatalf("Names = %q, want sorted", names)
	}
	if stderr, pid := f.Output("alpha"); stderr != "" || pid != 0 {
		t.Fatalf("Output of an HTTP entry = %q, %d", stderr, pid)
	}
	var stopped, kept atomic.Int32
	stop := f.Watch(func(string, Status) { stopped.Add(1) })
	f.Watch(func(string, Status) { kept.Add(1) })
	stop()
	if err := f.Remove(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	if stopped.Load() != 0 || kept.Load() == 0 {
		t.Fatalf("after Remove: stopped watcher heard %d, kept watcher %d", stopped.Load(), kept.Load())
	}
}

// Register's remover removes its own registration only: a second call, or a
// call after the name was added again, leaves the fleet as it is. A refused
// entry gets no remover; a failed start gets one with its error.
func TestFleetBranchRegisterRemover(t *testing.T) {
	f := New(Options{})
	closeFleet(t, f)
	ctx := context.Background()
	spec := stubmcp.HTTP(t, stubmcp.Options{})
	remove, err := f.Register(ctx, Entry{Name: "remote", HTTP: spec.HTTP})
	if err != nil || remove == nil {
		t.Fatalf("Register = %v, %v", remove != nil, err)
	}
	if err := remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Status("remote"); ok {
		t.Fatal("removed registration still listed")
	}
	if err := remove(ctx); err != nil {
		t.Fatalf("second remove: %v", err)
	}

	again, err := f.Register(ctx, Entry{Name: "remote", HTTP: spec.HTTP})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Remove(ctx, "remote"); err != nil {
		t.Fatal(err)
	}
	if err := f.Add(ctx, Entry{Name: "remote", HTTP: spec.HTTP}); err != nil {
		t.Fatal(err)
	}
	if err := again(ctx); err != nil {
		t.Fatalf("stale remove: %v", err)
	}
	if st, ok := f.Status("remote"); !ok || st.State != Connected {
		t.Fatalf("a stale remover touched the new entry: %+v, %v", st, ok)
	}

	if rm, err := f.Register(ctx, Entry{Name: "bad__name", HTTP: spec.HTTP}); rm != nil || err == nil {
		t.Fatalf("refused Register = %v, %v; want no remover and an error", rm != nil, err)
	}

	missing := filepath.Join(t.TempDir(), "no-such-server")
	rm, err := f.Register(ctx, Entry{Name: "gone", Argv: []string{missing}, Launch: trusted})
	if err == nil || rm == nil {
		t.Fatalf("failed-start Register = %v, %v; want a remover and an error", rm != nil, err)
	}
	if st, _ := f.Status("gone"); st.State != Failed || st.Stage != "start" {
		t.Fatalf("failed-start status = %+v", st)
	}
	if err := rm(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Status("gone"); ok {
		t.Fatal("failed registration still listed after its remover")
	}
}

// A server that exits before the handshake fails the start with its standard
// error, which Output still reports afterwards.
func TestFleetBranchHandshakeFailureCarriesStderr(t *testing.T) {
	bin := stubmcp.Build(t)
	f := New(Options{Version: "test"})
	closeFleet(t, f)
	err := f.Add(context.Background(), Entry{Name: "bad", Argv: []string{bin, "-no-such-flag"}, Launch: trusted})
	if err == nil || !strings.Contains(err.Error(), "handshake") || !strings.Contains(err.Error(), "stderr: ") ||
		!strings.Contains(err.Error(), "no-such-flag") {
		t.Fatalf("Add = %v, want a handshake failure with the server's stderr", err)
	}
	if errors.Is(err, errUnconfirmed) {
		t.Fatalf("Add = %v: the stop of the exited server was confirmed", err)
	}
	if st, _ := f.Status("bad"); st.State != Failed || st.Stage != "start" {
		t.Fatalf("status = %+v", st)
	}
	stderr, pid := f.Output("bad")
	if pid == 0 || !strings.Contains(stderr, "no-such-flag") {
		t.Fatalf("Output = %q, %d; want the failed process's stderr and pid", stderr, pid)
	}
}

// A failed start whose cleanup is not confirmed leaves the entry
// stopping-unconfirmed: the name cannot be added again until a Remove confirms
// the stop.
func TestFleetBranchUnconfirmedStartCleanup(t *testing.T) {
	bin := stubmcp.Build(t)
	f := New(Options{Version: "test"})
	failStops(f, 1)
	closeFleet(t, f)
	ctx := context.Background()
	entry := Entry{Name: "bad", Argv: []string{bin, "-no-such-flag"}, Launch: trusted}
	err := f.Add(ctx, entry)
	if !errors.Is(err, errUnconfirmed) {
		t.Fatalf("Add = %v, want %v", err, errUnconfirmed)
	}
	if st, _ := f.Status("bad"); st.State != StoppingUnconfirmed {
		t.Fatalf("status = %+v, want %s", st, StoppingUnconfirmed)
	}
	if err := f.Add(ctx, entry); err == nil || !strings.Contains(err.Error(), "already added") {
		t.Fatalf("re-Add while unconfirmed: %v", err)
	}
	if err := f.Remove(ctx, "bad"); err != nil {
		t.Fatalf("Remove retrying the stop: %v", err)
	}
	if _, ok := f.Status("bad"); ok {
		t.Fatal("entry still listed after a confirmed stop")
	}
}

// Prepare makes the plan of each start: its error fails the start with nothing
// run, and its plan is the one the child runs under.
func TestFleetBranchPreparePlan(t *testing.T) {
	bin := stubmcp.Build(t)
	f := New(Options{Version: "test"})
	closeFleet(t, f)
	ctx := context.Background()
	err := f.Add(ctx, Entry{Name: "refused", Argv: []string{bin},
		Prepare: func(context.Context) (sandbox.Launch, error) { return sandbox.Launch{}, errors.New("no sandbox here") }})
	if err == nil || !strings.Contains(err.Error(), "sandbox: no sandbox here") {
		t.Fatalf("Add with a failing Prepare = %v", err)
	}
	if st, _ := f.Status("refused"); st.State != Failed || st.Stage != "start" {
		t.Fatalf("status = %+v", st)
	}
	if _, pid := f.Output("refused"); pid != 0 {
		t.Fatalf("a process ran for a refused plan: pid %d", pid)
	}
	var prepared atomic.Int32
	if err := f.Add(ctx, Entry{Name: "stub", Argv: []string{bin},
		Prepare: func(context.Context) (sandbox.Launch, error) { prepared.Add(1); return trusted, nil }}); err != nil {
		t.Fatal(err)
	}
	if res, err := f.Call(ctx, "stub", "echo", echo); err != nil || res.Blocks[0].Text != "hi" {
		t.Fatalf("call = %+v, %v", res, err)
	}
	if prepared.Load() != 1 {
		t.Fatalf("Prepare ran %d times, want 1", prepared.Load())
	}
}

// A restart whose start fails spends the budget and fails the entry with the
// start's error; the call in flight was told the server was being restarted.
func TestFleetBranchFailedRestartSpendsTheBudget(t *testing.T) {
	bin := stubmcp.Build(t)
	opts := stubmcp.Options{CrashFrom: 1}
	f := New(Options{Version: "test"})
	rec := record(f)
	closeFleet(t, f)
	ctx := context.Background()
	var starts atomic.Int32
	if err := f.Add(ctx, Entry{
		Name: "stub", Argv: append([]string{bin}, opts.Flags()...),
		Prepare: func(context.Context) (sandbox.Launch, error) {
			if starts.Add(1) > 1 {
				return sandbox.Launch{}, errors.New("plan withdrawn")
			}
			return trusted, nil
		},
		Restart: Budget{MaxRestarts: 1, InitialDelay: 10 * time.Millisecond},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Call(ctx, "stub", "echo", echo); conn.KindOf(err) != conn.ServerRestarted {
		t.Fatalf("crashing call: %v, want %s", err, conn.ServerRestarted)
	}
	rec.wait(t, Failed, 1)
	st, _ := f.Status("stub")
	if st.State != Failed || st.Stage != "restart" || !strings.Contains(st.Message, "restart budget of 1 spent") ||
		!strings.Contains(st.Message, "plan withdrawn") {
		t.Fatalf("status = %+v, want the budget spent on the failed start", st)
	}
	if n := rec.count(Reconnecting); n != 1 {
		t.Fatalf("restarts = %d, want 1", n)
	}
}

// A Remove during the restart backoff ends the wait: nothing restarts and the
// entry is gone.
func TestFleetBranchRemoveDuringBackoff(t *testing.T) {
	bin := stubmcp.Build(t)
	opts := stubmcp.Options{CrashFrom: 1}
	f := New(Options{Version: "test"})
	rec := record(f)
	closeFleet(t, f)
	ctx := context.Background()
	if err := f.Add(ctx, Entry{
		Name: "stub", Argv: append([]string{bin}, opts.Flags()...), Launch: trusted,
		Restart: Budget{MaxRestarts: 1, InitialDelay: time.Hour, MaxDelay: time.Hour},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Call(ctx, "stub", "echo", echo); err == nil {
		t.Fatal("the crashing call succeeded")
	}
	rec.wait(t, Reconnecting, 1)
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := f.Remove(rctx, "stub"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Status("stub"); ok {
		t.Fatal("entry still listed")
	}
	if c, n := rec.count(Closed), rec.count(Connected); c != 1 || n != 1 {
		t.Fatalf("%d closed and %d connected, want one connection and then closed", c, n)
	}
}

// Close reports a stop it cannot confirm and keeps that entry listed; a later
// Close confirms it.
func TestFleetBranchCloseReportsAnUnconfirmedStop(t *testing.T) {
	bin := stubmcp.Build(t)
	f := New(Options{Version: "test"})
	failStops(f, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := f.Add(ctx, Entry{Name: "stub", Argv: []string{bin}, Launch: trusted}); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(ctx); err == nil || !strings.Contains(err.Error(), "stop not confirmed") {
		t.Fatalf("Close = %v, want the unconfirmed stop", err)
	}
	if st, ok := f.Status("stub"); !ok || st.State != StoppingUnconfirmed {
		t.Fatalf("after Close: %+v, %v", st, ok)
	}
	if err := f.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if names := f.Names(); len(names) != 0 {
		t.Fatalf("listed after a confirmed Close: %q", names)
	}
}

// Resync publishes a new listing with a new generation, skipping tools that
// need tasks; a failed listing keeps the previous one, and a listing of a
// connection that is no longer current publishes nothing.
func TestFleetBranchResyncPublishesANewListing(t *testing.T) {
	f := New(Options{})
	closeFleet(t, f)
	ctx := context.Background()
	if err := f.Add(ctx, Entry{Name: "remote", HTTP: stubmcp.HTTP(t, stubmcp.Options{}).HTTP}); err != nil {
		t.Fatal(err)
	}
	first, _ := f.Status("remote")
	if err := f.Resync(ctx, "remote"); err != nil {
		t.Fatal(err)
	}
	second, _ := f.Status("remote")
	if second.Tools != first.Tools || second.Tools == 0 || second.Generation <= first.Generation {
		t.Fatalf("after Resync: %+v, before %+v", second, first)
	}

	f.listTools = func(context.Context, *conn.Session) ([]conn.Tool, error) {
		return []conn.Tool{{Name: "a"}, {Name: "b", TaskRequired: true}}, nil
	}
	if err := f.Resync(ctx, "remote"); err != nil {
		t.Fatal(err)
	}
	third, _ := f.Status("remote")
	if third.Tools != 1 || third.Skipped != 1 || third.Generation <= second.Generation {
		t.Fatalf("after the task-only listing: %+v", third)
	}
	if names := toolNames(f.Tools("remote")); !slices.Equal(names, []string{"a"}) {
		t.Fatalf("tools = %q, want [a]", names)
	}

	f.listTools = func(context.Context, *conn.Session) ([]conn.Tool, error) { return nil, errors.New("list refused") }
	if err := f.Resync(ctx, "remote"); err == nil || !strings.Contains(err.Error(), "listing tools: list refused") {
		t.Fatalf("failed Resync = %v", err)
	}
	if now, _ := f.Status("remote"); now != third {
		t.Fatalf("a failed listing changed the status: %+v, want %+v", now, third)
	}

	s, inst := curInstance(t, f, "remote")
	f.listTools = func(context.Context, *conn.Session) ([]conn.Tool, error) { return []conn.Tool{{Name: "late"}}, nil }
	s.mu.Lock()
	s.cur = nil
	s.mu.Unlock()
	if err := s.relist(ctx, inst); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.cur = inst
	s.mu.Unlock()
	if now, _ := f.Status("remote"); now != third || !slices.Equal(toolNames(f.Tools("remote")), []string{"a"}) {
		t.Fatalf("a listing of a replaced connection was published: %+v", now)
	}
}

// Tool-list-changed notifications arriving while a listing runs coalesce into
// one more listing.
func TestFleetBranchToolsChangedCoalesces(t *testing.T) {
	f := New(Options{})
	closeFleet(t, f)
	ctx := context.Background()
	if err := f.Add(ctx, Entry{Name: "remote", HTTP: stubmcp.HTTP(t, stubmcp.Options{}).HTTP}); err != nil {
		t.Fatal(err)
	}
	// Each listing reports itself on calls and returns only when the test
	// sends on gate; listing n returns n+1 tools.
	calls := make(chan int, 8)
	gate := make(chan struct{})
	var listed atomic.Int32
	f.listTools = func(ctx context.Context, _ *conn.Session) ([]conn.Tool, error) {
		n := int(listed.Add(1))
		calls <- n
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		out := []conn.Tool{{Name: "x"}}
		for i := range n {
			out = append(out, conn.Tool{Name: fmt.Sprintf("t%d", i)})
		}
		return out, nil
	}
	published := make(chan int, 8)
	f.Watch(func(_ string, st Status) { published <- st.Tools })
	pending := func(inst *instance) (dirty, relisting bool) {
		inst.kickMu.Lock()
		defer inst.kickMu.Unlock()
		return inst.dirty, inst.relisting
	}
	next := func(ch chan int, what string) int {
		t.Helper()
		select {
		case n := <-ch:
			return n
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s", what)
			return 0
		}
	}

	s, inst := curInstance(t, f, "remote")
	s.toolsChanged(inst)
	if n := next(calls, "listing after the notification"); n != 1 {
		t.Fatalf("listing %d, want 1", n)
	}
	s.toolsChanged(inst)
	s.toolsChanged(inst)
	if dirty, relisting := pending(inst); !dirty || !relisting {
		t.Fatalf("during the first listing: dirty %v, relisting %v; want the two kicks pending on the running drain", dirty, relisting)
	}
	gate <- struct{}{}
	if n := next(published, "publication of the first listing"); n != 2 {
		t.Fatalf("first listing published %d tools, want 2", n)
	}
	if n := next(calls, "listing for the notifications during the first"); n != 2 {
		t.Fatalf("listing %d, want 2", n)
	}
	// The second listing took both kicks: none is pending while it runs.
	if dirty, relisting := pending(inst); dirty || !relisting {
		t.Fatalf("during the second listing: dirty %v, relisting %v; want the burst coalesced into it", dirty, relisting)
	}
	gate <- struct{}{}
	if n := next(published, "publication of the second listing"); n != 3 {
		t.Fatalf("second listing published %d tools, want 3", n)
	}
	if st, _ := f.Status("remote"); st.Tools != 3 {
		t.Fatalf("status = %+v, want the second listing's 3 tools", st)
	}
	if names := toolNames(f.Tools("remote")); !slices.Equal(names, []string{"x", "t0", "t1"}) {
		t.Fatalf("tools = %q, want the second listing's", names)
	}
}

func TestFleetBranchToolErrorKeepsTheMCPReason(t *testing.T) {
	if err := ToolError(nil); err != nil {
		t.Fatalf("ToolError(nil) = %v", err)
	}
	plain := errors.New("plain")
	if err := ToolError(plain); err != plain {
		t.Fatalf("ToolError(plain) = %v, want it unchanged", err)
	}
	for _, tc := range []struct {
		in   error
		code tools.Code
		msg  string
	}{
		{&conn.Error{Kind: conn.ServerUnavailable, Message: "down"}, tools.Code(conn.ServerUnavailable), "down"},
		{fmt.Errorf("wrapped: %w", &conn.Error{Kind: conn.ServerRestarted, Message: "ended"}),
			tools.Code(conn.ServerRestarted), "ended (the call's outcome on the server is unknown)"},
		{&conn.Error{Kind: conn.ConnectionClosed}, tools.Code(conn.ConnectionClosed), "(the call's outcome on the server is unknown)"},
	} {
		var te *tools.Error
		if err := ToolError(tc.in); !errors.As(err, &te) || te.Code != tc.code || te.Msg != tc.msg {
			t.Errorf("ToolError(%v) = %#v, want code %s and message %q", tc.in, err, tc.code, tc.msg)
		}
	}
}

func TestFleetBranchRenderShowsEachBlockKind(t *testing.T) {
	got := Render("srv", conn.Result{Blocks: []conn.Block{
		{Type: "text", Text: "hello"},
		{Type: "resource", URI: "file:///a.txt", MIMEType: "text/plain", Text: "body"},
		{Type: "resource_link", Name: "doc", URI: "https://example.test/doc"},
		{Type: "image", MIMEType: "image/png", Data: "AAAA"},
		{Type: "resource", URI: "file:///b.bin", MIMEType: "application/octet-stream", Data: "AAAAAA"},
	}})
	want := strings.Join([]string{
		"hello",
		`[resource file:///a.txt text/plain from MCP server "srv"]`,
		"body",
		"[resource link doc https://example.test/doc]",
		"[image image/png content, 4 base64 bytes, not shown]",
		"[resource file:///b.bin application/octet-stream content, 6 base64 bytes, not shown]",
	}, "\n")
	if got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
	if got := Render("srv", conn.Result{Structured: json.RawMessage(`{"n":1}`)}); got != `{"n":1}` {
		t.Fatalf("structured-only Render = %q", got)
	}
	if got := Render("srv", conn.Result{}); got != "" {
		t.Fatalf("empty Render = %q", got)
	}
}

func TestFleetBranchRenderPromptLabelsSourceAndRoles(t *testing.T) {
	got := RenderPrompt("srv", "review", []conn.PromptMessage{
		{Role: "user", Block: conn.Block{Type: "text", Text: "Review a.go."}},
		{Role: "assistant", Block: conn.Block{Type: "text", Text: "Sure."}},
		{Block: conn.Block{Type: "text", Text: "plain"}},
	})
	want := "[Prompt \"review\" from MCP server \"srv\"; third-party text]\n\nReview a.go.\n\n(assistant) Sure.\n\nplain"
	if got != want {
		t.Fatalf("RenderPrompt =\n%s\nwant\n%s", got, want)
	}
}

// A prompt template becomes an owner-only command whose arguments are the
// prompt's; running it reaches the server's current session, and every failure
// sends nothing.
func TestFleetBranchPromptCommand(t *testing.T) {
	ctx := context.Background()
	p := conn.Prompt{Name: "greet", Description: "Greets someone.", Arguments: []conn.PromptArgument{
		{Name: "who", Description: "whom to greet", Required: true}, {Name: "tone"}}}
	var asked atomic.Int32
	none := func(string) *conn.Session { asked.Add(1); return nil }
	cmd, err := PromptCommand("stub", p, none)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Name != "mcp:stub:greet" || cmd.Summary != "Greets someone." || !cmd.OwnerOnly || cmd.Args == nil {
		t.Fatalf("command = %+v", cmd)
	}
	var v any
	for raw, ok := range map[string]bool{`{"who":"Ada"}`: true, `{"who":"Ada","tone":"warm"}`: true, `{}`: false, `{"who":"Ada","x":"y"}`: false} {
		if issues := cmd.Args.Decode([]byte(raw), &v); (len(issues) == 0) != ok {
			t.Errorf("Args.Decode(%s) issues %v, want valid %v", raw, issues, ok)
		}
	}
	if _, err := cmd.Run(ctx, command.Call{Args: json.RawMessage(`{"who":`)}); err == nil || asked.Load() != 0 {
		t.Fatalf("Run with malformed arguments = %v (session asked %d times)", err, asked.Load())
	}
	if _, err := cmd.Run(ctx, command.Call{Args: json.RawMessage(`{"who":"Ada"}`)}); err == nil ||
		!strings.Contains(err.Error(), `server "stub" is not connected`) {
		t.Fatalf("Run with no session = %v", err)
	}

	f := New(Options{})
	closeFleet(t, f)
	if err := f.Add(ctx, Entry{Name: "stub", HTTP: stubmcp.HTTP(t, stubmcp.Options{}).HTTP}); err != nil {
		t.Fatal(err)
	}
	broken, err := PromptCommand("stub", conn.Prompt{Name: "broken"}, f.Session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broken.Run(ctx, command.Call{}); err == nil || !strings.Contains(err.Error(), stubmcp.BrokenPromptError) {
		t.Fatalf("Run of a prompt the server cannot render = %v", err)
	}
	greet, err := PromptCommand("stub", p, f.Session)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := greet.Run(ctx, command.Call{Args: json.RawMessage(`{"who":"Ada"}`)}); err == nil ||
		!strings.Contains(err.Error(), "no inbox") || out != "" {
		t.Fatalf("Run with no agent inbox = %q, %v; want the send refused", out, err)
	}
}

// A start that an HTTP server refuses for want of authorization gives its reason
// to the wait before the next one, not only to the failure that ends them; a
// first wait has none.
func TestReconnectingKeepsTheLastRefusal(t *testing.T) {
	var refuse atomic.Bool
	spec := stubmcp.HTTPOAuth(t, stubmcp.Options{}, "http://127.0.0.1/", func(string) bool { return !refuse.Load() })
	spec.HTTP.Headers = map[string]string{"Authorization": "Bearer live"}
	f := New(Options{Version: "test"})
	closeFleet(t, f)
	rec := record(f)
	if err := f.Add(context.Background(), Entry{Name: "web", HTTP: spec.HTTP, Restart: Budget{MaxRestarts: 2, InitialDelay: 10 * time.Millisecond}}); err != nil {
		t.Fatal(err)
	}
	refuse.Store(true)
	_, inst := curInstance(t, f, "web")
	inst.sess.Close(context.Background())
	rec.wait(t, Failed, 1)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var got []conn.Kind
	for _, st := range rec.seen {
		if st.State == Reconnecting || st.State == Failed {
			got = append(got, st.Kind)
		}
	}
	if want := []conn.Kind{"", conn.AuthorizationRequired, conn.AuthorizationRequired}; !slices.Equal(got, want) {
		t.Fatalf("the kinds of two waits and the failure are %q; want %q", got, want)
	}
}
