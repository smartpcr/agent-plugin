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
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// The harness:DSH-M4 Stage 10.2 suite (release candidate shell and page-policy
// scenarios, DH-S-48 steps 48.1..48.5):
//
//   - "Shell scenarios pass in Chromium" (@setup-lab-release-candidate;
//     service:chromium, service:windows-host, service:linux-wsl) runs the real
//     "harness-gate acceptance --stage DH-S-48 --step 48.<n> --lane win|wsl" built
//     from this checkout, on this checkout, for each step, with the lane's provided
//     inputs, and requires every row to record pass. It is selected only on a
//     Windows host or WSL machine with DSH_BIN, DSH_RELEASE_TAG and DSH_BROWSER set
//     (rcsChromiumVenueMissing); elsewhere it is deselected and logged as skipped.
//   - "Firefox checklist" (@setup-lab-firefox-checklist; service:firefox) runs the
//     DH-S-48 firefox preflight on DSH_FIREFOX and judges the committed checklist
//     the tester walked with closure.S48Checklist: no problem, no open row. It is
//     selected only where DSH_FIREFOX is set.
//   - venue mode: DSH_E2E_S102_VENUE=chromium, firefox or chromium,firefox (set by
//     .github/workflows/e2e-ui-and-release-candidate-acceptance.yml and its Azure
//     twin on the lab runners) makes the named scenarios required: a missing venue
//     input fails the test instead of deselecting it, and the test fails unless
//     each named scenario ran, passed and printed its "evidence: <scenario> passed
//     on the <lane> lane" line.
//   - the stand-ins (in-process proof, not release acceptance) run the same runner
//     over a scratch git repository whose evidence admits a scored DH-S-48 run with
//     every provided input withheld, and judge the committed checklist and fixtures
//     derived from it.

const (
	rcsStory = "harness:DSH-M4"

	// rcsChromiumTag and rcsFirefoxTag are the lab setups of the two acceptance
	// scenarios, selected only on their venue.
	rcsChromiumTag = "@setup-lab-release-candidate"
	rcsFirefoxTag  = "@setup-lab-firefox-checklist"

	// rcsVenueEnv names the lab scenarios a venue run requires (chromium, firefox).
	rcsVenueEnv = "DSH_E2E_S102_VENUE"

	// rcsLabTimeout bounds one step's run on the venue: each browser scenario has a
	// 20-minute deadline and the runner's scenario budget is 100 minutes. The five
	// steps (5 x 110m = 550m) fit inside the workflow's "go test -timeout 600m", so
	// a stuck step reports its own diagnostic before the test binary panics.
	rcsLabTimeout = 110 * time.Minute
	// rcsStandInTimeout bounds one step's run when every input is withheld.
	rcsStandInTimeout = 5 * time.Minute
)

// rcsShellSteps are the impl.md steps of implementation-plan Stage 10.2.
var rcsShellSteps = []string{"48.1", "48.2", "48.3", "48.4", "48.5"}

// rcsWantRows are the rows each step runs on a lane, written out from impl.md
// DH-S-48 and implementation-plan Stage 10.2 rather than read from the code under
// test: 48.1 runs BUNDLE-4 on both lanes and UTIL-3 and JOBS-6 on the clean
// Windows VM alone; ELECTRONBUILDER-1 is macOS-only and never runs.
var rcsWantRows = map[string]map[string][]string{
	"win": {
		"48.1": {"DH-E-BUNDLE-4", "DH-E-UTIL-3", "DH-E-JOBS-6"},
		"48.2": {"DH-E-WEBAPP-1", "DH-E-WEBAPP-2"},
		"48.3": {"DH-E-WEBAPP-4", "DH-E-GOUISTACK-4"},
		"48.4": {"DH-E-UICONV-2", "DH-E-GOUISTACK-3"},
		"48.5": {"DH-E-UICORE-4", "DH-E-UIKIT-3"},
	},
	"wsl": {
		"48.1": {"DH-E-BUNDLE-4"},
		"48.2": {"DH-E-WEBAPP-1", "DH-E-WEBAPP-2"},
		"48.3": {"DH-E-WEBAPP-4", "DH-E-GOUISTACK-4"},
		"48.4": {"DH-E-UICONV-2", "DH-E-GOUISTACK-3"},
		"48.5": {"DH-E-UICORE-4", "DH-E-UIKIT-3"},
	},
}

// rcsBrowserRows are the Chromium rows of 48.2..48.5, the rows with a Firefox
// checklist (two Firefox rows and a Safari row each).
var rcsBrowserRows = []string{
	"DH-E-WEBAPP-1", "DH-E-WEBAPP-2", "DH-E-WEBAPP-4", "DH-E-GOUISTACK-4",
	"DH-E-UICONV-2", "DH-E-GOUISTACK-3", "DH-E-UICORE-4", "DH-E-UIKIT-3",
}

const rcsMacOnly = "DH-E-ELECTRONBUILDER-1"

// rcsWithheld are the services the stand-in withholds: their inputs are removed
// from the runner's environment and the model route's client is a stub that fails.
var rcsWithheld = []acceptance.Service{
	acceptance.ServiceReleaseCandidate, acceptance.ServiceChromium, acceptance.ServiceFirefox,
	acceptance.ServiceCleanVM, acceptance.ServiceRouteClaude, acceptance.ServiceRouteCopilot,
}

// rcsWithheldEnv are the inputs of the withheld services.
var rcsWithheldEnv = []string{
	acceptance.BinEnv, acceptance.ReleaseTagEnv, acceptance.ReferenceRunnerEnv,
	acceptance.BrowserEnv, acceptance.FirefoxEnv, acceptance.CleanVMWinEnv,
}

var (
	rcsGateOnce sync.Once
	rcsGateDir  string
	rcsGateBin  string
	rcsGateErr  error
)

func rcsExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// rcsModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M4.
func rcsModuleRoot() (string, error) {
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(mod, "s32run.go")); err != nil {
		return "", fmt.Errorf("%s is not tools/harness-gate: %w", mod, err)
	}
	return mod, nil
}

func rcsRepoRoot() (string, error) {
	mod, err := rcsModuleRoot()
	if err != nil {
		return "", err
	}
	root, err := filepath.Abs(filepath.Join(mod, "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(acceptance.IndexPath))); err != nil {
		return "", fmt.Errorf("%s is not the repository root: %w", root, err)
	}
	return root, nil
}

// rcsLane is the DH-S-48 lane of this host: win on the Windows host, wsl on Linux.
func rcsLane() (string, error) {
	switch runtime.GOOS {
	case "windows":
		return "win", nil
	case "linux":
		return "wsl", nil
	}
	return "", fmt.Errorf("DH-S-48 has no lane for %s: its rows run on the Windows host and under WSL", runtime.GOOS)
}

// rcsHostService is the host service of lane and whether this host passes it, as
// the runner's windows-host and linux-wsl preflights decide.
func rcsHostService(lane string) (acceptance.Service, bool) {
	if lane == "win" {
		return acceptance.ServiceWindowsHost, runtime.GOOS == "windows"
	}
	if runtime.GOOS != "linux" {
		return acceptance.ServiceLinuxWSL, false
	}
	v, _ := os.ReadFile("/proc/version")
	return acceptance.ServiceLinuxWSL, os.Getenv("WSL_DISTRO_NAME") != "" || strings.Contains(strings.ToLower(string(v)), "microsoft")
}

// rcsLabEnv is this process's environment without the Go settings a child build or
// the runner must not inherit, plus extra.
func rcsLabEnv(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "GOFLAGS", "GOWORK", "GOOS", "GOARCH", "CGO_ENABLED":
			return true
		}
		return false
	})
	return append(env, extra...)
}

// rcsEnv is rcsLabEnv without the inputs of the withheld services and without any
// scenario driver (DSH_SCENARIO_*), so no row can reach a candidate, a browser, the
// clean VM or a driver.
func rcsEnv(extra ...string) []string {
	env := slices.DeleteFunc(rcsLabEnv(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		k = strings.ToUpper(k)
		return strings.HasPrefix(k, "DSH_SCENARIO_") || slices.ContainsFunc(rcsWithheldEnv, func(w string) bool { return strings.EqualFold(k, w) })
	})
	return append(env, extra...)
}

// rcsGate builds harness-gate from this checkout once.
func rcsGate() (string, error) {
	rcsGateOnce.Do(func() {
		mod, err := rcsModuleRoot()
		if err != nil {
			rcsGateErr = err
			return
		}
		if rcsGateDir, err = os.MkdirTemp("", "harness-gate-e2e-s48-shell-"); err != nil {
			rcsGateErr = err
			return
		}
		rcsGateBin = filepath.Join(rcsGateDir, rcsExe("harness-gate"))
		cmd := exec.Command("go", "build", "-o", rcsGateBin, ".")
		cmd.Dir = mod
		cmd.Env = rcsLabEnv("GOWORK=off", "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			rcsGateErr = fmt.Errorf("go build harness-gate: %v\n%s", err, out)
		}
	})
	return rcsGateBin, rcsGateErr
}

// rcsRunGate runs harness-gate with args in env within timeout and returns its
// stdout, stderr and exit code.
func rcsRunGate(env []string, timeout time.Duration, args ...string) (string, string, int, error) {
	bin, err := rcsGate()
	if err != nil {
		return "", "", 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// The context kills only harness-gate; its go test, drivers and browsers keep
	// the output pipes open. WaitDelay makes Wait close them and return.
	cmd.WaitDelay = 30 * time.Second
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return "", "", 0, fmt.Errorf("harness-gate %q did not finish within %s:\n%s\n%s", args, timeout, stdout.String(), stderr.String())
	case errors.As(err, &exit):
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	case err != nil:
		return "", "", 0, fmt.Errorf("harness-gate %q: %v", args, err)
	}
	return stdout.String(), stderr.String(), 0, nil
}

// rcsChromiumVenueMissing names what this machine lacks to run "Shell scenarios
// pass in Chromium"; empty selects it.
func rcsChromiumVenueMissing() []string {
	var missing []string
	if _, err := rcsLane(); err != nil {
		missing = append(missing, "a Windows host or WSL machine (GOOS is "+runtime.GOOS+")")
	}
	for _, k := range []string{acceptance.BinEnv, acceptance.ReleaseTagEnv, acceptance.BrowserEnv} {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			missing = append(missing, k)
		}
	}
	return missing
}

// rcsFirefoxVenueMissing names what this machine lacks to run "Firefox checklist";
// empty selects it.
func rcsFirefoxVenueMissing() []string {
	var missing []string
	if _, err := rcsLane(); err != nil {
		missing = append(missing, "a Windows host or WSL machine (GOOS is "+runtime.GOOS+")")
	}
	if strings.TrimSpace(os.Getenv(acceptance.FirefoxEnv)) == "" {
		missing = append(missing, acceptance.FirefoxEnv+" (the operator's Firefox)")
	}
	return missing
}

// rcsVenues parses DSH_E2E_S102_VENUE into the lab scenarios this run requires.
func rcsVenues() (map[string]bool, error) {
	out := map[string]bool{}
	for _, v := range strings.Split(os.Getenv(rcsVenueEnv), ",") {
		switch v = strings.ToLower(strings.TrimSpace(v)); v {
		case "":
		case "chromium", "firefox":
			out[v] = true
		default:
			return nil, fmt.Errorf("%s=%q: %q is neither chromium nor firefox", rcsVenueEnv, os.Getenv(rcsVenueEnv), v)
		}
	}
	return out, nil
}

// rcsLabPassed holds the evidence line of each lab scenario that ran and passed
// in this process, keyed by scenario name (godog runs scenarios one at a time).
var rcsLabPassed = map[string]string{}

// rcsNormalize is s with LF line ends.
func rcsNormalize(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// --- the scenario world ---

type rcsStepRun struct {
	step           string
	stdout, stderr string
	exit           int
	record         string
}

type rcsWorld struct {
	tmp []string

	lane string
	root string // the repository the runner runs in
	lab  bool
	env  []string
	runs []rcsStepRun

	// evidence is what a lab scenario proved, printed only when it passes.
	evidence string

	// the browser checklist
	doc      string // the record text judged
	problems []string
	open     []string
	rec      *closure.Record
}

func (w *rcsWorld) tempDir(pattern string) (string, error) {
	d, err := os.MkdirTemp("", pattern)
	if err == nil {
		w.tmp = append(w.tmp, d)
	}
	return d, err
}

func (w *rcsWorld) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", w.root, "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (w *rcsWorld) write(rel, body string) error {
	p := filepath.Join(w.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(body), 0o644)
}

func (w *rcsWorld) writeRecord(stage, status string) error {
	story, ok := closure.StageStory(stage)
	if !ok {
		return fmt.Errorf("%s has no story", stage)
	}
	return w.write(closure.RecordPath(story, stage), "# "+stage+" evidence\n\nClosure status: "+status+"\n")
}

// --- Scenario: Shell scenarios pass in Chromium (lab) ---

// labInputs holds the lab scenario pending while an input its preflights need is
// unset (the venue selects it on DSH_BIN, DSH_RELEASE_TAG and DSH_BROWSER; the win
// lane's clean VM rows also need DSH_CLEAN_VM_WIN). Pending fails the strict suite.
func (w *rcsWorld) labInputs() error {
	lane, err := rcsLane()
	if err != nil {
		return err
	}
	root, err := rcsRepoRoot()
	if err != nil {
		return err
	}
	w.lane, w.root, w.lab, w.env = lane, root, true, rcsLabEnv()
	need := []string{acceptance.BinEnv, acceptance.ReleaseTagEnv, acceptance.BrowserEnv}
	if lane == "win" {
		need = append(need, acceptance.CleanVMWinEnv)
	}
	var missing []string
	for _, k := range need {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		msg := fmt.Sprintf("pending: the %s lane's DH-S-48 inputs %s are not set, so the shell scenarios stay open", lane, strings.Join(missing, ", "))
		fmt.Printf("    [%s]\n", msg)
		return fmt.Errorf("%s: %w", msg, godog.ErrPending)
	}
	return nil
}

// runSteps runs "harness-gate acceptance --stage DH-S-48 --step <n>" for each
// shell step on this host's lane, each with its own evidence record outside the
// repository (the runner refuses a dirty tree).
func (w *rcsWorld) runSteps() error {
	out, err := w.tempDir("dhs48-shell-evidence-")
	if err != nil {
		return err
	}
	timeout := rcsStandInTimeout
	if w.lab {
		timeout = rcsLabTimeout
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	for _, step := range rcsShellSteps {
		evidence := filepath.Join(out, fmt.Sprintf("DH-S-48-%s-%s.txt", w.lane, step))
		args := []string{"acceptance", "--root", w.root, "--story", rcsStory, "--stage", acceptance.S48Stage,
			"--lane", w.lane, "--step", step, "--run", "e2e-s102-" + stamp, "--evidence", evidence}
		r := rcsStepRun{step: step}
		if r.stdout, r.stderr, r.exit, err = rcsRunGate(w.env, timeout, args...); err != nil {
			return err
		}
		b, err := os.ReadFile(evidence)
		if err != nil {
			return fmt.Errorf("step %s exited %d and wrote no evidence record: %v\nstdout:\n%s\nstderr:\n%s", step, r.exit, err, r.stdout, r.stderr)
		}
		r.record = rcsNormalize(string(b))
		w.runs = append(w.runs, r)
	}
	return nil
}

// rcsPreflight is one "preflight: <ID> (step <s>, lane <l>, credential <c>):
// preflight <services>: <result>" line of a record.
type rcsPreflight struct {
	id, step, lane string
	services       []string
	result         string
}

var rcsPreflightLine = regexp.MustCompile(`^preflight: (DH-E-[A-Z0-9]+-\d+) \(step ([0-9.]+), lane (\w+), credential [^)]*\): preflight ([a-z0-9, -]+?): (.*)$`)

// rcsRowPass matches a row verdict of pass in a runner record.
var rcsRowPass = regexp.MustCompile(`: pass\b`)

func rcsPreflights(record string) []rcsPreflight {
	var out []rcsPreflight
	for _, l := range strings.Split(record, "\n") {
		if m := rcsPreflightLine.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			out = append(out, rcsPreflight{id: m[1], step: m[2], lane: m[3], services: strings.Split(m[4], ", "), result: m[5]})
		}
	}
	return out
}

func (w *rcsWorld) selectsShellRows() error {
	if len(w.runs) != len(rcsShellSteps) {
		return fmt.Errorf("%d steps ran, want %d", len(w.runs), len(rcsShellSteps))
	}
	for _, r := range w.runs {
		var got []string
		for _, p := range rcsPreflights(r.record) {
			if p.step != r.step || p.lane != w.lane {
				return fmt.Errorf("step %s on lane %s preflighted %s of step %s, lane %s", r.step, w.lane, p.id, p.step, p.lane)
			}
			got = append(got, p.id)
		}
		if want := rcsWantRows[w.lane][r.step]; !slices.Equal(got, want) {
			return fmt.Errorf("step %s on lane %s preflighted %q, want %q\nrecord:\n%s", r.step, w.lane, got, want, r.record)
		}
		if strings.Contains(r.record, rcsMacOnly+" (") {
			return fmt.Errorf("step %s ran the macOS-only %s:\n%s", r.step, rcsMacOnly, r.record)
		}
	}
	return nil
}

// everyRowPasses requires each step to exit 0 with every row ready and handed to
// the scenarios gate under DSH_REQUIRE_SCENARIOS, which fails the run for a
// required scenario that fails or does not run.
func (w *rcsWorld) everyRowPasses() error {
	for _, r := range w.runs {
		if r.exit != 0 {
			return fmt.Errorf("step %s exited %d, want 0\nrecord:\n%s\nstderr:\n%s", r.step, r.exit, r.record, r.stderr)
		}
		for _, p := range rcsPreflights(r.record) {
			if !strings.HasPrefix(p.result, "ready") {
				return fmt.Errorf("step %s: %s did not pass its preflight: %s", r.step, p.id, p.result)
			}
		}
		want := "scenarios: " + acceptance.RequireEnv + "=" + strings.Join(rcsWantRows[w.lane][r.step], ",")
		if !slices.Contains(strings.Split(r.record, "\n"), want) {
			return fmt.Errorf("step %s's record lacks %q:\n%s", r.step, want, r.record)
		}
		if strings.Contains(r.record, "row: ") && strings.Contains(r.record, ": fail") || strings.Contains(r.record, "stays open") {
			return fmt.Errorf("step %s records a failed row:\n%s", r.step, r.record)
		}
	}
	return nil
}

// namesCandidateAndChrome checks each step's record names the candidate DSH_BIN
// resolves to by its SHA-256, and the pinned Chrome DSH_BROWSER resolves to by
// its path, all at one version, which the evidence names.
func (w *rcsWorld) namesCandidateAndChrome() error {
	bin, err := exec.LookPath(strings.TrimSpace(os.Getenv(acceptance.BinEnv)))
	if err != nil {
		return err
	}
	sum, err := acceptance.FileSHA256(bin)
	if err != nil {
		return err
	}
	// The gate runs in this process's directory and resolves DSH_BROWSER with
	// exec.LookPath too, so both name the same file once made absolute.
	chrome, err := exec.LookPath(strings.TrimSpace(os.Getenv(acceptance.BrowserEnv)))
	if err != nil {
		return err
	}
	if chrome, err = filepath.Abs(chrome); err != nil {
		return err
	}
	chromePrefix := "preflight: " + string(acceptance.ServiceChromium) + ": "
	chromeVersion := ""
	for _, r := range w.runs {
		lines := strings.Split(r.record, "\n")
		rc := slices.IndexFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, "preflight: "+string(acceptance.ServiceReleaseCandidate)+": ") && strings.Contains(l, "sha256="+sum+" ")
		})
		if rc < 0 {
			return fmt.Errorf("step %s's record does not name the candidate %s by sha256=%s:\n%s", r.step, bin, sum, r.record)
		}
		if r.step == "48.1" {
			continue // 48.1 has no browser row
		}
		version := ""
		for _, l := range lines {
			path, v, ok := rcsChromeIdentity(l, chromePrefix)
			if !ok {
				continue
			}
			if abs, err := filepath.Abs(path); err == nil && abs == chrome {
				version = v
				break
			}
		}
		if version == "" {
			return fmt.Errorf("step %s's record does not name the pinned Chrome %s (%s=%s) with its version:\n%s",
				r.step, chrome, acceptance.BrowserEnv, os.Getenv(acceptance.BrowserEnv), r.record)
		}
		if chromeVersion != "" && version != chromeVersion {
			return fmt.Errorf("step %s's record names Chrome %s at version %s, an earlier step at %s", r.step, chrome, version, chromeVersion)
		}
		chromeVersion = version
	}
	if chromeVersion == "" {
		return fmt.Errorf("no step's record names the pinned Chrome %s", chrome)
	}
	w.evidence = fmt.Sprintf("steps %s, every row pass, candidate %s sha256=%s, release %s, Chrome %s (version %s)",
		strings.Join(rcsShellSteps, " "), bin, sum, os.Getenv(acceptance.ReleaseTagEnv), chrome, chromeVersion)
	return nil
}

// rcsChromeIdentity splits a "<prefix><path> (version <version>)" record line
// into the browser's path and version.
func rcsChromeIdentity(line, prefix string) (path, version string, ok bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), prefix)
	if !ok || !strings.HasSuffix(rest, ")") {
		return "", "", false
	}
	i := strings.LastIndex(rest, " (version ")
	if i <= 0 {
		return "", "", false
	}
	version = strings.TrimSuffix(rest[i+len(" (version "):], ")")
	if version == "" {
		return "", "", false
	}
	return rest[:i], version, true
}

func (w *rcsWorld) macOnlyRefused() error {
	stdout, stderr, exit, err := rcsRunGate(w.env, time.Minute, "acceptance", "--root", w.root, "--stage", acceptance.S48Stage,
		"--lane", w.lane, "--scenario", rcsMacOnly, "--run", "e2e-s102-macos")
	if err != nil {
		return err
	}
	want := rcsMacOnly + " is macOS-only: " + acceptance.NotRunMacOS
	if exit != 2 || !strings.Contains(stderr, want) {
		return fmt.Errorf("--scenario %s on lane %s exited %d, want 2 naming %q\nstdout:\n%s\nstderr:\n%s", rcsMacOnly, w.lane, exit, want, stdout, stderr)
	}
	return nil
}

// --- Scenario: Without the candidate no shell row runs and none records pass ---

// scratchAdmitted writes a scratch git repository whose evidence admits a scored
// DH-S-48 run: DH-S-40..DH-S-47 and DH-S-22 closed, and the golden closed DH-S-39
// record rewritten to cite the repository's base commit; a go.mod at the module
// floor makes it a module root the runner accepts.
func (w *rcsWorld) scratchAdmitted() error {
	lane, err := rcsLane()
	if err != nil {
		return err
	}
	w.lane = lane
	if w.root, err = w.tempDir("dhs48-shell-scratch-"); err != nil {
		return err
	}
	mod, err := rcsModuleRoot()
	if err != nil {
		return err
	}
	gomod, err := os.ReadFile(filepath.Join(mod, "go.mod"))
	if err != nil {
		return err
	}
	floor := regexp.MustCompile(`(?m)^go (\S+)\s*$`).FindStringSubmatch(rcsNormalize(string(gomod)))
	if floor == nil {
		return fmt.Errorf("%s has no go line", filepath.Join(mod, "go.mod"))
	}
	if _, err := w.git("init", "-q"); err != nil {
		return err
	}
	if err := w.write("go.mod", "module example.invalid/dhs48scratch\n\ngo "+floor[1]+"\n"); err != nil {
		return err
	}
	if err := w.write(acceptance.IndexPath, "built-through: DH-S-11\nstages:\n  DH-S-22: []\n  DH-S-48: []\n"); err != nil {
		return err
	}
	for n := 40; n <= 47; n++ {
		if err := w.writeRecord(fmt.Sprintf("DH-S-%d", n), "closed"); err != nil {
			return err
		}
	}
	if err := w.writeRecord("DH-S-22", "closed"); err != nil {
		return err
	}
	if _, err := w.git("add", "-A"); err != nil {
		return err
	}
	if _, err := w.git("commit", "-q", "-m", "base"); err != nil {
		return err
	}
	sha, err := w.git("rev-parse", "--short=12", "HEAD")
	if err != nil {
		return err
	}
	golden, err := os.ReadFile(filepath.Join(mod, "closure", "testdata", "dhs39_closure", "closed", "DH-S-39.md"))
	if err != nil {
		return err
	}
	if err := w.write(closure.RecordPath(rcsStory, acceptance.S39Stage), strings.ReplaceAll(rcsNormalize(string(golden)), "0123abcd", sha)); err != nil {
		return err
	}
	if _, err := w.git("add", "-A"); err != nil {
		return err
	}
	if _, err := w.git("commit", "-q", "-m", "record DH-S-39 closed"); err != nil {
		return err
	}
	// The fixture is what the scenario says: the entry check over it admits the run.
	refused, err := closure.CheckStageEntryAt(w.root, acceptance.S48Stage, true, "")
	if err != nil {
		return err
	}
	if len(refused) > 0 {
		return fmt.Errorf("fixture: the scored DH-S-48 entry refuses the scratch evidence: %q", refused)
	}
	return nil
}

// withheld removes the inputs of the withheld services and puts first on PATH a
// claude and a copilot that fail, so the model-route preflight fails without a
// model call.
func (w *rcsWorld) withheld() error {
	bin, err := w.tempDir("dhs48-shell-withheld-")
	if err != nil {
		return err
	}
	for _, name := range []string{"claude", "copilot"} {
		path, body := filepath.Join(bin, name), "#!/bin/sh\necho \"withheld by the DH-S-48 stand-in\" >&2\nexit 1\n"
		if runtime.GOOS == "windows" {
			path, body = path+".bat", "@echo withheld by the DH-S-48 stand-in 1>&2\r\n@exit /b 1\r\n"
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			return err
		}
	}
	env := slices.DeleteFunc(rcsEnv(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(k, "PATH")
	})
	w.env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return nil
}

func (w *rcsWorld) eachStepOpen() error {
	for _, r := range w.runs {
		if r.exit != 1 {
			return fmt.Errorf("step %s exited %d, want 1\nrecord:\n%s\nstderr:\n%s", r.step, r.exit, r.record, r.stderr)
		}
		if !strings.Contains(r.record, acceptance.S48Stage+" stays open") {
			return fmt.Errorf("step %s's record does not keep %s open:\n%s", r.step, acceptance.S48Stage, r.record)
		}
		if !strings.Contains(r.record, "entry: ") || strings.Contains(r.record, "refused") {
			return fmt.Errorf("step %s: the scratch evidence was meant to admit the run:\n%s", r.step, r.record)
		}
	}
	return nil
}

// failsOnFirstWithheld checks each row records "fail (preflight: <s>)" for the
// first service of its preflight that is withheld (or this host's service, when
// this host is not the lane's machine).
func (w *rcsWorld) failsOnFirstWithheld() error {
	host, hostOK := rcsHostService(w.lane)
	for _, r := range w.runs {
		for _, p := range rcsPreflights(r.record) {
			first := ""
			for _, s := range p.services {
				if slices.Contains(rcsWithheld, acceptance.Service(s)) || s == string(host) && !hostOK {
					first = s
					break
				}
			}
			if first == "" {
				return fmt.Errorf("step %s: %s checks %q, none of them withheld", r.step, p.id, p.services)
			}
			if want := "fail (preflight: " + first + "): "; !strings.HasPrefix(p.result, want) {
				return fmt.Errorf("step %s: %s records %q, want %q", r.step, p.id, p.result, want+"...")
			}
		}
	}
	return nil
}

func (w *rcsWorld) checksCandidateAndChrome() error {
	for _, r := range w.runs {
		for _, p := range rcsPreflights(r.record) {
			if !slices.Contains(p.services, string(acceptance.ServiceReleaseCandidate)) {
				return fmt.Errorf("step %s: %s's preflight %q does not bind the release candidate", r.step, p.id, p.services)
			}
			if slices.Contains(rcsBrowserRows, p.id) != slices.Contains(p.services, string(acceptance.ServiceChromium)) {
				return fmt.Errorf("step %s: %s's preflight %q: only a browser row checks chromium", r.step, p.id, p.services)
			}
		}
	}
	return nil
}

func (w *rcsWorld) nothingStarted() error {
	for _, r := range w.runs {
		for _, bad := range []string{"scenarios: " + acceptance.RequireEnv, ": ready", "--- PASS", "| pass |"} {
			if strings.Contains(r.record, bad) {
				return fmt.Errorf("step %s's record has %q with every input withheld:\n%s", r.step, bad, r.record)
			}
		}
		// A row verdict reads ": pass" at a word end; "secrets: passed" is the
		// record's own secret scan, not a row.
		if m := rcsRowPass.FindString(r.record); m != "" {
			return fmt.Errorf("step %s's record has %q with every input withheld:\n%s", r.step, m, r.record)
		}
	}
	return nil
}

// --- the browser checklist ---

// rcsCommittedRecord is the committed evidence/DH-S-48.md.
func rcsCommittedRecord() (string, error) {
	root, err := rcsRepoRoot()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(closure.RecordPath(rcsStory, acceptance.S48Stage))))
	return rcsNormalize(string(b)), err
}

// rcsChecklistRange is the line range [from, to) of the checklist section of doc.
func rcsChecklistRange(lines []string) (int, int, error) {
	from := slices.Index(lines, closure.S48ChecklistHeading)
	if from < 0 {
		return 0, 0, fmt.Errorf("no %q section", closure.S48ChecklistHeading)
	}
	to := len(lines)
	for i := from + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			to = i
			break
		}
	}
	return from, to, nil
}

// rcsCells are the trimmed cells of a table row, nil for a line that is not one.
func rcsCells(l string) []string {
	l = strings.TrimSpace(l)
	if !strings.HasPrefix(l, "|") || !strings.HasSuffix(l, "|") {
		return nil
	}
	cells := strings.Split(l[1:len(l)-1], "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

// editChecklist rewrites each row of the checklist section of w.doc with edit
// (step, scenario, browser, platform -> the new line, "" to drop it, or the line
// unchanged).
func (w *rcsWorld) editChecklist(edit func(cells []string, line string) string) error {
	lines := strings.Split(w.doc, "\n")
	from, to, err := rcsChecklistRange(lines)
	if err != nil {
		return err
	}
	var out []string
	out = append(out, lines[:from]...)
	for _, l := range lines[from:to] {
		c := rcsCells(l)
		if len(c) == 7 && strings.HasPrefix(c[1], "DH-E-") {
			if l = edit(c, l); l == "" {
				continue
			}
		}
		out = append(out, l)
	}
	w.doc = strings.Join(append(out, lines[to:]...), "\n")
	return nil
}

func (w *rcsWorld) committedRecord() error {
	var err error
	w.doc, err = rcsCommittedRecord()
	return err
}

func (w *rcsWorld) walked(result, tester, date string) error {
	if err := w.committedRecord(); err != nil {
		return err
	}
	return w.editChecklist(func(c []string, l string) string {
		if c[2] != acceptance.BrowserFirefox {
			return l
		}
		return fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s |", c[0], c[1], c[2], c[3], result, tester, date)
	})
}

// editRow replaces the result, tester or date of one row, or drops it.
func (w *rcsWorld) editRow(browser, platform, id string, set func(c []string) []string) error {
	found := false
	err := w.editChecklist(func(c []string, l string) string {
		if c[1] != id || c[2] != browser || c[3] != platform {
			return l
		}
		found = true
		if c = set(slices.Clone(c)); c == nil {
			return ""
		}
		return "| " + strings.Join(c, " | ") + " |"
	})
	if err == nil && !found {
		err = fmt.Errorf("the checklist has no %s %s row of %s", browser, platform, id)
	}
	return err
}

func (w *rcsWorld) rowReads(browser, platform, id, result string) error {
	return w.editRow(browser, platform, id, func(c []string) []string { c[4] = result; return c })
}

func (w *rcsWorld) rowReadsWithTester(browser, platform, id, result, tester string) error {
	return w.editRow(browser, platform, id, func(c []string) []string { c[4], c[5] = result, tester; return c })
}

func (w *rcsWorld) rowReadsOnDate(browser, platform, id, result, date string) error {
	return w.editRow(browser, platform, id, func(c []string) []string { c[4], c[6] = result, date; return c })
}

func (w *rcsWorld) rowRemoved(browser, platform, id string) error {
	return w.editRow(browser, platform, id, func([]string) []string { return nil })
}

func (w *rcsWorld) judgeCommitted() error {
	if err := w.committedRecord(); err != nil {
		return err
	}
	return w.judge()
}

func (w *rcsWorld) judge() error {
	rec, err := closure.ParseDocument(closure.RecordPath(rcsStory, acceptance.S48Stage), strings.NewReader(w.doc), closure.S48ChecklistHeading)
	if err != nil {
		return err
	}
	w.rec = rec
	w.problems, w.open = closure.S48Checklist(rec)
	return nil
}

func (w *rcsWorld) noProblem() error {
	if len(w.problems) > 0 {
		return fmt.Errorf("the checklist breaks rules:\n%s", strings.Join(w.problems, "\n"))
	}
	return nil
}

func (w *rcsWorld) noOpen() error {
	if len(w.open) > 0 {
		return fmt.Errorf("open Firefox rows:\n%s", strings.Join(w.open, "\n"))
	}
	return nil
}

// checklistRows are the (scenario, browser, platform) rows of the judged checklist.
func (w *rcsWorld) checklistRows() []closure.Row {
	t := w.rec.Extra[closure.S48ChecklistHeading]
	if t == nil {
		return nil
	}
	return t.Rows
}

// hasEveryRow checks the checklist against the rows written out from the plan: a
// Firefox row per Linux and Windows half and a Safari row for each browser row of
// 48.2..48.5, in that order, and nothing else.
func (w *rcsWorld) hasEveryRow() error {
	var want, got []string
	for _, id := range rcsBrowserRows {
		want = append(want, id+" Firefox linux", id+" Firefox windows", id+" Safari macos")
	}
	for _, r := range w.checklistRows() {
		got = append(got, r.Get("scenario")+" "+r.Get("browser")+" "+strings.ToLower(r.Get("platform")))
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("checklist rows\n%q\nwant\n%q", got, want)
	}
	return nil
}

func (w *rcsWorld) safariExcluded() error {
	n := 0
	for _, r := range w.checklistRows() {
		if r.Get("browser") != acceptance.BrowserSafari {
			continue
		}
		n++
		if r.Get("result") != closure.ResultMacOSReturnStage {
			return fmt.Errorf("%s [Safari] (line %d) reads %q, want %q", r.Get("scenario"), r.Line, r.Get("result"), closure.ResultMacOSReturnStage)
		}
	}
	if n != len(rcsBrowserRows) {
		return fmt.Errorf("%d Safari rows, want %d", n, len(rcsBrowserRows))
	}
	return nil
}

var rcsISODate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func (w *rcsWorld) firefoxPassed() error {
	n := 0
	for _, r := range w.checklistRows() {
		if r.Get("browser") != acceptance.BrowserFirefox {
			continue
		}
		n++
		name := fmt.Sprintf("%s [Firefox %s] (line %d)", r.Get("scenario"), r.Get("platform"), r.Line)
		if !strings.EqualFold(r.Get("result"), "pass") {
			return fmt.Errorf("%s reads %q, not pass", name, r.Get("result"))
		}
		if t := r.Get("tester"); t == "" || t == "-" {
			return fmt.Errorf("%s names no tester", name)
		}
		if d := r.Get("date"); !rcsISODate.MatchString(d) {
			return fmt.Errorf("%s: date %q is not YYYY-MM-DD", name, d)
		}
	}
	if n != 2*len(rcsBrowserRows) {
		return fmt.Errorf("%d Firefox rows, want %d", n, 2*len(rcsBrowserRows))
	}
	w.evidence = fmt.Sprintf("%d Firefox rows pass with tester and date, Firefox %s", n, os.Getenv(acceptance.FirefoxEnv))
	return nil
}

// unpassedOpen checks every Firefox row that does not read pass is open, and no
// other row is.
func (w *rcsWorld) unpassedOpen() error {
	var want []string
	for _, r := range w.checklistRows() {
		if r.Get("browser") != acceptance.BrowserFirefox || strings.EqualFold(r.Get("result"), "pass") {
			continue
		}
		res := r.Get("result")
		if res == "" {
			res = "not run"
		}
		want = append(want, fmt.Sprintf("%s [Firefox %s]: %s", r.Get("scenario"), strings.ToLower(r.Get("platform")), res))
	}
	if !slices.Equal(w.open, want) {
		return fmt.Errorf("open rows\n%q\nwant\n%q", w.open, want)
	}
	fmt.Printf("    [the committed checklist has %d of %d Firefox rows open]\n", len(w.open), 2*len(rcsBrowserRows))
	return nil
}

func (w *rcsWorld) reports(kind, id, why string) error {
	list, other := w.problems, w.open
	if kind == "an open row" {
		list, other = w.open, w.problems
	}
	if !slices.ContainsFunc(list, func(s string) bool { return strings.Contains(s, id) && strings.Contains(s, why) }) {
		return fmt.Errorf("no %s names %s and %q\nproblems:\n%s\nopen:\n%s", kind, id, why, strings.Join(w.problems, "\n"), strings.Join(w.open, "\n"))
	}
	// The edited row is the only finding: a broken Firefox row that does not
	// read pass is also open, but no other row may surface, and an open row
	// alone is not a problem.
	strays := slices.ContainsFunc(other, func(s string) bool { return !strings.Contains(s, id) })
	if len(list) != 1 || strays || (kind == "an open row" && len(other) != 0) {
		return fmt.Errorf("want that %s alone for %s\nproblems:\n%s\nopen:\n%s", kind, id, strings.Join(w.problems, "\n"), strings.Join(w.open, "\n"))
	}
	return nil
}

// firefoxPreflight runs the DH-S-48 firefox preflight on this host: DSH_FIREFOX
// set and its --version printing the Mozilla Firefox banner.
func (w *rcsWorld) firefoxPreflight() error {
	lane, err := rcsLane()
	if err != nil {
		return err
	}
	w.lane = lane
	p := acceptance.S48Probe{S39Probe: acceptance.HostS39Probe(nil)}
	if err := p.Check(context.Background(), acceptance.ServiceFirefox); err != nil {
		return fmt.Errorf("firefox preflight: %w", err)
	}
	return nil
}

func InitializeScenario_ui_and_release_candidate_acceptance_release_candidate_shell_and_page_policy_scenarios(ctx *godog.ScenarioContext) {
	w := &rcsWorld{}
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		for _, d := range w.tmp {
			os.RemoveAll(d)
		}
		if err == nil && w.evidence != "" {
			line := fmt.Sprintf("evidence: %s passed on the %s lane: %s", sc.Name, w.lane, w.evidence)
			rcsLabPassed[sc.Name] = line
			fmt.Println(line)
		}
		return c, err
	})

	ctx.Step(`^this host's lane has the installed release candidate, the pinned Chrome and the clean VM of its rows$`, w.labInputs)
	ctx.Step(`^"harness-gate acceptance --stage DH-S-48" runs each step from 48\.1 to 48\.5 on this host's lane$`, w.runSteps)
	ctx.Step(`^each step selects exactly the shell rows of this host's lane$`, w.selectsShellRows)
	ctx.Step(`^every row of 48\.1 to 48\.5 on this host's lane records "pass" and each step exits 0$`, w.everyRowPasses)
	ctx.Step(`^each step's record names the installed candidate's SHA-256 and the pinned Chrome$`, w.namesCandidateAndChrome)
	ctx.Step(`^"DH-E-ELECTRONBUILDER-1" is refused on this host's lane as "not run \(macos-return-stage\)"$`, w.macOnlyRefused)

	ctx.Step(`^a scratch evidence set that admits a scored DH-S-48 run$`, w.scratchAdmitted)
	ctx.Step(`^the candidate, the pinned Chrome, Firefox, the clean VM and the model route are withheld$`, w.withheld)
	ctx.Step(`^each step exits 1 and its record says "DH-S-48 stays open"$`, w.eachStepOpen)
	ctx.Step(`^every row records "fail \(preflight: <service>\)" for the first withheld service it checks$`, w.failsOnFirstWithheld)
	ctx.Step(`^every row's preflight checks "release-candidate" and only the browser rows' check "chromium"$`, w.checksCandidateAndChrome)
	ctx.Step(`^no scenario test was started and no row records "pass"$`, w.nothingStarted)

	ctx.Step(`^the operator's Firefox in DSH_FIREFOX passes the DH-S-48 firefox preflight$`, w.firefoxPreflight)
	ctx.Step(`^the committed DH-S-48 record$`, w.committedRecord)
	ctx.Step(`^the browser checklist of the committed DH-S-48 record is judged$`, w.judgeCommitted)
	ctx.Step(`^the browser checklist of that record is judged$`, w.judge)
	ctx.Step(`^the checklist breaks no rule$`, w.noProblem)
	ctx.Step(`^no Firefox row is open$`, w.noOpen)
	ctx.Step(`^it has a Firefox row per Linux and Windows half and a Safari row for each browser scenario of 48\.2 to 48\.5$`, w.hasEveryRow)
	ctx.Step(`^every Safari row reads "not run \(macos-return-stage\)"$`, w.safariExcluded)
	ctx.Step(`^every Firefox row on Linux and Windows records "pass" with its tester and an ISO date$`, w.firefoxPassed)
	ctx.Step(`^every Firefox row that does not read "pass" is reported open$`, w.unpassedOpen)
	ctx.Step(`^the committed DH-S-48 record with every Firefox row recorded "([^"]*)" by "([^"]*)" on "([^"]*)"$`, w.walked)
	ctx.Step(`^its "([^"]*)" "([^"]*)" row of "([^"]*)" reads "([^"]*)"$`, w.rowReads)
	ctx.Step(`^its "([^"]*)" "([^"]*)" row of "([^"]*)" reads "([^"]*)" with tester "([^"]*)"$`, w.rowReadsWithTester)
	ctx.Step(`^its "([^"]*)" "([^"]*)" row of "([^"]*)" reads "([^"]*)" on date "([^"]*)"$`, w.rowReadsOnDate)
	ctx.Step(`^its "([^"]*)" "([^"]*)" row of "([^"]*)" is removed$`, w.rowRemoved)
	ctx.Step(`^it reports (a problem|an open row) naming "([^"]*)" and "(.*)"$`, w.reports)
}

func TestE2E_ui_and_release_candidate_acceptance_release_candidate_shell_and_page_policy_scenarios(t *testing.T) {
	t.Cleanup(func() {
		if rcsGateDir != "" {
			os.RemoveAll(rcsGateDir)
		}
	})
	// Off their venue the lab scenarios are not selected, so they are never
	// reported as passed; the stand-ins do not close them. A venue run
	// (DSH_E2E_S102_VENUE) requires its scenarios: a missing input fails, and so
	// does a scenario that did not run and pass.
	venues, err := rcsVenues()
	if err != nil {
		t.Fatal(err)
	}
	var deselect, required []string
	for _, lab := range []struct {
		venue, tag, scenario string
		missing              []string
	}{
		{"chromium", rcsChromiumTag, "Shell scenarios pass in Chromium", rcsChromiumVenueMissing()},
		{"firefox", rcsFirefoxTag, "Firefox checklist", rcsFirefoxVenueMissing()},
	} {
		if venues[lab.venue] {
			if len(lab.missing) > 0 {
				t.Fatalf("%s=%s requires %q, but this machine lacks %s", rcsVenueEnv, os.Getenv(rcsVenueEnv), lab.scenario, strings.Join(lab.missing, ", "))
			}
			required = append(required, lab.scenario)
			continue
		}
		if len(lab.missing) == 0 {
			continue
		}
		deselect = append(deselect, "~"+lab.tag)
		msg := lab.scenario + " skipped: " + lab.tag + " runs only on its provided machines; missing " + strings.Join(lab.missing, ", ")
		t.Log(msg)
		fmt.Println(msg)
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_ui_and_release_candidate_acceptance_release_candidate_shell_and_page_policy_scenarios,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"ui_and_release_candidate_acceptance_release_candidate_shell_and_page_policy_scenarios.feature"},
			TestingT: t,
			Tags:     strings.Join(deselect, " && "),
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the release candidate shell and page policy scenarios failed")
	}
	for _, s := range required {
		if _, ok := rcsLabPassed[s]; !ok {
			t.Fatalf("%s=%s: %q did not run and pass, so it printed no evidence line", rcsVenueEnv, os.Getenv(rcsVenueEnv), s)
		}
	}
}
