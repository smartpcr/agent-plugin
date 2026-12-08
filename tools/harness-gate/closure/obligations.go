package closure

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// ScenarioRow is one scenario row a stage record owes: the scenario, its variant, its
// venue and its leg. A row whose venue or leg is edited no longer matches, so the
// owed row reads missing rather than letting its result go unjudged.
type ScenarioRow struct {
	Scenario, Variant, Venue, Leg string
}

// ManualCheck is one manual check a stage record owes: its step and the check itself,
// so a check cannot be replaced by a second copy of another check of the same step.
type ManualCheck struct {
	Step, Check string
}

// Obligations are the rows a stage record owes from the day Stage 1.1 created it
// (implementation-plan Stage 1.1: "every step has a commit SHA, manual checks and
// owner defaults recorded"): impl.md's steps of the stage, the manual checks it names
// (by step and check), the impl.md sec. 9.1 owner defaults whose "Confirm
// before" is the stage, and the scenario rows of its run. Deleting an owed row is a
// blocker, never a way to remove one.
type Obligations struct {
	Steps         []string
	ManualChecks  []ManualCheck
	OwnerDefaults []string
	Scenarios     []ScenarioRow

	// MinCoverage, when set, is the percentage every figure of the record's "Coverage:"
	// lines must reach (QG: every touched package); at least one figure is owed.
	MinCoverage float64
	// DefaultsCite, when set, is the decision the owner-defaults rows must cite
	// (M3-DOD-5: m3-unconfirmed-defaults).
	DefaultsCite string
	// BuiltAfter are the stages of the same story whose records must be built (pass
	// ready --built, as ProofProblems judges built) before this record is (harness:DSH-M3
	// tech-spec sec. 3.1 table (b)). Prior-story stages are the story entry's.
	BuiltAfter []string
	// OpenList, when set, are the held-open items the built record must publish in its
	// open list, each with the step impl.md sec. 10.3 names to close it (DH-S-21 "Exit
	// evidence": the open list published for M3).
	OpenList []HeldItem
	// StepOf, when set, is the impl.md step that runs a scenario row (by scenario and
	// variant), so a refused milestone names the steps still open (M3-DOD-7).
	StepOf func(scenario, variant string) string
}

// OpenSteps are the steps (in Steps order) whose owed scenario rows have not all
// passed in rec, each with those rows: a row missing, or none of its rows counting as
// Ready counts it against entry (the stage's index entry), so a replay row never
// closes a real-model scenario's step (M3-C-6) nor a manual run its step (M3-C-7). It
// is nil when StepOf is unset. It names; ready decides.
func (ob Obligations) OpenSteps(entry acceptance.Stage, rec *Record) []string {
	if ob.StepOf == nil || rec == nil {
		return nil
	}
	want := map[string]acceptance.Evidence{}
	for _, e := range entry.Scenarios {
		want[e.ID] = e.Evidence
	}
	open := map[string][]string{}
	for _, o := range ob.Scenarios {
		counted, failed := false, false
		for _, r := range rec.Scenarios.Rows {
			if r.Get("scenario") != o.Scenario || !strings.EqualFold(r.Get("variant"), o.Variant) ||
				!strings.EqualFold(r.Get("venue"), o.Venue) || !strings.EqualFold(r.Get("leg"), o.Leg) {
				continue
			}
			switch ok, neutral := rowCounts(entry.ID, want[o.Scenario], r); {
			case ok:
				counted = true
			case !neutral:
				failed = true
			}
		}
		if !counted || failed {
			step := ob.StepOf(o.Scenario, o.Variant)
			open[step] = append(open[step], o.Scenario+" ["+o.Variant+"]")
		}
	}
	var out []string
	for _, step := range ob.Steps {
		if rows := open[step]; len(rows) > 0 {
			out = append(out, fmt.Sprintf("%s (%s)", step, strings.Join(rows, ", ")))
		}
	}
	// A row whose StepOf is not one of Steps is still named, never dropped (M3-DOD-7).
	for _, step := range slices.Sorted(maps.Keys(open)) {
		if !slices.Contains(ob.Steps, step) {
			out = append(out, fmt.Sprintf("unmapped step %q (%s)", step, strings.Join(open[step], ", ")))
		}
	}
	return out
}

// HeldItem is one held-open item of impl.md sec. 10.3 and the step that closes it.
type HeldItem struct {
	ID, ClosingStep string
}

// M4HeldItem is one item of the harness:DSH-M4 held-open register: closed by an M4
// step (OpeningStep empty), or opened by an M4 step (the build step of the dependent
// that waits) and closed by a harness:DSH-M5 step.
type M4HeldItem struct {
	ID, OpeningStep, ClosingStep string
}

// M4HeldOpen is the harness:DSH-M4 held-open register (impl.md sec. 10.3; M4-DOD-6):
// the items an M4 step closes, and the items an M4 step opens and a harness:DSH-M5
// step (50.8 or 52.13) closes. A stage that holds a closing step closes only once
// its item is closed; an opened item stays open at the M4 milestone.
var M4HeldOpen = []M4HeldItem{
	{ID: "H-1", ClosingStep: "30.7"},                        // SDK-4: the session-activation hook for schedules (JOBS-5)
	{ID: "H-2", ClosingStep: "23.13"},                       // SDK-4: exact-id route validation beyond one provider (LLM-4)
	{ID: "H-3", ClosingStep: "23.13"},                       // SDK-4: admission of inline images (STORAGE-4)
	{ID: "H-4", ClosingStep: "30.7"},                        // SDK-5: a goal's stop signal in run results (JOBS-8)
	{ID: "H-5", ClosingStep: "23.13"},                       // API-5: the model catalogue (LLM-4)
	{ID: "H-6", ClosingStep: "25.8"},                        // API-5: the skill catalogue (CONTEXT-9)
	{ID: "H-8", ClosingStep: "41.10"},                       // UICONV-1: the user-text view with chips and masked credentials (UICHAT-5)
	{ID: "H-9", ClosingStep: "34.8"},                        // HOST-10: plugin rows of the inventory (EXT-4)
	{ID: "H-10", ClosingStep: "29.7"},                       // UTIL-7: replay of a session that has children (SUBAGENT-2)
	{ID: "H-11", ClosingStep: "36.5"},                       // CONTEXT-8: the Office skill text (MEDIA-4)
	{ID: "H-12", ClosingStep: "34.8"},                       // CONTEXT-8: plugin-provided skills (EXT-5)
	{ID: "H-22", ClosingStep: "43.2"},                       // UIKIT-3: the appearance controls of General settings (UISET-2)
	{ID: "H-15", OpeningStep: "35.6", ClosingStep: "50.8"},  // HUMAN-10: a confirmed session upload attached to feedback (VIEW-9)
	{ID: "H-16", OpeningStep: "43.6", ClosingStep: "52.13"}, // UISET-7: account linking for a protected MCP server (CONNECT-4)
	{ID: "H-17", OpeningStep: "43.6", ClosingStep: "52.13"}, // UISET-7: connectors (CONNECT-9)
	{ID: "H-18", OpeningStep: "44.4", ClosingStep: "52.13"}, // UIWORK-6: the job of a background run (PTC-6)
	{ID: "H-20", OpeningStep: "42.7", ClosingStep: "50.8"},  // UISIDE-9: "Open in" (HOST-9)
}

// M5HeldItem is one item of the harness:DSH-M5 held-open register: closed by an M5
// step, or withdrawn (Withdrawn says how it was delivered instead).
type M5HeldItem struct {
	ID, ClosingStep, Withdrawn string
}

// M5HeldOpen is the harness:DSH-M5 held-open register (impl.md sec. 10.3; C238): the
// items M4 opened for an M5 step to close. H-19 is withdrawn, never held open. At the
// M5 close the register reads empty (M5-DOD-6).
var M5HeldOpen = []M5HeldItem{
	{ID: "H-15", ClosingStep: "50.8"},  // HUMAN-10: a confirmed session upload attached to feedback (VIEW-9)
	{ID: "H-20", ClosingStep: "50.8"},  // UISIDE-9: "Open in" (HOST-9)
	{ID: "H-16", ClosingStep: "52.13"}, // UISET-7: account linking for a protected MCP server (CONNECT-4)
	{ID: "H-17", ClosingStep: "52.13"}, // UISET-7: connectors (CONNECT-9)
	{ID: "H-18", ClosingStep: "52.13"}, // UIWORK-6: the job of a background run (PTC-6)
	{ID: "H-19", Withdrawn: "delivered as WEBAPP-10 in 50.7"},
}

// M5StillHeldOpen are the M5 register items still open when the steps for which
// closed reports true have closed: "H-15 (closes at step 50.8)". A withdrawn item is
// never listed.
func M5StillHeldOpen(closed func(step string) bool) []string {
	var out []string
	for _, h := range M5HeldOpen {
		if h.Withdrawn == "" && !closed(h.ClosingStep) {
			out = append(out, fmt.Sprintf("%s (closes at step %s)", h.ID, h.ClosingStep))
		}
	}
	return out
}

// M5RegisterBlockers are the M5 close's held-open blockers: the register must read
// empty (M5-DOD-6), so each item still open is one.
func M5RegisterBlockers(closed func(step string) bool) []string {
	var out []string
	for _, h := range M5StillHeldOpen(closed) {
		out = append(out, fmt.Sprintf("held-open item %s is still open; the register must read empty at the M5 close (M5-DOD-6)", h))
	}
	return out
}

var coveragePercent = regexp.MustCompile(`(\d+(?:\.\d+)?)\s?%`)

// builtExtras are the blockers of MinCoverage and DefaultsCite.
func (ob Obligations) builtExtras(rec *Record) []string {
	var out []string
	if ob.MinCoverage > 0 {
		var figures []string
		for _, l := range rec.Coverage {
			for _, m := range coveragePercent.FindAllStringSubmatch(l, -1) {
				figures = append(figures, m[1])
				if v, _ := strconv.ParseFloat(m[1], 64); v < ob.MinCoverage {
					out = append(out, fmt.Sprintf("coverage %s%% is below %g%%; every touched package owes at least that (QG)", m[1], ob.MinCoverage))
				}
			}
		}
		if len(figures) == 0 {
			out = append(out, fmt.Sprintf("no coverage recorded: a %q line with each touched package's figure (at least %g%%, QG) is owed", coveragePrefix, ob.MinCoverage))
		}
	}
	if ob.DefaultsCite != "" && len(ob.OwnerDefaults) > 0 {
		for _, r := range rec.OwnerDefaults.Rows {
			for _, d := range ob.OwnerDefaults {
				if normalDefault(r.Get("default")) == normalDefault(d) && !slices.ContainsFunc(slices.Collect(maps.Values(r.Cells)), func(v string) bool { return strings.Contains(v, ob.DefaultsCite) }) {
					out = append(out, fmt.Sprintf("owner default %q does not cite %s in %s (M3-DOD-5)", d, ob.DefaultsCite, OwnerDefaultsHeading))
				}
			}
		}
	}
	if len(ob.OpenList) > 0 {
		out = append(out, ob.openListProblems(rec)...)
	}
	return out
}

// openListProblems are the blockers of OpenList: the section and its item and closing
// step columns, one row per owed item naming the closing step impl.md gives it, and no
// row whose item is blank or not owed (a withdrawn, not-yet-open or mistyped item).
func (ob Obligations) openListProblems(rec *Record) []string {
	t := rec.OpenList
	if !t.Present {
		return []string{fmt.Sprintf("no %q section: the stage publishes the items still held open, each with its closing step (impl.md exit evidence)", OpenListHeading)}
	}
	var out []string
	for _, c := range []string{"item", "closing step", "state"} {
		if !t.Has(c) {
			out = append(out, fmt.Sprintf("%s has no %q column", OpenListHeading, c))
		}
	}
	if len(out) > 0 {
		return out
	}
	owed := map[string]bool{}
	for _, h := range ob.OpenList {
		owed[openCell(h.ID)] = true
	}
	rows := map[string][]Row{}
	for _, r := range t.Rows {
		switch id := openCell(r.Get("item")); {
		case id == "":
			out = append(out, fmt.Sprintf("a row of %s has no item; each row names one held-open item of impl.md sec. 10.3", OpenListHeading))
		case !owed[id]:
			out = append(out, fmt.Sprintf("open-list item %q is not held open by impl.md sec. 10.3; the open list publishes only the items still held open", r.Get("item")))
		default:
			rows[id] = append(rows[id], r)
		}
	}
	for _, h := range ob.OpenList {
		switch rs := rows[openCell(h.ID)]; {
		case len(rs) == 0:
			out = append(out, fmt.Sprintf("held-open item %s has no row in %s; it closes at step %s", h.ID, OpenListHeading, h.ClosingStep))
		case len(rs) > 1:
			out = append(out, fmt.Sprintf("held-open item %s is listed %d times in %s; each item is listed once", h.ID, len(rs), OpenListHeading))
		default:
			if got := strings.TrimSpace(strings.TrimPrefix(openCell(rs[0].Get("closing step")), "step")); got != h.ClosingStep {
				out = append(out, fmt.Sprintf("held-open item %s: closing step %q, impl.md sec. 10.3 gives step %s", h.ID, rs[0].Get("closing step"), h.ClosingStep))
			}
			if st := openCell(rs[0].Get("state")); st != "open" && !strings.HasPrefix(st, "open (") {
				out = append(out, fmt.Sprintf("held-open item %s: state %q; the open list publishes it still open until step %s closes it", h.ID, rs[0].Get("state"), h.ClosingStep))
			}
		}
	}
	return out
}

// openCell is an open-list cell as judged: item, closing step and state alike are
// compared without surrounding space or code backticks and without case, so a
// record in the house style of the manual-checks Label column (`30.7`) reads the same.
func openCell(s string) string {
	return strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(s), "`")))
}

// Missing returns the owed rows rec does not have. With built the steps, manual
// checks and owner defaults are read; the scenario rows always are.
func (ob Obligations) Missing(rec *Record, built bool) []string {
	var out []string
	if built {
		have := map[string]bool{}
		for _, r := range rec.Steps.Rows {
			have[r.Get("step")] = true
		}
		for _, s := range ob.Steps {
			if !have[s] {
				out = append(out, fmt.Sprintf("step %s has no row in %s; the stage owes every step its commit", s, StepsHeading))
			}
		}
		checks := map[ManualCheck]int{}
		for _, r := range rec.ManualChecks.Rows {
			c := ManualCheck{r.Get("step"), normalDefault(r.Get("check"))}
			if checks[c]++; checks[c] == 2 {
				out = append(out, fmt.Sprintf("step %s: manual check %q is listed twice in %s; each check is recorded once", c.Step, r.Get("check"), ManualChecksHeading))
			}
		}
		for _, c := range ob.ManualChecks {
			if checks[ManualCheck{c.Step, normalDefault(c.Check)}] == 0 {
				out = append(out, fmt.Sprintf("step %s: manual check %q has no row in %s; the stage owes it", c.Step, c.Check, ManualChecksHeading))
			}
		}
		defaults := map[string]bool{}
		for _, r := range rec.OwnerDefaults.Rows {
			defaults[normalDefault(r.Get("default"))] = true
		}
		for _, d := range ob.OwnerDefaults {
			if !defaults[normalDefault(d)] {
				out = append(out, fmt.Sprintf("owner default %q has no row in %s; it is confirmed or its document changed before the stage closes (M2-C-4)", d, OwnerDefaultsHeading))
			}
		}
	}
	rows := map[ScenarioRow]bool{}
	for _, r := range rec.Scenarios.Rows {
		rows[ScenarioRow{r.Get("scenario"), r.Get("variant"), strings.ToLower(r.Get("venue")), strings.ToLower(r.Get("leg"))}] = true
	}
	for _, s := range ob.Scenarios {
		if !rows[s] {
			out = append(out, fmt.Sprintf("%s [%s] (venue %s, leg %s) has no row in %s; the stage owes it (M2-C-2)", s.Scenario, s.Variant, s.Venue, s.Leg, ScenariosHeading))
		}
	}
	return out
}

func normalDefault(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(s, "`", "")), " "))
}

// m2Obligations are the rows of the harness:DSH-M2 records as Stage 1.1 created them.
var m2Obligations = map[string]Obligations{
	"DH-S-12": {
		Steps: []string{"12.1", "12.2", "12.3", "12.4", "12.5"},
		ManualChecks: []ManualCheck{
			{"12.2", "the write tool asked for a path outside the roots through a symbolic link: the denial (scratch directory)"},
			{"12.2", "a directory swapped for a link during a write: the fence held (scratch directory)"},
		},
		OwnerDefaults: []string{"Full-access label", "UTF-8-only text tools"},
	},
	"DH-S-13": {
		Steps: []string{"13.1", "13.2", "13.3", "13.4", "13.5", "13.6", "13.7", "13.8"},
		ManualChecks: []ManualCheck{
			{"13.4", "on a Linux host, a confined command that writes outside its roots: the denial and the reported enforcement"},
			{"13.3", "both backends removed: the command did not run"},
		},
		OwnerDefaults: []string{"`partial` when delegated execution cannot be stopped"},
	},
	"DH-S-14": {
		Steps: []string{"14.1", "14.2", "14.3", "14.4", "14.5"},
		ManualChecks: []ManualCheck{
			{"14.2", "the composed tree of each profile previewed: which layer supplied three chosen values"},
			{"14.3", "a preset edited while a test session runs: the session keeps its revision"},
		},
	},
	"DH-S-15": {
		Steps: []string{"15.1", "15.2", "15.3", "15.4", "15.5", "15.6", "15.7", "15.8"},
		ManualChecks: []ManualCheck{
			{"15.2", "a listener refuses a request without the cookie, from another origin, and from a process the host started for the model"},
			{"15.6", "one session driven by hand over stdio with typed JSON lines"},
		},
		OwnerDefaults: []string{"No SDK session grant", "Client time zone"},
	},
	"DH-S-16": {
		Steps: []string{"16.1", "16.2", "16.3", "16.4", "16.5", "16.6", "16.7", "16.8", "16.9", "16.10"},
		ManualChecks: []ManualCheck{
			{"16.3", "one `dsh headless` prompt on the signed-in Claude Code route (M2-I-1) with an approval answered on the terminal"},
			{"16.4", "Ctrl-C during a tool call"},
			{"16.5", "a second `dsh` beside a running host"},
		},
		OwnerDefaults: []string{"Second `dsh web` reuses the host", "Windows double-click", "`dsh headless` progress"},
		Scenarios: []ScenarioRow{
			{"DH-E-STORE-1", "Linux (WSL)", "guarded", "required"},
			{"DH-E-STORE-1", "Windows", "guarded", "required"},
			{"DH-E-STORE-1", "macOS", "guarded", "required"},
			{"DH-E-STORE-2", "Linux (WSL)", "guarded", "required"},
			{"DH-E-STORE-6", "Linux (WSL)", "guarded", "required"},
			{"DH-E-STORE-6", "Windows", "guarded", "required"},
			{"DH-E-STORE-6", "macOS", "guarded", "required"},
			{"DH-E-FS-3", "Linux (WSL)", "guarded", "required"},
			{"DH-E-FS-3", "Windows", "guarded", "required"},
			{"DH-E-FS-3", "macOS", "guarded", "required"},
		},
	},
	"DH-S-17": {
		Steps: []string{"17.1", "17.2", "17.3", "17.4", "17.5", "17.6", "17.7", "17.8", "17.9"},
		Scenarios: []ScenarioRow{
			{"DH-E-TOOLCHAIN-1", "Linux (E1)", "acceptance", "required"},
			{"DH-E-SESSION-1", "Linux (E1)", "acceptance", "required"},
			{"DH-E-SESSION-2", "Linux (E1)", "acceptance", "required"},
			{"DH-E-AGENT-1", "Linux (E1)", "acceptance", "required"},
			{"DH-E-AGENT-2", "Linux (E1)", "acceptance", "required"},
			{"DH-E-AGENT-3", "Linux (E1)", "acceptance", "required"},
			{"DH-E-AGENT-4", "Linux (E1)", "acceptance", "required"},
			{"DH-E-LLM-1", "claude-code", "acceptance", "required"},
			{"DH-E-LLM-1", "copilot-cli", "acceptance", "recorded"},
			{"DH-E-LLM-3", "claude-code", "acceptance", "required"},
			{"DH-E-LLM-3", "copilot-cli", "acceptance", "recorded"},
			{"DH-E-TOOLS-1", "Linux (E1)", "acceptance", "required"},
			{"DH-E-VIEW-1", "claude-code", "acceptance", "required"},
			{"DH-E-VIEW-1", "copilot-cli", "acceptance", "recorded"},
			{"DH-E-LOADER-1", "Linux (E1)", "acceptance", "required"},
			{"DH-E-SDK-1", "Linux (E1)", "acceptance", "required"},
			{"DH-E-SANDBOX-7", "Linux (E1)", "acceptance", "required"},
		},
	},
	"DH-S-18": {
		Steps: []string{"18.1", "18.2", "18.3", "18.4", "18.5", "18.6", "18.7", "18.8", "18.9", "18.10", "18.11"},
		Scenarios: []ScenarioRow{
			{"DH-E-TOOLCHAIN-2", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-TOOLCHAIN-2", "Windows", "acceptance", "required"},
			{"DH-E-HOST-4", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-HOST-4", "Windows", "acceptance", "required"},
			{"DH-E-HOST-4", "macOS", "acceptance", "required"},
			{"DH-E-EXEC-1", "Linux (E2)", "acceptance", "required"},
			{"DH-E-EXEC-10", "Linux (E2, over SSH)", "acceptance", "required"},
			{"DH-E-NATIVESYSTEM-1", "Linux (E2)", "acceptance", "required"},
			{"DH-E-NATIVESYSTEM-2", "Linux (E2)", "acceptance", "required"},
			{"DH-E-NATIVESYSTEM-3", "Linux (E2)", "acceptance", "required"},
			{"DH-E-NATIVESYSTEM-4", "Linux (E2)", "acceptance", "required"},
			{"DH-E-SANDBOX-1", "Linux (E2)", "acceptance", "required"},
			{"DH-E-FS-1", "Linux ext4", "acceptance", "required"},
			{"DH-E-FS-1", "Windows NTFS", "acceptance", "required"},
			{"DH-E-FS-1", "macOS", "acceptance", "required"},
			{"DH-E-FS-2", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-FS-2", "Windows", "acceptance", "required"},
			{"DH-E-FS-2", "macOS", "acceptance", "required"},
			{"DH-E-VIEW-5", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-RIPGREP-1", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-RIPGREP-1", "Windows", "acceptance", "required"},
			{"DH-E-RIPGREP-1", "macOS", "acceptance", "required"},
			{"DH-E-RIPGREP-2", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-RIPGREP-2", "Windows", "acceptance", "required"},
			{"DH-E-RIPGREP-2", "macOS", "acceptance", "required"},
			{"DH-E-CHOKIDAR-1", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-CHOKIDAR-1", "Windows", "acceptance", "required"},
			{"DH-E-CHOKIDAR-1", "macOS", "acceptance", "required"},
			{"DH-E-CHOKIDAR-2", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-CHOKIDAR-2", "Windows", "acceptance", "required"},
			{"DH-E-CHOKIDAR-2", "macOS", "acceptance", "required"},
			{"DH-E-CONTEXT-2", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-CONTEXT-2", "Windows", "acceptance", "required"},
			{"DH-E-STORAGE-6", "Linux (WSL)", "acceptance", "required"},
			{"DH-E-STORAGE-6", "Windows", "acceptance", "required"},
			{"DH-E-STORAGE-6", "macOS", "acceptance", "required"},
			{"DH-E-NODEFS-1", "Linux guest", "acceptance", "required"},
			{"DH-E-NODEFS-1", "Windows guest", "acceptance", "required"},
		},
	},
}

// m3Obligations are the rows the harness:DSH-M3 records owe (implementation-plan
// Stage 1.2): impl.md's steps of DH-S-19..DH-S-22, the manual checks impl.md names, the
// owner defaults M3-DEC-7 confirms, and the scenario rows of tech-spec sec. 4.2. A
// guarded row is the one guardedrun.go prints for the WSL lane; an S22 row's variant
// names its browser, or the OS of an OS-legged scenario.
var m3Obligations = map[string]Obligations{
	"DH-S-19": {
		Steps: []string{"19.1", "19.2", "19.3", "19.4", "19.5", "19.6", "19.7"},
		ManualChecks: []ManualCheck{
			{"19.3", "the event stream opened with a valid cookie, the connection dropped and resumed with the last event id: no event missing or repeated"},
			{"19.2", "a state-changing request without the form token: the refusal"},
		},
		OwnerDefaults: []string{"The six continuation failure codes"},
		Scenarios:     []ScenarioRow{{"DH-E-STORAGE-1", "Linux (WSL)", "guarded", "required"}},
		MinCoverage:   85,
		DefaultsCite:  "m3-unconfirmed-defaults",
	},
	"DH-S-20": {
		Steps: []string{"20.1", "20.2", "20.3", "20.4", "20.5", "20.6", "20.7", "20.8", "20.9", "20.10", "20.11", "20.12", "20.13", "20.14", "20.15"},
		ManualChecks: []ManualCheck{
			{"20.15", "the gallery in a Chromium-family browser, Firefox and Safari: each widget by keyboard alone, language and scheme switched, what was seen per browser"},
		},
		OwnerDefaults: []string{"On-screen name `dsh` with a neutral mark", "Phones best effort", "F-5 import-map hash sources"},
		MinCoverage:   85,
		DefaultsCite:  "m3-unconfirmed-defaults",
		// impl.md DH-S-20 "Entry": DH-S-19 built; DH-S-14 and DH-S-6 are closed by the
		// M3 entry, which ready and close check first (M3-DEC-1).
		BuiltAfter: []string{"DH-S-19"},
	},
	"DH-S-21": {
		Steps: []string{"21.1", "21.2", "21.3", "21.4", "21.5", "21.6", "21.7", "21.8", "21.9", "21.10", "21.11", "21.12", "21.13"},
		ManualChecks: []ManualCheck{
			{"21.7", "against the real model: a prompt sent, one tool call approved, one rejected, a directory granted for the session, a reload mid-stream: what the page showed"},
			{"21.1", "a script tag pasted as a prompt: it is inert"},
		},
		Scenarios: []ScenarioRow{
			{"DH-E-HUMAN-2", "Linux (WSL)", "guarded", "required"},
			{"DH-E-BOOT-2", "Linux (WSL)", "guarded", "required"},
		},
		MinCoverage: 85,
		// impl.md DH-S-21 "Entry": DH-S-19 and DH-S-20 built (DH-S-20 owes DH-S-19 in
		// turn); DH-S-16 and DH-S-10 are closed by the M3 entry (M3-DEC-1).
		BuiltAfter: []string{"DH-S-20"},
		// The items impl.md sec. 10.3 has open when DH-S-21 runs, each with its closing
		// step: built by S 21 and closed after it. H-7 is withdrawn; H-11 and H-12 open
		// only at S 25 (step 25.6, cycle C-2); H-22 opened at S 20 (step 20.11). This
		// follows sec. 10.3 and its "What is open at each milestone" paragraph where the
		// DH-S-21 "Exit evidence" line ("H-1 to H-6 and H-8 to H-12") disagrees with them.
		OpenList: []HeldItem{
			{"H-1", "30.7"}, {"H-2", "23.13"}, {"H-3", "23.13"}, {"H-4", "30.7"}, {"H-5", "23.13"}, {"H-6", "25.8"},
			{"H-8", "41.10"}, {"H-9", "34.8"}, {"H-10", "29.7"}, {"H-22", "43.2"},
		},
	},
	"DH-S-22": {
		Steps:     []string{"22.1", "22.2", "22.3", "22.4", "22.5", "22.6", "22.7", "22.8", "22.9", "22.10", "22.11", "22.12"},
		Scenarios: m3S22Rows(),
		StepOf:    m3S22Step,
	},
}

// m3S22Step is the impl.md step of DH-S-22 that runs a scenario row: every Firefox
// and Safari leg is 22.12 (M3-DEC-3, M3-DEC-4); the other rows follow m3S22Rows.
func m3S22Step(scenario, variant string) string {
	if v := strings.ToLower(variant); v == "firefox" || v == "safari" {
		return "22.12"
	}
	switch scenario {
	case "DH-E-WEBAPP-5":
		return "22.1"
	case "DH-E-HOST-1", "DH-E-HOST-2", "DH-E-API-2":
		return "22.2"
	case "DH-E-BOOT-1":
		return "22.3"
	case "DH-E-API-1", "DH-E-GOUISTACK-1", "DH-E-GOUISTACK-2":
		return "22.4"
	case "DH-E-UICORE-1":
		return "22.5"
	case "DH-E-UICORE-2", "DH-E-UICORE-3":
		return "22.6"
	case "DH-E-UIKIT-1", "DH-E-UIKIT-2":
		return "22.7"
	case "DH-E-UICONV-1", "DH-E-UICHAT-5":
		return "22.8"
	case "DH-E-HUMAN-1":
		return "22.9"
	case "DH-E-HUMAN-6", "DH-E-HUMAN-7":
		return "22.10"
	case "DH-E-BUNDLE-3":
		return "22.11"
	}
	return ""
}

// m3S22Rows are the DH-S-22 scenario rows, in step order (tech-spec sec. 4.2): one
// Chromium row each; DH-E-WEBAPP-5 (22.1, hosted runners) and DH-E-BOOT-1 (22.3) one
// row per OS instead; DH-E-UICONV-1 a row per engine (M3-DEC-4); the engine-sensitive
// scenarios of 22.4 and 22.6 (M3-DEC-3) and DH-E-UIKIT-5 their Firefox and Safari rows
// of 22.12.
func m3S22Rows() []ScenarioRow {
	var out []ScenarioRow
	add := func(id string, variants ...string) {
		for _, v := range variants {
			out = append(out, ScenarioRow{id, v, "acceptance", "required"})
		}
	}
	add("DH-E-WEBAPP-5", "Linux", "Windows")
	add("DH-E-HOST-1", "chromium")
	add("DH-E-HOST-2", "chromium")
	add("DH-E-API-2", "chromium")
	add("DH-E-BOOT-1", "Windows 11", "Linux")
	for _, id := range []string{"DH-E-API-1", "DH-E-GOUISTACK-1", "DH-E-GOUISTACK-2", "DH-E-UICORE-1", "DH-E-UICORE-2", "DH-E-UICORE-3",
		"DH-E-UIKIT-1", "DH-E-UIKIT-2", "DH-E-UICONV-1", "DH-E-UICHAT-5", "DH-E-HUMAN-1", "DH-E-HUMAN-6", "DH-E-HUMAN-7", "DH-E-BUNDLE-3"} {
		add(id, "chromium")
	}
	add("DH-E-UIKIT-5", "firefox", "safari")
	add("DH-E-UICONV-1", "firefox", "safari")
	for _, id := range m3EngineSensitive {
		add(id, "firefox", "safari")
	}
	return out
}

// m3EngineSensitive are the scenarios of 22.4 and 22.6 that step 22.12 repeats in
// Firefox and Safari: all five (M3-DEC-3).
var m3EngineSensitive = []string{"DH-E-API-1", "DH-E-GOUISTACK-1", "DH-E-GOUISTACK-2", "DH-E-UICORE-2", "DH-E-UICORE-3"}
