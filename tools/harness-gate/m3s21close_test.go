package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m3S21Cmd is `<sub> --story harness:DSH-M3 --stage DH-S-21 --built --root root`.
func m3S21Cmd(t *testing.T, root, sub string) (int, string, string) {
	t.Helper()
	return runClosureGate(t, sub, "--story", "harness:DSH-M3", "--stage", "DH-S-21", "--built", "--root", root)
}

// Stage 4.15 step 5 over the ready_s21 fixture (a complete DH-S-21 record after built
// DH-S-19 and DH-S-20 records, entered over the closed M2 tree): ready exits 0 while
// the status line reads open, close refuses not-yet-closed, and once the status line
// alone reads "closed at <sha>" close exits 0.
func TestM3S21CloseProtocol(t *testing.T) {
	root := m3EnteredTree(t, "ready_s21")
	if code, stdout, stderr := m3S21Cmd(t, root, "ready"); code != 0 || !m3Contains(stdout, []string{": ready;", "it reads open"}) {
		t.Fatalf("ready over ready_s21: exit %d, want 0\nstdout:\n%sstderr:\n%s", code, stdout, stderr)
	}
	if code, stdout, _ := m3S21Cmd(t, root, "close"); code != 1 || !strings.Contains(stdout, "REFUSED "+closure.NotYetClosed) {
		t.Errorf("close while the status line reads open: exit %d, want 1 refusing %s\n%s", code, closure.NotYetClosed, stdout)
	}
	m3Edit(t, root, "DH-S-21", "Closure status: open\n", "Closure status: closed at 0123abcd\n")
	if code, stdout, _ := m3S21Cmd(t, root, "close"); code != 0 || !strings.Contains(stdout, `: closed; every ready condition holds and the status line reads "closed at 0123abcd"`) {
		t.Errorf("close after the status line reads closed: exit %d, want 0\n%s", code, stdout)
	}
}

// Scenario "Built check over the live record" (Stage 4.15), its "otherwise" half over
// fixtures: with each condition broken alone, ready --built exits 1 with one blocker
// naming it -- a step without its commit or row, or proved by a manual check only
// (M3-C-7), coverage missing or below 85% (QG), a manual check unrecorded, a 21.13 row
// replayed or not run, the open list missing, short, duplicated or naming the wrong
// closing step (impl.md DH-S-21 "Exit evidence"), and DH-S-20 (or, through it, DH-S-19)
// not built (impl.md DH-S-21 "Entry").
func TestM3S21ReadyNamesEachBlocker(t *testing.T) {
	const cov = "Coverage: ui/render 91.2%, ui/chat 87.5%, ui/conversation 86.3%, ui/sidebar 88.0%, app/web 85.4%, testkit/web 86.9% (go test -cover; fixture)\n"
	for _, tc := range []struct {
		name, stage, old, new string
		want                  []string
	}{
		{"step without commit", "DH-S-21", "| 21.5 | DH-D-UICONV-3 | 0a1b2c3 |", "| 21.5 | DH-D-UICONV-3 |  |", []string{"step 21.5 (DH-D-UICONV-3): no commit SHA recorded"}},
		{"step row deleted", "DH-S-21", "| 21.10 | DH-D-WEBAPP-2 | 0a1b2c3 |  |\n", "", []string{"step 21.10 has no row"}},
		{"step proved by a manual check only", "DH-S-21", "| 21.1 | DH-D-UICONV-2 | 0a1b2c3 |", "| 21.1 | DH-D-UICONV-2 | manual |",
			[]string{"step 21.1 (DH-D-UICONV-2): its only proof is a manual check", "M3-C-7"}},
		{"coverage below the floor", "DH-S-21", "app/web 85.4%", "app/web 84.9%", []string{"coverage 84.9% is below 85%"}},
		{"no coverage", "DH-S-21", cov, "", []string{"no coverage recorded"}},
		{"script-tag check unrecorded", "DH-S-21", "| 21.1 | a script tag pasted as a prompt: it is inert | seen as described | operator | 0a1b2c3 | `manual` |\n", "",
			[]string{`step 21.1: manual check "a script tag pasted as a prompt: it is inert" has no row`}},
		{"real-model check unseen", "DH-S-21", "what the page showed | seen as described |", "what the page showed |  |", []string{"manual check of step 21.7", "no seen recorded"}},
		{"HUMAN-2 replayed", "DH-S-21", "| required | real-model | scratch home |", "| required | replay | scratch home |",
			[]string{"DH-E-HUMAN-2: replay evidence cannot close a real-model row (M3-C-6)"}},
		{"BOOT-2 not run", "DH-S-21", "| no-model | scratch home | 0a1b2c3 | passed |", "| no-model | scratch home |  | not run (lane down) |",
			[]string{"DH-E-BOOT-2", "not run counts as open"}},
		{"open list section absent", "DH-S-21", "## Open list\n", "## Open items\n", []string{`no "## Open list" section`}},
		{"open list item missing", "DH-S-21", "| H-12 | 34.8 | open |\n", "", []string{"held-open item H-12 has no row in ## Open list; it closes at step 34.8"}},
		{"open list wrong closing step", "DH-S-21", "| H-6 | 25.8 |", "| H-6 | 26.1 |", []string{`held-open item H-6: closing step "26.1", impl.md sec. 10.3 gives step 25.8`}},
		{"open list item twice", "DH-S-21", "| H-11 | 36.5 | open |\n", "| H-11 | 36.5 | open |\n| H-11 | step 36.5 | open |\n", []string{"held-open item H-11 is listed 2 times"}},
		{"DH-S-20 not built", "DH-S-20", "| 20.7 | DH-D-UICORE-5 | 0a1b2c3 |", "| 20.7 | DH-D-UICORE-5 |  |",
			[]string{"DH-S-20 is not built (harness-gate ready --story harness:DSH-M3 --stage DH-S-20 --built; tech-spec sec. 3.1 table (b)): step 20.7"}},
		{"DH-S-19 not built", "DH-S-19", "| 19.4 |  | 0a1b2c3 |", "| 19.4 |  |  |", []string{"DH-S-20 is not built", "DH-S-19 is not built", "step 19.4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := m3EnteredTree(t, "ready_s21")
			m3Edit(t, root, tc.stage, tc.old, tc.new)
			code, stdout, _ := m3S21Cmd(t, root, "ready")
			if b := conditionLines(stdout); code != 1 || len(b) != 1 || !m3Contains(b[0], tc.want) {
				t.Errorf("exit %d, want 1 with one blocker naming %q\n%s", code, tc.want, stdout)
			}
		})
	}
	t.Run("a closing step may carry its step prefix", func(t *testing.T) {
		root := m3EnteredTree(t, "ready_s21")
		m3Edit(t, root, "DH-S-21", "| H-8 | 41.10 |", "| H-8 | step 41.10 |")
		if code, stdout, _ := m3S21Cmd(t, root, "ready"); code != 0 {
			t.Errorf("exit %d, want 0\n%s", code, stdout)
		}
	})
	t.Run("M3 entry unmet", func(t *testing.T) {
		root := closureTree(t, filepath.Join("testdata", "entry", "m3", "m2_open"))
		if err := os.CopyFS(filepath.Join(root, "docs"), os.DirFS(filepath.Join("testdata", "closure", "m3", "ready_s21", "docs"))); err != nil {
			t.Fatal(err)
		}
		for sub, want := range map[string]string{"ready": "NOT READY", "close": "REFUSED entry-unmet"} {
			code, stdout, _ := m3S21Cmd(t, root, sub)
			if code != 1 || !m3Contains(stdout, []string{want, "records may not precede entry (M3-DEC-1)"}) {
				t.Errorf("%s: exit %d, want 1 naming M3-DEC-1\n%s", sub, code, stdout)
			}
		}
	})
}

// Scenario "Built check over the live record" (Stage 4.15; proof: golden over the
// committed live record and index, state-relative). Whatever the committed state,
// `ready --story harness:DSH-M3 --stage DH-S-21 --built` on the repository agrees with
// it: no M3 record yet, exit 1 naming the DH-S-21 record; records before the M3 entry
// passes, exit 1 naming M3-DEC-1; and whenever ready exits 0, the record also holds
// what the gate does not read: the authored-not-run rows DH-E-UICONV-2, -4 and -5,
// the 21.13 cleanup evidence and the TC-11g corpus.
func TestM3ReadyBuiltLiveRecordS21(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "test", "harness", "acceptance-index.yaml")); err != nil {
		t.Skipf("not run inside the repository: %v", err)
	}
	code, stdout, stderr := m3S21Cmd(t, root, "ready")
	t.Logf("live ready DH-S-21 --built (exit %d):\n%s", code, stdout)
	if code == 2 {
		t.Fatalf("ready exits 2: %s", stderr)
	}
	evDir := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence")
	src, err := os.ReadFile(filepath.Join(evDir, "DH-S-21.md"))
	if err != nil {
		if code != 1 || !strings.Contains(stdout, "no evidence record docs/stories/harness-DSH-M3/evidence/DH-S-21.md") {
			t.Errorf("no DH-S-21 record: ready exit %d, want 1 naming the DH-S-21 record\n%s", code, stdout)
		}
		return
	}
	if entryCode, _, _ := runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--root", root); entryCode != 0 {
		if code != 1 || !strings.Contains(stdout, "records may not precede entry (M3-DEC-1)") {
			t.Errorf("M3 records exist while the M3 entry exits %d: ready exit %d, want 1 naming M3-DEC-1\n%s", entryCode, code, stdout)
		}
		return
	}
	if code != 0 {
		if len(conditionLines(stdout)) == 0 {
			t.Errorf("ready exit %d names no blocker\n%s", code, stdout)
		}
		return
	}
	rec := strings.ReplaceAll(string(src), "\r\n", "\n")
	for _, want := range []string{"DH-E-UICONV-2", "DH-E-UICONV-4", "DH-E-UICONV-5", "TC-11g", "Cleanup evidence:"} {
		if !strings.Contains(rec, want) {
			t.Errorf("ready exits 0 but the live DH-S-21 record does not mention %q", want)
		}
	}
}
