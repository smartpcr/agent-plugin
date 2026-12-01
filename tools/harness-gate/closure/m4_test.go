package closure

import (
	"strings"
	"testing"
)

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
