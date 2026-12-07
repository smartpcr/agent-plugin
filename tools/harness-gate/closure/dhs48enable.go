package closure

import (
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// The enabling-table rows of the UI and release features, DH-S-40..DH-S-46
// (harness:DSH-M4 implementation-plan Stage 10.5; tech-spec sec. 4.4, M4-DOD-7).
// Each feature is enabled on a platform only when every one of its proving rows
// on that platform reads pass in the DH-S-48 ClosureRecord; a failed or unrun
// proving row, or a platform with no proving row, leaves it disabled naming the
// rows (M4-DIS-8). macOS stays disabled (D-2, M4-DIS-7, M4-I-10).

// FeatureProof is one feature of the enabling table and the scenarios of an
// acceptance stage's ClosureRecord whose rows enable it.
type FeatureProof struct {
	Feature   string   // the Feature cell, exactly as the table spells it
	Stage     string   // the acceptance stage whose ClosureRecord holds the rows
	Scenarios []string // the proving scenarios, in the Proving rows cell's order
	Guarded   string   // the build stage's guarded batch step, if it has one ("42.8")
}

// ProvingCell is the Proving rows cell of f's rows.
func (f FeatureProof) ProvingCell() string {
	cell := fmt.Sprintf("%s (%s ClosureRecord)", strings.Join(f.Scenarios, ", "), f.Stage)
	if f.Guarded != "" {
		cell = f.Guarded + " guarded; " + cell
	}
	return cell
}

// S48Features are the features DH-S-48 proves: every DH-S-48 scenario proves
// exactly one of them, the build stage whose deliverables it exercises
// (TestS48FeaturesCoverEveryScenario).
var S48Features = []FeatureProof{
	{"UI services: jobs, settings, terminals, files and widgets", acceptance.S48Stage, []string{"DH-E-API-3", "DH-E-API-4", "DH-E-API-5", "DH-E-UICORE-4", "DH-E-UIKIT-3", "DH-E-GOUISTACK-3", "DH-E-GOUISTACK-4"}, ""},
	{"Chat and conversation", acceptance.S48Stage, []string{"DH-E-UICHAT-1", "DH-E-UICHAT-2", "DH-E-UICHAT-3", "DH-E-UICHAT-4", "DH-E-LEXICAL-1", "DH-E-UICONV-2", "DH-E-UICONV-3", "DH-E-UICONV-6", "DH-E-JOBS-5", "DH-E-LLM-5", "DH-E-BUNDLE-1", "DH-E-BUNDLE-2"}, ""},
	{"Sidebar, side panel, files, previews and terminals", acceptance.S48Stage, []string{"DH-E-UISIDE-2", "DH-E-UISIDE-3", "DH-E-UISIDE-5", "DH-E-EXEC-9"}, "42.8"},
	{"Settings, providers, plugins, permissions and skills pages", acceptance.S48Stage, []string{"DH-E-UISET-6", "DH-E-HOST-6"}, "43.9"},
	{"Work views", acceptance.S48Stage, []string{"DH-E-UIWORK-1", "DH-E-UIWORK-3", "DH-E-UIWORK-4", "DH-E-UIWORK-5", "DH-E-FS-6", "DH-E-VIEW-6"}, ""},
	{"The web product (first run, installable window)", acceptance.S48Stage, []string{"DH-E-WEBAPP-1", "DH-E-WEBAPP-2", "DH-E-WEBAPP-4", "DH-E-WEBAPP-6", "DH-E-UICONV-7"}, ""},
	{"Signed release, documentation website and operator lifecycle", acceptance.S48Stage, []string{"DH-E-ELECTRONBUILDER-1", "DH-E-BUNDLE-4", "DH-E-UTIL-3", "DH-E-JOBS-6"}, "46.7"},
}

// FeatureStates reads the ClosureRecord of rec, the record of f.Stage whose rows
// are the halves of scenarios, and returns f's state on Linux, Windows and macOS.
// A platform is enabled only when f has a proving row there and the closure would
// admit each one: recorded at its scenario's step and passed on a real run with its
// run id and commit (provingRowBlocked; M4-C-20); a missing, failed, unrun or
// mis-stepped row leaves it disabled, naming the row and why.
// Two rows for one half are an error: a row has one result.
func FeatureStates(rec *Record, scenarios []acceptance.S39Scenario, f FeatureProof) ([]EnablingState, error) {
	type key struct{ id, os string }
	rows := map[key]Row{}
	if t := rec.Extra[S39ClosureHeading]; t != nil {
		for _, r := range t.Rows {
			k := key{r.Get("scenario"), normalOS(r.Get("os"))}
			if !slices.Contains(f.Scenarios, k.id) {
				continue
			}
			if _, dup := rows[k]; dup {
				return nil, fmt.Errorf("%s:%d: %s has a second %s row; a row has one result", rec.Path, r.Line, k.id, r.Get("os"))
			}
			rows[k] = r
		}
	}
	summary := closureSummary(rec, f.Stage, scenarios)
	var out []EnablingState
	for _, p := range enablingPlatforms[:2] {
		var proving []string
		var blocked [][2]string // scenario id, why
		for _, id := range f.Scenarios {
			i := slices.IndexFunc(scenarios, func(s acceptance.S39Scenario) bool { return s.ID == id })
			if i < 0 {
				return nil, fmt.Errorf("%s: proving scenario %s is not a %s scenario", f.Feature, id, f.Stage)
			}
			half, ok := s39Half(scenarios[i], p.os)
			if !ok {
				continue
			}
			proving = append(proving, id)
			r, ok := rows[key{id, p.os}]
			if !ok {
				blocked = append(blocked, [2]string{id, "not run (no row)"})
			} else if why := provingRowBlocked(f.Stage, scenarios[i], half, r); why != "" {
				blocked = append(blocked, [2]string{id, why})
			}
		}
		st := EnablingState{Platform: p.cell}
		switch {
		case len(proving) == 0:
			st.State = fmt.Sprintf("disabled (no proving row on %s)", p.cell)
			st.Reason = fmt.Sprintf("%s ClosureRecord: none of %s runs on %s", f.Stage, strings.Join(f.Scenarios, ", "), p.cell)
		case len(blocked) == 0:
			st.State = fmt.Sprintf("enabled (%s, %s record)", strings.Join(proving, ", "), f.Stage)
			st.Reason = fmt.Sprintf("%s ClosureRecord: %d of %d proving rows on %s `pass`", f.Stage, len(proving), len(proving), p.cell)
		default:
			st.State = "disabled (" + groupByResult(blocked) + ")"
			st.Reason = summary
		}
		out = append(out, st)
	}
	return append(out, macOSState), nil
}

// provingRowBlocked is why row r, the half of scenario s, does not enable a feature,
// or "" when it does. A row enables exactly when the closure would admit it
// (scenarioClosureReady): recorded at its scenario's step, and pass from a real run
// with its run id and commit (closureRowBlockers, M4-C-20). A pass the closure
// rejects names the closure's reasons, so the table says why without a
// `harness-gate ready` run.
func provingRowBlocked(stage string, s acceptance.S39Scenario, half acceptance.AcceptanceRow, r Row) string {
	if len(stepBlockers(s.ID, s, r)) > 0 {
		return fmt.Sprintf("recorded at step %q, runs at %s", r.Get("step"), s.Step)
	}
	b := closureRowBlockers(stage, s.ID, half, r)
	if len(b) == 0 {
		return ""
	}
	if passedResult(r.Get("result")) {
		for i := range b {
			b[i] = strings.TrimPrefix(b[i], s.ID+": ")
		}
		return "pass not admitted: " + strings.Join(b, "; ")
	}
	return r.Get("result")
}

// groupByResult joins blocked rows as "A, B: result; C: other", in first-seen
// result order.
func groupByResult(blocked [][2]string) string {
	var results []string
	ids := map[string][]string{}
	for _, b := range blocked {
		if _, ok := ids[b[1]]; !ok {
			results = append(results, b[1])
		}
		ids[b[1]] = append(ids[b[1]], b[0])
	}
	var parts []string
	for _, res := range results {
		parts = append(parts, strings.Join(ids[res], ", ")+": "+res)
	}
	return strings.Join(parts, "; ")
}

// closureSummary is the Reason of a disabled row: how many required rows of
// stage's ClosureRecord pass, and whether the stage is closed (M4-DOD-3).
func closureSummary(rec *Record, stage string, scenarios []acceptance.S39Scenario) string {
	required, passed := 0, 0
	type key struct{ id, os string }
	rows := map[key]Row{}
	if t := rec.Extra[S39ClosureHeading]; t != nil {
		for _, r := range t.Rows {
			rows[key{r.Get("scenario"), normalOS(r.Get("os"))}] = r
		}
	}
	for _, s := range scenarios {
		for _, half := range s.Rows() {
			required++
			if r, ok := rows[key{s.ID, s39OS(half)}]; ok && provingRowBlocked(stage, s, half, r) == "" {
				passed++
			}
		}
	}
	state := "open"
	if refusal, _ := closeOn(rec, scenarioClosureReady(rec, stage, stage, scenarios)); refusal == "" {
		state = "closed"
	}
	return fmt.Sprintf("%s ClosureRecord: %d of %d required rows `pass`; %s %s (M4-DOD-3)", stage, passed, required, stage, state)
}

// RegenerateFeature rewrites the Proving rows, State and Reason cells of the three
// rows of f in the enabling table doc to f.ProvingCell() and states, leaving every
// other byte unchanged. It fails unless doc has exactly one row of f per platform
// of states.
func RegenerateFeature(doc string, f FeatureProof, states []EnablingState) (string, error) {
	want := map[string]EnablingState{}
	for _, s := range states {
		want[s.Platform] = s
	}
	lines := strings.Split(doc, "\n")
	seen := map[string]int{}
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		if !strings.HasPrefix(trimmed, "| "+f.Feature+" |") {
			continue
		}
		cells := splitRow(strings.TrimSpace(trimmed))
		if len(cells) != 6 {
			return "", fmt.Errorf("enabling table line %d: %d cells, want 6 (Feature | Built in | Proving rows | Platform | State | Reason)", i+1, len(cells))
		}
		platform := strings.TrimSpace(cells[3])
		s, ok := want[platform]
		if !ok {
			return "", fmt.Errorf("enabling table line %d: platform %q has no state", i+1, platform)
		}
		seen[platform]++
		cells[2], cells[4], cells[5] = f.ProvingCell(), s.State, s.Reason
		for j := range cells {
			cells[j] = strings.TrimSpace(cells[j])
		}
		lines[i] = "| " + strings.Join(cells, " | ") + " |" + strings.TrimPrefix(line, trimmed)
	}
	for _, s := range states {
		if seen[s.Platform] != 1 {
			return "", fmt.Errorf("enabling table: %d %q rows on %s, want 1", seen[s.Platform], f.Feature, s.Platform)
		}
	}
	return strings.Join(lines, "\n"), nil
}

// RegenerateS48Features is RegenerateFeature over every S48Features row, from rec,
// the DH-S-48 record.
func RegenerateS48Features(doc string, rec *Record) (string, error) {
	for _, f := range S48Features {
		states, err := FeatureStates(rec, acceptance.S48Scenarios, f)
		if err != nil {
			return "", err
		}
		if doc, err = RegenerateFeature(doc, f, states); err != nil {
			return "", err
		}
	}
	return doc, nil
}
