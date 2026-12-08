package acceptance

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const goodIndex = `# comment
built-through: DH-S-1
stages:
  DH-S-16: []
  DH-S-17:
    - id: DH-E-TOOLCHAIN-1 # trailing comment
      authored: DH-S-11
      credential: claude-session
    - id: DH-E-LLM-3
      authored: DH-S-9
      credential: none
      requires: [DH-S-11, DH-S-16]
  DH-S-18:
    - id: DH-E-TOOLCHAIN-2
      authored: DH-S-1
      credential: none
`

func mustParse(t *testing.T, src string) *Index {
	t.Helper()
	x, err := ParseIndex(strings.NewReader(src))
	if err != nil {
		t.Fatalf("ParseIndex: %v", err)
	}
	return x
}

func TestParseIndex(t *testing.T) {
	x := mustParse(t, goodIndex)
	if x.BuiltThrough != "DH-S-1" {
		t.Errorf("built-through = %q", x.BuiltThrough)
	}
	want := []Stage{
		{ID: "DH-S-16"},
		{ID: "DH-S-17", Scenarios: []Entry{{ID: "DH-E-TOOLCHAIN-1", Authored: "DH-S-11", Credential: CredentialClaude}, {ID: "DH-E-LLM-3", Authored: "DH-S-9", Credential: CredentialNone, Requires: []string{"DH-S-11", "DH-S-16"}}}},
		{ID: "DH-S-18", Scenarios: []Entry{{ID: "DH-E-TOOLCHAIN-2", Authored: "DH-S-1", Credential: CredentialNone}}},
	}
	if len(x.Stages) != len(want) {
		t.Fatalf("stages = %+v", x.Stages)
	}
	sameEntry := func(a, b Entry) bool {
		return a.ID == b.ID && a.Authored == b.Authored && a.Credential == b.Credential && slices.Equal(a.Requires, b.Requires)
	}
	for i := range want {
		if x.Stages[i].ID != want[i].ID || !slices.EqualFunc(x.Stages[i].Scenarios, want[i].Scenarios, sameEntry) {
			t.Errorf("stage %d = %+v, want %+v", i, x.Stages[i], want[i])
		}
	}
	if ids, err := x.Required("DH-S-18"); err != nil || !slices.Equal(ids, []string{"DH-E-TOOLCHAIN-2"}) {
		t.Errorf("Required(DH-S-18) = %v, %v", ids, err)
	}
	if ids, err := x.Required(""); err != nil || len(ids) != 0 {
		t.Errorf("Required(\"\") = %v, %v; want none", ids, err)
	}
	if _, err := x.Required("DH-S-99"); err == nil || !strings.Contains(err.Error(), "DH-S-99") {
		t.Errorf("Required(DH-S-99) = %v, want an error naming the stage", err)
	}
}

func TestParseIndexRejects(t *testing.T) {
	const head = "built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n"
	tests := map[string]struct{ src, want string }{
		"unknown evidence":          {head + "      credential: none\n      evidence: browser\n", `line 7: DH-E-X-1: evidence "browser" is not one of replay, real-model, no-model`},
		"two evidence kinds":        {head + "      credential: none\n      evidence: replay\n      evidence: replay\n", "line 8: DH-E-X-1 has two evidence kinds"},
		"real-model without signin": {head + "      credential: none\n      evidence: real-model\n", "line 7: DH-E-X-1: evidence real-model needs a signed-in credential, not none (M3-C-6)"},
		"real-model, credential after": {head + "      evidence: real-model\n      credential: none\n    - id: DH-E-X-2\n      authored: DH-S-1\n      credential: none\n",
			"line 6: DH-E-X-1: evidence real-model needs a signed-in credential"},
		"replay with signin":   {head + "      credential: claude-session\n      evidence: replay\n", "line 7: DH-E-X-1: evidence replay needs credential none, not claude-session (M3-C-6)"},
		"no-model with signin": {head + "      credential: copilot-session\n      evidence: no-model\n", "line 7: DH-E-X-1: evidence no-model needs credential none, not copilot-session (M3-C-6)"},
		"evidence at indent 4": {head + "      credential: none\n    evidence: replay\n", "line 7: unexpected"},
		"no built-through":     {"stages:\n  DH-S-1: []\n", "no built-through"},
		"no stages":            {"built-through: DH-S-1\n", "no stages"},
		"bad stage":            {"built-through: DH-S-1\nstages:\n  S-18: []\n", `"S-18" is not a stage ID`},
		"duplicate stage":      {"built-through: DH-S-1\nstages:\n  DH-S-2: []\n  DH-S-2: []\n", "stage DH-S-2 listed twice"},
		"bad scenario":         {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-T-X-1\n      authored: DH-S-1\n", "want \"- id: DH-E-"},
		"missing authored":     {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n    - id: DH-E-X-2\n      authored: DH-S-1\n", "DH-E-X-1 has no authored stage"},
		"trailing no author":   {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n", "DH-E-X-1 has no authored stage"},
		"entry under []":       {"built-through: DH-S-1\nstages:\n  DH-S-2: []\n    - id: DH-E-X-1\n", "line 4: unexpected"},
		"unknown key":          {"built-through: DH-S-1\nowner: me\nstages:\n", "line 2: unexpected"},
		"tab indentation":      {"built-through: DH-S-1\nstages:\n\tDH-S-2: []\n", "tab in indentation"},
		"bad built-through":    {"built-through: one\nstages:\n", `built-through "one"`},
		"two authored stages":  {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n      authored: DH-S-1\n", "two authored stages"},
		"requires not a list":  {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n      requires: DH-S-1\n", "line 6: DH-E-X-1: requires \"DH-S-1\" is not a non-empty list"},
		"requires empty":       {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n      requires: []\n", "is not a non-empty list"},
		"requires bad stage":   {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n      requires: [S-1]\n", `requires "S-1" is not a stage ID`},
		"requires later":       {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n      requires: [DH-S-3]\n", "requires DH-S-3, after its executing stage DH-S-2"},
		"requires twice":       {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n      requires: [DH-S-1, DH-S-1]\n", "requires DH-S-1 twice"},
		"missing credential":   {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n", "DH-E-X-1 has no credential (none, claude-session, copilot-session)"},
		"bad credential":       {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n      credential: api-key\n", `line 6: DH-E-X-1: credential "api-key" is not one of none, claude-session, copilot-session`},
		"two credentials":      {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n      credential: none\n      credential: none\n", "DH-E-X-1 has two credentials"},
		"two requires lists":   {"built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n      requires: [DH-S-1]\n      requires: [DH-S-2]\n", "two requires lists"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseIndex(strings.NewReader(tt.src))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ParseIndex = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

// TestParseIndexEvidence: each accepted evidence kind parses with its matching
// credential, and an entry without the line is unstated (plan Stage 1.1).
func TestParseIndexEvidence(t *testing.T) {
	const head = "built-through: DH-S-1\nstages:\n  DH-S-2:\n    - id: DH-E-X-1\n      authored: DH-S-1\n"
	tests := map[string]struct {
		src  string
		want Evidence
	}{
		"replay":                    {head + "      credential: none\n      evidence: replay\n", EvidenceReplay},
		"no-model":                  {head + "      credential: none\n      evidence: no-model # TC-21s, acceptance\n", EvidenceNoModel},
		"real-model claude":         {head + "      credential: claude-session\n      evidence: real-model\n", EvidenceRealModel},
		"real-model copilot":        {head + "      evidence: real-model\n      credential: copilot-session\n", EvidenceRealModel},
		"unstated, credential none": {head + "      credential: none\n", EvidenceUnstated},
		"unstated, claude-session":  {head + "      credential: claude-session\n      requires: [DH-S-1]\n", EvidenceUnstated},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			e, ok := mustParse(t, tt.src).Entry("DH-E-X-1")
			if !ok || e.Evidence != tt.want {
				t.Errorf("Entry(DH-E-X-1) = %+v, %v; want evidence %q", e, ok, tt.want)
			}
		})
	}
	for _, v := range []string{"replay", "real-model", "no-model"} {
		if e, err := ParseEvidence(v); err != nil || string(e) != v {
			t.Errorf("ParseEvidence(%q) = %q, %v", v, e, err)
		}
	}
	for _, v := range []string{"", "browser", "manual", "Replay"} {
		if _, err := ParseEvidence(v); err == nil {
			t.Errorf("ParseEvidence(%q) accepted", v)
		}
	}
}

// listIndex renders a parsed index one entry per line, the form the golden
// listings hold.
func listIndex(x *Index) string {
	var b strings.Builder
	b.WriteString("built-through: " + x.BuiltThrough + "\n")
	for _, s := range x.Stages {
		if len(s.Scenarios) == 0 {
			b.WriteString(s.ID + " (none)\n")
		}
		for _, e := range s.Scenarios {
			ev := string(e.Evidence)
			if e.Evidence == EvidenceUnstated {
				ev = "unstated"
			}
			b.WriteString(s.ID + " " + e.ID + " authored=" + e.Authored + " credential=" + string(e.Credential) +
				" evidence=" + ev + " requires=[" + strings.Join(e.Requires, ",") + "]\n")
		}
	}
	return b.String()
}

// TestParseIndexM2Golden: the index as it stood before harness:DSH-M3
// (testdata/index_m2.yaml, a byte-for-byte copy) still loads, with the entries and
// built-through of testdata/index_m2.golden and every evidence kind unstated.
func TestParseIndexM2Golden(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "index_m2.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	x, err := ParseIndex(strings.NewReader(string(src)))
	if err != nil {
		t.Fatalf("ParseIndex(index_m2.yaml): %v", err)
	}
	got := listIndex(x)
	golden := filepath.Join("testdata", "index_m2.golden")
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("index_m2.yaml lists\n%s\nwant (%s)\n%s", got, golden, want)
	}
	for _, s := range x.Stages {
		for _, e := range s.Scenarios {
			if e.Evidence != EvidenceUnstated {
				t.Errorf("pre-M3 entry %s states evidence %q", e.ID, e.Evidence)
			}
		}
	}
}

// m3Scenarios are the harness:DSH-M3 index entries and the stage that executes
// each: the 23 of tech-spec sec. 4.2 and the 4 of sec. 4.5.
var m3Scenarios = map[string]string{
	"DH-E-STORAGE-1": "DH-S-19",
	"DH-E-HUMAN-2":   "DH-S-21", "DH-E-BOOT-2": "DH-S-21",
	"DH-E-WEBAPP-5": "DH-S-22", "DH-E-HOST-1": "DH-S-22", "DH-E-HOST-2": "DH-S-22", "DH-E-API-2": "DH-S-22",
	"DH-E-BOOT-1": "DH-S-22", "DH-E-API-1": "DH-S-22", "DH-E-GOUISTACK-1": "DH-S-22", "DH-E-GOUISTACK-2": "DH-S-22",
	"DH-E-UICORE-1": "DH-S-22", "DH-E-UICORE-2": "DH-S-22", "DH-E-UICORE-3": "DH-S-22",
	"DH-E-UIKIT-1": "DH-S-22", "DH-E-UIKIT-2": "DH-S-22", "DH-E-UICONV-1": "DH-S-22", "DH-E-UICHAT-5": "DH-S-22",
	"DH-E-HUMAN-1": "DH-S-22", "DH-E-HUMAN-6": "DH-S-22", "DH-E-HUMAN-7": "DH-S-22", "DH-E-BUNDLE-3": "DH-S-22",
	"DH-E-UIKIT-5":  "DH-S-22",
	"DH-E-UICONV-2": "DH-S-48", "DH-E-UICONV-4": "DH-S-39", "DH-E-UICONV-5": "DH-S-32", "DH-E-API-5": "DH-S-48",
}

// TestLiveIndexListsM3: the committed index lists every harness:DSH-M3 scenario
// exactly once under its executing stage with its evidence stated, keeps every
// other entry of testdata/index_m2.golden unchanged, and still reads built-through
// DH-S-11 (plan Stage 1.1 step 4). A missing or unreadable index fails the test.
func TestLiveIndexListsM3(t *testing.T) {
	x, err := ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if x.BuiltThrough != "DH-S-11" {
		t.Errorf("built-through = %s, want DH-S-11", x.BuiltThrough)
	}
	if len(m3Scenarios) != 27 {
		t.Fatalf("m3Scenarios has %d entries; want 23 + 4", len(m3Scenarios))
	}
	seen := map[string]int{}
	for _, s := range x.Stages {
		for _, e := range s.Scenarios {
			want, ok := m3Scenarios[e.ID]
			if !ok {
				continue
			}
			seen[e.ID]++
			if s.ID != want {
				t.Errorf("%s is under %s; want %s", e.ID, s.ID, want)
			}
			if e.Evidence == EvidenceUnstated {
				t.Errorf("%s states no evidence", e.ID)
			}
		}
	}
	for id := range m3Scenarios {
		if seen[id] != 1 {
			t.Errorf("%s is listed %d times; want once", id, seen[id])
		}
	}
	want, err := os.ReadFile(filepath.Join("testdata", "index_m2.golden"))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(listIndex(x), "\n")
	for _, line := range strings.Split(strings.ReplaceAll(string(want), "\r\n", "\n"), "\n") {
		if f := strings.Fields(line); len(f) > 1 && m3Scenarios[f[1]] != "" {
			continue
		}
		if !slices.Contains(got, line) {
			t.Errorf("%s no longer lists %q (testdata/index_m2.golden)", IndexPath, line)
		}
	}
}

const scenarioFile = "//go:build scenario\n\npackage scenarios\n\nimport \"testing\"\n\n// TestRehearsal is a scenario.\n//\n//dsh:scenario DH-E-TOOLCHAIN-2\nfunc TestRehearsal(t *testing.T) {}\n"

func TestParseScenarioFile(t *testing.T) {
	got, err := ParseScenarioFile("s/a_scenario_test.go", []byte(scenarioFile))
	if err != nil {
		t.Fatal(err)
	}
	want := []Scenario{{ID: "DH-E-TOOLCHAIN-2", File: "s/a_scenario_test.go", Test: "TestRehearsal"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// A variant (VariantDirective) is kept out of the scenario tests, so the
// index check and every by-ID lookup see the scenario's one test, and ScanForms
// returns it alone; a file of variants only still names what it authors.
func TestScanFormsKeepsVariantsApart(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "m", "s")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	variant := "//go:build scenario\n\npackage s\n\nimport \"testing\"\n\n//dsh:scenario-form DH-E-TOOLCHAIN-2\nfunc TestRehearsalFeedback(t *testing.T) {}\n"
	for name, src := range map[string]string{"a_scenario_test.go": scenarioFile, "b_scenario_test.go": variant} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dirs := []string{filepath.Join(root, "m")}
	got, err := ScanScenarios(root, dirs)
	if err != nil || len(got) != 1 || got[0].Test != "TestRehearsal" {
		t.Errorf("ScanScenarios = %+v, %v; want the scenario test only", got, err)
	}
	forms, err := ScanForms(root, dirs)
	want := []Scenario{{ID: "DH-E-TOOLCHAIN-2", File: "m/s/b_scenario_test.go", Test: "TestRehearsalFeedback"}}
	if err != nil || !slices.Equal(forms, want) {
		t.Errorf("ScanForms = %+v, %v; want %+v", forms, err, want)
	}
	if err := Check(mustParse(t, goodIndex), got); err != nil && strings.Contains(err.Error(), "authored by 2 tests") {
		t.Errorf("Check counts the variant: %v", err)
	}
	if _, err := ParseScenarioFile("x_scenario_test.go", []byte(strings.Replace(variant, "TestRehearsalFeedback", "helper", 1))); err == nil || !strings.Contains(err.Error(), "//dsh:scenario-form DH-E-TOOLCHAIN-2 is not on a TestXxx function") {
		t.Errorf("a variant on a non-test: %v", err)
	}
}

func TestParseScenarioFileRejects(t *testing.T) {
	tests := map[string]struct{ src, want string }{
		"no constraint":    {"package s\n\n//dsh:scenario DH-E-X-1\nfunc TestX(t *testing.T) {}\n", "no //go:build scenario constraint"},
		"other constraint": {"//go:build scenario && linux\n\npackage s\n\n//dsh:scenario DH-E-X-1\nfunc TestX(t *testing.T) {}\n", "want exactly //go:build scenario"},
		"no directive":     {"//go:build scenario\n\npackage s\n\nfunc TestX(t *testing.T) {}\n", "no //dsh:scenario directive"},
		"not a test":       {"//go:build scenario\n\npackage s\n\n//dsh:scenario DH-E-X-1\nfunc helper() {}\n", "is not on a TestXxx function"},
		"floating":         {"//go:build scenario\n\npackage s\n\nfunc TestX(t *testing.T) {\n\t//dsh:scenario DH-E-X-1\n}\n", "is not on a TestXxx function"},
		"bad id":           {"//go:build scenario\n\npackage s\n\n//dsh:scenario DH-T-X-1\nfunc TestX(t *testing.T) {}\n", "is not a scenario ID"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseScenarioFile("x_scenario_test.go", []byte(tt.src))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ParseScenarioFile = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

func TestScanScenariosSkipsTestdataAndNestedModules(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("m/go.mod", "module m\n")
	write("m/s/a_scenario_test.go", scenarioFile)
	write("m/s/testdata/b_scenario_test.go", "broken")
	write("m/nested/go.mod", "module n\n")
	write("m/nested/c_scenario_test.go", "broken")
	write("m/s/plain_test.go", "broken")
	got, err := ScanScenarios(root, []string{filepath.Join(root, "m")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].File != "m/s/a_scenario_test.go" || got[0].ID != "DH-E-TOOLCHAIN-2" {
		t.Errorf("ScanScenarios = %+v", got)
	}
	write("m/s/d_scenario_test.go", "//go:build scenario\n\npackage s\n")
	if _, err := ScanScenarios(root, []string{filepath.Join(root, "m")}); err == nil || !strings.Contains(err.Error(), "m/s/d_scenario_test.go") {
		t.Errorf("ScanScenarios = %v, want the file without a directive named", err)
	}
}

func TestCheck(t *testing.T) {
	x := mustParse(t, goodIndex)
	rehearsal := Scenario{ID: "DH-E-TOOLCHAIN-2", File: "s/a_scenario_test.go", Test: "TestRehearsal"}
	if err := Check(x, []Scenario{rehearsal}); err != nil {
		t.Errorf("Check on an agreeing index = %v", err)
	}
	tests := map[string]struct {
		index     string
		scenarios []Scenario
		want      []string
	}{
		"authored file missing from the index": {
			goodIndex, []Scenario{rehearsal, {ID: "DH-E-X-1", File: "s/x_scenario_test.go", Test: "TestX"}},
			[]string{"DH-E-X-1 (s/x_scenario_test.go: TestX) is not in test/harness/acceptance-index.yaml"},
		},
		"indexed and authored already, no file": {
			goodIndex, nil,
			[]string{"DH-E-TOOLCHAIN-2 is indexed under DH-S-18, authored at DH-S-1 (built through DH-S-1), and has no scenario test"},
		},
		"indexed twice": {
			goodIndex + "  DH-S-22:\n    - id: DH-E-TOOLCHAIN-2\n      authored: DH-S-1\n      credential: none\n", []Scenario{rehearsal},
			[]string{"DH-E-TOOLCHAIN-2 is indexed 2 times (DH-S-18, DH-S-22)"},
		},
		"two tests claim one ID": {
			goodIndex, []Scenario{rehearsal, {ID: "DH-E-TOOLCHAIN-2", File: "s/b_scenario_test.go", Test: "TestB"}},
			[]string{"DH-E-TOOLCHAIN-2 is authored by 2 tests"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := Check(mustParse(t, tt.index), tt.scenarios)
			for _, w := range tt.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("Check = %v, want %q", err, w)
				}
			}
		})
	}
	// DH-E-TOOLCHAIN-1 is authored at DH-S-11: once built-through reaches it, its
	// missing file fails the check.
	later := mustParse(t, strings.Replace(goodIndex, "built-through: DH-S-1", "built-through: DH-S-11", 1))
	if err := Check(later, []Scenario{rehearsal}); err == nil || !strings.Contains(err.Error(), "DH-E-TOOLCHAIN-1 is indexed under DH-S-17, authored at DH-S-11") {
		t.Errorf("Check built through DH-S-11 = %v, want DH-E-TOOLCHAIN-1 named", err)
	}
}

func TestPreflight(t *testing.T) {
	x := mustParse(t, goodIndex)
	scenarios := []Scenario{{ID: "DH-E-TOOLCHAIN-2", File: "s/a_scenario_test.go", Test: "TestRehearsal"}}
	tests := map[string]struct {
		env      map[string]string
		fail     string // "" passes
		planned  []string
		notNamed string
	}{
		"unknown required scenario": {
			env: map[string]string{RequireEnv: "DH-E-FAKE-9"}, fail: "required scenario DH-E-FAKE-9",
		},
		"indexed but unauthored required scenario": {
			env: map[string]string{RequireEnv: "DH-E-TOOLCHAIN-1"}, fail: "required scenario DH-E-TOOLCHAIN-1",
		},
		"empty required list": {
			env: map[string]string{RequireEnv: ""},
		},
		"required list": {
			env: map[string]string{RequireEnv: " DH-E-TOOLCHAIN-2,DH-E-TOOLCHAIN-2 "}, planned: []string{"TestRehearsal"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			plan, err := Preflight(tt.env, x, scenarios)
			if tt.fail != "" {
				if err == nil || !strings.Contains(err.Error(), tt.fail) {
					t.Errorf("Preflight = %v, want a failure naming %q", err, tt.fail)
				}
				if len(plan.Scenarios) != 0 {
					t.Errorf("a failed preflight planned %v; no scenario may start", plan.Tests())
				}
				return
			}
			if err != nil {
				t.Fatalf("Preflight = %v, want a pass", err)
			}
			if !slices.Equal(plan.Tests(), tt.planned) {
				t.Errorf("planned %v, want %v", plan.Tests(), tt.planned)
			}
		})
	}
	// A scenario authored ahead of the stages it exercises is refused until
	// built-through reaches every stage its entry requires (DH-S-9's scenarios
	// require DH-S-11 and DH-S-16 and run at DH-S-17).
	authored := append(slices.Clone(scenarios),
		Scenario{ID: "DH-E-TOOLCHAIN-1", File: "s/t_scenario_test.go", Test: "TestToolchain"},
		Scenario{ID: "DH-E-LLM-3", File: "s/l_scenario_test.go", Test: "TestBadKey"})
	need := map[string]string{RequireEnv: "DH-E-TOOLCHAIN-1,DH-E-LLM-3"}
	early := mustParse(t, strings.Replace(goodIndex, "built-through: DH-S-1", "built-through: DH-S-11", 1))
	if plan, err := Preflight(need, early, authored); err == nil || !strings.Contains(err.Error(), "required scenario DH-E-LLM-3 requires DH-S-16, not built (built through DH-S-11)") || len(plan.Scenarios) != 0 {
		t.Errorf("Preflight built through DH-S-11 = %v, %v; want DH-E-LLM-3 refused for DH-S-16 and no plan", plan.Tests(), err)
	}
	built := mustParse(t, strings.Replace(goodIndex, "built-through: DH-S-1", "built-through: DH-S-16", 1))
	// DH-E-TOOLCHAIN-1 needs claude-session: with no probe it cannot start, and with
	// a signed-in probe both are planned.
	if plan, err := Preflight(need, built, authored); err == nil || !strings.Contains(err.Error(), "DH-E-TOOLCHAIN-1 needs claude-session") || len(plan.Scenarios) != 0 {
		t.Errorf("Preflight built through DH-S-16 with no probe = %v, %v; want DH-E-TOOLCHAIN-1 refused and no plan", plan.Tests(), err)
	}
	signedIn := func(context.Context, Credential) (SignInStatus, error) {
		return SignInStatus{SignedIn: true, Command: "probe", Detail: "loggedIn=true"}, nil
	}
	if plan, err := PreflightWith(context.Background(), need, built, authored, signedIn); err != nil || !slices.Equal(plan.Tests(), []string{"TestToolchain", "TestBadKey"}) {
		t.Errorf("Preflight built through DH-S-16 = %v, %v; want both planned", plan.Tests(), err)
	}
	// The index disagreeing with the scenario tests fails the preflight too.
	if _, err := Preflight(map[string]string{}, x, nil); err == nil || !strings.Contains(err.Error(), "DH-E-TOOLCHAIN-2 is indexed under DH-S-18") {
		t.Errorf("Preflight with the authored file missing = %v", err)
	}
}

// TestPreflightNeedsNoModelKey: under models-signed-in-claude-copilot the preflight
// reads no model key. With no model variable at all and an empty required list it
// passes with an empty plan; with DSH_REQUIRE_SCENARIOS=DH-E-FAKE-9 it fails naming
// that ID and plans nothing (M1-G-TOOL-15; DH-T-TOOLCHAIN-6).
func TestPreflightNeedsNoModelKey(t *testing.T) {
	x := mustParse(t, goodIndex)
	scenarios := []Scenario{{ID: "DH-E-TOOLCHAIN-2", File: "s/a_scenario_test.go", Test: "TestRehearsal"}}
	for _, env := range []map[string]string{nil, {}, {RequireEnv: ""}, {RequireEnv: " , "}} {
		plan, err := Preflight(env, x, scenarios)
		if err != nil || len(plan.Scenarios) != 0 {
			t.Errorf("Preflight(%v) = %v, %v; want a pass with an empty plan", env, plan.Tests(), err)
		}
	}
	plan, err := Preflight(map[string]string{RequireEnv: "DH-E-FAKE-9"}, x, scenarios)
	if err == nil || !strings.Contains(err.Error(), "required scenario DH-E-FAKE-9 ("+RequireEnv+") has no scenario test") {
		t.Errorf("Preflight with DH-E-FAKE-9 = %v, want a failure naming DH-E-FAKE-9", err)
	}
	if len(plan.Scenarios) != 0 {
		t.Errorf("a failed preflight planned %v", plan.Tests())
	}
}

func TestBoundaryImport(t *testing.T) {
	for path, want := range map[string]bool{
		"encoding/json":                                         true,
		"net/http/httptest":                                     true,
		productModule + "src/sdk/protocol":                      true,
		productModule + "src/sdk/jsonrpc":                       true,
		productModule + "src/harness/internal/testkit/launcher": true,
		productModule + "src/harness/internal/testkit/scenario": true,
		productModule + "src/harness/internal/testkit/dshbin":   false,
		productModule + "src/harness/internal/llm":              false,
		productModule + "src/harness/internal/agent":            false,
		productModule + "src/harness/internal/session/views":    false,
		productModule + "src/harness/internal/testkit":          false,
		productModule + "src/sdkextra/x":                        false,
		"golang.org/x/sync/errgroup":                            false,
	} {
		if got := BoundaryImport(path); got != want {
			t.Errorf("BoundaryImport(%s) = %v, want %v", path, got, want)
		}
	}
}

func TestCheckBoundary(t *testing.T) {
	root := t.TempDir()
	write := func(name, imports string) Scenario {
		src := "//go:build scenario\n\npackage s\n\nimport (\n" + imports + ")\n"
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return Scenario{ID: strings.TrimSuffix(name, ".go"), File: name, Test: "TestX"}
	}
	clean := write("DH-E-A-1.go", "\t\"testing\"\n\t\""+productModule+"src/sdk/protocol\"\n\t\""+launcherImport+"\"\n")
	dirty := write("DH-E-A-2.go", "\t\"testing\"\n\t\""+productModule+"src/harness/internal/llm\"\n")
	free := write("DH-E-A-3.go", "\t\""+productModule+"src/harness/internal/llm\"\n")
	x := mustParse(t, "built-through: DH-S-1\nstages:\n  DH-S-17:\n"+
		"    - id: DH-E-A-1\n      authored: DH-S-9\n      credential: none\n      requires: [DH-S-16]\n"+
		"    - id: DH-E-A-2\n      authored: DH-S-9\n      credential: none\n      requires: [DH-S-16]\n"+
		"    - id: DH-E-A-3\n      authored: DH-S-9\n      credential: none\n")
	err := CheckBoundary(root, x, []Scenario{clean, dirty, free})
	if err == nil || !strings.Contains(err.Error(), "DH-E-A-2 (DH-E-A-2.go) imports "+productModule+"src/harness/internal/llm") {
		t.Fatalf("CheckBoundary = %v, want DH-E-A-2's internal import named", err)
	}
	if strings.Contains(err.Error(), "DH-E-A-1") || strings.Contains(err.Error(), "DH-E-A-3") {
		t.Errorf("CheckBoundary = %v: a clean file and an entry without requires are not refused", err)
	}
}

func TestPlanRunPattern(t *testing.T) {
	if p := (Plan{}).RunPattern(); p != "" {
		t.Errorf("empty plan pattern = %q", p)
	}
	p := Plan{Scenarios: []Scenario{{Test: "TestA"}, {Test: "TestB"}}}
	if got := p.RunPattern(); got != "^(TestA|TestB)$" {
		t.Errorf("RunPattern = %q", got)
	}
}

func TestEnviron(t *testing.T) {
	env := Environ([]string{"A=1", "B=x=y", "=C:=C:\\", "bad"})
	if env["A"] != "1" || env["B"] != "x=y" || len(env) != 2 {
		t.Errorf("Environ = %v", env)
	}
}

// The stage-status section gives a listed stage open or closed; anything else names
// its line (harness:DSH-M4 implementation-plan Stage 1.1).
func TestParseIndexStageStatus(t *testing.T) {
	const base = "built-through: DH-S-11\nstages:\n  DH-S-23:\n    - id: DH-E-STORAGE-2\n      authored: DH-S-8\n      credential: none\n  DH-S-24: []\n"
	x, err := ParseIndex(strings.NewReader(base + "stage-status:\n  DH-S-23: open\n  DH-S-24: closed\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := x.Stage("DH-S-23"); s.Status != StageStatusOpen || len(s.Scenarios) != 1 {
		t.Errorf("DH-S-23 = %+v, want open with one scenario", s)
	}
	if s, _ := x.Stage("DH-S-24"); s.Status != StageStatusClosed {
		t.Errorf("DH-S-24 = %+v, want closed", s)
	}
	if x, err := ParseIndex(strings.NewReader(base)); err != nil || x.Stages[0].Status != StageStatusUnstated {
		t.Errorf("no stage-status section: %v, %+v; want every stage unstated", err, x)
	}
	for src, want := range map[string]string{
		base + "stage-status:\n  DH-S-23: done\n":                  "line 9: DH-S-23: status \"done\" is neither open nor closed",
		base + "stage-status:\n  DH-S-23: open\n  DH-S-23: open\n": "line 10: stage-status gives DH-S-23 twice",
		base + "stage-status:\n  DH-S-25: open\n":                  "line 9: stage-status gives DH-S-25, which stages does not list",
		base + "stage-status:\n  stage: open\n":                    "line 9: \"stage\" is not a stage ID",
		base + "stage-status:\nstage-status:\n":                    "line 9: stage-status given twice",
		base + "stage-status:\n  DH-S-23: open\nstages:\n":         "line 10: stages given twice",
		base + "stage-status:\n    - id: DH-E-STORAGE-3\n":         "line 9: unexpected",
	} {
		if _, err := ParseIndex(strings.NewReader(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseIndex(...%q) = %v, want an error containing %q", src[len(base):], err, want)
		}
	}
}

// The committed index carries every harness:DSH-M4 stage open, with the impl.md
// sec. 7.5 scenario lists of the three acceptance stages, and built-through untouched
// (implementation-plan Stage 1.1, M4-I-9).
func TestLiveIndexListsM4(t *testing.T) {
	x, err := ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if x.BuiltThrough != "DH-S-11" {
		t.Errorf("built-through = %s, want DH-S-11", x.BuiltThrough)
	}
	var stated []string
	for _, s := range x.Stages {
		if s.Status != StageStatusUnstated {
			stated = append(stated, s.ID)
			if s.Status != StageStatusOpen {
				t.Errorf("%s is %q, want open", s.ID, s.Status)
			}
		}
	}
	var want []string
	for n := 23; n <= 48; n++ {
		want = append(want, fmt.Sprintf("DH-S-%d", n))
	}
	if !slices.Equal(stated, want) {
		t.Errorf("stages with a status = %v, want exactly DH-S-23..DH-S-48", stated)
	}
	for id, n := range map[string]int{"DH-S-32": 17, "DH-S-39": 44, "DH-S-48": 40} {
		if s, ok := x.Stage(id); !ok || len(s.Scenarios) != n {
			t.Errorf("%s lists %d scenarios, want %d (impl.md sec. 7.5)", id, len(s.Scenarios), n)
		}
	}
	for id, n := range map[string]int{"DH-S-23": 1, "DH-S-27": 5, "DH-S-28": 3, "DH-S-30": 1, "DH-S-34": 1, "DH-S-35": 3, "DH-S-38": 1, "DH-S-42": 2, "DH-S-43": 4, "DH-S-46": 1} {
		if s, ok := x.Stage(id); !ok || len(s.Scenarios) != n {
			t.Errorf("%s lists %d guarded or reserved scenarios, want %d", id, len(s.Scenarios), n)
		}
	}
}

// The committed index carries the harness:DSH-M5 keys: 46 scenarios under DH-S-58, the
// guarded 5, 4, 5 and 1 under DH-S-50, -52, -54 and -56, [] for the other M5 stages, no
// scenario twice, and built-through untouched (implementation-plan Stage 1.2).
func TestLiveIndexListsM5(t *testing.T) {
	x, err := ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if x.BuiltThrough != "DH-S-11" {
		t.Errorf("built-through = %s, want DH-S-11", x.BuiltThrough)
	}
	if err := CheckM5Index(x); err != nil {
		t.Error(err)
	}
	want := map[string]int{"DH-S-58": 46, "DH-S-50": 5, "DH-S-52": 4, "DH-S-54": 5, "DH-S-56": 1}
	for _, id := range M5IndexStages {
		if s, ok := x.Stage(id); !ok || len(s.Scenarios) != want[id] {
			t.Errorf("%s lists %d scenarios (listed %v), want %d", id, len(s.Scenarios), ok, want[id])
		} else if s.Status != StageStatusUnstated {
			t.Errorf("%s has status %q, want none (D-M5-1)", id, s.Status)
		}
	}
	seen := map[string]string{}
	for _, s := range x.Stages {
		for _, e := range s.Scenarios {
			if prev, ok := seen[e.ID]; ok {
				t.Errorf("%s is indexed under %s and %s", e.ID, prev, s.ID)
			}
			seen[e.ID] = s.ID
		}
	}
}

// CheckM5Index passes an index with no M5 key and names every way the M5 keys differ
// from the plan's lists or are authored outside an M5 build stage at or before the
// stage that runs them (M5-W-5).
func TestCheckM5Index(t *testing.T) {
	if err := CheckM5Index(&Index{Stages: []Stage{{ID: "DH-S-48"}}}); err != nil {
		t.Errorf("index without M5 keys: %v", err)
	}
	full := func() *Index {
		x := &Index{}
		for _, id := range M5IndexStages {
			s := Stage{ID: id}
			ids := M5GuardedIndex[id]
			if id == M5AcceptanceStage {
				ids = M5AcceptanceIndex
			}
			for _, e := range ids {
				by := id
				if id == M5AcceptanceStage {
					by = "DH-S-57"
				}
				s.Scenarios = append(s.Scenarios, Entry{ID: e, Authored: by})
			}
			x.Stages = append(x.Stages, s)
		}
		return x
	}
	if err := CheckM5Index(full()); err != nil {
		t.Fatalf("plan's lists: %v", err)
	}
	dropped := full()
	dropped.Stages = slices.DeleteFunc(dropped.Stages, func(s Stage) bool { return s.ID == "DH-S-59" })
	moved := full()
	moved.Stages[9].Scenarios = moved.Stages[9].Scenarios[1:]                                                   // DH-S-58 loses DH-E-LLM-7
	moved.Stages[2].Scenarios = append(moved.Stages[2].Scenarios, Entry{ID: "DH-E-LLM-7", Authored: "DH-S-51"}) // DH-S-51 gains it
	early := full()
	early.Stages[9].Scenarios[0].Authored = "DH-S-48" // DH-E-LLM-7
	later := full()
	later.Stages[1].Scenarios[0].Authored = "DH-S-52" // DH-E-STORE-3 under DH-S-50
	itself := full()
	itself.Stages[9].Scenarios[1].Authored = "DH-S-58" // DH-E-LLM-8
	twice := full()
	twice.Stages = append([]Stage{{ID: "DH-S-48", Scenarios: []Entry{{ID: "DH-E-XINSPECT-4"}}}}, twice.Stages...)
	for name, c := range map[string]struct {
		x    *Index
		want []string
	}{
		"missing key":        {dropped, []string{"does not list DH-S-59"}},
		"moved id":           {moved, []string{"DH-S-58 lists 45 scenarios, want 46: missing [DH-E-LLM-7]", "DH-S-51 lists 1 scenarios, want 0: missing [], not its own [DH-E-LLM-7]"}},
		"authored before M5": {early, []string{"DH-E-LLM-7 is indexed under DH-S-58 but authored at DH-S-48"}},
		"authored later":     {later, []string{"DH-E-STORE-3 is indexed under DH-S-50 but authored at DH-S-52"}},
		"authored by S58":    {itself, []string{"DH-E-LLM-8 is indexed under DH-S-58 but authored at DH-S-58"}},
		"indexed twice":      {twice, []string{"DH-E-XINSPECT-4 is indexed 2 times (DH-S-48, DH-S-56)"}},
	} {
		err := CheckM5Index(c.x)
		for _, w := range c.want {
			if err == nil || !strings.Contains(err.Error(), w) {
				t.Errorf("%s: CheckM5Index = %v, want an error containing %q", name, err, w)
			}
		}
	}
}
