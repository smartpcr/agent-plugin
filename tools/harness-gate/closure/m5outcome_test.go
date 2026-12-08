package closure

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

const m5OutcomeRows = `# DH-S-58

Closure status: open

## Scenarios

| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts | Preflight |
| --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-STORE-4 | Windows | acceptance | -- | -- | open (credential policy) | -- | -- |
| DH-E-XCUA-1 | Windows | acceptance | -- | -- | open (credential policy) | -- | -- |
| DH-E-OAR-1 | Linux (WSL) | acceptance | -- | -- | dropped (environment unavailable: oar-node) | -- | -- |
| DH-E-HOST-3 | Windows | acceptance | -- | -- | skip | -- | -- |
| DH-E-ELECTRONUPDATER-2 | macOS | acceptance | mac | 0123abcd | passed | ` + "`s58-mac`" + ` | -- |
`

func m5Blockers(t *testing.T, stage, src string) []string {
	t.Helper()
	rec, err := ParseRecord(stage+".md", strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	return Ready(&acceptance.Index{Stages: []acceptance.Stage{{ID: stage}}}, stage, rec, false)
}

// Scenario: Outcome vocabulary enforced. Of DH-E-STORE-4 open (credential policy),
// DH-E-XCUA-1 open (credential policy), DH-E-OAR-1 dropped without a preflight link,
// DH-E-HOST-3 skip and a macOS DH-E-ELECTRONUPDATER-2 passed, only the first row is
// accepted; each other row is reported with its rule.
func TestM5OutcomeVocabularyEnforced(t *testing.T) {
	blockers := m5Blockers(t, "DH-S-58", m5OutcomeRows)
	for _, want := range [][]string{
		{"DH-E-XCUA-1", "D-M5-3"},
		{"DH-E-OAR-1", "preflight link"},
		{"DH-E-HOST-3", "skip"},
		{"DH-E-ELECTRONUPDATER-2", "macOS", "passed"},
	} {
		if !slices.ContainsFunc(blockers, func(s string) bool { return containsAll(s, want...) }) {
			t.Errorf("blockers %q lack one naming %q", blockers, want)
		}
	}
	if len(blockers) != 4 || slices.ContainsFunc(blockers, func(s string) bool { return strings.HasPrefix(s, "DH-E-STORE-4") }) {
		t.Errorf("blockers %q: want exactly the four refused rows, DH-E-STORE-4 accepted", blockers)
	}

	// With its preflight record linked the dropped row is accepted and excluded.
	linked := strings.Replace(m5OutcomeRows, "dropped (environment unavailable: oar-node) | -- | -- |", "dropped (environment unavailable: oar-node) | -- | `preflight/oar-node.json` |", 1)
	if b := m5Blockers(t, "DH-S-58", linked); len(b) != 3 || slices.ContainsFunc(b, func(s string) bool { return strings.HasPrefix(s, "DH-E-OAR-1") }) {
		t.Errorf("dropped with its preflight linked: blockers %q, want DH-E-OAR-1 accepted", b)
	}
	// Outside M5 the M5 results are not in the vocabulary.
	if b := m5Blockers(t, "DH-S-48", m5OutcomeRows); !slices.ContainsFunc(b, func(s string) bool { return containsAll(s, "DH-E-STORE-4", "unknown result") }) {
		t.Errorf("DH-S-48 record: blockers %q, want open (credential policy) unknown", b)
	}
}

// Every D-M5-3 scenario, and only those, may be open (credential policy); a dropped
// row needs a service; open with another reason is refused.
func TestM5CredentialPolicyListAndDroppedShape(t *testing.T) {
	rules := stageRules("DH-S-58")
	row := func(id, result, preflight string) Row {
		return Row{Cells: map[string]string{"scenario": id, "variant": "Windows", "result": result, "preflight": preflight}}
	}
	for _, id := range append(slices.Clone(CredentialPolicyScenarios), "DH-E-LLM-6", "DH-E-STORE-3", "DH-E-CONNECT-7") {
		v, why := judgeRow(acceptance.EvidenceUnstated, row(id, ResultCredentialPolicy, ""), id, rules)
		if want := slices.Contains(CredentialPolicyScenarios, id); (v == verdictExcluded) != want {
			t.Errorf("%s open (credential policy): verdict %d %q, want excluded=%v", id, v, why, want)
		}
	}
	for result, want := range map[string]string{
		"open (later)":                        "the only open result",
		"dropped (environment unavailable: )": "dropped (environment unavailable: <service>)",
		"dropped":                             "dropped (environment unavailable: <service>)",
	} {
		if v, why := judgeRow(acceptance.EvidenceUnstated, row("DH-E-LLM-7", result, "pf.json"), "x", rules); v != verdictBlocked || len(why) != 1 || !strings.Contains(why[0], want) {
			t.Errorf("%q: verdict %d %q, want blocked naming %q", result, v, why, want)
		}
	}
}

// Scenario: An excluded row marks its deliverables built, not done. Every scenario
// proving a deliverable must pass on a platform for it to be done there (tech-spec sec.
// 0.2 "Done", M5-EV-9): a dropped DH-E-XCUA-4 leaves DH-D-XCUA-4 and -5 built, not
// done on its platform; DH-D-CLI-8 stays built, not done although its other proving
// scenario passed; a failed row counts likewise and a passed row names nothing.
func TestM5ExcludedRowsAreBuiltNotDone(t *testing.T) {
	rec, err := ParseRecord("DH-S-58.md", strings.NewReader(`# DH-S-58

Closure status: open

## Scenarios

| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts | Preflight |
| --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-XCUA-4 | Windows | acceptance | -- | -- | dropped (environment unavailable: speech-recogniser) | -- | `+"`preflight/speech.json`"+` |
| DH-E-ELECTRONUPDATER-1 | Linux (WSL) | acceptance | wsl | 0123abcd | passed | `+"`s58-wsl`"+` | -- |
| DH-E-ELECTRONUPDATER-2 | Linux (WSL) | acceptance | wsl | 0123abcd | fail | `+"`s58-wsl`"+` | -- |
| DH-E-ELECTRONUPDATER-2 | macOS | acceptance | -- | -- | not run (macos-return-stage) | -- | -- |
| DH-E-OAR-1 | Windows | acceptance | -- | -- | dropped (environment unavailable: oar-node) | -- | preflight-s58-oar |
`))
	if err != nil {
		t.Fatal(err)
	}
	proves := map[string][]string{
		"DH-E-XCUA-4":            {"DH-D-XCUA-4", "DH-D-XCUA-5"},
		"DH-E-ELECTRONUPDATER-1": {"DH-D-CLI-8"},
		"DH-E-ELECTRONUPDATER-2": {"DH-D-CLI-8"},
	}
	want := []string{
		"DH-D-XCUA-4 built, not done on Windows (DH-E-XCUA-4: dropped (environment unavailable: speech-recogniser))",
		"DH-D-XCUA-5 built, not done on Windows (DH-E-XCUA-4: dropped (environment unavailable: speech-recogniser))",
		"DH-D-CLI-8 built, not done on Linux (WSL) (DH-E-ELECTRONUPDATER-2: fail)",
		"DH-D-CLI-8 built, not done on macOS (DH-E-ELECTRONUPDATER-2: not run (macos-return-stage))",
		"the deliverable indexed with DH-E-OAR-1 (it proves none directly; impl.md sec. 10.4 S-3) built, not done on Windows (DH-E-OAR-1: dropped (environment unavailable: oar-node))",
	}
	if got := BuiltNotDone("DH-S-58", rec, proves); !slices.Equal(got, want) {
		t.Errorf("BuiltNotDone:\n got %q\nwant %q", got, want)
	}
	if got := BuiltNotDone("DH-S-17", rec, proves); len(got) != 0 {
		t.Errorf("BuiltNotDone outside M4 and M5: %q, want none", got)
	}

	// The proving relationships are those the design documents declare.
	real, err := ReadProves(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if got := real["DH-E-XCUA-4"]; !slices.Equal(got, proves["DH-E-XCUA-4"]) {
		t.Errorf("ReadProves DH-E-XCUA-4 = %q, want %q", got, proves["DH-E-XCUA-4"])
	}
}

// A preflight link is a reference to the record (a path or a preflight run id), never
// prose or a placeholder that merely mentions a preflight (D-M5-5).
func TestM5PreflightLinkIsAReference(t *testing.T) {
	for _, tc := range []struct {
		preflight, artifacts string
		want                 bool
	}{
		{"`evidence/preflight/oar-node.json`", "", true},
		{"preflight-s58-oar-0123abcd", "", true},
		{"[record](runs/s58/oar.json#preflight)", "", true},
		{"", "`runs/s58.log`, `evidence/preflight/oar-node.json`", true},
		{"no preflight record exists", "", false},
		{"--", "", false},
		{"none", "", false},
		{"preflight", "", false},
		{"", "no preflight record exists", false},
		{"", "`runs/s58/oar.json`", false},
	} {
		r := Row{Cells: map[string]string{"preflight": tc.preflight, "artifacts": tc.artifacts}}
		if got := preflightLinked(r); got != tc.want {
			t.Errorf("preflight %q, artifacts %q: linked %v, want %v", tc.preflight, tc.artifacts, got, tc.want)
		}
	}
}
