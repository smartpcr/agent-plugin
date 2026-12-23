//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsermcp"
)

// The e2e suite of Stage 6.3 (DH-D-XCUA-3, C205, DH-T-XCUA-6): x.browser.mcp's
// provider in the browser seam's slot, with service:stub-mcp (testkit/stubmcp,
// built here and started as a real stdio child per session) as its server in
// the playwright recipe's place. The guard proxy asks the seam's guard about
// each request and sends what it allows through egress under a per-origin
// web-fetch permit from a real sharing gate (browsermcp.GatePermits).

const bmsFeature = "browser_use_computer_use_and_voice_browser_mcp_swap.feature"

// bmsSession is the session the guard-proxy scenario opens its browser for.
var bmsSession = agent.Ref{Session: "browser-mcp-swap-e2e", Incarnation: 1}

// bmsStub is the stub-mcp program, built by each run of the suite's test
// function before suite.Run, on that test's goroutine and into its temp dir:
// a build failure fails the test directly, and a second run in the same
// process (e.g. -count=2) rebuilds instead of reusing a removed temp dir.
var bmsStub string

type bmsState struct {
	bin  string
	site *stubmcp.Site
	srv  *httptest.Server
	eg   *egress.Service

	// permits is the provider's permit source; asked records each origin the
	// guard proxy asked it for.
	permits browsermcp.Permits
	mu      sync.Mutex
	asked   []string
	owner   context.CancelFunc

	opts browsermcp.Options
	// slot is the provider registered in seam; providers holds only the
	// conformance suite's per-case providers, so it counts the cases.
	slot      *browsermcp.Provider
	providers []*browsermcp.Provider
	seam      *browser.Seam
	release   func()
	b         browser.Browser

	failed  map[string]error
	checked bool
	lastErr error
}

func (s *bmsState) dispose() {
	ctx := context.Background()
	if s.b != nil {
		_ = s.b.Close(ctx)
	}
	if s.release != nil {
		s.release()
	}
	if s.seam != nil {
		_ = s.seam.Shutdown(ctx)
	}
	s.mu.Lock()
	ps := slices.Clone(s.providers)
	s.mu.Unlock()
	if s.slot != nil {
		ps = append(ps, s.slot)
	}
	for _, p := range ps {
		_ = p.Close(ctx)
	}
	if s.owner != nil {
		s.owner()
	}
	if s.srv != nil {
		s.srv.Close()
	}
}

func (s *bmsState) stubBuilt() error {
	if bmsStub == "" {
		return errors.New("stubmcp.Build returned no program")
	}
	if _, err := os.Stat(bmsStub); err != nil {
		return fmt.Errorf("the built stub-mcp program: %w", err)
	}
	s.bin = bmsStub
	return nil
}

// siteServed serves stubmcp's fixture site on a loopback test listener and
// routes every host there through the egress service's proxy setting, so
// a.example, b.example and c.example are hosts of that one listener.
func (s *bmsState) siteServed() error {
	s.site = &stubmcp.Site{}
	s.srv = httptest.NewServer(s.site)
	u, err := url.Parse(s.srv.URL)
	if err != nil {
		return err
	}
	s.eg = egress.New(egress.Config{Proxy: http.ProxyURL(u)})
	return nil
}

// gateOptsIn builds a real sharing gate with web-fetch on for only granted;
// the provider asks it through browsermcp.GatePermits, as the component does.
func (s *bmsState) gateOptsIn(granted, ungranted string) error {
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.WebFetch: {Enabled: true, Origins: []string{granted}},
	}}, nil)
	if _, err := gate.PermitTo(context.Background(), sharing.WebFetch, ungranted); !herr.Has(err, sharing.ReasonOriginNotAllowed) {
		return fmt.Errorf("the gate's answer for %s is %v, want %s", ungranted, err, sharing.ReasonOriginNotAllowed)
	}
	owner, cancel := context.WithCancel(context.Background())
	s.owner = cancel
	inner := browsermcp.GatePermits(gate, owner)
	s.permits = func(ctx context.Context, origin string) (egress.Permit, func(), error) {
		s.mu.Lock()
		s.asked = append(s.asked, origin)
		s.mu.Unlock()
		return inner(ctx, origin)
	}
	return nil
}

// newCaseProvider builds one conformance case's provider and records it so
// noneRunning and dispose close it.
func (s *bmsState) newCaseProvider() (*browsermcp.Provider, error) {
	p, err := browsermcp.New(s.opts)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.providers = append(s.providers, p)
	s.mu.Unlock()
	return p, nil
}

// providerInSlot configures the swap provider to run the stub in recipe's
// place and registers it in a fresh seam; dispose closes it.
func (s *bmsState) providerInSlot(recipe string) error {
	if s.bin == "" || s.eg == nil {
		return errors.New("the stub server and the fixture site come first")
	}
	permits := s.permits
	if permits == nil {
		// The conformance scenario's sharing gate opts in every fixture origin.
		gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
			sharing.WebFetch: {Enabled: true, Origins: []string{"http://a.example", "http://b.example", "http://c.example", "http://169.254.169.254"}},
		}}, nil)
		owner, cancel := context.WithCancel(context.Background())
		s.owner = cancel
		permits = browsermcp.GatePermits(gate, owner)
	}
	s.opts = browsermcp.Options{
		Config:  browsermcp.Config{Recipe: recipe, Command: s.bin},
		Launch:  sandbox.Trusted("e2e fixture: the stub browser MCP server"),
		Egress:  s.eg,
		Permits: permits,
	}
	p, err := browsermcp.New(s.opts)
	if err != nil {
		return err
	}
	s.slot = p
	if err := p.Check(); err != nil {
		return fmt.Errorf("the provider cannot find the stub program: %w", err)
	}
	if got := p.Info().Name; got != recipe {
		return fmt.Errorf("the provider is named %q, want the recipe %q", got, recipe)
	}
	if s.seam, err = browser.New(browser.Options{}); err != nil {
		return err
	}
	if s.release, err = s.seam.Register(p); err != nil {
		return err
	}
	if st := s.seam.Status(); st.State != browser.StateAvailable || st.Provider != recipe {
		return fmt.Errorf("the seam's status is %+v, want available with %s", st, recipe)
	}
	return nil
}

func (s *bmsState) runConformance() error {
	if s.opts.Egress == nil {
		return errors.New("no swap provider is configured")
	}
	s.failed = conformance.Check(context.Background(), conformance.Suite{
		New: func() browser.Provider {
			p, err := s.newCaseProvider()
			if err != nil {
				panic(fmt.Sprintf("browsermcp.New: %v", err))
			}
			return p
		},
		Fixture: conformance.Fixture{
			Public:           stubmcp.SitePublic,
			Login:            stubmcp.SiteLogin,
			MetadataRedirect: stubmcp.SiteRedirect,
			Download:         stubmcp.SiteDownload,
		},
	})
	s.checked = true
	return nil
}

func (s *bmsState) everyCasePasses() error {
	if !s.checked {
		return errors.New("the conformance suite did not run")
	}
	if len(conformance.Cases) == 0 {
		return errors.New("the conformance suite has no cases")
	}
	if len(s.failed) == 0 {
		return nil
	}
	var b strings.Builder
	for _, c := range conformance.Cases {
		if err, ok := s.failed[c.Name]; ok {
			fmt.Fprintf(&b, "\n  %s: %v", c.Name, err)
		}
	}
	return fmt.Errorf("%d of %d conformance cases failed:%s", len(s.failed), len(conformance.Cases), b.String())
}

func (s *bmsState) everyCaseOwnProvider() error {
	s.mu.Lock()
	n := len(s.providers)
	s.mu.Unlock()
	if n != len(conformance.Cases) {
		return fmt.Errorf("%d swap providers were built for %d cases", n, len(conformance.Cases))
	}
	return nil
}

func (s *bmsState) casesInclude(a, b, c, d, e string) error {
	var names []string
	for _, k := range conformance.Cases {
		names = append(names, k.Name)
	}
	for _, want := range []string{a, b, c, d, e} {
		if !slices.Contains(names, want) {
			return fmt.Errorf("the conformance cases %v do not include %s", names, want)
		}
		if err, ok := s.failed[want]; ok {
			return fmt.Errorf("the case %s failed: %v", want, err)
		}
	}
	return nil
}

// noneRunning checks that releasing each case's seam stopped every server its
// provider started, so a case leaves no stub child behind.
func (s *bmsState) noneRunning() error {
	s.mu.Lock()
	ps := slices.Clone(s.providers)
	s.mu.Unlock()
	for i, p := range ps {
		if n := p.Running(); n != 0 {
			return fmt.Errorf("the provider of case %s still runs %d servers", conformance.Cases[i].Name, n)
		}
		if err := p.Close(context.Background()); err != nil {
			return fmt.Errorf("closing the provider of case %s: %w", conformance.Cases[i].Name, err)
		}
	}
	return nil
}

func (s *bmsState) browserOf() (browser.Browser, error) {
	if s.seam == nil {
		return nil, errors.New("no swap provider is in a seam's slot")
	}
	if s.b != nil {
		return s.b, nil
	}
	b, err := s.seam.For(context.Background(), bmsSession)
	if err != nil {
		return nil, fmt.Errorf("the seam could not open the session's browser: %w", err)
	}
	s.b = b
	return b, nil
}

func (s *bmsState) open(u string) error {
	b, err := s.browserOf()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, s.lastErr = b.Navigate(ctx, "", u)
	return nil
}

func (s *bmsState) refusedNamingPermit(reason string) error {
	if s.lastErr == nil {
		return fmt.Errorf("the open succeeded, want %s", reason)
	}
	if !herr.Has(s.lastErr, herr.Reason(reason)) {
		return fmt.Errorf("the open failed with %v, want %s", s.lastErr, reason)
	}
	if want := browsermcp.PermitKind + " sharing permit"; !strings.Contains(s.lastErr.Error(), want) {
		return fmt.Errorf("the refusal %q does not name the %s", s.lastErr, want)
	}
	return nil
}

func (s *bmsState) gateAskedFor(origin string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.asked, origin) {
		return fmt.Errorf("the guard proxy asked the sharing gate for %v, not %s", s.asked, origin)
	}
	return nil
}

func (s *bmsState) noRequest(host string) error {
	if n := s.site.Hits(host); n != 0 {
		return fmt.Errorf("%s received %d requests, want none", host, n)
	}
	return nil
}

func (s *bmsState) aRequest(host string) error {
	if n := s.site.Hits(host); n == 0 {
		return fmt.Errorf("%s received no request", host)
	}
	return nil
}

func (s *bmsState) tabShows(u string) error {
	if s.lastErr != nil && !herr.Has(s.lastErr, browser.ReasonNavigationRefused) {
		return fmt.Errorf("the last open failed: %w", s.lastErr)
	}
	b, err := s.browserOf()
	if err != nil {
		return err
	}
	pg, err := b.Page(context.Background(), "")
	if err != nil {
		return err
	}
	if pg.URL != u {
		return fmt.Errorf("the tab shows %q, want %q", pg.URL, u)
	}
	return nil
}

// clickLinkTo clicks the snapshot ref whose link the stub site points at u
// (the "To B" link of a.example's page).
func (s *bmsState) clickLinkTo(u string) error {
	b, err := s.browserOf()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if err != nil {
		return err
	}
	label := map[string]string{stubmcp.SiteOther: `"To B"`}[u]
	if label == "" {
		return fmt.Errorf("the fixture page has no link to %s", u)
	}
	ref := ""
	for _, line := range strings.Split(sn.Text, "\n") {
		if !strings.Contains(line, label) {
			continue
		}
		for _, r := range sn.Refs {
			if strings.Contains(line, "ref="+r+"]") {
				ref = r
			}
		}
	}
	if ref == "" {
		return fmt.Errorf("no ref of %v is the link %s in the snapshot:\n%s", sn.Refs, label, sn.Text)
	}
	s.lastErr = b.Click(ctx, "", browser.Target{Ref: ref})
	return nil
}

// bmsKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var bmsKW map[string][]string

func bmsKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(bmsFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

type bmsTraced struct {
	id, text string
	done     bool
}

// bmsTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type bmsTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []bmsTraced
	start   time.Time
	failed  bool
}

func (tr *bmsTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = bmsTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(bmsKW[tr.name]) {
			kw = bmsKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, bmsTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := bmsKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_browser_use_computer_use_and_voice_browser_mcp_swap(ctx *godog.ScenarioContext) {
	s := &bmsState{}
	(&bmsTrace{}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	ctx.Step(`^the stub browser MCP server built from testkit/stubmcp$`, s.stubBuilt)
	ctx.Step(`^the stubmcp fixture site served on a loopback listener$`, s.siteServed)
	ctx.Step(`^the sharing gate opts in only "([^"]*)" to web-fetch, so "([^"]*)" holds no grant$`, s.gateOptsIn)
	ctx.Step(`^the swap provider with the "([^"]*)" recipe running the stub browser MCP in the browser seam's slot$`, s.providerInSlot)

	ctx.Step(`^the conformance suite runs$`, s.runConformance)
	ctx.Step(`^every case passes$`, s.everyCasePasses)
	ctx.Step(`^every case ran on its own swap provider$`, s.everyCaseOwnProvider)
	ctx.Step(`^the cases run include "([^"]*)", "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.casesInclude)
	ctx.Step(`^no stub browser MCP server is left running$`, s.noneRunning)

	ctx.Step(`^the server is asked to open "([^"]*)"$`, s.open)
	ctx.Step(`^the open is refused with "([^"]*)" naming the web-fetch sharing permit$`, s.refusedNamingPermit)
	ctx.Step(`^the guard proxy asked the sharing gate for "([^"]*)"$`, s.gateAskedFor)
	ctx.Step(`^"([^"]*)" received no request$`, s.noRequest)
	ctx.Step(`^"([^"]*)" received a request$`, s.aRequest)
	ctx.Step(`^the session's tab shows "([^"]*)"$`, s.tabShows)
	ctx.Step(`^the model clicks the page's link to "([^"]*)"$`, s.clickLinkTo)
}

func TestE2E_browser_use_computer_use_and_voice_browser_mcp_swap(t *testing.T) {
	bmsStub = stubmcp.Build(t)
	var err error
	if bmsKW, err = bmsKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "browser_use_computer_use_and_voice_browser_mcp_swap",
		ScenarioInitializer: InitializeScenario_browser_use_computer_use_and_voice_browser_mcp_swap,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{bmsFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the browser MCP swap scenarios failed")
	}
}
