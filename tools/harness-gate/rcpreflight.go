package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// serviceReleaseCandidate is the candidate install row of a DH-S-48 preflight.
const serviceReleaseCandidate acceptance.Service = "release-candidate"

// rcDeps are the seams of rc-preflight: the lane's service probe, the platform the
// candidate is installed for, the runner of the installed dsh, and the root of the
// temporary install directory made when --dir is not given ("" is os.TempDir).
type rcDeps struct {
	probe    acceptance.ServiceProbe
	platform string
	run      acceptance.CommandRunner
	tempRoot string
}

var rcHost = rcDeps{
	probe:    acceptance.S48Probe{S39Probe: acceptance.HostS39Probe(hostServiceProbe)}.Check,
	platform: runtime.GOOS + "/" + runtime.GOARCH,
	run:      execRunner(os.Environ()),
}

// runRCPreflight is "harness-gate rc-preflight --lane wsl|win --version V
// --archive A --checksums C [--dir D]", the DH-S-48 pre-test bootstrap on one
// machine (implementation-plan Stage 10.1): it runs the lane's preflights
// (acceptance.S48Preflights; the Safari and macOS rows print NotRunMacOS), then
// installs the candidate of the 46.4 release. A and C are that release's archive
// for this platform and its dsh_checksums.txt, as `gh release download
// "$DSH_RELEASE_TAG"` leaves them; the archive's SHA-256 must match C before dsh
// is extracted into D, and the installed `dsh --version` must print V. One line
// per row; exit 0 when every row passed, 1 when one failed, 2 on a usage error.
func runRCPreflight(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return rcPreflight(ctx, args, stdout, stderr, rcHost)
}

func rcPreflight(ctx context.Context, args []string, stdout, stderr io.Writer, d rcDeps) int {
	var lane, version, archive, checksums, dir *string
	if _, ok := subcommandFlags("rc-preflight", args, stderr, func(f *flag.FlagSet) {
		lane = f.String("lane", "", "the lane of this machine: wsl or win")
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
	for _, r := range rows {
		fmt.Fprintln(stdout, r)
		if !r.Preflight.MacOS && r.Err != nil {
			code = 1
		}
	}
	line, err := installRC(ctx, d, *version, *archive, *checksums, *dir)
	if err != nil {
		fmt.Fprintf(stdout, "%s | %s | fail (preflight: %s): %v\n", serviceReleaseCandidate, *lane, serviceReleaseCandidate, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s | %s | pass: %s\n", serviceReleaseCandidate, *lane, line)
	return code
}

// installRC verifies and installs the candidate, then runs its --version. The
// install directory is made absolute so the runner executes the file just
// verified, never a dsh found on PATH; a temporary directory it made itself is
// removed when the install or the version check fails (a caller's --dir is kept).
func installRC(ctx context.Context, d rcDeps, version, archive, checksums, dir string) (_ string, err error) {
	switch {
	case version == "" || archive == "" || checksums == "":
		return "", fmt.Errorf("--version, --archive and --checksums name the 46.4 release candidate; one is not set")
	case filepath.Base(archive) != publish.CandidateArchive(version, d.platform):
		return "", fmt.Errorf("%s is not this machine's archive of %s (want %s)", filepath.Base(archive), version, publish.CandidateArchive(version, d.platform))
	}
	if dir == "" {
		tmp, mkErr := os.MkdirTemp(d.tempRoot, "dsh-rc-")
		if mkErr != nil {
			return "", mkErr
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
		return "", err
	}
	got, err := publish.InstallCandidate(archive, checksums, d.platform, dir)
	if err != nil {
		return "", err
	}
	out, exit, err := d.run(ctx, got.Binary, "--version")
	switch {
	case err != nil:
		return "", fmt.Errorf("%s --version: %v", got.Binary, err)
	case exit != 0:
		return "", fmt.Errorf("%s --version exited %d", got.Binary, exit)
	case !strings.HasPrefix(string(out), "dsh "+version+" ("):
		return "", fmt.Errorf("%s --version printed %q, not version %s", got.Binary, strings.TrimSpace(string(out)), version)
	}
	return fmt.Sprintf("%s sha256=%s version=%s installed=%s", got.Archive, got.SHA256, version, got.Binary), nil
}
