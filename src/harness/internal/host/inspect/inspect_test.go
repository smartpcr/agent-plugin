package inspect_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// fixed is a composition of fixed rows: two entries of bundle:web and two plugin
// entries of the user's layer.
type fixed struct{}

func (fixed) List() []inventory.Entry {
	return []inventory.Entry{
		{Component: "inventory", Kind: inventory.KindComponent, Name: inventory.Name, Bundle: "bundle:web"},
		{Component: "plugins:alpha", Kind: inventory.KindComponent, Name: "plugin.entry", Bundle: "user"},
		{Component: "plugins:beta", Kind: inventory.KindComponent, Name: "plugin.entry", Bundle: "user"},
		{Component: "web", Kind: inventory.KindComponent, Name: "host.web", Bundle: "bundle:web"},
		{Component: "web", Kind: inventory.KindRoute, Name: inspect.RouteName, Bundle: "bundle:web"},
	}
}

func (fixed) Plugins() inventory.Plugins { return inventory.Plugins{} }

// host is a plugin.Service holding two plugins; any call that would change
// something is counted as a write.
type host struct{ writes *atomic.Int32 }

func (host) Plugins() []plugin.Descriptor {
	return []plugin.Descriptor{
		{ID: "alpha", Title: "Alpha", Version: "1.0.0", Protocol: plugin.ProtocolPlugin, Dir: "/src/alpha", Code: "/home/plugins/alpha/code/d1",
			Digest: "sha256:d1", Trust: "installed", Granted: []plugin.Capability{{Name: plugin.CapToolsOffer}},
			Status: plugin.Status{State: plugin.StateRunning}, Confinement: "partial", Tools: []string{"plugin__alpha__greet"}, Pid: 4242},
		{ID: "beta", Version: "0.2.0", Protocol: plugin.ProtocolMCP, Dir: "/src/beta", Code: "/home/plugins/beta/code/d2",
			Digest: "sha256:d2", Trust: "installed", Status: plugin.Status{State: plugin.StateFailed, Stage: plugin.StageStart, Message: "exit 1"},
			Restarts: 2, LastExit: "exit 1"},
	}
}

func (h host) Run(*cordis.Context, plugin.Entry) (*cordis.EffectHandle, error) {
	h.writes.Add(1)
	return nil, nil
}

func (h host) Restart(context.Context, plugin.ID) error { h.writes.Add(1); return nil }
func (h host) Attach(context.Context, plugin.AttachRequest) (plugin.Descriptor, error) {
	h.writes.Add(1)
	return plugin.Descriptor{}, nil
}
func (h host) Detach(context.Context, agent.Ref, plugin.ID) error { h.writes.Add(1); return nil }

// registry is a tool registry that only lists; any other method is a nil call.
type registry struct{ tools.Service }

func (registry) Catalogue() []tools.Entry {
	return []tools.Entry{
		{Name: "plugin__alpha__greet", Description: "Greet.", Origin: "plugin:alpha", Effects: []tools.Effect{tools.EffectNone}, Parameters: json.RawMessage(`{"type":"object"}`)},
		{Name: "read_file", Description: "Read a file.", Effects: []tools.Effect{tools.EffectFiles}, Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)},
	}
}

type webConfig struct {
	Port int `json:"port"`
}

func eventInfo(t *testing.T, name string, payload reflect.Type) event.Info {
	t.Helper()
	s, err := schema.ForType(payload)
	if err != nil {
		t.Fatal(err)
	}
	return event.Info{Name: name, Version: 1, Schema: s}
}

func sources(t *testing.T, writes *atomic.Int32) inspect.Sources {
	evs := []event.Info{
		eventInfo(t, "message/user", reflect.TypeFor[struct {
			Text string `json:"text"`
		}]()),
		eventInfo(t, "plugin-host/detached", reflect.TypeFor[struct {
			ID     string `json:"id"`
			Reason string `json:"reason"`
		}]()),
	}
	return inspect.Sources{
		Inventory: func() (inventory.Inventory, bool) { return fixed{}, true },
		Tools:     func() (tools.Service, bool) { return registry{}, true },
		Plugins:   func() (plugin.Service, bool) { return host{writes}, true },
		Events:    func() []event.Info { return evs },
		Host: func() (inspect.Host, bool) {
			return inspect.Host{Version: "0.5.0", Config: func(name string) (reflect.Type, bool) {
				switch name {
				case "host.web":
					return reflect.TypeFor[webConfig](), true
				case inventory.Name, "plugin.entry":
					return nil, true
				}
				return nil, false
			}}, true
		},
		Platform: "linux/amd64",
	}
}

// compose registers the first-party providers over src as effects of a fiber.
func compose(t *testing.T, src inspect.Sources) *inspect.Registry {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	reg := inspect.NewRegistry()
	f, err := root.Apply("inspect", func(ctx *cordis.Context) error {
		for _, p := range inspect.Builtin(src) {
			if _, err := reg.Register(ctx, p); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// inputs are the queries the rendering runs: every method once, with the input a
// method that reads one target needs.
var inputs = map[string]string{
	"Config.schema":  `{"entry":"web"}`,
	"Tools.schema":   `{"name":"read_file"}`,
	"Events.schema":  `{"type":"plugin-host/detached"}`,
	"Plugins.get":    `{"id":"beta"}`,
	"Entries.list#2": `{"offset":3,"limit":2}`,
}

func render(t *testing.T, in inspect.Inspector) string {
	t.Helper()
	var b strings.Builder
	dir, err := json.Marshal(in.Directory())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&b, "directory -> %s\n", dir)
	for _, p := range in.Directory() {
		for _, m := range p.Methods {
			op := p.Name + "." + m.Name
			for _, key := range []string{op, op + "#2"} {
				input, ok := inputs[key]
				if !ok && key != op {
					continue
				}
				out, err := in.Query(inspect.Request{Provider: p.Name, Method: m.Name, Input: json.RawMessage(input)})
				if err != nil {
					t.Fatalf("%s %s: %v", op, input, err)
				}
				fmt.Fprintf(&b, "%s %s -> %s\n", op, input, out)
			}
		}
	}
	return b.String()
}

// M5-TC-21 (DH-T-EXT-12): the inventory of a fixed composition with two plugins,
// every provider and method of the directory queried once, equals the committed
// golden.
func TestInventoryOfAFixedComposition(t *testing.T) {
	var writes atomic.Int32
	golden.Assert(t, "inventory", render(t, compose(t, sources(t, &writes))))
}

// M5-TC-21 (DH-T-EXT-12): inspection cannot change state. The Inspector has no
// method but Directory and Query; every operation the directory enumerates runs
// against the fixed composition without one write to the plugin host, and the
// composition reads the same afterwards.
func TestInspectionCannotChangeState(t *testing.T) {
	it := reflect.TypeFor[inspect.Inspector]()
	var methods []string
	for i := range it.NumMethod() {
		methods = append(methods, it.Method(i).Name)
	}
	if !slices.Equal(methods, []string{"Directory", "Query"}) {
		t.Fatalf("Inspector methods = %v, want only Directory and Query", methods)
	}
	var writes atomic.Int32
	reg := compose(t, sources(t, &writes))
	before := render(t, reg)
	ops := 0
	for _, p := range reg.Directory() {
		for _, m := range p.Methods {
			ops++
			for _, input := range []string{"", inputs[p.Name+"."+m.Name]} {
				_, _ = reg.Query(inspect.Request{Provider: p.Name, Method: m.Name, Input: json.RawMessage(input)})
			}
		}
	}
	if ops < 7 {
		t.Fatalf("the directory enumerates %d operations, want every provider's", ops)
	}
	if n := writes.Load(); n != 0 {
		t.Fatalf("inspection made %d writes to the plugin host", n)
	}
	if after := render(t, reg); after != before {
		t.Fatal("the composition reads differently after inspection")
	}
}

// Unknown provider, method and target are distinct reasons; a malformed input is
// a fourth, and a source the tree lacks is unavailable.
func TestDistinctErrors(t *testing.T) {
	var writes atomic.Int32
	reg := compose(t, sources(t, &writes))
	for _, c := range []struct {
		provider, method, input string
		want                    herr.Reason
	}{
		{"Nope", "list", "", inspect.ReasonUnknownProvider},
		{"Entries", "nope", "", inspect.ReasonUnknownMethod},
		{"Plugins", "get", `{"id":"gamma"}`, inspect.ReasonUnknownTarget},
		{"Config", "schema", `{"entry":"nope"}`, inspect.ReasonUnknownTarget},
		{"Tools", "schema", `{"name":"nope"}`, inspect.ReasonUnknownTarget},
		{"Events", "schema", `{"type":"nope"}`, inspect.ReasonUnknownTarget},
		{"Entries", "list", `{"page":1}`, inspect.ReasonInvalidInput},
		{"Entries", "list", `{"offset":-1}`, inspect.ReasonInvalidInput},
	} {
		_, err := reg.Query(inspect.Request{Provider: c.provider, Method: c.method, Input: json.RawMessage(c.input)})
		if got := herr.Kind(err); got != c.want {
			t.Errorf("%s.%s %s: %v, want %s", c.provider, c.method, c.input, err, c.want)
		}
	}
	bare := compose(t, inspect.Sources{})
	if _, err := bare.Query(inspect.Request{Provider: "Plugins", Method: "list"}); herr.Kind(err) != inspect.ReasonUnavailable {
		t.Fatalf("Plugins without plugin.host: %v, want unavailable", err)
	}
	// The asking agent sees its own tools, not the registry's catalogue.
	out, err := reg.Query(inspect.Request{Provider: "Tools", Method: "list", Visible: []*tools.Declaration{}})
	if err != nil || string(out) != "[]" {
		t.Fatalf("an agent with no tools lists %s, %v", out, err)
	}
}

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

// The route is the owner's: a guest is denied, the owner reads the directory and
// one query, and an unknown provider is not found.
func TestOwnerOnlyRoute(t *testing.T) {
	var writes atomic.Int32
	reg := compose(t, sources(t, &writes))
	get := func(p peer, query string) (int, string) {
		t.Helper()
		root := cordis.New()
		root.Loggers().ClearExporters()
		t.Cleanup(root.Dispose)
		var origin string
		routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
			Peer: func(*http.Request) (listen.Peer, bool) { return p, true }})
		f, err := root.Apply("routes", func(ctx *cordis.Context) error {
			_, err := routes.Handle(ctx, inspect.Route(reg))
			return err
		})
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(routes)
		t.Cleanup(srv.Close)
		origin = srv.URL
		req, _ := http.NewRequest(http.MethodGet, srv.URL+inspect.RoutePath+query, nil)
		req.Header.Set("Accept", "application/json")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	owner, guest := peer{access.OwnerPrincipal()}, peer{access.Principal{Kind: "guest", ID: "g1"}}
	if status, _ := get(guest, ""); status != http.StatusForbidden {
		t.Fatalf("a guest reads the directory: %d", status)
	}
	if status, body := get(owner, ""); status != http.StatusOK || !strings.Contains(body, `"name":"PluginProtocol"`) {
		t.Fatalf("the owner's directory = %d %s", status, body)
	}
	q := "?" + url.Values{"provider": {"Plugins"}, "method": {"get"}, "input": {`{"id":"alpha"}`}}.Encode()
	if status, body := get(owner, q); status != http.StatusOK || !strings.Contains(body, `"id":"alpha"`) {
		t.Fatalf("the owner's query = %d %s", status, body)
	}
	if status, _ := get(owner, "?provider=Nope&method=list"); status != http.StatusNotFound {
		t.Fatalf("an unknown provider = %d, want 404", status)
	}
	if n := writes.Load(); n != 0 {
		t.Fatalf("the route made %d writes", n)
	}
}
