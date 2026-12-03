package webtools_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	webtools "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// memLog is a session log in memory.
type memLog struct {
	mu  sync.Mutex
	evs []event.Event
}

func (l *memLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := event.Seq(len(l.evs) + 1)
	rec, err := d.Stamp(seq, int64(seq))
	if err != nil {
		return event.Receipt{}, err
	}
	l.evs = append(l.evs, event.Of(rec))
	return event.Receipt{Seq: seq}, nil
}

func (l *memLog) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.evs)), nil
}

// pipeline is the real tool service (scope, core) with the web tools registered
// over svc.
func pipeline(t *testing.T, svc web.Service) tools.Service {
	t.Helper()
	return pipelineWith(t, webtools.New(svc, nil), core.Config{})
}

// pipelineWith is the real tool service with set's tools and its policy
// listener registered; cfg's Grace and Checkpoint are filled in.
func pipelineWith(t *testing.T, set *webtools.Set, cfg core.Config) tools.Service {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	var tab scope.Table
	if err == nil {
		var g *cordis.Fiber
		g, err = root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
			tab, err = scope.TableKey.Get(c)
			return err
		})
		if err == nil {
			err = g.Wait()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	cfg.Grace, cfg.Checkpoint = time.Second, checkpoint.Default{}
	ts := core.NewWith(root, tab, cfg)
	if _, err := ts.RegisterSet(root, set.Declarations()); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Decide(root, webtools.PolicyName, set.Policy); err != nil {
		t.Fatal(err)
	}
	return ts
}

var who = agent.Ref{Session: session.ID("web"), Incarnation: 1}

// step resolves a step on route and runs one call of name, if the step offers it.
func step(t *testing.T, ts tools.Service, route, name, args string) (offered bool, res tools.Result) {
	t.Helper()
	v, err := ts.Resolve(context.Background(), tools.Target{Agent: who, Model: agent.ModelSelection{Route: vocab.RouteID(route)}})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	if !slices.ContainsFunc(tools.Declared(v), func(d *tools.Declaration) bool { return d.Name() == name }) {
		return false, tools.Result{}
	}
	out, err := ts.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: &memLog{},
		Calls: []tools.CallRequest{{ID: "c1", Name: name, Arguments: args}}})
	if err != nil {
		t.Fatal(err)
	}
	return true, out.Results[0]
}

// backend is a fake search backend on httptest with its own wire format,
// wrapped in a provider that decodes it into the seam's one result shape.
type backend struct {
	id      string
	srv     *httptest.Server
	client  *http.Client
	region  bool
	decode  func(body []byte) ([]web.Source, error)
	queries []string
	mu      sync.Mutex
}

func (b *backend) Info() web.ProviderInfo {
	info := web.ProviderInfo{ID: b.id, Label: "fake " + b.id}
	if b.region {
		info.Controls = []web.Control{web.ControlRegion}
	}
	return info
}

func (b *backend) Check(context.Context, string) web.Availability {
	return web.Availability{Usable: true, Provider: b.id}
}

func (b *backend) Search(ctx context.Context, r web.SearchRequest) (web.SearchResult, error) {
	b.mu.Lock()
	b.queries = append(b.queries, r.Query)
	b.mu.Unlock()
	q := url.Values{"q": {r.Query}}
	if b.region && r.Region != "" {
		q.Set("region", r.Region)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.srv.URL+"/search?"+q.Encode(), nil)
	if err != nil {
		return web.SearchResult{}, err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return web.SearchResult{}, err
	}
	defer resp.Body.Close()
	var raw json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return web.SearchResult{}, err
	}
	src, err := b.decode(raw)
	return web.SearchResult{Provider: b.id, Query: r.Query, Sources: src}, err
}

// alpha answers {"results":[{"title","url","snippet"}]} and applies a region.
func alpha(t *testing.T, rec *egresstest.Recorder) *backend {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, region := r.URL.Query().Get("q"), r.URL.Query().Get("region")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]string{
			{"title": "Alpha: " + q, "url": "https://alpha.example/" + url.PathEscape(q), "snippet": "Region " + region + " result for " + q + "."},
			{"title": "Alpha second", "url": "https://alpha.example/second", "snippet": ""},
		}})
	}))
	t.Cleanup(srv.Close)
	rec.Allow(srv.URL)
	return &backend{id: "alpha", srv: srv, region: true, client: client(t, rec, srv.URL), decode: func(body []byte) ([]web.Source, error) {
		var v struct {
			Results []web.Source `json:"results"`
		}
		return v.Results, json.Unmarshal(body, &v)
	}}
}

// beta answers {"hits":[{"name","link","summary"}]} and has no region control.
func beta(t *testing.T, rec *egresstest.Recorder) *backend {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		_ = json.NewEncoder(w).Encode(map[string]any{"hits": []map[string]string{
			{"name": "Beta on " + q, "link": "https://beta.example/hit?q=" + url.QueryEscape(q), "summary": "A beta\nsummary  of " + q + "."},
		}})
	}))
	t.Cleanup(srv.Close)
	rec.Allow(srv.URL)
	return &backend{id: "beta", srv: srv, client: client(t, rec, srv.URL), decode: func(body []byte) ([]web.Source, error) {
		var v struct {
			Hits []struct{ Name, Link, Summary string } `json:"hits"`
		}
		err := json.Unmarshal(body, &v)
		out := make([]web.Source, len(v.Hits))
		for i, h := range v.Hits {
			out[i] = web.Source{Title: h.Name, URL: h.Link, Snippet: h.Summary}
		}
		return out, err
	}}
}

func client(t *testing.T, rec *egresstest.Recorder, dest string) *http.Client {
	t.Helper()
	c, err := rec.Service().Client("web-search", permit.New(t, "web-search", dest), egress.Options{Label: "fake search"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Stage 6.2 scenario "One result shape across search backends" (DH-D-CONNECT-6):
// two fake backends on httptest with different wire formats, each preferred on
// its own route, answer web_search through the tool pipeline; the call runs on
// the provider its step's route chose (the route reaches the body, not only the
// When), a route with no preference among two providers is not offered the tool,
// and the normalized results equal testdata/web/search-result.golden.
func TestSearchResultShapeAcrossBackends(t *testing.T) {
	rec := egresstest.New(t)
	a, b := alpha(t, rec), beta(t, rec)
	reg := web.New(web.Config{SearchPreference: []web.Preference{{Route: "route/a", Provider: "alpha"}, {Route: "route/b", Provider: "beta"}}})
	for _, p := range []*backend{a, b} {
		if _, err := reg.RegisterSearch(p); err != nil {
			t.Fatal(err)
		}
	}
	ts := pipeline(t, reg)
	const args = `{"queries":"go generics\nrust traits","region":"de"}`

	var got strings.Builder
	for _, route := range []string{"route/a", "route/b"} {
		offered, res := step(t, ts, route, webtools.SearchName, args)
		if !offered || res.IsError {
			t.Fatalf("%s: offered %v, result %+v", route, offered, res)
		}
		got.WriteString("# " + route + "\n" + res.Text + "\n")
	}
	if a.queries == nil || b.queries == nil || len(a.queries) != 2 || len(b.queries) != 2 {
		t.Fatalf("alpha ran %q and beta %q; want each route's two queries on its own backend", a.queries, b.queries)
	}
	if offered, _ := step(t, ts, "route/none", webtools.SearchName, args); offered {
		t.Fatal("web_search was offered on a route whose provider is ambiguous")
	}

	norm := strings.NewReplacer(a.srv.URL, "http://alpha.test", b.srv.URL, "http://beta.test").Replace(got.String())
	golden.Assert(t, "web/search-result", norm)
}

// headerLog is a session log whose request header in force names cred.
type headerLog struct {
	memLog
	cred *vocab.Credential
}

func (l *headerLog) RequestHeader() (surface.RequestHeader, bool) {
	return surface.RequestHeader{Route: "r/x", Credential: l.cred}, true
}

// credSeen is a search and fetch provider recording the credential each Check
// and each request was given.
type credSeen struct {
	mu   sync.Mutex
	seen []string
}

func (c *credSeen) note(ctx context.Context, what string) {
	got, _ := web.CredentialOf(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, what+" "+got.Kind+" "+got.Ref+" "+got.Origin)
}
func (c *credSeen) Info() web.ProviderInfo { return web.ProviderInfo{ID: "seen"} }
func (c *credSeen) Check(ctx context.Context, _ string) web.Availability {
	c.note(ctx, "check")
	return web.Availability{Usable: true, Provider: "seen"}
}
func (c *credSeen) Search(ctx context.Context, r web.SearchRequest) (web.SearchResult, error) {
	c.note(ctx, "search")
	return web.SearchResult{Provider: "seen", Query: r.Query, Sources: []web.Source{{Title: "t", URL: "https://a.test/"}}}, nil
}
func (c *credSeen) Fetch(ctx context.Context, r web.FetchRequest) (web.FetchResult, error) {
	c.note(ctx, "fetch")
	return web.FetchResult{Provider: "seen", URL: r.URL, Body: web.Body{Kind: web.BodyText, Text: "x"}}, nil
}

// DH-D-CONNECT-8: web_search and web_fetch give the provider, for its Check and
// its request, the credential the step's logged request header names, so a
// replayed or re-registered route bills the credential the step ran under; a
// header naming none gives none.
func TestToolsCarryTheLoggedCredential(t *testing.T) {
	svc := web.New(web.Config{})
	p := &credSeen{}
	if _, err := svc.RegisterSearch(p); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RegisterFetch(p); err != nil {
		t.Fatal(err)
	}
	ts := pipeline(t, svc)
	cred := &vocab.Credential{Kind: "api-key", Ref: "secret://deepseek/route-key", Origin: "https://api.deepseek.com"}
	run := func(log tools.Log, name, args string) {
		t.Helper()
		v, err := ts.Resolve(context.Background(), tools.Target{Agent: who, Model: agent.ModelSelection{Route: "r/x"}})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		out, err := ts.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: log,
			Calls: []tools.CallRequest{{ID: "c1", Name: name, Arguments: args}}})
		if err != nil || out.Results[0].IsError {
			t.Fatalf("%s: %v %+v", name, err, out.Results)
		}
	}
	run(&headerLog{cred: cred}, "web_search", `{"queries":"q"}`)
	run(&headerLog{cred: cred}, "web_fetch", `{"url":"https://page.example/"}`)
	want := " api-key secret://deepseek/route-key https://api.deepseek.com"
	for _, s := range p.seen {
		if !strings.HasSuffix(s, want) && !strings.HasPrefix(s, "check   ") {
			t.Errorf("provider saw %q, want the logged credential", s)
		}
	}
	if !slices.Contains(p.seen, "search"+want) || !slices.Contains(p.seen, "fetch"+want) {
		t.Fatalf("requests saw %q", p.seen)
	}
	p.seen = nil
	run(&headerLog{}, "web_search", `{"queries":"q"}`)
	if !slices.Contains(p.seen, "search   ") {
		t.Fatalf("a header naming no credential gave %q", p.seen)
	}
}
