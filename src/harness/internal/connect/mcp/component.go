package mcp

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/hosted"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/resources"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/discover"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// ComponentName is the catalogue name of Component.
const ComponentName = "mcp.fleet"

// clientVersion is the version the fleet announces to servers.
const clientVersion = "dsh"

// stopTimeout bounds the fleet's stop when the component unloads.
const stopTimeout = 10 * time.Second

// Config is mcp.fleet's configuration: the servers the operator configured.
type Config struct {
	// Servers is keyed by the server's name, its part of its tools' names,
	// mcp__<name>__<tool>.
	Servers map[string]ServerConfig `json:"servers,omitempty"`
	// DeferAbove: 0 is DefaultDeferAbove; negative never defers.
	DeferAbove int `json:"deferAbove,omitempty"`
	// MaxInstructionBytes: 0 is DefaultMaxInstructionBytes.
	MaxInstructionBytes int `json:"maxInstructionBytes,omitempty"`
	// Connectors are the hosted connectors (DH-D-CONNECT-9), keyed by the
	// server name each registers: an oauth HTTP server from a preset, named
	// to the model by one prompt sentence.
	Connectors map[string]hosted.Config `json:"connectors,omitempty"`
}

// ServerConfig is one configured server: a stdio Command or an HTTP URL.
type ServerConfig struct {
	// Command is the absolute program path and its arguments.
	Command []string `json:"command,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	Env     []string `json:"env,omitempty"`
	// URL names a streamable-HTTP server. It is reached only through an egress
	// client under the sharing gate's mcp data kind, whose endpoint must name the
	// URL's origin; with the kind off the component refuses to load.
	URL         string `json:"url,omitempty"`
	MaxRestarts int    `json:"maxRestarts,omitempty"`
	// Disabled leaves the server stopped; unset, it is launch.safe, so --safe
	// starts no server unless its entry says disabled: false (DH-D-CONNECT-2).
	Disabled *bool `json:"disabled,omitempty"`
	// The server is confined by default (DH-ADR-CONNECT-2): read-only, plus
	// WriteRoots and the network when asked. Unconfined asks the policy resolver
	// for an unconfined helper plan, which it grants only to a kind it lists.
	Network    bool     `json:"network,omitempty"`
	WriteRoots []string `json:"writeRoots,omitempty"`
	Unconfined bool     `json:"unconfined,omitempty"`
	// ParallelTools names the server's tools whose calls may overlap with
	// others; every other tool of the server runs exclusive.
	ParallelTools []string `json:"parallelTools,omitempty"`
	// Disclosure is how the server's tools are declared: "summary" defers them
	// (the model finds them through tool_search), "full" declares their
	// schemas; empty defers them only above deferAbove.
	Disclosure string `json:"disclosure,omitempty"`
	// OAuth links an HTTP server's account: its requests carry the linked
	// account's token, and with none it is not reached (DH-D-CONNECT-4).
	OAuth *OAuthConfig `json:"oauth,omitempty"`
}

// HelperKind is the sandbox helper kind of an MCP server (Resolver.ForHelper).
const HelperKind = "mcp"

var serverName = regexp.MustCompile(`^[A-Za-z0-9-]+(_[A-Za-z0-9-]+)*$`)

// entries validates the configuration: a configuration error refuses the whole
// load. The enabled stdio servers are returned as fleet entries, confine
// planning their starts; the enabled HTTP servers are returned in remote, to be
// admitted once the sharing gate and the egress service are there (admitHTTP).
func (c Config) entries(safe bool, confine func(ServerConfig) func(context.Context) (sandbox.Launch, error)) (out []fleet.Entry, remote map[string]ServerConfig, err error) {
	remote = map[string]ServerConfig{}
	all, _, err := c.hostedServers()
	if err != nil {
		return nil, nil, err
	}
	maps.Copy(all, c.Servers)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		s := all[name]
		if !serverName.MatchString(name) {
			return nil, nil, fmt.Errorf("%s: server name %q is not letters, digits, - and single _", ComponentName, name)
		}
		if s.URL != "" && len(s.Command) > 0 {
			return nil, nil, fmt.Errorf("%s: server %q has both a command and a url", ComponentName, name)
		}
		if s.URL != "" {
			if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				return nil, nil, fmt.Errorf("%s: server %q: url %q is not an http(s) URL", ComponentName, name, s.URL)
			}
		}
		if s.URL == "" && (len(s.Command) == 0 || strings.TrimSpace(s.Command[0]) == "") {
			return nil, nil, fmt.Errorf("%s: server %q has no command", ComponentName, name)
		}
		if s.OAuth != nil && (s.URL == "" || s.OAuth.Issuer == "" || s.OAuth.ClientID == "") {
			return nil, nil, fmt.Errorf("%s: server %q: an oauth entry needs a url, an issuer and a clientId", ComponentName, name)
		}
		if s.OAuth != nil && s.OAuth.Credential != "" {
			if _, err := secret.Parse(s.OAuth.Credential); err != nil {
				return nil, nil, fmt.Errorf("%s: server %q: oauth credential: %w", ComponentName, name, err)
			}
		}
		if s.MaxRestarts < 0 {
			return nil, nil, fmt.Errorf("%s: server %q: maxRestarts %d is negative", ComponentName, name, s.MaxRestarts)
		}
		if _, ok := disclosureOf[s.Disclosure]; !ok && s.Disclosure != "" {
			return nil, nil, fmt.Errorf("%s: server %q: disclosure %q is not summary or full", ComponentName, name, s.Disclosure)
		}
		if s.Disabled == nil && safe || s.Disabled != nil && *s.Disabled {
			continue
		}
		if s.URL != "" {
			remote[name] = s
			continue
		}
		out = append(out, fleet.Entry{Name: name, Restart: fleet.Budget{MaxRestarts: s.MaxRestarts},
			Argv: s.Command, Dir: s.Dir, Env: s.Env, Prepare: confine(s)})
	}
	return out, remote, nil
}

// errAwaitingEgress is the Health reason of an HTTP server admitted only once
// the sharing gate and the egress service are provided.
var errAwaitingEgress = herr.New(egress.ReasonNotPermitted, "waiting for the sharing gate and the egress service")

// admission runs the HTTP servers' admissions and lets the component's unload
// stop them before it closes the fleet.
type admission struct {
	mu     sync.Mutex
	closed bool
	life   context.Context
	stop   context.CancelFunc
	wg     sync.WaitGroup
}

func newAdmission() *admission {
	a := &admission{}
	a.life, a.stop = context.WithCancel(context.Background())
	return a
}

// begin registers one admission run under a context the unload cancels; false
// once the component is unloading.
func (a *admission) begin() (context.Context, context.CancelFunc, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, nil, false
	}
	a.wg.Add(1)
	c, cancel := context.WithCancel(a.life)
	return c, cancel, true
}

func (a *admission) close() {
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
	a.stop()
	a.wg.Wait()
}

// admitHTTP follows the sharing gate and the egress service: while both are
// provided, every remote server is reached under its own permit for the mcp
// kind and added to the fleet in the background; a refusal (the kind off,
// another origin) is that server's alone and kept for Health. The gate is
// configured in place, so each change of its configuration admits again: a
// refused server is asked for again, and a server whose permit was withdrawn
// is removed and asked for again. When either service is withdrawn the servers
// are removed, their permits and clients released, and they wait for the next
// provision.
func admitHTTP(ctx *cordis.Context, f *fleet.Fleet, health *Health, adm *admission, accts *Accounts, remote map[string]ServerConfig) error {
	if len(remote) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(remote))
	for _, n := range names {
		health.setAdded(n, errAwaitingEgress)
	}
	_, err := ctx.Inject([]string{sharing.Key.Name(), egress.Key.Name()}, func(c *cordis.Context) error {
		gate, err := sharing.Key.Get(c)
		if err != nil {
			return err
		}
		_, err = c.Effect(ComponentName+".http", func() (cordis.Disposer, error) {
			start, cancel, ok := adm.begin()
			if !ok {
				return func() error { return nil }, nil
			}

			kick := make(chan struct{}, 1)
			unwatch := gate.Watch(func() {
				select {
				case kick <- struct{}{}:
				default:
				}
			})
			done := make(chan struct{})
			go func() {
				defer adm.wg.Done()
				defer close(done)
				in := map[string]admitted{}
				remove := func(n string) {
					sctx, stop := context.WithTimeout(context.Background(), stopTimeout)
					defer stop()
					_ = f.Remove(sctx, n)
					in[n].release()
					delete(in, n)
				}
				for {
					accts.open(c, start)
					for _, n := range names {
						if a, ok := in[n]; ok {
							if a.permit.Err() == nil {
								continue
							}
							remove(n)
						}
						health.setAdded(n, admit(start, c, f, accts, n, remote[n], in))
					}
					select {
					case <-kick:
					case n := <-accts.linked:
						// The account changed: reach the server again with it.
						if _, ok := in[n]; ok {
							remove(n)
						}
					case <-accts.stores:
						// The grants' store changed: reach every oauth server
						// again through the manager over it (or none).
						for _, s := range accts.servers {
							if _, ok := in[s.Name]; ok {
								remove(s.Name)
							}
						}
					case <-start.Done():
						for _, n := range names {
							if _, ok := in[n]; ok {
								remove(n)
							}
							health.setAdded(n, errAwaitingEgress)
						}
						return
					}
				}
			}()
			return func() error {
				unwatch()
				cancel()
				<-done
				accts.close()
				return nil
			}, nil
		})
		return err
	})
	return err
}

// admitted is an HTTP server in the fleet: the context of its permit, and the
// release of the permit and the client.
type admitted struct {
	permit  context.Context
	release context.CancelFunc
}

// admit reaches the server and adds it to the fleet, recording it in in while
// the fleet holds it. A start failure leaves the entry Failed in its cell.
func admit(start context.Context, c *cordis.Context, f *fleet.Fleet, accts *Accounts, n string, s ServerConfig, in map[string]admitted) error {
	owner, release := context.WithCancel(c.Lifetime())
	h, permit, err := reach(c, owner, n, s.URL)
	if err != nil {
		release()
		return fmt.Errorf("%s: server %q: %w", ComponentName, n, err)
	}
	if s.OAuth != nil {
		client := *h.Client
		client.Transport = accts.transport(n, h.Client.Transport)
		h = &conn.HTTP{URL: h.URL, Client: &client}
	}
	err = f.Add(start, fleet.Entry{Name: n, Restart: fleet.Budget{MaxRestarts: s.MaxRestarts}, HTTP: h})
	if _, held := f.Status(n); held {
		in[n] = admitted{permit: permit, release: release}
	} else {
		release()
	}
	return err
}

// Component is mcp.fleet: it runs the configured servers in a fleet, bridges
// each connected server's tools and instructions into its scope's tool registry
// and prompt (DH-D-CONNECT-3), and registers the resource tools and, with any
// server configured, tool_search for the deferred sets (DH-D-TOOLS-6). Servers
// start in the background, so a slow server does not hold up the launch; each
// is published once connected. Unloading closes the bridge and stops the fleet.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, cfg Config) error {
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ld, _ := launch.DataKey.Lookup(ctx)
	entries, remote, err := cfg.entries(ld.Safe, func(s ServerConfig) func(context.Context) (sandbox.Launch, error) {
		return func(c context.Context) (sandbox.Launch, error) { return plan(c, ctx, s) }
	})
	if err != nil {
		return err
	}
	ps, _ := prompt.Key.Lookup(ctx)
	cmds, _ := command.Key.Lookup(ctx)
	f := fleet.New(fleet.Options{Version: clientVersion})
	parallel := map[string][]string{}
	for name, s := range cfg.Servers {
		parallel[name] = s.ParallelTools
	}
	names := slices.Collect(maps.Keys(remote))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	slices.Sort(names)
	accts := newAccounts(oauthServers(remote), ctx.Logger())
	b, err := New(Options{Fleet: f, Tools: svc, Scope: ctx, Prompt: ps, Commands: cmds, Servers: names,
		NeedsLink:  accts.needsLink,
		DeferAbove: cfg.DeferAbove, MaxInstructionBytes: cfg.MaxInstructionBytes, ParallelTools: parallel,
		Disclosure: cfg.disclosures()})
	if err != nil {
		return err
	}
	health := newHealth(f, b, names)
	if _, err := HealthKey.Provide(ctx, health); err != nil {
		b.Close()
		return err
	}
	if _, err := fleet.Key.Provide(ctx, fleet.Service(service{f})); err != nil {
		b.Close()
		return err
	}
	ds := resources.Tools(f)
	if len(names) > 0 {
		ds = append(ds, discover.Tool())
	}
	if _, err := svc.RegisterSet(ctx, ds); err != nil {
		b.Close()
		return err
	}
	// The prompt service and the command registry may be provided after this
	// component loads, or withdrawn and provided again: each binding follows
	// its provider for as long as the component is loaded.
	if err := follow(ctx, prompt.Key, b.SetPrompt); err != nil {
		b.Close()
		return err
	}
	if err := follow(ctx, command.Key, b.SetCommands); err != nil {
		b.Close()
		return err
	}
	adm := newAdmission()
	_, err = ctx.Effect(ComponentName+".servers", func() (cordis.Disposer, error) {
		start, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		go func() {
			defer close(started)
			if len(entries) > 0 {
				awaitSandbox(start, ctx)
			}
			for _, e := range entries {
				// A start failure leaves the entry Failed in its status cell;
				// a refused add is kept for Health.
				health.setAdded(e.Name, f.Add(start, e))
			}
		}()
		return func() error {
			cancel()
			<-started
			// No HTTP admission runs past this point, so none adds to a
			// closed fleet.
			adm.close()
			b.Close()
			sctx, stop := context.WithTimeout(context.Background(), stopTimeout)
			defer stop()
			return f.Close(sctx)
		}, nil
	})
	if err != nil {
		b.Close()
		return err
	}
	accts.connectors = map[string]bool{}
	for n := range cfg.Connectors {
		accts.connectors[n] = true
	}
	if _, err := AccountsKey.Provide(ctx, accts); err != nil {
		return err
	}

	if err := accts.serveCallbacks(ctx); err != nil {
		return err
	}
	if err := accts.followStore(ctx); err != nil {
		return err
	}
	if err := nameConnectors(ctx, cfg, remote); err != nil {
		return err
	}
	return admitHTTP(ctx, f, health, adm, accts, remote)
}, cordis.WithInject(tools.Key.Name()))

// oauthServers are the oauth entries of the enabled HTTP servers, by name.
func oauthServers(remote map[string]ServerConfig) []oauth.Server {
	var out []oauth.Server
	for _, n := range slices.Sorted(maps.Keys(remote)) {
		o := remote[n].OAuth
		if o == nil {
			continue
		}
		s := oauth.Server{Name: n, Issuer: o.Issuer, Resource: remote[n].URL, ClientID: o.ClientID, Scope: o.Scope}
		if o.Credential != "" {
			s.Credential, _ = secret.Parse(o.Credential)
		}
		out = append(out, s)
	}
	return out
}

// issuerClient is an egress client of the mcp kind under owner, for the
// authorization servers, its permit's context and its release.
func issuerClient(ctx *cordis.Context, owner context.Context) (*http.Client, context.Context, func(), error) {
	gate, ok := sharing.Key.Lookup(ctx)
	if !ok {
		return nil, nil, nil, herr.New(egress.ReasonNotPermitted, "no sharing gate is mounted")
	}
	svc, ok := egress.Key.Lookup(ctx)
	if !ok {
		return nil, nil, nil, herr.New(egress.ReasonNotPermitted, "no egress service is mounted")
	}
	p, err := gate.PermitFor(owner, sharing.MCP)
	if err != nil {
		return nil, nil, nil, err
	}
	c, err := svc.Client(string(sharing.MCP), p, egress.Options{Label: ComponentName + ".oauth", Owner: owner})
	if err != nil {
		p.Release()
		return nil, nil, nil, err
	}
	return c, p.Context(), func() { svc.Release(c); p.Release() }, nil
}

// service is fleet.Service over the component's fleet: a tool-only plugin's
// entry joins the configured servers, bridged and named like them.
type service struct{ *fleet.Fleet }

func (s service) ToolNames(name string) []string {
	var out []string
	for _, t := range s.Tools(name) {
		if t.TaskRequired {
			continue
		}
		out = append(out, ToolName(name, t.Name))
	}
	return out
}

// follow hands set the service under key whenever it is provided, and nil when
// it is withdrawn.
func follow[T any](ctx *cordis.Context, key cordis.ServiceKey[T], set func(T)) error {
	_, err := ctx.Inject([]string{key.Name()}, func(c *cordis.Context) error {
		v, err := key.Get(c)
		if err != nil {
			return err
		}
		_, err = c.Effect(ComponentName+".follow."+key.Name(), func() (cordis.Disposer, error) {
			set(v)
			return func() error {
				var zero T
				set(zero)
				return nil
			}, nil
		})
		return err
	})
	return err
}

// seamWait bounds how long the servers wait for the sandbox services, which
// sandbox.policy and the seam provide as they load.
const seamWait = 30 * time.Second

// awaitSandbox returns once the policy resolver and the sandbox seam are
// provided, or after seamWait or ctx's end: a start then finds what is there,
// and plan refuses one whose service is missing.
func awaitSandbox(ctx context.Context, scope *cordis.Context) {
	ready := make(chan struct{})
	var once sync.Once
	f, err := scope.Inject([]string{sandbox.ResolverKey.Name(), sandbox.ServiceKey.Name()}, func(*cordis.Context) error {
		once.Do(func() { close(ready) })
		return nil
	})
	if err != nil {
		return
	}
	defer f.Dispose()
	t := time.NewTimer(seamWait)
	defer t.Stop()
	select {
	case <-ready:
	case <-t.C:
	case <-ctx.Done():
	}
}

// reach returns the endpoint of the HTTP server name at rawURL: a client from
// the egress service under a permit for the mcp data kind, both released when
// owner ends, and the permit's context, which ends if the gate withdraws it. The permit's endpoint must name the URL's origin, so a
// server is reached only where the user turned sharing on for it.
func reach(ctx *cordis.Context, owner context.Context, name, rawURL string) (*conn.HTTP, context.Context, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, nil, fmt.Errorf("url %q is not an http(s) URL", rawURL)
	}
	gate, ok := sharing.Key.Lookup(ctx)
	if !ok {
		return nil, nil, herr.New(egress.ReasonNotPermitted, "no sharing gate is mounted")
	}
	svc, ok := egress.Key.Lookup(ctx)
	if !ok {
		return nil, nil, herr.New(egress.ReasonNotPermitted, "no egress service is mounted")
	}
	p, err := gate.PermitFor(owner, sharing.MCP)
	if err != nil {
		return nil, nil, err
	}
	if !egress.Allows(p.Destination(), u) {
		p.Release()
		return nil, nil, herr.Newf(egress.ReasonNotPermitted, "the %s sharing endpoint %q does not name %s", sharing.MCP, p.Destination(), u.Scheme+"://"+u.Host)
	}
	c, err := svc.Client(string(sharing.MCP), p, egress.Options{Label: ComponentName + "." + name, Owner: owner})
	if err != nil {
		p.Release()
		return nil, nil, err
	}
	return &conn.HTTP{URL: rawURL, Client: c}, p.Context(), nil
}

// plan is the sandbox plan of one start of s: the helper policy the resolver
// issues, then the seam's confining plan. A missing resolver or seam refuses the
// start with sandbox/unavailable; nothing falls back to an unconfined plan.
func plan(ctx context.Context, scope *cordis.Context, s ServerConfig) (sandbox.Launch, error) {
	r, ok := sandbox.ResolverKey.Lookup(scope)
	if !ok {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox policy resolver is mounted")
	}
	p, err := r.ForHelper(ctx, sandbox.HelperRequest{Kind: HelperKind, Unconfined: s.Unconfined, Network: s.Network, WriteRoots: s.WriteRoots})
	if err != nil {
		return sandbox.Launch{}, err
	}
	if s.Unconfined {
		return sandbox.Helper(p, HelperKind)
	}
	seam, ok := sandbox.ServiceKey.Lookup(scope)
	if !ok {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox seam is mounted, so a confined MCP server cannot start")
	}
	return seam.Prepare(ctx, p, s.Command)
}

// Item is the mcp.fleet catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: ComponentName, Component: Component, Config: reflect.TypeFor[Config](),
		Provides: []string{HealthKey.Name(), fleet.Key.Name(), AccountsKey.Name()}}
}
