package closure

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// m4Template is the EV-7 record template of docs/stories/harness-DSH-M4/evidence/
// README.md, completed: commit placeholders become a SHA, every other placeholder a
// value, and its example scenario rows are replaced by rows.
func m4Template(t *testing.T, fill bool, rows ...string) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "stories", "harness-DSH-M4", "evidence", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ReplaceAll(string(src), "\r\n", "\n")
	_, after, ok := strings.Cut(doc, "```markdown\n")
	tmpl, _, ok2 := strings.Cut(after, "\n```\n")
	if !ok || !ok2 {
		t.Fatal("README.md has no ```markdown record template")
	}
	if !fill {
		return tmpl
	}
	var out []string
	for _, l := range strings.Split(tmpl, "\n") {
		if strings.HasPrefix(l, "| DH-E-") {
			continue
		}
		out = append(out, l)
		if strings.HasPrefix(l, "| --- | --- | --- | --- | --- | --- | --- | --- |") {
			out = append(out, rows...)
		}
	}
	filled := strings.NewReplacer("<merge commit>", "0123abc", "<commit>", "0123abc").Replace(strings.Join(out, "\n"))
	return regexp.MustCompile(`<[^>]+>`).ReplaceAllString(filled, "x")
}

const m4BuiltIndex = `built-through: DH-S-11
stages:
  DH-S-24:
    - id: DH-E-FS-9
      authored: DH-S-24
      credential: none
`

func m4Guarded(id, variant, venue, result string) string {
	return "| " + id + " | " + variant + " | " + venue + " | required | scratch home | 0123abc | " + result + " | run.txt |"
}

// The README template is the gate's record format: as written it has every section
// and column --built reads (owner defaults under the M4 heading, the manual checks
// register), and a completed copy is ready --built.
func TestM4RecordTemplateReadyBuilt(t *testing.T) {
	for _, b := range builtBlockers(record(t, m4Template(t, false))) {
		if strings.Contains(b, "no \"") || strings.Contains(b, "has no \"") {
			t.Errorf("template is missing a section or column the gate reads: %s", b)
		}
	}
	rec := record(t, m4Template(t, true,
		m4Guarded("DH-E-FS-9", "Linux (WSL)", "guarded", "passed"),
		m4Guarded("DH-E-FS-9", "macOS", "guarded", ResultMacOSReturnStage),
		m4Guarded("DH-E-CLI-1", "macOS", "later", ResultMacOSReturnStage),
	))
	if !rec.OwnerDefaults.Present || !rec.ManualChecks.Present {
		t.Fatalf("completed template: owner defaults %v, manual checks %v; want both read", rec.OwnerDefaults.Present, rec.ManualChecks.Present)
	}
	if b := Ready(index(t, m4BuiltIndex), "DH-S-24", rec, true); len(b) != 0 {
		t.Errorf("completed template: blockers %q, want none", b)
	}
	// The template has the record form the shape check holds every record to: the
	// status line, the eight impl.md sec. 7.3 fields and the four tables.
	for name, r := range map[string]*Record{"template": record(t, m4Template(t, false)), "completed template": rec} {
		if p := ShapeProblems(r); len(p) != 0 {
			t.Errorf("%s: shape problems %q, want none", name, p)
		}
		var fields []string
		for _, h := range r.Headings {
			if slices.Contains(Fields713, h) {
				fields = append(fields, h)
			}
		}
		if !slices.Equal(fields, Fields713) {
			t.Errorf("%s: sec. 7.3 fields %q, want each once in the order %q", name, fields, Fields713)
		}
	}
	if _, err := ParseRecord("x.md", strings.NewReader("## Owner defaults (M2-C-4)\n\n## Owner defaults (M4-C-10)\n")); err == nil {
		t.Error("a record giving both owner-defaults headings parsed; want section given twice")
	}
}

// With --built, a row the build stage does not judge (venue later or acceptance, not
// indexed) still may not read skip, and an M4 macOS or Safari row still reads only
// the D-2 label: the venue filter runs after the every-row invariants.
func TestM4BuiltRowInvariantsBeforeVenueFilter(t *testing.T) {
	x := index(t, m4BuiltIndex)
	pass := m4Guarded("DH-E-FS-9", "Linux (WSL)", "guarded", "passed")
	for _, tc := range []struct {
		row, name, want string
	}{
		{m4Guarded("DH-E-CLI-1", "Linux (WSL)", "later", "skip"), "DH-E-CLI-1 [Linux (WSL)]", "TEC-5 rule 3"},
		{m4Guarded("DH-E-CLI-1", "Windows", "acceptance", "skipped"), "DH-E-CLI-1 [Windows]", "TEC-5 rule 3"},
		{m4Guarded("DH-E-EXEC-4", "macOS", "acceptance", "pass"), "DH-E-EXEC-4 [macOS]", "INV-15"},
		{m4Guarded("DH-E-EXEC-4", "Safari", "later", "skip"), "DH-E-EXEC-4 [Safari]", "INV-15"},
		{m4Guarded("DH-E-EXEC-4", "Linux (WSL)", "later", ResultMacOSReturnStage), "DH-E-EXEC-4 [Linux (WSL)]", "excludes only a macOS or Safari row"},
	} {
		b := Ready(x, "DH-S-24", record(t, m4Template(t, true, pass, tc.row)), true)
		if got := naming(b, tc.name, tc.want); len(got) != 1 || len(b) != 1 {
			t.Errorf("--built with %s: blockers %q, want exactly one naming %q", tc.row, b, tc.want)
		}
	}
}

// m4Index indexes three DH-S-39 scenarios: one with a macOS row, one run only on
// macOS and one run on Linux.
const m4Index = `built-through: DH-S-11
stages:
  DH-S-39:
    - id: DH-E-HOST-8
      authored: DH-S-15
      credential: none
    - id: DH-E-EXEC-2
      authored: DH-S-39
      credential: none
    - id: DH-E-EXEC-4
      authored: DH-S-39
      credential: none
  DH-S-22:
    - id: DH-E-UIKIT-5
      authored: DH-S-21
      credential: none
`

func m4Row(id, variant, result string) string {
	return "| " + id + " | " + variant + " | acceptance | required | lane | 0123abc | " + result + " | run.txt |"
}

// Scenario: macOS row label enforced (INV-15, D-2; TEC-5 rule 3).
func TestM4MacOSRowLabelEnforced(t *testing.T) {
	x := index(t, m4Index)
	rec := record(t, stageRecord("open",
		m4Row("DH-E-HOST-8", "macOS", "pass"),
		m4Row("DH-E-EXEC-2", "macOS", ResultMacOSReturnStage),
		m4Row("DH-E-EXEC-4", "Linux", "skip"),
	))
	b := Ready(x, "DH-S-39", rec, false)
	if got := naming(b, "DH-E-HOST-8 [macOS]", "INV-15", ResultMacOSReturnStage); len(got) != 1 {
		t.Errorf("blockers %q, want one naming the macOS pass row as an INV-15 violation", b)
	}
	if got := naming(b, "DH-E-EXEC-4 [Linux]", "TEC-5 rule 3", "fail (preflight: <service>)"); len(got) != 1 {
		t.Errorf("blockers %q, want one naming the Linux skip row as a TEC-5 rule 3 violation", b)
	}
	if got := naming(b, "DH-E-EXEC-2"); len(got) != 0 {
		t.Errorf("the not run (macos-return-stage) row holds the stage open: %q", got)
	}
	if len(b) != 2 {
		t.Errorf("blockers %q, want exactly the INV-15 and TEC-5 rule 3 ones", b)
	}

	// The excluded row alongside a passed Linux row leaves nothing open.
	ok := record(t, stageRecord("open",
		m4Row("DH-E-HOST-8", "Linux", "pass"),
		m4Row("DH-E-HOST-8", "Safari", ResultMacOSReturnStage),
		m4Row("DH-E-EXEC-2", "macOS", ResultMacOSReturnStage),
		m4Row("DH-E-EXEC-4", "Windows", "passed"),
	))
	if b := Ready(x, "DH-S-39", ok, false); len(b) != 0 {
		t.Errorf("excluded macOS rows and passed others: blockers %q, want none", b)
	}
}

// A macOS or Safari row of an M4 stage reads only the D-2 label; the label belongs to
// no other row, and outside M4 it is "not run" (M3's DH-S-22 Safari rows still run).
func TestM4MacOSLabelScope(t *testing.T) {
	x := index(t, m4Index)
	for _, tc := range []struct {
		stage, id, variant, result, want string
	}{
		{"DH-S-39", "DH-E-HOST-8", "macOS 14", "skipped", "INV-15"},
		{"DH-S-39", "DH-E-HOST-8", "Safari", "failed", "INV-15"},
		{"DH-S-39", "DH-E-HOST-8", "macOS", "out of scope (platforms-windows-wsl)", "INV-15"},
		{"DH-S-39", "DH-E-EXEC-4", "Linux", ResultMacOSReturnStage, "excludes only a macOS or Safari row"},
		{"DH-S-22", "DH-E-UIKIT-5", "safari", ResultMacOSReturnStage, "counts as not run"},
	} {
		b := Ready(x, tc.stage, record(t, stageRecord("open", m4Row(tc.id, tc.variant, tc.result))), false)
		if got := naming(b, tc.id+" ["+tc.variant+"]", tc.want); len(got) != 1 {
			t.Errorf("%s %s [%s] %q: blockers %q, want one naming %q", tc.stage, tc.id, tc.variant, tc.result, b, tc.want)
		}
	}
}

// TEC-5 rule 3: a missing service is "fail (preflight: <service>)", never skip, and
// such a row did not run.
func TestPreflightFailureHoldsRowOpen(t *testing.T) {
	x := index(t, store1Index)
	for result, want := range map[string]string{
		PreflightFailure("bwrap"): "the preflight found bwrap missing",
		"fail (preflight: )":      "a failed preflight reads",
		"skip":                    "TEC-5 rule 3",
		"pass":                    "",
	} {
		b := Ready(x, "DH-S-16", record(t, stageRecord("open", row("DH-E-STORE-1", result))), false)
		if want == "" {
			if len(b) != 0 {
				t.Errorf("result %q: blockers %q, want none", result, b)
			}
			continue
		}
		if len(b) != 1 || !strings.Contains(b[0], want) {
			t.Errorf("result %q: blockers %q, want one containing %q", result, b, want)
		}
	}
}

// Scenario: Held-open register is complete (M4-DOD-6, impl.md sec. 10.3).
func TestM4HeldOpenRegisterComplete(t *testing.T) {
	closing := map[string]string{
		"H-1": "30.7", "H-2": "23.13", "H-3": "23.13", "H-4": "30.7", "H-5": "23.13", "H-6": "25.8",
		"H-8": "41.10", "H-9": "34.8", "H-10": "29.7", "H-11": "36.5", "H-12": "34.8", "H-22": "43.2",
	}
	opening := map[string]string{"H-15": "35.6", "H-16": "43.6", "H-17": "43.6", "H-18": "44.4", "H-20": "42.7"}
	seen := map[string]int{}
	for _, h := range M4HeldOpen {
		seen[h.ID]++
		closeStage, _, _ := strings.Cut(h.ClosingStep, ".")
		switch {
		case closing[h.ID] != "":
			if h.ClosingStep != closing[h.ID] || h.OpeningStep != "" {
				t.Errorf("%s: opening %q, closing %q; want closed at %s by M4", h.ID, h.OpeningStep, h.ClosingStep, closing[h.ID])
			}
		case opening[h.ID] != "":
			if h.OpeningStep != opening[h.ID] || (h.ClosingStep != "50.8" && h.ClosingStep != "52.13") {
				t.Errorf("%s: opening %q, closing %q; want opened at %s and closed at 50.8 or 52.13 (M5)", h.ID, h.OpeningStep, h.ClosingStep, opening[h.ID])
			}
		default:
			t.Errorf("%s is not an M4 held-open item", h.ID)
		}
		if closing[h.ID] != "" && !M4Stage("DH-S-"+closeStage) {
			t.Errorf("%s closes at %s, outside DH-S-23..DH-S-48", h.ID, h.ClosingStep)
		}
	}
	for id := range closing {
		if seen[id] != 1 {
			t.Errorf("%s listed %d times; want once", id, seen[id])
		}
	}
	for id := range opening {
		if seen[id] != 1 {
			t.Errorf("%s listed %d times; want once", id, seen[id])
		}
	}
}

// A skipped replay row of a real-model entry is rejected even beside a passed
// real-model row of the same key: skip is refused on every row before the replay row
// is neutralised (TEC-5 rule 3, M4-DOD-3).
func TestSkipRejectedOnReplayRow(t *testing.T) {
	s, x := Stories[m3Story], index(t, m3Index)
	real := m3Row("DH-E-HUMAN-1", "chromium", "acceptance", "real-model", "passed")
	for _, result := range []string{"skip", "skipped", "Skipped (no browser)"} {
		skipped := m3Row("DH-E-HUMAN-1", "chromium", "acceptance", "replay", result)
		b := s.Ready(x, "DH-S-22", m3Record(t, "open", real, skipped), false)
		if got := naming(b, "DH-E-HUMAN-1 [chromium]", "TEC-5 rule 3", "fail (preflight: <service>)"); len(got) != 1 {
			t.Errorf("replay row %q beside a passed real-model row: blockers %q, want the TEC-5 rule 3 blocker", result, b)
		}
	}
	if b := s.Ready(x, "DH-S-22", m3Record(t, "open", real, m3Row("DH-E-HUMAN-1", "chromium", "acceptance", "replay", "passed")), false); len(naming(b, "DH-E-HUMAN-1")) != 0 {
		t.Errorf("a passed replay row beside a passed real-model row: blockers %q, want none", b)
	}
}

// The committed DH-S-27 record (implementation-plan Stage 3.5): the macOS rows of
// batch 27.8 read the D-2 label and are excluded, not skipped. With only the Linux
// (WSL) and Windows rows passed, no scenario of DH-S-27 holds the stage open.
func TestDHS27RecordExcludesMacOSRows(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	src, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M4", "evidence", "DH-S-27.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ReplaceAll(string(src), "\r\n", "\n")
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := x.Stage("DH-S-27")
	if !ok || len(entry.Scenarios) == 0 {
		t.Fatalf("%s has no DH-S-27 scenarios", acceptance.IndexPath)
	}
	parse := func(doc string) *Record {
		t.Helper()
		rec, err := ParseRecord("DH-S-27.md", strings.NewReader(doc))
		if err != nil {
			t.Fatalf("ParseRecord: %v", err)
		}
		return rec
	}
	rec := parse(doc)
	if p := ShapeProblems(rec); len(p) != 0 {
		t.Errorf("DH-S-27.md: shape problems %q, want none", p)
	}
	for _, id := range []string{"DH-E-FS-4", "DH-E-CLI-1", "DH-E-CLI-2", "DH-E-VIEW-2"} {
		if !strings.Contains(doc, "| "+id+" | macOS | guarded | required | | | "+ResultMacOSReturnStage+" | |") {
			t.Errorf("DH-S-27.md: %s has no macOS row reading %q", id, ResultMacOSReturnStage)
		}
	}
	if b := naming(scenarioBlockers(entry, rec, true), "[macOS]"); len(b) != 0 {
		t.Errorf("open record: macOS rows blocked %q; want them excluded", b)
	}

	notRun := regexp.MustCompile(`\| required \| \| \| not run \([^)]*\) \| \|$`)
	pass := func(label string) string {
		var out []string
		for _, l := range strings.Split(doc, "\n") {
			if strings.HasPrefix(l, "| DH-E-") && !strings.Contains(l, "| macOS |") {
				l = notRun.ReplaceAllString(l, "| required | scratch home and repository | 0123abc | passed | run.txt |")
			}
			if label != "" {
				l = strings.ReplaceAll(l, ResultMacOSReturnStage, label)
			}
			out = append(out, l)
		}
		return strings.Join(out, "\n")
	}
	if b := scenarioBlockers(entry, parse(pass("")), true); len(b) != 0 {
		t.Errorf("Linux (WSL) and Windows rows passed: scenario blockers %q, want none", b)
	}
	// Any other result on a macOS row is an INV-15 blocker, so the exclusion is the
	// label's, not the variant's.
	b := scenarioBlockers(entry, parse(pass("not run (no mac)")), true)
	if got := naming(b, "[macOS]", "INV-15"); len(got) != 4 {
		t.Errorf("macOS rows relabelled: blockers %q, want four INV-15 blockers naming [macOS]", b)
	}
}
