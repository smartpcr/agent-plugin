package closure

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// dhs48ClosureFixture is the committed golden DH-S-48 record with every required row pass.
var dhs48ClosureFixture = filepath.Join("testdata", "dhs48_closure", "closed", "DH-S-48.md")

func parseS48(t *testing.T, path, src string) *Record {
	t.Helper()
	rec, err := ParseDocument(path, strings.NewReader(src), S48ClosureHeading)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func readS48Fixture(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile(dhs48ClosureFixture)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(src), "\r\n", "\n")
}

// s48States is ReadStageStates over a scratch repository whose DH-S-48 record is src.
func s48States(t *testing.T, src string) StageState {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(RecordPath("harness:DSH-M4", acceptance.S48Stage)))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := ReadStageStates(root, &acceptance.Index{}, []string{acceptance.S48Stage})
	if err != nil {
		t.Fatal(err)
	}
	return st[acceptance.S48Stage]
}

// Scenario: Closure needs every required row. The golden DH-S-48 record with every
// required row pass is closed; a copy in t.TempDir() with one Chromium row fail is
// open, naming that row; the committed record, whose rows have not run, is open.
func TestDHS48ClosureNeedsEveryRequiredRow(t *testing.T) {
	src := readS48Fixture(t)
	rec := parseS48(t, dhs48ClosureFixture, src)
	if b := S48Ready(rec); len(b) != 0 || S48State(rec) != "closed" {
		t.Fatalf("golden record: state %s, blockers %q; want closed with none", S48State(rec), b)
	}
	if n := len(rec.Extra[S48ClosureHeading].Rows); n != len(acceptance.S48Rows())+4 {
		t.Fatalf("golden record: %d rows, want the %d required rows and 4 macOS or Safari rows", n, len(acceptance.S48Rows()))
	}
	if st := s48States(t, src); !st.Closed || st.ClosedAt != "0123abcd" {
		t.Errorf("golden record: state %+v, want closed at 0123abcd", st)
	}

	failed := s32Mutate(t, src,
		"| DH-E-UIKIT-3 | 48.5 | Windows | none | `s48-win-0123abcd` | 0123abcd | pass |",
		"| DH-E-UIKIT-3 | 48.5 | Windows | none | `s48-win-0123abcd` | 0123abcd | fail (preflight: chromium) |")
	mutated := filepath.Join(t.TempDir(), "DH-S-48.md")
	if err := os.WriteFile(mutated, []byte(failed), 0o644); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(mutated)
	if err != nil {
		t.Fatal(err)
	}
	rec = parseS48(t, mutated, string(data))
	refusal, b := S48Close(rec)
	if S48State(rec) != "open" || refusal != ClosedButNotReady || len(b) != 1 || !containsAll(b[0], "DH-E-UIKIT-3", "Windows", "chromium", "M4-DOD-3") {
		t.Errorf("one Chromium row fail: state %s, refusal %q, blockers %q; want open naming DH-E-UIKIT-3", S48State(rec), refusal, b)
	}
	if st := s48States(t, string(data)); st.Closed {
		t.Errorf("one row failed: state %+v, want not closed", st)
	}

	for _, tc := range []struct{ name, old, new, want string }{
		{"missing row",
			"| DH-E-UICONV-7 | 48.15 | Windows | none | `s48-win-0123abcd` | 0123abcd | pass |\n", "",
			"no ClosureRecord row"},
		{"Safari row pass",
			"| DH-E-LEXICAL-1 | 48.6 | macOS (Safari) | -- | -- | -- | not run (macos-return-stage) |",
			"| DH-E-LEXICAL-1 | 48.6 | macOS (Safari) | none | `s48-mac` | 0123abcd | pass |",
			"D-2"},
		{"real-model row on replay",
			"| DH-E-LLM-5 | 48.10 | Linux (WSL) | claude-session | `s48-wsl-0123abcd` | 0123abcd | pass |",
			"| DH-E-LLM-5 | 48.10 | Linux (WSL) | claude-session | `llm/replay-1` | 0123abcd | pass |",
			"M4-C-20"},
		{"clean-VM row on Linux",
			"| DH-E-UTIL-3 | 48.1 | Windows | none | `s48-win-0123abcd` | 0123abcd | pass |",
			"| DH-E-UTIL-3 | 48.1 | Windows | none | `s48-win-0123abcd` | 0123abcd | pass |\n| DH-E-UTIL-3 | 48.1 | Linux (WSL) | none | `s48-wsl-0123abcd` | 0123abcd | pass |",
			"no \"Linux (WSL)\" half"},
	} {
		b := S48Ready(parseS48(t, tc.name, s32Mutate(t, src, tc.old, tc.new)))
		if len(b) != 1 || !strings.Contains(b[0], tc.want) {
			t.Errorf("%s: blockers %q, want one naming %q", tc.name, b, tc.want)
		}
	}

	committed := readRepoFile(t, RecordPath("harness:DSH-M4", acceptance.S48Stage))
	rec = parseS48(t, "DH-S-48.md", committed)
	if got := S48State(rec); got != "open" {
		t.Errorf("committed DH-S-48 record: state %s, want open (no row has run)", got)
	}
	if n := len(rec.Extra[S48ClosureHeading].Rows); n != len(acceptance.S48Rows())+4 {
		t.Errorf("committed DH-S-48 record: %d ClosureRecord rows, want %d", n, len(acceptance.S48Rows())+4)
	}
	if b := S48Ready(rec); len(b) != len(acceptance.S48Rows()) {
		t.Errorf("committed DH-S-48 record: %d blockers, want one per required row (%d): %q", len(b), len(acceptance.S48Rows()), b)
	}
}
