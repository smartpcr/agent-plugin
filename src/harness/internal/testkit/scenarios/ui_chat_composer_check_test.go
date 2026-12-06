//go:build scenario

package scenarios

import (
	"strings"
	"testing"
)

// composerPassing is a report every Then clause of DH-E-LEXICAL-1 holds for.
func composerPassing(origin string) composerReport {
	chip := []string{"composer-target.md"}
	return composerReport{
		Session:       "s1",
		ModuleOrigins: []string{origin, origin + "/"},
		ChipLabels:    chip, CaretAfterChip: true,
		ChipRemoved: true, UndoRestored: true, RedoRemoved: true,
		PasteOneUndo:     true,
		ComposedTimes:    1,
		BeforeReloadText: "see " + composerToken, BeforeReloadChips: chip,
		ReloadText: "see " + composerToken, ReloadChips: chip,
		DraftCleared: true, CaretAboveKeyboard: true, TablePassed: true,
	}
}

func TestComposerMisses(t *testing.T) {
	const origin = "http://127.0.0.1:4321"
	if miss := composerMisses(composerPassing(origin), origin, false); len(miss) != 0 {
		t.Errorf("a passing LEXICAL-1 report misses %q", miss)
	}
	// The same report lacks every step only DH-E-UICHAT-1 has.
	miss := composerMisses(composerPassing(origin), origin, true)
	for _, step := range []string{"step 3:", "step 6:", "step 10:", "step 11:"} {
		if !strings.Contains(strings.Join(miss, "\n"), step) {
			t.Errorf("a report without UICHAT-1's own steps does not miss %s: %q", step, miss)
		}
	}

	for _, tc := range []struct {
		name string
		edit func(*composerReport)
		want string
	}{
		{"a module from another origin", func(r *composerReport) { r.ModuleOrigins = append(r.ModuleOrigins, "https://cdn.example") }, "step 1: modules"},
		{"a policy violation", func(r *composerReport) { r.Violations = []string{"style-src"} }, "step 1: 1 policy violations"},
		{"the composed word twice", func(r *composerReport) { r.ComposedTimes = 2 }, "step 5:"},
		{"a send while composing", func(r *composerReport) { r.SentComposing = 1 }, "step 5:"},
		{"a chip lost on reload", func(r *composerReport) { r.ReloadChips = nil }, "reload:"},
		{"the page zoomed", func(r *composerReport) { r.Zoomed = true }, "touch:"},
	} {
		r := composerPassing(origin)
		tc.edit(&r)
		if miss := composerMisses(r, origin, false); len(miss) != 1 || !strings.HasPrefix(miss[0], tc.want) {
			t.Errorf("%s: misses %q, want one starting %q", tc.name, miss, tc.want)
		}
	}
}
