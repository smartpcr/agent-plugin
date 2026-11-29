package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// modelKeyMarker matches a name that holds a model key or a token standing for
// one: the variables the signed-in routes remove (probeScrubbed) and the API-key
// names of every provider the harness has known. The workflow lint
// (modelKeyRefs) and the rehearsal's keyless replay (replayCheckAt) share it.
var modelKeyMarker = regexp.MustCompile(`(?i)[a-z0-9_]*(api_key|auth_token|oauth_token|gh_token|github_token|anthropic|openai|deepseek)[a-z0-9_]*`)

// RehearsalReplayDir is the committed keyless rehearsal scenario (K8 of
// harness:DSH-M2-GAPS), relative to the repository root.
const RehearsalReplayDir = "src/harness/internal/testkit/scenarios/testdata/rehearsal-replay"

// replayHomes are the variables a client or dsh reads its home from; the keyless
// replay points each at a fresh empty directory.
var replayHomes = []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"}

// replayWithin bounds the rehearsal's one replay run.
const replayWithin = 2 * time.Minute

// replayCheckAt is the ReplayCheck of the repository at root (K9, the replay
// clause of DH-E-TOOLCHAIN-2): it runs `bin headless --replay
// <root>/RehearsalReplayDir` with every home at a fresh empty directory and every
// model-key variable removed, copying the run's output to w; a non-zero exit is
// the error.
func replayCheckAt(root string) func(ctx context.Context, w io.Writer, bin string) error {
	scenario := filepath.Join(root, filepath.FromSlash(RehearsalReplayDir))
	return func(ctx context.Context, w io.Writer, bin string) (err error) {
		tmp, err := os.MkdirTemp("", "harness-gate-replay-")
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
		env := keylessEnv(os.Environ())
		for _, name := range replayHomes {
			dir := filepath.Join(tmp, strings.ToLower(name))
			if err := os.Mkdir(dir, 0o700); err != nil {
				return err
			}
			env = append(env, name+"="+dir)
		}
		ctx, cancel := context.WithTimeout(ctx, replayWithin)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "headless", "--replay", scenario)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = tmp, env, w, w
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("dsh headless --replay %s: %w", filepath.Base(scenario), err)
		}
		return nil
	}
}

// keylessEnv is env without the home variables and every variable whose name
// names a model key.
func keylessEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if modelKeyMarker.MatchString(name) || isHome(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func isHome(name string) bool {
	for _, h := range replayHomes {
		if strings.EqualFold(h, name) {
			return true
		}
	}
	return false
}
