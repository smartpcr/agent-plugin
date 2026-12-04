//go:build scenario

package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The helpers of the persistent shell scenarios DH-E-EXEC-4 (Linux, bash) and
// DH-E-EXEC-6 (Windows, pwsh), and of DH-E-EXEC-3's one-shot result.

// persistentResult is the structured result of one persistent shell call
// (world/shellexec/tools PersistentResult), as the model receives it.
type persistentResult struct {
	Outcome    string `json:"outcome"`
	ExitCode   int    `json:"exitCode"`
	Cwd        string `json:"cwd"`
	Output     string `json:"output"`
	ShellState string `json:"shellState"`
}

// completed reports whether the command settled on its end line (an exit code
// was read), not on silence or a stop.
func (r persistentResult) completed() bool { return r.Outcome == "exited" && r.ExitCode >= 0 }

// findResult finds the JSON object in any text of the tool result o that decodes
// into a T for which has holds.
func findResult[T any](t *testing.T, o *toolOutcome, has func(T) bool) (T, bool) {
	t.Helper()
	var doc any
	if err := json.Unmarshal(o.Raw, &doc); err != nil {
		t.Fatalf("the result of %s is not JSON: %v", o.ID, err)
	}
	var found T
	ok := false
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		case string:
			var r T
			if !ok && strings.HasPrefix(strings.TrimSpace(x), "{") && json.NewDecoder(strings.NewReader(x)).Decode(&r) == nil && has(r) {
				found, ok = r, true
			}
		}
	}
	walk(doc)
	return found, ok
}

// persistentCall is one scripted call of the persistent tool (named by its
// backend); timeoutMs 0 leaves the tool's default.
func persistentCall(tool, command string, timeoutMs int) scriptedCall {
	args := map[string]any{"command": command}
	if timeoutMs > 0 {
		args["timeoutMs"] = timeoutMs
	}
	return scriptedCall{Name: tool, Args: args, Tag: command[:min(len(command), 24)]}
}

// runPersistent scripts calls, runs one prompt in session and returns each
// call's persistent result in order; every call must have been made and
// answered with a persistent result.
func runPersistent(t *testing.T, h *sdkHost, m *scriptedModel, session string, calls ...scriptedCall) []persistentResult {
	t.Helper()
	m.script(calls...)
	got := toolOutcomes(t, h.runPrompt(t, session, "Run the scripted commands.", 15*time.Minute))
	if n := m.pending(); n != 0 || len(got) != len(calls) {
		t.Fatalf("the turn made %d of %d scripted calls (%d not made)", len(got), len(calls), n)
	}
	out := make([]persistentResult, len(got))
	for i, o := range got {
		r, ok := findResult(t, o, func(r persistentResult) bool { return r.Outcome != "" && r.ShellState != "" })
		if !ok {
			t.Fatalf("call %d (%s) holds no persistent shell result: %s", i+1, calls[i].Tag, o.Raw)
		}
		out[i] = r
	}
	return out
}

// closeSession closes session, which disposes its agent and with it the
// agent's persistent shell, and returns how long the close took.
func closeSession(t *testing.T, h *sdkHost, session string) time.Duration {
	t.Helper()
	began := time.Now()
	var closed protocol.LastSeqResult
	h.call(t, "session/close", protocol.SessionRef{SessionID: session}, &closed)
	return time.Since(began)
}

// commandFiles lists the per-call entries left in the persistent tool's run
// directories under parent (the configured runDir; the tool makes a dsh-run-*
// directory in it). That directory is search-only (mode 0300) so a shell cannot
// list another call's files; the scenario owns it, so it makes it listable for
// the read and puts the mode back. A missing parent, or a run directory removed
// between the listing and its read (the close racing the poll), has none; any
// other error is returned, so a directory that could not be inspected never
// counts as clean.
func commandFiles(t *testing.T, parent string) ([]string, error) {
	t.Helper()
	runs, err := os.ReadDir(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", parent, err)
	}
	var left []string
	for _, run := range runs {
		dir := filepath.Join(parent, run.Name())
		if !run.IsDir() {
			left = append(left, dir)
			continue
		}
		entries, err := listSearchOnly(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			left = append(left, filepath.Join(dir, e.Name()))
		}
	}
	return left, nil
}

// listSearchOnly lists dir after making it listable, and puts its mode back.
func listSearchOnly(dir string) ([]fs.DirEntry, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("reading the mode of %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("making %s listable: %w", dir, err)
	}
	entries, err := os.ReadDir(dir)
	if rerr := os.Chmod(dir, fi.Mode().Perm()); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		return nil, fmt.Errorf("restoring the mode of %s: %w", dir, rerr)
	}
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", dir, err)
	}
	return entries, nil
}

// noCommandFilesWithin polls runDir until no command file is left, failing the
// scenario when files remain at the deadline or the directory cannot be read.
func noCommandFilesWithin(t *testing.T, what, runDir string, within time.Duration) {
	t.Helper()
	var left []string
	var err error
	if !pollUntil(within, 200*time.Millisecond, func() bool {
		left, err = commandFiles(t, runDir)
		return err == nil && len(left) == 0
	}) {
		if err != nil {
			t.Errorf("%s: the run directory %s could not be inspected: %v", what, runDir, err)
			return
		}
		t.Errorf("%s: command files left in %s: %v", what, runDir, left)
	}
}
