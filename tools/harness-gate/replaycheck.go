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

	"github.com/smartpcr/agent-plugin/tools/harness-gate/inputs"
)

// modelKeyMarker matches a name that holds a model key or a token standing for
// one: the variables the signed-in routes remove (probeScrubbed) and the API-key
// names of every provider the harness has known. The workflow lint
// (modelKeyRefs) and the rehearsal's keyless replay (replayCheckAt) share it.
// It stays a literal because the DH-S-17 e2e parity check reads it from this
// source; init holds it to inputs.ModelKeyName so the workflow lint and the
// committed inputs files refuse the same names.
var modelKeyMarker = regexp.MustCompile(`(?i)[a-z0-9_]*(api_key|auth_token|oauth_token|gh_token|github_token|anthropic|openai|deepseek)[a-z0-9_]*`)

func init() {
	if modelKeyMarker.String() != inputs.ModelKeyName.String() {
		panic(fmt.Sprintf("harness-gate: modelKeyMarker drifted from inputs.ModelKeyName:\n replaycheck: %s\n inputs:      %s", modelKeyMarker, inputs.ModelKeyName))
	}
}

// RehearsalReplayDir is the committed keyless rehearsal scenario (K8 of
// harness:DSH-M2-GAPS), relative to the repository root.
const RehearsalReplayDir = "src/harness/internal/testkit/scenarios/testdata/rehearsal-replay"

// replayHomes are the variables a client or dsh reads its home from; the keyless
// replay points each at a fresh empty directory.
var replayHomes = []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"}

// replayWithin bounds the rehearsal's one replay run, its whole process tree
// included.
var replayWithin = 2 * time.Minute

// replayDrain bounds the wait for the run's output once dsh has exited, so a
// descendant left holding it cannot keep the check waiting; the leftovers are
// then killed.
const replayDrain = 2 * time.Second

// replayCheckAt is the ReplayCheck of the repository at root (K9, the replay
// clause of DH-E-TOOLCHAIN-2): it runs `bin headless --replay
// <root>/RehearsalReplayDir` with every home at a fresh empty directory and every
// model-key variable removed, copying the run's output to w; a non-zero exit is
// the error. The run's process tree (a job object on Windows, a process group
// elsewhere) is killed at replayWithin or ctx's end, and once dsh exits.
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
		return runTree(ctx, tmp, env, w, bin, "headless", "--replay", scenario)
	}
}

// runTree runs bin with args in dir with env, both outputs to w, and kills its
// whole process tree when ctx ends and once bin exits, with the wait for the
// outputs bounded by replayDrain.
func runTree(ctx context.Context, dir string, env []string, w io.Writer, bin string, args ...string) error {
	cmd := exec.Command(bin, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, w, w
	cmd.WaitDelay = replayDrain
	ownTree(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	kill, err := holdTree(cmd)
	if err != nil {
		return errors.Join(err, cmd.Process.Kill(), cmd.Wait())
	}
	stop := context.AfterFunc(ctx, func() { _ = kill() })
	werr := cmd.Wait()
	stop()
	kerr := kill()
	name := filepath.Base(bin) + " " + strings.Join(args[:1], " ")
	switch {
	case ctx.Err() != nil:
		werr = fmt.Errorf("%s: stopped with its process tree: %w", name, context.Cause(ctx))
	case errors.Is(werr, exec.ErrWaitDelay):
		// dsh exited 0; the descendant holding its output was killed.
		werr = nil
	case werr != nil:
		werr = fmt.Errorf("%s: %w", name, werr)
	}
	return errors.Join(werr, kerr)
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
