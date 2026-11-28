//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// cdpOuterT is the suite's *testing.T, used for the stub build's temp dir.
var cdpOuterT *testing.T

var (
	cdpStubOnce sync.Once
	cdpStubPath string
	cdpStubErr  error
)

// cdpModuleRoot is src/harness, three levels above this package's directory.
func cdpModuleRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", ".."))
}

func cdpGoTool() (string, error) {
	tool, err := exec.LookPath("go")
	if err != nil {
		return "", fmt.Errorf("the go tool is required: %w", err)
	}
	return tool, nil
}

// cdpBuildStub builds the stub browser once per test binary with the go tool
// into the suite's temp dir; the e2e package has no dshbin.Main TestMain.
func cdpBuildStub(pkg string) (string, error) {
	cdpStubOnce.Do(func() {
		root, err := cdpModuleRoot()
		if err != nil {
			cdpStubErr = err
			return
		}
		tool, err := cdpGoTool()
		if err != nil {
			cdpStubErr = err
			return
		}
		dir := ""
		if cdpOuterT != nil {
			dir = cdpOuterT.TempDir()
		} else if dir, err = os.MkdirTemp("", "dsh-stubbrowser-"); err != nil {
			cdpStubErr = err
			return
		}
		out := filepath.Join(dir, "stubbrowser")
		if runtime.GOOS == "windows" {
			out += ".exe"
		}
		cmd := exec.Command(tool, "build", "-o", out, pkg)
		cmd.Dir = root
		if b, err := cmd.CombinedOutput(); err != nil {
			cdpStubErr = fmt.Errorf("go build %s: %v\n%s", pkg, err, b)
			return
		}
		cdpStubPath = out
	})
	return cdpStubPath, cdpStubErr
}

// cdpRecordingTB is a testing.TB that records Fatal and Skip calls; any other
// method is the nil embedded interface and panics, so an unexpected call shows.
type cdpRecordingTB struct {
	testing.TB
	mu     sync.Mutex
	fatals []string
	skips  []string
}

func (r *cdpRecordingTB) Helper() {}

func (r *cdpRecordingTB) Fatal(args ...any) { r.fatal(fmt.Sprint(args...)) }

func (r *cdpRecordingTB) Fatalf(format string, args ...any) { r.fatal(fmt.Sprintf(format, args...)) }

func (r *cdpRecordingTB) FailNow() { r.fatal("FailNow") }

func (r *cdpRecordingTB) Skip(args ...any) { r.skip(fmt.Sprint(args...)) }

func (r *cdpRecordingTB) Skipf(format string, args ...any) { r.skip(fmt.Sprintf(format, args...)) }

func (r *cdpRecordingTB) SkipNow() { r.skip("SkipNow") }

func (r *cdpRecordingTB) fatal(msg string) {
	r.mu.Lock()
	r.fatals = append(r.fatals, msg)
	r.mu.Unlock()
	runtime.Goexit()
}

func (r *cdpRecordingTB) skip(msg string) {
	r.mu.Lock()
	r.skips = append(r.skips, msg)
	r.mu.Unlock()
	runtime.Goexit()
}

// cdpState is one scenario's state.
type cdpState struct {
	lookupCalled bool
	lookup       func() (string, error)
	getenv       func(string) string
	tb           *cdpRecordingTB
	returned     bool

	stub     string
	envSaved map[string]*string
	info     browser.Info
	err      error
	took     time.Duration

	root       string
	deps       []archtest.Package
	all        []archtest.Package
	violations []string
}

func (s *cdpState) setenv(k, v string) error {
	if _, ok := s.envSaved[k]; !ok {
		if old, had := os.LookupEnv(k); had {
			s.envSaved[k] = &old
		} else {
			s.envSaved[k] = nil
		}
	}
	return os.Setenv(k, v)
}

func (s *cdpState) restoreEnv() {
	for k, v := range s.envSaved {
		if v == nil {
			_ = os.Unsetenv(k)
		} else {
			_ = os.Setenv(k, *v)
		}
	}
	s.envSaved = map[string]*string{}
}

// --- Scenario: Missing browser fails, never skips ---

func (s *cdpState) lookupFindsNothing() error {
	s.lookup = func() (string, error) {
		s.lookupCalled = true
		return "", errors.New("no chrome on this runner")
	}
	return nil
}

func (s *cdpState) envUnset(name string) error {
	if name != browser.EnvBrowser {
		return fmt.Errorf("expected %s, got %s", browser.EnvBrowser, name)
	}
	s.getenv = func(k string) string {
		if k == browser.EnvBrowser {
			return ""
		}
		return os.Getenv(k)
	}
	return nil
}

func (s *cdpState) requireRuns() error {
	p := browser.Probe{Getenv: s.getenv, Lookup: s.lookup}
	s.tb = &cdpRecordingTB{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Require(s.tb)
		s.returned = true
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		return errors.New("browser.Require did not finish within 30s")
	}
	if !s.lookupCalled {
		return errors.New("Require never consulted the lookup function")
	}
	return nil
}

func (s *cdpState) oneFatalNaming(reason string) error {
	if len(s.tb.fatals) != 1 {
		return fmt.Errorf("Fatal calls = %q, want exactly one", s.tb.fatals)
	}
	if !strings.Contains(s.tb.fatals[0], reason) {
		return fmt.Errorf("Fatal %q does not name %s", s.tb.fatals[0], reason)
	}
	return nil
}

func (s *cdpState) noSkip() error {
	if len(s.tb.skips) != 0 {
		return fmt.Errorf("Require skipped: %q", s.tb.skips)
	}
	return nil
}

func (s *cdpState) didNotReturn() error {
	if s.returned {
		return errors.New("Require returned instead of failing the test")
	}
	return nil
}

// --- Scenario: Version floor and start timeout ---

func (s *cdpState) stubBuilt(pkg string) error {
	p, err := cdpBuildStub(pkg)
	if err != nil {
		return err
	}
	s.stub = p
	if err := s.setenv(browser.EnvBrowser, p); err != nil {
		return err
	}
	return s.setenv("DSH_STUBBROWSER_HANG", "")
}

func (s *cdpState) stubBelowPin() error {
	return s.setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(browser.MinMajor-1)+".0.7000.1")
}

func (s *cdpState) stubAtPinHangs() error {
	if err := s.setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(browser.MinMajor)+".0.7000.1"); err != nil {
		return err
	}
	return s.setenv("DSH_STUBBROWSER_HANG", "1")
}

func (s *cdpState) preflightRuns() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	start := time.Now()
	s.info, s.err = browser.Preflight(ctx)
	s.took = time.Since(start)
	return nil
}

func (s *cdpState) preflightFails(reason string) error {
	if s.err == nil {
		return fmt.Errorf("preflight passed (%+v), want %s", s.info, reason)
	}
	if !herr.Has(s.err, herr.Reason(reason)) {
		return fmt.Errorf("preflight error %v, want reason %s", s.err, reason)
	}
	return nil
}

func (s *cdpState) infoBelowPin(source string) error {
	if s.info.Major != browser.MinMajor-1 || s.info.Path != s.stub || s.info.Source != source {
		return fmt.Errorf("info %+v, want major %d from %s at %s", s.info, browser.MinMajor-1, source, s.stub)
	}
	return nil
}

func (s *cdpState) within(secs int) error {
	if s.took > time.Duration(secs)*time.Second {
		return fmt.Errorf("preflight took %s, want within %ds", s.took, secs)
	}
	return nil
}

// --- Scenario: chromedp stays out of the product ---

func cdpGoList(dir, pattern string, env ...string) ([]archtest.Package, error) {
	tool, err := cdpGoTool()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(tool, "list", "-e", "-deps", "-json", pattern)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -deps %s in %s: %v\n%s", pattern, dir, err, stderr.String())
	}
	return archtest.Parse(bytes.NewReader(out))
}

func cdpWithin(path, module string) bool {
	return path == module || strings.HasPrefix(path, module+"/")
}

func cdpRule9() (archtest.Rule, error) {
	for _, r := range archtest.Rules {
		if strings.HasPrefix(r.Name, "rule 9:") {
			return r, nil
		}
	}
	return archtest.Rule{}, errors.New("archtest.Rules has no rule 9")
}

func (s *cdpState) repoTree() error {
	root, err := cdpModuleRoot()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, "cmd", "dsh")); err != nil {
		return fmt.Errorf("the harness module at %s has no cmd/dsh: %v", root, err)
	}
	s.root = root
	return nil
}

func (s *cdpState) rule9OverProduct(string) error {
	deps, err := cdpGoList(s.root, "./cmd/dsh")
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(deps, func(p archtest.Package) bool { return p.ImportPath == archtest.DshCommand }) {
		return fmt.Errorf("go list -deps ./cmd/dsh did not list %s", archtest.DshCommand)
	}
	r, err := cdpRule9()
	if err != nil {
		return err
	}
	s.deps = deps
	s.violations = r.Check(deps)
	return nil
}

func (s *cdpState) noProductEntry(mod string) error {
	for _, p := range s.deps {
		if cdpWithin(p.ImportPath, mod) {
			return fmt.Errorf("go list -deps ./cmd/dsh lists %s", p.ImportPath)
		}
	}
	return nil
}

func (s *cdpState) noProductViolation() error {
	if len(s.violations) != 0 {
		return fmt.Errorf("rule 9 over ./cmd/dsh: %q", s.violations)
	}
	return nil
}

func (s *cdpState) onlyImporter(rel string) error {
	all, err := cdpGoList(s.root, "./...")
	if err != nil {
		return err
	}
	owner := archtest.HarnessModule + "/" + rel
	if owner != archtest.BrowserPackage {
		return fmt.Errorf("owner %s is not archtest.BrowserPackage %s", owner, archtest.BrowserPackage)
	}
	var importers []string
	for _, p := range all {
		if !cdpWithin(p.ImportPath, archtest.HarnessModule) {
			continue
		}
		if slices.ContainsFunc(slices.Concat(p.Imports, p.TestImports, p.XTestImports), func(imp string) bool {
			return cdpWithin(imp, archtest.ChromedpModule)
		}) {
			importers = append(importers, p.ImportPath)
		}
	}
	if !slices.Equal(importers, []string{owner}) {
		return fmt.Errorf("chromedp importers in the harness module = %q, want only %s", importers, owner)
	}
	s.all = all
	return nil
}

func (s *cdpState) rule9OverFixture(rel string) error {
	pkgs, err := cdpGoList(filepath.Join(s.root, filepath.FromSlash(rel)), "./...", "GOWORK=off")
	if err != nil {
		return err
	}
	r, err := cdpRule9()
	if err != nil {
		return err
	}
	s.violations = r.Check(pkgs)
	if len(s.violations) == 0 {
		return errors.New("rule 9 passed the seeded fixture")
	}
	return nil
}

func (s *cdpState) reportsImport(rel string) error {
	want := archtest.HarnessModule + "/" + rel + " imports " + archtest.ChromedpModule + "/chromedp; only " + archtest.BrowserPackage + " may"
	if !slices.Contains(s.violations, want) {
		return fmt.Errorf("rule 9 violations %q lack %q", s.violations, want)
	}
	return nil
}

func (s *cdpState) reportsDepends(root, via string) error {
	r := archtest.HarnessModule + "/" + root
	v := archtest.HarnessModule + "/" + via
	c := archtest.ChromedpModule + "/chromedp"
	want := r + " depends on " + c + " through " + r + " -> " + v + " -> " + c
	if !slices.Contains(s.violations, want) {
		return fmt.Errorf("rule 9 violations %q lack %q", s.violations, want)
	}
	return nil
}

func (s *cdpState) noViolationNaming(rel string) error {
	pkg := archtest.HarnessModule + "/" + rel
	for _, v := range s.violations {
		if strings.HasPrefix(v, pkg+" ") {
			return fmt.Errorf("rule 9 fails the allowed importer: %q", v)
		}
	}
	return nil
}

func InitializeScenario_m3_entry_and_evidence_scaffolding_chromium_driver_and_preflight(ctx *godog.ScenarioContext) {
	s := &cdpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = cdpState{envSaved: map[string]*string{}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.restoreEnv()
		return c, nil
	})

	ctx.Step(`^a lookup function that finds no binary$`, s.lookupFindsNothing)
	ctx.Step(`^"([^"]*)" is unset$`, s.envUnset)
	ctx.Step(`^browser\.Require runs inside a recorded testing\.TB fake$`, s.requireRuns)
	ctx.Step(`^the fake records exactly one Fatal naming "([^"]*)"$`, s.oneFatalNaming)
	ctx.Step(`^the fake records no Skip call$`, s.noSkip)
	ctx.Step(`^Require did not return$`, s.didNotReturn)

	ctx.Step(`^the stub browser binary built from "([^"]*)"$`, s.stubBuilt)
	ctx.Step(`^the stub prints a major version one below the pin$`, s.stubBelowPin)
	ctx.Step(`^the stub prints the pinned major version but hangs on start$`, s.stubAtPinHangs)
	ctx.Step(`^browser\.Preflight runs on the stub$`, s.preflightRuns)
	ctx.Step(`^the preflight fails with "([^"]*)"$`, s.preflightFails)
	ctx.Step(`^the preflight info names the stub at one major below the pin from "([^"]*)"$`, s.infoBelowPin)
	ctx.Step(`^the preflight returned within (\d+) seconds$`, s.within)

	ctx.Step(`^the repository tree of the harness module$`, s.repoTree)
	ctx.Step(`^the archtest rule 9 check runs over "([^"]*)"$`, s.rule9OverProduct)
	ctx.Step(`^the product dependency list has no "([^"]*)" entry$`, s.noProductEntry)
	ctx.Step(`^rule 9 reports no violation for the product$`, s.noProductViolation)
	ctx.Step(`^across the module only "([^"]*)" imports chromedp$`, s.onlyImporter)
	ctx.Step(`^the archtest rule 9 check runs over the seeded fixture "([^"]*)"$`, s.rule9OverFixture)
	ctx.Step(`^rule 9 reports that "([^"]*)" imports chromedp$`, s.reportsImport)
	ctx.Step(`^rule 9 reports that "([^"]*)" depends on chromedp through "([^"]*)"$`, s.reportsDepends)
	ctx.Step(`^rule 9 reports no violation naming "([^"]*)"$`, s.noViolationNaming)
}

func TestE2E_m3_entry_and_evidence_scaffolding_chromium_driver_and_preflight(t *testing.T) {
	cdpOuterT = t
	t.Cleanup(func() { cdpOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_m3_entry_and_evidence_scaffolding_chromium_driver_and_preflight,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"m3_entry_and_evidence_scaffolding_chromium_driver_and_preflight.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
