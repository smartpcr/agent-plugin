package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// A DH-S-48 run starts its scenarios only on the release candidate: DSH_BIN must
// hash to the dsh of the archive the release's checksum file lists, and print
// its version. An unrelated binary -- a development build, another release --
// starts nothing.
func TestS48ScenariosRunOnlyTheReleaseCandidate(t *testing.T) {
	archive, sums := rcRelease(t, "")
	_, badSums := rcRelease(t, strings.Repeat("f", 64))
	dir := t.TempDir()
	candidateBin := filepath.Join(dir, "dsh")
	devBin := filepath.Join(dir, "dsh-dev")
	for path, body := range map[string]string{candidateBin: "dsh", devBin: "dsh built from a working tree"} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := func(bin, sums string, drop ...string) []string {
		out := []string{"PATH=/usr/bin"}
		for k, v := range map[string]string{scenarioBinEnv: bin, rcVersionEnv: "1.2.3", rcArchiveEnv: archive, rcChecksumsEnv: sums} {
			if !strings.Contains(strings.Join(drop, ","), k) {
				out = append(out, k+"="+v)
			}
		}
		return out
	}
	for _, tc := range []struct {
		name     string
		env      []string
		platform string
		version  string
		want     string
	}{
		{"the candidate", env(candidateBin, sums), "linux/amd64", "dsh 1.2.3 (linux/amd64)\n", ""},
		{"an unrelated binary", env(devBin, sums), "linux/amd64", "dsh 1.2.3 (linux/amd64)\n", devBin + " has SHA-256"},
		{"the candidate's bytes printing another version", env(candidateBin, sums), "linux/amd64", "dsh 1.2.4 (linux/amd64)\n", "not version 1.2.3"},
		{"an archive the checksum file does not vouch for", env(candidateBin, badSums), "linux/amd64", "dsh 1.2.3 (x)\n", "lists " + strings.Repeat("f", 64)},
		{"another platform's archive", env(candidateBin, sums), "windows/amd64", "dsh 1.2.3 (x)\n", "not this machine's archive"},
		{"no candidate named", env(candidateBin, sums, rcArchiveEnv, rcChecksumsEnv), "linux/amd64", "", rcArchiveEnv + ", " + rcChecksumsEnv + " not set"},
		{"no DSH_BIN", env("", sums), "linux/amd64", "", scenarioBinEnv + " not set"},
	} {
		var ranNext, ranVersion bool
		runner := func([]string) acceptance.CommandRunner {
			return func(_ context.Context, name string, args ...string) ([]byte, int, error) {
				ranVersion = name == candidateBin && strings.Join(args, " ") == "--version"
				return []byte(tc.version), 0, nil
			}
		}
		run := withReleaseCandidate(func(context.Context, *Config, io.Writer, acceptance.Route, []string) error {
			ranNext = true
			return nil
		}, tc.platform, runner)
		var out bytes.Buffer
		err := run(context.Background(), &Config{Environ: tc.env}, &out, acceptance.RouteClaudeCode, []string{"DH-E-UICHAT-1"})
		switch {
		case tc.want == "" && (err != nil || !ranNext || !ranVersion || !strings.Contains(out.String(), "scenarios: release candidate: DSH_BIN="+candidateBin+" sha256=")):
			t.Errorf("%s: err %v, scenarios ran %v, --version ran %v:\n%s", tc.name, err, ranNext, ranVersion, out.String())
		case tc.want != "" && (err == nil || ranNext || !strings.Contains(err.Error(), "no scenario is started") || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: err %v, scenarios ran %v; want none started, naming %q", tc.name, err, ranNext, tc.want)
		}
	}

	// The host's DH-S-48 runner is wrapped: a development DSH_BIN starts nothing.
	err := s48Host.run(context.Background(), &Config{Root: t.TempDir(), Environ: env(devBin, sums)}, &bytes.Buffer{}, acceptance.RouteClaudeCode, []string{"DH-E-UICHAT-1"})
	if err == nil || !strings.Contains(err.Error(), "is not the release candidate") {
		t.Errorf("s48Host ran on an unrelated DSH_BIN: %v", err)
	}
}
