package headless

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ReplayEntryID is the tree id of the entry `dsh headless --replay` inserts.
const ReplayEntryID = "replay"

// ReplayConfig is the configuration of the one llm.replay entry `dsh headless
// --replay <dir>` inserts in the launcher layer (K6, INV-G4): the scenario
// directory, absolute against cwd, and the manifest's route and model; mode and
// requests are left empty. ok is false when words name no replay or a replay the
// runner refuses: the launch then inserts nothing and the runner reports the
// usage error before any route is used.
func ReplayConfig(words []string, cwd, goos string) (cfg replay.Config, ok bool) {
	args, err := Parse(words)
	if err != nil || args.Replay == "" {
		return replay.Config{}, false
	}
	dir, m, err := readReplay(args.Replay, cwd, goos)
	if err != nil {
		return replay.Config{}, false
	}
	return replay.Config{Scenario: dir, Route: m.Route, Model: m.Model}, true
}

// readReplay resolves dir against cwd and reads its manifest, refusing one the
// host cannot run; every refusal is a usage error (status 64).
func readReplay(dir, cwd, goos string) (string, replay.Scenario, error) {
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(cwd, dir)
	}
	dir = filepath.Clean(dir)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", replay.Scenario{}, output.Usagef("--replay %s is not a scenario directory", dir)
	}
	m, err := replay.ReadScenario(dir)
	if err != nil {
		return "", m, output.Usagef("--replay: %v", err)
	}
	if !m.RunsOn(goos) {
		return "", m, output.Usagef("--replay: the scenario runs on %v, not %s", m.OS, goos)
	}
	if st, err := os.Stat(filepath.Join(dir, replay.WorkspaceDir)); err != nil || !st.IsDir() {
		return "", m, output.Usagef("--replay: %s has no %s/ directory", dir, replay.WorkspaceDir)
	}
	if _, err := os.Stat(filepath.Join(dir, replay.SessionFile)); err != nil {
		return "", m, output.Usagef("--replay: %s has no %s to replay", dir, replay.SessionFile)
	}
	return dir, m, nil
}

// replayRun is the scenario of a --replay run and the fresh copy of its
// workspace/ the run's session works in.
type replayRun struct {
	dir       string
	scenario  replay.Scenario
	tmp       string
	workspace string
	// script is the number of recorded replies the run must play.
	script int
}

// startReplay reads the scenario of dir and copies its workspace/ to a fresh
// directory under the run's temporary directory. A bad directory or manifest is
// a usage error; a failed copy is a run failure.
func (r *runner) startReplay(dir string) (*replayRun, int, error) {
	dir, m, err := readReplay(dir, r.data.Cwd, r.data.OS)
	if err != nil {
		return nil, output.Usage, err
	}
	sf, err := os.Open(filepath.Join(dir, replay.SessionFile))
	if err != nil {
		return nil, output.Failed, fmt.Errorf("replay: %w", err)
	}
	turns, err := replay.Load(sf)
	sf.Close()
	if err != nil {
		return nil, output.Failed, err
	}
	tmp, err := os.MkdirTemp("", "dsh-replay-")
	if err != nil {
		return nil, output.Failed, fmt.Errorf("replay: %w", err)
	}
	rp := &replayRun{dir: dir, scenario: m, tmp: tmp, workspace: filepath.Join(tmp, replay.WorkspaceDir), script: len(turns)}
	if err := replay.CopyTree(filepath.Join(dir, replay.WorkspaceDir), rp.workspace); err != nil {
		return nil, output.Failed, errors.Join(fmt.Errorf("replay: copy the workspace: %w", err), rp.close())
	}
	return rp, output.OK, nil
}

// routeOwner is the part of the model runtime active reads.
type routeOwner interface {
	Owner(vocab.RouteID) (string, bool)
}

// active fails closed unless llm.replay serves route: the replay component
// did not activate (its stub could not register, say because a live route of
// the layers already holds the id), and the input must not reach a live route
// (INV-G4).
func (rp *replayRun) active(routes routeOwner, route vocab.RouteID) error {
	owner, ok := routes.Owner(route)
	switch {
	case !ok:
		return fmt.Errorf("replay: route %q is not served; %s did not activate", route, replay.Name)
	case owner != replay.Name:
		return fmt.Errorf("replay: route %q is served by %s, not %s; --replay never reaches a live route", route, owner, replay.Name)
	}
	return nil
}

// compare fails with replay/unconsumed when the run played fewer than the
// script's played replies (llm.replay only logs it at unload, after the run
// reports), and when the scenario has workspace.expected/ and the run's
// workspace differs from it.
func (rp *replayRun) compare(played int) error {
	if left := rp.script - played; left > 0 {
		return herr.Newf(replay.Unconsumed, "the run ended with %d of %d recorded replies unplayed; re-record the scenario", left, rp.script)
	}
	want := filepath.Join(rp.dir, replay.ExpectedWorkspaceDir)
	if _, err := os.Stat(want); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := replay.CompareTrees(rp.workspace, want); err != nil {
		return fmt.Errorf("replay: the workspace differs from %s: %w", replay.ExpectedWorkspaceDir, err)
	}
	return nil
}

// close removes the workspace copy.
func (rp *replayRun) close() error { return os.RemoveAll(rp.tmp) }
