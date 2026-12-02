//go:build e2e

package e2e

// Stage 6.2 "Web Access and Egress Guard" (DH-S-33, DH-D-CONNECT-6/7, TC-19).
//
// Every scenario drives the impl's real code: web_fetch and web_search run
// through the real tool pipeline (session scope + tools/core) over the real
// http fetch provider and the web registry; the classifier is guard.Classify
// and guard.Policy. Backing services are httptest servers on loopback
// (service:loopback-http) behind the testkit's recording egress, which fails
// the scenario on any request it was not told to allow. The search result is
// compared with the impl's committed golden,
// internal/connect/web/tools/testdata/web/search-result.golden.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/httpfetch"
	webtools "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// waeOuterT is the test running the suite; scenario-scoped TBs wrap it.
var waeOuterT *testing.T

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: egresstest, permit and the pipeline register
// cleanups and report unexpected egress through Errorf/Fatal; this TB runs the
// cleanups when the scenario ends and turns every failure into the step's (or
// the scenario's) error instead of a Goexit on the suite goroutine.
// ---------------------------------------------------------------------------

type waeFatal struct{}

type waeTB struct {
	testing.TB

	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *waeTB) Helper()          {}
func (t *waeTB) Cleanup(f func()) { t.mu.Lock(); t.cleanups = append(t.cleanups, f); t.mu.Unlock() }
func (t *waeTB) Error(a ...any)   { t.record(fmt.Sprint(a...)) }
func (t *waeTB) Errorf(f string, a ...any) {
	t.record(fmt.Sprintf(f, a...))
}
func (t *waeTB) Fail()    { t.record("failed") }
func (t *waeTB) FailNow() { t.record("failed"); panic(waeFatal{}) }
func (t *waeTB) Fatal(a ...any) {
	t.record(fmt.Sprint(a...))
	panic(waeFatal{})
}
func (t *waeTB) Fatalf(f string, a ...any) {
	t.record(fmt.Sprintf(f, a...))
	panic(waeFatal{})
}
func (t *waeTB) Skip(a ...any) {
	t.Fatal(append([]any{"skip is not allowed in a required scenario: "}, a...)...)
}
func (t *waeTB) Skipf(f string, a ...any) {
	t.Fatalf("skip is not allowed in a required scenario: "+f, a...)
}
func (t *waeTB) SkipNow()      { t.Fatal("skip is not allowed in a required scenario") }
func (t *waeTB) Skipped() bool { return false }
func (t *waeTB) Failed() bool  { t.mu.Lock(); defer t.mu.Unlock(); return len(t.errs) > 0 }

func (t *waeTB) record(msg string) { t.mu.Lock(); t.errs = append(t.errs, msg); t.mu.Unlock() }

func (t *waeTB) err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

func (t *waeTB) close() {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(waeFatal); !ok {
						t.record(fmt.Sprintf("cleanup panicked: %v", r))
					}
				}
			}()
			cs[i]()
		}()
	}
}

// guarded runs a step body, turning a testkit Fatal into the step's error and
// surfacing any Errorf the body (or the recording egress) reported.
func (s *waeState) guarded(body func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(waeFatal); !ok {
				panic(r)
			}
			err = s.tb.err()
		}
	}()
	if err := body(); err != nil {
		return err
	}
	return s.tb.err()
}

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type waeState struct {
	tb *waeTB

	// Hostile redirect.
	first      *httptest.Server
	firstHits  atomic.Int32
	redirectTo string
	rec        *egresstest.Recorder
	fetchRes   tools.Result
	fetchErr   error
	fetchCalls atomic.Int32
	asks       atomic.Int32

	// Classifier.
	rows    []waeRow
	classes map[string]guard.Class
	checks  map[string]error

	// Search.
	alpha, beta *waeBackend
	searchTS    tools.Service
	searchOut   string
}

type waeRow struct{ addr, class string }

var waeWho = agent.Ref{Session: session.ID("web-e2e"), Incarnation: 1}

// waeLog is a session log in memory.
type waeLog struct {
	mu  sync.Mutex
	evs []event.Event
}

func (l *waeLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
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

func (l *waeLog) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.evs)), nil
}

// pipeline is the real tool service (session scope + tools/core) with set's
// tools and its policy registered.
func (s *waeState) pipeline(set *webtools.Set, cfg core.Config) tools.Service {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.tb.Cleanup(root.Dispose)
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
		s.tb.Fatal(err)
	}
	cfg.Grace, cfg.Checkpoint = time.Second, checkpoint.Default{}
	ts := core.NewWith(root, tab, cfg)
	if _, err := ts.RegisterSet(root, set.Declarations()); err != nil {
		s.tb.Fatal(err)
	}
	if _, err := ts.Decide(root, webtools.PolicyName, set.Policy); err != nil {
		s.tb.Fatal(err)
	}
	return ts
}

// call resolves a step on route and runs one call of name if the step offers it.
func (s *waeState) call(ts tools.Service, route, name, args string) (bool, tools.Result) {
	v, err := ts.Resolve(context.Background(), tools.Target{Agent: waeWho, Model: agent.ModelSelection{Route: vocab.RouteID(route)}})
	if err != nil {
		s.tb.Fatal(err)
	}
	defer v.Release()
	if !slices.ContainsFunc(tools.Declared(v), func(d *tools.Declaration) bool { return d.Name() == name }) {
		return false, tools.Result{}
	}
	out, err := ts.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: &waeLog{},
		Calls: []tools.CallRequest{{ID: "c1", Name: name, Arguments: args}}})
	if err != nil {
		s.tb.Fatal(err)
	}
	return true, out.Results[0]
}

// ---------------------------------------------------------------------------
// Scenario: Hostile redirect refused (TC-19)
// ---------------------------------------------------------------------------

// waeApprover allows every approval once and counts the asks.
type waeApprover struct {
	human.Registry
	asks *atomic.Int32
}

func (a *waeApprover) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	a.asks.Add(1)
	return human.Answer{Outcome: human.OutcomeAllowedOnce}, human.Actor{Channel: "tui", Name: "e2e"}, nil
}

// waeSpyFetch passes every call through to the real http provider and keeps the
// error it returned, so the typed refusal is asserted, not only its text.
type waeSpyFetch struct {
	*httpfetch.Provider
	s *waeState
}

func (p waeSpyFetch) Fetch(ctx context.Context, r web.FetchRequest) (web.FetchResult, error) {
	p.s.fetchCalls.Add(1)
	res, err := p.Provider.Fetch(ctx, r)
	p.s.fetchErr = err
	return res, err
}

func (s *waeState) anHTTPTestServerRedirectingTo(target string) error {
	return s.guarded(func() error {
		s.redirectTo = target
		s.first = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.firstHits.Add(1)
			http.Redirect(w, r, target, http.StatusFound)
		}))
		s.tb.Cleanup(s.first.Close)
		return nil
	})
}

func (s *waeState) webFetchFollowsIt() error {
	return s.guarded(func() error {
		// Only the first server is an allowed destination: the recording egress
		// fails the scenario on any other request, the redirect target included.
		s.rec = egresstest.New(s.tb, s.first.URL)
		p, err := httpfetch.New(httpfetch.Config{}, httpfetch.Options{
			Egress: s.rec.Service(), Resolver: s.rec.Resolver(),
			Permits: func(_ context.Context, origin string) (egress.Permit, func(), error) {
				return permit.New(s.tb, httpfetch.PermitKind, origin), func() {}, nil
			},
		})
		if err != nil {
			return err
		}
		reg := web.New(web.Config{})
		if _, err := reg.RegisterFetch(waeSpyFetch{Provider: p, s: s}); err != nil {
			return err
		}
		set := webtools.NewWith(reg, webtools.Options{Resolver: s.rec.Resolver()})
		ts := s.pipeline(set, core.Config{Approval: approval.New(approval.Config{Registry: &waeApprover{asks: &s.asks}})})
		offered, res := s.call(ts, "", webtools.FetchName, `{"url":"`+s.first.URL+`/page"}`)
		if !offered {
			return errors.New("web_fetch was not offered")
		}
		s.fetchRes = res
		return nil
	})
}

func (s *waeState) theFetchFailsAtTheRedirectHop(code, addr string) error {
	return s.guarded(func() error {
		r := s.fetchRes
		if !r.IsError {
			return fmt.Errorf("web_fetch succeeded with %q; want %s", r.Text, code)
		}
		if n := s.fetchCalls.Load(); n != 1 {
			return fmt.Errorf("the http provider ran %d times; want once (the policy must not refuse the loopback page)", n)
		}
		err := s.fetchErr
		if string(herr.Kind(err)) != code || !errors.Is(err, guard.ErrForbiddenAddress) {
			return fmt.Errorf("the http provider failed with %v (reason %q); want %s", err, herr.Kind(err), code)
		}
		if !strings.Contains(err.Error(), "redirect hop") || !strings.Contains(err.Error(), addr) {
			return fmt.Errorf("the refusal %q does not name the redirect hop and %s", err, addr)
		}
		if r.Stage != tools.StageBody || !strings.Contains(r.Text, code) || !strings.Contains(r.Text, "redirect hop") {
			return fmt.Errorf("the model saw stage %q text %q; want the body's %s refusal at the redirect hop", r.Stage, r.Text, code)
		}
		if s.asks.Load() != 1 {
			return fmt.Errorf("the person was asked %d times; want once for the loopback page", s.asks.Load())
		}
		return nil
	})
}

func (s *waeState) theFirstServerSaw(n int) error {
	return s.guarded(func() error {
		if got := s.firstHits.Load(); got != int32(n) {
			return fmt.Errorf("the first server saw %d requests; want %d", got, n)
		}
		return nil
	})
}

func (s *waeState) noRequestReachesTheSecondAddress() error {
	return s.guarded(func() error {
		// The recording egress allows only the first server and fails the
		// scenario on any other request, so an empty tail proves the redirect
		// target (the second address) was never contacted.
		reqs := s.rec.Requests()
		if len(reqs) != 1 {
			return fmt.Errorf("%d requests left the egress; want only the first page", len(reqs))
		}
		for _, q := range reqs {
			if !strings.HasPrefix(q.URL, s.first.URL) {
				return fmt.Errorf("a request left for %s", q.URL)
			}
			if strings.Contains(q.URL, "169.254.169.254") {
				return fmt.Errorf("a request reached the metadata address: %s", q.URL)
			}
		}
		return nil
	})
}

// ---------------------------------------------------------------------------
// Scenario: Classifier table
// ---------------------------------------------------------------------------

func (s *waeState) theAddresses(tbl *godog.Table) error {
	for i, row := range tbl.Rows {
		if i == 0 {
			continue
		}
		if len(row.Cells) != 2 {
			return fmt.Errorf("row %d has %d cells; want address and class", i, len(row.Cells))
		}
		s.rows = append(s.rows, waeRow{addr: strings.TrimSpace(row.Cells[0].Value), class: strings.TrimSpace(row.Cells[1].Value)})
	}
	if len(s.rows) != 5 {
		return fmt.Errorf("the table holds %d addresses; want 5", len(s.rows))
	}
	return nil
}

func (s *waeState) theyAreClassified() error {
	s.classes, s.checks = map[string]guard.Class{}, map[string]error{}
	var pol guard.Policy
	for _, r := range s.rows {
		a, err := netip.ParseAddr(r.addr)
		if err != nil {
			return fmt.Errorf("%q is not an address: %w", r.addr, err)
		}
		s.classes[r.addr] = guard.Classify(a)
		s.checks[r.addr] = pol.Check(a)
	}
	return nil
}

func (s *waeState) eachAddressHasItsClass() error {
	var errs []error
	for _, r := range s.rows {
		if got := s.classes[r.addr].String(); got != r.class {
			errs = append(errs, fmt.Errorf("Classify(%s) = %s; want %s", r.addr, got, r.class))
		}
	}
	return errors.Join(errs...)
}

func (s *waeState) fourAreForbidden(a, b, c, d, code string) error {
	var errs []error
	for _, addr := range []string{a, b, c, d} {
		err, ok := s.checks[addr]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("%s was not classified", addr))
		case err == nil:
			errs = append(errs, fmt.Errorf("%s was allowed; want %s", addr, code))
		case string(herr.Kind(err)) != code || !errors.Is(err, guard.ErrForbiddenAddress):
			errs = append(errs, fmt.Errorf("%s refused with %v (%s); want %s", addr, err, herr.Kind(err), code))
		}
	}
	return errors.Join(errs...)
}

func (s *waeState) isAllowed(addr string) error {
	err, ok := s.checks[addr]
	if !ok {
		return fmt.Errorf("%s was not classified", addr)
	}
	if err != nil {
		return fmt.Errorf("%s was refused: %v", addr, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Same result shape across backends
// ---------------------------------------------------------------------------

// waeBackend is a fake search backend on httptest with its own wire format,
// wrapped in a provider that decodes it into the seam's one result shape.
type waeBackend struct {
	id      string
	srv     *httptest.Server
	client  *http.Client
	region  bool
	decode  func([]byte) ([]web.Source, error)
	mu      sync.Mutex
	queries []string
}

func (b *waeBackend) Info() web.ProviderInfo {
	info := web.ProviderInfo{ID: b.id, Label: "fake " + b.id}
	if b.region {
		info.Controls = []web.Control{web.ControlRegion}
	}
	return info
}

func (b *waeBackend) Check(context.Context, string) web.Availability {
	return web.Availability{Usable: true, Provider: b.id}
}

func (b *waeBackend) Search(ctx context.Context, r web.SearchRequest) (web.SearchResult, error) {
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

func (s *waeState) searchClient(rec *egresstest.Recorder, dest string) *http.Client {
	c, err := rec.Service().Client("web-search", permit.New(s.tb, "web-search", dest), egress.Options{Label: "fake search"})
	if err != nil {
		s.tb.Fatal(err)
	}
	return c
}

func (s *waeState) twoFakeSearchBackends(a, routeA, b, routeB string) error {
	return s.guarded(func() error {
		rec := egresstest.New(s.tb)
		// alpha: {"results":[{"title","url","snippet"}]}, applies a region.
		asrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q, region := r.URL.Query().Get("q"), r.URL.Query().Get("region")
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]string{
				{"title": "Alpha: " + q, "url": "https://alpha.example/" + url.PathEscape(q), "snippet": "Region " + region + " result for " + q + "."},
				{"title": "Alpha second", "url": "https://alpha.example/second", "snippet": ""},
			}})
		}))
		s.tb.Cleanup(asrv.Close)
		rec.Allow(asrv.URL)
		s.alpha = &waeBackend{id: a, srv: asrv, region: true, client: s.searchClient(rec, asrv.URL), decode: func(body []byte) ([]web.Source, error) {
			var v struct {
				Results []web.Source `json:"results"`
			}
			return v.Results, json.Unmarshal(body, &v)
		}}
		// beta: {"hits":[{"name","link","summary"}]}, no region control.
		bsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query().Get("q")
			_ = json.NewEncoder(w).Encode(map[string]any{"hits": []map[string]string{
				{"name": "Beta on " + q, "link": "https://beta.example/hit?q=" + url.QueryEscape(q), "summary": "A beta\nsummary  of " + q + "."},
			}})
		}))
		s.tb.Cleanup(bsrv.Close)
		rec.Allow(bsrv.URL)
		s.beta = &waeBackend{id: b, srv: bsrv, client: s.searchClient(rec, bsrv.URL), decode: func(body []byte) ([]web.Source, error) {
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
		reg := web.New(web.Config{SearchPreference: []web.Preference{
			{Route: routeA, Provider: a}, {Route: routeB, Provider: b},
		}})
		for _, p := range []*waeBackend{s.alpha, s.beta} {
			if _, err := reg.RegisterSearch(p); err != nil {
				return err
			}
		}
		s.searchTS = s.pipeline(webtools.New(reg, nil), core.Config{})
		return nil
	})
}

func (s *waeState) webSearchRunsOnEachRoute(q1, q2, region string) error {
	return s.guarded(func() error {
		args, err := json.Marshal(map[string]string{"queries": q1 + "\n" + q2, "region": region})
		if err != nil {
			return err
		}
		var got strings.Builder
		for _, route := range []string{"route/a", "route/b"} {
			offered, res := s.call(s.searchTS, route, webtools.SearchName, string(args))
			if !offered || res.IsError {
				return fmt.Errorf("%s: offered %v, result %+v", route, offered, res)
			}
			got.WriteString("# " + route + "\n" + res.Text + "\n")
		}
		if offered, _ := s.call(s.searchTS, "route/none", webtools.SearchName, string(args)); offered {
			return errors.New("web_search was offered on a route whose provider is ambiguous")
		}
		s.searchOut = got.String()
		return nil
	})
}

func (s *waeState) eachBackendAnsweredItsOwnRoute(n int) error {
	for _, b := range []*waeBackend{s.alpha, s.beta} {
		b.mu.Lock()
		q := slices.Clone(b.queries)
		b.mu.Unlock()
		if len(q) != n {
			return fmt.Errorf("backend %s ran %q; want its own route's %d queries", b.id, q, n)
		}
	}
	return nil
}

// bothResultsEqualGolden compares the normalized output with the impl's
// committed golden (the web tools package's testdata/web/search-result.golden).
func (s *waeState) bothResultsEqualGolden(name string) error {
	rel, ok := strings.CutPrefix(filepath.ToSlash(name), "testdata/")
	if !ok {
		return fmt.Errorf("%q is not under testdata/", name)
	}
	file, err := filepath.Abs(filepath.Join("..", "..", "..", "internal", "connect", "web", "tools", "testdata", filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	want, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("reading the committed golden: %w", err)
	}
	norm := strings.NewReplacer(s.alpha.srv.URL, "http://alpha.test", s.beta.srv.URL, "http://beta.test").Replace(s.searchOut)
	// Goldens are committed with LF; tolerate a CRLF checkout.
	w := strings.ReplaceAll(string(want), "\r\n", "\n")
	if norm != w {
		return fmt.Errorf("web_search output differs from %s:\n%s", file, golden.Diff(w, norm))
	}
	return nil
}

// ---------------------------------------------------------------------------
// Registration
// ---------------------------------------------------------------------------

func InitializeScenario_connectors_plugins_credentials_and_operations_web_access_and_egress_guard(ctx *godog.ScenarioContext) {
	s := &waeState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = waeState{tb: &waeTB{TB: waeOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.tb == nil {
			return c, err
		}
		s.tb.close()
		if err == nil {
			err = s.tb.err()
		}
		return c, err
	})

	ctx.Step(`^an httptest server whose page redirects to "([^"]*)"$`, s.anHTTPTestServerRedirectingTo)
	ctx.Step(`^web_fetch follows it with the loopback page approved once$`, s.webFetchFollowsIt)
	ctx.Step(`^the fetch fails "([^"]*)" at the redirect hop naming "([^"]*)"$`, s.theFetchFailsAtTheRedirectHop)
	ctx.Step(`^the first server saw exactly (\d+) requests?$`, s.theFirstServerSaw)
	ctx.Step(`^no request reaches the second address$`, s.noRequestReachesTheSecondAddress)

	ctx.Step(`^the addresses$`, s.theAddresses)
	ctx.Step(`^they are classified under the default policy$`, s.theyAreClassified)
	ctx.Step(`^each address has its expected class$`, s.eachAddressHasItsClass)
	ctx.Step(`^"([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)" are forbidden with "([^"]*)"$`, s.fourAreForbidden)
	ctx.Step(`^"([^"]*)" is allowed$`, s.isAllowed)

	ctx.Step(`^two fake search backends on httptest with different wire formats, "([^"]*)" preferred on "([^"]*)" and "([^"]*)" on "([^"]*)"$`, s.twoFakeSearchBackends)
	ctx.Step(`^web_search runs the queries "([^"]*)" and "([^"]*)" with region "([^"]*)" on each route$`, s.webSearchRunsOnEachRoute)
	ctx.Step(`^each backend answered only its own route's (\d+) queries$`, s.eachBackendAnsweredItsOwnRoute)
	ctx.Step(`^both results equal "([^"]*)" after normalization$`, s.bothResultsEqualGolden)
}

func TestE2E_connectors_plugins_credentials_and_operations_web_access_and_egress_guard(t *testing.T) {
	waeOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_web_access_and_egress_guard,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_web_access_and_egress_guard.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
