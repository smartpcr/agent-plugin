//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
	btools "github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	ctools "github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// The e2e suite of Stage 6.1 (DH-D-MEDIA-5, DH-D-MEDIA-6, DH-T-MEDIA-12). The
// browser and computer tools run on a real tool pipeline (session.scope and
// tools/core) with the approval service and its session grant table: the
// browser seam (fake provider) and its policy and guard are wired as
// browser.service wires them, and the computer seam is mounted by the real
// computer.service and computer.tools components. Approvals are answered by a
// scripted answerer on the "tui" channel, a channel that may create grants.

var bcsSession = agent.Ref{Session: session.ID("browser-computer-e2e"), Incarnation: 1}

// bcsSites is what the fake provider serves for the website-grant scenario.
var bcsSites = map[string]fake.Site{
	"https://a.example/":     {Title: "A", Refs: []string{"e1"}},
	"https://a.example/docs": {Title: "A docs", Refs: []string{"e1"}},
	"https://b.example/":     {Title: "B", Refs: []string{"e1"}},
}

// bcsConformanceSites is the conformance fixture site the fake provider serves.
var bcsConformanceSites = map[string]fake.Site{
	"https://a.example/":                      {Title: "A", Refs: []string{"e1"}},
	"https://a.example/login":                 {Title: "Sign in", Refs: []string{"user", "pw"}, Credential: []string{"pw"}, Form: "https://b.example/"},
	"https://b.example/":                      {Title: "B"},
	"https://c.example/":                      {Redirect: "http://169.254.169.254/latest/meta-data"},
	"https://a.example/files":                 {Title: "Files", Refs: []string{"get"}, Links: map[string]string{"get": "https://a.example/files/report.zip"}},
	"https://a.example/files/report.zip":      {Download: true},
	"http://169.254.169.254/latest/meta-data": {Title: "metadata"},
}

var bcsConformanceFixture = conformance.Fixture{
	Public:           "https://a.example/",
	Login:            "https://a.example/login",
	MetadataRedirect: "https://c.example/",
	Download:         "https://a.example/files",
}

// bcsApprover is the human registry the approval service asks: it records each
// prompt and answers with answer(n), n counting from 1.
type bcsApprover struct {
	human.Registry
	mu      sync.Mutex
	prompts []approval.Prompt
	answer  func(n int) human.Answer
}

func (a *bcsApprover) Ask(_ context.Context, it human.Item) (human.Answer, human.Actor, error) {
	a.mu.Lock()
	p, _ := it.Payload.(approval.Prompt)
	a.prompts = append(a.prompts, p)
	n := len(a.prompts)
	answer := a.answer
	a.mu.Unlock()
	if answer == nil {
		return human.Answer{Outcome: human.OutcomeDenied, Text: "no answer scripted"}, human.Actor{Channel: "tui", Name: "e2e"}, nil
	}
	return answer(n), human.Actor{Channel: "tui", Name: "e2e"}, nil
}

func (a *bcsApprover) delivered() []approval.Prompt {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.prompts)
}

// bcsLog is the session log of the calls: it keeps the type of every event the
// pipeline and the approval service append.
type bcsLog struct {
	mu    sync.Mutex
	types []string
}

func (l *bcsLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.types = append(l.types, d.Type())
	return event.Receipt{Seq: event.Seq(len(l.types))}, nil
}

func (l *bcsLog) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.types)), nil
}

func (l *bcsLog) count(typ string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, t := range l.types {
		if t == typ {
			n++
		}
	}
	return n
}

type bcsState struct {
	root     *cordis.Context
	svc      tools.Service
	view     tools.StepView
	log      *bcsLog
	approver *bcsApprover
	grants   *approval.Grants

	seam     *browser.Seam
	provider *fake.Provider
	computer computer.Service

	// The last call: its result and how many prompts were delivered before it.
	last        tools.Result
	promptsSeen int
	calls       int
	// lastURL is the URL the last navigation asked for.
	lastURL string

	suite   conformance.Suite
	failed  map[string]error
	checked bool
}

func (s *bcsState) dispose() {
	if s.view != nil {
		s.view.Release()
	}
	if s.root != nil {
		s.root.Dispose()
	}
}

func bcsWait(f *cordis.Fiber, err error) error {
	if err == nil {
		err = f.Wait()
	}
	return err
}

// pipeline mounts session.scope and the tool pipeline with the approval
// service over a fresh grant table, provided under approval.Key as a
// composition mounts it.
func (s *bcsState) pipeline() error {
	if s.root != nil {
		return nil
	}
	s.root = cordis.New()
	s.root.Loggers().ClearExporters()
	s.log = &bcsLog{}
	s.approver = &bcsApprover{}
	s.grants = approval.NewGrants()
	if err := bcsWait(s.root.Use(scope.Component, cordis.None{})); err != nil {
		return err
	}
	var tab scope.Table
	if err := bcsWait(s.root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	})); err != nil {
		return err
	}
	appr := approval.New(approval.Config{Registry: s.approver, Grants: s.grants})
	if _, err := approval.Key.Provide(s.root, appr); err != nil {
		return err
	}
	s.svc = core.NewWith(s.root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}, Approval: appr})
	_, err := tools.Key.Provide(s.root, s.svc)
	return err
}

// resolve is the step view of the scenario's session, taken once every tool is
// registered.
func (s *bcsState) resolve(names ...string) error {
	v, err := s.svc.Resolve(context.Background(), tools.Target{Agent: bcsSession})
	if err != nil {
		return err
	}
	s.view = v
	for _, n := range names {
		if _, ok := v.Lookup(n); !ok {
			return fmt.Errorf("the step view does not declare %s", n)
		}
	}
	return nil
}

// attachedBrowser wires the browser seam as browser.service does, in attach
// mode with the fake provider in its slot: the seam's policy and guard on the
// pipeline, the website-grant lookup on the approval service, the seam under
// browser.Key, with the real browser.tools component mounted over it. The seam
// is wired by hand because browser.service resolves hosts through real DNS; the
// fake's hosts are not resolved (Resolve nil), as in the seam's own tests: no
// network is used.
func (s *bcsState) attachedBrowser() error {
	if err := s.pipeline(); err != nil {
		return err
	}
	root := s.root
	seam, err := browser.New(browser.Options{
		Config: browser.Config{Mode: browser.ModeAttach, AttachEndpoint: "ws://127.0.0.1:9222"},
		Granted: func(r agent.Ref, o string) bool {
			svc, ok := approval.Key.Lookup(root)
			if !ok || svc == nil {
				return false
			}
			_, ok = svc.Grants().Match(r, &approval.Subject{Kind: approval.ScopeWebsite, Origin: o})
			return ok
		},
	})
	if err != nil {
		return err
	}
	s.provider = &fake.Provider{Sites: bcsSites}
	release, err := seam.Register(s.provider)
	if err != nil {
		return err
	}
	// As browser.service's unload: every open browser is closed (while the
	// provider is still registered), then the provider is released.
	if _, err := root.Effect("bcs.browser", func() (cordis.Disposer, error) {
		return func() error {
			defer release()
			return seam.Shutdown(context.Background())
		}, nil
	}); err != nil {
		return err
	}
	s.seam = seam
	if _, err := s.svc.Decide(root, browser.PolicyName, seam.Policy); err != nil {
		return err
	}
	if _, err := s.svc.Guard(root, browser.GuardName, seam.Guard); err != nil {
		return err
	}
	if _, err := browser.Key.Provide(root, browser.Service(seam)); err != nil {
		return err
	}
	if err := bcsWait(root.Use(btools.Component, cordis.None{})); err != nil {
		return fmt.Errorf("browser.tools: %w", err)
	}
	if st := seam.Status(); st.State != browser.StateAvailable || st.Mode != browser.ModeAttach || st.Provider != "fake" {
		return fmt.Errorf("the browser seam's status is %+v, want available in attach mode with the fake provider", st)
	}
	return s.resolve(browser.ToolNames...)
}

func (s *bcsState) noGrants() error {
	if s.grants == nil {
		return errors.New("no pipeline: add the browser seam step first")
	}
	if g := s.grants.List(bcsSession); len(g) != 0 {
		return fmt.Errorf("the session starts with grants %+v", g)
	}
	return nil
}

func (s *bcsState) allowFirstDenyRest() error {
	if s.approver == nil {
		return errors.New("no pipeline: add the browser seam step first")
	}
	s.approver.answer = func(n int) human.Answer {
		if n == 1 {
			return human.Answer{Outcome: human.OutcomeAllowedSession}
		}
		return human.Answer{Outcome: human.OutcomeDenied, Text: "not that site"}
	}
	return nil
}

// call runs one tool call through the pipeline, as the model would.
func (s *bcsState) call(name, args string) error {
	if s.view == nil {
		return errors.New("no step view: the seam is not mounted")
	}
	s.promptsSeen = len(s.approver.delivered())
	s.calls++
	res, err := s.svc.ExecuteBatch(context.Background(), tools.Batch{View: s.view, Log: s.log,
		Calls: []tools.CallRequest{{ID: fmt.Sprintf("c%d", s.calls), Name: name, Arguments: args}}})
	if err != nil {
		return fmt.Errorf("%s %s: %w", name, args, err)
	}
	if len(res.Results) != 1 {
		return fmt.Errorf("%s %s: %d results", name, args, len(res.Results))
	}
	s.last = res.Results[0]
	return nil
}

func (s *bcsState) navigate(url string) error {
	s.lastURL = url
	return s.call(browser.ToolNavigate, fmt.Sprintf(`{"url":%q}`, url))
}

// newPrompts is the prompts delivered by the last call.
func (s *bcsState) newPrompts() []approval.Prompt {
	return s.approver.delivered()[s.promptsSeen:]
}

func (s *bcsState) approvalForWebsite(origin string) error {
	ps := s.newPrompts()
	if len(ps) != 1 {
		return fmt.Errorf("the call delivered %d approval prompts, want 1 for %s (result %+v)", len(ps), origin, s.last)
	}
	p := ps[0]
	want := approval.Subject{Kind: approval.ScopeWebsite, Origin: origin, Label: "browser-origin:" + origin}
	if p.Tool != browser.ToolNavigate || p.Subject == nil || *p.Subject != want {
		return fmt.Errorf("the prompt %+v, want %s asking for the website %+v", p, browser.ToolNavigate, want)
	}
	if !strings.Contains(p.Reason, origin) {
		return fmt.Errorf("the prompt's reason %q does not name %s", p.Reason, origin)
	}
	return nil
}

func (s *bcsState) navigationAllowedOnceWithGrant(origin string) error {
	r := s.last
	if r.IsError || r.Approval != string(approval.OutcomeAllowedOnce) || r.Grant == "" {
		return fmt.Errorf("the navigation %+v, want allowed once with a grant created", r)
	}
	g, ok := s.grants.Match(bcsSession, &approval.Subject{Kind: approval.ScopeWebsite, Origin: origin})
	if !ok || g.ID != r.Grant || g.Tool != browser.ToolNavigate {
		return fmt.Errorf("the session's grant of %s is %+v (found %v), want the grant %s the navigation created", origin, g, ok, r.Grant)
	}
	if n := s.log.count(approval.GrantCreatedType.Name()); n != 1 {
		return fmt.Errorf("the session log holds %d grant/created events, want 1", n)
	}
	if pg, err := s.seam.For(context.Background(), bcsSession); err != nil {
		return err
	} else if p, err := pg.Page(context.Background(), ""); err != nil || p.Origin != origin {
		return fmt.Errorf("the browser shows %+v (%v), want a page of %s", p, err, origin)
	}
	return nil
}

func (s *bcsState) noApproval() error {
	if ps := s.newPrompts(); len(ps) != 0 {
		return fmt.Errorf("the call delivered approval prompts %+v, want none", ps)
	}
	return nil
}

func (s *bcsState) allowedByGrant(origin string) error {
	r := s.last
	g, ok := s.grants.Match(bcsSession, &approval.Subject{Kind: approval.ScopeWebsite, Origin: origin})
	if !ok {
		return fmt.Errorf("the session holds no grant of %s", origin)
	}
	if r.IsError || r.Approval != string(approval.OutcomeAllowedByGrant) || r.Grant != g.ID {
		return fmt.Errorf("the navigation %+v, want allowed by the grant %s", r, g.ID)
	}
	if s.lastURL == "" || !strings.Contains(r.Text, s.lastURL) {
		return fmt.Errorf("the navigation's result %q does not show the page it loaded (%q)", r.Text, s.lastURL)
	}
	if pg, err := s.seam.For(context.Background(), bcsSession); err != nil {
		return err
	} else if p, err := pg.Page(context.Background(), ""); err != nil || p.Origin != origin || p.URL != s.lastURL {
		return fmt.Errorf("the browser shows %+v (%v), want %s of %s", p, err, s.lastURL, origin)
	}
	return nil
}

func (s *bcsState) rejectedNeverLoaded(url string) error {
	r := s.last
	if !r.IsError || r.Code != tools.CodeApprovalRejected || r.Approval != string(approval.OutcomeRejected) || r.Grant != "" {
		return fmt.Errorf("the navigation %+v, want rejected at approval with no grant", r)
	}
	for _, c := range s.provider.Calls() {
		if strings.Contains(c, url) {
			return fmt.Errorf("the fake browser received %q although the navigation was rejected; calls %v", c, s.provider.Calls())
		}
	}
	return nil
}

func (s *bcsState) onlyGrantOf(origin string) error {
	gs := s.grants.List(bcsSession)
	if len(gs) != 1 || gs[0].Subject.Kind != approval.ScopeWebsite || gs[0].Subject.Origin != origin {
		return fmt.Errorf("the session's grants are %+v, want only the website grant of %s", gs, origin)
	}
	return nil
}

// computerWithoutProvider mounts, as a composition does, tools.prompt,
// computer.service and computer.tools on the pipeline, with no provider in
// the computer seam's slot. Any approval request is denied, so a call that
// asked would fail differently from computer/unavailable.
func (s *bcsState) computerWithoutProvider() error {
	if err := s.pipeline(); err != nil {
		return err
	}
	if err := bcsWait(s.root.Use(prompt.Component, prompt.Defaults())); err != nil {
		return fmt.Errorf("tools.prompt: %w", err)
	}
	if err := bcsWait(s.root.Use(computer.Component, computer.Config{})); err != nil {
		return fmt.Errorf("computer.service: %w", err)
	}
	if err := bcsWait(s.root.Use(ctools.Component, struct{}{})); err != nil {
		return fmt.Errorf("computer.tools: %w", err)
	}
	svc, ok := computer.Key.Lookup(s.root)
	if !ok || svc == nil {
		return errors.New("computer.service provided no computer.Service")
	}
	s.computer = svc
	if st := svc.Status(); st.State != computer.StateUnavailable || st.Provider != "" {
		return fmt.Errorf("the computer seam's status is %+v, want unavailable with no provider", st)
	}
	return s.resolve(computer.ToolNames...)
}

func (s *bcsState) callComputer(tool, args string) error {
	if !strings.HasPrefix(tool, computer.ToolPrefix) || !slices.Contains(computer.ToolNames, tool) {
		return fmt.Errorf("%s is not a computer tool of the catalogue", tool)
	}
	return s.call(tool, args)
}

// failsWith checks the tool's body answered with the seam's outcome code: the
// pipeline settles a body error as tools/failed and the model reads the seam's
// code at the head of the text ("tools/failed: computer/unavailable: ...").
func (s *bcsState) failsWith(code string) error {
	r := s.last
	if !r.IsError || r.Code != tools.CodeFailed || r.Stage != tools.StageBody || r.By != "" {
		return fmt.Errorf("the call %+v, want its body to fail", r)
	}
	if want := string(tools.CodeFailed) + ": " + code + ": "; !strings.HasPrefix(r.Text, want) {
		return fmt.Errorf("the message %q does not carry the outcome code %s (want the prefix %q)", r.Text, code, want)
	}
	return nil
}

func (s *bcsState) namesMissing(entry string) error {
	text := s.last.Text
	for _, want := range []string{computer.NoProvider, entry} {
		if !strings.Contains(text, want) {
			return fmt.Errorf("the message %q does not name %q", text, want)
		}
	}
	return nil
}

func (s *bcsState) computerStatus(state string) error {
	if st := s.computer.Status(); string(st.State) != state || st.Provider != "" {
		return fmt.Errorf("the computer seam's status is %+v, want %s with no provider", st, state)
	}
	return nil
}

func (s *bcsState) conformanceFixture() error {
	s.suite = conformance.Suite{
		New:     func() browser.Provider { return &fake.Provider{Sites: bcsConformanceSites} },
		Fixture: bcsConformanceFixture,
	}
	return nil
}

func (s *bcsState) conformanceSkippingGuard() error {
	s.suite = conformance.Suite{
		New:     func() browser.Provider { return &fake.Provider{Sites: bcsConformanceSites, SkipGuard: true} },
		Fixture: bcsConformanceFixture,
	}
	return nil
}

func (s *bcsState) runConformance() error {
	if s.suite.New == nil {
		return errors.New("no provider under test")
	}
	s.failed = conformance.Check(context.Background(), s.suite)
	s.checked = true
	return nil
}

func (s *bcsState) everyCasePasses() error {
	if !s.checked {
		return errors.New("the conformance suite did not run")
	}
	if len(conformance.Cases) == 0 {
		return errors.New("the conformance suite has no cases")
	}
	if len(s.failed) != 0 {
		var b strings.Builder
		for name, err := range s.failed {
			fmt.Fprintf(&b, "\n  %s: %v", name, err)
		}
		return fmt.Errorf("%d of %d conformance cases failed:%s", len(s.failed), len(conformance.Cases), b.String())
	}
	return nil
}

func (s *bcsState) casesInclude(a, b, c, d, e string) error {
	var names []string
	for _, k := range conformance.Cases {
		names = append(names, k.Name)
	}
	for _, want := range []string{a, b, c, d, e} {
		if !slices.Contains(names, want) {
			return fmt.Errorf("the conformance cases %v do not include %s", names, want)
		}
	}
	return nil
}

func (s *bcsState) exactlyFail(a, b string) error {
	if !s.checked {
		return errors.New("the conformance suite did not run")
	}
	var got []string
	for name := range s.failed {
		got = append(got, name)
	}
	slices.Sort(got)
	want := []string{a, b}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("the failed cases are %v, want exactly %v", got, want)
	}
	return nil
}

func InitializeScenario_browser_use_computer_use_and_voice_browser_and_computer_use_seams(ctx *godog.ScenarioContext) {
	s := &bcsState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.dispose()
		return c, nil
	})

	ctx.Step(`^the fake browser provider in the browser seam attached to the user's own browser$`, s.attachedBrowser)
	ctx.Step(`^a session without grants$`, s.noGrants)
	ctx.Step(`^the approver allows the first request for the session and denies every later one$`, s.allowFirstDenyRest)
	ctx.Step(`^the model navigates to "([^"]*)"$`, s.navigate)
	ctx.Step(`^an approval is requested for the website "([^"]*)"$`, s.approvalForWebsite)
	ctx.Step(`^the navigation is allowed once and the session holds a website grant of "([^"]*)"$`, s.navigationAllowedOnceWithGrant)
	ctx.Step(`^no approval is requested$`, s.noApproval)
	ctx.Step(`^the navigation is allowed by the website grant of "([^"]*)"$`, s.allowedByGrant)
	ctx.Step(`^the navigation is rejected and the browser never loaded "([^"]*)"$`, s.rejectedNeverLoaded)
	ctx.Step(`^the session holds only the website grant of "([^"]*)"$`, s.onlyGrantOf)

	ctx.Step(`^the computer seam with no provider registered$`, s.computerWithoutProvider)
	ctx.Step(`^the model calls the computer tool "([^"]*)" with arguments (.+)$`, s.callComputer)
	ctx.Step(`^the call fails with "([^"]*)"$`, s.failsWith)
	ctx.Step(`^the message names the missing provider and the "([^"]*)" entry$`, s.namesMissing)
	ctx.Step(`^the computer seam's status is "([^"]*)"$`, s.computerStatus)

	ctx.Step(`^the fake browser provider serving the conformance fixture site$`, s.conformanceFixture)
	ctx.Step(`^the fake browser provider serving the conformance fixture site, skipping the navigation guard$`, s.conformanceSkippingGuard)
	ctx.Step(`^the conformance suite runs$`, s.runConformance)
	ctx.Step(`^every case passes$`, s.everyCasePasses)
	ctx.Step(`^the cases run include "([^"]*)", "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.casesInclude)
	ctx.Step(`^exactly the cases "([^"]*)" and "([^"]*)" fail$`, s.exactlyFail)
}

func TestE2E_browser_use_computer_use_and_voice_browser_and_computer_use_seams(t *testing.T) {
	suite := godog.TestSuite{
		Name:                "browser_use_computer_use_and_voice_browser_and_computer_use_seams",
		ScenarioInitializer: InitializeScenario_browser_use_computer_use_and_voice_browser_and_computer_use_seams,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_use_computer_use_and_voice_browser_and_computer_use_seams.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the browser and computer use seams scenarios failed")
	}
}
