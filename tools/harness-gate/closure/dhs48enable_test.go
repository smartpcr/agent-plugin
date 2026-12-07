package closure

import (
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// Scenario: Feature without a pass stays disabled. Given a ClosureRecord where a
// feature's proving rows pass only on Linux, the generated rows enable it on Linux
// and leave it disabled on Windows (naming the failed row) and macOS (D-2).
func TestFeatureWithoutPassStaysDisabled(t *testing.T) {
	src := `# DH-S-48 evidence

Closure status: open

## ClosureRecord

| Scenario | Step | OS | Credential | Run id | Commit | Result |
| --- | --- | --- | --- | --- | --- | --- |
| DH-E-UISET-6 | 48.13 | Linux (WSL) | claude-session | ` + "`s48-wsl-0123abcd`" + ` | 0123abcd | pass |
| DH-E-UISET-6 | 48.13 | Windows | claude-session | ` + "`s48-win-0123abcd`" + ` | 0123abcd | fail (preflight: chromium) |
| DH-E-HOST-6 | 48.13 | Linux (WSL) | none | ` + "`s48-wsl-0123abcd`" + ` | 0123abcd | pass |
`
	f := FeatureProof{Feature: "Settings pages", Stage: acceptance.S48Stage, Scenarios: []string{"DH-E-UISET-6", "DH-E-HOST-6"}}
	states, err := FeatureStates(parseS48(t, "DH-S-48.md", src), acceptance.S48Scenarios, f)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]EnablingState{}
	for _, s := range states {
		got[s.Platform] = s
	}
	if s := got["Linux"]; !s.Enabled() || s.State != "enabled (DH-E-UISET-6, DH-E-HOST-6, DH-S-48 record)" {
		t.Errorf("Linux: %+v, want enabled by both rows", s)
	}
	if s := got["Windows"]; s.Enabled() || s.State != "disabled (DH-E-UISET-6: fail (preflight: chromium); DH-E-HOST-6: not run (no row))" || !strings.Contains(s.Reason, "DH-S-48 open") {
		t.Errorf("Windows: %+v, want disabled naming the failed and the missing row", s)
	}
	if s := got["macOS"]; s.Enabled() || s != macOSState {
		t.Errorf("macOS: %+v, want %+v (D-2)", s, macOSState)
	}

	// A pass that the closure would reject (a replay run of a real-model row) does
	// not enable its platform either, and the State says why: the closure's reason,
	// without the repeated scenario id.
	replay := strings.Replace(src, "`s48-wsl-0123abcd` | 0123abcd | pass |\n| DH-E-UISET-6", "`llm/replay-1` | 0123abcd | pass |\n| DH-E-UISET-6", 1)
	states, err = FeatureStates(parseS48(t, "replay", replay), acceptance.S48Scenarios, f)
	if err != nil {
		t.Fatal(err)
	}
	if s := states[0].State; states[0].Enabled() || !strings.Contains(s, "DH-E-UISET-6: pass not admitted: replay pass rejected") ||
		!strings.Contains(s, "llm/replay-1") || !strings.Contains(s, "M4-C-20") || strings.Contains(s, "admitted: DH-E-UISET-6:") {
		t.Errorf("Linux on a replay pass: %+v, want disabled naming the replay run and M4-C-20", states[0])
	}
	// A pass with no commit names the commit.
	noCommit := strings.Replace(src, "`s48-wsl-0123abcd` | 0123abcd | pass |\n| DH-E-UISET-6", "`s48-wsl-0123abcd` | -- | pass |\n| DH-E-UISET-6", 1)
	states, err = FeatureStates(parseS48(t, "no commit", noCommit), acceptance.S48Scenarios, f)
	if err != nil {
		t.Fatal(err)
	}
	if s := states[0].State; states[0].Enabled() || !strings.Contains(s, `DH-E-UISET-6: pass not admitted: commit "--" is not a commit SHA`) {
		t.Errorf("Linux on a pass with no commit: %+v, want disabled naming the commit", states[0])
	}
	// Nor does a pass recorded at another step, or at none: the closure refuses it
	// as evidence of DH-E-UISET-6 (step 48.13), so the feature stays disabled there.
	// Windows, already failed, is not what makes Linux disabled.
	for _, step := range []string{"48.999", ""} {
		moved := strings.Replace(src, "| DH-E-UISET-6 | 48.13 | Linux (WSL) |", "| DH-E-UISET-6 | "+step+" | Linux (WSL) |", 1)
		rec := parseS48(t, "step "+step, moved)
		states, err = FeatureStates(rec, acceptance.S48Scenarios, f)
		if err != nil {
			t.Fatal(err)
		}
		if want := `disabled (DH-E-UISET-6: recorded at step "` + step + `", runs at 48.13)`; states[0].State != want {
			t.Errorf("Linux pass at step %q: %+v, want %q", step, states[0], want)
		}
		if b := S48Ready(rec); !slices.ContainsFunc(b, func(s string) bool {
			return strings.Contains(s, "DH-E-UISET-6") && strings.Contains(s, "runs at step 48.13")
		}) {
			t.Errorf("step %q: S48Ready does not refuse the row the table refused: %q", step, b)
		}
	}
	if _, err := FeatureStates(parseS48(t, "dup", src+"| DH-E-HOST-6 | 48.13 | Linux (WSL) | none | -- | -- | pass |\n"), acceptance.S48Scenarios, f); err == nil || !strings.Contains(err.Error(), "second") {
		t.Errorf("two rows of one half: err %v, want one naming the second row", err)
	}
}

// Every DH-S-48 scenario proves exactly one feature of the enabling table, and each
// feature has its three rows there.
func TestS48FeaturesCoverEveryScenario(t *testing.T) {
	count := map[string]int{}
	for _, f := range S48Features {
		for _, id := range f.Scenarios {
			count[id]++
		}
	}
	for _, s := range acceptance.S48Scenarios {
		if count[s.ID] != 1 {
			t.Errorf("%s proves %d features, want 1", s.ID, count[s.ID])
		}
		delete(count, s.ID)
	}
	for id := range count {
		t.Errorf("%s is not a DH-S-48 scenario", id)
	}
}

// The committed enabling table's DH-S-40..DH-S-46 rows are those the committed
// DH-S-48 record regenerates, and regenerating changes no other line.
func TestS48CommittedFeatureRows(t *testing.T) {
	table := readRepoFile(t, EnablingTablePath)
	rec := parseS48(t, "DH-S-48.md", readRepoFile(t, RecordPath("harness:DSH-M4", acceptance.S48Stage)))
	got, err := RegenerateS48Features(table, rec)
	if err != nil {
		t.Fatal(err)
	}
	if got != table {
		want, have := strings.Split(got, "\n"), strings.Split(table, "\n")
		for i := range want {
			if i < len(have) && want[i] != have[i] {
				t.Errorf("%s line %d is not regenerated from the DH-S-48 record\n got: %s\nwant: %s", EnablingTablePath, i+1, have[i], want[i])
			}
		}
	}
	for _, f := range S48Features {
		if strings.Count(got, "| "+f.Feature+" |") != 3 {
			t.Errorf("%q: want 3 rows (Linux, Windows, macOS)", f.Feature)
		}
	}
}
