package inspect_test

import (
	"context"
	"encoding/json"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect/inspecttest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// sources are the fixed composition's sources, shared with the e2e scenario that
// compares against the same golden.
func sources(t *testing.T, writes *atomic.Int32) inspect.Sources {
	t.Helper()
	src, err := inspecttest.Sources(writes)
	if err != nil {
		t.Fatal(err)
	}
	return src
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

func render(t *testing.T, in inspect.Inspector) string {
	t.Helper()
	out, err := inspecttest.Render(in)
	if err != nil {
		t.Fatal(err)
	}
	return out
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
			for _, input := range []string{"", inspecttest.Inputs[p.Name+"."+m.Name]} {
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
