//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
)

// Stage 8.8 (implementation-plan.md), plugin, connection, permission and skill
// pages (DH-S-43):
//
//   - No account-linking control (golden, INV-14): the connections section is
//     rendered in process over the same MCP health and web registry the stage's
//     unit test draws, in both languages, and must equal the goldens committed
//     under internal/ui/settings/testdata (read in place, so this suite and the
//     unit tests cannot drift apart); the settings route list must equal
//     settings-routes.golden, and neither may hold a linking or connector
//     control or route.
//   - Plugin added from the page (service:stub-plugin + service:dsh-process):
//     the scenario driver TestSettingsPluginAddRunsOnlyTheApprovedCopy runs in a
//     child go test against the dsh built here (DSH_BIN), on a temp home, with
//     the stub plugin built from this checkout. The row must be on
//     DSH_REQUIRE_SCENARIOS, so a missing need fails it, and must read passed.
//   - Guarded DH-E-UISET-1 (service:chromium): batch 43.9 must run the ID on
//     this machine's lane, then the bound driver TestLiveSettingFromTwoBrowsers
//     runs under DSH_REQUIRE_SCENARIOS with two Chrome instances on two testhook
//     dsh processes over one scratch home; its row must read passed.
//
// A missing Chrome or a failed build fails the scenario; nothing here skips.

const (
	pcpSettingsGoldens = "internal/ui/settings/testdata"
	pcpPluginDriver    = "TestSettingsPluginAddRunsOnlyTheApprovedCopy"
	pcpLiveDriver      = "TestLiveSettingFromTwoBrowsers"
	pcpPluginFile      = "internal/testkit/scenarios/ui_settings_plugin_scenario_test.go"
	pcpBatchFile       = "internal/testkit/scenarios/ui_settings_batch_scenario_test.go"
)

var (
	pcpHxRE      = regexp.MustCompile(`hx-(?:get|post|put|patch|delete)="([^"]*)"`)
	pcpNameRE    = regexp.MustCompile(`name="([^"]*)"`)
	pcpLinkingRE = regexp.MustCompile(`(?i)account|connector|oauth|authori[sz]e|link|install|registry|index|update`)
)

type pcpWebStub struct {
	id, label string
	avail     connweb.Availability
}

func (p pcpWebStub) Info() connweb.ProviderInfo {
	return connweb.ProviderInfo{ID: p.id, Label: p.label}
}

func (p pcpWebStub) Check(context.Context, string) connweb.Availability {
	a := p.avail
	if a.Usable {
		a.Provider = p.id
	}
	return a
}

func (pcpWebStub) Search(context.Context, connweb.SearchRequest) (connweb.SearchResult, error) {
	return connweb.SearchResult{}, errors.New("not called")
}

func (pcpWebStub) Fetch(context.Context, connweb.FetchRequest) (connweb.FetchResult, error) {
	return connweb.FetchResult{}, errors.New("not called")
}

type pcpState struct {
	deps   settings.Deps
	drawn  map[string]string // lang -> connections section
	routes string
	// controls is the section as the owner sees it over a live settings form.
	controls map[string]string
	cleanup  []func()

	dsh    string
	rows   map[string]scenario.Row
	out    string
	runErr error
	info   browser.Info
}

// --- No account-linking control -------------------------------------------------------

func (s *pcpState) connectionsPage() error {
	r := connweb.New(connweb.Config{})
	for _, p := range []pcpWebStub{
		{id: "deepseek-search-api", label: "DeepSeek search", avail: connweb.Availability{Usable: true}},
		{id: "brave", label: "Brave", avail: connweb.Availability{Reason: connweb.ReasonProviderUnavailable, Detail: "no API key"}},
	} {
		if _, err := r.RegisterSearch(p); err != nil {
			return err
		}
	}
	if _, err := r.RegisterFetch(pcpWebStub{id: "http", label: "Direct HTTP", avail: connweb.Availability{Usable: true}}); err != nil {
		return err
	}
	s.deps = settings.Deps{
		MCP: func() ([]mcp.ServerHealth, bool) {
			return []mcp.ServerHealth{
				{Name: "files", Listed: true, Status: fleet.Status{State: fleet.Connected, Tools: 3}},
				{Name: "tickets", Listed: true, Status: fleet.Status{State: fleet.Failed, Message: "exit status 2"}},
				{Name: "wiki", Err: errors.New("command not found")},
			}, true
		},
		Web: func() (connweb.Service, bool) { return r, true },
	}
	return nil
}

func (s *pcpState) renderAndList(l1, l2 string) error {
	s.drawn = map[string]string{}
	for _, lang := range []string{l1, l2} {
		h, err := settings.ConnectionCards(context.Background(), ui.Req{Lang: lang, FormToken: "form-owner"}, s.deps)
		if err != nil {
			return fmt.Errorf("render in %s: %w", lang, err)
		}
		s.drawn[lang] = h.String()
	}
	d := s.deps
	routes := append(append(append(append(settings.ProviderRoutes(d), settings.PluginRoutes(d)...), settings.PermissionRoutes(d)...),
		settings.ConnectionRoutes(d)...), settings.Route(d))
	var b strings.Builder
	for _, r := range routes {
		b.WriteString(r.Method + " " + r.Pattern + " " + r.Name + "\n")
	}
	s.routes = b.String()
	return s.formBacked()
}

// formBacked draws the section again over the live settings form of a scratch
// home whose user layer inserts web.service, as the owner sees it: the drawn
// controls are those the page offers when it can write.
func (s *pcpState) formBacked() error {
	cat, err := catalog.Build([]catalog.Item{{Name: connweb.Name, Component: connweb.Component, Config: reflect.TypeFor[connweb.Config]()}})
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp("", "dsh-e2e-pcp-")
	if err != nil {
		return err
	}
	s.cleanup = append(s.cleanup, func() { _ = os.RemoveAll(home) })
	def := profile.Definition{Name: "probe"}
	layer := profile.LayerPath(home, def.Name)
	if err := os.MkdirAll(filepath.Dir(layer), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(layer, []byte("- insert:\n    - id: web\n      name: web.service\n"), 0o600); err != nil {
		return err
	}
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat,
		Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(read)})
		}})
	if err != nil {
		return err
	}
	fs := form.New(cs, cat)
	d := s.deps
	d.Form = func() (*form.Service, bool) { return fs, true }
	s.controls = map[string]string{}
	for lang := range s.drawn {
		h, err := settings.ConnectionCards(context.Background(), ui.Req{Lang: lang, FormToken: "form-owner"}, d)
		if err != nil {
			return fmt.Errorf("render the owner's %s section: %w", lang, err)
		}
		s.controls[lang] = h.String()
	}
	return nil
}

func pcpGolden(dir, name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(pcpHarnessDir(), filepath.FromSlash(dir), name+".golden"))
	if err != nil {
		return "", fmt.Errorf("the committed golden %s: %w", name, err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func (s *pcpState) pagesEqualGoldens(pattern, dir string) error {
	if len(s.drawn) == 0 {
		return errors.New("no page was rendered")
	}
	var bad []string
	for lang, got := range s.drawn {
		name := strings.ReplaceAll(pattern, "<lang>", lang)
		want, err := pcpGolden(dir, name)
		if err != nil {
			return err
		}
		if want != got {
			bad = append(bad, fmt.Sprintf("%s:\n got: %s\nwant: %s", name, got, want))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d rendered pages differ from their goldens:\n%s", len(bad), strings.Join(bad, "\n"))
	}
	return nil
}

func (s *pcpState) routesEqualGolden(name, dir string) error {
	want, err := pcpGolden(dir, name)
	if err != nil {
		return err
	}
	if s.routes != want {
		return fmt.Errorf("the settings route list differs from %s:\n got:\n%s\nwant:\n%s", name, s.routes, want)
	}
	return nil
}

func (s *pcpState) onlyProviderChoices(path string) error {
	if len(s.controls) == 0 {
		return errors.New("the owner's section was not rendered")
	}
	for lang, h := range s.controls {
		if strings.Count(h, "<form") != 2 || !strings.Contains(h, `id="web-search-form"`) || !strings.Contains(h, `id="web-fetch-form"`) {
			return fmt.Errorf("the %s section draws other forms than the two provider choices:\n%s", lang, h)
		}
		for _, m := range pcpHxRE.FindAllStringSubmatch(h, -1) {
			if m[1] != path {
				return fmt.Errorf("a %s control requests %s", lang, m[1])
			}
		}
		for _, m := range pcpNameRE.FindAllStringSubmatch(h, -1) {
			if !strings.Contains(" _token revision kind provider ", " "+m[1]+" ") {
				return fmt.Errorf("a %s control posts field %q", lang, m[1])
			}
		}
	}
	return nil
}

func (s *pcpState) heldNoteNoLink() error {
	for lang, h := range s.drawn {
		if c, ok := s.controls[lang]; ok {
			h += c
		}
		if !strings.Contains(h, `id="connections-held"`) {
			return fmt.Errorf("the %s held note is missing:\n%s", lang, h)
		}
		if strings.Contains(h, "<a ") {
			return fmt.Errorf("the %s connections section has a link:\n%s", lang, h)
		}
		if pcpLinkingRE.MatchString(strings.Join(pcpHxRE.FindAllString(h, -1), " ")) {
			return fmt.Errorf("a %s control targets a linking or connector route", lang)
		}
	}
	return nil
}

func (s *pcpState) noLinkingRoute() error {
	if s.routes == "" {
		return errors.New("no route was listed")
	}
	for _, line := range strings.Split(strings.TrimSpace(s.routes), "\n") {
		if pcpLinkingRE.MatchString(line) {
			return fmt.Errorf("route %q links an account, adds a connector or installs", line)
		}
	}
	return nil
}

// --- Process-backed scenario drivers --------------------------------------------------

func pcpHarnessDir() string { return cpoHarnessDir() }

// pcpDriver runs one bound scenario driver in a child go test with its row on
// DSH_REQUIRE_SCENARIOS: an unmet need or a skip fails the row, never passes it.
func (s *pcpState) pcpDriver(test, id string) error {
	env := cpoWithoutInputs(cpoChildEnv())
	s.rows, s.out, s.runErr = cpoGoTest(env, []string{test}, []string{id})
	row, ok := s.rows[id]
	if !ok {
		return fmt.Errorf("%s recorded no %s row (%v):\n%s", test, id, s.runErr, pcpTail(s.out))
	}
	if row.Result != scenario.Passed || s.runErr != nil {
		return fmt.Errorf("%s recorded %s (%s), run error %v:\n%s", id, row.Result, row.Reason, s.runErr, cpoFailure(s.out, test))
	}
	return nil
}

func pcpTail(out string) string {
	if len(out) > 3000 {
		return "..." + out[len(out)-3000:]
	}
	return out
}

func (s *pcpState) rowPassedBuilt(id, result string) error {
	if err := s.rowPassed(id, result); err != nil {
		return err
	}
	if s.rows[id].Build == "" {
		return fmt.Errorf("the %s row names no binary under test", id)
	}
	return nil
}

func (s *pcpState) rowPassed(id, result string) error {
	row, ok := s.rows[id]
	if !ok {
		return fmt.Errorf("no %s row was recorded", id)
	}
	if string(row.Result) != result {
		return fmt.Errorf("%s recorded %s (%s), want %s", id, row.Result, row.Reason, result)
	}
	if row.OS == "" || row.DurationMS <= 0 {
		return fmt.Errorf("the %s row is incomplete: %+v", id, row)
	}
	return nil
}

// pcpDriverHolds checks that the passing driver's body asserts each of wants,
// so the passed row stands for those steps.
func pcpDriverHolds(file string, wants ...string) error {
	b, err := os.ReadFile(filepath.Join(pcpHarnessDir(), filepath.FromSlash(file)))
	if err != nil {
		return err
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	for _, w := range wants {
		if !strings.Contains(src, w) {
			return fmt.Errorf("the driver %s no longer asserts %q", file, w)
		}
	}
	return nil
}

func (s *pcpState) builtAndStub() error {
	dsh, err := cpoBuildDsh()
	if err != nil {
		return fmt.Errorf("building dsh: %w", err)
	}
	s.dsh = dsh
	// The driver builds the stub plugin from this checkout and lays out its
	// directory outside the home (uisetStub).
	return pcpDriverHolds(pcpPluginFile, "//dsh:scenario-form DH-E-UISET-4", "uisetStub(t, dir, launcher.Build(t, \".\", stubPluginPackage), version)")
}

func (s *pcpState) addFlowInspects() error {
	if s.dsh == "" {
		return errors.New("no dsh was built")
	}
	return s.pcpDriver(pcpPluginDriver, "DH-S-43-plugin-add")
}

func (s *pcpState) capabilitiesListed(a, b string) error {
	return pcpDriverHolds(pcpPluginFile,
		`name="grant" value="`+a+`"`, `name="grant" value="`+b+`"`,
		`"(1) the report ticks a request before the owner does`)
}

func (s *pcpState) nothingRanBefore() error {
	return pcpDriverHolds(pcpPluginFile, `"(1) inspect started the plugin: %v"`, `"(1) inspect copied the directory into the home: %v"`)
}

func (s *pcpState) oneGrantListed(g string) error {
	return pcpDriverHolds(pcpPluginFile, `"grant": {"`+g+`"}`, `"(3) the page does not list stub with tools.offer alone`)
}

func (s *pcpState) removedUnchanged() error {
	return pcpDriverHolds(pcpPluginFile, `"(4) no stub plugin process"`, `"(4) the operator's directory changed"`)
}

func (s *pcpState) preflight() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

// batchRuns checks the guarded batch's registration in tools/harness-gate (its
// own module): the batch's lanes and their require lists, DH-E-UISET-1 on both.
func (s *pcpState) batchRuns(batch, id string) error {
	if batch != "43.9" || id != "DH-E-UISET-1" {
		return fmt.Errorf("this suite checks batch 43.9 with DH-E-UISET-1, not %s with %s", batch, id)
	}
	gate := filepath.Join(pcpHarnessDir(), "..", "..", "tools", "harness-gate")
	cmd := exec.Command("go", "test", "-run", "^TestBatchOfDHS43$", "./guarded/")
	cmd.Dir = gate
	cmd.Env = append(cpoChildEnv(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("batch %s registration: %v\n%s", batch, err, b)
	}
	src, err := os.ReadFile(filepath.Join(gate, "guarded", "batch.go"))
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`"` + regexp.QuoteMeta(batch) + `":\s*\{[^}]*` + regexp.QuoteMeta(`"`+id+`"`)).Match(src) {
		return fmt.Errorf("batch %s does not name %s", batch, id)
	}
	return pcpDriverHolds(pcpBatchFile, "//dsh:scenario "+id+"\nfunc "+pcpLiveDriver)
}

func (s *pcpState) liveEdited() error {
	if s.info.Path == "" {
		return errors.New("no browser passed the preflight")
	}
	return s.pcpDriver(pcpLiveDriver, "DH-E-UISET-1")
}

func (s *pcpState) rowPassedTesthook(id, result string) error {
	if err := s.rowPassed(id, result); err != nil {
		return err
	}
	return pcpDriverHolds(pcpBatchFile, `bin := scenario.BinTagged(t, "testhook")`)
}

func (s *pcpState) staleRefused() error {
	return pcpDriverHolds(pcpBatchFile,
		`"(2) browser 2's save at the old version answered %d, want 409"`,
		`"(2) browser 2 keeps its draft beside the stored value"`,
		`"(2) browser 2's second save answered %d"`)
}

func (s *pcpState) noRestart() error {
	return pcpDriverHolds(pcpBatchFile, `restarted("(1)")`, `restarted("(2)")`, `restarted("(3)")`, `restarted("(5)")`)
}

func InitializeScenario_browser_ui_at_parity_plugin_connection_permission_and_skill_pages(ctx *godog.ScenarioContext) {
	s := &pcpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = pcpState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, f := range s.cleanup {
			f()
		}
		return c, err
	})

	ctx.Step(`^the connections page over two MCP servers, one failing, one missing, and registered search and fetch providers$`, s.connectionsPage)
	ctx.Step(`^it is rendered in "([^"]*)" and "([^"]*)" and the settings routes are listed$`, s.renderAndList)
	ctx.Step(`^each rendered page equals its committed golden "([^"]*)" in "([^"]*)"$`, s.pagesEqualGoldens)
	ctx.Step(`^the route list equals the committed golden "([^"]*)" in "([^"]*)"$`, s.routesEqualGolden)
	ctx.Step(`^the page's only controls are the search and fetch provider choices, which post to "([^"]*)" alone$`, s.onlyProviderChoices)
	ctx.Step(`^the page shows the held note and no link$`, s.heldNoteNoLink)
	ctx.Step(`^no settings route links an account, adds a connector, installs from a registry or updates a plugin$`, s.noLinkingRoute)

	ctx.Step(`^the dsh built from this checkout and the stub plugin directory$`, s.builtAndStub)
	ctx.Step(`^the add flow of dsh web on a temp home inspects the stub plugin directory$`, s.addFlowInspects)
	ctx.Step(`^the run records "([^"]*)" as "([^"]*)" against the built dsh$`, s.rowPassedBuilt)
	ctx.Step(`^the inspection listed the requested capabilities "([^"]*)" and "([^"]*)" unticked$`, s.capabilitiesListed)
	ctx.Step(`^nothing ran and nothing was copied into the home before approval$`, s.nothingRanBefore)
	ctx.Step(`^after approval of "([^"]*)" alone the page lists the plugin with that one grant$`, s.oneGrantListed)
	ctx.Step(`^removal stopped the plugin and left the operator's directory byte-identical$`, s.removedUnchanged)

	ctx.Step(`^Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight$`, s.preflight)
	ctx.Step(`^guarded batch "([^"]*)" runs "([^"]*)" on this machine's lane$`, s.batchRuns)
	ctx.Step(`^a live setting is edited from two browsers on two dsh processes over one scratch home$`, s.liveEdited)
	ctx.Step(`^the run records "([^"]*)" as "([^"]*)" against a testhook build$`, s.rowPassedTesthook)
	ctx.Step(`^the stale save from the second browser was refused and its draft kept, then saved$`, s.staleRefused)
	ctx.Step(`^no running component restarted across any edit$`, s.noRestart)
}

func TestE2E_browser_ui_at_parity_plugin_connection_permission_and_skill_pages(t *testing.T) {
	if d, ok := t.Deadline(); ok && cpoDeadline.IsZero() {
		cpoDeadline = d
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_plugin_connection_permission_and_skill_pages,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_plugin_connection_permission_and_skill_pages.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
