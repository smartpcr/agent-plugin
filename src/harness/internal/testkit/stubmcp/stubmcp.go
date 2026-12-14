// Package stubmcp is the service:stub-mcp fixture: an MCP server with an echo
// tool, optionally many more tools, prompt templates and a resource, reachable in-process
// over pipes, over HTTP, or as a real stdio child (cmd/stub-mcp, built by Build).
// Its browser recipe (C241, Options.Browser) adds Playwright-MCP-shaped browser
// tools over a fixture Site, for x.browser.mcp's conformance tests.
//
// It is built through connect/mcp/conn, the only package that may import the MCP
// library, so it exercises the same wire code the harness uses.
package stubmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// Package is the import path of the stub's program, for Build.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp/cmd/stub-mcp"

// Instructions is what the stub announces in its handshake unless overridden.
const Instructions = "Use echo to repeat text."

// BrokenPromptError is the error the prompt broken answers every render with.
const BrokenPromptError = "stub: the broken prompt cannot be rendered"

// EchoSchema is the input schema of the echo tool.
const EchoSchema = `{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`

// Options configure the stub. The zero value serves echo, the prompts greet(who),
// review(file, optional focus) and broken (which always errors), one resource,
// and never crashes.
type Options struct {
	Name         string // server name; empty is "stub"
	Instructions string // empty is Instructions
	// Tools adds that many extra tools, tool_000 .. tool_NNN, each answering with
	// its own name: the large-tool-set configuration.
	Tools int
	// ToolsFile names a file, resolved against the working directory, of more
	// tools, one name per line, each answering with its name: a bundled asset.
	// The program reads it into Named; a file it cannot read ends it.
	ToolsFile string
	Named     []string
	// CrashFrom, when positive, makes the CrashFrom-th tool call and every later
	// one call Crash instead of answering. Calls are counted in CountFile when it
	// is set, so the count survives restarts of the stub's process.
	CrashFrom int
	CountFile string
	// CrashOnce names a tool, a computer recipe tool too, whose first call
	// calls Crash instead of answering; later calls answer. With CountFile set
	// its calls are counted in CountFile+".once", so a restarted stub answers.
	CrashOnce string
	// Crash is what a crashing call does; the program exits the process. Nil
	// makes the call hang until its context ends.
	Crash func()
	// Computer, when set, adds the computer-use recipe and names the server
	// cua-driver at the recipe's version.
	Computer *Computer
	// Browser, when set, adds the browser recipe's tools (BrowserTools), shaped
	// as Playwright MCP's; the program takes it from Playwright MCP's own
	// --browser option. Proxy is the forward proxy every page request goes
	// through (--proxy-server), none when empty. IgnoreHTTPSErrors accepts any
	// certificate, as Playwright MCP's --ignore-https-errors does. ProxyBypass
	// is Playwright MCP's --proxy-bypass: like Chrome's own default, loopback
	// hosts are fetched directly, not through Proxy, unless it holds
	// <-loopback>.
	Browser           string
	Proxy             string
	ProxyBypass       string
	IgnoreHTTPSErrors bool
	// StallAfter, when set, names a browser tool from whose first call on every
	// later browser tool call hangs until its context ends: a server that stops
	// answering mid-session.
	StallAfter string
}

// Flags renders o as the program's command-line arguments.
func (o Options) Flags() []string {
	var f []string
	if o.Tools > 0 {
		f = append(f, "-tools", strconv.Itoa(o.Tools))
	}
	if o.ToolsFile != "" {
		f = append(f, "-tools-file", o.ToolsFile)
	}
	if o.CrashFrom > 0 {
		f = append(f, "-crash-from", strconv.Itoa(o.CrashFrom))
	}
	if o.CountFile != "" {
		f = append(f, "-count-file", o.CountFile)
	}
	if o.CrashOnce != "" {
		f = append(f, "-crash-once", o.CrashOnce)
	}
	if o.Computer != nil {
		// The program serves the default recipe, less what Omit drops.
		f = append(f, "-computer")
		if len(o.Computer.Omit) > 0 {
			f = append(f, "-computer-omit", strings.Join(o.Computer.Omit, ","))
		}
	}
	if o.Browser != "" {
		f = append(f, "--browser", o.Browser)
	}
	if o.Proxy != "" {
		f = append(f, "--proxy-server", o.Proxy)
	}
	if o.ProxyBypass != "" {
		f = append(f, "--proxy-bypass", o.ProxyBypass)
	}
	if o.IgnoreHTTPSErrors {
		f = append(f, "--ignore-https-errors")
	}
	if o.StallAfter != "" {
		f = append(f, "-stall-after", o.StallAfter)
	}
	return f
}

// New builds the stub server.
func New(o Options) *conn.Server {
	name, version := o.Name, "1.0.0"
	if o.Computer != nil {
		version = o.Computer.Version
		if version == "" {
			version = ComputerVersion
		}
		if name == "" {
			name = "cua-driver"
		}
	}
	if name == "" {
		name = "stub"
	}
	instr := o.Instructions
	if instr == "" {
		instr = Instructions
	}
	srv := conn.NewServer(name, version, instr)
	crash := func(ctx context.Context) bool {
		if o.Crash != nil {
			o.Crash()
		}
		<-ctx.Done()
		return true
	}
	once := &counter{}
	if o.CountFile != "" {
		once.file = o.CountFile + ".once"
	}
	crashedOnce := func(ctx context.Context, tool string) bool {
		return tool == o.CrashOnce && once.next() == 1 && crash(ctx)
	}
	if o.Computer != nil {
		addComputer(srv, o.Computer, crashedOnce)
	}
	c := &counter{file: o.CountFile}
	crashed := func(ctx context.Context, tool string) bool {
		if crashedOnce(ctx, tool) {
			return true
		}
		return o.CrashFrom > 0 && c.next() >= o.CrashFrom && crash(ctx)
	}
	srv.AddTool(conn.Tool{Name: "echo", Description: "Repeats text.", InputSchema: json.RawMessage(EchoSchema)},
		func(ctx context.Context, args json.RawMessage) (conn.Result, error) {
			if crashed(ctx, "echo") {
				return conn.Result{}, ctx.Err()
			}
			var in struct{ Text string }
			if err := json.Unmarshal(args, &in); err != nil {
				return conn.Result{}, err
			}
			return conn.Result{Blocks: []conn.Block{{Type: "text", Text: in.Text}}}, nil
		})
	names := slices.Clone(o.Named)
	for i := range o.Tools {
		names = append(names, fmt.Sprintf("tool_%03d", i))
	}
	for _, tn := range names {
		srv.AddTool(conn.Tool{Name: tn, Description: "Stub tool " + tn + ".", InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(ctx context.Context, _ json.RawMessage) (conn.Result, error) {
				if crashed(ctx, tn) {
					return conn.Result{}, ctx.Err()
				}
				return conn.Result{Blocks: []conn.Block{{Type: "text", Text: tn}}}, nil
			})
	}
	srv.AddPrompt(conn.Prompt{Name: "greet", Description: "Greets someone.", Arguments: []conn.PromptArgument{{Name: "who", Required: true}}},
		func(_ context.Context, args map[string]string) ([]conn.PromptMessage, error) {
			return []conn.PromptMessage{{Role: "user", Block: conn.Block{Type: "text", Text: "Hello, " + args["who"] + "."}}}, nil
		})
	srv.AddPrompt(conn.Prompt{Name: "review", Description: "Reviews a file.", Arguments: []conn.PromptArgument{
		{Name: "file", Description: "The file to review.", Required: true},
		{Name: "focus", Description: "What to look at first."}}},
		func(_ context.Context, args map[string]string) ([]conn.PromptMessage, error) {
			text := "Review " + args["file"] + "."
			if f := args["focus"]; f != "" {
				text += " Focus on " + f + "."
			}
			return []conn.PromptMessage{{Role: "user", Block: conn.Block{Type: "text", Text: text}}}, nil
		})
	srv.AddPrompt(conn.Prompt{Name: "broken", Description: "Always fails to render."},
		func(context.Context, map[string]string) ([]conn.PromptMessage, error) {
			return nil, errors.New(BrokenPromptError)
		})
	srv.AddResource(conn.Resource{URI: "stub://readme", Name: "readme", MIMEType: "text/plain"},
		func(_ context.Context, uri string) ([]conn.Block, error) {
			return []conn.Block{{Type: "text", URI: uri, MIMEType: "text/plain", Text: "stub readme"}}, nil
		})
	if o.Browser != "" {
		addBrowser(srv, o)
	}
	return srv
}

// counter counts tool calls, in a file when one is named.
type counter struct {
	mu   sync.Mutex
	n    int
	file string
}

func (c *counter) next() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == "" {
		c.n++
		return c.n
	}
	b, _ := os.ReadFile(c.file)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	n++
	_ = os.WriteFile(c.file, []byte(strconv.Itoa(n)), 0o600)
	return n
}

// Pipe serves the stub in-process and returns the stdio Spec a client dials. The
// server stops when the test ends.
func Pipe(t testing.TB, o Options) conn.Spec {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	srv := New(o)
	go func() {
		defer close(served)
		_ = srv.Serve(ctx, c2sR, s2cW)
		_ = s2cW.Close()
	}()
	t.Cleanup(func() {
		cancel()
		_ = c2sW.Close()
		_ = s2cW.Close()
		<-served
	})
	return conn.Spec{Stdio: &conn.Stdio{In: s2cR, Out: c2sW}}
}

// HTTP serves the stub over streamable HTTP and returns the Spec a client dials,
// carrying the test server's client. The server closes when the test ends.
func HTTP(t testing.TB, o Options) conn.Spec {
	t.Helper()
	hs := httptest.NewServer(New(o).HTTPHandler())
	t.Cleanup(hs.Close)
	return conn.Spec{HTTP: &conn.HTTP{URL: hs.URL, Client: hs.Client()}}
}

// HTTPOAuth serves the stub over streamable HTTP as an OAuth-protected resource
// (C241). A request whose Authorization header does not carry a bearer token
// that valid accepts is answered 401, with a WWW-Authenticate challenge naming
// issuer, and never reaches the stub. The returned Spec carries the test
// server's plain client. A caller puts its own token-adding transport in front
// of that client's transport.
func HTTPOAuth(t testing.TB, o Options, issuer string, valid func(token string) bool) conn.Spec {
	t.Helper()
	inner := New(o).HTTPHandler()
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" || !valid(tok) {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error="invalid_token", authorization_uri=%q`, issuer))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(hs.Close)
	return conn.Spec{HTTP: &conn.HTTP{URL: hs.URL, Client: hs.Client()}}
}

// Build compiles the stub's program and returns its absolute path. Run it with
// Options.Flags; it serves on its standard input and output.
func Build(t testing.TB) string {
	t.Helper()
	return launcher.Build(t, ".", Package)
}
