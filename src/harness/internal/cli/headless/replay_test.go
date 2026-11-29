package headless

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// seed writes a scenario directory holding manifest, an empty workspace/ and
// the committed rehearsal recording (two replies).
func seed(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "workspace"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec, err := os.ReadFile(filepath.Join("..", "..", "testkit", "scenarios", "testdata", "rehearsal-replay", "session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scenario.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

const goodManifest = `{"profile":"headless","input":"say hi","recording":"authored","route":"replay","model":"replay"}`

// K6: --replay takes a directory and refuses --session, --command and task
// words with it (cli/usage, status 64).
func TestParseReplay(t *testing.T) {
	a, err := Parse([]string{"--replay", "dir", "--json"})
	if err != nil || a.Replay != "dir" || !a.JSON || a.Stdin || a.Task != "" {
		t.Fatalf("Parse: %+v, %v", a, err)
	}
	for _, words := range [][]string{
		{"--replay", "dir", "--session", "ses_1"},
		{"--replay=dir", "--command", "/echo hi"},
		{"--replay", "dir", "a", "task"},
		{"--replay", "dir", "-"},
		{"--replay="},
		{"--replay"},
		{"--replay", "dir", "--replay-mode", "live"},
		{"--replay", "dir", "--replay-requests="},
		{"--replay-mode", "refresh", "a", "task"},
		{"--replay-workspace", "ws", "a", "task"},
	} {
		if _, err := Parse(words); !output.IsUsage(err) {
			t.Errorf("Parse(%q): %v, want a cli/usage error", words, err)
		}
	}
}

// K6: a missing directory, a manifest with an unknown field, a profile other
// than headless or an os list without the host is a usage error, and no
// llm.replay entry is inserted for it.
func TestReplayRefusesABadDirectory(t *testing.T) {
	other := "plan9"
	if runtime.GOOS == other {
		other = "linux"
	}
	for name, dir := range map[string]string{
		"missing":      filepath.Join(t.TempDir(), "absent"),
		"unknown":      seed(t, `{"profile":"headless","input":"x","recording":"live","route":"r","extra":1}`),
		"profile":      seed(t, `{"profile":"tui","input":"x","recording":"live","route":"r"}`),
		"os":           seed(t, `{"profile":"headless","input":"x","recording":"live","route":"r","os":["`+other+`"]}`),
		"no workspace": func() string { d := seed(t, goodManifest); _ = os.Remove(filepath.Join(d, "workspace")); return d }(),
		"no session":   func() string { d := seed(t, goodManifest); _ = os.Remove(filepath.Join(d, "session.jsonl")); return d }(),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := readReplay(dir, t.TempDir(), runtime.GOOS); !output.IsUsage(err) {
				t.Fatalf("readReplay: %v, want a cli/usage error", err)
			}
			if cfg, ok := ReplayConfig([]string{"--replay", dir}, t.TempDir(), runtime.GOOS); ok {
				t.Fatalf("ReplayConfig inserted %+v for a refused directory", cfg)
			}
		})
	}
}

// INV-G4: the replay entry's configuration names the scenario, absolute against
// the launch's cwd, and the manifest's route and model, and leaves mode and
// requests empty.
func TestReplayConfigNamesTheScenario(t *testing.T) {
	dir := seed(t, goodManifest)
	cfg, ok := ReplayConfig([]string{"--json", "--replay", filepath.Base(dir)}, filepath.Dir(dir), runtime.GOOS)
	if !ok || cfg.Scenario != dir || cfg.Route != "replay" || cfg.Model != "replay" || cfg.Mode != "" || cfg.Requests != "" {
		t.Fatalf("ReplayConfig: %+v, %v", cfg, ok)
	}
	if _, ok := ReplayConfig([]string{"a", "task"}, dir, runtime.GOOS); ok {
		t.Fatal("ReplayConfig inserted an entry for a run without --replay")
	}
	cfg, ok = ReplayConfig([]string{"--replay", dir, "--replay-mode", "refresh", "--replay-requests", "reqs"}, filepath.Dir(dir), runtime.GOOS)
	if !ok || cfg.Mode != "refresh" || cfg.Requests != filepath.Join(filepath.Dir(dir), "reqs") {
		t.Fatalf("ReplayConfig with the front's options: %+v, %v", cfg, ok)
	}
}

// The front's --replay-workspace is the session's workspace: it must be absent
// or empty, is filled with a copy of workspace/ and is kept after the run.
func TestReplayWorkspaceOption(t *testing.T) {
	dir := seed(t, goodManifest)
	if err := os.WriteFile(filepath.Join(dir, "workspace", "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &runner{}
	r.data.Cwd, r.data.OS = t.TempDir(), runtime.GOOS
	ws := filepath.Join(t.TempDir(), "ws")
	rp, status, err := r.startReplay(Args{Replay: dir, ReplayWorkspace: ws})
	if err != nil || status != output.OK || rp.workspace != ws {
		t.Fatalf("startReplay: %+v, %v (%d)", rp, err, status)
	}
	if err := rp.close(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(ws, "a.txt")); err != nil || string(b) != "a\n" {
		t.Fatalf("the kept workspace: %q, %v", b, err)
	}
	if _, status, err := r.startReplay(Args{Replay: dir, ReplayWorkspace: ws}); status != output.Usage || !output.IsUsage(err) {
		t.Fatalf("startReplay into a non-empty workspace: %v (%d), want a cli/usage error", err, status)
	}
}

// INV-G4: a --replay run fails closed unless llm.replay serves its route.
func TestReplayActiveFailsClosed(t *testing.T) {
	rp := &replayRun{}
	for name, c := range map[string]struct {
		owners map[vocab.RouteID]string
		want   string
	}{
		"served by the replay":   {map[vocab.RouteID]string{"replay": "llm.replay"}, ""},
		"not served":             {nil, "not served"},
		"served by a live route": {map[vocab.RouteID]string{"replay": "llm.claude-code"}, "never reaches a live route"},
	} {
		t.Run(name, func(t *testing.T) {
			err := rp.active(owners(c.owners), "replay")
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("active: %v, want %q", err, c.want)
			}
		})
	}
}

type owners map[vocab.RouteID]string

func (o owners) Owner(id vocab.RouteID) (string, bool) { s, ok := o[id]; return s, ok }

// K6: the run's workspace is a fresh copy of workspace/, and a difference from
// workspace.expected/ fails the comparison.
func TestReplayWorkspaceCopyAndCompare(t *testing.T) {
	dir := seed(t, goodManifest)
	for rel, text := range map[string]string{"workspace/a.txt": "a\n", "workspace.expected/a.txt": "a\n"} {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &runner{}
	r.data.Cwd, r.data.OS = t.TempDir(), runtime.GOOS
	rp, status, err := r.startReplay(Args{Replay: dir})
	if err != nil || status != output.OK {
		t.Fatalf("startReplay: %v (%d)", err, status)
	}
	t.Cleanup(func() { _ = rp.close() })
	if strings.HasPrefix(rp.workspace, dir) {
		t.Fatalf("the workspace %s is inside the scenario directory", rp.workspace)
	}
	if err := rp.compare(2); err != nil {
		t.Fatalf("an unchanged copy differs: %v", err)
	}
	if err := rp.compare(1); err == nil || !strings.Contains(err.Error(), "replay/unconsumed") {
		t.Fatalf("compare after 1 of 2 replies: %v, want replay/unconsumed", err)
	}
	if err := os.WriteFile(filepath.Join(rp.workspace, "b.txt"), []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rp.compare(2); err == nil || !strings.Contains(err.Error(), "b.txt: not expected") {
		t.Fatalf("compare: %v, want b.txt not expected", err)
	}
	if err := rp.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rp.workspace); !os.IsNotExist(err) {
		t.Fatalf("close left the workspace copy: %v", err)
	}
}
