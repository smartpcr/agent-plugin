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
| DH-E-NOSUCH-1 | Windows | acceptance | -- | -- | dropped (environment unavailable: oar-node) | -- | preflight-s58-oar |
`))
	if err != nil {
		t.Fatal(err)
	}
	// The proving relationships are those the design documents declare: a scenario's
	// Proves line (DH-E-XCUA-4), or a deliverable's Done when clause naming a library
	// scenario that has none (DH-E-ELECTRONUPDATER-1 and -2 prove DH-D-CLI-8).
	proves, err := ReadProves(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][]string{
		"DH-E-XCUA-4":            {"DH-D-XCUA-4", "DH-D-XCUA-5"},
		"DH-E-ELECTRONUPDATER-1": {"DH-D-CLI-8"},
		"DH-E-ELECTRONUPDATER-2": {"DH-D-CLI-8"},
	} {
		if got := proves[id]; !slices.Equal(got, want) {
			t.Errorf("ReadProves %s = %q, want %q", id, got, want)
		}
	}
	want := []string{
		"DH-D-XCUA-4 built, not done on Windows (DH-E-XCUA-4: dropped (environment unavailable: speech-recogniser))",
		"DH-D-XCUA-5 built, not done on Windows (DH-E-XCUA-4: dropped (environment unavailable: speech-recogniser))",
		"DH-D-CLI-8 built, not done on Linux (WSL) (DH-E-ELECTRONUPDATER-2: fail)",
		"DH-D-CLI-8 built, not done on macOS (DH-E-ELECTRONUPDATER-2: not run (macos-return-stage))",
	}
	got, unmapped := BuiltNotDone("DH-S-58", rec, proves)
	if !slices.Equal(got, want) {
		t.Errorf("BuiltNotDone:\n got %q\nwant %q", got, want)
	}
	// A scenario no design document relates to a deliverable is never reported as
	// done or as a placeholder: it is unmapped, which ready and close block on.
	if len(unmapped) != 1 || !containsAll(unmapped[0], "DH-S-58.md:", "DH-E-NOSUCH-1", "no design document names a deliverable") {
		t.Errorf("unmapped: %q, want DH-E-NOSUCH-1 alone", unmapped)
	}
	if got, unmapped := BuiltNotDone("DH-S-58", rec, nil); len(got) != 0 || len(unmapped) != 4 {
		t.Errorf("no proving relationships read: %q, unmapped %q, want every excluded or failed row unmapped", got, unmapped)
	}
	if got, unmapped := BuiltNotDone("DH-S-17", rec, proves); len(got)+len(unmapped) != 0 {
		t.Errorf("BuiltNotDone outside M4 and M5: %q %q, want none", got, unmapped)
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
		{"preflight.json", "", true},
		{"`oar-node.json#preflight`", "", true},
		{"", "`preflight.json`", true},
		{"", "run.log, preflight-oar-node.json", true},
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
