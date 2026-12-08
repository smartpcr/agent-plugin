package stdio

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stublsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

func trusted(context.Context, ServerConfig, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("test: the stub language server reads only its fixture"), nil
}

// fixture's line 4 calls Target, declared on line 2 at character 5.
const fixture = "package a\n\nfunc Target() {}\n\nfunc use() { Target() }\n"

type stub struct {
	p         *Provider
	root, log string
}

func startStub(t *testing.T, o stublsp.Options, cfg ServerConfig, clk lsp.Clock) *stub {
	t.Helper()
	dir := t.TempDir()
	s := &stub{root: filepath.Join(dir, "ws"), log: filepath.Join(dir, "messages.log")}
	if err := os.Mkdir(s.root, 0o700); err != nil {
		t.Fatal(err)
	}
	o.LogFile = s.log
	cfg.Command, cfg.Args = stublsp.Build(t), o.Flags()
	cfg.ExtensionToLanguage = map[string]string{".go": "go"}
	s.p = NewProvider("stub", cfg, Options{Plan: trusted, Clock: clk})
	t.Cleanup(func() { _ = s.p.Close(context.Background()) })
	return s
}

// A server that dies before answering initialize ends the query with
// lsp/server-exited, carrying the tail of what it wrote to standard error.
func TestServerExitedCarriesItsStderr(t *testing.T) {
	root := t.TempDir()
	cfg := ServerConfig{Command: stublsp.Build(t), Args: stublsp.Options{LogFile: filepath.Join(root, "no", "log")}.Flags(),
		ExtensionToLanguage: map[string]string{".go": "go"}}
	p := NewProvider("broken", cfg, Options{Plan: trusted})
	t.Cleanup(func() { _ = p.Close(context.Background()) })
	_, err := p.Query(t.Context(), lsp.Query{Operation: lsp.OpDefinition, Root: root, Path: filepath.Join(root, "a.go"), Text: fixture})
	if !herr.Has(err, lsp.ReasonServerExited) || !strings.Contains(err.Error(), "stub-lsp:") {
		t.Fatalf("err = %v, want %s with the stub's stderr", err, lsp.ReasonServerExited)
	}
}

func (s *stub) definition(ctx context.Context) (lsp.Result, error) {
	return s.p.Query(ctx, lsp.Query{Operation: lsp.OpDefinition, Root: s.root, Path: filepath.Join(s.root, "a.go"),
		Text: fixture, Position: lsp.Position{Line: 4, Character: 14}})
}

type run struct {
	pid     int
	methods []string
}

// runs reads the stub's log: one run per process, with the methods it read.
func (s *stub) runs(t *testing.T) []run {
	t.Helper()
	b, err := os.ReadFile(s.log)
	if err != nil {
		t.Fatal(err)
	}
	var out []run
	for line := range strings.Lines(string(b)) {
		var m struct {
			PID    int    `json:"pid"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		switch {
		case m.PID != 0:
			out = append(out, run{pid: m.PID})
		case len(out) > 0:
			out[len(out)-1].methods = append(out[len(out)-1].methods, m.Method)
		}
	}
	return out
}

// Scenario: Crashed server restarted once.
func TestCrashedServerRestartedOnceAndTableReplayed(t *testing.T) {
	s := startStub(t, stublsp.Options{CrashOn: 2, CountFile: filepath.Join(t.TempDir(), "count")}, ServerConfig{}, nil)
	for i := range 2 {
		res, err := s.definition(t.Context())
		if err != nil {
			t.Fatalf("definition %d: %v", i+1, err)
		}
		if len(res.Locations) != 1 || res.Locations[0].Path != filepath.Join(s.root, "a.go") ||
			res.Locations[0].Range.Start != (lsp.Position{Line: 2, Character: 5}) {
			t.Fatalf("definition %d: %+v", i+1, res)
		}
	}
	runs := s.runs(t)
	if len(runs) != 2 {
		t.Fatalf("%d server processes, want one restart: %+v", len(runs), runs)
	}
	first := strings.Join(runs[0].methods, ",")
	if first != "initialize,initialized,textDocument/didOpen,textDocument/definition,textDocument/didClose,textDocument/didOpen,textDocument/definition" {
		t.Fatalf("first server read %s", first)
	}
	if got := strings.Join(runs[1].methods, ","); !strings.HasPrefix(got, "initialize,initialized,textDocument/didOpen,textDocument/definition") {
		t.Fatalf("the restarted server was not sent the open document first: %s", got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	procwait.Until(ctx, t, func() bool { return !subprocesstest.Alive(runs[0].pid) })
}

// Scenario: Idle server exits.
func TestIdleServerExits(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := startStub(t, stublsp.Options{}, ServerConfig{IdleTimeout: time.Minute}, clk)
	if _, err := s.definition(t.Context()); err != nil {
		t.Fatal(err)
	}
	pid := s.runs(t)[0].pid
	if st := s.p.Status(); st.Running != 1 || !subprocesstest.Alive(pid) {
		t.Fatalf("the server is not running: %+v", st)
	}
	if !clk.BlockUntil(1, 10*time.Second) {
		t.Fatal("no idle timer armed")
	}
	clk.Advance(2 * time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	procwait.Until(ctx, t, func() bool { return !subprocesstest.Alive(pid) })
	procwait.Until(ctx, t, func() bool { return s.p.Status().Running == 0 })
	if got := strings.Join(s.runs(t)[0].methods, ","); !strings.HasSuffix(got, "shutdown,exit") {
		t.Fatalf("the idle server was not asked to leave: %s", got)
	}
}

// A server that ignores shutdown and exit (the stub's idle mode) is stopped by
// its process tree after ShutdownTimeout.
func TestStubbornServerIsKilled(t *testing.T) {
	s := startStub(t, stublsp.Options{Stubborn: true}, ServerConfig{ShutdownTimeout: 100 * time.Millisecond, KillGrace: 100 * time.Millisecond}, nil)
	if _, err := s.definition(t.Context()); err != nil {
		t.Fatal(err)
	}
	pid := s.runs(t)[0].pid
	if err := s.p.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if subprocesstest.Alive(pid) {
		t.Fatal("the stubborn server outlived Close")
	}
	if _, err := s.definition(t.Context()); !herr.Has(err, lsp.ReasonUnavailable) {
		t.Fatalf("after Close: %v", err)
	}
}

func TestProviderRefusals(t *testing.T) {
	p := NewProvider("x", ServerConfig{Command: "no-such-language-server-dsh", ExtensionToLanguage: map[string]string{".x": "x"}, MaxDocumentBytes: 4}, Options{Plan: trusted})
	t.Cleanup(func() { _ = p.Close(context.Background()) })
	root := t.TempDir()
	q := lsp.Query{Operation: lsp.OpDefinition, Root: root, Path: filepath.Join(root, "a.x"), Text: "abc"}
	if _, err := p.Query(t.Context(), lsp.Query{Operation: lsp.OpDefinition}); !herr.Has(err, lsp.ReasonWorkspaceRequired) {
		t.Fatalf("no root: %v", err)
	}
	if _, err := p.Query(t.Context(), lsp.Query{Root: root, Text: "too long"}); !herr.Has(err, lsp.ReasonMessageTooLarge) {
		t.Fatalf("large document: %v", err)
	}
	if _, err := p.Query(t.Context(), q); !herr.Has(err, lsp.ReasonSpawnFailed) {
		t.Fatalf("missing program: %v", err)
	}
	if err := (Config{Servers: map[string]ServerConfig{"x": {}}}).Validate(); !herr.Has(err, lsp.ReasonSpawnFailed) {
		t.Fatalf("Validate = %v", err)
	}
	if _, err := SandboxPlanner(nil, nil)(t.Context(), ServerConfig{}, nil); !herr.Has(err, sandbox.CodeUnavailable) {
		t.Fatalf("no sandbox: %v", err)
	}
	if got := p.Extensions(); got[".x"] != "x" || p.ID() != "x" {
		t.Fatalf("Extensions = %v", got)
	}
}

// peer is the server end of an in-process conn.
type peer struct {
	c  *conn
	r  *bufio.Reader
	w  *io.PipeWriter
	on chan string
}

func newPeer(t *testing.T, max int64) *peer {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	p := &peer{r: bufio.NewReader(c2sR), w: s2cW, on: make(chan string, 4)}
	p.c = newConn(s2cR, c2sW, max, func(method string, _ json.RawMessage) { p.on <- method },
		(&Provider{cfg: ServerConfig{Configuration: map[string]any{"go": map[string]any{"vet": true}}}}).answer(t.TempDir()))
	t.Cleanup(func() {
		_ = s2cW.Close()
		_ = c2sR.Close()
		<-p.c.Done()
	})
	return p
}

func (p *peer) read(t *testing.T) wireMessage {
	t.Helper()
	b, err := readMessage(p.r, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var m wireMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (p *peer) send(t *testing.T, raw string) {
	t.Helper()
	if _, err := io.WriteString(p.w, "Content-Length: "+itoa(len(raw))+"\r\n\r\n"+raw); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestConnAnswersServerRequestsAndMapsErrors(t *testing.T) {
	p := newPeer(t, 1<<20)
	for _, tc := range []struct{ req, want string }{
		{`{"jsonrpc":"2.0","id":1,"method":"workspace/configuration","params":{"items":[{"section":"go.vet"},{"section":"none.x"}]}}`, `[true,null]`},
		{`{"jsonrpc":"2.0","id":2,"method":"workspace/applyEdit","params":{}}`, `{"applied":false,"failureReason":"dsh language servers are read-only"}`},
		{`{"jsonrpc":"2.0","id":3,"method":"client/registerCapability","params":{}}`, `null`},
	} {
		p.send(t, tc.req)
		if m := p.read(t); string(m.Result) != tc.want {
			t.Fatalf("%s answered %s", tc.req, m.Result)
		}
	}
	p.send(t, `{"jsonrpc":"2.0","id":"s","method":"workspace/unknown"}`)
	if m := p.read(t); m.Error == nil || m.Error.Code != methodNotFound {
		t.Fatalf("unknown request answered %+v", m)
	}
	p.send(t, `{"jsonrpc":"2.0","method":"$/progress","params":{}}`)
	if got := <-p.on; got != "$/progress" {
		t.Fatalf("notification = %s", got)
	}
	// Ending the server's stream releases a call still waiting on it.
	t.Cleanup(func() { _ = p.w.Close() })
	for _, tc := range []struct {
		reply string
		want  herr.Reason
	}{
		{`"error":{"code":-32601,"message":"no"}`, lsp.ReasonUnsupportedOperation},
		{`"error":{"code":-32603,"message":"boom"}`, lsp.ReasonServerError},
	} {
		errc := make(chan error, 1)
		go func() { _, err := p.c.Call(context.Background(), "textDocument/hover", nil); errc <- err }()
		m := p.read(t)
		p.send(t, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,`+tc.reply+`}`)
		if err := <-errc; !herr.Has(err, tc.want) {
			t.Fatalf("%s: err = %v", tc.reply, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() { _, err := p.c.Call(ctx, "textDocument/hover", nil); errc <- err }()
	m := p.read(t)
	cancel()
	if c := p.read(t); c.Method != "$/cancelRequest" || !strings.Contains(string(c.Params), string(m.ID)) {
		t.Fatalf("cancel sent %+v", c)
	}
	if err := <-errc; err != context.Canceled {
		t.Fatalf("cancelled call: %v", err)
	}
}

func TestConnCapsAMessageAndEndsTheStream(t *testing.T) {
	p := newPeer(t, 16)
	errc := make(chan error, 1)
	// Ending the server's stream releases a call still waiting on it.
	t.Cleanup(func() { _ = p.w.Close() })
	go func() { _, err := p.c.Call(context.Background(), "textDocument/hover", nil); errc <- err }()
	p.read(t)
	p.send(t, `{"jsonrpc":"2.0","id":1,"result":"a long hover text"}`)
	if err := <-errc; !herr.Has(err, lsp.ReasonMessageTooLarge) {
		t.Fatalf("err = %v, want %s", err, lsp.ReasonMessageTooLarge)
	}
	if _, err := p.c.Call(t.Context(), "textDocument/hover", nil); !herr.Has(err, lsp.ReasonMessageTooLarge) {
		t.Fatalf("after the cap: %v", err)
	}
}

func TestReadMessageRefusesBadFraming(t *testing.T) {
	for _, in := range []string{"Content-Length: x\r\n\r\n", "Bogus\r\n\r\n", "X-Other: 1\r\n\r\n", strings.Repeat("a", 5000) + "\n"} {
		if _, err := readMessage(bufio.NewReader(strings.NewReader(in)), 100); !herr.Has(err, lsp.ReasonProtocol) {
			t.Errorf("%.20q: err = %v", in, err)
		}
	}
	if b, err := readMessage(bufio.NewReader(strings.NewReader("content-length: 2\r\nContent-Type: x\r\n\r\n{}")), 100); err != nil || string(b) != "{}" {
		t.Fatalf("readMessage = %q, %v", b, err)
	}
	if !openClose(json.RawMessage(`{"openClose":true}`)) || openClose(json.RawMessage(`0`)) || openClose(nil) {
		t.Fatal("openClose misread textDocumentSync")
	}
}

// trustedSeam is a sandbox seam whose every plan is trusted; the resolver the
// planner asks first still sees the helper request.
type trustedSeam struct{ sandbox.Service }

func (trustedSeam) Prepare(ctx context.Context, _ sandbox.Policy, argv []string) (sandbox.Launch, error) {
	return trusted(ctx, ServerConfig{}, argv)
}

// The lsp.stdio item registers each configured server into lsp.service, starts
// it through the sandbox resolver and seam the composition mounts, and on unload
// unregisters it and stops its process.
func TestComponentRegistersEachServerUntilUnloaded(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	res := &sandboxtest.Resolver{}
	if _, err := sandbox.ResolverKey.Provide(root, res); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.ServiceKey.Provide(root, sandbox.Service(trustedSeam{})); err != nil {
		t.Fatal(err)
	}
	if f, err := root.Use(lsp.Item().Component, lsp.Config{}); err != nil || f.Wait() != nil {
		t.Fatalf("lsp.service: %v", err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "messages.log")
	off := false
	cfg := Config{Servers: map[string]ServerConfig{"go": {Command: stublsp.Build(t), Args: stublsp.Options{LogFile: log}.Flags(),
		ExtensionToLanguage: map[string]string{".go": "go"}, Network: &off}}}
	f, err := root.Use(Item().Component, cfg)
	if err != nil || f.Wait() != nil {
		t.Fatalf("lsp.stdio: %v", err)
	}
	var svc lsp.Service
	g, err := root.Inject([]string{lsp.Key.Name()}, func(x *cordis.Context) (err error) {
		svc, err = lsp.Key.Get(x)
		return err
	})
	if err != nil || g.Wait() != nil {
		t.Fatalf("inject: %v", err)
	}
	r, err := svc.Query(t.Context(), lsp.Query{Operation: lsp.OpDefinition, Root: dir, Path: filepath.Join(dir, "a.go"),
		Text: fixture, Position: lsp.Position{Line: 4, Character: 14}})
	if err != nil || r.Provider != "go" || len(r.Locations) != 1 {
		t.Fatalf("Query = %+v, %v", r, err)
	}
	if h := res.Helpers(); len(h) != 1 || h[0].Kind != HelperKind || h[0].Network {
		t.Fatalf("helper requests = %+v; want one %q request without the network", h, HelperKind)
	}
	s := &stub{log: log}
	pid := s.runs(t)[0].pid
	f.Dispose()
	if st := svc.Status(); len(st) != 0 {
		t.Fatalf("Status after unload = %+v", st)
	}
	procwait.Until(t.Context(), t, func() bool { return !subprocesstest.Alive(pid) })
}

func TestConfigAndPlannerRefusals(t *testing.T) {
	for name, s := range map[string]ServerConfig{"no command": {ExtensionToLanguage: map[string]string{".go": "go"}}, "no extensions": {Command: "x"}} {
		if err := (Config{Servers: map[string]ServerConfig{"x": s}}).Validate(); !herr.Has(err, lsp.ReasonSpawnFailed) {
			t.Errorf("%s: Validate = %v", name, err)
		}
	}
	if _, err := SandboxPlanner(nil, nil)(t.Context(), ServerConfig{}, nil); !herr.Has(err, sandbox.CodeUnavailable) {
		t.Fatalf("no resolver: %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := SandboxPlanner(&sandboxtest.Resolver{}, trustedSeam{})(cancelled, ServerConfig{}, nil); err == nil {
		t.Fatal("a refused helper policy was planned")
	}
	if got := envEntries(map[string]string{"B": "2", "A": "1"}); strings.Join(got, ",") != "A=1,B=2" {
		t.Fatalf("envEntries = %q", got)
	}
}
