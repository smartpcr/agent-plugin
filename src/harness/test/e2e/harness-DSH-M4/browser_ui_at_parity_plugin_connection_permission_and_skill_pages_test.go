//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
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
//   - Guarded DH-E-UISET-1 (service:chromium): guarded batch 43.9 is executed
//     on this machine's lane by testdata/ui/settings/batch_439_probe.go.txt,
//     overlaid into tools/harness-gate, through the guarded run's own plan,
//     inputs, build, preflight and scenarios gates; the scenarios gate runs
//     TestLiveSettingFromTwoBrowsers (two Chrome instances on two testhook dsh
//     processes over one scratch home) under DSH_REQUIRE_SCENARIOS, and the
//     batch's DH-E-UISET-1 row must read passed. Left out are the entry gate,
//     which admits step 43.9 only once DH-S-43's entry stages are built, and
//     require's repo-wide index check, which fails on other stages' files on
//     main too; both are printed, not gated, and are the stage close's.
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
	rows   map[string]pcpRow
	out    string
	runErr error
	info   browser.Info
	lane   string // the batch's Variant cell for this machine's lane
	head   string
	batch  pcpBatchVerdict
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

// pcpRow is the part of a scenario report row (testkit/scenario.Row) this suite
// reads. The suite renders harness internals in process, so it is not a
// scenario file and does not import the scenario helper (DH-D-UTIL-8); the
// scenario drivers it checks run in a child go test.
type pcpRow struct {
	Result     string
	Reason     string
	Build      string
	OS         string
	DurationMS int64
}

// pcpPassed is the only result a scenario row counts as evidence for.
const pcpPassed = "passed"

// pcpDriver runs one bound scenario driver in a child go test with its row on
// DSH_REQUIRE_SCENARIOS: an unmet need or a skip fails the row, never passes it.
func (s *pcpState) pcpDriver(test, id string) error {
	env := cpoWithoutInputs(cpoChildEnv())
	rows, out, runErr := cpoGoTest(env, []string{test}, []string{id})
	s.rows, s.out, s.runErr = map[string]pcpRow{}, out, runErr
	for k, r := range rows {
		s.rows[k] = pcpRow{Result: string(r.Result), Reason: r.Reason, Build: r.Build, OS: r.OS, DurationMS: r.DurationMS}
	}
	row, ok := s.rows[id]
	if !ok {
		return fmt.Errorf("%s recorded no %s row (%v):\n%s", test, id, s.runErr, pcpTail(s.out))
	}
	if row.Result != pcpPassed || s.runErr != nil {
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
	if s.dsh == "" {
		return errors.New("no dsh was built")
	}
	// scenario.Bin records the SHA-256 of DSH_BIN, which pcpDriver sets to s.dsh.
	b, err := os.ReadFile(s.dsh)
	if err != nil {
		return fmt.Errorf("reading the built dsh: %w", err)
	}
	sum := sha256.Sum256(b)
	if want, got := hex.EncodeToString(sum[:]), s.rows[id].Build; got != want {
		return fmt.Errorf("the %s row ran against build %q, not the built dsh %s (%s)", id, got, s.dsh, want)
	}
	return nil
}

func (s *pcpState) rowPassed(id, result string) error {
	row, ok := s.rows[id]
	if !ok {
		return fmt.Errorf("no %s row was recorded", id)
	}
	if row.Result != result {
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

// pcpLockStale is past the batch's own 60m go test -timeout: a lock file older
// than it was left by a run that died without releasing it.
const pcpLockStale = 75 * time.Minute

// pcpLock serializes guarded-batch runs of this suite on one machine (two
// checkouts, or the evaluator beside the generator): each starts headless
// Chrome instances bounded by the browser kit's 10s start and dsh processes on
// scratch homes, and two at once starve each other. It polls the lock file,
// which the other run's process holds, until that run releases it, the file
// goes stale or this test's deadline passes; the returned func releases.
func pcpLock() (func(), error) {
	path := filepath.Join(os.TempDir(), "dsh-e2e-pcp-batch-439.lock")
	end := time.Now().Add(pcpLockStale)
	if !cpoDeadline.IsZero() && cpoDeadline.Before(end) {
		end = cpoDeadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	var release func()
	var openErr error
	err := procwait.Poll(ctx, func() bool {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, "pid %d at %s\n", os.Getpid(), time.Now().Format(time.RFC3339))
			_ = f.Close()
			release = func() { _ = os.Remove(path) }
			return true
		}
		if !errors.Is(err, os.ErrExist) {
			openErr = err
			return true
		}
		if fi, serr := os.Stat(path); serr == nil && time.Since(fi.ModTime()) > pcpLockStale {
			_ = os.Remove(path)
		}
		return false
	})
	if openErr != nil {
		return nil, openErr
	}
	if err != nil {
		b, _ := os.ReadFile(path)
		return nil, fmt.Errorf("another guarded batch 43.9 run holds %s (%s) past this test's deadline: %w", path, strings.TrimSpace(string(b)), err)
	}
	return release, nil
}

// pcpRemoveAllWithin bounds pcpRemoveAll's retries.
const pcpRemoveAllWithin = 10 * time.Second

// pcpRemoveAll removes a scratch tree, retrying while the dsh processes a
// scenario stopped release their files (Windows holds them briefly), for up to
// pcpRemoveAllWithin; a tree still held then is left behind.
func pcpRemoveAll(dir string) {
	ctx, cancel := context.WithTimeout(context.Background(), pcpRemoveAllWithin)
	defer cancel()
	_ = procwait.Poll(ctx, func() bool { return os.RemoveAll(dir) == nil })
}

// pcpWarmChrome launches the Chrome the preflight will resolve once, headless
// on a throwaway profile, without a bound and ignoring its result: the first
// launch after the machine idled pages Chrome in and can alone pass the
// browser kit's 10s start bound (M3-C-15), which the preflight and every
// scenario's start still meet unchanged.
func pcpWarmChrome() {
	path := os.Getenv(browser.EnvBrowser)
	if path == "" {
		p, err := browser.RunnerChrome()
		if err != nil {
			return
		}
		path = p
	}
	dir, err := os.MkdirTemp("", "pcp-warm-")
	if err != nil {
		return
	}
	defer pcpRemoveAll(dir)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_ = exec.CommandContext(ctx, path, "--headless=new", "--disable-gpu", "--no-first-run", "--user-data-dir="+dir, "--dump-dom", "about:blank").Run()
}

func (s *pcpState) preflight() error {
	release, err := pcpLock()
	if err != nil {
		return err
	}
	s.cleanup = append(s.cleanup, release)
	pcpWarmChrome()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

// pcpBatchVerdict is the PCP-BATCH line batch_439_probe.go.txt prints last.
type pcpBatchVerdict struct {
	Lane   string   `json:"lane"`
	Gates  []string `json:"gates"`
	Failed string   `json:"failed"`
	Err    string   `json:"err"`
	Rows   []string `json:"rows"`
}

// batchRun executes guarded batch 43.9 on this machine's lane: the probe in
// testdata/ui/settings is overlaid into tools/harness-gate (its own module;
// the source tree is untouched) and drives the guarded run's own plan, inputs,
// build, preflight and scenarios gates, the last running the batch's scenario
// tests (DH-E-UISET-1's TestLiveSettingFromTwoBrowsers among them) under
// DSH_REQUIRE_SCENARIOS and printing one "row:" per required ID.
func (s *pcpState) batchRun(batch string) error {
	if batch != "43.9" {
		return fmt.Errorf("this suite runs batch 43.9, not %s", batch)
	}
	if s.info.Path == "" {
		return errors.New("no browser passed the preflight")
	}
	lane, variant := "wsl", "Linux (WSL)"
	if runtime.GOOS == "windows" {
		lane, variant = "windows", "Windows"
	}
	s.lane = variant
	root, err := filepath.Abs(filepath.Join(pcpHarnessDir(), "..", ".."))
	if err != nil {
		return err
	}
	gate := filepath.Join(root, "tools", "harness-gate")
	probe, err := filepath.Abs(filepath.Join("testdata", "ui", "settings", "batch_439_probe.go.txt"))
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "pcp-overlay-")
	if err != nil {
		return err
	}
	s.cleanup = append(s.cleanup, func() { _ = os.RemoveAll(dir) })
	ov, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(gate, "zz_e2e_pcp_batch_test.go"): probe}})
	if err != nil {
		return err
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, ov, 0o600); err != nil {
		return err
	}
	head, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	s.head = strings.TrimSpace(string(head))
	// A scenario's control socket lives under its scratch home and AF_UNIX caps
	// the path near 108 bytes; a long %TEMP% on Windows exceeds it, so the
	// batch's scratch tree goes under a directory of this run's own on the
	// checkout's volume root there, removed when the scenario ends.
	base := ""
	if runtime.GOOS == "windows" {
		base = filepath.VolumeName(root) + `\`
	}
	scratch, err := os.MkdirTemp(base, "pcpe2e")
	if err != nil {
		return err
	}
	s.cleanup = append(s.cleanup, func() { pcpRemoveAll(scratch) })
	// -count=1: the probe shells out to git, go build and the scenario tests,
	// none of which Go's test cache tracks, so a cached pass would replay an
	// old batch (the guarded gate runs its scenarios with -count=1 too).
	cmd := exec.Command("go", "test", "-count=1", "-overlay", overlay, "-run", "^TestE2EPCPBatch439$", "-v", "-timeout", "60m", ".")
	cmd.Dir = gate
	cmd.Env = append(cpoChildEnv(), "GOWORK=off", "PCP_LANE="+lane, "PCP_ROOT="+root, "PCP_SCRATCH="+scratch)
	b, runErr := cmd.CombinedOutput()
	s.out = strings.ReplaceAll(string(b), "\r\n", "\n")
	i := strings.LastIndex(s.out, "\nPCP-BATCH ")
	if i < 0 {
		return fmt.Errorf("batch %s printed no verdict (%v):\n%s", batch, runErr, pcpTail(s.out))
	}
	line := s.out[i+len("\nPCP-BATCH "):]
	if j := strings.IndexByte(line, '\n'); j >= 0 {
		line = line[:j]
	}
	if err := json.Unmarshal([]byte(line), &s.batch); err != nil {
		return fmt.Errorf("batch %s verdict %q: %w", batch, line, err)
	}
	s.runErr = runErr
	return nil
}

// pcpScenarioLog keeps what a failing batch needs read: the gate lines, each
// scenario test's verdict and the lines the scenario tests logged.
func pcpScenarioLog(out string) string {
	var b strings.Builder
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "harness-gate:") || strings.HasPrefix(t, "--- ") || strings.HasPrefix(t, "row:") ||
			regexp.MustCompile(`^\w+_test\.go:\d+: `).MatchString(t) && !strings.Contains(t, "chromium open") {
			if len(t) > 600 {
				t = t[:600] + "..."
			}
			b.WriteString(t + "\n")
		}
	}
	return b.String()
}

func (s *pcpState) batchPassed(batch string) error {
	v := s.batch
	if v.Failed != "" || v.Err != "" || s.runErr != nil {
		return fmt.Errorf("batch %s failed at gate %q: %s (%v)\n%s", batch, v.Failed, v.Err, s.runErr, pcpScenarioLog(s.out))
	}
	if want := []string{"plan", "inputs", "build", "preflight", "scenarios"}; !reflect.DeepEqual(v.Gates, want) {
		return fmt.Errorf("batch %s ran gates %v, want %v", batch, v.Gates, want)
	}
	if !regexp.MustCompile(`(?m)^harness-gate: PASSED all 5 gates$`).MatchString(s.out) {
		return fmt.Errorf("batch %s did not print that all 5 gates passed:\n%s", batch, pcpTail(s.out))
	}
	return nil
}

// batchRecords finds id's row in the rows the batch printed, | ID | variant |
// guarded | required | environment | sha7 | result | |, and checks it names
// this lane and this checkout's commit and reads result.
func (s *pcpState) batchRecords(id, result string) error {
	for _, r := range s.batch.Rows {
		c := strings.Split(strings.TrimPrefix(r, "row: "), "|")
		if len(c) < 9 || strings.TrimSpace(c[1]) != id {
			continue
		}
		cell := func(i int) string { return strings.TrimSpace(c[i]) }
		if cell(2) != s.lane || cell(3) != "guarded" || cell(4) != "required" {
			return fmt.Errorf("%s's row is not a required guarded row on the %s lane: %s", id, s.lane, r)
		}
		if len(s.head) < 7 || cell(6) != s.head[:7] {
			return fmt.Errorf("%s's row names commit %q, not %.7s: %s", id, cell(6), s.head, r)
		}
		if cell(7) != result {
			return fmt.Errorf("%s's row records %q, want %q: %s", id, cell(7), result, r)
		}
		if !strings.Contains(s.out, "--- PASS: "+pcpLiveDriver+" ") {
			return fmt.Errorf("the batch's output has no passing %s:\n%s", pcpLiveDriver, pcpTail(s.out))
		}
		return pcpDriverHolds(pcpBatchFile, "//dsh:scenario "+id+"\nfunc "+pcpLiveDriver)
	}
	return fmt.Errorf("batch 43.9 recorded no row for %s: %v", id, s.batch.Rows)
}

// testhookBuild checks the batch's build gate built dsh from this checkout with
// the testhook tag the driver needs and the scenarios ran against it (DSH_BIN).
func (s *pcpState) testhookBuild() error {
	if !regexp.MustCompile(`(?m)^ok +src/harness: go build -tags testhook -o \S+ ./cmd/dsh$`).MatchString(s.out) {
		return fmt.Errorf("the batch's build gate did not build dsh with -tags testhook:\n%s", pcpTail(s.out))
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
		// Last in, first out: the batch's scratch tree goes before the lock is released.
		for i := len(s.cleanup) - 1; i >= 0; i-- {
			s.cleanup[i]()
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
	ctx.Step(`^guarded batch "([^"]*)" runs on this machine's lane through the guarded run's plan, inputs, build, preflight and scenarios gates$`, s.batchRun)
	ctx.Step(`^batch "([^"]*)" passes every gate it ran$`, s.batchPassed)
	ctx.Step(`^the batch records "([^"]*)" as "([^"]*)" on this lane at this commit$`, s.batchRecords)
	ctx.Step(`^the scenarios ran against the dsh the batch built from this checkout with the testhook tag$`, s.testhookBuild)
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
