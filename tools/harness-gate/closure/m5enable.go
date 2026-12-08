package closure

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The harness:DSH-M5 enabling table (tech-spec sec. 2.3, M5-W-9; implementation-plan
// Stage 1.2 writes its skeleton, Stage 11.7 fills it at DH-S-58 close).

// M5EnablingTablePath is the M5 enabling table, relative to the repository root.
const M5EnablingTablePath = "docs/stories/harness-DSH-M5/evidence/enabling-table.md"

// The fixed states of M5 enabling-table rows.
const (
	M5MacOSState      = "disabled (D-M5-2)"
	M5CredentialState = "disabled (open (credential policy), D-M5-3)"
	M5UpdateKeyState  = "disabled for public builds (D-M5-6)"
)

// M5LiftIDs are the rows of the table's lift section, in order (tech-spec sec. 2.3).
var M5LiftIDs = []string{"M5-L-1", "M5-L-2", "M5-L-3", "M5-L-4", "M5-L-5", "M5-L-6"}

// M5CredentialFeatures are the features no M5 run can enable: no cloud account and no
// vendor key is supplied (D-M5-3).
var M5CredentialFeatures = []string{"DH-D-LLM-7", "DH-D-LLM-8", "DH-D-LLM-9", "DH-D-STORE-9", "DH-D-CONNECT-11"}

// M5UpdateKeyFeatures stay disabled for public builds throughout M5 (D-M5-6).
var M5UpdateKeyFeatures = []string{"DH-D-CLI-8", "DH-D-WEBAPP-10"}

// M5Lift is one row of the lift section.
type M5Lift struct {
	ID, State, Reason string
	Line              int
}

// M5Feature is one platform row of a feature: Key is the backticked ID leading its
// Feature cell (a DH-D-* deliverable or an M5-CAP-* capability).
type M5Feature struct {
	Key, Feature, BuiltIn, Proving string
	EnablingState
	Line int
}

// M5EnablingTable is the parsed M5 enabling table.
type M5EnablingTable struct {
	Lifts    []M5Lift
	Features []M5Feature
}

// State is the row of feature key on platform (Windows, Linux or macOS).
func (t *M5EnablingTable) State(key, platform string) (EnablingState, bool) {
	for _, f := range t.Features {
		if f.Key == key && f.Platform == platform {
			return f.EnablingState, true
		}
	}
	return EnablingState{}, false
}

// ReadM5EnablingTable reads and parses the M5 enabling table of the repository at root.
func ReadM5EnablingTable(root string) (*M5EnablingTable, error) {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(M5EnablingTablePath)))
	if err != nil {
		return nil, err
	}
	return ParseM5EnablingTable(string(b))
}

// ParseM5EnablingTable parses doc, the M5 enabling table, and holds its fixed rows: the
// lift section lists M5-L-1..M5-L-6 once each in order; every feature has exactly one
// Windows, Linux and macOS row, in that order; every macOS row reads M5MacOSState; the
// M5CredentialFeatures read M5CredentialState and the M5UpdateKeyFeatures
// M5UpdateKeyState on Windows and Linux; any other state is `pending`, `enabled (...)`
// or `disabled ...`.
func ParseM5EnablingTable(doc string) (*M5EnablingTable, error) {
	t := &M5EnablingTable{}
	var errs []string
	fail := func(line int, format string, a ...any) {
		errs = append(errs, fmt.Sprintf("enabling table line %d: ", line)+fmt.Sprintf(format, a...))
	}
	section := ""
	for i, raw := range strings.Split(doc, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "## ") {
			section = strings.TrimPrefix(line, "## ")
			continue
		}
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|---") {
			continue
		}
		cells := splitRow(line)
		for j := range cells {
			cells[j] = strings.TrimSpace(cells[j])
		}
		if len(cells) != 6 {
			fail(i+1, "%d cells, want 6", len(cells))
			continue
		}
		if cells[0] == "ID" || cells[0] == "Feature" {
			continue
		}
		switch {
		case strings.HasPrefix(section, "Lifted M4 restrictions"):
			t.Lifts = append(t.Lifts, M5Lift{ID: cells[0], State: cells[4], Reason: cells[5], Line: i + 1})
		case section == "Per feature and platform":
			key, _, ok := strings.Cut(strings.TrimPrefix(cells[0], "`"), "`")
			if !ok || !strings.HasPrefix(cells[0], "`") {
				fail(i+1, "feature %q does not lead with its backticked ID", cells[0])
				continue
			}
			t.Features = append(t.Features, M5Feature{Key: key, Feature: cells[0], BuiltIn: cells[1], Proving: cells[2],
				EnablingState: EnablingState{Platform: cells[3], State: cells[4], Reason: cells[5]}, Line: i + 1})
		}
	}
	if len(t.Lifts) != len(M5LiftIDs) {
		errs = append(errs, fmt.Sprintf("enabling table: %d lift rows, want %d (%s)", len(t.Lifts), len(M5LiftIDs), strings.Join(M5LiftIDs, ", ")))
	} else {
		for i, l := range t.Lifts {
			if l.ID != M5LiftIDs[i] {
				fail(l.Line, "lift row %q, want %s", l.ID, M5LiftIDs[i])
			}
		}
	}
	platforms := []string{"Windows", "Linux", "macOS"}
	seen := map[string]bool{}
	for i := 0; i < len(t.Features); i += len(platforms) {
		key := t.Features[i].Key
		if seen[key] {
			fail(t.Features[i].Line, "feature %s listed twice", key)
		}
		seen[key] = true
		for j, p := range platforms {
			if i+j >= len(t.Features) || t.Features[i+j].Key != key || t.Features[i+j].Platform != p {
				fail(t.Features[i].Line, "feature %s: want one row per platform, in the order %s", key, strings.Join(platforms, ", "))
				break
			}
			if why := m5StateProblem(t.Features[i+j]); why != "" {
				fail(t.Features[i+j].Line, "%s on %s: %s", key, p, why)
			}
		}
	}
	for _, k := range append(append([]string{}, M5CredentialFeatures...), M5UpdateKeyFeatures...) {
		if !seen[k] {
			errs = append(errs, fmt.Sprintf("enabling table: no rows for %s", k))
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return t, nil
}

// m5StateProblem is why f's State breaks a fixed rule, or "".
func m5StateProblem(f M5Feature) string {
	want := ""
	switch {
	case f.Platform == "macOS":
		want = M5MacOSState
	case slices.Contains(M5CredentialFeatures, f.Key):
		want = M5CredentialState
	case slices.Contains(M5UpdateKeyFeatures, f.Key):
		want = M5UpdateKeyState
	}
	if want != "" {
		if f.State != want {
			return fmt.Sprintf("state %q, want %q", f.State, want)
		}
		return ""
	}
	if f.State == "pending" || strings.HasPrefix(f.State, "enabled (") || strings.HasPrefix(f.State, "disabled") {
		return ""
	}
	return fmt.Sprintf("state %q is not pending, enabled (...) or disabled ...", f.State)
}
