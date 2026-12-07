package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// serviceReleaseCandidate is the candidate install row of a DH-S-48 preflight.
const serviceReleaseCandidate = acceptance.ServiceReleaseCandidate

// rcDeps are the seams of rc-preflight: the lane's service probe, the platform the
// candidate is installed for, the runner of the installed dsh (and of ssh and scp
// for the clean VM), the root of the temporary install directory made when --dir
// is not given ("" is os.TempDir), and the environment and PATH lookup that find
// the clean VM's alias and the ssh and scp clients.
type rcDeps struct {
	probe    acceptance.ServiceProbe
	platform string
	run      acceptance.CommandRunner
	tempRoot string
	getenv   func(string) string
	lookPath func(string) (string, error)
}

var rcHost = rcDeps{
	probe:    s48Probe.Check,
	platform: runtime.GOOS + "/" + runtime.GOARCH,
	run:      execRunner(os.Environ()),
	getenv:   os.Getenv,
	lookPath: exec.LookPath,
}

// runRCPreflight is "harness-gate rc-preflight --lane wsl|win --version V
// --archive A --checksums C [--dir D]", the DH-S-48 pre-test bootstrap of one lane
// (implementation-plan Stage 10.1): it runs the lane's preflights
// (acceptance.S48Preflights; the Safari and macOS rows print NotRunMacOS), then
// installs the candidate of the 46.4 release. A and C are that release's archive
// for this platform and its dsh_checksums.txt, as `gh release download
// "$DSH_RELEASE_TAG"` leaves them; the archive's SHA-256 must match C before dsh
// is extracted into D, and the installed `dsh --version` must print V. On the win
// lane the same verified dsh.exe is then installed on the clean Windows VM over
// its DSH_CLEAN_VM_WIN alias (installRCOnCleanVM), so the VM needs neither Go nor
// harness-gate. One line per row; exit 0 when every row passed, 1 when one
// failed, 2 on a usage error.
func runRCPreflight(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return rcPreflight(ctx, args, stdout, stderr, rcHost)
}

func rcPreflight(ctx context.Context, args []string, stdout, stderr io.Writer, d rcDeps) int {
	var lane, version, archive, checksums, dir *string
	if _, ok := subcommandFlags("rc-preflight", args, stderr, func(f *flag.FlagSet) {
		lane = f.String("lane", "", "the lane of this machine: wsl or win (win also installs on the clean VM of "+acceptance.CleanVMWinEnv+")")
		version = f.String("version", "", "the candidate's version, the 46.4 release tag without its v")
		archive = f.String("archive", "", "the release archive of this platform (dsh_<version>_<goos>_<goarch>.tar.gz or .zip)")
		checksums = f.String("checksums", "", "the release's "+publish.ReleaseChecksumFile)
		dir = f.String("dir", "", "where dsh is installed (default: a new temporary directory)")
	}); !ok {
		return 2
	}
	rows, err := acceptance.RunS48Preflights(ctx, *lane, d.probe)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate rc-preflight: %v\n", err)
		return 2
	}
	code := 0
	var cleanVM *acceptance.S48Result
	for i, r := range rows {
		fmt.Fprintln(stdout, r)
		if !r.Preflight.MacOS && r.Err != nil {
			code = 1
		}
		if r.Preflight.Service == acceptance.ServiceCleanVM {
			cleanVM = &rows[i]
		}
	}
	got, line, err := installRC(ctx, d, *version, *archive, *checksums, *dir)
	if err != nil {
		fmt.Fprintf(stdout, "%s | %s | fail (preflight: %s): %v\n", serviceReleaseCandidate, *lane, serviceReleaseCandidate, err)
		if cleanVM != nil {
			fmt.Fprintf(stdout, "%s | %s | fail (preflight: %s): not installed, the candidate failed on this machine\n", serviceReleaseCandidate, acceptance.ServiceCleanVM, serviceReleaseCandidate)
		}
		return 1
	}
	fmt.Fprintf(stdout, "%s | %s | pass: %s\n", serviceReleaseCandidate, *lane, line)
	if cleanVM == nil {
		return code
	}
	if cleanVM.Err != nil {
		fmt.Fprintf(stdout, "%s | %s | fail (preflight: %s): not installed, the clean VM's preflight failed\n", serviceReleaseCandidate, acceptance.ServiceCleanVM, acceptance.ServiceCleanVM)
		return 1
	}
	vmLine, err := installRCOnCleanVM(ctx, d, got, *version)
	if err != nil {
		fmt.Fprintf(stdout, "%s | %s | fail (preflight: %s): %v\n", serviceReleaseCandidate, acceptance.ServiceCleanVM, serviceReleaseCandidate, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s | %s | pass: %s\n", serviceReleaseCandidate, acceptance.ServiceCleanVM, vmLine)
	return code
}

// installRC verifies and installs the candidate, then runs its --version; when
// that prints the version it writes acceptance.CandidateManifest beside dsh (the
// archive, its SHA-256, the version and dsh's own SHA-256), the record a DH-S-48
// release-candidate preflight checks DSH_BIN against. The
// install directory is made absolute so the runner executes the file just
// verified, never a dsh found on PATH; a temporary directory it made itself is
// removed when the install or the version check fails (a caller's --dir is kept).
func installRC(ctx context.Context, d rcDeps, version, archive, checksums, dir string) (_ publish.InstalledCandidate, _ string, err error) {
	switch {
	case version == "" || archive == "" || checksums == "":
		return publish.InstalledCandidate{}, "", fmt.Errorf("--version, --archive and --checksums name the 46.4 release candidate; one is not set")
	case filepath.Base(archive) != publish.CandidateArchive(version, d.platform):
		return publish.InstalledCandidate{}, "", fmt.Errorf("%s is not this machine's archive of %s (want %s)", filepath.Base(archive), version, publish.CandidateArchive(version, d.platform))
	}
	if dir == "" {
		tmp, mkErr := os.MkdirTemp(d.tempRoot, "dsh-rc-")
		if mkErr != nil {
			return publish.InstalledCandidate{}, "", mkErr
		}
		defer func() {
			if err != nil {
				if rmErr := os.RemoveAll(tmp); rmErr != nil {
					err = fmt.Errorf("%w (and removing %s: %v)", err, tmp, rmErr)
				}
			}
		}()
		dir = tmp
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return publish.InstalledCandidate{}, "", err
	}
	// A manifest left by an earlier install must never vouch for this one.
	manifest := filepath.Join(dir, acceptance.CandidateManifest)
	if err = os.Remove(manifest); err != nil && !os.IsNotExist(err) {
		return publish.InstalledCandidate{}, "", err
	}
	got, err := publish.InstallCandidate(archive, checksums, d.platform, dir)
	if err != nil {
		return publish.InstalledCandidate{}, "", err
	}
	out, exit, err := d.run(ctx, got.Binary, "--version")
	switch {
	case err != nil:
		return publish.InstalledCandidate{}, "", fmt.Errorf("%s --version: %v", got.Binary, err)
	case exit != 0:
		return publish.InstalledCandidate{}, "", fmt.Errorf("%s --version exited %d", got.Binary, exit)
	case !strings.HasPrefix(string(out), "dsh "+version+" ("):
		return publish.InstalledCandidate{}, "", fmt.Errorf("%s --version printed %q, not version %s", got.Binary, strings.TrimSpace(string(out)), version)
	}
	exeSHA, err := acceptance.FileSHA256(got.Binary)
	if err != nil {
		return publish.InstalledCandidate{}, "", err
	}
	rec := acceptance.CandidateRecord{Archive: got.Archive, ArchiveSHA256: got.SHA256, Version: version, ExeSHA256: exeSHA}
	if err = os.WriteFile(filepath.Join(filepath.Dir(got.Binary), acceptance.CandidateManifest), []byte(rec.String()), 0o644); err != nil {
		return publish.InstalledCandidate{}, "", err
	}
	return got, fmt.Sprintf("%s sha256=%s version=%s installed=%s", got.Archive, got.SHA256, version, got.Binary), nil
}

// rcVMVersion is a version that may name the clean VM's install directory: it is
// passed through ssh to cmd, so it holds no shell metacharacter.
var rcVMVersion = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]*$`)

// installRCOnCleanVM installs the dsh.exe that installRC verified on the clean
// Windows VM of DH-S-48 (E7, the JOBS-6 and UTIL-3 no-tzdata machine), reached by
// the DSH_CLEAN_VM_WIN alias its preflight already checked. The VM has no Go and
// no harness-gate, so the controller does it: `cmd /c mkdir dsh-rc-<version>` in
// the VM user's home, scp of dsh.exe into it, `certutil -hashfile` there must
// print the SHA-256 of the file sent, and that file's `--version` (run by its
// path, never a dsh.exe on the VM's PATH) must print the version. The directory
// is removed again when this run made it and a later step fails.
func installRCOnCleanVM(ctx context.Context, d rcDeps, got publish.InstalledCandidate, version string) (_ string, err error) {
	if !strings.HasPrefix(d.platform, "windows/") {
		return "", fmt.Errorf("the clean VM is Windows; this machine's candidate is %s", got.Archive)
	}
	if !rcVMVersion.MatchString(version) {
		return "", fmt.Errorf("version %q cannot name the clean VM's install directory", version)
	}
	if d.getenv == nil || d.lookPath == nil {
		return "", fmt.Errorf("no clean VM transport is configured, so the candidate cannot be installed there")
	}
	alias := strings.TrimSpace(d.getenv(acceptance.CleanVMWinEnv))
	if alias == "" {
		return "", fmt.Errorf("%s is not set: E7 names the clean Windows VM's OpenSSH host alias", acceptance.CleanVMWinEnv)
	}
	ssh, err := d.lookPath("ssh")
	if err != nil {
		return "", fmt.Errorf("ssh is not on PATH, so the clean VM %s cannot be reached", alias)
	}
	scp, err := d.lookPath("scp")
	if err != nil {
		return "", fmt.Errorf("scp is not on PATH, so the candidate cannot be copied to the clean VM %s", alias)
	}
	exe, err := os.ReadFile(got.Binary)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(exe)
	exeSHA := hex.EncodeToString(sum[:])
	opts := []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10"}
	remote := func(command ...string) ([]byte, int, error) {
		return d.run(ctx, ssh, append(slices.Concat(opts, []string{alias}), command...)...)
	}
	vmDir := "dsh-rc-" + version
	vmExe := vmDir + `\` + filepath.Base(got.Binary)
	where := alias + ":" + vmExe

	// mkdir exits non-zero when the directory is already there (an earlier run);
	// scp then fails if it was for another reason.
	_, code, err := remote("cmd", "/c", "mkdir", vmDir)
	if err != nil {
		return "", fmt.Errorf("clean VM %s: mkdir %s: %v", alias, vmDir, err)
	}
	if code == 0 {
		defer func() {
			if err == nil {
				return
			}
			if _, rc, rmErr := remote("cmd", "/c", "rmdir", "/s", "/q", vmDir); rmErr != nil || rc != 0 {
				err = fmt.Errorf("%w (and removing %s:%s: exit %d, %v)", err, alias, vmDir, rc, rmErr)
			}
		}()
	}
	step := func(what string, out []byte, code int, err error) error {
		switch {
		case err != nil:
			return fmt.Errorf("clean VM %s: %s: %v", alias, what, err)
		case code != 0:
			return fmt.Errorf("clean VM %s: %s exited %d: %s", alias, what, code, strings.TrimSpace(string(out)))
		}
		return nil
	}
	out, code, err := d.run(ctx, scp, slices.Concat(opts, []string{got.Binary, alias + ":" + vmDir + "/" + filepath.Base(got.Binary)})...)
	if err := step("scp "+got.Binary, out, code, err); err != nil {
		return "", err
	}
	out, code, err = remote("cmd", "/c", "certutil", "-hashfile", vmExe, "SHA256")
	if err := step("certutil -hashfile "+vmExe, out, code, err); err != nil {
		return "", err
	}
	if !strings.Contains(strings.ToLower(strings.ReplaceAll(string(out), " ", "")), exeSHA) {
		return "", fmt.Errorf("clean VM %s: %s does not have the SHA-256 %s of the verified %s:\n%s", alias, vmExe, exeSHA, got.Binary, strings.TrimSpace(string(out)))
	}
	out, code, err = remote("cmd", "/c", vmExe, "--version")
	if err := step(vmExe+" --version", out, code, err); err != nil {
		return "", err
	}
	if printed := strings.TrimSpace(string(out)); !strings.HasPrefix(printed, "dsh "+version+" (") {
		return "", fmt.Errorf("clean VM %s: %s --version printed %q, not version %s", alias, vmExe, printed, version)
	}
	return fmt.Sprintf("%s sha256=%s version=%s installed=%s exe-sha256=%s", got.Archive, got.SHA256, version, where, exeSHA), nil
}
