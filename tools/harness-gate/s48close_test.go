package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// s48Tree is a scratch repository whose DH-S-48 record is src.
func s48Tree(t *testing.T, src string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(closure.RecordPath("harness:DSH-M4", acceptance.S48Stage)))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// Scenario: Closure needs every required row, end to end. "harness-gate close --story
// harness:DSH-M4 --stage DH-S-48" closes the golden record whose 74 required rows
// pass; a copy with one Chromium row fail is refused naming that row; the committed
// record, whose rows have not run, is refused as not yet closed with every row open.
func TestCloseCommandDHS48(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("closure", "testdata", "dhs48_closure", "closed", "DH-S-48.md"))
	if err != nil {
		t.Fatal(err)
	}
	golden := strings.ReplaceAll(string(src), "\r\n", "\n")
	args := func(sub, root string) []string {
		return []string{sub, "--root", root, "--story", "harness:DSH-M4", "--stage", acceptance.S48Stage}
	}

	root := s48Tree(t, golden)
	for _, sub := range []string{"ready", "close"} {
		if code, stdout, stderr := runClosureGate(t, args(sub, root)...); code != 0 || stderr != "" || !strings.Contains(stdout, acceptance.S48Stage) {
			t.Errorf("golden record: %s exits %d, want 0\nstdout:\n%sstderr:\n%s", sub, code, stdout, stderr)
		}
	}
	if _, stdout, _ := runClosureGate(t, args("close", root)...); !strings.Contains(stdout, `closed; every required ClosureRecord row passed and the status line reads "closed at 0123abcd"`) {
		t.Errorf("golden record: close output\n%s", stdout)
	}

	const row = "| DH-E-UIKIT-3 | 48.5 | Windows | none | `s48-win-0123abcd` | 0123abcd |"
	if strings.Count(golden, row+" pass |") != 1 {
		t.Fatalf("golden record holds %q not once", row)
	}
	root = s48Tree(t, strings.Replace(golden, row+" pass |", row+" fail (preflight: chromium) |", 1))
	code, stdout, _ := runClosureGate(t, args("close", root)...)
	if code != 1 || !strings.Contains(stdout, "REFUSED "+closure.ClosedButNotReady+", 1 blocker:") || !strings.Contains(stdout, "DH-E-UIKIT-3 [Windows]") {
		t.Errorf("one Chromium row fail: close exits %d, want 1 refusing %s on DH-E-UIKIT-3\n%s", code, closure.ClosedButNotReady, stdout)
	}
	if code, _, _ := runClosureGate(t, args("ready", root)...); code != 1 {
		t.Errorf("one Chromium row fail: ready exits %d, want 1", code)
	}

	repo := filepath.Join("..", "..")
	code, stdout, _ = runClosureGate(t, args("close", repo)...)
	want := len(acceptance.S48Rows())
	if code != 1 || !strings.Contains(stdout, "REFUSED "+closure.NotYetClosed) || strings.Count(stdout, "a required row that is not pass keeps DH-S-48 open") != want {
		t.Errorf("committed record: close exits %d, want 1 refusing %s with each of the %d required rows open\n%s", code, closure.NotYetClosed, want, stdout)
	}

	if code, _, stderr := runClosureGate(t, append(args("close", root), "--built")...); code != 2 || !strings.Contains(stderr, "without --built") {
		t.Errorf("--built: exits %d, want 2; stderr: %s", code, stderr)
	}
	if code, _, stderr := runClosureGate(t, "close", "--root", root, "--story", "harness:DSH-M4", "--stage", "DH-S-47"); code != 2 || !strings.Contains(stderr, "closes: DH-S-48") {
		t.Errorf("DH-S-47: exits %d, want 2 naming the stages that close here; stderr: %s", code, stderr)
	}
	if code, stdout, _ := runClosureGate(t, args("close", t.TempDir())...); code != 1 || !strings.Contains(stdout, "REFUSED record-unreadable") {
		t.Errorf("no record: exits %d, want 1 refusing record-unreadable\n%s", code, stdout)
	}
}
