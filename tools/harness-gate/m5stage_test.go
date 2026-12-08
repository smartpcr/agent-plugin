package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m5Fixture is a committed harness:DSH-M5 fixture root: open (DH-S-48 open, batch
// 54.7 rehearsed), closed (DH-S-48's golden ClosureRecord, batches 50.9, 52.14, 54.7
// and 56.10 counted) or skeletons (the eleven stage records with a row per owed step).
func m5Fixture(name string) string { return filepath.Join("closure", "testdata", "m5", name) }

func runM5(t *testing.T, cmd func([]string, *bytes.Buffer, *bytes.Buffer) int, args ...string) (int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := cmd(args, &out, &errb)
	return code, out.String() + errb.String()
}

func entryCmd(args []string, out, errb *bytes.Buffer) int     { return runEntry(args, out, errb) }
func readyCmd(args []string, out, errb *bytes.Buffer) int     { return runReady(args, out, errb) }
func recordsCmd(args []string, out, errb *bytes.Buffer) int   { return runRecords(args, out, errb) }
func milestoneCmd(args []string, out, errb *bytes.Buffer) int { return runMilestone(args, out, errb) }

// Scenario: Entry refuses DH-S-58 while DH-S-48 is open (e2e-scenarios.md Phase 1):
// exit 1 naming DH-S-48 and D-M5-1 on the open fixture, 0 on the closed one; a build
// start, a rehearsal and a gate row are admitted while DH-S-48 is open, a counted
// guarded record is not.
func TestM5EntryWaitsForDHS48(t *testing.T) {
	for _, c := range []struct {
		root, stage, run string
		code             int
		want             []string
	}{
		{"open", "DH-S-58", "", 1, []string{"DH-S-58 run refused", "DH-S-48 has no closed ClosureRecord (D-M5-1)", "guarded batch 54.7 complete; it is rehearsed, not counted"}},
		{"closed", "DH-S-58", "", 0, []string{"DH-S-58 run admitted"}},
		{"open", "DH-S-58", "gate", 0, []string{"DH-S-58 gate row admitted"}},
		{"open", "DH-S-49", "", 0, []string{"DH-S-49 build start admitted"}},
		{"open", "DH-S-54", "rehearsal", 0, []string{"guarded record marked rehearsal admitted"}},
		{"open", "DH-S-54", "counted", 1, []string{"guarded record marked counted is refused while DH-S-48"}},
		{"open", "DH-S-50", "closure", 1, []string{"stage closure record is refused while DH-S-48"}},
		{"closed", "DH-S-59", "", 1, []string{"entry needs DH-S-58 closed"}},
	} {
		args := []string{"--root", m5Fixture(c.root), "--story", closure.M5Story, "--stage", c.stage}
		if c.run != "" {
			args = append(args, "--run", c.run)
		}
		code, out := runM5(t, entryCmd, args...)
		if code != c.code || !m4Contains(out, c.want...) {
			t.Errorf("entry %s %s --run %q: exit %d\n%s\nwant exit %d naming %q", c.root, c.stage, c.run, code, out, c.code, c.want)
		}
	}
	for _, args := range [][]string{
		{"--story", closure.M5Story},
		{"--story", closure.M5Story, "--stage", "DH-S-48"},
		{"--story", closure.M5Story, "--stage", "DH-S-58", "--run", "scored"},
		{"--story", closure.M5Story, "--stage", "DH-S-58", "--scored"},
		{"--story", "harness:DSH-M4", "--stage", "DH-S-32", "--run", "build"},
	} {
		if code, out := runM5(t, entryCmd, append([]string{"--root", m5Fixture("open")}, args...)...); code != 2 {
			t.Errorf("entry %q: exit %d (%s), want 2 (usage)", args, code, out)
		}
	}
}

// Scenario: The record skeletons hold their shape (e2e-scenarios.md Phase 1): records
// reports eleven stage records, and ready --built of DH-S-49 names its unbuilt steps,
// never "unknown story".
func TestM5RecordsAndReadyOnSkeletons(t *testing.T) {
	root := m5Fixture("skeletons")
	if code, out := runM5(t, recordsCmd, "--root", root, "--story", closure.M5Story); code != 0 || !strings.Contains(out, "harness:DSH-M5: 11 stage records hold their shape") {
		t.Errorf("records: exit %d\n%s\nwant 0 and 11 stage records", code, out)
	}
	code, out := runM5(t, readyCmd, "--root", root, "--story", closure.M5Story, "--stage", "DH-S-49", "--built")
	if code != 1 || !m4Contains(out, "NOT READY, 15 blockers", "step 49.1 (--): no commit SHA recorded", "step 49.15") || strings.Contains(out, "unknown story") {
		t.Errorf("ready DH-S-49 --built: exit %d\n%s\nwant 1 naming steps 49.1..49.15", code, out)
	}
	if code, out := runM5(t, readyCmd, "--root", root, "--story", closure.M5Story, "--stage", "DH-S-58", "--built"); code != 2 {
		t.Errorf("ready DH-S-58 --built: exit %d (%s), want 2: DH-S-58 is the acceptance stage", code, out)
	}
	if code, out := runM5(t, milestoneCmd, "--root", root, "--story", closure.M5Story); code != 1 || !m4Contains(out, "H-15", "H-16", "M5-DOD-6") {
		t.Errorf("milestone on skeletons: exit %d\n%s\nwant 1 naming the open register", code, out)
	}
}

// Scenario: ready reports the deliverables an excluded row leaves built, not done
// (M5-EV-9): the mandatory open (credential policy) row of DH-E-STORE-4 names its
// deliverable on Windows.
func TestM5ReadyReportsBuiltNotDone(t *testing.T) {
	_, out := runM5(t, readyCmd, "--root", m5Fixture("closed"), "--story", closure.M5Story, "--stage", "DH-S-50", "--built")
	if !m4Contains(out, "built, not done (tech-spec sec. 0.2, M5-EV-9), 1:", "built, not done on Windows (DH-E-STORE-4: open (credential policy))") {
		t.Errorf("ready DH-S-50 --built:\n%s\nwant DH-E-STORE-4 built, not done on Windows", out)
	}
}

// Scenarios: A record holding a secret shape is refused; a record without program
// version or account class is refused (TEC-5 rule 6, INV-M5-14).
func TestM5EvidenceLint(t *testing.T) {
	root := t.TempDir()
	rel := closure.RecordPath(closure.M5Story, "DH-S-58")
	secret := "gh" + "p_" + strings.Repeat("Q7", 12)
	writeFile(t, filepath.Join(root, filepath.FromSlash(rel)), "# DH-S-58\n\nClosure status: open\n\nNotes: the run used "+secret+"\n\n"+
		"## Scenarios\n\n| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts |\n| --- | --- | --- | --- | --- | --- | --- |\n"+
		"| DH-E-CODEX-1 | Windows | acceptance | win | 0123abcd | passed | `run` |\n"+
		"| DH-E-UTIL-1 | Windows | gate | win | 0123abcd | passed | `run` |\n")
	rec, err := closure.ReadRecord(root, closure.M5Story, "DH-S-58")
	if err != nil {
		t.Fatal(err)
	}
	got := lintM5Evidence(root, rec)
	if len(got) != 2 || !m4Contains(got[0], rel+":5:", "secret shape (github-token)") ||
		!m4Contains(got[1], rel+":11:", "DH-E-CODEX-1", "no external program version and no account class", "TEC-5 rule 6, INV-M5-14") {
		t.Errorf("lint: %q, want the secret at line 5 and the two missing fields of DH-E-CODEX-1", got)
	}
	if strings.Contains(strings.Join(got, "\n"), secret) {
		t.Errorf("lint echoes the matched value: %q", got)
	}

	clean := strings.Replace(strings.Replace(mustRead(t, filepath.Join(root, filepath.FromSlash(rel))), "the run used "+secret, "the run used a test account", 1),
		"| Artifacts |\n| --- |", "| Artifacts | Versions | Account class |\n| --- | --- | --- |", 1)
	clean = strings.Replace(clean, "| passed | `run` |\n| DH-E-UTIL-1", "| passed | `run` | codex 0.40.0 | ChatGPT Plus |\n| DH-E-UTIL-1", 1)
	clean = strings.Replace(clean, "| gate | win | 0123abcd | passed | `run` |", "| gate | win | 0123abcd | passed | `run` | -- | -- |", 1)
	writeFile(t, filepath.Join(root, filepath.FromSlash(rel)), clean)
	if rec, err = closure.ReadRecord(root, closure.M5Story, "DH-S-58"); err != nil {
		t.Fatal(err)
	}
	if got := lintM5Evidence(root, rec); len(got) != 0 {
		t.Errorf("lint of a record naming versions and account class: %q, want none", got)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
