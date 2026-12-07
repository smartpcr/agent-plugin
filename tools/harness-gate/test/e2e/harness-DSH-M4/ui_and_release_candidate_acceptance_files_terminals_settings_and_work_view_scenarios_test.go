//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// The harness:DSH-M4 Stage 10.4 suite (DH-S-48 rows of impl.md 48.11 to 48.15).
//
//   - "Side panel and settings pass" and "Work views pass" (service:chromium,
//     service:windows-host, service:linux-wsl) run inline on every gate host. The
//     stand-in candidate of this commit is installed by the real rc-preflight
//     and checked against its manifest and dsh_checksums.txt; then each row's
//     Chromium lane twins (ftwTwins) run on the Windows and Linux backends
//     tjBackends names (this host's and the WSL distribution, or the ssh Windows
//     host from Linux), every row records pass or fail on each backend, and a
//     missing backend or browser fails the scenario.
//   - the "Local stand-in" scenarios (in-process proof) run "harness-gate
//     acceptance --stage DH-S-48 --step 48.n", the runner of the rows' authored
//     scenarios, over the sibling's admitted scratch evidence set (rcpWorld) and
//     that stand-in candidate. They withhold the signed-in claude route (claude is
//     kept off PATH) and LibreOffice (DSH_SOFFICE names no program), so each row's
//     preflight result is fixed by construction; the scratch set authors no
//     scenario test, so no row can record pass and the record exits 1.

const (
	// ftwWinTag marks a stand-in that runs lane win's preflight, which only the
	// Windows host passes.
	ftwWinTag   = "@host-windows"
	ftwStage    = "DH-S-48"
	ftwOtherTag = "v0.0.0-e2e.49"
)

var (
	ftwInstallOnce sync.Once
	ftwInstallDir  string
	ftwInstallErr  error
)

// ftwInstall installs the stand-in candidate with the real rc-preflight once. It
// exits 1 for the withheld browser, Firefox and clean VM inputs, but installs the
// candidate and writes its manifest beside it first.
func ftwInstall(lane string) (string, error) {
	ftwInstallOnce.Do(func() {
		assets, err := rcpEphemeralRelease()
		if err != nil {
			ftwInstallErr = err
			return
		}
		if ftwInstallDir, err = os.MkdirTemp("", "dsh-s48-rc-"); err != nil {
			ftwInstallErr = err
			return
		}
		out, stderr, _, err := rcpRunGate(rcpEnv(), "rc-preflight", "--lane", lane, "--version", rcpVersion,
			"--archive", filepath.Join(assets, publish.CandidateArchive(rcpVersion, rcpPlatform())),
			"--checksums", filepath.Join(assets, publish.ReleaseChecksumFile), "--dir", ftwInstallDir)
		if err == nil && !strings.Contains(out, "installed=") {
			err = fmt.Errorf("rc-preflight installed no candidate:\n%s\n%s", out, stderr)
		}
		ftwInstallErr = err
	})
	return ftwInstallDir, ftwInstallErr
}

type ftwWorld struct {
	rcp     *rcpWorld
	lane    string
	bin     string // the installed candidate
	rec     acceptance.CandidateRecord
	listed  string // the archive's digest in dsh_checksums.txt
	browser string
	env     []string
	// envBin and envTag are DSH_BIN and DSH_RELEASE_TAG of the next run.
	envBin, envTag string

	step, evidence, out, stderr string
	exit                        int

	// The acceptance: the backends, each twin's verdict per backend ("" passed),
	// each backend's rows and unit outputs, and the records written.
	backends []string
	verdicts map[string]map[string]string
	rowsOn   map[string][]string
	units    map[string][]string
	records  map[string]string
	unitN    int
}

func (w *ftwWorld) tempDir(prefix string) (string, error) {
	d, err := os.MkdirTemp("", prefix)
	if err == nil {
		w.rcp.tmp = append(w.rcp.tmp, d)
	}
	return d, err
}

// ftwRows are the DH-S-48 rows of step on lane, in table order.
func ftwRows(lane, step string) ([]acceptance.AcceptanceRow, error) {
	rows, err := acceptance.SelectS48(lane, nil)
	return slices.DeleteFunc(rows, func(r acceptance.AcceptanceRow) bool { return r.Step != step }), err
}

func ftwIDs(rows []acceptance.AcceptanceRow) []string {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids
}

func ftwSplit(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// ftwRowLine is the preflight record line of id in out.
func ftwRowLine(out, id string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "preflight: "+id+" (") {
			return strings.TrimRight(l, "\r")
		}
	}
	return ""
}

// ftwRecord checks that the evidence record is the head of stdout, ends with exit
// want, and carries the SHA-256 of everything before its checksum line.
func ftwRecord(path, stdout string, want int) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the evidence record: %w", err)
	}
	rec := string(data)
	i := strings.LastIndex(rec, "\nsha256: ")
	if i < 0 {
		return fmt.Errorf("%s has no sha256 line:\n%s", path, rec)
	}
	body, sumLine := rec[:i+1], rec[i+len("\nsha256: "):]
	if got := "sha256: " + strings.TrimSpace(sumLine); got != "sha256: "+rcpSum([]byte(body)) {
		return fmt.Errorf("%s: %s is not the SHA-256 of the record before it", path, got)
	}
	if !strings.HasSuffix(body, fmt.Sprintf("\nexit: %d\n", want)) {
		return fmt.Errorf("%s does not end with exit: %d:\n%s", path, want, body)
	}
	if !strings.HasPrefix(stdout, rec) {
		return fmt.Errorf("stdout does not tee the record %s", path)
	}
	return nil
}

// --- the stand-in host ---

// evidenceSet is the sibling's scratch evidence set with every entry stage built
// (DH-S-48 admitted for a scored run) and a go.mod at the floor of src/harness, so
// harness-gate acceptance resolves its toolchain there.
func (w *ftwWorld) evidenceSet(version string) error {
	if version != rcpVersion {
		return fmt.Errorf("the stand-in candidate is %s, not %s", rcpVersion, version)
	}
	var err error
	if w.lane, err = rcpLane(); err != nil {
		return err
	}
	if err := w.rcp.evidenceSetWithout45(); err != nil {
		return err
	}
	if err := w.rcp.admittedOnce45Built(); err != nil {
		return err
	}
	root, err := rcpRepoRoot()
	if err != nil {
		return err
	}
	mod, err := os.ReadFile(filepath.Join(root, "src", "harness", "go.mod"))
	if err != nil {
		return err
	}
	floor := regexp.MustCompile(`(?m)^go (\S+)\s*$`).FindSubmatch(mod)
	if floor == nil {
		return errors.New("src/harness/go.mod names no go floor")
	}
	if err := w.rcp.writeScratch("go.mod", "module example.invalid/dhs48scratch\n\ngo "+string(floor[1])+"\n"); err != nil {
		return err
	}
	if _, err := w.rcp.git("add", "-A"); err != nil {
		return err
	}
	if _, err := w.rcp.git("commit", "-q", "-m", "module"); err != nil {
		return err
	}
	return w.installed()
}

// installed reads the candidate rc-preflight installed: its manifest names this
// binary's SHA-256 and the archive digest dsh_checksums.txt lists.
func (w *ftwWorld) installed() error {
	dir, err := ftwInstall(w.lane)
	if err != nil {
		return err
	}
	var manifest string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == acceptance.CandidateManifest {
			manifest = p
		}
		return nil
	})
	if manifest == "" {
		return fmt.Errorf("rc-preflight wrote no %s under %s", acceptance.CandidateManifest, dir)
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	if w.rec, err = acceptance.ParseCandidateRecord(data); err != nil {
		return err
	}
	w.bin = filepath.Join(filepath.Dir(manifest), publish.CandidateBinary(rcpPlatform()))
	sum, err := acceptance.FileSHA256(w.bin)
	if err != nil {
		return err
	}
	if sum != w.rec.ExeSHA256 || w.rec.Version != rcpVersion {
		return fmt.Errorf("%s records %+v; the installed %s has sha256=%s", manifest, w.rec, w.bin, sum)
	}
	sums, err := os.ReadFile(filepath.Join(rcpReleaseDir, "assets", publish.ReleaseChecksumFile))
	if err != nil {
		return err
	}
	for _, l := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[1] == w.rec.Archive {
			w.listed = f[0]
		}
	}
	if w.listed == "" || w.listed != w.rec.ArchiveSHA256 {
		return fmt.Errorf("dsh_checksums.txt lists %q for %s; the manifest records %s", w.listed, w.rec.Archive, w.rec.ArchiveSHA256)
	}
	w.envBin, w.envTag = w.bin, publish.Tag(rcpVersion)
	return nil
}

// standInHost is the run environment: the pinned Chrome of DSH_BROWSER (else the
// Windows Chrome install), a PATH of go, git and the system directories only, so
// no claude is found, and a DSH_SOFFICE that names no program.
func (w *ftwWorld) standInHost() error {
	w.browser = strings.TrimSpace(os.Getenv(acceptance.BrowserEnv))
	if w.browser == "" && runtime.GOOS == "windows" {
		w.browser = filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe")
	}
	if _, err := os.Stat(w.browser); err != nil {
		return fmt.Errorf("no pinned Chrome: set %s to a Chrome for Testing of at least the E5 floor (%q: %v)", acceptance.BrowserEnv, w.browser, err)
	}
	var dirs []string
	for _, tool := range []string{"go", "git"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			return err
		}
		dirs = append(dirs, filepath.Dir(p))
	}
	if runtime.GOOS == "windows" {
		dirs = append(dirs, filepath.Join(os.Getenv("SystemRoot"), "System32"), os.Getenv("SystemRoot"))
	} else {
		dirs = append(dirs, "/usr/bin", "/bin")
	}
	for _, d := range dirs {
		for _, n := range []string{"claude", "claude.exe", "claude.cmd", "claude.bat"} {
			if _, err := os.Stat(filepath.Join(d, n)); err == nil {
				return fmt.Errorf("%s is in %s, so the stand-in cannot withhold the signed-in claude-code route", n, d)
			}
		}
	}
	nowhere, err := w.tempDir("dsh-s48-no-soffice-")
	if err != nil {
		return err
	}
	strip := []string{"PATH", acceptance.BinEnv, acceptance.ReleaseTagEnv, acceptance.ReferenceRunnerEnv, acceptance.SofficeEnv}
	w.env = slices.DeleteFunc(rcpEnv(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(strip, func(s string) bool { return strings.EqualFold(k, s) })
	})
	w.env = append(w.env, "PATH="+strings.Join(dirs, string(os.PathListSeparator)), acceptance.BrowserEnv+"="+w.browser,
		acceptance.SofficeEnv+"="+filepath.Join(nowhere, rcpExe("soffice")))
	return nil
}

// candidateNamed points DSH_BIN and DSH_RELEASE_TAG at the variant the outline names.
func (w *ftwWorld) candidateNamed(which string) error {
	switch which {
	case "a build of the tree with no install manifest":
		w.envBin = filepath.Join(rcpReleaseDir, "build", publish.CandidateBinary(rcpPlatform()))
		if _, err := os.Stat(filepath.Join(filepath.Dir(w.envBin), acceptance.CandidateManifest)); err == nil {
			return fmt.Errorf("the tree build %s has a manifest beside it", w.envBin)
		}
	case "the installed candidate with one byte added":
		dir, err := w.tempDir("dsh-s48-changed-")
		if err != nil {
			return err
		}
		exe, err := os.ReadFile(w.bin)
		if err != nil {
			return err
		}
		manifest, err := os.ReadFile(filepath.Join(filepath.Dir(w.bin), acceptance.CandidateManifest))
		if err != nil {
			return err
		}
		w.envBin = filepath.Join(dir, filepath.Base(w.bin))
		if err := errors.Join(os.WriteFile(w.envBin, append(exe, 0), 0o755), os.WriteFile(filepath.Join(dir, acceptance.CandidateManifest), manifest, 0o644)); err != nil {
			return err
		}
	case "the installed candidate under another tag":
		w.envTag = ftwOtherTag
	case "no DSH_BIN":
		w.envBin = ""
	default:
		return fmt.Errorf("no candidate variant %q", which)
	}
	return nil
}

func (w *ftwWorld) runStep(lane, step string, extra ...string) error {
	dir, err := w.tempDir("dsh-s48-record-")
	if err != nil {
		return err
	}
	w.step, w.evidence = step, filepath.Join(dir, ftwStage+".txt")
	env := slices.Clone(w.env)
	if w.envBin != "" {
		env = append(env, acceptance.BinEnv+"="+w.envBin)
	}
	env = append(append(env, acceptance.ReleaseTagEnv+"="+w.envTag), extra...)
	w.out, w.stderr, w.exit, err = rcpRunGate(env, "acceptance", "--root", w.rcp.scratch, "--story", rcpStory, "--stage", ftwStage,
		"--step", step, "--lane", lane, "--evidence", w.evidence)
	w.out = strings.ReplaceAll(w.out, "\r\n", "\n")
	return err
}

func (w *ftwWorld) runOnHostLane(step string) error { return w.runStep(w.lane, step) }

// rowsResult checks the record line of every row of the step: exactly ready and
// failed are its rows, each ready row is ready, and each failed row failed at service.
func (w *ftwWorld) rowsResult(ready, failed, service string) error {
	rows, err := ftwRows(w.lane, w.step)
	if err != nil {
		return err
	}
	want := slices.Concat(ftwSplit(ready), ftwSplit(failed))
	if got := ftwIDs(rows); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		return fmt.Errorf("step %s on lane %s has rows %q, the scenario names %q", w.step, w.lane, got, want)
	}
	for _, id := range ftwSplit(ready) {
		if l := ftwRowLine(w.out, id); !strings.Contains(l, ": ready; account class: ") {
			return fmt.Errorf("%s is not ready: %q\nstdout:\n%s\nstderr:\n%s", id, l, w.out, w.stderr)
		}
	}
	for _, id := range ftwSplit(failed) {
		if err := w.failedAt(id, service, ""); err != nil {
			return err
		}
	}
	return w.requiredWere(ftwSplit(ready))
}

func (w *ftwWorld) failedAt(id, service, reason string) error {
	l := ftwRowLine(w.out, id)
	if !strings.Contains(l, ": fail (preflight: "+service+"): ") || !strings.Contains(l, reason) {
		return fmt.Errorf("%s did not fail its preflight at %s naming %q: %q\nstdout:\n%s\nstderr:\n%s", id, service, reason, l, w.out, w.stderr)
	}
	return nil
}

// requiredWere checks the rows the scenarios gate was handed: the ready ones, and
// that each failed row is recorded failed there.
func (w *ftwWorld) requiredWere(ready []string) error {
	m := regexp.MustCompile(`(?m)^scenarios: ` + acceptance.RequireEnv + `=(.*)$`).FindStringSubmatch(w.out)
	if m == nil {
		return fmt.Errorf("no scenarios gate ran:\n%s", w.out)
	}
	if got := ftwSplit(m[1]); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(ready))) {
		return fmt.Errorf("the scenarios gate was handed %q, want the ready rows %q", got, ready)
	}
	for _, l := range strings.Split(w.out, "\n") {
		if id, ok := strings.CutPrefix(l, "preflight: "); ok && strings.HasPrefix(id, "DH-E-") && strings.Contains(l, ": fail (preflight: ") {
			id, _, _ = strings.Cut(id, " ")
			svc := regexp.MustCompile(`fail \(preflight: ([^)]+)\)`).FindStringSubmatch(l)[1]
			if want := "row: " + id + ": fail (preflight: " + svc + ")"; !strings.Contains(w.out, want+"\n") {
				return fmt.Errorf("the scenarios gate does not record %q", want)
			}
		}
	}
	return nil
}

func (w *ftwWorld) recordNamesCandidate() error {
	rc := fmt.Sprintf("preflight: %s: %s=%s sha256=%s archive=%s archive-sha256=%s: dsh %s (", acceptance.ServiceReleaseCandidate,
		acceptance.BinEnv, w.bin, w.rec.ExeSHA256, w.rec.Archive, w.listed, rcpVersion)
	chrome := fmt.Sprintf("preflight: %s: %s (version ", acceptance.ServiceChromium, w.browser)
	for _, want := range []string{rc, chrome} {
		if !strings.Contains(w.out, "\n"+want) {
			return fmt.Errorf("the record does not name %q:\n%s", want, w.out)
		}
	}
	return nil
}

func (w *ftwWorld) noPass() error {
	if w.exit != 1 {
		return fmt.Errorf("harness-gate acceptance exited %d, want 1\nstdout:\n%s\nstderr:\n%s", w.exit, w.out, w.stderr)
	}
	if !strings.Contains(w.out, "harness-gate: FAILED at gate scenarios\n") || strings.Contains(w.out, "harness-gate: PASSED all") || strings.Contains(w.out, "--- PASS: ") {
		return fmt.Errorf("the scenarios gate did not fail, or a row recorded pass:\n%s", w.out)
	}
	return ftwRecord(w.evidence, w.out, 1)
}

func (w *ftwWorld) everyRowFailsRC(step, reason string) error {
	rows, err := ftwRows(w.lane, step)
	if err != nil {
		return err
	}
	for _, id := range ftwIDs(rows) {
		if err := w.failedAt(id, string(acceptance.ServiceReleaseCandidate), reason); err != nil {
			return err
		}
	}
	return nil
}

func (w *ftwWorld) noScenarioStarted() error {
	if w.exit != 1 {
		return fmt.Errorf("harness-gate acceptance exited %d, want 1\nstdout:\n%s\nstderr:\n%s", w.exit, w.out, w.stderr)
	}
	want := "no row passed its preflight; no scenario is started and " + ftwStage + " stays open"
	if !strings.Contains(w.out, want) || !strings.Contains(w.out, "harness-gate: FAILED at gate preflight\n") || strings.Contains(w.out, "scenarios: "+acceptance.RequireEnv) {
		return fmt.Errorf("a scenario could start, or the refusal %q is missing:\n%s", want, w.out)
	}
	return ftwRecord(w.evidence, w.out, 1)
}

func (w *ftwWorld) without48_15Runner() error {
	if err := w.failedAt("DH-E-WEBAPP-6", string(acceptance.ServiceRouteClaude), ""); err != nil {
		return err
	}
	if err := w.failedAt("DH-E-UICONV-7", string(acceptance.ServiceReferenceRunner), acceptance.ReferenceRunnerEnv+" is not a one-line label"); err != nil {
		return err
	}
	return w.noScenarioStarted()
}

func (w *ftwWorld) withRunner(lane, step, label string) error {
	w.env = append(w.env, acceptance.ReferenceRunnerEnv+"="+label)
	return w.runStep(lane, step)
}

func (w *ftwWorld) runnerRecorded() error {
	if l := ftwRowLine(w.out, "DH-E-UICONV-7"); !strings.Contains(l, ": ready; ") {
		return fmt.Errorf("DH-E-UICONV-7 is not ready: %q\n%s", l, w.out)
	}
	if err := w.failedAt("DH-E-WEBAPP-6", string(acceptance.ServiceRouteClaude), ""); err != nil {
		return err
	}
	m := regexp.MustCompile(`(?m)^preflight: reference-runner: e2e stand-in runner: cpu "([^"]+)", governor "([^"]+)"$`).FindStringSubmatch(w.out)
	if m == nil || (runtime.GOOS == "windows" && !strings.HasPrefix(m[2], "power scheme ")) {
		return fmt.Errorf("the record does not name the reference runner's label, CPU model and governor:\n%s", w.out)
	}
	return w.requiredWere([]string{"DH-E-UICONV-7"})
}

func (w *ftwWorld) runArgs(args string) error {
	dir, err := w.tempDir("dsh-s48-refused-")
	if err != nil {
		return err
	}
	w.evidence = filepath.Join(dir, "never", ftwStage+".txt")
	argv := slices.Concat([]string{"acceptance", "--root", w.rcp.scratch, "--story", rcpStory, "--stage", ftwStage}, strings.Fields(args), []string{"--evidence", w.evidence})
	w.out, w.stderr, w.exit, err = rcpRunGate(slices.Concat(w.env, []string{acceptance.BinEnv + "=" + w.bin, acceptance.ReleaseTagEnv + "=" + w.envTag}), argv...)
	return err
}

func (w *ftwWorld) refused(want string) error {
	if w.exit != 2 || !strings.Contains(w.stderr, "harness-gate acceptance: "+want) {
		return fmt.Errorf("exit %d, want 2 naming %q\nstdout:\n%s\nstderr:\n%s", w.exit, want, w.out, w.stderr)
	}
	if _, err := os.Stat(filepath.Dir(w.evidence)); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("a refused request made %s (%v)", filepath.Dir(w.evidence), err)
	}
	return nil
}

// --- the acceptance: the rows' Chromium lane twins on Windows and Linux ---

const ftwWebPkg = "./internal/testkit/web/"

// ftwTwins are, for each DH-S-48 row, the Chromium lane tests of src/harness
// internal/testkit/web that drive the surface the row's authored scenario
// drives: the side panel, files and uploads, hostile output (48.11); the
// terminal's fit, reattach, second viewer and cleanup, and a running job's
// roster region and in-place refetch (48.12); grants, live settings, providers
// and first run (48.13); the trajectory's live stream through a cut, a
// preset-like mode chosen before the first turn, the shared task board, stored
// and reloaded deliverables (48.14); and the long-session speed budgets
// (48.15). Each is a real host of this commit (the testhook dsh, whose model
// route is scripted) in a real headless Chrome, tripwired on console errors and
// CSP reports; the rows' own //dsh:scenario tests are run by "harness-gate
// acceptance" (the stand-ins below), not here.
var ftwTwins = map[string][]string{
	"DH-E-UISIDE-2": {"TestLaneSidePanesSplit", "TestLaneSessionPanelDocksAndCloses", "TestLaneDropAndPasteUpload"},
	"DH-E-UISIDE-5": {"TestLaneHostileOutputIsInert"},
	"DH-E-API-4":    {"TestLaneSidePanesSplit", "TestLaneNetworkCut"},
	"DH-E-UISIDE-3": {"TestLaneTerminalSurvivesReload"},
	"DH-E-API-3":    {"TestLaneTerminalSurvivesReload"},
	"DH-E-EXEC-9":   {"TestLaneTerminalSurvivesReload"},
	"DH-E-API-5":    {"TestLaneStopsAJobAndAWorkflow", "TestLaneResetKeepsComposerAndApprovals"},
	"DH-E-UISET-6":  {"TestLaneSendApproveOnceAndReload", "TestLaneSettingsLiveEditTwoTabs"},
	"DH-E-HOST-6":   {"TestLaneSettingsProvidersFromAFreshHome", "TestLaneFirstRunWithoutCSPViolations"},
	"DH-E-UIWORK-1": {"TestLaneLiveStreamAndPlanReview", "TestLaneNetworkCut", "TestLaneStopsAJobAndAWorkflow"},
	"DH-E-UIWORK-3": {"TestLaneBoardKeepsTheDraft"},
	"DH-E-UIWORK-4": {"TestLaneDropAndPasteUpload", "TestLaneSendApproveOnceAndReload"},
	"DH-E-UIWORK-5": {"TestLaneLiveStreamAndPlanReview"},
	"DH-E-FS-6":     {"TestLaneDropAndPasteUpload", "TestLaneSendApproveOnceAndReload"},
	"DH-E-WEBAPP-6": {"TestLaneSpeedBudgets", "TestLaneBenchProbeWaitsForAFrame"},
	"DH-E-UICONV-7": {"TestLaneSpeedBudgets", "TestLaneBenchProbeWaitsForAFrame"},
}

// ftwSessionTwins make the session of "Work views pass": the model starts a
// real background job that the person stops from the session panel and runs a
// real foreground workflow stopped from its node (tools.testkit-job,
// workflow.engine, workflow.tools), and the subagent manager's shared task
// board redraws under the owner's draft (subagent.manager, team.board).
var ftwSessionTwins = []string{"TestLaneStopsAJobAndAWorkflow", "TestLaneBoardKeepsTheDraft"}

// ftwRowLane is the DH-S-48 lane whose rows a backend runs.
func ftwRowLane(backend string) string {
	if strings.HasPrefix(backend, "win") {
		return "win"
	}
	return "wsl"
}

// candidate installs and checks the stand-in candidate and readies every
// backend: the WSL distribution's Go and pinned Chrome for Testing, and this
// Windows host's Chrome.
func (w *ftwWorld) candidate() error {
	var err error
	if w.lane, err = rcpLane(); err != nil {
		return err
	}
	if err := w.installed(); err != nil {
		return err
	}
	if w.backends, err = tjBackends(); err != nil {
		return err
	}
	if slices.Contains(w.backends, "wsl") {
		if tjWSLGoBin == "" {
			if tjWSLGoBin, err = tjWSLGo(); err != nil {
				return err
			}
		}
		if tjWSLChromeDir == "" {
			if tjWSLChromeDir, err = tjWSLChrome(); err != nil {
				return err
			}
		}
		w.browser = tjWSLChromeDir + "/chrome-linux64/chrome (Chrome for Testing " + tjChromeVersion + ")"
	}
	if runtime.GOOS == "windows" {
		chrome := strings.TrimSpace(os.Getenv(acceptance.BrowserEnv))
		if chrome == "" {
			chrome = filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe")
		}
		if _, err := os.Stat(chrome); err != nil {
			return fmt.Errorf("the Windows backend has no Chrome: set %s (%q: %v)", acceptance.BrowserEnv, chrome, err)
		}
		w.browser = chrome + "; " + w.browser
	}
	w.verdicts, w.rowsOn, w.units, w.records = map[string]map[string]string{}, map[string][]string{}, map[string][]string{}, map[string]string{}
	for _, b := range w.backends {
		w.verdicts[b] = map[string]string{}
	}
	return nil
}

// twins runs each backend's tests as one go test unit (the backends at once)
// and keeps every test's verdict: passed only on its "--- PASS" line.
func (w *ftwWorld) twins(tests map[string][]string) error {
	dir, err := w.tempDir("dsh-s48-twins-")
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for b, names := range tests {
		if len(names) == 0 {
			continue
		}
		var want []string
		for _, n := range names {
			want = append(want, "--- PASS: "+n+" (")
		}
		u := tjUnit{pkg: ftwWebPkg, tags: "scenario", browser: true, run: "^(" + strings.Join(names, "|") + ")$", want: strings.Join(want, "\n")}
		w.unitN++
		n := w.unitN
		wg.Go(func() {
			psLogf("DH-S-48 %s: go test -tags scenario -run %s %s", b, u.run, u.pkg)
			r := tjRunUnit(b, dir, u, n)
			mu.Lock()
			defer mu.Unlock()
			for _, t := range names {
				w.verdicts[b][t] = ""
				if !strings.Contains(r.out, "--- PASS: "+t+" (") {
					w.verdicts[b][t] = "no --- PASS line (" + r.why + ")"
				}
			}
			w.units[b] = append(w.units[b], fmt.Sprintf("--- unit %s -tags scenario -run %s: pass=%t %s ---\n%s", u.pkg, u.run, r.pass, r.why, strings.TrimSpace(r.out)))
		})
	}
	wg.Wait()
	return nil
}

// session drives the work session on every backend and requires each of its
// twins to pass.
func (w *ftwWorld) session() error {
	tests := map[string][]string{}
	for _, b := range w.backends {
		tests[b] = ftwSessionTwins
	}
	if err := w.twins(tests); err != nil {
		return err
	}
	for _, b := range w.backends {
		for _, t := range ftwSessionTwins {
			if why := w.verdicts[b][t]; why != "" {
				return fmt.Errorf("the work session on %s: %s: %s\n%s", b, t, why, strings.Join(w.units[b], "\n"))
			}
		}
	}
	return nil
}

// runSteps runs, step by step, every twin of the step's rows on each backend
// whose lane has rows of it (48.15 then runs on Windows alone), each twin once
// per backend, and writes each backend's record.
func (w *ftwWorld) runSteps(steps string) error {
	for _, step := range ftwSplit(steps) {
		tests := map[string][]string{}
		for _, b := range w.backends {
			rows, err := ftwRows(ftwRowLane(b), step)
			if err != nil {
				return err
			}
			for _, r := range rows {
				if len(ftwTwins[r.ID]) == 0 {
					return fmt.Errorf("%s has no Chromium lane twin", r.ID)
				}
				w.rowsOn[b] = append(w.rowsOn[b], r.ID)
				for _, t := range ftwTwins[r.ID] {
					if _, ran := w.verdicts[b][t]; !ran && !slices.Contains(tests[b], t) {
						tests[b] = append(tests[b], t)
					}
				}
			}
		}
		if err := w.twins(tests); err != nil {
			return err
		}
	}
	return w.writeRecords(steps)
}

// writeRecords writes one record per backend to the evidence directory: the
// commit and tree, the installed candidate, the browsers, a row line per row
// with its twins' verdicts, the unit outputs, the exit and its SHA-256.
func (w *ftwWorld) writeRecords(steps string) error {
	dir, err := psEvidenceDir()
	if err != nil {
		return err
	}
	head, err := tjHead()
	if err != nil {
		return err
	}
	tree, status, err := tjTree()
	if err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	for _, b := range w.backends {
		var s strings.Builder
		fmt.Fprintf(&s, "command: go test -tags scenario %s (DH-S-48 Chromium lane twins, steps %s)\ncommit: %s\ntree: %s\nbackend: %s\n", ftwWebPkg, steps, head, tree, b)
		for _, l := range status {
			fmt.Fprintf(&s, "status: %s\n", l)
		}
		fmt.Fprintf(&s, "candidate: %s sha256=%s archive=%s archive-sha256=%s version=%s\nbrowser: %s\n", w.bin, w.rec.ExeSHA256, w.rec.Archive, w.rec.ArchiveSHA256, w.rec.Version, w.browser)
		exit := 0
		for _, id := range w.rowsOn[b] {
			verdict := "pass"
			for _, t := range ftwTwins[id] {
				if why := w.verdicts[b][t]; why != "" {
					verdict, exit = "fail ("+t+": "+why+")", 1
				}
			}
			fmt.Fprintf(&s, "row: %s: %s: %s\n", id, strings.Join(ftwTwins[id], ", "), verdict)
		}
		for _, u := range w.units[b] {
			s.WriteString(u + "\n")
		}
		fmt.Fprintf(&s, "exit: %d\n", exit)
		path := filepath.Join(dir, ftwStage+"-twins-"+b+"-"+strings.ReplaceAll(steps, ",", "_")+"-"+stamp+".txt")
		if err := os.WriteFile(path, []byte(s.String()+"sha256: "+rcpSum([]byte(s.String()))+"\n"), 0o644); err != nil {
			return err
		}
		psLogf("DH-S-48 record of the %s backend: %s", b, path)
		w.records[b] = path
	}
	return nil
}

// everyRowPasses reads back each backend's record: every row of the steps on
// that backend's lane, and only those, records pass, and it exits 0.
func (w *ftwWorld) everyRowPasses() error {
	if len(w.records) != len(w.backends) || len(w.backends) < 2 {
		return fmt.Errorf("records %v for the backends %v: DH-S-48 needs Windows and Linux", w.records, w.backends)
	}
	for _, b := range w.backends {
		data, err := os.ReadFile(w.records[b])
		if err != nil {
			return err
		}
		rec := string(data)
		var got, failed []string
		for _, l := range strings.Split(rec, "\n") {
			if id, rest, ok := strings.Cut(strings.TrimPrefix(l, "row: "), ": "); ok && strings.HasPrefix(l, "row: ") {
				got = append(got, id)
				if !strings.HasSuffix(rest, ": pass") {
					failed = append(failed, l)
				}
			}
		}
		switch {
		case len(failed) > 0:
			return fmt.Errorf("%s (%s):\n%s\n\n%s", b, w.records[b], strings.Join(failed, "\n"), strings.Join(w.units[b], "\n"))
		case len(got) == 0 || !slices.Equal(got, w.rowsOn[b]):
			return fmt.Errorf("%s records the rows %q, want %q", w.records[b], got, w.rowsOn[b])
		case !strings.Contains(rec, "\nexit: 0\nsha256: "):
			return fmt.Errorf("%s does not exit 0", w.records[b])
		}
	}
	return nil
}

func InitializeScenario_ui_and_release_candidate_acceptance_files_terminals_settings_and_work_view_scenarios(ctx *godog.ScenarioContext) {
	w := &ftwWorld{rcp: &rcpWorld{}}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range w.rcp.tmp {
			os.RemoveAll(d)
		}
		return c, err
	})

	ctx.Step(`^the installed release candidate and the pinned Chrome on the Windows and Linux backends$`, w.candidate)
	ctx.Step(`^a session with subagents, jobs and a workflow, driven in Chromium on every backend$`, w.session)
	ctx.Step(`^steps "([^"]*)" run in Chromium on every backend of their rows$`, w.runSteps)
	ctx.Step(`^every row records pass$`, w.everyRowPasses)

	ctx.Step(`^an admitted DH-S-48 evidence set and the stand-in candidate "([^"]*)" installed by rc-preflight$`, w.evidenceSet)
	ctx.Step(`^the pinned Chrome, with no signed-in claude-code route and no LibreOffice on this host$`, w.standInHost)
	ctx.Step(`^DSH_BIN and DSH_RELEASE_TAG name (.+)$`, w.candidateNamed)
	ctx.Step(`^step "([^"]*)" runs on this host's lane$`, w.runOnHostLane)
	ctx.Step(`^the rows "([^"]*)" are ready and the rows "([^"]*)" fail their preflight at "([^"]*)"$`, w.rowsResult)
	ctx.Step(`^the record names the installed candidate's SHA-256, archive and version and the pinned Chrome$`, w.recordNamesCandidate)
	ctx.Step(`^no row records pass, the scenarios gate fails and the record exits 1$`, w.noPass)
	ctx.Step(`^every row of step (\S+) fails its preflight at "([^"]*)" naming "([^"]*)"$`, func(step, svc, reason string) error {
		if svc != string(acceptance.ServiceReleaseCandidate) {
			return fmt.Errorf("unexpected service %q", svc)
		}
		return w.everyRowFailsRC(step, reason)
	})
	ctx.Step(`^no scenario is started and the record exits 1$`, w.noScenarioStarted)
	ctx.Step(`^step "([^"]*)" runs on lane "([^"]*)" without DSH_REFERENCE_RUNNER$`, func(step, lane string) error { return w.runStep(lane, step) })
	ctx.Step(`^every row of step 48\.15 fails its preflight, DH-E-UICONV-7 at "reference-runner"$`, w.without48_15Runner)
	ctx.Step(`^step "([^"]*)" runs on lane "([^"]*)" on the reference runner labelled "([^"]*)"$`, func(step, lane, label string) error { return w.withRunner(lane, step, label) })
	ctx.Step(`^DH-E-UICONV-7 is ready and the record names the runner's label, CPU model and governor$`, w.runnerRecorded)
	ctx.Step(`^harness-gate acceptance runs DH-S-48 with "([^"]*)"$`, func(args string) error {
		if err := w.standInHost(); err != nil {
			return err
		}
		return w.runArgs(args)
	})
	ctx.Step(`^it exits 2 naming "([^"]*)" and writes no record$`, w.refused)
}

func TestE2E_ui_and_release_candidate_acceptance_files_terminals_settings_and_work_view_scenarios(t *testing.T) {
	t.Cleanup(func() {
		// The rcp* builds are shared with the sibling suite of this package, which
		// may run after this one: reset them so it rebuilds what is removed here.
		for _, d := range []string{rcpGateDir, rcpReleaseDir, ftwInstallDir} {
			if d != "" {
				os.RemoveAll(d)
			}
		}
		rcpGateOnce, rcpGateDir, rcpGateBin, rcpGateErr = sync.Once{}, "", "", nil
		rcpReleaseOnce, rcpReleaseDir, rcpReleaseErr = sync.Once{}, "", nil
		ftwInstallOnce, ftwInstallDir, ftwInstallErr = sync.Once{}, "", nil
	})
	// tjBudget bounds each twin unit by this run's -timeout.
	psDeadline, psHasDeadline = t.Deadline()
	var tags []string
	if runtime.GOOS != "windows" {
		tags = append(tags, "~"+ftwWinTag)
		fmt.Println(ftwWinTag + " stand-ins skipped: lane win's preflight passes only on the Windows host")
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_ui_and_release_candidate_acceptance_files_terminals_settings_and_work_view_scenarios,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"ui_and_release_candidate_acceptance_files_terminals_settings_and_work_view_scenarios.feature"},
			TestingT: t,
			Tags:     strings.Join(tags, " && "),
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the files, terminals, settings and work view scenarios failed")
	}
}
