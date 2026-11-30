//go:build e2e

package e2e

// The Stage 5.3 suite (implementation-plan Stage 5.3, impl.md step 22.2):
// TC-21s, DH-E-HOST-1 in a real Chromium, and TC-22s, DH-E-API-2, bridged to
// the scenario package (bridge_test.go) with the dsh this checkout builds.
// Without E5 (no second machine or trusted TLS proxy) the DH-E-API-2 row must
// read "not run" naming why, and the admission and forgery contract the row
// proves is walked on this machine's loopback in Chromium instead, so the
// suite asserts real behaviour either way and never reports a skip as a pass.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

const (
	s53Feature = "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission.feature"
	s53Host1   = "DH-E-HOST-1"
	s53API2    = "DH-E-API-2"
	s53Walks   = "TestS19ManualWalks"
	s53SignIn  = "TestBrowserSignInReuseAndOtherOrigins"
	s53Admit   = "TestSecondMachineAdmittedOnlyAfterApproval"
)

// s53Defaults are the scenario inputs a lane machine needs that have a value
// that works anywhere: the arguments starting the web host, and a host name
// Chromium resolves to the loopback address (*.localhost) that no allow-list holds.
var s53Defaults = map[string]string{
	"DSH_SCENARIO_WEB_ARGS":    "web",
	"DSH_SCENARIO_HOST1_ALIAS": "dsh-alias.localhost",
}

// s53E5 are the inputs whose absence means no E5 environment (realenv_test.go needE5).
var s53E5 = []string{"DSH_SCENARIO_HOST2_BROWSER", "DSH_SCENARIO_HOST2_PROXY"}

// s53Step matches one browser step the scenarios log: its name, the URL asked
// for ("" for a reload), the URL the tab ended at and the document's status.
var s53Step = regexp.MustCompile(`chromium (\S+) (\S*): (\S+) (\d+), \d+ tabs`)

type s53BrowserStep struct {
	name, asked, at string
	status          int
}

func s53Steps(output string) []s53BrowserStep {
	var out []s53BrowserStep
	for _, m := range s53Step.FindAllStringSubmatch(output, -1) {
		var status int
		fmt.Sscanf(m[4], "%d", &status)
		out = append(out, s53BrowserStep{name: m[1], asked: m[2], at: m[3], status: status})
	}
	return out
}

func s53Origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// s53Entry is the DH-S-22 entry's verdict, taken once per run.
var s53Entry struct {
	once sync.Once
	root string
	err  error
}

var s53T testing.TB

type s53Scenario struct {
	pre      s22Preflight
	root     string
	restore  []func()
	host1    *brgRun
	host1Out string
	api2     *brgRun
	walk     string
}

func (s *s53Scenario) setenv(k, v string) {
	old, had := os.LookupEnv(k)
	os.Setenv(k, v)
	s.restore = append(s.restore, func() {
		if had {
			os.Setenv(k, old)
		} else {
			os.Unsetenv(k)
		}
	})
}

// prepare gives the bridged runs their defaults and, where the temporary
// directory is too long for the host's control socket path (AF_UNIX allows
// about 108 bytes; the scenario nests its home several levels below it), a
// short one.
func (s *s53Scenario) prepare() error {
	for k, v := range s53Defaults {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			s.setenv(k, v)
		}
	}
	if len(os.TempDir()) <= 16 {
		return nil
	}
	short := "/tmp"
	if runtime.GOOS == "windows" {
		short = filepath.VolumeName(os.TempDir()) + `\dsh-t`
	}
	if err := os.MkdirAll(short, 0o755); err != nil {
		return fmt.Errorf("a short temporary directory for the control socket: %w", err)
	}
	for _, k := range []string{"TMP", "TEMP", "TMPDIR"} {
		s.setenv(k, short)
	}
	return nil
}

func (s *s53Scenario) cleanup() {
	for i := len(s.restore) - 1; i >= 0; i-- {
		s.restore[i]()
	}
	s.restore = nil
}

// entry runs harness-gate entry --story harness:DSH-M3 --stage DH-S-22 over
// this checkout. When it holds, the rows are the story's evidence; when it is
// refused (M3-DEC-1: DH-S-21 and DH-S-17 not closed yet) the refusal must be
// the gate's own non-zero exit naming a cause, and the rows go to a scratch
// tree holding a copy of the acceptance index, so no run file is taken for
// evidence before the entry.
func (s *s53Scenario) entry() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	s53Entry.once.Do(func() {
		repo, err := brgRepoRoot()
		if err != nil {
			s53Entry.err = err
			return
		}
		err = s22Entry(s53T, repo)
		var refused *brgRefused
		switch {
		case err == nil:
			s53Entry.root = repo
			return
		case !errors.As(err, &refused):
			s53Entry.err = fmt.Errorf("the DH-S-22 entry could not be evaluated: %w", err)
			return
		case refused.Code == 0 || !strings.Contains(refused.Stdout+refused.Stderr, "DH-S-22 entry"):
			s53Entry.err = fmt.Errorf("the DH-S-22 entry was refused without naming its cause: %w", err)
			return
		}
		s53T.Logf("the DH-S-22 entry does not hold yet (M3-DEC-1); rows go to a scratch tree:\n%v", err)
		root, err := os.MkdirTemp("", "s53-root-")
		if err != nil {
			s53Entry.err = err
			return
		}
		s53T.Cleanup(func() { _ = os.RemoveAll(root) })
		index, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(brgIndex)))
		if err == nil {
			dst := filepath.Join(root, filepath.FromSlash(brgIndex))
			if err = os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
				err = os.WriteFile(dst, index, 0o644)
			}
		}
		s53Entry.root, s53Entry.err = root, err
	})
	s.root = s53Entry.root
	return s53Entry.err
}

func (s *s53Scenario) bridge(id, test string) (*brgRun, string, error) {
	if s.root == "" {
		return nil, "", errors.New("the DH-S-22 entry must decide where the rows go first")
	}
	repo, err := brgRepoRoot()
	if err != nil {
		return nil, "", err
	}
	b := &brgBridge{harness: filepath.Join(repo, "src", "harness"), pkg: brgScenarios, root: s.root, out: os.Stdout}
	r, err := b.run(s53T, id, test)
	if r == nil {
		return nil, "", fmt.Errorf("the bridge did not run %s %s: %v", id, test, err)
	}
	data, rerr := os.ReadFile(r.File)
	if rerr != nil {
		return r, "", fmt.Errorf("%s's run file %s: %w", id, r.File, rerr)
	}
	if !strings.Contains(string(data), "result: "+r.Result+"\n") || !strings.Contains(string(data), "row: "+r.Row+"\n") {
		return r, "", fmt.Errorf("%s's run file %s does not record its result %q and row", id, r.File, r.Result)
	}
	return r, string(data), nil
}

func (s *s53Scenario) runHost1() error {
	r, out, err := s.bridge(s53Host1, s53SignIn)
	s.host1, s.host1Out = r, out
	if r != nil && out != "" {
		return nil
	}
	return err
}

func (s *s53Scenario) host1Passed() error {
	if s.host1 == nil {
		return errors.New("DH-E-HOST-1 has not run")
	}
	if !s.host1.passed() {
		return fmt.Errorf("the DH-E-HOST-1 row reads %q, want passed; the run's output is in %s", s.host1.Result, s.host1.File)
	}
	return nil
}

func (s *s53Scenario) host1Steps() ([]s53BrowserStep, error) {
	if err := s.host1Passed(); err != nil {
		return nil, err
	}
	steps := s53Steps(s.host1Out)
	if len(steps) == 0 {
		return nil, fmt.Errorf("the DH-E-HOST-1 run %s logs no browser step", s.host1.File)
	}
	return steps, nil
}

// signedIn: the first open of a printed link shows the UI (200) at an
// address with no token.
func (s *s53Scenario) signedIn() error {
	steps, err := s.host1Steps()
	if err != nil {
		return err
	}
	for _, st := range steps {
		if st.name == "open" && strings.Contains(st.asked, "token=") {
			if st.status != 200 || strings.Contains(st.at, "token=") {
				return fmt.Errorf("the printed link ended at %s (%d), want the UI with no token in the address bar", st.at, st.status)
			}
			return nil
		}
	}
	return errors.New("the DH-E-HOST-1 run never opened a printed link")
}

// sameHost: the second link (the one the running host printed for the second
// dsh) opens the UI on the first link's origin.
func (s *s53Scenario) sameHost() error {
	steps, err := s.host1Steps()
	if err != nil {
		return err
	}
	var opens []s53BrowserStep
	for _, st := range steps {
		if st.name == "open" && strings.Contains(st.asked, "token=") {
			opens = append(opens, st)
		}
	}
	if len(opens) < 2 {
		return fmt.Errorf("the DH-E-HOST-1 run opened %d printed links, want the first and the second dsh's", len(opens))
	}
	first, second := s53Origin(opens[0].at), opens[1]
	if second.status != 200 || s53Origin(second.at) != first || first == "" {
		return fmt.Errorf("the second dsh's link ended at %s (%d), want the UI on the same host %s", second.at, second.status, first)
	}
	return nil
}

// signedOut: the reload after sign-out is the host's 401 sign-in refusal on
// the host's origin (the scenario checks the page is auth/unauthorized).
func (s *s53Scenario) signedOut() error {
	steps, err := s.host1Steps()
	if err != nil {
		return err
	}
	for i, st := range steps {
		if st.name != "sign-out" {
			continue
		}
		for _, next := range steps[i+1:] {
			if next.name == "reload" {
				if next.status != 401 || s53Origin(next.at) != s53Origin(st.at) {
					return fmt.Errorf("after sign-out / answered %d at %s, want the host's 401 sign-in refusal", next.status, next.at)
				}
				return nil
			}
		}
		return errors.New("the DH-E-HOST-1 run never reloaded after sign-out")
	}
	return errors.New("the DH-E-HOST-1 run never signed out")
}

func (s *s53Scenario) runAPI2() error {
	r, _, err := s.bridge(s53API2, s53Admit)
	s.api2 = r
	if r == nil {
		return err
	}
	return nil
}

// api2Row: with E5 the row must be passed; without it the scenario must have
// been ended by needE5, so the row reads not run naming E5 and the missing input.
func (s *s53Scenario) api2Row() error {
	r := s.api2
	if r == nil {
		return errors.New("DH-E-API-2 has not run")
	}
	var missing []string
	for _, k := range s53E5 {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		if !r.passed() {
			return fmt.Errorf("with E5 present the DH-E-API-2 row reads %q, want passed; the run's output is in %s", r.Result, r.File)
		}
		return nil
	}
	if !strings.HasPrefix(r.Result, "not run (skipped: ") || !strings.Contains(r.Result, "E5 absent") ||
		!strings.Contains(r.Result, missing[0]+" is not set") || len(r.Fails) > 0 {
		return fmt.Errorf("without E5 (%s unset) the DH-E-API-2 row reads %q, want not run naming E5 absent and %s",
			strings.Join(missing, ", "), r.Result, missing[0])
	}
	s53T.Logf("DH-E-API-2 without E5: %s (row %s)", r.Result, r.Row)
	return nil
}

// runWalks runs DH-E-HOST-1's sign-in walk and the DH-S-19 forgery walk in
// Chromium on the loopback host. They are not the DH-E-API-2 row (no row is
// written for them): they prove its admission and forgery contract here.
func (s *s53Scenario) runWalks() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	repo, err := brgRepoRoot()
	if err != nil {
		return err
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("the go tool is required: %w", err)
	}
	tests := []string{s53SignIn, s53Walks}
	ctx, cancel := brgContext(s53T)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, brgArgs(brgScenarios, tests)...)
	cmd.Dir = filepath.Join(repo, "src", "harness")
	cmd.Env = os.Environ()
	var stdout strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stdout
	r := &brgRun{Test: strings.Join(tests, ","), Tests: tests, Passes: map[string]int{}}
	r.Exit = cmd.Run()
	out, _ := r.read([]byte(stdout.String()))
	s.walk = out
	if v := r.verdict(brgScenarios, out); v != "passed" {
		return fmt.Errorf("the loopback walks %s: %s:\n%s", r.Test, v, out)
	}
	return nil
}

// admitted: a browser holding no admission (a fresh profile with a used link)
// is refused, and the owner's fresh link (launch.open) reaches the shell.
func (s *s53Scenario) admitted() error {
	if s.walk == "" {
		return errors.New("the loopback walks have not run")
	}
	steps := s53Steps(s.walk)
	refused := -1
	for i, st := range steps {
		if st.name == "private" && strings.Contains(st.asked, "token=") && (st.status == 401 || st.status == 403) {
			refused = i
			break
		}
	}
	if refused < 0 {
		return fmt.Errorf("no unadmitted browser was refused with 401 or 403 in the walk:\n%s", s.walk)
	}
	for _, st := range steps[refused+1:] {
		if st.name == "private" && strings.Contains(st.asked, "token=") && st.status == 200 &&
			!strings.Contains(st.at, "token=") && s53Origin(st.at) == s53Origin(steps[refused].at) {
			return nil
		}
	}
	return fmt.Errorf("after the refusal the owner's fresh link never reached the shell in the fresh profile:\n%s", s.walk)
}

var s53Forgery = []*regexp.Regexp{
	regexp.MustCompile(`without the form token \(Chromium\): 403 web/forgery`),
	regexp.MustCompile(`with Origin \S+ \(http\): 403 web/forgery`),
}

func (s *s53Scenario) forgery() error {
	if s.walk == "" {
		return errors.New("the loopback walks have not run")
	}
	for _, re := range s53Forgery {
		if !re.MatchString(s.walk) {
			return fmt.Errorf("the walk shows no %q:\n%s", re.String(), s.walk)
		}
	}
	return nil
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission(ctx *godog.ScenarioContext) {
	s := &s53Scenario{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		return c, s.prepare()
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, nil
	})
	ctx.Step(s22PreflightRe, s.pre.step(s53T))
	ctx.Step(`^the DH-S-22 entry decides where the rows are recorded$`, s.entry)
	ctx.Step(`^the bridge runs TestBrowserSignInReuseAndOtherOrigins for DH-E-HOST-1$`, s.runHost1)
	ctx.Step(`^the DH-E-HOST-1 row reads passed$`, s.host1Passed)
	ctx.Step(`^the printed link signed the browser in with no token left in the address bar$`, s.signedIn)
	ctx.Step(`^the second dsh's fresh link opened the same host$`, s.sameHost)
	ctx.Step(`^after sign-out "/" answers the host's sign-in refusal$`, s.signedOut)
	ctx.Step(`^the bridge runs TestSecondMachineAdmittedOnlyAfterApproval for DH-E-API-2$`, s.runAPI2)
	ctx.Step(`^with E5 present the DH-E-API-2 row reads passed, and without it the row reads not run naming the absent second machine and proxy$`, s.api2Row)
	ctx.Step(`^the loopback admission and forgery walks run in Chromium on this machine$`, s.runWalks)
	ctx.Step(`^a browser without admission is refused with 401 or 403 and the owner's fresh link reaches the shell$`, s.admitted)
	ctx.Step(`^a post without the form token and a post from a foreign origin both answer 403 web/forgery$`, s.forgery)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission(t *testing.T) {
	s53T = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{s53Feature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.3 scenarios failed")
	}
}
