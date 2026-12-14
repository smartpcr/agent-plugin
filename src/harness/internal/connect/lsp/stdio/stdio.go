// Package stdio is lsp.stdio (DH-D-CONNECT-5, C193): language servers run as
// stdio children through world/subprocess under a sandbox helper plan, with the
// package's own Content-Length framing and handshake. Each configured server is
// one lsp.Provider; it keeps one lsp.Client, and so one process, per execution
// world and workspace root.
package stdio

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remoteexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Name is the component's catalogue name.
const Name = "lsp.stdio"

// HelperKind is the sandbox helper kind of a language server.
const HelperKind = "lsp"

// Defaults of ServerConfig (§6.2 Config).
const (
	DefaultMaxMessageBytes  = 16_000_000
	DefaultMaxStderrBytes   = 1_000_000
	DefaultMaxDocumentBytes = 4_000_000
	DefaultMaxConcurrent    = 4
	DefaultIdleTimeout      = 10 * time.Minute
	DefaultShutdownTimeout  = 5 * time.Second
	DefaultKillGrace        = 2 * time.Second
)

// Config is lsp.stdio's configuration: the servers, by provider id.
type Config struct {
	Servers map[string]ServerConfig `json:"servers,omitempty"`
}

// ServerConfig is one language server.
type ServerConfig struct {
	// Command is the program, found on the server environment's PATH when not
	// absolute; Args follow it.
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	// ExtensionToLanguage maps each extension the server answers (".go") to the
	// language id didOpen sends ("go").
	ExtensionToLanguage   map[string]string `json:"extensionToLanguage"`
	InitializationOptions json.RawMessage   `json:"initializationOptions,omitempty"`
	// Configuration answers workspace/configuration by dotted section.
	Configuration map[string]any `json:"configuration,omitempty"`
	WriteRoots    []string       `json:"writeRoots,omitempty"`
	// Network is allowed unless set false.
	Network          *bool         `json:"network,omitempty"`
	MaxMessageBytes  int64         `json:"maxMessageBytes,omitempty"`
	MaxStderrBytes   int           `json:"maxStderrBytes,omitempty"`
	MaxDocumentBytes int           `json:"maxDocumentBytes,omitempty"`
	MaxConcurrent    int           `json:"maxConcurrent,omitempty"`
	IdleTimeout      time.Duration `json:"idleTimeout,omitempty"`
	ShutdownTimeout  time.Duration `json:"shutdownTimeout,omitempty"`
	KillGrace        time.Duration `json:"killGrace,omitempty"`
}

func (s ServerConfig) withDefaults() ServerConfig {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	if s.MaxMessageBytes <= 0 {
		s.MaxMessageBytes = DefaultMaxMessageBytes
	}
	def(&s.MaxStderrBytes, DefaultMaxStderrBytes)
	def(&s.MaxDocumentBytes, DefaultMaxDocumentBytes)
	def(&s.MaxConcurrent, DefaultMaxConcurrent)
	for _, d := range []struct {
		v *time.Duration
		d time.Duration
	}{{&s.IdleTimeout, DefaultIdleTimeout}, {&s.ShutdownTimeout, DefaultShutdownTimeout}, {&s.KillGrace, DefaultKillGrace}} {
		if *d.v <= 0 {
			*d.v = d.d
		}
	}
	return s
}

// Validate refuses a server without a command or extensions.
func (c Config) Validate() error {
	for id, s := range c.Servers {
		if strings.TrimSpace(s.Command) == "" || len(s.ExtensionToLanguage) == 0 {
			return herr.Newf(lsp.ReasonSpawnFailed, "lsp.stdio server %q needs a command and extensionToLanguage", id)
		}
	}
	return nil
}

// Planner is the sandbox plan of one server start.
type Planner func(ctx context.Context, s ServerConfig, argv []string) (sandbox.Launch, error)

// SandboxPlanner asks r for a helper policy (read-only plus the write roots,
// the network unless refused) and seam for its confining plan. A missing r or
// seam refuses the start; nothing falls back to an unconfined plan.
func SandboxPlanner(r sandbox.Resolver, seam sandbox.Service) Planner {
	return func(ctx context.Context, s ServerConfig, argv []string) (sandbox.Launch, error) {
		if r == nil || seam == nil {
			return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox resolver and seam are mounted, so a language server cannot start")
		}
		p, err := r.ForHelper(ctx, sandbox.HelperRequest{Kind: HelperKind, WriteRoots: s.WriteRoots, Network: s.Network == nil || *s.Network})
		if err != nil {
			return sandbox.Launch{}, err
		}
		return seam.Prepare(ctx, p, argv)
	}
}

// Process is a started server as the provider stops it.
type Process interface {
	Exited() <-chan struct{}
	StopTree(ctx context.Context, grace time.Duration) error
}

// Starter starts a server's process in a world.
type Starter func(ctx context.Context, s subprocess.Spec) (Process, error)

// World is the execution world a server runs in (DH-ADR-CONNECT-7: one process
// per provider, world and workspace root).
type World struct {
	// ID names the world; "" is the host's own world.
	ID string
	// Start starts a server there: the world's own process starter, which
	// decides what it can carry.
	Start Starter
}

// Local says the world is the host's: the server's program and environment are
// resolved here, and initialize carries the host's process id.
func (w World) Local() bool { return w.ID == "" }

// LocalWorld is the host's world, whose servers start through subprocess.Start.
func LocalWorld() World {
	return World{Start: func(ctx context.Context, s subprocess.Spec) (Process, error) {
		p, err := subprocess.Start(ctx, s)
		if err != nil {
			return nil, err
		}
		return p, nil
	}}
}

// WorldOf is world id whose servers start through start, the process starter
// that world's shells use (remoteexec.Start in the ssh world).
func WorldOf(id string, start shellexec.Starter) World {
	return World{ID: id, Start: func(ctx context.Context, s subprocess.Spec) (Process, error) {
		p, err := start(ctx, s)
		if err != nil {
			return nil, err
		}
		w := &waited{Process: p, done: make(chan struct{})}
		go func() {
			defer close(w.done)
			_ = p.Wait() //lint:ignore errdiscard the provider sees the end, not its status
		}()
		return w, nil
	}}
}

// waited is a shellexec.Process whose end, reported only by Wait, closes done.
type waited struct {
	shellexec.Process
	done chan struct{}
}

func (w *waited) Exited() <-chan struct{} { return w.done }

// Options are what a Provider needs beyond its configuration.
type Options struct {
	// Life bounds every server process: they are stopped when it ends.
	Life context.Context
	Plan Planner
	// World is the session's execution world at a query; nil is LocalWorld.
	World func() World
	Clock lsp.Clock // nil is the real clock
}

// Provider is one configured server as an lsp.Provider.
type Provider struct {
	id  string
	cfg ServerConfig
	o   Options

	mu      sync.Mutex
	clients map[string]*lsp.Client
	closed  bool
}

// NewProvider returns the provider of server id; it starts nothing.
func NewProvider(id string, cfg ServerConfig, o Options) *Provider {
	if o.Life == nil {
		o.Life = context.Background()
	}
	if o.World == nil {
		o.World = LocalWorld
	}
	return &Provider{id: id, cfg: cfg.withDefaults(), o: o, clients: map[string]*lsp.Client{}}
}

func (p *Provider) ID() string                    { return p.id }
func (p *Provider) Extensions() map[string]string { return maps.Clone(p.cfg.ExtensionToLanguage) }

// Query answers q on the server of the current world and q.Root, starting it
// when none runs.
func (p *Provider) Query(ctx context.Context, q lsp.Query) (lsp.Result, error) {
	if q.Root == "" {
		return lsp.Result{}, herr.New(lsp.ReasonWorkspaceRequired, "a language server needs a workspace root")
	}
	if len(q.Text) > p.cfg.MaxDocumentBytes {
		return lsp.Result{}, herr.Newf(lsp.ReasonMessageTooLarge, "the document is %d bytes, over the %d-byte cap", len(q.Text), p.cfg.MaxDocumentBytes)
	}
	c, err := p.client(p.o.World(), q.Root)
	if err != nil {
		return lsp.Result{}, err
	}
	return c.Query(ctx, q)
}

func (p *Provider) client(w World, root string) (*lsp.Client, error) {
	root = filepath.Clean(root)
	if w.Start == nil {
		return nil, herr.Newf(lsp.ReasonUnavailable, "language server %s: world %q has no process starter", p.id, w.ID)
	}
	key := w.ID + "\x00" + root
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, herr.New(lsp.ReasonUnavailable, "the language server provider is closed")
	}
	c := p.clients[key]
	if c == nil {
		c = lsp.NewClient(lsp.ClientOptions{
			Languages: p.cfg.ExtensionToLanguage, Dial: p.dialer(w, root),
			MaxConcurrent: p.cfg.MaxConcurrent, IdleTimeout: p.cfg.IdleTimeout, Clock: p.o.Clock,
		})
		p.clients[key] = c
	}
	return c, nil
}

// Status counts the live server processes.
func (p *Provider) Status() lsp.ProviderStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := lsp.ProviderStatus{ID: p.id, Extensions: slices.Sorted(maps.Keys(p.cfg.ExtensionToLanguage))}
	for _, c := range p.clients {
		if c.Running() {
			st.Running++
		}
	}
	return st
}

// Close stops every server and refuses later queries.
func (p *Provider) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	clients := slices.Collect(maps.Values(p.clients))
	p.mu.Unlock()
	var errs []error
	for _, c := range clients {
		if err := c.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// dialer starts the server for root in world w under the provider's life and
// completes the handshake within the dial context. Only the host's world
// resolves the program and environment here; another world gets the command
// and the configured entries, for its own PATH and environment.
func (p *Provider) dialer(w World, root string) lsp.Dialer {
	return func(ctx context.Context, on lsp.Notifications) (lsp.Conn, error) {
		who := "language server " + p.id
		if !w.Local() {
			who += " in world " + w.ID
		}
		env, prog := envEntries(p.cfg.Env), p.cfg.Command
		if w.Local() {
			env = subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: env})
			var err error
			if prog, err = subprocess.Lookup(p.cfg.Command, env); err != nil {
				return nil, herr.Wrap(lsp.ReasonSpawnFailed, err, who)
			}
		}
		argv := append([]string{prog}, p.cfg.Args...)
		if p.o.Plan == nil {
			return nil, herr.New(lsp.ReasonSpawnFailed, "no sandbox plan is configured for "+who)
		}
		launch, err := p.o.Plan(ctx, p.cfg, argv)
		if err != nil {
			return nil, herr.Wrap(lsp.ReasonSpawnFailed, err, who+": sandbox")
		}
		inR, inW, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		outR, outW, err := os.Pipe()
		if err != nil {
			inR.Close()
			inW.Close()
			return nil, err
		}
		stderr := subprocess.NewCollector(subprocess.CollectOptions{TailBytes: p.cfg.MaxStderrBytes})
		proc, err := w.Start(p.o.Life, subprocess.Spec{
			Argv: argv, Dir: root, Env: env, Stdin: inR, Stdout: outW, Stderr: stderr,
			Grace: p.cfg.KillGrace, Launch: launch,
		})
		inR.Close()
		outW.Close()
		if err != nil {
			inW.Close()
			outR.Close()
			return nil, herr.Wrap(lsp.ReasonSpawnFailed, err, who)
		}
		c := newConn(outR, inW, p.cfg.MaxMessageBytes, on, p.answer(root))
		c.tail = func() string { b, _ := stderr.Since(0); return string(b) }
		// The polite stop is bounded by ShutdownTimeout even when the server
		// stopped reading; the tree stop then runs whatever ctx is left, as
		// ending the server is not the caller's to cancel.
		c.stop = func(ctx context.Context) error {
			p.shutdown(ctx, c, proc)
			c.halt()
			err := proc.StopTree(context.WithoutCancel(ctx), p.cfg.KillGrace)
			inW.Close()
			outR.Close()
			return err
		}
		if err := handshake(ctx, c, root, p.cfg.InitializationOptions, w.Local()); err != nil {
			_ = c.Close(context.WithoutCancel(ctx))
			return nil, err
		}
		return c, nil
	}
}

// shutdown asks the server to leave (shutdown, then exit) and waits for it, all
// within ShutdownTimeout; the caller then stops whatever is left.
func (p *Provider) shutdown(ctx context.Context, c *conn, proc Process) {
	select {
	case <-proc.Exited():
		return
	default:
	}
	sctx, cancel := context.WithTimeout(ctx, p.cfg.ShutdownTimeout)
	defer cancel()
	if _, err := c.Call(sctx, "shutdown", nil); err == nil {
		_ = c.Notify(sctx, "exit", nil)
	}
	select {
	case <-proc.Exited():
	case <-sctx.Done():
	}
}

func envEntries(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		out = append(out, k+"="+env[k])
	}
	return out
}

// handshake is initialize and initialized. The process id is the host's in the
// host's own world and null in another, where the host's id names nothing.
func handshake(ctx context.Context, c *conn, root string, initOptions json.RawMessage, local bool) error {
	var pid any
	if local {
		pid = os.Getpid()
	}
	params := map[string]any{
		"processId":  pid,
		"clientInfo": map[string]string{"name": "dsh"},
		"rootUri":    lsp.FileURI(root),
		"workspaceFolders": []map[string]string{
			{"uri": lsp.FileURI(root), "name": filepath.Base(root)},
		},
		"capabilities": map[string]any{
			"general": map[string]any{"positionEncodings": []string{"utf-16"}},
			"textDocument": map[string]any{
				"synchronization":    map[string]any{},
				"definition":         map[string]any{"linkSupport": true},
				"implementation":     map[string]any{"linkSupport": true},
				"references":         map[string]any{},
				"hover":              map[string]any{"contentFormat": []string{"markdown", "plaintext"}},
				"documentSymbol":     map[string]any{"hierarchicalDocumentSymbolSupport": true},
				"publishDiagnostics": map[string]any{"versionSupport": true},
			},
			"workspace": map[string]any{"configuration": true, "workspaceFolders": true, "symbol": map[string]any{}, "applyEdit": false},
			"window":    map[string]any{"workDoneProgress": true},
		},
	}
	if len(initOptions) > 0 {
		params["initializationOptions"] = initOptions
	}
	raw, err := c.Call(ctx, "initialize", params)
	if err != nil {
		return err
	}
	var res struct {
		Capabilities struct {
			TextDocumentSync json.RawMessage `json:"textDocumentSync"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return herr.Wrap(lsp.ReasonMalformedResponse, err, "initialize")
	}
	c.openClose = openClose(res.Capabilities.TextDocumentSync)
	return c.Notify(ctx, "initialized", map[string]any{})
}

// openClose reads textDocumentSync: a kind above None, or openClose set.
func openClose(raw json.RawMessage) bool {
	var kind int
	if json.Unmarshal(raw, &kind) == nil {
		return kind > 0
	}
	var o struct {
		OpenClose bool `json:"openClose"`
	}
	return json.Unmarshal(raw, &o) == nil && o.OpenClose
}

// answer serves the requests a server makes: configuration from the server's
// configuration, the workspace folder, and acknowledgements. An edit is refused:
// the surface is read-only.
func (p *Provider) answer(root string) Answerer {
	return func(method string, params json.RawMessage) (any, *rpcError) {
		switch method {
		case "workspace/configuration":
			var in struct {
				Items []struct {
					Section string `json:"section"`
				} `json:"items"`
			}
			_ = json.Unmarshal(params, &in)
			out := make([]any, len(in.Items))
			for i, it := range in.Items {
				out[i] = section(p.cfg.Configuration, it.Section)
			}
			return out, nil
		case "workspace/applyEdit":
			return map[string]any{"applied": false, "failureReason": "dsh language servers are read-only"}, nil
		case "workspace/workspaceFolders":
			return []map[string]string{{"uri": lsp.FileURI(root), "name": filepath.Base(root)}}, nil
		case "client/registerCapability", "client/unregisterCapability", "window/workDoneProgress/create", "window/showMessageRequest":
			return nil, nil
		}
		return nil, &rpcError{Code: methodNotFound, Message: "dsh does not serve " + method}
	}
}

// section is the value at a dotted path of cfg; "" is the whole map.
func section(cfg map[string]any, path string) any {
	var v any = cfg
	if path == "" {
		return v
	}
	for part := range strings.SplitSeq(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[part]
	}
	return v
}

// Component is lsp.stdio: one Provider per configured server, registered into
// lsp.service and closed with the component.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	svc, err := lsp.Key.Get(ctx)
	if err != nil {
		return err
	}
	plan := func(c context.Context, s ServerConfig, argv []string) (sandbox.Launch, error) {
		r, _ := sandbox.ResolverKey.Lookup(ctx)
		seam, _ := sandbox.ServiceKey.Lookup(ctx)
		return SandboxPlanner(r, seam)(c, s, argv)
	}
	for _, id := range slices.Sorted(maps.Keys(cfg.Servers)) {
		prov := NewProvider(id, cfg.Servers[id], Options{Life: ctx.Lifetime(), Plan: plan, World: func() World { return sessionWorld(ctx) }})
		if err := svc.Register(prov); err != nil {
			return err
		}
		if _, err := ctx.Effect("lsp.stdio."+id, func() (cordis.Disposer, error) {
			return func() error {
				svc.Unregister(id)
				return prov.Close(context.Background())
			}, nil
		}); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(lsp.Key.Name()))

// sessionWorld is the world the composition mounted: the ssh world while its
// connection is provided, whose servers start on the remote host through the
// starter its shells use (remoteexec.Start), else the host's. That starter
// decides what it carries: today it refuses standard input, which a language
// server speaks over, so a server there is refused rather than started on this
// host against a remote path.
func sessionWorld(ctx *cordis.Context) World {
	c, ok := remotefs.ConnectionKey.Lookup(ctx)
	if !ok || c == nil {
		return LocalWorld()
	}
	name := c.Config().Name
	if name == "" {
		name = c.Config().Host
	}
	return WorldOf("ssh:"+name, remoteexec.Start(c))
}

// Item is the lsp.stdio catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
