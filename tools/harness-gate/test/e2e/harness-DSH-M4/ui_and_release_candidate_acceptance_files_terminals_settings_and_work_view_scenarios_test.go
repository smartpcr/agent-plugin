//go:build e2e

package e2e

import (
	"archive/zip"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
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
//     and checked against its manifest and dsh_checksums.txt; then, on the
//     Windows and Linux backends tjBackends names from a Windows gate host
//     (this host's and its WSL distribution), each row is recorded
//     clause by clause (ftwClauses, from its spec in docs/harness/areas): a
//     clause passes only by the passing Chromium lane test that asserts it and
//     the environment probes it needs (the preflight's signed-in claude-code
//     probe, LibreOffice, the reference runner), and every row also needs the
//     dsh the tests drove to be the installed candidate of the backend's
//     platform. A row passes only when every clause does, so the record names
//     each unmet clause; a missing backend or browser fails the scenario. A
//     Linux controller (tjBackends' "linux" and "win-ssh") is refused up front
//     (ftwController): neither backend gets an installed candidate, LibreOffice
//     or the lane's environment here, so its rows could only fail.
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
	// winChrome is the win backend's pinned Chrome for Testing, passed to
	// its lane units as DSH_BROWSER (twins); the process env is untouched.
	winChrome string
	env       []string
	// envBin and envTag are DSH_BIN and DSH_RELEASE_TAG of the next run.
	envBin, envTag string

	step, evidence, out, stderr string
	exit                        int

	// The acceptance: the backends, each lane test's verdict per backend (""
	// passed), each environment probe's ("" ready), the dsh builds the tests
	// drove, each backend's rows, record lines and unit outputs, and the
	// records written.
	backends []string
	verdicts map[string]map[string]string
	probes   map[string]map[string]string
	driven   map[string][]string
	hooked   map[string][]string // the testhook builds the session's tests drove
	rowsOn   map[string][]string
	lines    map[string][]string
	units    map[string][]string
	// outs is each lane test's unit output per backend.
	outs map[string]map[string]string
	// unready is, once the work session was readied (session), every part of
	// it each backend lacks; each row then carries ftwSessionClause.
	unready map[string]string
	records map[string]string
	unitN   int
	// soffice is each backend's provisioned LibreOffice (ftwLibreOffice).
	soffice map[string]string
	// claude is the WSL backend's provisioned Claude Code (ftwWSLClaude).
	claude map[string]string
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

var (
	ftwLinuxOnce sync.Once
	ftwLinuxDir  string
	ftwLinuxBin  string
	ftwLinuxRec  acceptance.CandidateRecord
	ftwLinuxErr  error
)

// installedLinux installs the linux/amd64 stand-in candidate in the WSL
// distribution once, as lane wsl does: the same dsh build for Linux, packed and
// listed in its own dsh_checksums.txt, installed by a Linux harness-gate's real
// rc-preflight run inside the distribution (it exits 1 for the preflights this
// host lacks, after installing). It reads back the manifest that run wrote and
// checks it against the installed binary and the listed digest.
func (w *ftwWorld) installedLinux() error {
	ftwLinuxOnce.Do(func() { ftwLinuxBin, ftwLinuxRec, ftwLinuxErr = ftwInstallLinux() })
	return ftwLinuxErr
}

func ftwInstallLinux() (string, acceptance.CandidateRecord, error) {
	var rec acceptance.CandidateRecord
	root, err := rcpRepoRoot()
	if err != nil {
		return "", rec, err
	}
	mod, err := rcpModuleRoot()
	if err != nil {
		return "", rec, err
	}
	dir, err := os.MkdirTemp("", "dsh-s48-linux-")
	if err != nil {
		return "", rec, err
	}
	ftwLinuxDir = dir
	const platform = "linux/amd64"
	dsh, gate := filepath.Join(dir, "build", "dsh"), filepath.Join(dir, "build", "harness-gate")
	for _, b := range []struct{ dir, out, pkg, ldflags string }{
		{filepath.Join(root, "src", "harness"), dsh, "./cmd/dsh", "-s -w -X main.version=" + rcpVersion},
		{mod, gate, ".", "-s -w"},
	} {
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", b.ldflags, "-o", b.out, b.pkg)
		cmd.Dir, cmd.Env = b.dir, append(rcpEnv(), "GOWORK=off", "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", rec, fmt.Errorf("go build GOOS=linux %s: %v\n%s", b.pkg, err, out)
		}
	}
	exe, err := os.ReadFile(dsh)
	if err != nil {
		return "", rec, err
	}
	extra := map[string][]byte{}
	for name, rel := range map[string]string{"LICENSE": "LICENSE", "README.md": filepath.Join("src", "harness", "README.md")} {
		if extra[name], err = os.ReadFile(filepath.Join(root, rel)); err != nil {
			return "", rec, err
		}
	}
	archive := filepath.Join(dir, publish.CandidateArchive(rcpVersion, platform))
	if err := rcpPackAs(archive, publish.CandidateBinary(platform), exe, extra); err != nil {
		return "", rec, err
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		return "", rec, err
	}
	listed := rcpSum(data)
	sums := filepath.Join(dir, publish.ReleaseChecksumFile)
	if err := os.WriteFile(sums, []byte(listed+"  "+filepath.Base(archive)+"\n"), 0o644); err != nil {
		return "", rec, err
	}
	install := filepath.Join(dir, "install")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "wsl.exe", tjWSLArgs("--exec", psWSLPath(gate), "rc-preflight", "--lane", "wsl", "--version", rcpVersion,
		"--archive", psWSLPath(archive), "--checksums", psWSLPath(sums), "--dir", psWSLPath(install))...).CombinedOutput()
	if !strings.Contains(string(out), "installed=") {
		return "", rec, fmt.Errorf("rc-preflight --lane wsl installed no candidate in the distribution:\n%s", out)
	}
	manifest, err := os.ReadFile(filepath.Join(install, acceptance.CandidateManifest))
	if err != nil {
		return "", rec, fmt.Errorf("the WSL install wrote no manifest: %w", err)
	}
	if rec, err = acceptance.ParseCandidateRecord(manifest); err != nil {
		return "", rec, err
	}
	bin := filepath.Join(install, publish.CandidateBinary(platform))
	sum, err := acceptance.FileSHA256(bin)
	if err != nil {
		return "", rec, err
	}
	if sum != rec.ExeSHA256 || rec.Version != rcpVersion || rec.ArchiveSHA256 != listed {
		return "", rec, fmt.Errorf("the WSL manifest records %+v; the installed %s has sha256=%s and dsh_checksums.txt lists %s", rec, bin, sum, listed)
	}
	return bin, rec, nil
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

// --- the acceptance: each row's clauses on the Windows and Linux backends ---

const ftwWebPkg = "./internal/testkit/web/"

// ftwPkg is the package of the lane test named test: ftwLong and ftwReasoning
// run in lanelong, beside the rest of the lane.
func ftwPkg(test string) string {
	if test == ftwLong || test == ftwReasoning {
		return ftwWebPkg + "lanelong"
	}
	return ftwWebPkg
}

// ftwClause is one checkable requirement of a row's authored scenario, in the
// terms of its spec (docs/harness/areas): test names the Chromium lane test of
// src/harness/internal/testkit/web whose assertion proves it, and needs an
// environment it also requires on the backend (ftwNeed*). A clause no test
// asserts is recorded unmet: a test that only drives a nearby surface proves
// nothing of it.
type ftwClause struct {
	text, test, needs string
	// env is a clause of the environment alone (the row's route or machine),
	// which no test asserts.
	env bool
	// checked is the budget scenario whose run test's output must report
	// checked against the committed budgets (ftwBudgetVerdict): a run that
	// only calibrated them proves no budget.
	checked string
}

// The environments a clause or a row needs, each probed on every backend.
const (
	ftwNeedClaude  = "signed-in claude-code route"
	ftwNeedSoffice = "LibreOffice"
	ftwNeedRunner  = "reference runner"
	ftwNeedConfine = "a backend that confines a plugin's process"
)

// ftwTerm is the lane test of the session terminal (DH-D-UISIDE-7).
const ftwTerm = "TestLaneTerminalSurvivesReload"

// ftwTermRows is the lane test of the clauses of DH-E-UISIDE-3 and DH-E-API-3
// that ftwTerm does not assert: two windows, colours, the typed line, busy
// close, policy violations and the home holding no terminal output.
const ftwTermRows = "TestLaneS48TerminalRows"

// ftwFiles is the lane test of the Files rows of DH-E-UISIDE-2 and DH-E-API-4:
// hidden files, a cut directory and listing, a deep search hit and a ranged
// download.
const ftwFiles = "TestLaneS48FileRows"

// ftwHostile is the lane test of DH-E-UISIDE-5 with the interactive mode off;
// the release has no interactive mode to turn on.
const ftwHostile = "TestLaneS48HostilePreview"

// ftwSchedule is the lane test of the schedule editor of DH-E-UIWORK-3: an
// invalid cron refused at its field and not stored, the gap preview naming
// the date of the zone's published spring transition, and a stale save from a
// second window refused with its typed values kept and nothing of it stored.
const ftwSchedule = "TestLaneS48ScheduleForm"

// ftwPreset is the lane test of DH-E-UIWORK-5's lock: a blank session picks
// the shipped minimal preset, its first turn locks it, a direct put answers
// 409 agentpreset/locked and the log holds one agent-preset/selected select;
// the first request the replay logged carries minimal's tool schemas alone.
const ftwPreset = "TestLaneS48PresetLock"

// ftwSync is the lane test of terminal synchronization on a person's terminal:
// the island's characters, colours and cursor equal the snapshot the host
// sends a fresh attach, after the open and after a reload, and a program's
// cursor-position query is answered once. DH-E-EXEC-9 asks this of an agent's
// terminal, which the release shows as read-only text, so it backs no clause.
const ftwSync = "TestLaneS48TerminalSync"

// ftwSkill is the lane test of DH-E-UISET-6's skill clauses: a project skill
// in the workspace is listed in Settings > Skills, the model's skill call
// shows its loaded text, and once the file is deleted the list omits it while
// the call's card is unchanged. A disk edit shows only on a later visit.
const ftwSkill = "TestLaneS48WorkspaceSkill"

// ftwTraj is the lane test of DH-E-UIWORK-1's trajectory: the 240-turn
// session's trajectory paged back to the log's start shows each record once,
// in log order, as the seeded log holds them; a record's copied link opens,
// in another browser of the owner, on that record (targeted, current, in
// view); the model's running workflow call shows running with no duration,
// and its duration once stopped; the other browser, its network cut while
// the call is made and while it is stopped, recovers without a reload and
// shows every record once, in order; that page and a fresh one match the
// session's `dsh session export` one to one (messages, requests, the call and
// its result's state, the reply's token count).
const ftwTraj = "TestLaneS48Trajectory"

// ftwSpeed is the lane test of the speed budgets (DH-E-WEBAPP-6, DH-E-UICONV-7):
// three fresh runs over the 240-turn session, each budget judged on their
// median with the raw samples logged; the draft typed while the reply streams
// lands before its last delta, and the page ends after the 241st turn.
const ftwSpeed = "TestLaneSpeedBudgets"

// ftwLong is the lane test of DH-E-UICONV-7's long sessions: the 240- and the
// 5,000-turn sessions are opened, paged back to their first turn and jumped
// to their middle turn; the timings, element counts, open response sizes and
// the host's CPU are recorded, calibrated on the runner's first run and
// checked on every later one, and the open response does not grow with the
// session's length.
const ftwLong = "TestLaneS48LongSessions"

// ftwReasoning is the lane test of DH-E-UICONV-7's long stream: a reply of
// 100,000 reasoning chunks is folded into far fewer live frames; frames,
// bytes per frame, elements and the host's CPU are recorded, calibrated and
// checked like ftwLong's.
const ftwReasoning = "TestLaneS48ReasoningStream"

// ftwOffice is the lane test of DH-E-UISIDE-2's office conversion: a .docx and
// an .xls preview hold the PDF the office service made with the provisioned
// LibreOffice (DSH_SOFFICE), and explain the need without it. It proves the
// conversion and the PDF's bytes, not a drawn page.
const ftwOffice = "TestLaneS48OfficePreview"

// ftwFollow is the lane test of DH-E-UISIDE-2's refresh clause: an open text
// preview is drawn again in place when its file changes; a PDF's says the file
// changed and its Reload link draws it again.
const ftwFollow = "TestLaneS48PreviewFollows"

// ftwPlugin is the lane test of DH-E-HOST-6 (1) and (2) on the plugins page:
// a real plugin directory asking for two capabilities is added with one
// granted; its card shows name, version, the one grant and running, and a
// kill from the operating system shows the restart and last exit without a
// reload. A plugin runs only where its confinement is enforced (ftwNeedConfine).
const ftwPlugin = "TestLaneS48PluginCard"

// ftwClauses are the clauses of each DH-S-48 row of steps 48.11..48.15. Beside
// them every row needs the installed candidate to be the dsh it drives, the
// signed-in route when its credential is claude-session, and the reference
// runner when it runs there (ftwRowClauses).
var ftwClauses = map[string][]ftwClause{
	"DH-E-UISIDE-2": { // ui-sidebar-workspace.md
		{text: "a 3,000-file directory is cut and says so", test: ftwFiles},
		{text: "a hidden file's row is shown and marked", test: ftwFiles},
		{text: "line 15,000 opens without loading the lines before it", test: ftwFiles},
		{text: "the PDF renders three pages, copies text, keeps the bitmap cap and ends its Worker"},
		{text: "the spreadsheet shows saved values and marks its chart not drawn"},
		{text: ".docx and .xls convert with LibreOffice to the PDF the preview serves, and explain the need without it", test: ftwOffice, needs: ftwNeedSoffice},
		// The release's dsh-pdf element has no renderer: the converted PDF is
		// served, not drawn, so no test can see the document's contents.
		{text: "the .docx and .xls previews draw the document's contents"},
		{text: "no request leaves the host's origin in either run", test: ftwOffice, needs: ftwNeedSoffice},
		// The release's Markdown preview offers no click that loads a remote
		// image (remoteimage serves the transcript's messages alone): there is
		// no click to request it after.
		{text: "a remote image is not requested before its click"},
		{text: "a source preview refreshes by itself; the PDF says changed, reload", test: ftwFollow},
		{text: "a reload keeps tabs and scroll; Back restores the previous side tab"},
	},
	"DH-E-UISIDE-5": {
		{text: "mode off: no script, no external or host-route request; the outer frame is unchanged", test: ftwHostile},
		{text: "mode on: the script runs in the frame, cannot read its parent, and a host request has no credential"},
		{text: "Markdown and spreadsheet markup show as text", test: ftwHostile},
	},
	"DH-E-API-4": { // api.md
		{text: "preview and tree refresh without a reload in the local and SSH worlds"},
		{text: "a range response is partial content with the matching version", test: ftwFiles},
		{text: "a large listing is cut and says so", test: ftwFiles},
		{text: "collapsing a directory ends its watch"},
	},
	"DH-E-UISIDE-3": {
		{text: "no policy violation on the page or the frame", test: ftwTermRows},
		{text: "the program's colours persist across a tab switch and a reload", test: ftwTermRows},
		{text: "a resize redraws the program at the new size", test: ftwTerm},
		{text: "two windows share the screen; the first becomes read-only", test: ftwTermRows},
		{text: "Take control makes window 1 writable and window 2 read-only", test: ftwTermRows},
		{text: "a network cut shows the terminal disconnected and drops a key typed meanwhile", test: ftwTerm},
		{text: "the agent's terminal shows in the roster, marked, and opens no panel by itself"},
		{text: "closing a busy terminal asks first", test: ftwTermRows},
		{text: "closing the terminal leaves no process", test: ftwTerm},
		{text: "after a host restart the tab says the terminal ended"},
	},
	"DH-E-API-3": {
		{text: "a write outside the workspace succeeds without approval", test: ftwTermRows},
		{text: "a reload restores the screen", test: ftwTerm},
		{text: "a reload restores the typed input line", test: ftwTermRows},
		{text: "a sandbox-mode switch leaves the terminal running"},
		{text: "closing the terminal leaves no process and an empty roster", test: ftwTerm},
		{text: "closing either of the two terminals leaves no process", test: ftwTermRows},
		{text: "the session log holds no terminal content", test: ftwTermRows},
	},
	"DH-E-EXEC-9": { // execution.md
		// The release draws an agent's terminal as read-only screen text with no
		// terminal island (term.AgentPrefix tabs): nothing in the browser
		// attaches to it, so ftwSync, which proves this on a person's terminal,
		// proves none of these.
		{text: "the screen equals the host's after open and after reload"},
		{text: "the program receives exactly one cursor-position reply"},
		{text: "a throttled tab is dropped and restored from a snapshot while the program runs"},
	},
	"DH-E-API-5": {
		{text: "without a restart the roster region becomes unavailable and the jobs URL returns 404"},
		{text: "the conversation keeps streaming"},
		{text: "re-enabling restores the live region"},
	},
	"DH-E-UISET-6": { // ui-settings-plugins.md
		{text: "the picker says one grant revoked; the strip empties; the transcript shows the preset"},
		{text: "a later write asks for approval"},
		{text: "a workspace skill is listed; invoking it shows the loaded text", test: ftwSkill},
		// Settings > Skills is drawn per visit (ui/settings/skills.go has no
		// live region): a disk edit shows only on a later visit.
		{text: "a disk edit updates the list without a reload"},
		{text: "a deleted skill's card is unchanged and the list omits it", test: ftwSkill},
	},
	"DH-E-HOST-6": { // host-telemetry.md
		{text: "the plugin page shows the manifest's name and version, both requested capabilities, the one grant and running", test: ftwPlugin, needs: ftwNeedConfine},
		// No page draws a plugin's directory: host.inventory holds it, and the
		// card keeps it only in its re-approval form's hidden field.
		{text: "the plugin page shows the plugin's directory"},
		{text: "killing the process updates restarts and last exit without a reload", test: ftwPlugin, needs: ftwNeedConfine},
		{text: "a disabled built-in shows its supplying layer and the history change"},
	},
	"DH-E-UIWORK-1": { // ui-work.md
		{text: "running calls show running with no duration, and their duration once settled", test: ftwTraj},
		// Record.Start is kept but not drawn: the timing overview that marks a
		// running record's start (DH-ADR-UIWORK-3) is not in the release.
		{text: "running calls show their start"},
		{text: "after a network cut every step shows once, in order", test: ftwTraj},
		{text: "the records match the exported log one to one", test: ftwTraj},
		{text: "a copied link opens on the record", test: ftwTraj},
		{text: "paging to the start shows every step once", test: ftwTraj},
	},
	"DH-E-UIWORK-3": {
		{text: "an invalid cron shows the field's message and is not saved", test: ftwSchedule},
		{text: "the gap preview names the skipped date of the published transition", test: ftwSchedule},
		{text: "a stale save keeps the typed values, says the schedule changed and stores none of them", test: ftwSchedule},
		// A conflict redraws the form with no field error (Editor.Field is
		// cleared on schedule.CodeConflict): no field is marked as changed.
		{text: "a stale save marks the changed field"},
		{text: "the schedule fires once; its record is ran and links to the turn"},
		{text: "a second Run now is refused with the next eligible time"},
	},
	"DH-E-UIWORK-4": {
		{text: "the card lists three files with counts and the shell-created one as other"},
		{text: "the closing text links the files it mentions"},
		{text: "a download matches the disk; an edit says changed and the copy matches the presented version"},
		{text: "a deleted file says its source is missing"},
		{text: "a restart keeps the cards and comparisons"},
		{text: "the repository's index and objects are unmodified"},
	},
	"DH-E-UIWORK-5": {
		{text: "a blank session can choose the shipped minimal preset", test: ftwPreset},
		{text: "the viewer lists minimal's children with their layer"},
		{text: "the first request's logged tool schemas are minimal's", test: ftwPreset},
		{text: "the first turn locks the preset; a direct switch is refused 409 agentpreset/locked; the log holds one select", test: ftwPreset},
	},
	"DH-E-FS-6": { // filesystem.md
		{text: "the changed-files card shows both files with counts and hunks before and after a restart"},
		{text: "a presented file opens; an edit marks it changed; a deletion marks it missing and opens the copy"},
		{text: "no comparison request returns the complete file text"},
	},
	"DH-E-WEBAPP-6": { // app-web.md
		{text: "the three-run median of the 240-turn session stays under each budget", test: ftwSpeed, checked: ftwSpeedBudgets},
		{text: "typing overlaps the reply; the page ends after the 241st turn", test: ftwSpeed},
		// The record's run file holds every sample; the runner's first run
		// writes the budget file (DH-S-48-budgets-<backend>) and later ones
		// are checked against it.
		{text: "the report holds every raw sample and the calibration", test: ftwSpeed, checked: ftwSpeedBudgets},
	},
	"DH-E-UICONV-7": { // ui-conversation.md
		{text: "the record has timings, element counts, bytes per frame and host CPU (long sessions)", test: ftwLong},
		{text: "the record has timings, element counts, bytes per frame and host CPU (long stream)", test: ftwReasoning},
		{text: "the first run sets the budgets; a later run over one fails (long sessions)", test: ftwLong, checked: ftwLongBudgets},
		{text: "the first run sets the budgets; a later run over one fails (long stream)", test: ftwReasoning, checked: ftwReasoningBudgets},
		{text: "a keystroke lands while the reply is unfinished", test: ftwSpeed},
		{text: "the open response does not grow with the session's length", test: ftwLong},
	},
}

// ftwCandidateClause is every row's first clause: the dsh it drives is the
// installed release candidate (ftwWorld.candidateVerdict).
const ftwCandidateClause = "the dsh driven is the installed release candidate of the backend's platform"

// ftwRowClauses are the clauses of row r: the candidate's, the environments
// its row definition needs, then its spec's.
func ftwRowClauses(r acceptance.AcceptanceRow) []ftwClause {
	cs := []ftwClause{{text: ftwCandidateClause}}
	if r.Credential == acceptance.CredentialClaude {
		cs = append(cs, ftwClause{text: "the row's model route", needs: ftwNeedClaude, env: true})
	}
	if r.Step == "48.15" { // the speed budgets run on the reference runner alone (S48Scenarios)
		cs = append(cs, ftwClause{text: "the labelled machine of the speed budgets", needs: ftwNeedRunner, env: true})
	}
	return append(cs, ftwClauses[r.ID]...)
}

// ftwSessionTest is the lane test of the session's jobs: the model starts a
// real background job (tools.testkit-job) the person stops from the session
// panel, and runs a foreground workflow the person stops from its node. It
// runs on the testhook build: the release ships no tool that starts a job
// (jobs.Registry.Start has no caller outside testhook.go; DH-D-JOBS-1's
// run_in_background is not shipped).
const ftwSessionTest = "TestLaneStopsAJobAndAWorkflow"

// ftwSessionWork is the lane test of the session's subagent and workflow on
// the installed candidate: the model delegates to a subagent on its own route
// and waits; the Subagents section lists it completed and opens its session
// with its answer; the person stops a foreground workflow from its node.
const ftwSessionWork = "TestLaneS48SessionWork"

// ftwRowLane is the DH-S-48 lane whose rows a backend runs.
func ftwRowLane(backend string) string {
	if strings.HasPrefix(backend, "win") {
		return "win"
	}
	return "wsl"
}

// ftwPlatform is the platform of a backend's binaries.
func ftwPlatform(backend string) string {
	if strings.HasPrefix(backend, "win") {
		return "windows/amd64"
	}
	return "linux/amd64"
}

// ftwController is nil when goos is a controller the inline Chromium scenarios
// support: a Windows gate host, whose backends ("win" and "wsl") are the only
// ones the candidate is installed on, LibreOffice provisioned on and the lane's
// environment (DSH_LANE_BIN, DSH_SOFFICE, DSH_BENCH_BUDGETS) passed to.
func ftwController(goos string) error {
	if goos == "windows" {
		return nil
	}
	return fmt.Errorf("DH-S-48's Chromium scenarios run only from a Windows gate host with its WSL distribution (backends win and wsl), not from %s: a Linux controller's backends (linux and win-ssh) get no installed candidate, LibreOffice or lane environment, so every row would fail by construction; run them from Windows", goos)
}

// candidate installs and checks the stand-in candidate and readies every
// backend: the WSL distribution's Go and pinned Chrome for Testing, and this
// Windows host's Chrome. It refuses any controller but Windows (ftwController).
func (w *ftwWorld) candidate() error {
	if err := ftwController(runtime.GOOS); err != nil {
		return err
	}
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
		if err := w.installedLinux(); err != nil {
			return err
		}
	}
	if runtime.GOOS == "windows" {
		chrome, err := ftwWinChrome()
		if err != nil {
			return err
		}
		// The win lane units get it through their unit env (twins), not the
		// process env, which later scenarios and suites still read.
		w.winChrome = chrome
		w.browser = chrome + " (Chrome for Testing " + tjChromeVersion + "); " + w.browser
	}
	w.verdicts, w.rowsOn, w.units, w.records = map[string]map[string]string{}, map[string][]string{}, map[string][]string{}, map[string]string{}
	w.probes, w.driven, w.hooked, w.lines = map[string]map[string]string{}, map[string][]string{}, map[string][]string{}, map[string][]string{}
	w.outs = map[string]map[string]string{}
	for _, b := range w.backends {
		w.verdicts[b], w.probes[b], w.outs[b] = map[string]string{}, map[string]string{}, map[string]string{}
	}
	// LibreOffice is provisioned on every backend (the office clause's
	// service); a backend it cannot be provisioned on records why.
	w.soffice = map[string]string{}
	for _, b := range w.backends {
		p, err := ftwLibreOffice(b)
		if err != nil {
			w.probes[b][ftwNeedSoffice] = fmt.Sprintf("provisioning LibreOffice %s: %v", ftwLOVersion, err)
			psLogf("DH-S-48 %s on %s: %s", ftwNeedSoffice, b, w.probes[b][ftwNeedSoffice])
			continue
		}
		w.soffice[b] = p
	}
	// The WSL distribution has no Claude Code of its own: the pinned one is
	// provisioned there, so its probe fails only on the operator's sign-in.
	w.claude = map[string]string{}
	if slices.Contains(w.backends, "wsl") {
		p, err := ftwWSLClaude()
		if err != nil {
			w.probes["wsl"][ftwNeedClaude] = fmt.Sprintf("provisioning Claude Code %s: %v", ftwClaudeVersion, err)
			psLogf("DH-S-48 %s on wsl: %s", ftwNeedClaude, w.probes["wsl"][ftwNeedClaude])
		} else {
			w.claude["wsl"] = p
		}
	}
	return nil
}

// ftwChromeWinSHA256 is the sha256 of the win64 archive of the pinned Chrome
// for Testing tjChromeVersion, the WSL backend's browser.
const ftwChromeWinSHA256 = "d0a7815ae8a34213d3ebf1a212f012b19465d85d2d1518158e3fe27126214337"

// ftwWinChrome is chrome.exe of the pinned Chrome for Testing tjChromeVersion,
// unpacked once into the user cache from its archive, which must have
// ftwChromeWinSHA256; the host's own Chrome install is never used.
func ftwWinChrome() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "dsh-s48", "chrome-"+tjChromeVersion)
	exe := filepath.Join(dir, "chrome-win64", "chrome.exe")
	if fileExists(exe) && fileExists(filepath.Join(dir, "chrome-win64", tjChromeVersion+".manifest")) {
		return exe, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	url := "https://storage.googleapis.com/chrome-for-testing-public/" + tjChromeVersion + "/win64/chrome-win64.zip"
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), "chrome-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	archive := filepath.Join(tmp, "chrome-win64.zip")
	sum, err := ftwDownload(ctx, url, archive)
	if err != nil {
		return "", err
	}
	if sum != ftwChromeWinSHA256 {
		return "", fmt.Errorf("%s has sha256 %s, not the pinned %s", url, sum, ftwChromeWinSHA256)
	}
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	root := filepath.Join(tmp, "x")
	for _, zf := range zr.File {
		p := filepath.Join(root, filepath.FromSlash(zf.Name))
		if !strings.HasPrefix(p, root+string(filepath.Separator)) {
			return "", fmt.Errorf("%s holds the unsafe path %q", url, zf.Name)
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return "", err
			}
			continue
		}
		if err := ftwUnzipFile(zf, p); err != nil {
			return "", err
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.Rename(root, dir); err != nil {
		return "", err
	}
	if !fileExists(exe) {
		return "", fmt.Errorf("the pinned Chrome for Testing archive has no %s", exe)
	}
	psLogf("Windows backend browser: %s (Chrome for Testing %s)", exe, tjChromeVersion)
	return exe, nil
}

func ftwUnzipFile(zf *zip.File, p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	r, err := zf.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ftwDownload writes url to path and returns its SHA-256.
func ftwDownload(ctx context.Context, url, path string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ftwLOVersion is the LibreOffice release provisioned on every backend, the
// one stage 7.4 provisions (cpoLOVersion), into the same user cache.
const ftwLOVersion = "26.8.3"

// ftwLOBase is the release directory of ftwLOVersion's official packages.
const ftwLOBase = "https://download.documentfoundation.org/libreoffice/stable/" + ftwLOVersion

// ftwLibreOffice is backend b's soffice of LibreOffice ftwLOVersion, unpacked
// once into the user cache from the official package, which must match its
// published SHA-256, with no install and no administrator: an MSI
// administrative image on Windows (soffice.com, the console launcher), the deb
// payloads in the WSL distribution, with the NSS libraries the packages link
// against but do not ship fetched by `apt-get download` when it has none.
func ftwLibreOffice(b string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if b == "wsl" {
		cmd := exec.CommandContext(ctx, "wsl.exe", tjWSLArgs("--exec", "bash", "-c", ftwLOScript, "s48-libreoffice", ftwLOVersion, ftwLOBase)...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("%v\n%s", err, stderr.String())
		}
		return strings.TrimSpace(string(out)), nil
	}
	if b != "win" {
		return "", fmt.Errorf("no LibreOffice is provisioned on %s", b)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "dsh-e2e-stage74", "libreoffice-"+ftwLOVersion)
	x := filepath.Join(dir, "x")
	com := filepath.Join(x, "program", "soffice.com")
	if fileExists(com) {
		return com, nil
	}
	file := "LibreOffice_" + ftwLOVersion + "_Win_x86-64.msi"
	url := ftwLOBase + "/win/x86_64/" + file
	pkg, staged := filepath.Join(dir, file), x+".partial"
	if err := errors.Join(os.RemoveAll(staged), os.MkdirAll(staged, 0o755)); err != nil {
		return "", err
	}
	defer func() { _ = errors.Join(os.Remove(pkg), os.Remove(pkg+".sha256"), os.RemoveAll(staged)) }()
	if _, err := ftwDownload(ctx, url+".sha256", pkg+".sha256"); err != nil {
		return "", err
	}
	published, err := os.ReadFile(pkg + ".sha256")
	if err != nil {
		return "", err
	}
	want, _, _ := strings.Cut(strings.TrimSpace(string(published)), " ")
	got, err := ftwDownload(ctx, url, pkg)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(got, want) {
		return "", fmt.Errorf("%s has SHA-256 %s; %s.sha256 publishes %q", file, got, url, want)
	}
	if out, err := exec.CommandContext(ctx, "msiexec", "/a", pkg, "/qn", "TARGETDIR="+staged).CombinedOutput(); err != nil {
		return "", fmt.Errorf("msiexec /a %s: %v\n%s", file, err, out)
	}
	if err := os.Rename(staged, x); err != nil {
		return "", err
	}
	if !fileExists(com) {
		return "", fmt.Errorf("unpacking %s left no %s", file, com)
	}
	return com, nil
}

// ftwLOScript prints the soffice of LibreOffice $1 in the WSL distribution's
// user cache, first unpacking the official deb package from the release
// directory $2 when it is not there.
const ftwLOScript = `set -euo pipefail
v=$1 base=$2 d="$HOME/.cache/dsh-e2e-stage74/libreoffice-$1"
find_so() { ls -d "$d"/x/opt/libreoffice*/program/soffice 2>/dev/null | head -n1 || true; }
so=$(find_so)
if [ -z "$so" ]; then
  f="LibreOffice_${v}_Linux_x86-64_deb.tar.gz" s="$d/x.partial"
  rm -rf "$s"; mkdir -p "$s"
  curl -fsSL "$base/deb/x86_64/$f.sha256" -o "$d/$f.sha256"
  curl -fsSL "$base/deb/x86_64/$f" -o "$d/$f"
  want=$(cut -d' ' -f1 "$d/$f.sha256"); got=$(sha256sum "$d/$f" | cut -d' ' -f1)
  [ "$want" = "$got" ] || { echo "$f has SHA-256 $got; its .sha256 publishes $want" >&2; exit 1; }
  tar -xzf "$d/$f" -C "$s"
  for deb in "$s"/*/DEBS/*.deb; do dpkg-deb -x "$deb" "$s"; done
  rm -f "$d/$f" "$d/$f.sha256"; mv "$s" "$d/x"
  so=$(find_so)
  [ -n "$so" ] || { echo "unpacking $f left no soffice" >&2; exit 1; }
fi
p=$(dirname "$so")
if [ ! -e "$p/libssl3.so" ] && ! /sbin/ldconfig -p | grep -q 'libssl3.so '; then
  t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
  (cd "$t" && apt-get download libnss3 libnspr4 >&2)
  for deb in "$t"/*.deb; do dpkg-deb -x "$deb" "$t/x"; done
  cp "$t"/x/usr/lib/*/lib*.so "$p"/
fi
echo "$so"
`

// ftwClaudeVersion is the Claude Code release provisioned in the WSL
// distribution, and ftwClaudeLinuxSHA256 the SHA-256 its release manifest
// (ftwClaudeBase/<version>/manifest.json) publishes for linux-x64.
const (
	ftwClaudeVersion     = "2.1.332"
	ftwClaudeLinuxSHA256 = "a2df1f41bb00250992926420d0063f89b127cb81abdd284dbefb80c50ff1d026"
	ftwClaudeBase        = "https://downloads.claude.ai/claude-code-releases"
)

// ftwWSLClaude is the claude of Claude Code ftwClaudeVersion in the WSL
// distribution's user cache, downloaded once from the official release
// directory and refused unless it has ftwClaudeLinuxSHA256. It installs
// nothing and signs nothing in: the session is the operator's own login.
func ftwWSLClaude() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wsl.exe", tjWSLArgs("--exec", "bash", "-c", ftwClaudeScript, "s48-claude", ftwClaudeVersion, ftwClaudeLinuxSHA256, ftwClaudeBase)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%v\n%s", err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// ftwClaudeScript prints the claude of Claude Code $1, first downloading the
// linux-x64 binary from release directory $3 when it is not cached, refused
// unless its SHA-256 is $2.
const ftwClaudeScript = `set -euo pipefail
v=$1 want=$2 base=$3 d="$HOME/.cache/dsh-e2e-stage104/claude-code-$1"
if [ ! -x "$d/claude" ]; then
  mkdir -p "$d"
  curl -fsSL "$base/$v/linux-x64/claude" -o "$d/claude.partial"
  got=$(sha256sum "$d/claude.partial" | cut -d' ' -f1)
  [ "$got" = "$want" ] || { rm -f "$d/claude.partial"; echo "claude $v linux-x64 has SHA-256 $got; the pin is $want" >&2; exit 1; }
  chmod 0755 "$d/claude.partial"; mv "$d/claude.partial" "$d/claude"
fi
echo "$d/claude"
`

// ftwProbeScrub unsets the variables Claude Code prefers to its stored sign-in,
// so a key or token in the environment never counts as a session
// (tools/harness-gate scenariorun.go probeScrubbed).
var ftwProbeScrub = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"}

// ftwTinyPrompt is the model-route preflight's one tiny completion
// (tools/harness-gate s32run.go tinyPrompt).
const ftwTinyPrompt = "Reply with the single word: ok"

// ftwRunOn runs name with args on backend b: here, or in the WSL distribution
// (a login shell, for the user's PATH), without the ftwProbeScrub variables.
// Its standard error is discarded.
func ftwRunOn(b string) acceptance.CommandRunner {
	return func(ctx context.Context, name string, args ...string) ([]byte, int, error) {
		ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		var cmd *exec.Cmd
		switch b {
		case "wsl":
			cmd = exec.CommandContext(ctx, "wsl.exe", tjWSLArgs(append([]string{"--exec", "bash", "-lc",
				"unset " + strings.Join(ftwProbeScrub, " ") + `; command -v "$1" >/dev/null || exit 127; exec "$@"`, "probe", name}, args...)...)...)
		default:
			cmd = exec.CommandContext(ctx, name, args...)
			cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
				k, _, _ := strings.Cut(kv, "=")
				return slices.ContainsFunc(ftwProbeScrub, func(v string) bool { return strings.EqualFold(k, v) })
			})
		}
		out, err := cmd.Output()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit) && exit.ExitCode() == 127 && b == "wsl":
			return out, 127, fmt.Errorf("%s is not installed in the WSL distribution", name)
		case errors.As(err, &exit):
			return out, exit.ExitCode(), nil
		}
		return out, 0, err
	}
}

// ftwFirstLine is s's first line, at most 120 bytes.
func ftwFirstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

// probe is "" when backend b has the environment need, else why not; each is
// probed once per backend and logged.
func (w *ftwWorld) probe(b, need string) string {
	if why, ok := w.probes[b][need]; ok {
		return why
	}
	why := ""
	switch need {
	case ftwNeedClaude:
		// The service:model-route-claude-code preflight's own check
		// (tools/harness-gate s32run.go routeCompletion): one tiny completion
		// in print mode on the signed-in session; its text is not recorded.
		args := []string{"-p", ftwTinyPrompt, "--no-session-persistence"}
		name := cmp.Or(w.claude[b], "claude")
		out, code, err := ftwRunOn(b)(context.Background(), name, args...)
		text := strings.TrimSpace(string(out))
		switch {
		case err != nil:
			why = "claude -p (one tiny completion): " + err.Error()
		case code != 0 && strings.Contains(text, "/login"):
			// Claude Code's own refusal, not model text: the binary runs
			// and only the operator's sign-in is missing.
			why = fmt.Sprintf("%s runs but has no signed-in session (claude -p exited %d: %q); signing in (`%s`, then /login) is the operator's", name, code, ftwFirstLine(text), name)
		case code != 0:
			why = fmt.Sprintf("claude -p (one tiny completion) exited %d", code)
		case text == "":
			why = "claude -p (one tiny completion) returned no text"
		}
		w.lines[b] = append(w.lines[b], fmt.Sprintf("probe: %s: `%s -p <tiny prompt> --no-session-persistence`: exit %d, %d bytes of text", need, name, code, len(text)))
	case ftwNeedSoffice:
		name := w.soffice[b]
		if name == "" {
			why = "no LibreOffice was provisioned on " + b
			break
		}
		out, code, err := ftwRunOn(b)(context.Background(), name, "--version")
		if err != nil || code != 0 || !strings.Contains(string(out), "LibreOffice "+ftwLOVersion) {
			why = fmt.Sprintf("no LibreOffice %s (`%s --version`: exit %d, %v)", ftwLOVersion, name, code, err)
		}
		w.lines[b] = append(w.lines[b], fmt.Sprintf("probe: %s: `%s --version`: exit %d: %s", need, name, code, strings.TrimSpace(string(out))))
	case ftwNeedConfine:
		// Only the Linux backend enforces a plugin's confinement; on Windows
		// a plugin runs only with an accepted unenforced start
		// (DH-E-EXT-1 (4)), which the plugins page does not offer.
		if b != "wsl" {
			why = "the " + b + " backend cannot enforce a plugin's confinement and the plugins page offers no unenforced start, so no plugin runs there"
		}
	case ftwNeedRunner:
		label := strings.TrimSpace(os.Getenv(acceptance.ReferenceRunnerEnv))
		if !strings.HasPrefix(b, "win") || label == "" {
			why = fmt.Sprintf("this is not the labelled reference runner (%s unset on %s)", acceptance.ReferenceRunnerEnv, b)
		}
	default:
		why = "unknown environment " + need
	}
	w.probes[b][need] = why
	psLogf("DH-S-48 %s on %s: %s", need, b, cmp.Or(why, "ready"))
	return why
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// ftwDriven matches the lane's log of the dsh it starts (laneLogBin).
var ftwDriven = regexp.MustCompile(`lane dsh: (\S+) sha256=([0-9a-f]{64})`)

// twins runs each test as its own go test unit, a backend's units one after
// another (the backends at once), each within the twin limit, and keeps every
// test's verdict: passed only on its "--- PASS" line of a unit that passed
// whole, so a unit that failed or ran out of time passes no test. One unit per
// test keeps the limit a bound of one lane test, not of a backend's sum: a
// slow first LibreOffice start no longer takes the time of the tests after it.
// With candidate, each unit runs the lane on the installed candidate of its
// backend's platform (DSH_LANE_BIN), and the dsh builds it drove are the
// backend's driven ones; without, they are only logged in its record.
func (w *ftwWorld) twins(tests map[string][]string, candidate bool) error {
	dir, err := w.tempDir("dsh-s48-twins-")
	if err != nil {
		return err
	}
	// Every backend's env and units are resolved before any unit starts, so
	// a failure (an unresolvable budgets dir) returns with nothing running.
	type ftwTwinJob struct {
		b     string
		names []string
		units []tjUnit
		ns    []int
	}
	var jobs []ftwTwinJob
	for b, names := range tests {
		if len(names) == 0 {
			continue
		}
		var env []string
		if bin := w.candidateBin(b); candidate && bin != "" {
			env = append(env, ftwLaneBinEnv+"="+bin)
		}
		if p := w.soffice[b]; p != "" {
			env = append(env, acceptance.SofficeEnv+"="+p)
		}
		budgets, err := ftwBudgetsDir(b)
		if err != nil {
			return err
		}
		env = append(env, ftwBudgetsEnv+"="+budgets)
		// browser.Preflight reads DSH_BROWSER first; tjRunUnit sets the
		// wsl backend's itself.
		if b == "win" && w.winChrome != "" {
			env = append(env, acceptance.BrowserEnv+"="+w.winChrome)
		}
		units := make([]tjUnit, len(names))
		for i, t := range names {
			units[i] = tjUnit{pkg: ftwPkg(t), tags: "scenario", browser: true, run: "^(" + t + ")$", want: "--- PASS: " + t + " (", env: strings.Join(env, "\n")}
		}
		jobs = append(jobs, ftwTwinJob{b: b, names: names, units: units})
	}
	for j := range jobs {
		jobs[j].ns = make([]int, len(jobs[j].names))
		for i := range jobs[j].names {
			w.unitN++
			jobs[j].ns[i] = w.unitN
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, job := range jobs {
		b, names, units, ns := job.b, job.names, job.units, job.ns
		wg.Go(func() {
			for i, t := range names {
				u := units[i]
				psLogf("DH-S-48 %s: go test -tags scenario -run %s %s", b, u.run, u.pkg)
				r := tjRunUnit(b, dir, u, ns[i])
				mu.Lock()
				w.keep(b, t, r)
				for _, m := range ftwDriven.FindAllStringSubmatch(r.out, -1) {
					d, into := m[1]+" sha256="+m[2], w.driven
					if !candidate {
						into = w.hooked
					}
					if !slices.Contains(into[b], d) {
						into[b] = append(into[b], d)
					}
				}
				lbl := strings.ReplaceAll(u.env, "\n", " ")
				if !strings.Contains(lbl, ftwLaneBinEnv+"=") {
					lbl = strings.TrimSpace("testhook build " + lbl)
				}
				w.units[b] = append(w.units[b], fmt.Sprintf("--- unit %s -tags scenario -run %s (%s): pass=%t %s ---\n%s", u.pkg, u.run, lbl, r.pass, r.why, strings.TrimSpace(r.out)))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return nil
}

// keep records r, lane test t's unit on backend b: its verdict ("" when it
// passed with a --- PASS line and nothing skipped) and its output, which
// the budget clauses read (ftwBudgetVerdict). It makes any map it lacks.
func (w *ftwWorld) keep(b, t string, r tjUnitRun) {
	if w.verdicts == nil {
		w.verdicts = map[string]map[string]string{}
	}
	if w.verdicts[b] == nil {
		w.verdicts[b] = map[string]string{}
	}
	if w.outs == nil {
		w.outs = map[string]map[string]string{}
	}
	if w.outs[b] == nil {
		w.outs[b] = map[string]string{}
	}
	switch {
	case !r.pass:
		w.verdicts[b][t] = "its unit failed: " + r.why
	case !strings.Contains(r.out, "--- PASS: "+t+" ("):
		w.verdicts[b][t] = "no --- PASS line"
	case strings.Contains(r.out, "--- SKIP: "+t+" (") || strings.Contains(r.out, "--- SKIP: "+t+"/"):
		w.verdicts[b][t] = "it or a subtest of it was skipped"
	default:
		w.verdicts[b][t] = ""
	}
	w.outs[b][t] = r.out
}

// ftwLaneBinEnv is the lane's variable naming the release build it runs
// (LaneBinEnv of src/harness/internal/testkit/web).
const ftwLaneBinEnv = "DSH_LANE_BIN"

// ftwBudgetsEnv is the lane's variable naming the directory of its budget
// files (BudgetsEnv of src/harness/internal/testkit/web).
const ftwBudgetsEnv = "DSH_BENCH_BUDGETS"

// ftwBudgetsDir is backend b's budget directory as b's tests reach it: one
// kept beside the evidence records, the same on every run, so the first run
// on a runner calibrates the speed budgets and every later run is checked
// against them (DH-E-WEBAPP-6, DH-E-UICONV-7).
func ftwBudgetsDir(b string) (string, error) {
	dir, err := psEvidenceDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "DH-S-48-budgets-"+b)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if b == "wsl" {
		return psWSLPath(dir), nil
	}
	return dir, nil
}

// The budget scenarios of ftwSpeed, ftwLong and ftwReasoning (benchCalibrated
// of src/harness/internal/testkit/web).
const (
	ftwSpeedBudgets     = "DH-E-WEBAPP-6"
	ftwLongBudgets      = "DH-E-UICONV-7-sessions"
	ftwReasoningBudgets = "DH-E-UICONV-7-reasoning"
)

// ftwBudgetVerdict is "" when out, a lane test's output, reports scenario's
// run checked against the budget file already in the backend's budget
// directory. A run that found none only calibrated the budgets, so it proves
// no budget holds, and a run that neither calibrated nor checked proves less.
func ftwBudgetVerdict(out, scenario string) string {
	switch {
	case strings.Contains(out, scenario+" budgets: checked against run "):
		return ""
	case strings.Contains(out, scenario+" budgets: calibrated"):
		return scenario + " only calibrated its budgets: no run was checked against committed ones"
	default:
		return "no " + scenario + " budget check in its output"
	}
}

// candidateBin is the installed candidate of backend b's platform as b's tests
// reach it, "" when none is installed for it.
func (w *ftwWorld) candidateBin(b string) string {
	switch {
	case b == "win" && ftwPlatform(b) == rcpPlatform():
		return w.bin
	case b == "wsl" && ftwLinuxBin != "":
		return psWSLPath(ftwLinuxBin)
	}
	return ""
}

// candidateRec is the manifest of candidateBin(b).
func (w *ftwWorld) candidateRec(b string) acceptance.CandidateRecord {
	if b == "wsl" {
		return ftwLinuxRec
	}
	return w.rec
}

// candidateSum is the SHA-256 of the installed candidate of backend b's
// platform, "" when none of it is installed.
func (w *ftwWorld) candidateSum(b string) string {
	if w.candidateBin(b) == "" {
		return ""
	}
	return w.candidateRec(b).ExeSHA256
}

func (w *ftwWorld) candidateLine(b string) string {
	if w.candidateSum(b) == "" {
		return fmt.Sprintf("candidate: none of %s is installed for %s", ftwPlatform(b), b)
	}
	rec := w.candidateRec(b)
	return fmt.Sprintf("candidate: %s sha256=%s archive=%s archive-sha256=%s version=%s", w.candidateBin(b), rec.ExeSHA256, rec.Archive, rec.ArchiveSHA256, rec.Version)
}

// candidateVerdict is "" when the lane tests of the rows drove dsh on b, and
// every dsh they drove is the installed candidate of b's platform.
func (w *ftwWorld) candidateVerdict(b string) string {
	sum := w.candidateSum(b)
	if sum == "" {
		return "none of " + ftwPlatform(b) + " is installed for " + b
	}
	if len(w.driven[b]) == 0 {
		return "the lane tests logged no dsh they drove"
	}
	for _, d := range w.driven[b] {
		if !strings.HasSuffix(d, "sha256="+sum) {
			return fmt.Sprintf("the lane tests drove %q, not only the installed candidate (sha256=%s)", w.driven[b], sum)
		}
	}
	return ""
}

// clauseVerdict is "" when clause c holds on backend b, else why not.
func (w *ftwWorld) clauseVerdict(b string, c ftwClause) string {
	if c.text == ftwCandidateClause {
		return w.candidateVerdict(b)
	}
	if c.text == ftwSessionClause {
		return w.unready[b]
	}
	var why []string
	if c.needs != "" {
		if v := w.probe(b, c.needs); v != "" {
			why = append(why, c.needs+": "+v)
		}
	}
	if c.test != "" {
		if v, ran := w.verdicts[b][c.test]; !ran {
			why = append(why, c.test+" did not run")
		} else if v != "" {
			why = append(why, c.test+": "+v)
		} else if c.checked != "" {
			if v := ftwBudgetVerdict(w.outs[b][c.test], c.checked); v != "" {
				why = append(why, c.test+": "+v)
			}
		}
	} else if !c.env {
		why = append(why, "no test in this tree asserts it")
	}
	return strings.Join(why, "; ")
}

// session readies the work session on every backend: the signed-in model
// route (the preflight's own probe), a subagent and a workflow on the
// installed candidate (ftwSessionWork), and a job, which only the testhook
// build can start (ftwSessionTest). It writes each backend's record and keeps
// every missing part as that backend's ftwSessionClause verdict, so the rows
// of 48.14 and 48.15 still run and each records the session it lacked.
func (w *ftwWorld) session() error {
	w.unready = map[string]string{}
	hooked, cand := map[string][]string{}, map[string][]string{}
	for _, b := range w.backends {
		hooked[b], cand[b] = []string{ftwSessionTest}, []string{ftwSessionWork}
	}
	if err := w.twins(cand, true); err != nil {
		return err
	}
	if err := w.twins(hooked, false); err != nil {
		return err
	}
	var missing []string
	for _, b := range w.backends {
		var lacks []string
		parts := []struct{ what, why string }{
			{"model route: " + ftwNeedClaude, w.probe(b, ftwNeedClaude)},
			{"the installed candidate drives the session", w.candidateVerdict(b)},
			{"subagents and a workflow on the candidate: " + ftwSessionWork, w.verdicts[b][ftwSessionWork]},
			{"jobs on the testhook build (the release ships no job starter): " + ftwSessionTest, w.verdicts[b][ftwSessionTest]},
		}
		for _, p := range parts {
			w.lines[b] = append(w.lines[b], "session: "+p.what+": "+cmp.Or(p.why, "pass"))
			if p.why != "" {
				missing = append(missing, b+": "+p.what+": "+p.why)
				lacks = append(lacks, p.what+": "+p.why)
			}
		}
		w.unready[b] = strings.Join(lacks, "; ")
	}
	if err := w.writeRecords("session"); err != nil {
		return err
	}
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "the work session is not ready (records %v); each row of the steps records it:\n%s\n", w.records, strings.Join(missing, "\n"))
	}
	return nil
}

// ftwSessionClause is every row's clause, once the work session was readied,
// that the session with subagents, jobs and a workflow is ready on the backend.
const ftwSessionClause = "the work session with subagents, jobs and a workflow is ready"

// rowClauses are ftwRowClauses(r) and, once the work session was readied,
// ftwSessionClause.
func (w *ftwWorld) rowClauses(r acceptance.AcceptanceRow) []ftwClause {
	cs := ftwRowClauses(r)
	if w.unready != nil {
		cs = append([]ftwClause{{text: ftwSessionClause, env: true}}, cs...)
	}
	return cs
}

// runSteps runs, on each backend whose lane has rows of the steps (48.15 then
// runs on Windows alone), every lane test a clause of those rows names, once,
// and writes each backend's record of every row's clauses.
func (w *ftwWorld) runSteps(steps string) error {
	tests := map[string][]string{}
	for _, step := range ftwSplit(steps) {
		for _, b := range w.backends {
			rows, err := ftwRows(ftwRowLane(b), step)
			if err != nil {
				return err
			}
			for _, r := range rows {
				if _, ok := ftwClauses[r.ID]; !ok {
					return fmt.Errorf("%s has no clauses", r.ID)
				}
				w.rowsOn[b] = append(w.rowsOn[b], r.ID)
				for _, c := range w.rowClauses(r) {
					if _, ran := w.verdicts[b][c.test]; c.test != "" && !ran && !slices.Contains(tests[b], c.test) {
						tests[b] = append(tests[b], c.test)
					}
				}
			}
		}
	}
	if err := w.twins(tests, true); err != nil {
		return err
	}
	for _, step := range ftwSplit(steps) {
		for _, b := range w.backends {
			rows, _ := ftwRows(ftwRowLane(b), step)
			for _, r := range rows {
				var lines []string
				unmet := 0
				for i, c := range w.rowClauses(r) {
					v := w.clauseVerdict(b, c)
					if v != "" {
						unmet++
					}
					lines = append(lines, fmt.Sprintf("  clause %d: %s [%s]: %s", i+1, c.text, cmp.Or(c.test, c.needs, "-"), cmp.Or(v, "pass")))
				}
				verdict := "pass"
				if unmet > 0 {
					verdict = fmt.Sprintf("fail (%d of %d clauses unmet)", unmet, len(lines))
				}
				w.lines[b] = append(w.lines[b], "row: "+r.ID+": "+verdict)
				w.lines[b] = append(w.lines[b], lines...)
			}
		}
	}
	return w.writeRecords(steps)
}

// writeRecords writes one record per backend to the evidence directory: the
// commit and tree, the installed candidate of its platform, every dsh the lane
// tests drove there, the browsers, the probes, the session and row lines, the
// unit outputs, the exit and its SHA-256.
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
		fmt.Fprintf(&s, "command: go test -tags scenario %s... (DH-S-48 rows by clause, %s)\ncommit: %s\ntree: %s\nbackend: %s (%s)\n", ftwWebPkg, steps, head, tree, b, ftwPlatform(b))
		for _, l := range status {
			fmt.Fprintf(&s, "status: %s\n", l)
		}
		fmt.Fprintf(&s, "%s\nbrowser: %s\n", w.candidateLine(b), w.browser)
		for _, d := range w.driven[b] {
			fmt.Fprintf(&s, "driven: %s\n", d)
		}
		for _, d := range w.hooked[b] {
			fmt.Fprintf(&s, "driven (testhook build, the session's jobs): %s\n", d)
		}
		exit := 0
		for _, l := range w.lines[b] {
			if strings.HasPrefix(l, "row: ") && !strings.HasSuffix(l, ": pass") || strings.HasPrefix(l, "session: ") && !strings.HasSuffix(l, ": pass") {
				exit = 1
			}
			s.WriteString(l + "\n")
		}
		for _, u := range w.units[b] {
			s.WriteString(u + "\n")
		}
		fmt.Fprintf(&s, "exit: %d\n", exit)
		path := filepath.Join(dir, ftwStage+"-rows-"+b+"-"+strings.ReplaceAll(steps, ",", "_")+"-"+stamp+".txt")
		if err := os.WriteFile(path, []byte(s.String()+"sha256: "+rcpSum([]byte(s.String()))+"\n"), 0o644); err != nil {
			return err
		}
		psLogf("DH-S-48 record of the %s backend: %s", b, path)
		w.records[b] = path
	}
	return nil
}

// everyRowPasses reads back each backend's record: every row of the steps on
// that backend's lane, and only those, records pass, and it exits 0. A failure
// names each failed row with its unmet clauses.
func (w *ftwWorld) everyRowPasses() error {
	if len(w.records) != len(w.backends) || len(w.backends) < 2 {
		return fmt.Errorf("records %v for the backends %v: DH-S-48 needs Windows and Linux", w.records, w.backends)
	}
	var errs []string
	for _, b := range w.backends {
		data, err := os.ReadFile(w.records[b])
		if err != nil {
			return err
		}
		rec := string(data)
		var got, failed []string
		lines := strings.Split(rec, "\n")
		for i, l := range lines {
			id, verdict, ok := strings.Cut(strings.TrimPrefix(l, "row: "), ": ")
			if !ok || !strings.HasPrefix(l, "row: ") {
				continue
			}
			got = append(got, id)
			if verdict != "pass" {
				failed = append(failed, l)
				for _, c := range lines[i+1:] {
					if !strings.HasPrefix(c, "  clause ") {
						break
					}
					if !strings.HasSuffix(c, ": pass") {
						failed = append(failed, c)
					}
				}
			}
		}
		switch {
		case len(got) == 0 || !slices.Equal(got, w.rowsOn[b]):
			errs = append(errs, fmt.Sprintf("%s records the rows %q, want %q", w.records[b], got, w.rowsOn[b]))
		case len(failed) > 0:
			errs = append(errs, fmt.Sprintf("%s (%s):\n%s", b, w.records[b], strings.Join(failed, "\n")))
		case !strings.Contains(rec, "\nexit: 0\nsha256: "):
			errs = append(errs, w.records[b]+" does not exit 0")
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "\n\n"))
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
		for _, d := range []string{rcpGateDir, rcpReleaseDir, ftwInstallDir, ftwLinuxDir} {
			if d != "" {
				os.RemoveAll(d)
			}
		}
		rcpGateOnce, rcpGateDir, rcpGateBin, rcpGateErr = sync.Once{}, "", "", nil
		rcpReleaseOnce, rcpReleaseDir, rcpReleaseErr = sync.Once{}, "", nil
		ftwInstallOnce, ftwInstallDir, ftwInstallErr = sync.Once{}, "", nil
		ftwLinuxOnce, ftwLinuxDir, ftwLinuxBin, ftwLinuxErr = sync.Once{}, "", "", nil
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

// TestFTWLinuxControllerIsRefusedUpFront holds that a Linux controller, whose
// backends (linux and win-ssh) get no candidate, LibreOffice or lane
// environment, is refused before any install instead of recording rows that
// fail by construction.
func TestFTWLinuxControllerIsRefusedUpFront(t *testing.T) {
	if err := ftwController("linux"); err == nil || !strings.Contains(err.Error(), "run them from Windows") {
		t.Fatalf("ftwController(linux) = %v, want a refusal naming Windows", err)
	}
	if err := ftwController("windows"); err != nil {
		t.Fatalf("ftwController(windows) = %v, want nil", err)
	}
}

// TestFTWBudgetClauseNeedsACheckedRun holds that a budget clause of
// DH-E-WEBAPP-6 and DH-E-UICONV-7 is met only by a passing run checked
// against the committed budgets: a run that only calibrated them, or one that
// reports neither, leaves the clause unmet.
func TestFTWBudgetClauseNeedsACheckedRun(t *testing.T) {
	want := map[string]bool{ftwSpeedBudgets: false, ftwLongBudgets: false, ftwReasoningBudgets: false}
	for id, cs := range ftwClauses {
		for _, c := range cs {
			if c.checked == "" {
				continue
			}
			want[c.checked] = true
			for _, tc := range []struct {
				out        string
				unit, pass bool
			}{
				{"=== RUN   " + c.test + "\n    " + c.checked + " budgets: calibrated (run local-1) on {Label:unlabelled}\n--- PASS: " + c.test + " (1.00s)\n", true, false},
				{"--- PASS: " + c.test + " (1.00s)\n", true, false},
				{"    " + c.checked + "-other budgets: checked against run local-0 (x)\n--- PASS: " + c.test + " (1.00s)\n", true, false},
				{"    " + c.checked + " budgets: checked against run local-1 (x)\n--- FAIL: " + c.test + " (1.00s)\n", false, false},
				{"    " + c.checked + " budgets: checked against run local-1 (x)\n--- PASS: " + c.test + " (1.00s)\n", true, true},
			} {
				// A fresh world, its maps unmade, records the unit as
				// twins does.
				w := &ftwWorld{}
				w.keep("win", c.test, tjUnitRun{out: tc.out, pass: tc.unit})
				if v := w.clauseVerdict("win", c); (v == "") != tc.pass {
					t.Errorf("%s %q over %q: verdict %q, want met=%t", id, c.text, tc.out, v, tc.pass)
				}
			}
		}
	}
	for s, bound := range want {
		if !bound {
			t.Errorf("no clause requires a checked %s run", s)
		}
	}
}
