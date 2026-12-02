package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

var publicName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// DH-D-CONNECT-3: a public name is a pure function of server and raw name; a
// valid short name is kept, a lossy or long one is replaced, cut to 64 and
// suffixed with a 12-hex hash, so names differing only where they were lossy or
// cut never collide.
func TestToolNameNormalises(t *testing.T) {
	if got := mcp.ToolName("stub", "echo"); got != "mcp__stub__echo" {
		t.Fatalf("valid name %q", got)
	}
	long := strings.Repeat("x", 80)
	inputs := []string{"files.read", "files_read", "files/read", "ünï", "", long, long + "y", strings.Repeat("a.", 40)}
	seen := map[string]string{}
	for _, raw := range inputs {
		got := mcp.ToolName("stub", raw)
		if !publicName.MatchString(got) || !strings.HasPrefix(got, "mcp__stub__") {
			t.Fatalf("%q -> %q is not a valid public name", raw, got)
		}
		if again := mcp.ToolName("stub", raw); again != got {
			t.Fatalf("%q -> %q then %q", raw, got, again)
		}
		if prev, dup := seen[got]; dup {
			t.Fatalf("%q and %q both -> %q", prev, raw, got)
		}
		seen[got] = raw
	}
	// The longest server name the configuration accepts still yields valid,
	// distinct names, the server part cut with the rest.
	srv := strings.Repeat("s", 64)
	a, b := mcp.ToolName(srv, "echo"), mcp.ToolName(srv, "echo2")
	if !publicName.MatchString(a) || !publicName.MatchString(b) || a == b || !strings.HasPrefix(a, "mcp__sss") {
		t.Fatalf("long server: %q, %q", a, b)
	}
	if mcp.ToolName(srv+"x", "echo") == a {
		t.Fatal("two servers cut to the same prefix share a name")
	}
	if got := mcp.ToolName("stub", "files.read"); !regexp.MustCompile(`^mcp__stub__files_read_[0-9a-f]{12}$`).MatchString(got) {
		t.Fatalf("dotted name %q", got)
	}
}

// concurrency records how many calls of a tool are in flight at once.
type concurrency struct{ now, peak atomic.Int32 }

func (c *concurrency) run(context.Context, json.RawMessage) (conn.Result, error) {
	n := c.now.Add(1)
	for p := c.peak.Load(); n > p && !c.peak.CompareAndSwap(p, n); p = c.peak.Load() {
	}
	time.Sleep(150 * time.Millisecond)
	c.now.Add(-1)
	return conn.Result{Blocks: []conn.Block{{Type: "text", Text: "done"}}}, nil
}

// parallelTools: an MCP tool runs exclusive unless its entry lists it, so two
// side-effecting calls in one batch never overlap by default; listed tools may.
// A dotted raw name is reached through its normalised public name.
func TestMCPToolsAreExclusiveUnlessListedParallel(t *testing.T) {
	root, svc := newService(t)
	srv := stubmcp.New(stubmcp.Options{})
	var write, read concurrency
	obj := json.RawMessage(`{"type":"object"}`)
	srv.AddTool(conn.Tool{Name: "files.write", Description: "Writes.", InputSchema: obj}, write.run)
	srv.AddTool(conn.Tool{Name: "files.read", Description: "Reads.", InputSchema: obj}, read.run)
	f := fleet.New(fleet.Options{Version: "test"})
	if err := f.Add(context.Background(), fleet.Entry{Name: "stub", HTTP: httpServer(t, srv)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, DeferAbove: -1,
		ParallelTools: map[string][]string{"stub": {"files.read"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	wn, rn := mcp.ToolName("stub", "files.write"), mcp.ToolName("stub", "files.read")
	eventually(t, "the tools", func() bool {
		full, _ := declared(t, svc)
		return slices.Contains(full, wn) && slices.Contains(full, rn)
	})

	batch := func(name string) {
		v, err := svc.Resolve(context.Background(), tools.Target{Agent: ag})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		res, err := svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: &log{}, Calls: []tools.CallRequest{
			{ID: "c1", Name: name, Arguments: `{}`}, {ID: "c2", Name: name, Arguments: `{}`}}})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res.Results {
			if r.IsError || !strings.Contains(r.Text, "done") {
				t.Fatalf("%s: %+v", name, r)
			}
		}
	}
	batch(wn)
	if p := write.peak.Load(); p != 1 {
		t.Fatalf("an unlisted tool ran %d calls at once", p)
	}
	batch(rn)
	if p := read.peak.Load(); p != 2 {
		t.Fatalf("a parallelTools tool ran at most %d calls at once, want 2", p)
	}
}

// The Result projection: embedded text resources reach the model as their text
// under a line naming the URI and the server, links by name and URI, and
// content a tool result cannot carry (an image) as a line naming it.
func TestToolResultProjection(t *testing.T) {
	root, svc := newService(t)
	srv := stubmcp.New(stubmcp.Options{})
	srv.AddTool(conn.Tool{Name: "mixed", Description: "Mixed content.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, json.RawMessage) (conn.Result, error) {
			return conn.Result{Blocks: []conn.Block{
				{Type: "text", Text: "lead"},
				{Type: "resource", URI: "file:///notes.md", MIMEType: "text/markdown", Text: "embedded body"},
				{Type: "resource_link", URI: "file:///other.md", Name: "other"},
				{Type: "image", MIMEType: "image/png", Data: "iVBORw0KGgo="},
			}}, nil
		})
	f := fleet.New(fleet.Options{Version: "test"})
	if err := f.Add(context.Background(), fleet.Entry{Name: "stub", HTTP: httpServer(t, srv)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, DeferAbove: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	eventually(t, "the tool", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__mixed") })
	res := call(t, svc, &log{}, "mcp__stub__mixed", `{}`)
	var text string
	if err := json.Unmarshal([]byte(res.Text), &text); err != nil {
		t.Fatalf("result %+v: %v", res, err)
	}
	for _, want := range []string{"lead\n", `[resource file:///notes.md text/markdown from MCP server "stub"]` + "\nembedded body\n",
		"[resource link other file:///other.md]\n", "[image image/png content, 12 base64 bytes, not shown]"} {
		if res.IsError || !strings.Contains(text, want) {
			t.Fatalf("result %+v lacks %q", res, want)
		}
	}
}

// promptGate serves a stub server whose prompts/list can be made to stall
// (until the request is cancelled) or fail.
type promptGate struct {
	mode   atomic.Value // "", "stall" or "fail"
	listed chan struct{}
}

func (g *promptGate) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte(`"prompts/list"`)) {
			select {
			case g.listed <- struct{}{}:
			default:
			}
			switch g.mode.Load() {
			case "stall":
				<-r.Context().Done()
				return
			case "fail":
				http.Error(w, "down", http.StatusInternalServerError)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func gatedStub(t *testing.T, mode string) (*promptGate, *conn.Server, *fleet.Fleet) {
	t.Helper()
	g := &promptGate{listed: make(chan struct{}, 1)}
	g.mode.Store(mode)
	srv := stubmcp.New(stubmcp.Options{})
	hs := httptest.NewServer(g.handler(srv.HTTPHandler()))
	t.Cleanup(hs.Close)
	f := fleet.New(fleet.Options{Version: "test"})
	if err := f.Add(context.Background(), fleet.Entry{Name: "stub", HTTP: &conn.HTTP{URL: hs.URL, Client: hs.Client()}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	return g, srv, f
}

// A server that never answers prompts/list holds neither Err nor Close: the
// listing runs under a context the bridge's Close cancels.
func TestStalledPromptListingDoesNotHoldClose(t *testing.T) {
	root, svc := newService(t)
	g, _, f := gatedStub(t, "stall")
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, Commands: command.NewRegistry(scope.NewTable(root)), DiscoverTimeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-g.listed:
	case <-time.After(10 * time.Second):
		t.Fatal("the bridge never listed prompts")
	}
	quick := func(what string, fn func()) {
		done := make(chan struct{})
		go func() { fn(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s waited on the stalled listing", what)
		}
	}
	quick("Err", func() { _ = b.Err("stub") })
	quick("Close", b.Close)
}

// A failed prompt listing keeps the commands the server had, does not hold back
// the new generation's tools, and is retried until it succeeds.
func TestFailedPromptListingKeepsCommandsAndRetries(t *testing.T) {
	root, svc := newService(t)
	g, srv, f := gatedStub(t, "")
	tab := scope.NewTable(root)
	reg := command.NewRegistry(tab)
	sc, err := tab.New(root, "agent-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, Commands: reg, DeferAbove: -1, RetryDelay: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	name := mcp.CommandName("stub", "greet")
	has := func() bool { _, ok := reg.Lookup(sc.Key(), name); return ok }
	eventually(t, "the command", has)

	g.mode.Store("fail")
	srv.AddTool(conn.Tool{Name: "late", Description: "Added later.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, json.RawMessage) (conn.Result, error) { return conn.Result{}, nil })
	if err := f.Resync(context.Background(), "stub"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the late tool", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__late") })
	eventually(t, "the listing failure", func() bool { return b.Err("stub") != nil })
	if !has() {
		t.Fatal("a failed listing withdrew the working command")
	}

	g.mode.Store("")
	eventually(t, "the retried listing", func() bool { return b.Err("stub") == nil })
	if !has() {
		t.Fatal("the retried listing lost the command")
	}
}

// Health names why a configured server has no tools: a server whose program is
// missing is failed at start beside a healthy sibling, whose tools are published.
func TestComponentHealthReportsAFailedEntry(t *testing.T) {
	root, svc, _ := promptEnv(t)
	confine(t, root, &approver{}, nil)
	bin := stubmcp.Build(t)
	missing := filepath.Join(t.TempDir(), "no-such-server.exe")
	child, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{
		"stub": {Command: []string{bin}}, "gone": {Command: []string{missing}}}})
	if err == nil {
		err = child.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(child.Dispose)
	h := health(t, root)
	eventually(t, "the healthy sibling's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__echo") })
	eventually(t, "both entries settled", func() bool {
		s := h.Servers()
		return len(s) == 2 && s[0].Status.State == fleet.Failed && s[1].Status.State == fleet.Connected
	})
	s := h.Servers()
	if s[0].Name != "gone" || s[0].Status.Stage != "start" || s[0].Err == nil || !strings.Contains(s[0].Err.Error(), "no-such-server") {
		t.Fatalf("failed entry %+v", s[0])
	}
	if s[1].Name != "stub" || s[1].Err != nil {
		t.Fatalf("healthy entry %+v", s[1])
	}
}

// health is the mcp.fleet.health service the component provides under root.
func health(t *testing.T, root *cordis.Context) *mcp.Health {
	t.Helper()
	var h *mcp.Health
	fb, err := root.Inject([]string{mcp.HealthKey.Name()}, func(c *cordis.Context) (err error) {
		h, err = mcp.HealthKey.Get(c)
		return err
	})
	if err == nil {
		err = fb.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The prompt service and the command registry may arrive after mcp.fleet has
// loaded: the component follows the provider, so a registry provided later
// receives the server's prompt commands, and loses them when it is withdrawn.
func TestComponentFollowsALateCommandRegistry(t *testing.T) {
	root, svc, _ := promptEnv(t)
	confine(t, root, &approver{}, nil)
	child, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{"stub": {Command: []string{stubmcp.Build(t)}}}})
	if err == nil {
		err = child.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(child.Dispose)
	eventually(t, "the server's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__echo") })

	tab := scope.NewTable(root)
	reg := command.NewRegistry(tab)
	sc, err := tab.New(root, "agent-a")
	if err != nil {
		t.Fatal(err)
	}
	name := mcp.CommandName("stub", "greet")
	if _, ok := reg.Lookup(sc.Key(), name); ok {
		t.Fatal("the command exists before the registry was provided")
	}
	provided, err := command.Key.Provide(root, reg)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the command in the late registry", func() bool { _, ok := reg.Lookup(sc.Key(), name); return ok })
	provided.Dispose()
	eventually(t, "the command's withdrawal with its registry", func() bool { _, ok := reg.Lookup(sc.Key(), name); return !ok })
}
