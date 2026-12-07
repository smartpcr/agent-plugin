//go:build e2e

package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// The harness:DSH-M4 Stage 10.1 suite (release candidate acceptance preflight). Every
// scenario drives the real harness-gate binary built from this checkout:
//
//   - "Entry refuses an unbuilt stage" runs "harness-gate entry --story harness:DSH-M4
//     --stage DH-S-48 --scored" over a scratch git repository of evidence records
//     (in-process proof: fixture records, no service);
//   - "Candidate checksum matches" and "A tampered candidate does not match"
//     (@setup-lab-release-candidate; service:windows-host, or service:linux-wsl on
//     Linux) run "harness-gate rc-preflight --lane win|wsl" on the candidate of this
//     host's platform downloaded with "gh release download" from the published
//     release DSH_RELEASE_TAG names. They are selected only there; elsewhere they are
//     deselected and logged as skipped, so they never report passed. They pass the
//     lane's provided-service inputs (rcpProvidedInputs) through to rc-preflight and
//     require every preflight row to pass, so the passing run exits 0 and the tampered
//     run's exit 1 comes from the checksum alone; when an input is unset they are
//     pending, which the strict suite reports as a failure, never a pass. On the win
//     lane the passing run also installs on the clean VM; the directory it made there
//     is removed afterwards (rcpWorld.cleanVMDir);
//   - the "Local stand-in ..." scenarios (in-process proof, not release acceptance)
//     run the same rc-preflight steps on an ephemeral release: the real dsh of
//     src/harness built with the release ldflags, packed as
//     dsh_<version>_<goos>_<goarch>.zip|.tar.gz with a dsh_checksums.txt written from
//     that archive, served from a loopback HTTP server under the GitHub release
//     download path and downloaded from it. They withhold the provided-service inputs,
//     so the lane's chromium, firefox and clean-vm preflights fail by construction and
//     rc-preflight exits 1 in both; every row it prints is asserted (rcpWorld.wantRows),
//     and only the release-candidate row tells the two stand-ins apart.

// rcpReleaseTagEnv names the published release whose candidate the
// @setup-lab-release-candidate scenarios download.
const rcpReleaseTagEnv = "DSH_RELEASE_TAG"

// rcpReleaseRepo is the repository whose releases rcpGHDownload reads, named
// explicitly so the download does not depend on the checkout's git remotes.
const rcpReleaseRepo = "smartpcr/agent-plugin"

// rcpGHTimeout bounds one "gh release download" so a stalled network fails the
// scenario with a message instead of hanging until go test's global timeout.
const rcpGHTimeout = 5 * time.Minute

// rcpLabTag classifies the release-candidate acceptance scenarios as lab setups: they
// are selected only on a provided Windows host or WSL machine with DSH_RELEASE_TAG set.
const rcpLabTag = "@setup-lab-release-candidate"

// rcpVenueMissing names what this machine lacks to run the @setup-lab-release-candidate
// scenarios; empty selects them.
func rcpVenueMissing() []string {
	var missing []string
	if _, err := rcpLane(); err != nil {
		missing = append(missing, "a Windows host or WSL machine (GOOS is "+runtime.GOOS+")")
	}
	if strings.TrimSpace(os.Getenv(rcpReleaseTagEnv)) == "" {
		missing = append(missing, rcpReleaseTagEnv+" (no published 46.4 release named)")
	}
	return missing
}

// rcpVersion is the version of the local stand-in candidate.
const rcpVersion = "0.0.0-e2e.48"

const rcpStory = "harness:DSH-M4"

// rcpGoldenS39 is the closed DH-S-39 golden record whose run commits are rewritten to
// the scratch repository's base commit.
var rcpGoldenS39 = filepath.Join("closure", "testdata", "dhs39_closure", "closed", "DH-S-39.md")

const rcpGoldenCommit = "0123abcd"

var (
	rcpGateOnce sync.Once
	rcpGateDir  string
	rcpGateBin  string
	rcpGateErr  error

	rcpReleaseOnce sync.Once
	rcpReleaseDir  string // the ephemeral release's assets
	rcpReleaseErr  error
)

func rcpExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// rcpModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M4.
func rcpModuleRoot() (string, error) {
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(mod, "rcpreflight.go")); err != nil {
		return "", fmt.Errorf("%s is not tools/harness-gate: %w", mod, err)
	}
	return mod, nil
}

func rcpRepoRoot() (string, error) {
	mod, err := rcpModuleRoot()
	if err != nil {
		return "", err
	}
	root := filepath.Join(mod, "..", "..")
	if _, err := os.Stat(filepath.Join(root, "src", "harness", "cmd", "dsh", "main.go")); err != nil {
		return "", fmt.Errorf("%s is not the repository root: %w", root, err)
	}
	return filepath.Abs(root)
}

// rcpProvidedInputs are the variables naming lane's provided services that the
// DH-S-48 preflights probe: the pinned Chrome for Testing and Firefox (E5) and, on
// the win lane, the clean Windows VM's OpenSSH alias (E7).
func rcpProvidedInputs(lane string) []string {
	in := []string{acceptance.BrowserEnv, acceptance.FirefoxEnv}
	if lane == "win" {
		in = append(in, acceptance.CleanVMWinEnv)
	}
	return in
}

// rcpLabEnv is this process's environment without the Go settings a child build must
// not inherit, plus extra. The @setup-lab-release-candidate scenarios run rc-preflight
// in it, so the lane's provided-service inputs reach the preflights.
func rcpLabEnv(extra ...string) []string {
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

// rcpEnv is rcpLabEnv without the provided-service inputs of either lane, so the
// builds, the entry check, the stand-ins and the installed dsh never reach a browser
// or the clean VM, and the stand-ins' preflight rows do not depend on this host.
func rcpEnv(extra ...string) []string {
	withheld := rcpProvidedInputs("win")
	env := slices.DeleteFunc(rcpLabEnv(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(withheld, func(w string) bool { return strings.EqualFold(k, w) })
	})
	return append(env, extra...)
}

func rcpGoBuild(dir string, args ...string) error {
	cmd := exec.Command("go", append([]string{"build"}, args...)...)
	cmd.Dir = dir
	cmd.Env = rcpEnv("GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build %q in %s: %v\n%s", args, dir, err, out)
	}
	return nil
}

// rcpGate builds harness-gate from this checkout once.
func rcpGate() (string, error) {
	rcpGateOnce.Do(func() {
		mod, err := rcpModuleRoot()
		if err != nil {
			rcpGateErr = err
			return
		}
		if rcpGateDir, err = os.MkdirTemp("", "harness-gate-e2e-s48-"); err != nil {
			rcpGateErr = err
			return
		}
		rcpGateBin = filepath.Join(rcpGateDir, rcpExe("harness-gate"))
		rcpGateErr = rcpGoBuild(mod, "-o", rcpGateBin, ".")
	})
	return rcpGateBin, rcpGateErr
}

// rcpRunGate runs harness-gate with args in env and returns its stdout, stderr and
// exit code.
func rcpRunGate(env []string, args ...string) (string, string, int, error) {
	bin, err := rcpGate()
	if err != nil {
		return "", "", 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	case err != nil:
		return "", "", 0, fmt.Errorf("harness-gate %q: %v", args, err)
	}
	return stdout.String(), stderr.String(), 0, nil
}

func rcpSum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func rcpPlatform() string { return runtime.GOOS + "/" + runtime.GOARCH }

// rcpLane is the rc-preflight lane of this host: win on the Windows host, wsl on Linux.
func rcpLane() (string, error) {
	switch runtime.GOOS {
	case "windows":
		return "win", nil
	case "linux":
		return "wsl", nil
	}
	return "", fmt.Errorf("rc-preflight has no lane for %s: DH-S-48 installs the candidate on the Windows host and under WSL", runtime.GOOS)
}

// rcpIsWSL reports whether this Linux host is WSL, as the linux-wsl preflight decides.
func rcpIsWSL() bool {
	if os.Getenv("WSL_DISTRO_NAME") != "" {
		return true
	}
	v, _ := os.ReadFile("/proc/version")
	return strings.Contains(strings.ToLower(string(v)), "microsoft")
}

// rcpSSH runs command on the clean VM alias as rc-preflight reaches it.
func rcpSSH(alias string, command ...string) (int, error) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err = exec.CommandContext(ctx, ssh, append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", alias}, command...)...).Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

// --- the ephemeral release ---

// rcpPack writes the release archive of this platform holding bin under its release
// name, LICENSE and README.md, as .goreleaser.dsh.yaml packs it.
func rcpPack(path string, bin []byte, extra map[string][]byte) error {
	return rcpPackAs(path, publish.CandidateBinary(rcpPlatform()), bin, extra)
}

// rcpPackAs is rcpPack with bin under name, the release name of its platform.
func rcpPackAs(path, name string, bin []byte, extra map[string][]byte) error {
	files := []struct {
		name string
		data []byte
		mode int64
	}{{name, bin, 0o755}}
	for _, n := range []string{"LICENSE", "README.md"} {
		files = append(files, struct {
			name string
			data []byte
			mode int64
		}{n, extra[n], 0o644})
	}
	var buf bytes.Buffer
	if strings.HasSuffix(path, ".zip") {
		zw := zip.NewWriter(&buf)
		for _, f := range files {
			w, err := zw.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: time.Unix(0, 0).UTC()})
			if err != nil {
				return err
			}
			if _, err := w.Write(f.data); err != nil {
				return err
			}
		}
		if err := zw.Close(); err != nil {
			return err
		}
	} else {
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, f := range files {
			if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0)}); err != nil {
				return err
			}
			if _, err := tw.Write(f.data); err != nil {
				return err
			}
		}
		if err := tw.Close(); err != nil {
			return err
		}
		if err := gz.Close(); err != nil {
			return err
		}
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

// rcpEphemeralRelease builds the ephemeral release once: the real dsh with
// -X main.version=rcpVersion, its archive and dsh_checksums.txt.
func rcpEphemeralRelease() (string, error) {
	rcpReleaseOnce.Do(func() {
		root, err := rcpRepoRoot()
		if err != nil {
			rcpReleaseErr = err
			return
		}
		if rcpReleaseDir, err = os.MkdirTemp("", "dsh-e2e-release-"); err != nil {
			rcpReleaseErr = err
			return
		}
		build := filepath.Join(rcpReleaseDir, "build")
		bin := filepath.Join(build, publish.CandidateBinary(rcpPlatform()))
		if err := rcpGoBuild(filepath.Join(root, "src", "harness"), "-trimpath", "-ldflags", "-s -w -X main.version="+rcpVersion, "-o", bin, "./cmd/dsh"); err != nil {
			rcpReleaseErr = err
			return
		}
		exe, err := os.ReadFile(bin)
		if err != nil {
			rcpReleaseErr = err
			return
		}
		extra := map[string][]byte{}
		for name, rel := range map[string]string{"LICENSE": "LICENSE", "README.md": filepath.Join("src", "harness", "README.md")} {
			if extra[name], err = os.ReadFile(filepath.Join(root, rel)); err != nil {
				rcpReleaseErr = err
				return
			}
		}
		assets := filepath.Join(rcpReleaseDir, "assets")
		if err := os.MkdirAll(assets, 0o755); err != nil {
			rcpReleaseErr = err
			return
		}
		archive := publish.CandidateArchive(rcpVersion, rcpPlatform())
		if err := rcpPack(filepath.Join(assets, archive), exe, extra); err != nil {
			rcpReleaseErr = err
			return
		}
		data, err := os.ReadFile(filepath.Join(assets, archive))
		if err != nil {
			rcpReleaseErr = err
			return
		}
		sums := fmt.Sprintf("%s  %s\n", rcpSum(data), archive)
		rcpReleaseErr = os.WriteFile(filepath.Join(assets, publish.ReleaseChecksumFile), []byte(sums), 0o644)
	})
	if rcpReleaseErr != nil {
		return "", rcpReleaseErr
	}
	return filepath.Join(rcpReleaseDir, "assets"), nil
}

// rcpServeAndDownload serves the assets of dir from a loopback server under the GitHub
// release download path of tag and downloads names from it into dest.
func rcpServeAndDownload(dir, tag, dest string, names ...string) error {
	prefix := "/smartpcr/agent-plugin/releases/download/" + tag + "/"
	mux := http.NewServeMux()
	mux.Handle(prefix, http.StripPrefix(prefix, http.FileServer(http.Dir(dir))))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, n := range names {
		resp, err := srv.Client().Get(srv.URL + prefix + n)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %s%s: %s", prefix, n, resp.Status)
		}
		if err := os.WriteFile(filepath.Join(dest, n), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// rcpGHDownload downloads names of the published release tag of rcpReleaseRepo
// with gh, non-interactively and within rcpGHTimeout.
func rcpGHDownload(tag, dest string, names ...string) error {
	root, err := rcpRepoRoot()
	if err != nil {
		return err
	}
	args := []string{"release", "download", tag, "--repo", rcpReleaseRepo, "--dir", dest}
	for _, n := range names {
		args = append(args, "--pattern", n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), rcpGHTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("gh %q: timed out after %s: %s", args, rcpGHTimeout, out)
	}
	if err != nil {
		return fmt.Errorf("gh %q: %v: %s", args, err, out)
	}
	return nil
}

// rcpArchiveEntry reads the top-level file name from a .zip or .tar.gz archive.
func rcpArchiveEntry(path, name string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}
		f, err := zr.Open(name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return io.ReadAll(f)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err != nil {
			return nil, fmt.Errorf("%s holds no %s: %v", filepath.Base(path), name, err)
		}
		if h.Typeflag == tar.TypeReg && h.Name == name {
			return io.ReadAll(tr)
		}
	}
}

// --- the scenario world ---

type rcpWorld struct {
	tmp []string

	// Entry refuses an unbuilt stage
	scratch    string
	entryOut   string
	entryErr   string
	entryExit  int
	inProcess  []string
	scratchSHA string

	// Candidate checksum matches
	lane      string
	tag       string
	version   string
	source    string
	downloads string
	archive   string // path of the downloaded archive
	checksums string // path of the downloaded dsh_checksums.txt
	listed    string // the archive's digest in the checksums file
	tampered  string // the digest of the changed archive
	installed string
	rcOut     string
	rcErr     string
	rcExit    int
	// lab is set for the @setup-lab-release-candidate scenarios: rc-preflight runs in
	// rcpLabEnv with the lane's provided-service inputs.
	lab bool
	// cleanVMDir is the clean VM's install directory this scenario made, removed
	// after it ("" when it made none or the directory was already there).
	cleanVMDir string
}

func (w *rcpWorld) tempDir(pattern string) (string, error) {
	d, err := os.MkdirTemp("", pattern)
	if err == nil {
		w.tmp = append(w.tmp, d)
	}
	return d, err
}

// --- Scenario: Entry refuses an unbuilt stage ---

func (w *rcpWorld) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", w.scratch, "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (w *rcpWorld) writeScratch(rel, body string) error {
	p := filepath.Join(w.scratch, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(body), 0o644)
}

func (w *rcpWorld) writeRecord(stage, status string) error {
	story, ok := closure.StageStory(stage)
	if !ok {
		return fmt.Errorf("%s has no story", stage)
	}
	return w.writeScratch(closure.RecordPath(story, stage), "# "+stage+" evidence\n\nClosure status: "+status+"\n")
}

// evidenceSetWithout45 writes a scratch git repository holding the acceptance index,
// a closed record for each of DH-S-40..DH-S-47 but DH-S-45 (whose record is open),
// a closed DH-S-22 record, and the golden closed DH-S-39 ClosureRecord rewritten to
// cite the repository's base commit, so ReadStageStates' M4-C-12 reopen check reads
// real history.
func (w *rcpWorld) evidenceSetWithout45() error {
	var err error
	if w.scratch, err = w.tempDir("dhs48-entry-"); err != nil {
		return err
	}
	if _, err := w.git("init", "-q"); err != nil {
		return err
	}
	if err := w.writeScratch(acceptance.IndexPath, "built-through: DH-S-11\nstages:\n  DH-S-22: []\n  DH-S-48: []\n"); err != nil {
		return err
	}
	for n := 40; n <= 47; n++ {
		status := "closed"
		if n == 45 {
			status = "open"
		}
		if err := w.writeRecord(fmt.Sprintf("DH-S-%d", n), status); err != nil {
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
	if w.scratchSHA, err = w.git("rev-parse", "--short=12", "HEAD"); err != nil {
		return err
	}
	mod, err := rcpModuleRoot()
	if err != nil {
		return err
	}
	golden, err := os.ReadFile(filepath.Join(mod, rcpGoldenS39))
	if err != nil {
		return err
	}
	src := strings.ReplaceAll(strings.ReplaceAll(string(golden), "\r\n", "\n"), rcpGoldenCommit, w.scratchSHA)
	if err := w.writeScratch(closure.RecordPath(rcpStory, acceptance.S39Stage), src); err != nil {
		return err
	}
	if _, err := w.git("add", "-A"); err != nil {
		return err
	}
	if _, err := w.git("commit", "-q", "-m", "record DH-S-39 closed"); err != nil {
		return err
	}

	// The fixture is what the scenario says: read back through the gate's own
	// ReadStageStates, every requirement but DH-S-45 holds.
	x, err := acceptance.ReadIndex(w.scratch)
	if err != nil {
		return err
	}
	// An explicit list, not StageEntryNeeds, so the fixture is checked apart from the
	// entry table under test.
	need := []string{"DH-S-22", acceptance.S39Stage}
	for n := 40; n <= 47; n++ {
		need = append(need, fmt.Sprintf("DH-S-%d", n))
	}
	states, err := closure.ReadStageStates(w.scratch, x, need)
	if err != nil {
		return err
	}
	for n := 40; n <= 47; n++ {
		s := fmt.Sprintf("DH-S-%d", n)
		if got := states[s].Built; got != (n != 45) {
			return fmt.Errorf("fixture: %s built = %v, want %v (%+v)", s, got, n != 45, states[s])
		}
	}
	for _, s := range []string{acceptance.S39Stage, "DH-S-22"} {
		if !states[s].Closed {
			return fmt.Errorf("fixture: %s is not closed: %+v", s, states[s])
		}
	}
	return nil
}

func (w *rcpWorld) runEntry() error {
	var err error
	w.entryOut, w.entryErr, w.entryExit, err = rcpRunGate(rcpEnv(), "entry", "--story", rcpStory, "--stage", "DH-S-48", "--scored", "--root", w.scratch)
	if err != nil {
		return err
	}
	w.inProcess, err = closure.CheckStageEntryAt(w.scratch, "DH-S-48", true, "")
	return err
}

// blockers are the "  - " lines of the entry check's refusal.
func (w *rcpWorld) blockers() []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(w.entryOut, "\r\n", "\n"), "\n") {
		if b, ok := strings.CutPrefix(l, "  - "); ok {
			out = append(out, b)
		}
	}
	return out
}

func (w *rcpWorld) failsNaming45() error {
	if w.entryExit != 1 {
		return fmt.Errorf("harness-gate entry exited %d, want 1 (refused)\nstdout:\n%s\nstderr:\n%s", w.entryExit, w.entryOut, w.entryErr)
	}
	if !strings.Contains(w.entryOut, "scored run of DH-S-48 refused") {
		return fmt.Errorf("output does not refuse the scored DH-S-48 run:\n%s", w.entryOut)
	}
	const want = "DH-S-48: entry needs DH-S-45 built; it is not"
	if !slices.Contains(w.blockers(), want) {
		return fmt.Errorf("blockers %q do not include %q", w.blockers(), want)
	}
	return nil
}

func (w *rcpWorld) only45() error {
	got := w.blockers()
	if want := []string{"DH-S-48: entry needs DH-S-45 built; it is not"}; !slices.Equal(got, want) {
		return fmt.Errorf("blockers %q, want only %q", got, want)
	}
	if !slices.Equal(got, w.inProcess) {
		return fmt.Errorf("harness-gate entry printed %q; closure.CheckStageEntryAt over the same records returns %q", got, w.inProcess)
	}
	return nil
}

func (w *rcpWorld) admittedOnce45Built() error {
	if err := w.writeRecord("DH-S-45", "closed"); err != nil {
		return err
	}
	if _, err := w.git("commit", "-q", "-am", "DH-S-45 built"); err != nil {
		return err
	}
	if err := w.runEntry(); err != nil {
		return err
	}
	if w.entryExit != 0 || !strings.Contains(w.entryOut, "scored run of DH-S-48 admitted") {
		return fmt.Errorf("with DH-S-45 built, harness-gate entry exited %d, want 0 (admitted)\nstdout:\n%s\nstderr:\n%s", w.entryExit, w.entryOut, w.entryErr)
	}
	if len(w.inProcess) != 0 {
		return fmt.Errorf("closure.CheckStageEntryAt still refuses: %q", w.inProcess)
	}
	return nil
}

// --- Scenarios: Candidate checksum matches / A tampered candidate does not match ---

// laneHasProvidedInputs holds a release-candidate acceptance scenario pending while
// a provided-service input of this host's lane is unset: its preflight would fail
// and rc-preflight exit 1, so the scenario could neither pass nor show that the
// checksum decides the exit. Pending fails the strict suite, so it stays open.
func (w *rcpWorld) laneHasProvidedInputs() error {
	lane, err := rcpLane()
	if err != nil {
		return err
	}
	var missing []string
	for _, k := range rcpProvidedInputs(lane) {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		msg := fmt.Sprintf("pending: the %s lane's DH-S-48 preflight inputs %s are not set, so this release-candidate acceptance scenario stays open", lane, strings.Join(missing, ", "))
		fmt.Printf("    [%s]\n", msg)
		return fmt.Errorf("%s: %w", msg, godog.ErrPending)
	}
	return nil
}

// downloadedCandidate downloads the published release's candidate with gh. The
// @setup-lab-release-candidate scenarios are only selected on the venue, so a missing
// DSH_RELEASE_TAG here fails rather than falls back to a stand-in.
func (w *rcpWorld) downloadedCandidate(checksumFile string) error {
	w.lab = true
	if err := w.prepareDownload(checksumFile); err != nil {
		return err
	}
	tag := strings.TrimSpace(os.Getenv(rcpReleaseTagEnv))
	if tag == "" {
		return fmt.Errorf("%s is unset: the release-candidate acceptance scenarios need a published release", rcpReleaseTagEnv)
	}
	w.tag, w.version, w.source = tag, strings.TrimPrefix(tag, "v"), "gh release download "+tag
	if err := rcpGHDownload(tag, w.downloads, checksumFile, publish.CandidateArchive(w.version, rcpPlatform())); err != nil {
		return err
	}
	return w.readCandidate(checksumFile)
}

// --- Local stand-ins (in-process proof, not release acceptance) ---

// standInCandidate downloads the ephemeral release built from this checkout from a
// loopback server. Its checksums file is written from the same archive.
func (w *rcpWorld) standInCandidate(checksumFile string) error {
	if err := w.prepareDownload(checksumFile); err != nil {
		return err
	}
	dir, err := rcpEphemeralRelease()
	if err != nil {
		return err
	}
	w.tag, w.version = publish.Tag(rcpVersion), rcpVersion
	if err := rcpServeAndDownload(dir, w.tag, w.downloads, checksumFile, publish.CandidateArchive(w.version, rcpPlatform())); err != nil {
		return err
	}
	w.source = "local stand-in " + w.tag + " built from this checkout and served on loopback (not release acceptance)"
	return w.readCandidate(checksumFile)
}

func (w *rcpWorld) prepareDownload(checksumFile string) error {
	if checksumFile != publish.ReleaseChecksumFile {
		return fmt.Errorf("the release checksums file is %s, not %s", publish.ReleaseChecksumFile, checksumFile)
	}
	var err error
	if w.lane, err = rcpLane(); err != nil {
		return err
	}
	w.downloads, err = w.tempDir("dsh-rc-download-")
	return err
}

// readCandidate checks the downloaded archive and checksums file and reads the
// archive's listed digest.
func (w *rcpWorld) readCandidate(checksumFile string) error {
	w.archive = filepath.Join(w.downloads, publish.CandidateArchive(w.version, rcpPlatform()))
	w.checksums = filepath.Join(w.downloads, checksumFile)
	for _, p := range []string{w.archive, w.checksums} {
		if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
			return fmt.Errorf("download of %s is missing or empty: %v", filepath.Base(p), err)
		}
	}
	data, err := os.ReadFile(w.checksums)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if f := strings.Fields(l); len(f) == 2 && strings.TrimPrefix(f[1], "*") == filepath.Base(w.archive) {
			w.listed = strings.ToLower(f[0])
		}
	}
	if w.listed == "" {
		return fmt.Errorf("%s does not list %s", checksumFile, filepath.Base(w.archive))
	}
	fmt.Printf("    [candidate %s for %s from %s]\n", filepath.Base(w.archive), rcpPlatform(), w.source)
	return nil
}

func (w *rcpWorld) tamperArchive() error {
	data, err := os.ReadFile(w.archive)
	if err != nil {
		return err
	}
	data[len(data)/2] ^= 0xff
	w.tampered = rcpSum(data)
	if w.tampered == w.listed {
		return fmt.Errorf("the changed archive still has the listed SHA-256 %s", w.listed)
	}
	return os.WriteFile(w.archive, data, 0o644)
}

func (w *rcpWorld) runRCPreflight() error {
	var err error
	if w.installed, err = w.tempDir("dsh-rc-install-"); err != nil {
		return err
	}
	env := rcpEnv()
	vmDir, vmNew := "", false
	if w.lab {
		env = rcpLabEnv()
		if w.lane == "win" && w.tampered == "" {
			// rc-preflight installs into dsh-rc-<version> on the clean VM; only a
			// directory that is not there yet (cmd's dir exits 1) is this run's to remove.
			vmDir = "dsh-rc-" + w.version
			code, err := rcpSSH(os.Getenv(acceptance.CleanVMWinEnv), "cmd", "/c", "dir", "/b", vmDir)
			vmNew = err == nil && code == 1
		}
	}
	w.rcOut, w.rcErr, w.rcExit, err = rcpRunGate(env, "rc-preflight", "--lane", w.lane, "--version", w.version,
		"--archive", w.archive, "--checksums", w.checksums, "--dir", w.installed)
	if vmNew && strings.Contains(w.rcOut, "release-candidate | clean-vm | pass: ") {
		w.cleanVMDir = vmDir
	}
	return err
}

// removeCleanVMDir removes the clean VM's install directory this scenario made.
func (w *rcpWorld) removeCleanVMDir() error {
	if w.cleanVMDir == "" {
		return nil
	}
	alias := os.Getenv(acceptance.CleanVMWinEnv)
	code, err := rcpSSH(alias, "cmd", "/c", "rmdir", "/s", "/q", w.cleanVMDir)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d", code)
	}
	if err != nil {
		return fmt.Errorf("cleanup: removing %s:%s, which this scenario installed, failed (retained): %v", alias, w.cleanVMDir, err)
	}
	return nil
}

// rcpRowWant is one line rc-preflight must print: text exactly, or text as a prefix
// when the rest is checked by another step or is the probe's own detail. why says
// why a failing row is expected.
type rcpRowWant struct {
	text   string
	prefix bool
	why    string
}

// wantRows is every line rc-preflight must print for this scenario, in order: the
// lane's preflight rows, the macOS rows, then the release-candidate rows.
//
// In the lab every preflight row passes (laneHasProvidedInputs). The stand-ins run
// in rcpEnv, so chromium, firefox and (win) clean-vm fail for their unset inputs,
// the clean VM install is not attempted, and rc-preflight exits 1 whatever the
// candidate; the release-candidate row of the lane is what tells them apart.
func (w *rcpWorld) wantRows() ([]rcpRowWant, int) {
	const withheld = "the stand-in withholds the lane's provided-service inputs"
	lane, passed := w.lane, w.tampered == ""
	var rows []rcpRowWant
	switch {
	case lane == "win":
		rows = append(rows, rcpRowWant{text: "windows-host | win | pass"})
	case w.lab || rcpIsWSL():
		rows = append(rows, rcpRowWant{text: "linux-wsl | wsl | pass"})
	default:
		rows = append(rows, rcpRowWant{text: "linux-wsl | wsl | fail (preflight: linux-wsl): this Linux host is not WSL", prefix: true, why: "the stand-in runs on any Linux; this one is not WSL"})
	}
	provided := []struct{ service, env string }{{"chromium", acceptance.BrowserEnv}, {"firefox", acceptance.FirefoxEnv}}
	if lane == "win" {
		provided = append(provided, struct{ service, env string }{"clean-vm", acceptance.CleanVMWinEnv})
	}
	for _, p := range provided {
		if w.lab {
			rows = append(rows, rcpRowWant{text: p.service + " | " + lane + " | pass"})
		} else {
			rows = append(rows, rcpRowWant{text: fmt.Sprintf("%s | %s | fail (preflight: %s): %s is not set", p.service, lane, p.service, p.env), prefix: true, why: withheld})
		}
	}
	rows = append(rows,
		rcpRowWant{text: "safari | - | not run (macos-return-stage)"},
		rcpRowWant{text: "macos-host | - | not run (macos-return-stage)"})
	if passed {
		rows = append(rows, rcpRowWant{text: "release-candidate | " + lane + " | pass: ", prefix: true})
	} else {
		rows = append(rows, rcpRowWant{text: "release-candidate | " + lane + " | fail (preflight: release-candidate): ", prefix: true, why: "one byte of the archive was changed"})
	}
	if lane == "win" {
		switch {
		case !passed:
			rows = append(rows, rcpRowWant{text: "release-candidate | clean-vm | fail (preflight: release-candidate): not installed, the candidate failed on this machine", why: "the candidate failed its checksum on this machine"})
		case w.lab:
			rows = append(rows, rcpRowWant{text: fmt.Sprintf("release-candidate | clean-vm | pass: %s sha256=%s version=%s installed=%s:dsh-rc-%s\\%s exe-sha256=",
				filepath.Base(w.archive), w.listed, w.version, os.Getenv(acceptance.CleanVMWinEnv), w.version, publish.CandidateBinary(rcpPlatform())), prefix: true})
		default:
			rows = append(rows, rcpRowWant{text: "release-candidate | clean-vm | fail (preflight: clean-vm): not installed, the clean VM's preflight failed", why: withheld})
		}
	}
	exit := 1
	if w.lab && passed {
		exit = 0
	}
	return rows, exit
}

// everyRow checks every line rc-preflight printed and its exit status against
// wantRows. lab and exit are what the step claims, checked against the scenario.
func (w *rcpWorld) everyRow(lab bool, exit int) error {
	want, wantExit := w.wantRows()
	if w.lab != lab || wantExit != exit {
		return fmt.Errorf("the step claims lab=%v exit %d; this scenario is lab=%v and expects exit %d", lab, exit, w.lab, wantExit)
	}
	got := strings.Split(strings.TrimRight(strings.ReplaceAll(w.rcOut, "\r\n", "\n"), "\n"), "\n")
	var bad []string
	for i := range max(len(got), len(want)) {
		switch {
		case i >= len(got):
			bad = append(bad, fmt.Sprintf("row %d missing, want %q", i+1, want[i].text))
		case i >= len(want):
			bad = append(bad, fmt.Sprintf("row %d %q is not expected", i+1, got[i]))
		case want[i].prefix && !strings.HasPrefix(got[i], want[i].text), !want[i].prefix && got[i] != want[i].text:
			bad = append(bad, fmt.Sprintf("row %d %q, want %q", i+1, got[i], want[i].text))
		}
	}
	if w.rcExit != exit {
		bad = append(bad, fmt.Sprintf("rc-preflight exited %d, want %d", w.rcExit, exit))
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s\nstdout:\n%s\nstderr:\n%s", strings.Join(bad, "\n"), w.rcOut, w.rcErr)
	}
	for i, r := range want {
		if r.why != "" {
			fmt.Printf("    [expected failing row %q: %s]\n", got[i], r.why)
		}
	}
	return nil
}

// rcRow is the "release-candidate | <lane> | ..." row of the rc-preflight output.
func (w *rcpWorld) rcRow() (string, error) {
	prefix := "release-candidate | " + w.lane + " | "
	var rows []string
	for _, l := range strings.Split(strings.ReplaceAll(w.rcOut, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, prefix) {
			rows = append(rows, l)
		}
	}
	if len(rows) != 1 {
		return "", fmt.Errorf("rc-preflight (exit %d) printed %d %q rows, want 1\nstdout:\n%s\nstderr:\n%s", w.rcExit, len(rows), prefix, w.rcOut, w.rcErr)
	}
	return rows[0], nil
}

func (w *rcpWorld) checksumMatches() error {
	data, err := os.ReadFile(w.archive)
	if err != nil {
		return err
	}
	if got := rcpSum(data); got != w.listed {
		return fmt.Errorf("%s has SHA-256 %s; %s lists %s", filepath.Base(w.archive), got, filepath.Base(w.checksums), w.listed)
	}
	if got, err := publish.VerifyCandidate(w.archive, w.checksums); err != nil || got != w.listed {
		return fmt.Errorf("publish.VerifyCandidate = %q, %v; want %s", got, err, w.listed)
	}
	return nil
}

func (w *rcpWorld) rowPasses() error {
	row, err := w.rcRow()
	if err != nil {
		return err
	}
	bin := filepath.Join(w.installed, publish.CandidateBinary(rcpPlatform()))
	want := fmt.Sprintf("release-candidate | %s | pass: %s sha256=%s version=%s installed=%s", w.lane, filepath.Base(w.archive), w.listed, w.version, bin)
	if row != want {
		return fmt.Errorf("rc-preflight row\n  %q\nwant\n  %q\nstdout:\n%s", row, want, w.rcOut)
	}
	fmt.Printf("    [%s]\n", row)
	return nil
}

func (w *rcpWorld) installedIsArchived() error {
	name := publish.CandidateBinary(rcpPlatform())
	bin := filepath.Join(w.installed, name)
	got, err := os.ReadFile(bin)
	if err != nil {
		return fmt.Errorf("the installed dsh: %w", err)
	}
	want, err := rcpArchiveEntry(w.archive, name)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s (sha256 %s) is not the %s of %s (sha256 %s)", bin, rcpSum(got), name, filepath.Base(w.archive), rcpSum(want))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = rcpEnv()
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("%s --version: %v", bin, err)
	}
	if printed := strings.TrimSpace(string(out)); !strings.HasPrefix(printed, "dsh "+w.version+" (") {
		return fmt.Errorf("%s --version printed %q, want \"dsh %s (...)\"", bin, printed, w.version)
	}
	return nil
}

func (w *rcpWorld) rowFailsNamingDigests() error {
	if w.rcExit != 1 {
		return fmt.Errorf("rc-preflight exited %d, want 1\nstdout:\n%s\nstderr:\n%s", w.rcExit, w.rcOut, w.rcErr)
	}
	row, err := w.rcRow()
	if err != nil {
		return err
	}
	prefix := "release-candidate | " + w.lane + " | fail (preflight: release-candidate): "
	if !strings.HasPrefix(row, prefix) {
		return fmt.Errorf("row %q does not start %q", row, prefix)
	}
	for _, want := range []string{filepath.Base(w.archive) + " has SHA-256 " + w.tampered, filepath.Base(w.checksums) + " lists " + w.listed} {
		if !strings.Contains(row, want) {
			return fmt.Errorf("row %q does not name %q", row, want)
		}
	}
	if err := w.noneInstalled(); err != nil {
		return err
	}
	fmt.Printf("    [%s]\n", row)
	return nil
}

func (w *rcpWorld) noneInstalled() error {
	entries, err := os.ReadDir(w.installed)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return fmt.Errorf("a refused candidate left %q in %s", names, w.installed)
	}
	return nil
}

func InitializeScenario_ui_and_release_candidate_acceptance_release_candidate_acceptance_preflight(ctx *godog.ScenarioContext) {
	w := &rcpWorld{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range w.tmp {
			os.RemoveAll(d)
		}
		if cerr := w.removeCleanVMDir(); cerr != nil {
			fmt.Println("    [" + cerr.Error() + "]")
			if err == nil {
				err = cerr
			}
		}
		return c, err
	})

	ctx.Step(`^an evidence set where DH-S-40 to DH-S-47 are built except DH-S-45, DH-S-39 is closed and DH-S-22 is closed$`, w.evidenceSetWithout45)
	ctx.Step(`^the DH-S-48 entry check runs for a scored run$`, w.runEntry)
	ctx.Step(`^it fails naming DH-S-45$`, w.failsNaming45)
	ctx.Step(`^DH-S-45 is the only stage it refuses$`, w.only45)
	ctx.Step(`^once DH-S-45 is built the same evidence set is admitted$`, w.admittedOnce45Built)

	ctx.Step(`^this host's lane has the inputs of its provided services$`, w.laneHasProvidedInputs)
	ctx.Step(`^the downloaded candidate of this host's platform and the release "([^"]*)"$`, w.downloadedCandidate)
	ctx.Step(`^a local stand-in candidate built from this checkout with its own "([^"]*)"$`, w.standInCandidate)
	ctx.Step(`^one byte of the downloaded archive is changed$`, w.tamperArchive)
	ctx.Step(`^rc-preflight compares the candidate's SHA-256 with the release checksums file$`, w.runRCPreflight)
	ctx.Step(`^the SHA-256 of the downloaded archive matches its line in the release checksums file$`, w.checksumMatches)
	ctx.Step(`^the release-candidate row of this host's lane passes with that SHA-256$`, w.rowPasses)
	ctx.Step(`^the installed dsh is the one the archive carries and prints the candidate's version$`, w.installedIsArchived)
	ctx.Step(`^the release-candidate row of this host's lane fails naming both SHA-256 digests$`, w.rowFailsNamingDigests)
	ctx.Step(`^no dsh is installed$`, w.noneInstalled)
	ctx.Step(`^every row rc-preflight prints passes and it exits 0$`, func() error { return w.everyRow(true, 0) })
	ctx.Step(`^every preflight row passes, so only the release-candidate rows fail and rc-preflight exits 1$`, func() error { return w.everyRow(true, 1) })
	ctx.Step(`^every row rc-preflight prints is the expected one, the provided-service rows failing for their withheld inputs, and it exits 1$`, func() error { return w.everyRow(false, 1) })
}

func TestE2E_ui_and_release_candidate_acceptance_release_candidate_acceptance_preflight(t *testing.T) {
	t.Cleanup(func() {
		if rcpGateDir != "" {
			os.RemoveAll(rcpGateDir)
		}
		if rcpReleaseDir != "" {
			os.RemoveAll(rcpReleaseDir)
		}
	})
	// Off the venue the @setup-lab-release-candidate scenarios are not selected, so
	// they are never reported as passed; the stand-ins do not close them.
	tags := "~" + rcpLabTag
	if missing := rcpVenueMissing(); len(missing) == 0 {
		tags = ""
	} else {
		msg := "Candidate checksum matches skipped: " + rcpLabTag + " runs only on a provided Windows host or WSL machine (service:windows-host, service:linux-wsl) against a published release; missing " + strings.Join(missing, ", ")
		t.Log(msg)
		fmt.Println(msg)
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_ui_and_release_candidate_acceptance_release_candidate_acceptance_preflight,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"ui_and_release_candidate_acceptance_release_candidate_acceptance_preflight.feature"},
			TestingT: t,
			Tags:     tags,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the release candidate acceptance preflight scenarios failed")
	}
}
