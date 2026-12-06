package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// The release candidate a DH-S-48 run tests (impl.md DH-S-48: the 46.4 release
// is installed by the bootstrap and "every other step runs it"; the evidence is
// "against the checksums of the candidate"): its version, this platform's
// archive and the release's dsh_checksums.txt, the files rc-preflight installed
// from. The scenarios' DSH_BIN must be the dsh that archive carries.
const (
	rcVersionEnv   = "DSH_RC_VERSION"
	rcArchiveEnv   = "DSH_RC_ARCHIVE"
	rcChecksumsEnv = "DSH_RC_CHECKSUMS"
	scenarioBinEnv = "DSH_BIN"
)

// withReleaseCandidate runs next only when the scenarios' DSH_BIN is the
// release candidate (boundCandidate); otherwise no scenario starts and the
// reason is the gate's error.
func withReleaseCandidate(next func(context.Context, *Config, io.Writer, acceptance.Route, []string) error, platform string, runner func(env []string) acceptance.CommandRunner) func(context.Context, *Config, io.Writer, acceptance.Route, []string) error {
	return func(ctx context.Context, c *Config, w io.Writer, route acceptance.Route, ids []string) error {
		line, err := boundCandidate(ctx, c.Environ, platform, runner(c.Environ))
		if err != nil {
			fmt.Fprintf(w, "scenarios: release candidate: FAILED: %v\n", err)
			return fmt.Errorf("no scenario is started: %s is not the release candidate: %w", scenarioBinEnv, err)
		}
		fmt.Fprintf(w, "scenarios: release candidate: %s\n", line)
		return next(ctx, c, w, route, ids)
	}
}

// boundCandidate checks that DSH_BIN in env is the candidate DSH_RC_VERSION,
// DSH_RC_ARCHIVE and DSH_RC_CHECKSUMS name: the archive is this platform's of
// that version and its SHA-256 matches the checksum file, DSH_BIN has the
// SHA-256 of the dsh inside it, and DSH_BIN --version prints that version. It
// returns the record line naming both digests.
func boundCandidate(ctx context.Context, env []string, platform string, run acceptance.CommandRunner) (string, error) {
	version := strings.TrimSpace(getEnv(env, rcVersionEnv))
	archive := strings.TrimSpace(getEnv(env, rcArchiveEnv))
	sums := strings.TrimSpace(getEnv(env, rcChecksumsEnv))
	bin := strings.TrimSpace(getEnv(env, scenarioBinEnv))
	var unset []string
	for _, kv := range [][2]string{{scenarioBinEnv, bin}, {rcVersionEnv, version}, {rcArchiveEnv, archive}, {rcChecksumsEnv, sums}} {
		if kv[1] == "" {
			unset = append(unset, kv[0])
		}
	}
	if len(unset) > 0 {
		return "", fmt.Errorf("%s not set: a DH-S-48 run tests the 46.4 release candidate rc-preflight installed", strings.Join(unset, ", "))
	}
	if want := publish.CandidateArchive(version, platform); filepath.Base(archive) != want {
		return "", fmt.Errorf("%s is not this machine's archive of %s (want %s)", filepath.Base(archive), version, want)
	}
	archiveSHA, exeSHA, err := publish.CandidateExecutable(archive, sums, platform)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(bin)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(data)
	if got := hex.EncodeToString(s[:]); got != exeSHA {
		return "", fmt.Errorf("%s has SHA-256 %s; the %s in %s (listed in %s) has %s", bin, got, publish.CandidateBinary(platform), filepath.Base(archive), filepath.Base(sums), exeSHA)
	}
	out, exit, err := run(ctx, bin, "--version")
	switch {
	case err != nil:
		return "", fmt.Errorf("%s --version: %v", bin, err)
	case exit != 0:
		return "", fmt.Errorf("%s --version exited %d", bin, exit)
	case !strings.HasPrefix(string(out), "dsh "+version+" ("):
		return "", fmt.Errorf("%s --version printed %q, not version %s", bin, strings.TrimSpace(string(out)), version)
	}
	return fmt.Sprintf("%s=%s sha256=%s from %s sha256=%s version=%s", scenarioBinEnv, bin, exeSHA, filepath.Base(archive), archiveSHA, version), nil
}
