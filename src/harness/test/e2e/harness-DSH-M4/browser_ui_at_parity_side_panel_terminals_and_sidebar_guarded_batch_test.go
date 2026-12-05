//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Stage 8.6 (implementation-plan.md), side panel terminals and sidebar guarded
// batch (DH-S-42):
//
//   - No open-in control while H-20 is open (golden, TC-31): ui/sessionpanel's
//     routes, served by the real host/web as the owner, draw the panel of a
//     local session; it must equal the committed
//     testdata/ui/sidepanel.golden, carry no "open in" control and leave
//     /sessions/{sid}/panel/open-in unrouted (404).
//   - xterm island survives reload (service:chromium, TC-31 browser half): the
//     probe testdata/ui/terminal_reload_probe.go.txt is overlaid into
//     internal/testkit/web (go test -overlay; the source tree is untouched)
//     and run as a child go test under the scenario tag over the keyless
//     browser lane: the built testhook dsh web, the side panel's New terminal,
//     top in it (a PowerShell process table on Windows, which has no top), a
//     reload, and the island read again.
//   - Guarded DH-E-UISIDE-1 with two processes (service:chromium,
//     service:dsh-process): the probe testdata/ui/uiside_probe.go.txt is
//     overlaid into internal/testkit/scenarios and runs under scenario.Run
//     with DSH_BIN the dsh built here, a scratch home, two tabs and a second
//     dsh process (session export and import on the same home); its row is
//     read back from DSH_SCENARIO_REPORT.
//
// The browser is DSH_BROWSER, else the machine's Chrome; a failed preflight
// fails the scenario, never skips it.

var stsOuterT *testing.T

// stsBin is the dsh built from this checkout (DSH_BIN of the UISIDE-1 probe).
var stsBin string

const (
	stsTermDir    = "internal/testkit/web"
	stsTermName   = "TestE2ESTSTerminalReload"
	stsTermFile   = "zz_e2e_sts_terminal_test.go"
	stsTermSource = "testdata/ui/terminal_reload_probe.go.txt"

	stsSideDir    = "internal/testkit/scenarios"
	stsSideName   = "TestE2ESTSUISideArchiveUndoDelete"
	stsSideFile   = "zz_e2e_sts_uiside_test.go"
	stsSideSource = "testdata/ui/uiside_probe.go.txt"
)

type stsScreen struct {
	Attached  bool   `json:"attached"`
	Alternate bool   `json:"alternate"`
	ShowsPID  bool   `json:"showsPID"`
	Rows      string `json:"rows"`
}

type stsTermOut struct {
	Reached   []string  `json:"reached"`
	Program   string    `json:"program"`
	Before    stsScreen `json:"before"`
	After     stsScreen `json:"after"`
	Reloaded  bool      `json:"reloaded"`
	Tripwires string    `json:"tripwires"`
	Finished  bool      `json:"finished"`
}

type stsSideOut struct {
	Reached      []string `json:"reached"`
	Third        string   `json:"third"`
	BeforeA      string   `json:"beforeA"`
	BeforeB      string   `json:"beforeB"`
	ArchivedA    bool     `json:"archivedA"`
	ArchivedB    bool     `json:"archivedB"`
	UndoneA      bool     `json:"undoneA"`
	UndoneB      bool     `json:"undoneB"`
	DeletedA     bool     `json:"deletedA"`
	DeletedB     bool     `json:"deletedB"`
	AfterA       string   `json:"afterA"`
	AfterB       string   `json:"afterB"`
	DeletedPage  int      `json:"deletedPage"`
	SameDocument bool     `json:"sameDocument"`
	Finished     bool     `json:"finished"`
}

type stsState struct {
	// No open-in control.
	srv      *httptest.Server
	cleanups []func()
	status   int
	body     string

	// Browser scenarios.
	info   browser.Info
	term   stsTermOut
	side   stsSideOut
	report string
}

// --- No open-in control while H-20 is open ----------------------------------------

// stsPeer admits every request as the owner.
type stsPeer struct{}

func (stsPeer) ID() string                  { return "p1" }
func (stsPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (stsPeer) Context() context.Context    { return context.Background() }
func (stsPeer) FormToken() string           { return "form-p1" }

// stsSessions resolves one session id; any other is unknown.
type stsSessions struct{ id string }

func (r stsSessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != r.id {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// panelServed serves sessionpanel.Routes over host/web for a local session in
// /home/ada/src/<dsh> in workspace-write mode.
func (s *stsState) panelServed(sid string) error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.cleanups = append(s.cleanups, root.Dispose)
	deps := sessionpanel.Deps{
		Folder: func(context.Context, session.ID) (string, error) { return "/home/ada/src/<dsh>", nil },
		World:  func() string { return "" },
		Mode:   func(context.Context, session.ID) (sandbox.Mode, error) { return sandbox.WorkspaceWrite, nil },
	}
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: stsSessions{sid},
		Peer: func(*http.Request) (listen.Peer, bool) { return stsPeer{}, true }})
	f, err := root.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sessionpanel.Routes(deps)...)
		return err
	})
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, f.Dispose)
	if err := f.Wait(); err != nil {
		return err
	}
	s.srv = httptest.NewServer(routes)
	s.cleanups = append(s.cleanups, s.srv.Close)
	origin = s.srv.URL
	return nil
}

func (s *stsState) get(path string) (int, string, error) {
	if s.srv == nil {
		return 0, "", fmt.Errorf("no panel is served")
	}
	req, err := http.NewRequest(http.MethodGet, s.srv.URL+path, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Accept-Language", "en")
	resp, err := s.srv.Client().Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func (s *stsState) requestsPanel() error {
	var err error
	s.status, s.body, err = s.get("/sessions/s1/panel")
	return err
}

func (s *stsState) panelAnswers(want int) error {
	if s.status != want {
		return fmt.Errorf("the panel answered %d, want %d:\n%s", s.status, want, s.body)
	}
	return nil
}

func (s *stsState) equalsGolden(path string) error { return ccfGolden(path, s.body) }

func (s *stsState) noOpenIn(string) error {
	low := strings.ToLower(s.body)
	for _, banned := range []string{"open in", "open-in", "openin", "openpath", "/open"} {
		if strings.Contains(low, banned) {
			return fmt.Errorf("the panel carries %q:\n%s", banned, s.body)
		}
	}
	return nil
}

func (s *stsState) routeAnswers(path string, want int) error {
	code, body, err := s.get(path)
	if err != nil {
		return err
	}
	if code != want {
		return fmt.Errorf("%s answered %d, want %d: %s", path, code, want, body)
	}
	return nil
}

// --- Browser scenarios -----------------------------------------------------------------

func (s *stsState) preflight() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

func (s *stsState) needBrowser() error {
	if s.info.Path == "" {
		return fmt.Errorf("no browser passed the preflight")
	}
	return nil
}

// terminalRunningTop runs the terminal probe through the reload; the steps
// after it read its report.
func (s *stsState) terminalRunningTop() error {
	if err := s.needBrowser(); err != nil {
		return err
	}
	err := ccfProbe(stsTermSource, stsTermDir, stsTermFile, stsTermName,
		[]string{browser.EnvBrowser + "=" + s.info.Path}, &s.term)
	if err != nil {
		return fmt.Errorf("the terminal probe stopped after %v: %w", s.term.Reached, err)
	}
	return nil
}

func (s *stsState) reloads() error {
	if !s.term.Reloaded {
		return fmt.Errorf("the page was not reloaded; the probe stopped after %v", s.term.Reached)
	}
	return nil
}

func stsShowsTop(when string, sc stsScreen) error {
	if !sc.Attached || !sc.Alternate || !sc.ShowsPID {
		return fmt.Errorf("%s the island read attached %v, alternate screen %v, PID table %v:\n%s", when, sc.Attached, sc.Alternate, sc.ShowsPID, sc.Rows)
	}
	return nil
}

func (s *stsState) topBefore() error { return stsShowsTop("before the reload", s.term.Before) }

func (s *stsState) reattached() error {
	if !s.term.After.Attached || !stsReached(s.term.Reached, "reattached") {
		return fmt.Errorf("the terminal did not reattach; the probe stopped after %v", s.term.Reached)
	}
	return nil
}

func (s *stsState) topRestored() error { return stsShowsTop("after the reload", s.term.After) }

func (s *stsState) noTripwire() error {
	if !s.term.Finished {
		return fmt.Errorf("the probe stopped after %v", s.term.Reached)
	}
	if s.term.Tripwires != "" {
		return fmt.Errorf("tripwires %s", s.term.Tripwires)
	}
	return nil
}

func stsReached(steps []string, want string) bool {
	for _, s := range steps {
		if s == want {
			return true
		}
	}
	return false
}

// twoTabsAndProcess prepares the guarded run: a report file for its row.
func (s *stsState) twoTabsAndProcess() error {
	if err := s.needBrowser(); err != nil {
		return err
	}
	if stsBin == "" {
		return fmt.Errorf("dsh was not built")
	}
	s.report = filepath.Join(stsOuterT.TempDir(), "scenario-report.jsonl")
	return nil
}

func (s *stsState) archivedUndoneDeleted() error {
	err := ccfProbe(stsSideSource, stsSideDir, stsSideFile, stsSideName, []string{
		browser.EnvBrowser + "=" + s.info.Path,
		scenario.BinEnv + "=" + stsBin,
		scenario.ReportEnv + "=" + s.report,
		scenario.RequireEnv + "=DH-E-UISIDE-1",
	}, &s.side)
	if err != nil {
		return fmt.Errorf("the DH-E-UISIDE-1 probe stopped after %v: %w", s.side.Reached, err)
	}
	return nil
}

func (s *stsState) bothListedBefore() error {
	for tab, l := range map[string]string{"A": s.side.BeforeA, "B": s.side.BeforeB} {
		if s.side.Third == "" || !strings.Contains(l, s.side.Third+"|") {
			return fmt.Errorf("before the actions tab %s listed:\n%s\nwithout the second process's session %q", tab, l, s.side.Third)
		}
	}
	if s.side.BeforeA != s.side.BeforeB {
		return fmt.Errorf("before the actions the tabs differ:\nA:\n%s\nB:\n%s", s.side.BeforeA, s.side.BeforeB)
	}
	return nil
}

func (s *stsState) convergedEach() error {
	o := s.side
	if !(o.ArchivedA && o.ArchivedB && o.UndoneA && o.UndoneB && o.DeletedA && o.DeletedB) {
		return fmt.Errorf("archived A %v B %v, undone A %v B %v, deleted A %v B %v; the probe stopped after %v",
			o.ArchivedA, o.ArchivedB, o.UndoneA, o.UndoneB, o.DeletedA, o.DeletedB, o.Reached)
	}
	if !o.SameDocument {
		return fmt.Errorf("a tab was reloaded during the actions")
	}
	if o.AfterA != o.AfterB {
		return fmt.Errorf("after the actions the tabs differ:\nA:\n%s\nB:\n%s", o.AfterA, o.AfterB)
	}
	return nil
}

func (s *stsState) afterIsBeforeMinusDeleted() error {
	var want []string
	for _, l := range strings.Split(s.side.BeforeA, "\n") {
		if !strings.HasPrefix(l, s.side.Third+"|") {
			want = append(want, l)
		}
	}
	if got := s.side.AfterA; got != strings.Join(want, "\n") {
		return fmt.Errorf("the listing after:\n%s\nwant the listing before without %s:\n%s", got, s.side.Third, strings.Join(want, "\n"))
	}
	return nil
}

func (s *stsState) deletedPage404() error {
	if s.side.DeletedPage != http.StatusNotFound {
		return fmt.Errorf("the deleted session's page answered %d, want 404", s.side.DeletedPage)
	}
	return nil
}

func (s *stsState) rowRecords(id, want string) error {
	f, err := os.Open(s.report)
	if err != nil {
		return fmt.Errorf("the scenario report: %w", err)
	}
	defer f.Close()
	rows, err := scenario.ReadReport(f)
	if err != nil {
		return err
	}
	var got []scenario.Row
	for _, r := range rows {
		if r.ID == id {
			got = append(got, r)
		}
	}
	if len(got) != 1 || string(got[0].Result) != want || got[0].Build == "" {
		return fmt.Errorf("the report's %s rows are %+v, want one %s row with its build", id, got, want)
	}
	fmt.Printf("    [%s %s build %s in %d ms; before:\n%s\n     after:\n%s]\n", id, got[0].Result, got[0].Build, got[0].DurationMS, s.side.BeforeA, s.side.AfterA)
	return nil
}

func InitializeScenario_browser_ui_at_parity_side_panel_terminals_and_sidebar_guarded_batch(ctx *godog.ScenarioContext) {
	s := &stsState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = stsState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		for i := len(s.cleanups) - 1; i >= 0; i-- {
			s.cleanups[i]()
		}
		return c, nil
	})

	ctx.Step(`^the session panel of local session "([^"]*)" served by host/web$`, s.panelServed)
	ctx.Step(`^the owner requests the session panel HTML$`, s.requestsPanel)
	ctx.Step(`^the panel answers (\d+)$`, s.panelAnswers)
	ctx.Step(`^the panel HTML equals the committed golden "([^"]*)"$`, s.equalsGolden)
	ctx.Step(`^the panel HTML contains no "([^"]*)" control$`, s.noOpenIn)
	ctx.Step(`^the panel route "([^"]*)" answers (\d+)$`, s.routeAnswers)

	ctx.Step(`^Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight$`, s.preflight)
	ctx.Step(`^a terminal tab of the side panel is running top$`, s.terminalRunningTop)
	ctx.Step(`^the page reloads$`, s.reloads)
	ctx.Step(`^before the reload the island showed top on the alternate screen$`, s.topBefore)
	ctx.Step(`^the terminal reattaches after the reload$`, s.reattached)
	ctx.Step(`^the restored screen shows top on the alternate screen$`, s.topRestored)
	ctx.Step(`^the page fired no tripwire$`, s.noTripwire)

	ctx.Step(`^dsh web on a scratch home with two browser tabs and a second dsh process$`, s.twoTabsAndProcess)
	ctx.Step(`^a session the second process stored is archived, undone and deleted$`, s.archivedUndoneDeleted)
	ctx.Step(`^both tabs listed the second process's session before the actions$`, s.bothListedBefore)
	ctx.Step(`^both tabs converged after each action without a reload$`, s.convergedEach)
	ctx.Step(`^the listing after equals the listing before without the deleted session$`, s.afterIsBeforeMinusDeleted)
	ctx.Step(`^the deleted session's page answers 404$`, s.deletedPage404)
	ctx.Step(`^the scenario row "([^"]*)" records (passed|failed|skipped)$`, s.rowRecords)
}

func TestE2E_browser_ui_at_parity_side_panel_terminals_and_sidebar_guarded_batch(t *testing.T) {
	stsOuterT, ccfOuterT = t, t
	stsBin = launcher.Build(t, filepath.Join("..", "..", ".."), "./cmd/dsh")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_side_panel_terminals_and_sidebar_guarded_batch,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_side_panel_terminals_and_sidebar_guarded_batch.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("side panel terminals and sidebar guarded batch scenarios failed")
	}
}
