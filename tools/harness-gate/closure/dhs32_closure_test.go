package closure

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// dhs32ClosureFixture is the committed golden DH-S-32 record with 17 pass rows.
var dhs32ClosureFixture = filepath.Join("testdata", "dhs32_closure", "closed", "DH-S-32.md")

func parseS32(t *testing.T, path, src string) *Record {
	t.Helper()
	rec, err := ParseDocument(path, strings.NewReader(src), S32ClosureHeading)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func readS32Fixture(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile(dhs32ClosureFixture)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(src), "\r\n", "\n")
}

// s32Mutate replaces the one line of src holding old with new.
func s32Mutate(t *testing.T, src, old, new string) string {
	t.Helper()
	if n := strings.Count(src, old); n != 1 {
		t.Fatalf("fixture holds %q %d times, want once", old, n)
	}
	return strings.Replace(src, old, new, 1)
}

// s32States is ReadStageStates over a scratch repository whose DH-S-32 record is src.
func s32States(t *testing.T, src string) StageState {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(RecordPath("harness:DSH-M4", "DH-S-32")))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := ReadStageStates(root, &acceptance.Index{}, []string{"DH-S-32"})
	if err != nil {
		t.Fatal(err)
	}
	return st["DH-S-32"]
}

// Scenario: Closure needs all 17 passes. The committed golden record with 17 pass
// rows is closed; a copy with one row changed to fail (preflight: chromium) is open,
// naming that row, and does not admit a stage that needs DH-S-32 closed.
func TestDHS32ClosureNeedsAll17Passes(t *testing.T) {
	src := readS32Fixture(t)
	rec := parseS32(t, dhs32ClosureFixture, src)
	if b := S32Ready(rec); len(b) != 0 || S32State(rec) != "closed" {
		t.Fatalf("golden record: state %s, blockers %q; want closed with none", S32State(rec), b)
	}
	if st := s32States(t, src); !st.Closed || st.ClosedAt != "0123abcd" {
		t.Errorf("golden record: state %+v, want closed at 0123abcd", st)
	}

	failed := s32Mutate(t, src,
		"| DH-E-UICONV-5 | 32.6 | Linux (WSL) | none | `s32-wsl-0123abcd` | 0123abcd | pass |",
		"| DH-E-UICONV-5 | 32.6 | Linux (WSL) | none | `s32-wsl-0123abcd` | 0123abcd | fail (preflight: chromium) |")
	dir := t.TempDir()
	mutated := filepath.Join(dir, "DH-S-32.md")
	if err := os.WriteFile(mutated, []byte(failed), 0o644); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(mutated)
	if err != nil {
		t.Fatal(err)
	}
	rec = parseS32(t, mutated, string(data))
	refusal, b := S32Close(rec)
	if S32State(rec) != "open" || refusal != ClosedButNotReady || len(b) != 1 || !containsAll(b[0], "DH-E-UICONV-5", "chromium", "M4-DOD-3") {
		t.Errorf("one row fail (preflight: chromium): state %s, refusal %q, blockers %q; want open naming DH-E-UICONV-5 and chromium", S32State(rec), refusal, b)
	}
	if st := s32States(t, string(data)); st.Closed {
		t.Errorf("one row failed: state %+v, want not closed", st)
	}

	// A missing row and an open status line are open too.
	dropped := s32Mutate(t, src, "| DH-E-PTC-1 | 32.11 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |\n", "")
	if b := S32Ready(parseS32(t, "dropped", dropped)); len(b) != 1 || !containsAll(b[0], "DH-E-PTC-1", "no ClosureRecord row") {
		t.Errorf("PTC-1 row deleted: blockers %q, want one naming DH-E-PTC-1", b)
	}
	if got := S32State(parseS32(t, "open", s32Mutate(t, src, "Closure status: closed at 0123abcd", "Closure status: open"))); got != "open" {
		t.Errorf("status line open: state %s, want open", got)
	}
	// The macOS half reads only the D-2 label.
	mac := s32Mutate(t, src, "| macOS | -- | -- | -- | not run (macos-return-stage) |", "| macOS | none | `s32-mac` | 0123abcd | pass |")
	if b := S32Ready(parseS32(t, "mac", mac)); len(b) != 1 || !containsAll(b[0], "DH-E-UTIL-4", "macos-return-stage", "D-2") {
		t.Errorf("macOS half pass: blockers %q, want the D-2 blocker", b)
	}
}

// s32IndexEntry is the committed acceptance index's DH-S-32 entry of id.
func s32IndexEntry(t *testing.T, id string) (acceptance.Entry, bool) {
	t.Helper()
	x, err := acceptance.ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := x.Stage("DH-S-32")
	for _, e := range st.Scenarios {
		if e.ID == id {
			return e, true
		}
	}
	return acceptance.Entry{}, false
}

// Scenario: Replay result never counts. A row whose run id points at an llm/replay
// run, or a real-model row that ran keyless, is rejected as a replay pass (M4-C-20).
func TestDHS32ReplayNeverCounts(t *testing.T) {
	src := readS32Fixture(t)
	for _, tc := range []struct{ name, old, new string }{
		{"llm/replay run id",
			"| DH-E-PTC-1 | 32.11 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |",
			"| DH-E-PTC-1 | 32.11 | Linux (WSL) | claude-session | `llm/replay-0123abcd` | 0123abcd | pass |"},
		{"real-model row recorded keyless",
			"| DH-E-VIEW-3 | 32.2 | Linux (WSL) | claude-session | `s32-wsl-0123abcd` | 0123abcd | pass |",
			"| DH-E-VIEW-3 | 32.2 | Linux (WSL) | none | `s32-wsl-0123abcd` | 0123abcd | pass |"},
	} {
		rec := parseS32(t, tc.name, s32Mutate(t, src, tc.old, tc.new))
		b := S32Ready(rec)
		if S32State(rec) != "open" || len(b) != 1 || !containsAll(b[0], "replay pass rejected", "M4-C-20") {
			t.Errorf("%s: state %s, blockers %q; want open with one M4-C-20 replay blocker", tc.name, S32State(rec), b)
		}
		if st := s32States(t, s32Mutate(t, src, tc.old, tc.new)); st.Closed {
			t.Errorf("%s: state %+v, want not closed", tc.name, st)
		}
	}
	// The keyless browser row DH-E-UICONV-5 is indexed evidence: replay; its replayed
	// turn is the prescribed fixture, so an llm/replay run id passes it.
	keyless := s32Mutate(t, src,
		"| DH-E-UICONV-5 | 32.6 | Linux (WSL) | none | `s32-wsl-0123abcd` | 0123abcd | pass |",
		"| DH-E-UICONV-5 | 32.6 | Linux (WSL) | none | `llm/replay-0123abcd` | 0123abcd | pass |")
	if rec := parseS32(t, "keyless", keyless); S32State(rec) != "closed" {
		t.Errorf("DH-E-UICONV-5 on an llm/replay run: state %s, blockers %q; want closed", S32State(rec), S32Ready(rec))
	}
	if e, ok := s32IndexEntry(t, "DH-E-UICONV-5"); !ok || e.Evidence != acceptance.EvidenceReplay || e.Credential != acceptance.CredentialNone {
		t.Errorf("index entry of DH-E-UICONV-5 = %+v, want credential none, evidence replay", e)
	}
	// The exemption covers only rows the index gives replay evidence: every keyless
	// DH-S-32 row is indexed evidence: replay.
	for _, r := range acceptance.S32Rows {
		if e, _ := s32IndexEntry(t, r.ID); r.Credential == acceptance.CredentialNone && e.Evidence != acceptance.EvidenceReplay {
			t.Errorf("%s is keyless in acceptance.S32Rows but indexed evidence %q; only a replay entry may pass on a replay run", r.ID, e.Evidence)
		}
	}
	for run, want := range map[string]bool{
		"llm/replay": true, "replay-7": true, "s32-replay-1": true, "LLM/REPLAY/run-3": true,
		"s32-wsl-0123abcd": false, "replayed-7": false, "": false,
	} {
		if got := ReplayRunID(run); got != want {
			t.Errorf("ReplayRunID(%q) = %v, want %v", run, got, want)
		}
	}
}

// The committed DH-S-32 record holds the ClosureRecord of all 18 rows (17 required
// plus the macOS half of DH-E-UTIL-4), and reads closed exactly when it holds.
func TestDHS32CommittedClosureRecord(t *testing.T) {
	path := filepath.Join("..", "..", "..", filepath.FromSlash(RecordPath("harness:DSH-M4", "DH-S-32")))
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rec := parseS32(t, path, string(src))
	table := rec.Extra[S32ClosureHeading]
	if table == nil || !table.Present || len(table.Rows) != len(acceptance.S32Rows)+1 {
		t.Fatalf("%s: want a %q table of %d rows", path, S32ClosureHeading, len(acceptance.S32Rows)+1)
	}
	b := S32Ready(rec)
	if closed := rec.Status == StatusClosed; closed != (len(b) == 0) {
		t.Errorf("%s reads %s, but its ClosureRecord has %d blockers: %q", path, rec.Status, len(b), b)
	}
}
