//go:build e2e

package e2e

import (
	"bytes"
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
// Every scenario drives the real harness-gate binary built from this checkout
// (rcpGate) through "harness-gate acceptance --stage DH-S-48 --step 48.n":
//
//   - "Side panel and settings pass" and "Work views pass" (@setup-lab-dsh-s48;
//     service:chromium, service:windows-host, service:linux-wsl) run the rows of
//     this repository on the provided Windows host natively (lane win) and in its
//     WSL distribution through wsl.exe (lane wsl), against the release candidate
//     rc-preflight installed and the pinned Chrome, and require every row to
//     record pass. They are selected only where ftwVenueMissing is empty; elsewhere
//     they are deselected and logged, so they never report passed.
//   - the "Local stand-in" scenarios (in-process proof, not acceptance) run the
//     same runner over the sibling's admitted scratch evidence set (rcpWorld) and
//     the stand-in candidate rcpEphemeralRelease builds, installed by the real
//     rc-preflight. They withhold the signed-in claude route (claude is kept off
//     PATH) and LibreOffice (DSH_SOFFICE names no program), so each row's preflight
//     result is fixed by construction; the scratch set authors no scenario test, so
//     no row can record pass and the record exits 1.

const (
	ftwLabTag = "@setup-lab-dsh-s48"
	// ftwWinTag marks a stand-in that runs lane win's preflight, which only the
	// Windows host passes.
	ftwWinTag = "@host-windows"

	// The WSL half of the venue: a clean checkout of this commit inside the
	// distribution, and the candidate and pinned Chrome installed there.
	ftwWSLRootEnv    = "DSH_S48_WSL_ROOT"
	ftwWSLBinEnv     = "DSH_S48_WSL_BIN"
	ftwWSLBrowserEnv = "DSH_S48_WSL_BROWSER"

	// ftwRunLimit bounds one lab acceptance run: the runner's 100m scenario budget
	// plus the preflight, so go test's -timeout never fires mid-run.
	ftwRunLimit = 120 * time.Minute
	ftwStage    = "DH-S-48"
	ftwOtherTag = "v0.0.0-e2e.49"
)

// ftwVenueMissing names what this machine lacks to run the lab scenarios; empty
// selects them.
func ftwVenueMissing() []string {
	var missing []string
	if runtime.GOOS != "windows" {
		missing = append(missing, "the Windows host (GOOS is "+runtime.GOOS+")")
	} else if _, err := exec.LookPath("wsl.exe"); err != nil {
		missing = append(missing, "wsl.exe (the WSL distribution of lane wsl)")
	}
	for _, k := range []string{acceptance.ReleaseTagEnv, acceptance.BinEnv, acceptance.BrowserEnv, acceptance.ReferenceRunnerEnv, ftwWSLRootEnv, ftwWSLBinEnv, ftwWSLBrowserEnv} {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			missing = append(missing, k)
		}
	}
	return missing
}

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

	labGate string
	labRuns []ftwRun
}

type ftwRun struct {
	lane, step, evidence, out, stderr string
	exit                              int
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

// --- the venue (@setup-lab-dsh-s48) ---

// labVenue builds the Linux harness-gate the WSL lane runs from this checkout.
func (w *ftwWorld) labVenue() error {
	if missing := ftwVenueMissing(); len(missing) > 0 {
		return fmt.Errorf("the DH-S-48 venue lacks %s", strings.Join(missing, ", "))
	}
	mod, err := rcpModuleRoot()
	if err != nil {
		return err
	}
	dir, err := w.tempDir("harness-gate-linux-")
	if err != nil {
		return err
	}
	w.labGate = filepath.Join(dir, "harness-gate")
	cmd := exec.Command("go", "build", "-o", w.labGate, ".")
	cmd.Dir, cmd.Env = mod, rcpEnv("GOWORK=off", "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build harness-gate for linux: %v\n%s", err, out)
	}
	return nil
}

// labSession checks the rows the work views run on: the subagent, job and workflow
// views of 48.14 on both lanes and the speed budgets of 48.15 on win.
func (w *ftwWorld) labSession() error {
	want := map[string][]string{
		"win/48.14": {"DH-E-UIWORK-1", "DH-E-UIWORK-3", "DH-E-UIWORK-4", "DH-E-UIWORK-5", "DH-E-FS-6"},
		"wsl/48.14": {"DH-E-UIWORK-1", "DH-E-UIWORK-3", "DH-E-UIWORK-4", "DH-E-UIWORK-5", "DH-E-FS-6"},
		"win/48.15": {"DH-E-WEBAPP-6", "DH-E-UICONV-7"},
	}
	for k, ids := range want {
		lane, step, _ := strings.Cut(k, "/")
		rows, err := ftwRows(lane, step)
		if err != nil {
			return err
		}
		if got := ftwIDs(rows); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(ids))) {
			return fmt.Errorf("%s runs %q, want %q", k, got, ids)
		}
	}
	return nil
}

// labRun runs each step on each lane it has rows on, natively on win and through
// wsl.exe in the operator's clean checkout on wsl.
func (w *ftwWorld) labRun(steps, lanes string) error {
	root, err := rcpRepoRoot()
	if err != nil {
		return err
	}
	for _, lane := range ftwSplit(lanes) {
		for _, step := range ftwSplit(steps) {
			if rows, err := ftwRows(lane, step); err != nil || len(rows) == 0 {
				continue
			}
			dir, err := w.tempDir("dsh-s48-lab-")
			if err != nil {
				return err
			}
			r := ftwRun{lane: lane, step: step, evidence: filepath.Join(dir, ftwStage+"-"+lane+"-"+step+".txt")}
			args := []string{"acceptance", "--story", rcpStory, "--stage", ftwStage, "--step", step, "--lane", lane}
			name, argv := "", []string(nil)
			if lane == "win" {
				bin, err := rcpGate()
				if err != nil {
					return err
				}
				name, argv = bin, slices.Concat(args, []string{"--root", root, "--evidence", r.evidence})
			} else {
				name = "wsl.exe"
				argv = tjWSLArgs(slices.Concat([]string{"--cd", os.Getenv(ftwWSLRootEnv), "--", "bash", "-lc", `exec env "$@"`, "_",
					acceptance.BinEnv + "=" + os.Getenv(ftwWSLBinEnv), acceptance.BrowserEnv + "=" + os.Getenv(ftwWSLBrowserEnv),
					acceptance.ReleaseTagEnv + "=" + os.Getenv(acceptance.ReleaseTagEnv), psWSLPath(w.labGate)},
					args, []string{"--root", ".", "--evidence", psWSLPath(r.evidence)})...)
			}
			ctx, cancel := context.WithTimeout(context.Background(), ftwRunLimit)
			cmd := exec.CommandContext(ctx, name, argv...)
			cmd.Env = rcpLabEnv()
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err = cmd.Run()
			cancel()
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				r.exit, err = exit.ExitCode(), nil
			}
			if err != nil {
				return fmt.Errorf("%s %q: %v", name, argv, err)
			}
			r.out, r.stderr = strings.ReplaceAll(stdout.String(), "\r\n", "\n"), stderr.String()
			fmt.Printf("    [lane %s step %s: exit %d, record %s]\n", lane, step, r.exit, r.evidence)
			w.labRuns = append(w.labRuns, r)
		}
	}
	return nil
}

func (w *ftwWorld) everyRowPasses() error {
	if len(w.labRuns) == 0 {
		return errors.New("no step ran")
	}
	for _, r := range w.labRuns {
		rows, err := ftwRows(r.lane, r.step)
		if err != nil {
			return err
		}
		fail := func(why string) error {
			return fmt.Errorf("lane %s step %s: %s\nstdout:\n%s\nstderr:\n%s", r.lane, r.step, why, r.out, r.stderr)
		}
		if r.exit != 0 || !strings.Contains(r.out, "harness-gate: PASSED all 3 gates\n") {
			return fail(fmt.Sprintf("exit %d, not every gate passed", r.exit))
		}
		for _, id := range ftwIDs(rows) {
			if !strings.Contains(ftwRowLine(r.out, id), ": ready; ") || strings.Contains(r.out, "row: "+id+": fail") {
				return fail(id + " did not pass")
			}
		}
		m := regexp.MustCompile(`(?m)^scenarios: ` + acceptance.RequireEnv + `=(.*)$`).FindStringSubmatch(r.out)
		if m == nil || !slices.Equal(slices.Sorted(slices.Values(ftwSplit(m[1]))), slices.Sorted(slices.Values(ftwIDs(rows)))) {
			return fail("the scenarios gate did not run every row")
		}
		if err := ftwRecord(r.evidence, r.out, 0); err != nil {
			return fail(err.Error())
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

	ctx.Step(`^the installed release candidate and the pinned Chrome on the Windows host and its WSL distribution$`, w.labVenue)
	ctx.Step(`^a session with subagents, jobs and a workflow on the signed-in model route and the labelled reference runner$`, w.labSession)
	ctx.Step(`^steps "([^"]*)" run in Chromium on lanes "([^"]*)"$`, w.labRun)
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
	// Off the venue the lab scenarios are not selected, so they are never reported
	// as passed; the stand-ins do not close them.
	var tags []string
	if missing := ftwVenueMissing(); len(missing) > 0 {
		tags = append(tags, "~"+ftwLabTag)
		msg := "Side panel and settings pass / Work views pass skipped: " + ftwLabTag + " runs only on the provided Windows host with its WSL distribution (service:windows-host, service:linux-wsl, service:chromium) against the installed release candidate; missing " + strings.Join(missing, ", ")
		t.Log(msg)
		fmt.Println(msg)
	}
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
