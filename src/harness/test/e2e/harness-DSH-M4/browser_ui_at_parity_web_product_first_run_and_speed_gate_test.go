//go:build e2e

package e2e

// Stage 8.10 (implementation-plan.md), web product first run and speed gate
// (DH-S-45, TC-34, TC-35):
//
//   - First-run redirects on an empty home (service:dsh-process, TC-34): the
//     probe testdata/ui/firstrun/first_run_probe.go.txt is overlaid into
//     internal/testkit/scenarios (go test -overlay; the source tree is
//     untouched) and run as a child go test under the scenario tag. It drives
//     the testhook dsh web on the empty home this suite creates, over a
//     loopback client, and reports every answer; the steps assert on them and
//     read the persisted home directly.
//   - Shell HTML and CSP header stable (golden, TC-35): the probe
//     shell_probe.go.txt renders /setup and / of the release dsh web,
//     normalised as the stage's golden test normalises them; the steps compare
//     them with the goldens committed under
//     internal/testkit/scenarios/testdata/webapp, read in place so this suite
//     and the stage's own test can never drift apart.
//   - CSP-violation-free load in Chromium (service:chromium, TC-35 browser
//     half): the probe csp_probe.go.txt is overlaid into internal/testkit/web
//     and walks first run in headless Chromium with the CSP recorder on.
//
// The browser is DSH_BROWSER, else the machine's Chrome; a failed preflight
// fails the scenario, never skips it.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
)

const (
	wfrProbeWait = 15 * time.Minute
	wfrEndpoint  = "http://127.0.0.1:9/v1"

	wfrScenariosDir = "internal/testkit/scenarios"
	wfrWebDir       = "internal/testkit/web"

	wfrFirstRunName   = "TestE2EWFRFirstRun"
	wfrFirstRunFile   = "zz_e2e_wfr_first_run_test.go"
	wfrFirstRunSource = "testdata/ui/firstrun/first_run_probe.go.txt"

	wfrShellName   = "TestE2EWFRShell"
	wfrShellFile   = "zz_e2e_wfr_shell_test.go"
	wfrShellSource = "testdata/ui/firstrun/shell_probe.go.txt"

	wfrCSPName   = "TestE2EWFRBrowserFirstRun"
	wfrCSPFile   = "zz_e2e_wfr_csp_test.go"
	wfrCSPSource = "testdata/ui/firstrun/csp_probe.go.txt"
)

var wfrOuterT *testing.T

type wfrAnswer struct {
	Code int    `json:"code"`
	To   string `json:"to"`
}

type wfrFirstRunOut struct {
	Reached         []string  `json:"reached"`
	EmptyRoot       wfrAnswer `json:"emptyRoot"`
	SetupPage       wfrAnswer `json:"setupPage"`
	SetupForm       bool      `json:"setupForm"`
	SetupConsentOff bool      `json:"setupConsentOff"`
	SetupNotice     bool      `json:"setupNotice"`
	Refused         wfrAnswer `json:"refused"`
	RefusedNames    bool      `json:"refusedNamesSharing"`
	RootAfterRefuse wfrAnswer `json:"rootAfterRefuse"`
	Saved           wfrAnswer `json:"saved"`
	Root            wfrAnswer `json:"root"`
	RootNotice      bool      `json:"rootNotice"`
	RootChat        bool      `json:"rootChat"`
	SetupAfter      wfrAnswer `json:"setupAfter"`
	RestartRoot     wfrAnswer `json:"restartRoot"`
	RestartChat     bool      `json:"restartChat"`
	Answers         int       `json:"answers"`
	AnswersCarryKey bool      `json:"answersCarryKey"`
	Finished        bool      `json:"finished"`
}

type wfrPage struct {
	Path       string `json:"path"`
	Code       int    `json:"code"`
	At         string `json:"at"`
	TokenFound bool   `json:"tokenFound"`
	HTML       string `json:"html"`
	CSP        string `json:"csp"`
}

type wfrShellOut struct {
	Reached  []string `json:"reached"`
	Setup    wfrPage  `json:"setup"`
	Later    int      `json:"later"`
	Home     wfrPage  `json:"home"`
	Finished bool     `json:"finished"`
}

type wfrCSPOut struct {
	Reached     []string `json:"reached"`
	Landed      string   `json:"landed"`
	ConsentOn   bool     `json:"consentOn"`
	AfterSave   string   `json:"afterSave"`
	ShellShown  bool     `json:"shellShown"`
	NotifyShown bool     `json:"notifyShown"`
	AboutShown  bool     `json:"aboutShown"`
	Violations  []string `json:"violations"`
	Tripwires   string   `json:"tripwires"`
	Finished    bool     `json:"finished"`
}

type wfrState struct {
	// First run.
	root, home, key string
	provider, model string
	first           wfrFirstRunOut
	firstRan        bool

	// Shell goldens.
	goldenDir string
	shell     wfrShellOut
	shellRan  bool

	// Chromium.
	info   browser.Info
	csp    wfrCSPOut
	cspRan bool
}

func wfrModuleRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", ".."))
}

// --- First-run redirects on an empty home ------------------------------------------

func (s *wfrState) emptyHome() error {
	root, err := os.MkdirTemp("", "wfr-")
	if err != nil {
		return err
	}
	s.root, s.home = root, filepath.Join(root, "home")
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	s.key = "sk-e2e-wfr-" + hex.EncodeToString(b)
	if _, err := os.Stat(s.home); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the temp home %s is not empty: %v", s.home, err)
	}
	return nil
}

func (s *wfrState) requestRoot(path string) error {
	if path != "/" {
		return fmt.Errorf("the first-run probe requests /, not %q", path)
	}
	return nil
}

func (s *wfrState) choose(provider, model string) error {
	if s.home == "" {
		return errors.New("no empty home was made")
	}
	s.provider, s.model = provider, model
	err := wfrProbe(wfrFirstRunSource, wfrScenariosDir, wfrFirstRunFile, wfrFirstRunName, []string{
		"WFR_HOME=" + s.home, "WFR_KEY=" + s.key, "WFR_PROVIDER=" + provider, "WFR_MODEL=" + model, "WFR_ENDPOINT=" + wfrEndpoint,
	}, &s.first)
	if err != nil {
		return fmt.Errorf("the first-run probe stopped after %v: %w", s.first.Reached, err)
	}
	if !s.first.Finished {
		return fmt.Errorf("the first-run probe stopped after %v", s.first.Reached)
	}
	s.firstRan = true
	return nil
}

func (s *wfrState) needFirst() error {
	if !s.firstRan {
		return errors.New("the first-run flow did not run")
	}
	return nil
}

func (s *wfrState) emptyRedirect(code int, to string) error {
	if err := s.needFirst(); err != nil {
		return err
	}
	if a := s.first.EmptyRoot; a.Code != code || a.To != to {
		return fmt.Errorf("an empty home's / answered %d %q, want %d %q", a.Code, a.To, code, to)
	}
	return nil
}

func (s *wfrState) setupForm(path string) error {
	if err := s.needFirst(); err != nil {
		return err
	}
	o := s.first
	if o.SetupPage.Code != http.StatusOK || !o.SetupForm || !o.SetupConsentOff || !o.SetupNotice {
		return fmt.Errorf("%s answered %d (form %v, consent off %v, notice %v)", path, o.SetupPage.Code, o.SetupForm, o.SetupConsentOff, o.SetupNotice)
	}
	return nil
}

func (s *wfrState) refused() error {
	if err := s.needFirst(); err != nil {
		return err
	}
	o := s.first
	if o.Refused.Code != http.StatusUnprocessableEntity || !o.RefusedNames {
		return fmt.Errorf("a save with model requests off answered %d (names Data sharing: %v), want 422 naming it", o.Refused.Code, o.RefusedNames)
	}
	if o.RootAfterRefuse.Code != http.StatusSeeOther || o.RootAfterRefuse.To != "/setup" {
		return fmt.Errorf("after the refused save / answered %d %q, want 303 to /setup", o.RootAfterRefuse.Code, o.RootAfterRefuse.To)
	}
	return nil
}

func (s *wfrState) saved(to string) error {
	if err := s.needFirst(); err != nil {
		return err
	}
	if a := s.first.Saved; a.Code/100 != 2 || a.To != to {
		return fmt.Errorf("the first-run save answered %d %q, want a 2xx redirecting to %q", a.Code, a.To, to)
	}
	return nil
}

func (s *wfrState) servesChat(root, setup, to string) error {
	if err := s.needFirst(); err != nil {
		return err
	}
	o := s.first
	if o.Root.Code != http.StatusOK || !o.RootChat || o.RootNotice {
		return fmt.Errorf("after the save %s answered %d (chat %v, first-run notice %v)", root, o.Root.Code, o.RootChat, o.RootNotice)
	}
	if o.SetupAfter.Code != http.StatusSeeOther || o.SetupAfter.To != to {
		return fmt.Errorf("a ready product's %s answered %d %q, want 303 to %q", setup, o.SetupAfter.Code, o.SetupAfter.To, to)
	}
	return nil
}

// layerPersisted reads the launch's one writable layer, the profile layer the
// settings form writes (profile.LayerPath), straight from the home.
func (s *wfrState) layerPersisted(name, provider string) error {
	if err := s.needFirst(); err != nil {
		return err
	}
	data, err := os.ReadFile(profile.LayerPath(s.home, name))
	if err != nil {
		return fmt.Errorf("the home has no %s profile layer after the save: %w", name, err)
	}
	if !bytes.Contains(data, []byte(provider)) {
		return fmt.Errorf("the user settings layer does not name %s:\n%s", provider, data)
	}
	if !bytes.Contains(data, []byte("secret://")) {
		return fmt.Errorf("the user settings layer holds no secret reference:\n%s", data)
	}
	if bytes.Contains(data, []byte(s.key)) {
		return errors.New("the user settings layer carries the key")
	}
	return nil
}

func (s *wfrState) restartChat(path string) error {
	if err := s.needFirst(); err != nil {
		return err
	}
	if a := s.first.RestartRoot; a.Code != http.StatusOK || !s.first.RestartChat {
		return fmt.Errorf("after a restart %s answered %d %q (chat %v), want the chat", path, a.Code, a.To, s.first.RestartChat)
	}
	return nil
}

func (s *wfrState) keyNowhere() error {
	if err := s.needFirst(); err != nil {
		return err
	}
	if s.first.Answers == 0 || s.first.AnswersCarryKey {
		return fmt.Errorf("of %d answers, one carries the key: %v", s.first.Answers, s.first.AnswersCarryKey)
	}
	var holders, unread []string
	err := filepath.WalkDir(s.home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Type()&fs.ModeType != 0 {
			return nil // a socket, pipe or link holds no stored bytes of its own
		}
		b, err := wfrReadRetry(p)
		if err != nil {
			// A file the step could not inspect is no proof the key is absent.
			unread = append(unread, fmt.Sprintf("%s: %v", p, err))
			return nil
		}
		if bytes.Contains(b, []byte(s.key)) {
			holders = append(holders, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(holders) > 0 {
		return fmt.Errorf("the key is stored in plain text in %q", holders)
	}
	if len(unread) > 0 {
		return fmt.Errorf("could not read %d file(s) of the home to prove the key is absent: %q", len(unread), unread)
	}
	return nil
}

// wfrReadWithin bounds wfrReadRetry: the five seconds its ten half-second
// tries used to take.
const wfrReadWithin = 5 * time.Second

// wfrReadRetry reads a regular file, retrying briefly because on Windows a
// host that is still stopping can hold its sqlite or secret-store files open.
// It polls the read (procwait) until it succeeds or the file is gone, for at
// most wfrReadWithin, and then returns the last read's error.
func wfrReadRetry(p string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wfrReadWithin)
	defer cancel()
	var b []byte
	var err error
	_ = procwait.Poll(ctx, func() bool {
		b, err = os.ReadFile(p)
		return err == nil || errors.Is(err, fs.ErrNotExist)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // removed by the host since the walk listed it
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// --- Shell HTML and CSP header stable ----------------------------------------------

func (s *wfrState) goldens(dir string) error {
	h, err := wfrModuleRoot()
	if err != nil {
		return err
	}
	s.goldenDir = filepath.Join(h, filepath.FromSlash(dir))
	for _, f := range []string{"shell-setup-en.html.golden", "shell-home-en.html.golden", "shell-csp.golden"} {
		if _, err := os.Stat(filepath.Join(s.goldenDir, f)); err != nil {
			return fmt.Errorf("the committed golden %s: %w", f, err)
		}
	}
	return nil
}

func (s *wfrState) renderShell(setup, home string) error {
	if err := wfrProbe(wfrShellSource, wfrScenariosDir, wfrShellFile, wfrShellName, nil, &s.shell); err != nil {
		return fmt.Errorf("the shell probe stopped after %v: %w", s.shell.Reached, err)
	}
	o := s.shell
	if !o.Finished {
		return fmt.Errorf("the shell probe stopped after %v", o.Reached)
	}
	for _, p := range []struct {
		page wfrPage
		want string
	}{{o.Setup, setup}, {o.Home, home}} {
		if p.page.Path != p.want || p.page.Code != http.StatusOK || p.page.At != p.want {
			return fmt.Errorf("GET %s answered %d at %s", p.want, p.page.Code, p.page.At)
		}
		if !p.page.TokenFound {
			return fmt.Errorf("GET %s: the page carries no form token to normalise", p.want)
		}
	}
	if o.Later/100 != 2 && o.Later/100 != 3 {
		return fmt.Errorf("set up later answered %d", o.Later)
	}
	s.shellRan = true
	return nil
}

func (s *wfrState) golden(name string, got []byte) error {
	want, err := os.ReadFile(filepath.Join(s.goldenDir, name))
	if err != nil {
		return err
	}
	if bytes.Equal(want, got) {
		return nil
	}
	at := 0
	for at < len(want) && at < len(got) && want[at] == got[at] {
		at++
	}
	lo := max(0, at-80)
	return fmt.Errorf("%s differs at byte %d:\nwant …%s\n got …%s", name, at, want[lo:min(len(want), at+80)], got[lo:min(len(got), at+80)])
}

func (s *wfrState) pageEquals(path, name string) error {
	if !s.shellRan {
		return errors.New("the shell was not rendered")
	}
	switch path {
	case "/setup":
		return s.golden(name, []byte(s.shell.Setup.HTML))
	case "/":
		return s.golden(name, []byte(s.shell.Home.HTML))
	}
	return fmt.Errorf("no rendered page %s", path)
}

func (s *wfrState) cspEquals(name string) error {
	if !s.shellRan {
		return errors.New("the shell was not rendered")
	}
	a, b := s.shell.Setup.CSP, s.shell.Home.CSP
	if a == "" || a != b {
		return fmt.Errorf("the shell's CSP differs between pages:\n%s\n%s", a, b)
	}
	return s.golden(name, []byte(strings.TrimSpace(a)+"\n"))
}

func (s *wfrState) cspStrict() error {
	if !s.shellRan {
		return errors.New("the shell was not rendered")
	}
	return wfrCSPStrict(s.shell.Home.CSP)
}

// wfrCSPStrict checks that policy denies by default and lets script run only from
// 'self' or a sha384 hash. Directive names are case-insensitive, and a duplicate is
// rejected because browsers silently apply only the first. Under CSP3,
// script-src-elem, script-src-attr, worker-src and child-src (worker-src's fallback)
// override script-src for their own targets, so each present one must pass the same
// allow-list (or be exactly 'none').
func wfrCSPStrict(policy string) error {
	dirs := map[string][]string{}
	for _, d := range strings.Split(policy, ";") {
		f := strings.Fields(d)
		if len(f) == 0 {
			continue
		}
		name := strings.ToLower(f[0])
		if _, dup := dirs[name]; dup {
			return fmt.Errorf("the policy repeats %s; browsers ignore all but the first", name)
		}
		dirs[name] = f[1:]
	}
	if !slices.Equal(dirs["default-src"], []string{"'none'"}) {
		return fmt.Errorf("default-src is %q, want 'none'", dirs["default-src"])
	}
	script, ok := dirs["script-src"]
	if !ok || !slices.Contains(script, "'self'") {
		return fmt.Errorf("script-src is %q, want 'self' and hashes", script)
	}
	if err := wfrScriptSources("script-src", script); err != nil {
		return err
	}
	for _, name := range []string{"script-src-elem", "script-src-attr", "worker-src", "child-src"} {
		srcs, ok := dirs[name]
		if !ok || slices.Equal(srcs, []string{"'none'"}) {
			continue
		}
		if len(srcs) == 0 {
			return fmt.Errorf("%s is empty", name)
		}
		if err := wfrScriptSources(name, srcs); err != nil {
			return err
		}
	}
	return nil
}

func wfrScriptSources(name string, srcs []string) error {
	for _, v := range srcs {
		if v != "'self'" && !strings.HasPrefix(v, "'sha384-") {
			return fmt.Errorf("%s allows %s", name, v)
		}
	}
	return nil
}

// --- CSP-violation-free load in Chromium -------------------------------------------

func (s *wfrState) preflight() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the CSP scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

func (s *wfrState) browserFirstRun(provider string) error {
	if s.info.Path == "" {
		return errors.New("no browser passed the preflight")
	}
	err := wfrProbe(wfrCSPSource, wfrWebDir, wfrCSPFile, wfrCSPName,
		[]string{"WFR_PROVIDER=" + provider, "WFR_ENDPOINT=" + wfrEndpoint, browser.EnvBrowser + "=" + s.info.Path}, &s.csp)
	if err != nil {
		return fmt.Errorf("the browser probe stopped after %v (violations %q): %w", s.csp.Reached, s.csp.Violations, err)
	}
	s.cspRan = true
	return nil
}

func (s *wfrState) needCSP() error {
	if !s.cspRan {
		return errors.New("the browser run did not complete")
	}
	return nil
}

func (s *wfrState) landedFirstRun() error {
	if err := s.needCSP(); err != nil {
		return err
	}
	if !strings.HasSuffix(s.csp.Landed, "/setup") {
		return fmt.Errorf("the sign-in landed on %q, want first run", s.csp.Landed)
	}
	return nil
}

func (s *wfrState) shellOpened() error {
	if err := s.needCSP(); err != nil {
		return err
	}
	if !s.csp.ConsentOn || !s.csp.ShellShown || strings.HasSuffix(s.csp.AfterSave, "/setup") {
		return fmt.Errorf("consent on %v, shell shown %v, after the save at %q", s.csp.ConsentOn, s.csp.ShellShown, s.csp.AfterSave)
	}
	return nil
}

func (s *wfrState) pagesLoaded() error {
	if err := s.needCSP(); err != nil {
		return err
	}
	if !s.csp.NotifyShown || !s.csp.AboutShown {
		return fmt.Errorf("notify island shown %v, about shown %v", s.csp.NotifyShown, s.csp.AboutShown)
	}
	return nil
}

func (s *wfrState) noViolations() error {
	if err := s.needCSP(); err != nil {
		return err
	}
	if s.csp.Violations == nil {
		return errors.New("the probe reported no recorder reading")
	}
	if len(s.csp.Violations) > 0 {
		return fmt.Errorf("the CSP recorder logged %d violations: %q", len(s.csp.Violations), s.csp.Violations)
	}
	return nil
}

func (s *wfrState) noTripwire() error {
	if err := s.needCSP(); err != nil {
		return err
	}
	if !s.csp.Finished {
		return fmt.Errorf("the browser probe stopped after %v", s.csp.Reached)
	}
	if s.csp.Tripwires != "" {
		return fmt.Errorf("tripwires %s", s.csp.Tripwires)
	}
	return nil
}

// --- child probe -------------------------------------------------------------------

// wfrProbe overlays source as file into the package dir and runs name there
// as a child go test under the scenario tag; the probe writes its JSON report
// to WFR_OUT, decoded into out.
func wfrProbe(source, dir, file, name string, extra []string, out any) error {
	h, err := wfrModuleRoot()
	if err != nil {
		return err
	}
	src, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	tmp := wfrOuterT.TempDir()
	probe := filepath.Join(tmp, file)
	if err := os.WriteFile(probe, src, 0o644); err != nil {
		return err
	}
	ov, err := json.Marshal(map[string]map[string]string{"Replace": {
		filepath.Join(h, filepath.FromSlash(dir), file): probe,
	}})
	if err != nil {
		return err
	}
	overlay := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(overlay, ov, 0o644); err != nil {
		return err
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("the go tool is required: %w", err)
	}
	outFile := filepath.Join(tmp, "out.json")
	ctx, cancel := context.WithTimeout(context.Background(), wfrProbeWait+2*time.Minute)
	defer cancel()
	// -count=1: the probe drives a built dsh and a browser, which the test cache does not track.
	cmd := exec.CommandContext(ctx, tool, "test", "-overlay", overlay, "-count=1", "-v", "-tags", "scenario",
		"-timeout", wfrProbeWait.String(), "-run", "^"+name+"$", "./"+dir+"/")
	cmd.Dir = h
	drop := []string{"GOWORK", "GOFLAGS", "WFR_OUT"}
	for _, kv := range extra {
		k, _, _ := strings.Cut(kv, "=")
		drop = append(drop, k)
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(d, k) }) {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, append([]string{"GOWORK=off", "WFR_OUT=" + outFile}, extra...)...)
	log, runErr := cmd.CombinedOutput()
	data, err := os.ReadFile(outFile)
	if err != nil {
		return fmt.Errorf("the probe %s wrote no result (%v): %v\n%s", name, runErr, err, log)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("the probe %s's result: %w", name, err)
	}
	if runErr != nil {
		return fmt.Errorf("the probe %s failed: %v\n%s", name, runErr, log)
	}
	fmt.Printf("    [probe %s passed]\n", name)
	return nil
}

func InitializeScenario_browser_ui_at_parity_web_product_first_run_and_speed_gate(ctx *godog.ScenarioContext) {
	s := &wfrState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = wfrState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.root != "" {
			_ = os.RemoveAll(s.root)
		}
		return c, err
	})

	ctx.Step(`^an empty temp home for dsh web built from this checkout$`, s.emptyHome)
	ctx.Step(`^dsh web starts on it, the owner signs in over loopback and requests "([^"]*)"$`, s.requestRoot)
	ctx.Step(`^the owner chooses provider "([^"]*)" with model "([^"]*)" through first run$`, s.choose)
	ctx.Step(`^"/" on the empty home answered (\d+) to "([^"]*)"$`, s.emptyRedirect)
	ctx.Step(`^"([^"]*)" served the first-run form with model requests off$`, s.setupForm)
	ctx.Step(`^a save while model requests were off was refused naming Data sharing, and "/" still redirected$`, s.refused)
	ctx.Step(`^the first-run save with model requests on redirected to "([^"]*)"$`, s.saved)
	ctx.Step(`^"([^"]*)" then served the chat without the first-run notice, and "([^"]*)" redirected to "([^"]*)"$`, s.servesChat)
	ctx.Step(`^the home's "([^"]*)" profile layer names "([^"]*)" with a secret reference, not the key$`, s.layerPersisted)
	ctx.Step(`^after dsh web restarted on the same home "([^"]*)" still served the chat$`, s.restartChat)
	ctx.Step(`^no answer and no file of the home carries the key$`, s.keyNowhere)

	ctx.Step(`^the shell goldens committed under "([^"]*)"$`, s.goldens)
	ctx.Step(`^dsh web as shipped renders "([^"]*)" and, after "set up later", "([^"]*)" in English on an empty home$`, s.renderShell)
	ctx.Step(`^the "([^"]*)" HTML equals the golden "([^"]*)"$`, s.pageEquals)
	ctx.Step(`^both pages carry the same Content-Security-Policy header, equal to the golden "([^"]*)"$`, s.cspEquals)
	ctx.Step(`^the policy denies by default and allows no inline or remote script$`, s.cspStrict)

	ctx.Step(`^Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight$`, s.preflight)
	ctx.Step(`^the built dsh web on an empty home is opened in it and first run saves provider "([^"]*)"$`, s.browserFirstRun)
	ctx.Step(`^the sign-in landed on first run$`, s.landedFirstRun)
	ctx.Step(`^the first-run save opened the shell$`, s.shellOpened)
	ctx.Step(`^the General settings with the notify island and the About page loaded$`, s.pagesLoaded)
	ctx.Step(`^the CSP recorder logged zero violations$`, s.noViolations)
	ctx.Step(`^the browser run tripped no tripwire$`, s.noTripwire)
}

func TestE2E_browser_ui_at_parity_web_product_first_run_and_speed_gate(t *testing.T) {
	wfrOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_web_product_first_run_and_speed_gate,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_web_product_first_run_and_speed_gate.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the web product first run and shell scenarios failed")
	}
}
