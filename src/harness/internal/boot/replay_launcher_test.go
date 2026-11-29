package boot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
)

// INV-G4, HC-18: `dsh headless --replay <dir>` adds exactly one entry to the
// launcher layer, llm.replay over the scenario, and never a live route; a
// refused --replay and a plain task add nothing.
func TestHeadlessReplayInsertsOnlyTheReplay(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "workspace"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"profile":"headless","input":"say hi","recording":"authored","route":"replay","model":"replay"}`
	if err := os.WriteFile(filepath.Join(dir, "scenario.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, replay.SessionFile), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := launcherOps(def, launch.Data{Cwd: t.TempDir(), OS: runtime.GOOS, Words: []string{"--replay", dir, "--json"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 || ops[0].Kind != loader.OpInsert || ops[0].ID != "" || len(ops[0].Entries) != 1 {
		t.Fatalf("launcher ops %+v, want one root insert of one entry", ops)
	}
	e := ops[0].Entries[0]
	if e.Name != replay.Name || e.ID != "replay" || e.Group || len(e.Children) != 0 {
		t.Fatalf("entry %+v, want llm.replay with id replay", e)
	}
	var cfg replay.Config
	if err := json.Unmarshal(e.Config, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg != (replay.Config{Scenario: dir, Route: "replay", Model: "replay"}) {
		t.Fatalf("config %+v", cfg)
	}
	for _, words := range [][]string{{"say", "hi"}, {"--replay", dir, "--session", "ses_1"}, {"--replay", filepath.Join(dir, "absent")}} {
		ops, err := launcherOps(def, launch.Data{Cwd: dir, OS: runtime.GOOS, Words: words})
		if err != nil || len(ops) != 0 {
			t.Errorf("launcherOps(%q) = %+v, %v; want nothing", words, ops, err)
		}
	}
}
