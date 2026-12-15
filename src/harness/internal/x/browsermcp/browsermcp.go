// Package browsermcp is x.browser.mcp (DH-D-XCUA-3, C205): an operator with Node
// swaps Playwright MCP or Chrome DevTools MCP into the browser seam's one
// provider slot, and the model's tools do not change.
//
// One adapter, two recipes. Per session the provider starts one server process
// in a private MCP fleet (scope agent, expose none: nothing is bridged to the
// model) whose arguments the recipe builds from config, and maps each
// browser.Browser method to one server tool. The server, not the harness,
// starts the browser, so the adapter cannot pause a request; it meets the
// navigation guard through a loopback forward proxy it owns for that session,
// which the browser is pointed at, which asks the guard about every request and
// sends what it allows through egress under a per-origin sharing permit
// (proxy.go). An https request arrives in a CONNECT tunnel whose TLS ends at
// the guard proxy, which presents its own per-host certificate (the recipe
// tells the browser to ignore certificate errors, which only this proxy can
// cause) and sends the request through egress, which checks the upstream
// site's real certificate. Launch mode only.
package browsermcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Config is x.browser.mcp's configuration (x-cua-browser-voice.md §6.2).
type Config struct {
	// Recipe is playwright or chrome-devtools; required.
	Recipe string `json:"recipe"`
	// Command and Args start the server; unset, node on PATH runs ServerEntry.
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	// ServerEntry is the installed server's entry file, run by node.
	ServerEntry string `json:"serverEntry,omitempty"`
	// Headless runs the browser without a window (true when unset).
	Headless *bool `json:"headless,omitempty"`
	// ExecutablePath is the browser the server starts; unset, its own choice.
	ExecutablePath string `json:"executablePath,omitempty"`
	// CallTimeout bounds one tool call (the fleet's default when zero).
	CallTimeout time.Duration `json:"callTimeout,omitempty"`
	// AllowPrivateAddresses lets the guard proxy connect to a private or loopback
	// address a site's name resolves to; set it with browser.service's own.
	AllowPrivateAddresses bool `json:"allowPrivateAddresses,omitempty"`
}

type configJSON Config

// MarshalJSON writes the fields as schema.Marshal does.
func (c Config) MarshalJSON() ([]byte, error) { return schema.Marshal(configJSON(c)) }

// UnmarshalJSON decodes strictly.
func (c *Config) UnmarshalJSON(b []byte) error { return schema.Unmarshal(b, (*configJSON)(c)) }

// Validate refuses an unknown recipe and a negative timeout.
func (c Config) Validate() error {
	if _, ok := recipes[c.Recipe]; !ok {
		return fmt.Errorf("x.browser.mcp: recipe %q is not one of %s", c.Recipe, strings.Join(RecipeNames(), ", "))
	}
	if c.CallTimeout < 0 {
		return fmt.Errorf("x.browser.mcp: callTimeout %v is negative", c.CallTimeout)
	}
	return nil
}

func (c Config) headless() bool { return c.Headless == nil || *c.Headless }

// recipe is what differs between the two servers: their arguments, the
// inherited variables they must not see, what to install, and their tools.
type recipe struct {
	name string
	// install names what the operator installs, with the Node range.
	install string
	// args builds the launch arguments after the program and its entry; proxy
	// is the session's guard proxy.
	args func(c Config, proxy string) []string
	// dropEnv is a prefix of inherited variables the child must not see.
	dropEnv string
	dialect dialect
}

var recipes = map[string]recipe{
	playwright.name:     playwright,
	chromeDevTools.name: chromeDevTools,
}

// RecipeNames lists the recipes, sorted.
func RecipeNames() []string {
	var names []string
	for n := range recipes {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// Options configure a Provider.
type Options struct {
	Config Config
	// Launch is each server's sandbox plan; zero is an unconfined untrusted
	// plan, since the server loads pages the model chooses.
	Launch sandbox.Launch
	// Secrets names the host variables scrubbed from the child's environment.
	Secrets subprocess.SecretNames
	// Environ is the environment the program is looked up in (os.Environ when nil).
	Environ []string
	// WorkDir resolves a session's working directory, where its server is
	// started (DH-LIB-PLAYWRIGHTMCP-R3); an error refuses the Open, so no server
	// starts elsewhere. Nil starts servers in the host's directory (tests).
	WorkDir func(agent.Ref) (string, error)
	// Egress sends what the guard proxy allows, under a permit from Permits for
	// each origin; both are required.
	Egress  *egress.Service
	Permits Permits
	// DialGuard refuses the addresses a site's name resolves to at connect time
	// (egress.DenyPrivate unless the browser seam allows private addresses);
	// nil allows every address, which also lets the egress proxy names apply.
	DialGuard egress.Guard
}

// PermitKind is the sharing kind of what the guard proxy sends: the per-origin
// web-fetch kind, so the browser reaches only origins the operator opted in.
const PermitKind = string(sharing.WebFetch)

// Permits hands out the egress permit for one origin ("https://example.com")
// and the function that releases it.
type Permits func(ctx context.Context, origin string) (egress.Permit, func(), error)

// GatePermits is the production permit source: a per-origin web-fetch permit
// from the sharing gate, owned by owner (the component's lifetime).
func GatePermits(g *sharing.Gate, owner context.Context) Permits {
	return func(_ context.Context, origin string) (egress.Permit, func(), error) {
		p, err := g.PermitTo(owner, sharing.WebFetch, origin)
		if err != nil {
			return nil, nil, err
		}
		return p, p.Release, nil
	}
}

// Provider is the browser.Provider of one recipe.
type Provider struct {
	o     Options
	r     recipe
	fleet *fleet.Fleet
	n     atomic.Int64
	// remove stops one server (the fleet's Remove; a test makes it fail).
	remove func(ctx context.Context, name string) error

	mu sync.Mutex
	// stranded are the sessions of a failed Open whose stop is unconfirmed;
	// the provider still owns them, and the next Open and Close retry them.
	stranded []*session
}

var _ browser.Provider = (*Provider)(nil)

// New validates o and returns its recipe's provider. It starts nothing.
func New(o Options) (*Provider, error) {
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	if o.Egress == nil || o.Permits == nil {
		return nil, errors.New("x.browser.mcp: an egress service and a permit source are required")
	}
	if !o.Launch.Valid() {
		o.Launch = sandbox.Untrusted("x.browser.mcp: the browser server loads pages the model chooses")
	}
	p := &Provider{o: o, r: recipes[o.Config.Recipe], fleet: fleet.New(fleet.Options{})}
	p.remove = p.fleet.Remove
	return p, nil
}

// Info names the provider after its recipe. The server's version is known only
// once one has started: each session's browser reports its own
// (browser.Versioned), and the seam records that.
func (p *Provider) Info() browser.Info { return browser.Info{Name: p.r.name} }

// Check finds the program before any session depends on it: nil, or the
// browser/unavailable error naming what to install (DH-LIB-PLAYWRIGHTMCP-R4).
func (p *Provider) Check() error {
	_, err := p.program()
	return err
}

// program is the server's program and the arguments before the recipe's.
func (p *Provider) program() ([]string, error) {
	c := p.o.Config
	cmd, args := c.Command, slices.Clone(c.Args)
	if cmd == "" {
		if c.ServerEntry == "" {
			return nil, browser.Unavailable(fmt.Sprintf("x.browser.mcp sets neither command nor serverEntry; install %s and set serverEntry to its entry file", p.r.install))
		}
		cmd, args = "node", append([]string{c.ServerEntry}, args...)
	}
	env := p.o.Environ
	if env == nil {
		env = os.Environ()
	}
	path, err := subprocess.Lookup(cmd, subprocess.Env(env))
	if err != nil {
		return nil, browser.Unavailable(fmt.Sprintf("%s was not found (%v); install %s", cmd, err, p.r.install))
	}
	return append([]string{path}, args...), nil
}

// Open starts the session's server behind a fresh guard proxy and checks its
// tool list. On an error nothing is left running, or the error says what could
// not be confirmed stopped, and the provider keeps it to retry (Close).
func (p *Provider) Open(ctx context.Context, req browser.OpenRequest) (browser.Browser, error) {
	_ = p.retry(ctx)
	if req.Mode == browser.ModeAttach {
		return nil, browser.Unavailable("the " + p.r.name + " recipe offers launch mode only; attach mode is not offered through a Node server")
	}
	prog, err := p.program()
	if err != nil {
		return nil, err
	}
	dir := ""
	if p.o.WorkDir != nil {
		if dir, err = p.o.WorkDir(req.Session); err != nil {
			return nil, browser.Unavailable(fmt.Sprintf("the %s server starts in the session's working directory, which is not available: %v", p.r.name, err))
		}
	}
	px, err := startProxy(req.Guard, p.o)
	if err != nil {
		return nil, fmt.Errorf("x.browser.mcp: guard proxy: %w", err)
	}
	e := fleet.Entry{
		Name:        fmt.Sprintf("browser-%d", p.n.Add(1)),
		Argv:        append(prog, p.r.args(p.o.Config, px.URL())...),
		Secrets:     dropPrefix{prefix: p.r.dropEnv, inner: p.o.Secrets},
		Launch:      p.o.Launch,
		CallTimeout: p.o.Config.CallTimeout,
		Dir:         dir,
	}
	s := &session{p: p, d: p.r.dialect, name: e.Name, px: px, tabs: []string{"t1"}, active: "t1", next: 2}
	if err := p.fleet.Add(ctx, e); err != nil {
		return nil, p.abandon(ctx, s, fmt.Sprintf("the %s server did not start: %v", p.r.name, err))
	}
	if miss := p.r.dialect.missing(p.fleet.Tools(e.Name)); len(miss) > 0 {
		return nil, p.abandon(ctx, s, fmt.Sprintf("the %s server lacks the tools %s the adapter maps to; install %s", p.r.name, strings.Join(miss, ", "), p.r.install))
	}
	if sess := p.fleet.Session(e.Name); sess != nil {
		s.version = sess.Server().Version
	}
	return s, nil
}

// abandon stops the session of a failed Open and returns the unavailable error
// why. A stop it cannot confirm is added to the error and kept for a retry.
func (p *Provider) abandon(ctx context.Context, s *session, why string) error {
	if err := s.stop(context.WithoutCancel(ctx)); err != nil {
		p.mu.Lock()
		p.stranded = append(p.stranded, s)
		p.mu.Unlock()
		why += fmt.Sprintf("; stopping it was not confirmed (%v), and the provider retries it", err)
	}
	return browser.Unavailable(why)
}

// retry stops the stranded sessions again, keeping those still unconfirmed.
func (p *Provider) retry(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	kept := p.stranded[:0]
	for _, s := range p.stranded {
		if err := s.stop(ctx); err != nil {
			errs = append(errs, err)
			kept = append(kept, s)
		}
	}
	p.stranded = kept
	return errors.Join(errs...)
}

// Close stops what the provider still owns: the servers of failed Opens whose
// stop was unconfirmed, then any server left in its fleet. An error names what
// is still unconfirmed; a later Close retries it.
func (p *Provider) Close(ctx context.Context) error {
	return errors.Join(p.retry(ctx), p.fleet.Close(ctx))
}

// Running is how many session servers are running now, those whose stop is
// unconfirmed included.
func (p *Provider) Running() int { return len(p.fleet.Names()) }

// dropPrefix scrubs every inherited name with prefix (DH-LIB-PLAYWRIGHTMCP-R2)
// besides what inner scrubs.
type dropPrefix struct {
	prefix string
	inner  subprocess.SecretNames
}

func (d dropPrefix) IsSecretName(name string) bool {
	if d.prefix != "" && strings.HasPrefix(strings.ToUpper(name), d.prefix) {
		return true
	}
	return d.inner != nil && d.inner.IsSecretName(name)
}
