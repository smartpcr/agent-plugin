package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseVetOutput reads findings in module-relative and absolute form, skips
// package headers, and returns anything else as unexplained.
func TestParseVetOutput(t *testing.T) {
	root := t.TempDir()
	mod := filepath.Join(root, "src", "m")
	abs := filepath.Join(mod, "b", "y_test.go")
	out := "# example.com/m/a\n" +
		filepath.Join("a", "x_test.go") + ":12:3: time.Sleep in a test file (QG-4)\r\n" +
		"go: downloading example.com/dep v1.0.0\n" +
		"\n" +
		abs + ":7:2: goroutine started in a test (QG-5)\n" +
		"vet: some build failure\n"
	got, unexplained := parseVetOutput(out, root, mod)
	want := []VetFinding{
		{File: "src/m/a/x_test.go", Line: 12, Col: 3, Message: "time.Sleep in a test file (QG-4)"},
		{File: "src/m/b/y_test.go", Line: 7, Col: 2, Message: "goroutine started in a test (QG-5)"},
	}
	if len(got) != len(want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("finding %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if len(unexplained) != 1 || unexplained[0] != "vet: some build failure" {
		t.Errorf("unexplained = %q, want the build failure line only", unexplained)
	}
}

// TestVetBaselineCheck: findings within the allowance are known, a key over its
// allowance reports every finding of that key as new, and missing findings are
// removable. Lines do not matter.
func TestVetBaselineCheck(t *testing.T) {
	sleep := "time.Sleep in a test file (QG-4)"
	b := VetBaseline{{"a_test.go", sleep}: 2, {"gone_test.go", sleep}: 1}
	res := b.Check([]VetFinding{
		{File: "a_test.go", Line: 90, Col: 1, Message: sleep},
		{File: "a_test.go", Line: 5, Col: 1, Message: sleep},
		{File: "b_test.go", Line: 3, Col: 1, Message: sleep},
		{File: "b_test.go", Line: 4, Col: 1, Message: sleep},
	})
	if res.Known != 2 || len(res.New) != 2 || res.Removable != 1 {
		t.Fatalf("check = %+v, want 2 known, 2 new (b_test.go), 1 removable", res)
	}
	if res.New[0].File != "b_test.go" || res.New[0].Line != 3 {
		t.Errorf("new = %v, want b_test.go sorted by line", res.New)
	}
	over := b.Check([]VetFinding{
		{File: "a_test.go", Line: 1, Col: 1, Message: sleep},
		{File: "a_test.go", Line: 2, Col: 1, Message: sleep},
		{File: "a_test.go", Line: 3, Col: 1, Message: sleep},
	})
	if len(over.New) != 3 || over.Known != 0 {
		t.Errorf("over allowance: %+v, want all three of a_test.go new", over)
	}
}

// TestVetBaselineShrinkNeverGrows: Shrink lowers and removes entries, and refuses
// to add a finding the baseline does not allow.
func TestVetBaselineShrinkNeverGrows(t *testing.T) {
	m := "unchecked type assertion"
	b := VetBaseline{{"a.go", m}: 3, {"b.go", m}: 1}
	next, refused := b.Shrink([]VetFinding{
		{File: "a.go", Line: 1, Message: m},
		{File: "c.go", Line: 1, Message: m},
	})
	if len(next) != 1 || next[vetKey{"a.go", m}] != 1 || refused != 1 {
		t.Errorf("shrink = %v, refused %d; want only a.go at 1, c.go refused", next, refused)
	}
	grown := b.Grow([]VetFinding{
		{File: "a.go", Line: 1, Message: m},
		{File: "c.go", Line: 1, Message: m},
	})
	if len(grown) != 3 || grown[vetKey{"a.go", m}] != 3 || grown[vetKey{"b.go", m}] != 1 || grown[vetKey{"c.go", m}] != 1 {
		t.Errorf("grow = %v, want a.go 3 and b.go 1 kept, c.go 1 added", grown)
	}
}

// TestVetBaselineRoundTrip writes a baseline and reads it back; a malformed or
// duplicate line is an error, and a missing file is an empty baseline.
func TestVetBaselineRoundTrip(t *testing.T) {
	root := t.TempDir()
	if b, err := ReadVetBaseline(root); err != nil || len(b) != 0 {
		t.Fatalf("missing file: %v, %v; want empty baseline", b, err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools", "harness-gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := VetBaseline{{"src/x_test.go", "msg: with colon (QG-4)"}: 2, {"src/a.go", "other"}: 1}
	if err := WriteVetBaseline(root, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadVetBaseline(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || got[vetKey{"src/x_test.go", "msg: with colon (QG-4)"}] != 2 {
		t.Errorf("round trip = %v, want %v", got, want)
	}
	path := filepath.Join(root, filepath.FromSlash(VetBaselinePath))
	for name, body := range map[string]string{
		"malformed": "two\tsrc/a.go\tm\n",
		"zero":      "0\tsrc/a.go\tm\n",
		"duplicate": "1\tsrc/a.go\tm\n2\tsrc/a.go\tm\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadVetBaseline(root); err == nil {
			t.Errorf("%s: read succeeded, want an error", name)
		}
	}
}

// TestVetGateHonoursTheBaselineOnlyForKnownFindings runs the built gate through vet
// on a module with one nosleep finding: with no baseline it fails, with the finding
// in the baseline it passes, and with a second sleep added to the same file it fails
// again and names the file (DH-ADR-42).
func TestVetGateHonoursTheBaselineOnlyForKnownFindings(t *testing.T) {
	requireSelfGate(t)
	root := t.TempDir()
	test := "package x\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestX(t *testing.T) {\n\ttime.Sleep(1)\n}\n"
	files := map[string]string{
		"go.mod":    "module example.com/vetbaseline\n\ngo 1.27.4\n",
		"x.go":      "// Package x is seeded for the vet baseline.\npackage x\n",
		"x_test.go": test,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, code := runGateArgs(t, "--root", root, "--through", "vet")
	assertStoppedAt(t, out, code, "vet")
	if !strings.Contains(out, "vet baseline: 1 new, 0 known") {
		t.Errorf("no baseline: output lacks the new finding count:\n%s", out)
	}

	if err := os.MkdirAll(filepath.Join(root, "tools", "harness-gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	baseline := "1\tx_test.go\ttime.Sleep in a test file: wait on virtual time (testing/synctest) or an explicit signal (QG-4)\n"
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(VetBaselinePath)), []byte(baseline), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code = runGateArgs(t, "--root", root, "--through", "vet")
	if code != 0 || !strings.Contains(out, "vet baseline: 0 new, 1 known") {
		t.Fatalf("known finding: exit %d, want 0 with 1 known:\n%s", code, out)
	}

	two := strings.Replace(test, "\ttime.Sleep(1)\n", "\ttime.Sleep(1)\n\ttime.Sleep(2)\n", 1)
	if err := os.WriteFile(filepath.Join(root, "x_test.go"), []byte(two), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code = runGateArgs(t, "--root", root, "--through", "vet")
	assertStoppedAt(t, out, code, "vet")
	if !strings.Contains(out, "x_test.go:10:") || !strings.Contains(out, "vet baseline: 2 new, 0 known") {
		t.Errorf("added finding: output does not report both findings of x_test.go as new:\n%s", out)
	}
}
