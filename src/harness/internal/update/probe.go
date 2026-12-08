package update

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// ProbeTimeout bounds the run of a new program's `--version`.
const ProbeTimeout = 30 * time.Second

// ProbeVersion runs `path --version` and returns the version it prints
// ("dsh <version> (...)"). A program that does not start, exits non-zero,
// outlives ProbeTimeout or prints anything else is an error: an Install
// refuses it and keeps the old program.
func ProbeVersion(ctx context.Context, path string) (string, error) {
	res, err := subprocess.Run(ctx, subprocess.Spec{
		Argv:   []string{path, "--version"},
		Env:    subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}),
		Launch: sandbox.Trusted("dsh update: the new release's own --version, run only after its archive matched the signed digest and its publisher the running program's"),
	}, subprocess.RunOptions{Timeout: ProbeTimeout, MaxOutput: 4 << 10})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("--version exited with %d", res.ExitCode)
	}
	return parseVersionLine(string(res.Stdout.Bytes))
}

// parseVersionLine reads the version from dsh's `--version` line.
func parseVersionLine(out string) (string, error) {
	f := strings.Fields(out)
	if len(f) < 2 || f[0] != "dsh" {
		return "", fmt.Errorf("--version printed %q, not a dsh version line", strings.TrimSpace(out))
	}
	return f[1], nil
}
