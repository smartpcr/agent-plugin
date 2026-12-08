package acceptance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The committed fixture tools/harness-gate/acceptance/testdata/authored: DH-E-XMISC-4
// has no scenario test, DH-E-XFORGE-1's test has a preflight and no cleanup call, and
// DH-E-XCUA-1 is authored with both (M5-W-5).
func TestMissingScenarioTestsFixture(t *testing.T) {
	root := filepath.Join("testdata", "authored")
	x, err := ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := MissingScenarioTests(x, filepath.Join(root, filepath.FromSlash(ScenarioTestsDir)))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"DH-E-XFORGE-1: missing cleanup (xforge_scenario_test.go: TestXForge1)",
		"DH-E-XMISC-4: no scenario test",
	}
	var s []string
	for _, u := range got {
		s = append(s, u.String())
	}
	if strings.Join(s, "\n") != strings.Join(want, "\n") {
		t.Errorf("MissingScenarioTests = %q, want %q", s, want)
	}
	err = RequireAuthored(root, x, "DH-S-58")
	if err == nil || !strings.Contains(err.Error(), "DH-E-XMISC-4: no scenario test") || strings.Contains(err.Error(), "DH-E-XCUA-1") || strings.Contains(err.Error(), "XFORGE") {
		t.Errorf("RequireAuthored(DH-S-58) = %v, want DH-E-XMISC-4 alone named", err)
	}
	if err := RequireAuthored(root, x, "DH-S-18"); err != nil {
		t.Errorf("RequireAuthored(DH-S-18) = %v; a stage before harness:DSH-M5 has no authoring check", err)
	}
}

func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A test counts its preflight and cleanup calls anywhere in its body, by function or
// method name, closures included; a directive on a form, an entry under an earlier key
// and a missing directory are handled; a file without the build constraint is an error.
func TestMissingScenarioTestsCalls(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		writeTestFile(t, filepath.Join(dir, name), "//go:build scenario\n\npackage scenarios\n\nimport \"testing\"\n\n"+body)
	}
	write("a_scenario_test.go", "//dsh:scenario DH-E-XHOOKS-1\nfunc TestA(t *testing.T) {\n\tenv.Preflight(t)\n\tdefer func() { cleanupHome(t) }()\n}\n")
	write("b_scenario_test.go", "//dsh:scenario DH-E-XHOOKS-2\nfunc TestB(t *testing.T) {\n\tt.Cleanup(nil)\n}\n\n//dsh:scenario-form DH-E-XHOOKS-3\nfunc TestC(t *testing.T) {\n\tPreflight(t)\n\tt.Cleanup(nil)\n}\n")
	x := &Index{Stages: []Stage{
		{ID: "DH-S-48", Scenarios: []Entry{{ID: "DH-E-API-5"}}},
		{ID: "DH-S-58", Scenarios: []Entry{{ID: "DH-E-XHOOKS-1"}, {ID: "DH-E-XHOOKS-2"}, {ID: "DH-E-XHOOKS-3"}}},
	}}
	got, err := MissingScenarioTests(x, dir)
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, u := range got {
		s = append(s, u.String())
	}
	want := "DH-E-XHOOKS-2: missing preflight (b_scenario_test.go: TestB)|DH-E-XHOOKS-3: no scenario test"
	if strings.Join(s, "|") != want {
		t.Errorf("MissingScenarioTests = %q, want %q", strings.Join(s, "|"), want)
	}
	if got, err := MissingScenarioTests(x, filepath.Join(dir, "absent")); err != nil || len(got) != 3 {
		t.Errorf("missing dir: %v, %v; want all three M5 scenarios unauthored", got, err)
	}
	// Subpackages are walked as the scenario-index gate's scan walks them, skipping
	// testdata, vendor, hidden directories and nested modules.
	for _, sub := range []string{"xforge", "testdata", "vendor", ".hidden", "nested"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("xforge/d_scenario_test.go", "//dsh:scenario DH-E-XHOOKS-3\nfunc TestD(t *testing.T) {\n\tt.Cleanup(nil)\n}\n")
	writeTestFile(t, filepath.Join(dir, "nested", "go.mod"), "module n\n")
	for _, sub := range []string{"testdata", "vendor", ".hidden", "nested"} {
		writeTestFile(t, filepath.Join(dir, sub, "e_scenario_test.go"), "broken")
	}
	got, err = MissingScenarioTests(x, dir)
	s = nil
	for _, u := range got {
		s = append(s, u.String())
	}
	want = "DH-E-XHOOKS-2: missing preflight (b_scenario_test.go: TestB)|DH-E-XHOOKS-3: missing preflight (xforge/d_scenario_test.go: TestD)"
	if err != nil || strings.Join(s, "|") != want {
		t.Errorf("subpackage: MissingScenarioTests = %q, %v; want %q", strings.Join(s, "|"), err, want)
	}
	writeTestFile(t, filepath.Join(dir, "c_scenario_test.go"), "package scenarios\n")
	if _, err := MissingScenarioTests(x, dir); err == nil || !strings.Contains(err.Error(), "c_scenario_test.go") {
		t.Errorf("file without //go:build scenario: %v, want an error naming it", err)
	}
}

// A directive on anything go test does not run as a test is an error naming the file,
// never an authored scenario, even when the function calls a preflight and a cleanup.
func TestMissingScenarioTestsNotATest(t *testing.T) {
	const calls = "{\n\tPreflight(t)\n\tt.Cleanup(nil)\n}\n"
	cases := map[string]string{
		"helper":      "//dsh:scenario DH-E-XHOOKS-1\nfunc helper(t *testing.T) " + calls,
		"method":      "type s struct{}\n\n//dsh:scenario DH-E-XHOOKS-1\nfunc (s) TestA(t *testing.T) " + calls,
		"lower-case":  "//dsh:scenario DH-E-XHOOKS-1\nfunc Testa(t *testing.T) " + calls,
		"no param":    "//dsh:scenario DH-E-XHOOKS-1\nfunc TestA() {\n\tvar t *testing.T\n\tPreflight(t)\n\tt.Cleanup(nil)\n}\n",
		"benchmark":   "//dsh:scenario DH-E-XHOOKS-1\nfunc TestA(t *testing.B) " + calls,
		"two params":  "//dsh:scenario DH-E-XHOOKS-1\nfunc TestA(t *testing.T, n int) " + calls,
		"result":      "//dsh:scenario DH-E-XHOOKS-1\nfunc TestA(t *testing.T) error {\n\tPreflight(t)\n\tt.Cleanup(nil)\n\treturn nil\n}\n",
		"generic":     "//dsh:scenario DH-E-XHOOKS-1\nfunc TestA[P any](t *testing.T) " + calls,
		"not on func": "var _ = 0 //dsh:scenario DH-E-XHOOKS-1\n\nfunc TestA(t *testing.T) " + calls,
	}
	x := &Index{Stages: []Stage{{ID: "DH-S-58", Scenarios: []Entry{{ID: "DH-E-XHOOKS-1"}}}}}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, filepath.FromSlash(ScenarioTestsDir))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(dir, "a_scenario_test.go"), "//go:build scenario\n\npackage scenarios\n\nimport \"testing\"\n\n"+body)
			got, err := MissingScenarioTests(x, dir)
			if err == nil || !strings.Contains(err.Error(), "a_scenario_test.go") || !strings.Contains(err.Error(), "DH-E-XHOOKS-1") {
				t.Errorf("MissingScenarioTests = %v, %v; want an error naming a_scenario_test.go and DH-E-XHOOKS-1", got, err)
			}
			if err := RequireAuthored(root, x, "DH-S-58"); err == nil || !strings.Contains(err.Error(), "a_scenario_test.go") {
				t.Errorf("RequireAuthored = %v, want an error naming a_scenario_test.go", err)
			}
		})
	}
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "a_scenario_test.go"), "//go:build scenario\n\npackage scenarios\n\nimport tt \"testing\"\n\n//dsh:scenario DH-E-XHOOKS-1\nfunc Test(t *tt.T) "+calls)
	if got, err := MissingScenarioTests(x, dir); err != nil || len(got) != 0 {
		t.Errorf("func Test(t *tt.T) with a renamed testing import: %v, %v; want authored", got, err)
	}
}
