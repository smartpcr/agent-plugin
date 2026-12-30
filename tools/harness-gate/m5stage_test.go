package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m5Fixture is a committed harness:DSH-M5 fixture root: open (DH-S-48 open, batch
// 54.7 rehearsed), closed (DH-S-48's golden ClosureRecord, DH-S-49..DH-S-57 built by
// open records while built-through reads DH-S-11, batches 50.9, 52.14, 54.7 and 56.10
// counted), skeletons (the eleven stage records with a row per owed step) or unbuilt
// (DH-S-48 open, built-through DH-S-11, no other record: P-213).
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
// guarded record is not. On the unbuilt fixture (P-213) a rehearsal of a stage with a
// guarded batch starts and names what its counted run waits for; every run that
// counts, a build start and a rehearsal of any other stage are refused.
func TestM5EntryWaitsForDHS48(t *testing.T) {
	const s48 = "is refused while DH-S-48 has no closed ClosureRecord"
	unbuilt := func(prefix, stage string, needs ...int) []string {
		var out []string
		for _, n := range needs {
			out = append(out, fmt.Sprintf("%s%s: entry needs DH-S-%d built; it is not\n", prefix, stage, n))
		}
		return out
	}
	const open = "not counted: "
	seven := []int{25, 29, 31, 33, 34, 37, 43}
	refusedSeven := func(blockers int) []string {
		return append(unbuilt("  - ", "DH-S-52", seven...), fmt.Sprintf("%d blockers", blockers))
	}
	for _, c := range []struct {
		root, stage, run string
		code             int
		want             []string
	}{
		{"unbuilt", "DH-S-52", "rehearsal", 0, append(unbuilt(open, "DH-S-52", seven...), open+"DH-S-52: a guarded record marked counted "+s48, "admitted: a rehearsal never counts")},
		{"unbuilt", "DH-S-52", "counted", 1, append(refusedSeven(8), "a guarded record marked counted "+s48)},
		{"unbuilt", "DH-S-52", "closure", 1, append(refusedSeven(8), "a stage closure record "+s48)},
		{"unbuilt", "DH-S-52", "build", 1, refusedSeven(7)},
		{"unbuilt", "DH-S-50", "rehearsal", 0, []string{open + "DH-S-50: a guarded record marked counted " + s48}},
		{"unbuilt", "DH-S-54", "rehearsal", 0, unbuilt(open, "DH-S-54", 13, 26, 41, 42, 52)},
		{"unbuilt", "DH-S-56", "rehearsal", 0, unbuilt(open, "DH-S-56", 38, 44, 49, 50, 52)},
		{"unbuilt", "DH-S-51", "rehearsal", 1, append(unbuilt("  - ", "DH-S-51", 35, 43), "2 blockers")},
		{"unbuilt", "DH-S-59", "rehearsal", 1, []string{"entry needs DH-S-58 closed", "DH-S-48 has no closed ClosureRecord (D-M5-1)"}},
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
		if c.code != 0 && (strings.Contains(out, "admitted") || strings.Contains(out, open)) {
			t.Errorf("entry %s %s --run %q is refused, yet prints an admission:\n%s", c.root, c.stage, c.run, out)
		}
	}
	for _, args := range [][]string{
		{"--story", closure.M5Story, "--run", "build"},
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

// The story-wide entry is closure.Entries[harness:DSH-M5]: harness:DSH-M4 closed, read
// from DH-S-48's ClosureRecord (D-M5-1).
func TestM5StoryEntryIsDHS48Closed(t *testing.T) {
	for root, want := range map[string]struct {
		code int
		out  []string
	}{
		"open":   {1, []string{"harness:DSH-M4 is not closed (D-M5-1)", "DH-S-48.md reads \"Closure status: open\"; want closed"}},
		"closed": {0, []string{"harness:DSH-M4 is closed", "DH-S-48.md reads closed on a ClosureRecord that passes close"}},
	} {
		if code, out := runM5(t, entryCmd, "--root", m5Fixture(root), "--story", closure.M5Story); code != want.code || !m4Contains(out, want.out...) {
			t.Errorf("entry --story %s on %s: exit %d\n%s\nwant %d naming %q", closure.M5Story, root, code, out, want.code, want.out)
		}
	}
}

// Scenario: an open build stage whose record gives every owed step a commit is built
// for an entry line, with built-through left at DH-S-11 (tech-spec sec. 0.2: built
// never waits for a guarded or DH-S-58 scenario); a step without its commit makes the
// DH-S-58 entry name that stage.
func TestM5EntryInfersBuiltFromOpenRecords(t *testing.T) {
	root := m5Scratch(t, "closed")
	path := filepath.Join(root, filepath.FromSlash(closure.RecordPath(closure.M5Story, "DH-S-53")))
	writeFile(t, path, strings.Replace(mustRead(t, path), "| 53.7 | -- | 0123abcd |", "| 53.7 | -- |  |", 1))
	code, out := runM5(t, entryCmd, "--root", root, "--story", closure.M5Story, "--stage", "DH-S-58")
	if code != 1 || !m4Contains(out, "entry needs DH-S-53 built; it is not") || strings.Contains(out, "DH-S-49 built") {
		t.Errorf("entry DH-S-58 with step 53.7 uncommitted: exit %d\n%s\nwant 1 naming DH-S-53 only", code, out)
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
	if !m4Contains(out, "built, not done (tech-spec sec. 0.2, M5-EV-9), 1:", "DH-D-STORE-9 built, not done on Windows (DH-E-STORE-4: open (credential policy))") || strings.Contains(out, "no design document names") {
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

// m5Scratch is a temporary copy of the committed fixture name.
func m5Scratch(t *testing.T, name string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS(m5Fixture(name))); err != nil {
		t.Fatal(err)
	}
	return root
}

// Scenario: a guarded record marked counted is refused while DH-S-48 is open
// (D-M5-1), whatever its status line reads: records fails on an open DH-S-50 record
// marked counted and passes it marked rehearsal.
func TestM5RecordsRefuseCountedWhileDHS48Open(t *testing.T) {
	root := m5Scratch(t, "skeletons")
	path := filepath.Join(root, filepath.FromSlash(closure.RecordPath(closure.M5Story, "DH-S-50")))
	skeleton := mustRead(t, path)
	for kind, wantCode := range map[string]int{"counted": 1, "rehearsal": 0} {
		writeFile(t, path, strings.Replace(skeleton, "Closure status: open\n", "Closure status: open\nRun kind: "+kind+"\n", 1))
		code, out := runM5(t, recordsCmd, "--root", root, "--story", closure.M5Story)
		if code != wantCode || (wantCode == 1 && !m4Contains(out, "DH-S-50.md: Run kind reads counted", "DH-S-48 has no closed ClosureRecord", "D-M5-1")) {
			t.Errorf("records with DH-S-50 marked %s: exit %d\n%s\nwant %d", kind, code, out, wantCode)
		}
	}
}

// Scenario: no DH-S-58 or DH-S-59 run is recorded while DH-S-48 is open (D-M5-1),
// with no Run kind marker and an open status line: records fails on an acceptance row
// added to either skeleton, passes a gate row and the empty skeletons, and the same
// run is admitted once DH-S-48 closes.
func TestM5RecordsRefuseLateStageRunsWhileDHS48Open(t *testing.T) {
	t.Parallel()
	const run = "| DH-E-CODEX-1 | Windows | acceptance | win | 0123abcd | passed | `run` | codex 0.40.0 | ChatGPT Plus |\n"
	const gate = "| DH-E-UTIL-1 | Windows | gate | win | 0123abcd | passed | `gate` | -- | -- |\n"
	for _, stage := range []string{"DH-S-58", "DH-S-59"} {
		root := m5Scratch(t, "skeletons")
		path := filepath.Join(root, filepath.FromSlash(closure.RecordPath(closure.M5Story, stage)))
		skeleton := mustRead(t, path)
		header := "| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n"
		for row, wantCode := range map[string]int{run: 1, gate: 0} {
			writeFile(t, path, strings.Replace(skeleton, header, header+row, 1))
			code, out := runM5(t, recordsCmd, "--root", root, "--story", closure.M5Story)
			if code != wantCode || (wantCode == 1 && !m4Contains(out, stage+".md:", "DH-E-CODEX-1 reads \"passed\", a recorded run", "DH-S-48 has no closed ClosureRecord", "D-M5-1")) {
				t.Errorf("records with %s holding %q: exit %d\n%s\nwant %d", stage, row, code, out, wantCode)
			}
		}
		writeFile(t, path, strings.Replace(skeleton, header, header+run, 1))
		closed := closure.StageState{Built: true, Closed: true, ClosedAt: "0123abcd"}
		if got := closure.CheckM5Records(root, &acceptance.Index{}, closed, nil); len(got) != 0 {
			t.Errorf("records with %s holding a run, DH-S-48 closed: %q, want none", stage, got)
		}
	}
}

// Scenario: the milestone applies the close command's evidence lint: a closed DH-S-58
// record holding a secret shape is not closed for the milestone, the same record
// without it is.
func TestM5MilestoneAppliesTheEvidenceLint(t *testing.T) {
	root := m5Scratch(t, "closed")
	path := filepath.Join(root, filepath.FromSlash(closure.RecordPath(closure.M5Story, "DH-S-58")))
	record := func(notes string) string {
		return "# DH-S-58\n\nClosure status: closed\n\nNotes: " + notes + "\n\n## Scenarios\n\n" +
			"| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |\n" +
			"| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n" +
			"| DH-E-CODEX-1 | Windows | acceptance | win | 0123abcd | passed | `run` | codex 0.40.0 | ChatGPT Plus |\n"
	}
	writeFile(t, path, record("the run used a test account"))
	if code, out := runM5(t, milestoneCmd, "--root", root, "--story", closure.M5Story); code != 1 || strings.Contains(out, "DH-S-58 is not closed") {
		t.Fatalf("milestone with a clean DH-S-58: exit %d\n%s\nwant DH-S-58 closed (other blockers only)", code, out)
	}
	writeFile(t, path, record("the run used "+"gh"+"p_"+strings.Repeat("Q7", 12)))
	if code, out := runM5(t, milestoneCmd, "--root", root, "--story", closure.M5Story); code != 1 || !m4Contains(out, "DH-S-58 is not closed ("+closure.ClosedButNotReady+")", "secret shape (github-token)") {
		t.Errorf("milestone with a secret in DH-S-58: exit %d\n%s\nwant DH-S-58 not closed naming the secret shape", code, out)
	}
}

// Scenarios: A record holding a secret shape is refused; a record without program
// version or account class is refused (M5-EV-3), also as the counted guarded record a
// later stage depends on: DH-S-50 faulted leaves batch 50.9 incomplete, so the DH-S-58
// entry is refused naming the lint, and the held-open register keeps H-15 open.
func TestM5CountedBatchesApplyTheEvidenceLint(t *testing.T) {
	root := m5Scratch(t, "closed")
	path := filepath.Join(root, filepath.FromSlash(closure.RecordPath(closure.M5Story, "DH-S-50")))
	clean := mustRead(t, path)
	if _, out := runM5(t, milestoneCmd, "--root", root, "--story", closure.M5Story); strings.Contains(out, "H-15") {
		t.Fatalf("milestone with a clean DH-S-50:\n%s\nwant H-15 closed", out)
	}
	for fault, c := range map[string]struct{ old, new, want string }{
		"secret":   {"Not a record of any run.", "Not a record of any run; it used " + "gh" + "p_" + strings.Repeat("Q7", 12) + ".", "secret shape (github-token)"},
		"versions": {"| passed | `guarded-50.9-win` | fixture-tool 1.0.0 |", "| passed | `guarded-50.9-win` | -- |", "names no external program version"},
	} {
		writeFile(t, path, strings.Replace(clean, c.old, c.new, 1))
		code, out := runM5(t, entryCmd, "--root", root, "--story", closure.M5Story, "--stage", "DH-S-58")
		if code != 1 || !m4Contains(out, "entry needs guarded batch 50.9 complete; it is incomplete", "guarded batch 50.9: docs/stories/harness-DSH-M5/evidence/DH-S-50.md:", c.want) {
			t.Errorf("entry DH-S-58 with DH-S-50 faulted (%s): exit %d\n%s\nwant 1 naming batch 50.9 and %q", fault, code, out, c.want)
		}
		if _, out := runM5(t, milestoneCmd, "--root", root, "--story", closure.M5Story); !m4Contains(out, "held-open item H-15", "held-open item H-20") {
			t.Errorf("milestone with DH-S-50 faulted (%s):\n%s\nwant H-15 and H-20 open", fault, out)
		}
	}
}

// Every M5 command judges a record with one check (m5Lint): a closed DH-S-58 whose
// excluded row proves no deliverable a design document names is refused alike by
// close, records and milestone, and accepted alike once a Proves line names one.
func TestM5UnmappedExcludedRowIsJudgedAlike(t *testing.T) {
	root := m5Scratch(t, "closed")
	writeFile(t, filepath.Join(root, filepath.FromSlash(closure.RecordPath(closure.M5Story, "DH-S-58"))), "# DH-S-58\n\nClosure status: closed\n\n## Scenarios\n\n"+
		"| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |\n"+
		"| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n"+
		"| DH-E-CODEX-1 | Windows | acceptance | win | 0123abcd | passed | `run` | codex 0.40.0 | ChatGPT Plus |\n"+
		"| DH-E-NOSUCH-1 | macOS | acceptance | -- | -- | "+closure.ResultMacOSReturnStage+" | -- | -- | -- |\n")
	const unmapped = "DH-E-NOSUCH-1 reads \"not run (macos-return-stage)\", but no design document names a deliverable it proves"
	judge := func() (closeOut, recordsOut, milestoneOut string, closeCode int) {
		closeCode, closeOut = runM5(t, func(a []string, o, e *bytes.Buffer) int { return runClose(a, o, e) }, "--root", root, "--story", closure.M5Story, "--stage", "DH-S-58")
		_, recordsOut = runM5(t, recordsCmd, "--root", root, "--story", closure.M5Story)
		_, milestoneOut = runM5(t, milestoneCmd, "--root", root, "--story", closure.M5Story)
		return
	}
	c, r, m, code := judge()
	if code != 1 || !m4Contains(c, "REFUSED "+closure.ClosedButNotReady, unmapped) || !m4Contains(r, "DH-S-58.md: reads closed but close refuses it", "DH-E-NOSUCH-1") || !m4Contains(m, "DH-S-58 is not closed", "DH-E-NOSUCH-1") {
		t.Errorf("unmapped excluded row: close exit %d\n%s\nrecords:\n%s\nmilestone:\n%s\nwant each to refuse DH-S-58 naming DH-E-NOSUCH-1", code, c, r, m)
	}
	store := filepath.Join(root, "docs", "harness", "areas", "session-store.md")
	writeFile(t, store, mustRead(t, store)+"\n#### DH-E-NOSUCH-1 A fixture scenario\n\n- **Proves.** [DH-D-STORE-9](#dh-d-store-9).\n")
	c, r, m, code = judge()
	if code != 0 || strings.Contains(r, "DH-S-58.md: reads closed") || strings.Contains(m, "DH-S-58 is not closed") || !strings.Contains(c, "DH-D-STORE-9 built, not done on macOS (DH-E-NOSUCH-1") {
		t.Errorf("mapped excluded row: close exit %d\n%s\nrecords:\n%s\nmilestone:\n%s\nwant each to accept DH-S-58", code, c, r, m)
	}
}

// Scenario: DH-S-59's entry needs DH-S-58 closed, and a status line alone does not
// close it: a DH-S-58 record reading closed that close refuses, for a failed recorded
// leg or an evidence-lint fault, makes entry --stage DH-S-59 refuse naming why; the
// same record that close accepts admits it.
func TestM5EntryDHS59NeedsDHS58ClosedByClose(t *testing.T) {
	root := m5Scratch(t, "closed")
	path := filepath.Join(root, filepath.FromSlash(closure.RecordPath(closure.M5Story, "DH-S-58")))
	record := func(notes, result string) string {
		return "# DH-S-58\n\nClosure status: closed\n\nNotes: " + notes + "\n\n## Scenarios\n\n" +
			"| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |\n" +
			"| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n" +
			"| DH-E-CODEX-1 | Windows | acceptance | win | 0123abcd | " + result + " | `run` | codex 0.40.0 | ChatGPT Plus |\n"
	}
	for name, c := range map[string]struct {
		notes, result string
		want          []string
	}{
		"failed leg": {"the run used a test account", "failed", []string{"DH-S-58.md: reads closed but close refuses it (" + closure.ClosedButNotReady + ")", "DH-E-CODEX-1"}},
		"lint fault": {"the run used " + "gh" + "p_" + strings.Repeat("Q7", 12), "passed", []string{"DH-S-58.md: reads closed but close refuses it (" + closure.ClosedButNotReady + ")", "secret shape (github-token)"}},
	} {
		writeFile(t, path, record(c.notes, c.result))
		if c.result == "failed" {
			// ReadStageStates itself, without the lint, holds DH-S-58 open.
			x, err := acceptance.ReadIndex(root)
			if err != nil {
				t.Fatal(err)
			}
			if st, err := closure.ReadStageStates(root, x, []string{"DH-S-58"}); err != nil || st["DH-S-58"].Closed {
				t.Errorf("ReadStageStates with DH-S-58 closed but not ready: %+v, %v; want not closed", st["DH-S-58"], err)
			}
		}
		code, out := runM5(t, entryCmd, "--root", root, "--story", closure.M5Story, "--stage", "DH-S-59")
		if want := append([]string{"DH-S-59 build start refused", "entry needs DH-S-58 closed"}, c.want...); code != 1 || !m4Contains(out, want...) {
			t.Errorf("entry DH-S-59 with DH-S-58 closed but not ready (%s): exit %d\n%s\nwant 1 naming %q", name, code, out, want)
		}
	}
	writeFile(t, path, record("the run used a test account", "passed"))
	if code, out := runM5(t, entryCmd, "--root", root, "--story", closure.M5Story, "--stage", "DH-S-59"); code != 0 || !strings.Contains(out, "DH-S-59 build start admitted") {
		t.Errorf("entry DH-S-59 with DH-S-58 accepted by close: exit %d\n%s\nwant 0", code, out)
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
