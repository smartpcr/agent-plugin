package closure

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// The refusals of Close. Each names the condition, so a reviewer reads why a closing
// PR's gate failed without opening the record.
const (
	NotYetClosed      = "not-yet-closed"       // the record still reads open
	ClosedButNotReady = "closed-but-not-ready" // the record reads closed while a ready condition fails
	StatusUnreadable  = "status-invalid"       // no status line, two, or a value other than open/closed
)

var (
	shaPattern      = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	scenarioPattern = regexp.MustCompile(`^DH-E-[A-Z][A-Z0-9]*-[1-9][0-9]*$`)
	decisionPattern = regexp.MustCompile(`^\(\s*[^()\s][^()]*\)$`)
)

// Ready returns every blocker of stage's record, the conditions "harness-gate ready"
// checks (implementation-plan Stage 1.1 step 1). It never reads the status line: a
// record is made ready while it reads open, and only then is its line changed.
//
// Always: every scenario the index lists under stage has a row, every row names a
// scenario ID and a known leg, and every counted row has passed. "skipped",
// "blocked", "not run", "failed" and an empty result are not passed (impl.md sec.
// 7.3; M2-C-2, M2-DEC-3), nor is "manual", nor a row whose evidence column reads
// manual (M3-C-7). A row whose evidence column reads replay never counts for a
// scenario the index lists with evidence real-model; with no other row that ran, it
// is the blocker "replay evidence cannot close a real-model row" (M3-C-6).
// "out of scope (<decision>)" is not a blocker when the
// decision is one of ScopeDecisions and applies to the row's variant; "out of scope"
// without a decision, or with an unknown or inapplicable one, is. A recorded leg
// (M2-DEC-4) counts when it ran, passed or failed.
//
// Every row's venue is guarded, acceptance or later, and a row that ran (passed or
// failed) records its environment, commit and artifacts (M2-DEC-5). With built, a row
// of an index-listed ID whose venue is not guarded is a blocker, not skipped.
//
// Without built (an acceptance close) every row counts, the stage must have an index
// entry and at least one row that ran (out of scope rows alone do not count). With
// built (a build-stage close) only guarded rows count, and in addition every step has a
// commit SHA, every manual check its seen, operator, commit and label, and every owner
// default its confirmation (M2-C-4). In both modes every index-listed scenario needs a
// counted row that ran: passed, or a recorded leg that failed.
func Ready(x *acceptance.Index, stage string, rec *Record, built bool) []string {
	var blockers []string
	add := func(format string, args ...any) { blockers = append(blockers, fmt.Sprintf(format, args...)) }

	entry, indexed := x.Stage(stage)
	if !indexed {
		entry.ID = stage
		if !built {
			add("%s has no entry in %s: an acceptance close needs its scenario list (a build stage closes with --built)", stage, acceptance.IndexPath)
		}
	}
	blockers = append(blockers, scenarioBlockers(entry, rec, built)...)
	if built {
		blockers = append(blockers, builtBlockers(rec)...)
	}
	return blockers
}

func scenarioBlockers(entry acceptance.Stage, rec *Record, built bool) []string {
	var blockers []string
	add := func(format string, args ...any) { blockers = append(blockers, fmt.Sprintf(format, args...)) }
	t := rec.Scenarios
	if !t.Present {
		if len(entry.Scenarios) > 0 || !built {
			add("no %q section: the record lists no scenario", ScenariosHeading)
		}
	} else {
		for _, col := range []string{"scenario", "result"} {
			if !t.Has(col) {
				add("%s has no %q column", ScenariosHeading, col)
			}
		}
		if built && !t.Has("venue") {
			add("%s has no %q column: --built counts the guarded rows", ScenariosHeading, "venue")
		}
	}
	listed := map[string]bool{}
	evidence := map[string]acceptance.Evidence{}
	for _, e := range entry.Scenarios {
		listed[e.ID] = true
		evidence[e.ID] = e.Evidence
	}
	seen := map[string]bool{}
	// replayed holds the rows of a real-model scenario whose evidence reads replay:
	// recorded, never counted (M3-C-6, M3-DEC-5). Each is judged against the rows that
	// ran for the same variant, venue and leg (ranRow), so a real-model run of another
	// variant never closes it.
	var replayed []ScenarioRow
	ranRow := map[ScenarioRow]bool{}
	// ran marks a scenario with a counted row that ran and is not a blocker: passed, or a
	// recorded leg that failed. An "out of scope (<decision>)" row is not a blocker, but
	// it did not run, so it never covers a scenario or the table on its own.
	ran := map[string]bool{}
	// excluded marks a scenario with a row its stage's vocabulary removes from the exit
	// set: a macOS or Safari row of an M4 or M5 stage recorded ResultMacOSReturnStage
	// (D-2, D-M5-2), or an M5 row recorded dropped (D-M5-5) or open (credential policy)
	// (D-M5-3). It did not run, but it does not hold the stage open (M4-I-10).
	excluded := map[string]bool{}
	excludedRows := 0
	m4 := stageRules(entry.ID)
	// flagged marks a scenario with a row-level blocker; its coverage is already refused
	// and is not reported twice.
	flagged := map[string]bool{}
	rowBlocked := false
	flag := func(id string) { flagged[id] = true; rowBlocked = true }
	for _, r := range t.Rows {
		id := r.Get("scenario")
		name := rowName(r)
		if !scenarioPattern.MatchString(id) {
			add("line %d: scenario %q is not a scenario ID (DH-E-<AREA>-<n>)", r.Line, id)
			rowBlocked = true
			continue
		}
		seen[id] = true
		leg := strings.ToLower(r.Get("leg"))
		if leg != "" && leg != "required" && leg != "recorded" {
			add("%s: leg %q is neither required nor recorded", name, r.Get("leg"))
			flag(id)
			continue
		}
		venue := strings.ToLower(r.Get("venue"))
		if t.Has("venue") && !slices.Contains(Venues, venue) {
			add("%s: venue %q is not one of %s; its result cannot be counted", name, r.Get("venue"), strings.Join(Venues, ", "))
			flag(id)
			continue
		}
		if built && venue != "guarded" {
			// A row a build stage does not judge still obeys the invariants every row
			// obeys: no skip, and an M4 macOS or Safari row only labelled (INV-15).
			if why := rowInvariants(r, name, m4); why != "" {
				add("%s", why)
				flag(id)
				continue
			}
			if listed[id] {
				// The index lists the stage's guarded scenarios; another venue would leave
				// the row's result unjudged while it still covers the index entry.
				add("%s: listed under %s in %s, which a build stage runs guarded, but its venue reads %q", name, entry.ID, acceptance.IndexPath, r.Get("venue"))
				flag(id)
			}
			continue
		}
		key := ScenarioRow{id, r.Get("variant"), venue, leg}
		switch v, why := judgeRow(evidence[id], r, name, m4); v {
		case verdictExcluded:
			excluded[id] = true
			excludedRows++
		case verdictReplayed:
			if !slices.Contains(replayed, key) {
				replayed = append(replayed, key)
			}
		case verdictBlocked:
			blockers = append(blockers, why...)
			flag(id)
		case verdictRan:
			ran[id] = true
			ranRow[key] = true
		}
	}
	for _, k := range replayed {
		if !ranRow[k] {
			add("%s: replay evidence cannot close a real-model row (M3-C-6); %s has no real-model row that ran", k.Scenario, rowKeyName(k))
			flagged[k.Scenario] = true
			rowBlocked = true
		}
	}
	for _, e := range entry.Scenarios {
		switch {
		case !seen[e.ID]:
			add("%s: listed under %s in %s but has no row in the record; a missing row counts as not run (M2-C-2)", e.ID, entry.ID, acceptance.IndexPath)
		case !ran[e.ID] && !flagged[e.ID] && !excluded[e.ID]:
			add("%s: listed under %s in %s but no in-scope row ran; out of scope covers a variant, not the scenario (M2-C-2)", e.ID, entry.ID, acceptance.IndexPath)
		}
	}
	// An M5 exit set whose every row its vocabulary excludes still closes: the stage
	// closes when every scenario remaining in its exit set passed (tech-spec sec. 0.1,
	// 0.2), and none remains. Earlier milestones keep "at least one passed scenario".
	// One excluded row among out-of-scope rows does not exempt the table.
	allExcluded := m4.m5 && excludedRows > 0 && excludedRows == len(t.Rows)
	if !built && t.Present && len(ran) == 0 && !rowBlocked && !allExcluded {
		add("%s has no scenario row that ran: an acceptance close needs at least one passed scenario", ScenariosHeading)
	}
	return blockers
}

// Venues are the values of a scenario row's Venue column: run inside a build stage on
// scratch homes, at an acceptance stage, or authored here and run by a later stage.
var Venues = []string{"guarded", "acceptance", "later"}

// executed reports whether a result says the scenario ran: passed or failed. Those
// rows need their evidence; "out of scope (<decision>)" and the open results do not.
func executed(result string) bool {
	lower := strings.ToLower(strings.TrimSpace(result))
	return passedResult(result) || strings.HasPrefix(lower, "failed")
}

// passedResult reports whether a result reads passed ("pass" is the harness:DSH-M4
// spelling of it).
func passedResult(result string) bool {
	lower := strings.ToLower(strings.TrimSpace(result))
	return lower == "passed" || lower == "pass" || strings.HasPrefix(lower, "passed (")
}

// M4Stage reports whether stage is one of harness:DSH-M4's, DH-S-23..DH-S-48, whose
// macOS and Safari rows decision D-2 holds to ResultMacOSReturnStage (INV-15).
func M4Stage(stage string) bool {
	n, ok := acceptance.StageNumber(stage)
	return ok && n >= 23 && n <= 48
}

// M5Stage reports whether stage is one of harness:DSH-M5's, DH-S-49..DH-S-59, whose rows
// obey the M5 outcome vocabulary (tech-spec sec. 0.1, C238).
func M5Stage(stage string) bool {
	n, ok := acceptance.StageNumber(stage)
	return ok && n >= 49 && n <= 59
}

// CredentialPolicyScenarios are the only scenarios an M5 row may record
// ResultCredentialPolicy for (D-M5-3): the cloud routes of 58.1 and the vendor-key
// scenarios of 50.9 and 58.19.
var CredentialPolicyScenarios = []string{"DH-E-LLM-7", "DH-E-LLM-8", "DH-E-LLM-9", "DH-E-STORE-4", "DH-E-CONNECT-8"}

// m5Excluded reports whether an M5 result removes its row from the exit set: dropped
// (D-M5-5) or open (credential policy) (D-M5-3). The row has passed m5RowInvariant.
func m5Excluded(result string) bool {
	lower := strings.ToLower(strings.TrimSpace(result))
	return lower == ResultCredentialPolicy || droppedResult.MatchString(lower)
}

// preflightRef is a reference to a preflight record: a record file name or relative
// path (preflight.json, dir/name.json, with an optional #anchor) or a preflight run id
// (preflight-<id>).
var preflightRef = regexp.MustCompile(`^(?:[\w.-]+/)*[\w.-]+\.(?:json|md|log|txt|yaml)(?:#[\w.-]+)?$|^preflight-[\w.-]+$`)

// refTokens splits a cell into the tokens a reference may be: words, code spans and
// Markdown link targets.
var refTokens = regexp.MustCompile("[\\s,;()\\[\\]<>`]+")

// preflightLinked reports whether a dropped row links its preflight record (D-M5-5): a
// Preflight cell holding a reference (preflightRef), or an Artifacts cell holding a
// reference that names a preflight record. Prose ("no preflight record exists") and
// placeholders ("--", "none") are no link.
func preflightLinked(r Row) bool {
	for _, c := range []struct {
		col  string
		must string
	}{{"preflight", ""}, {"artifacts", "preflight"}} {
		for _, tok := range refTokens.Split(r.Get(c.col), -1) {
			if preflightRef.MatchString(tok) && strings.Contains(strings.ToLower(tok), c.must) {
				return true
			}
		}
	}
	return false
}

// m5RowInvariant is the M5 outcome vocabulary on one row (tech-spec sec. 0.1, C238):
// open (credential policy) only for CredentialPolicyScenarios (D-M5-3), dropped only
// with a service and a linked preflight record (D-M5-5). It returns the violation, or "".
func m5RowInvariant(r Row) string {
	result := strings.TrimSpace(r.Get("result"))
	lower := strings.ToLower(result)
	switch {
	case strings.HasPrefix(lower, "open ("):
		if lower != ResultCredentialPolicy {
			return fmt.Sprintf("result %q: the only open result of an M5 row is %q (D-M5-3)", result, ResultCredentialPolicy)
		}
		if !slices.Contains(CredentialPolicyScenarios, r.Get("scenario")) {
			return fmt.Sprintf("result %q: only %s may stay open under the credential policy; %s is not on the D-M5-3 list", result, strings.Join(CredentialPolicyScenarios, ", "), r.Get("scenario"))
		}
	case strings.HasPrefix(lower, "dropped"):
		m := droppedResult.FindStringSubmatch(lower)
		if m == nil || m[1] == "" {
			return fmt.Sprintf("result %q: a dropped row reads %q (D-M5-5)", result, DroppedEnvironment("<service>"))
		}
		if !preflightLinked(r) {
			return fmt.Sprintf("result %q: a dropped row needs its preflight record linked (a Preflight cell with its path or preflight-<id>, or an Artifacts cell with the path of a preflight record); without the preflight link it is not dropped (D-M5-5)", result)
		}
	}
	return ""
}

// BuiltNotDone lists the deliverables rec leaves built, not done, per platform
// (tech-spec sec. 0.2 "Done", M5-EV-9): a deliverable is done on a platform only when
// every scenario proving it passed there, so each row of an M4 or M5 stage that its
// vocabulary excludes (dropped, open (credential policy), not run
// (macos-return-stage)) or that failed names every deliverable its scenario proves
// (proves, scenario to deliverables; ReadProves), however many of their other proving
// scenarios passed: "<deliverable> built, not done on <platform> (<scenario>:
// <result>)". Such a row whose scenario proves no deliverable proves is unmapped: its
// deliverables cannot be marked, which the caller reports as a blocker.
func BuiltNotDone(stage string, rec *Record, proves map[string][]string) (notDone, unmapped []string) {
	if !M4Stage(stage) && !M5Stage(stage) {
		return nil, nil
	}
	rules := stageRules(stage)
	for _, r := range rec.Scenarios.Rows {
		v, _ := judgeRow(acceptance.EvidenceUnstated, r, "", rules)
		if v != verdictExcluded && !strings.HasPrefix(strings.ToLower(r.Get("result")), "fail") {
			continue
		}
		platform := r.Get("variant")
		for _, c := range []string{"os", "platform"} {
			if platform == "" {
				platform = r.Get(c)
			}
		}
		if platform == "" {
			platform = "every platform"
		}
		ds := proves[r.Get("scenario")]
		if len(ds) == 0 {
			unmapped = append(unmapped, fmt.Sprintf("%s:%d: %s reads %q, but no design document names a deliverable it proves (a Proves line or a deliverable's Done when line), so the deliverables it leaves built, not done cannot be named (tech-spec sec. 0.2)", rec.Path, r.Line, r.Get("scenario"), r.Get("result")))
		}
		for _, d := range ds {
			notDone = append(notDone, fmt.Sprintf("%s built, not done on %s (%s: %s)", d, platform, r.Get("scenario"), r.Get("result")))
		}
	}
	return notDone, unmapped
}

// evidenceBlockers are the evidence a row that ran must carry: the environment, the
// commit it ran at and its artifacts (M2-DEC-5: "an evidence record row with commit,
// environment and artifacts"). A recorded leg's failure is kept, so it needs
// them too.
func evidenceBlockers(name string, r Row) []string {
	var out []string
	if r.Get("environment") == "" {
		out = append(out, fmt.Sprintf("%s: ran but records no environment", name))
	}
	switch c := r.Get("commit"); {
	case c == "":
		out = append(out, fmt.Sprintf("%s: ran but records no commit", name))
	case !shaPattern.MatchString(c):
		out = append(out, fmt.Sprintf("%s: commit %q is not a commit SHA (7 to 40 lower-case hex digits)", name, c))
	}
	if r.Get("artifacts") == "" {
		out = append(out, fmt.Sprintf("%s: ran but records no artifacts", name))
	}
	return out
}

// rowKeyName names an owed row in messages: "[variant] (venue v, leg l)".
func rowKeyName(k ScenarioRow) string {
	return fmt.Sprintf("[%s] (venue %s, leg %s)", k.Variant, k.Venue, k.Leg)
}

// rowName is "DH-E-X-n [variant]" for messages; the variant tells two rows of one
// scenario apart.
func rowName(r Row) string {
	name := r.Get("scenario")
	if v := r.Get("variant"); v != "" {
		name += " [" + v + "]"
	}
	if strings.EqualFold(r.Get("leg"), "recorded") {
		name += " (recorded leg)"
	}
	return name
}

// ScopeDecision is a named decision that puts some variants of some scenarios out of
// scope (M2-C-2). Applies says whether it covers a row's scenario and variant; a
// decision never covers a variant it was not made for.
type ScopeDecision struct {
	ID      string
	Applies func(scenario, variant string) bool
}

// ScopeDecisions are the decisions "out of scope (<decision>)" may name. Any other
// text in the parentheses is a blocker: an invented reason waives nothing.
var ScopeDecisions = []ScopeDecision{
	{
		// Owner decision (M1 OWNER-1, M2-EN-2, Q m2-macos-rows): the gate is Windows
		// plus Linux under WSL; macOS rows only.
		ID: "platforms-windows-wsl",
		Applies: func(_, variant string) bool {
			return strings.Contains(strings.ToLower(variant), "macos")
		},
	},
	{
		// e2e-scenarios.md, Windows lane: DH-E-STORE-2 is Linux only (impl.md 16.8).
		ID: "impl.md 16.8 Linux only; TC-19s2",
		Applies: func(scenario, variant string) bool {
			return scenario == "DH-E-STORE-2" && strings.Contains(strings.ToLower(variant), "windows")
		},
	},
}

// scopeDecision checks the decision named by an "out of scope (<decision>)" result
// against ScopeDecisions and the row's scenario and variant.
func scopeDecision(result string, r Row) (string, bool) {
	named := strings.TrimSpace(result[len("out of scope"):])
	if !decisionPattern.MatchString(named) {
		return fmt.Sprintf("result %q names no decision; only a variant out of scope by a named decision is not a blocker (M2-C-2)", result), false
	}
	id := strings.TrimSpace(named[1 : len(named)-1])
	id = strings.TrimSpace(strings.Trim(id, "`"))
	known := make([]string, 0, len(ScopeDecisions))
	for _, d := range ScopeDecisions {
		known = append(known, d.ID)
		if !strings.EqualFold(d.ID, id) {
			continue
		}
		variant := r.Get("variant")
		if d.Applies(r.Get("scenario"), variant) {
			return "", true
		}
		return fmt.Sprintf("result %q: decision %q does not put variant %q of %s out of scope (M2-C-2)", result, d.ID, variant, r.Get("scenario")), false
	}
	return fmt.Sprintf("result %q names unknown decision %q; known: %s (M2-C-2)", result, id, strings.Join(known, ", ")), false
}

// rowVerdict is the verdict on one scenario row whose ID, leg and venue are valid.
type rowVerdict int

const (
	// verdictBlocked is a blocker: not passed, the wrong evidence kind, a manual run or
	// missing evidence.
	verdictBlocked rowVerdict = iota
	// verdictRan ran and counts: passed, or a recorded leg that failed, with its evidence.
	verdictRan
	// verdictReplayed is a replay row of a real-model entry: recorded, never counted; it is
	// a blocker only when no row of the same key ran (M3-C-6).
	verdictReplayed
	// verdictOutOfScope is "out of scope (<decision>)" with an applicable decision: not a
	// blocker, but it did not run, so it never covers a scenario (M2-C-2).
	verdictOutOfScope
	// verdictExcluded is a row its stage's vocabulary removes from the exit set: a
	// macOS or Safari row of an M4 or M5 stage recorded ResultMacOSReturnStage (D-2,
	// D-M5-2), or an M5 row recorded dropped with its preflight record (D-M5-5) or
	// open (credential policy) for a D-M5-3 scenario. Not a blocker, did not run, and
	// does not hold its scenario open (M4-I-10); the deliverables it proves are built,
	// not done on its platform (BuiltNotDone).
	verdictExcluded
)

// rowRules are the per-stage rules on a row's result: macOS holds macOS and Safari rows
// to ResultMacOSReturnStage (M4 and M5 stages, INV-15, D-2, D-M5-2); m5 adds the
// harness:DSH-M5 outcome vocabulary (tech-spec sec. 0.1).
type rowRules struct{ macOS, m5 bool }

func stageRules(stage string) rowRules {
	m5 := M5Stage(stage)
	return rowRules{macOS: m5 || M4Stage(stage), m5: m5}
}

// mac reports whether r is a macOS or Safari row under these rules: its variant names
// macOS or Safari, or, in an M5 record, its OS or Platform column does.
func (k rowRules) mac(r Row) bool {
	if macOSRow(r) {
		return true
	}
	if !k.m5 {
		return false
	}
	p := strings.ToLower(r.Get("os") + " " + r.Get("platform"))
	return strings.Contains(p, "macos") || strings.Contains(p, "safari")
}

// judgeRow is the one per-row rule Ready (scenarioBlockers) and OpenSteps (rowCounts)
// share, so the two cannot diverge: the verdict on row r of an entry of evidence kind
// want, and with verdictBlocked the blockers, each prefixed with name. m4 holds the
// rules of the row's stage: an M4 or M5 stage's macOS and Safari rows read only
// ResultMacOSReturnStage (INV-15, D-2), and an M5 stage's rows obey its vocabulary.
func judgeRow(want acceptance.Evidence, r Row, name string, m4 rowRules) (rowVerdict, []string) {
	result := r.Get("result")
	ev := strings.ToLower(r.Get("evidence"))
	if why := rowInvariants(r, name, m4); why != "" {
		return verdictBlocked, []string{why}
	}
	switch {
	case m4.macOS && m4.mac(r):
		return verdictExcluded, nil
	case m4.m5 && m5Excluded(result):
		return verdictExcluded, nil
	case want == acceptance.EvidenceRealModel && ev == string(acceptance.EvidenceReplay):
		return verdictReplayed, nil
	case ev == "manual" && passedResult(result):
		return verdictBlocked, []string{fmt.Sprintf("%s: evidence manual reads %q; a manual run is recorded, never passed, and leaves its step open (M3-C-7)", name, result)}
	// A run proves the scenario only with the evidence kind the index gives it; an
	// entry whose kind is unstated (or replay) takes any row (M3-C-6).
	case executed(result) && (want == acceptance.EvidenceRealModel || want == acceptance.EvidenceNoModel) && ev != string(want):
		if ev == "" {
			return verdictBlocked, []string{fmt.Sprintf("%s: no evidence kind recorded; %s gives it %s evidence, which a row that ran must record (M3-C-6)", name, acceptance.IndexPath, want)}
		}
		return verdictBlocked, []string{fmt.Sprintf("%s: evidence %q, but %s gives it %s evidence; the run does not prove the scenario (M3-C-6)", name, r.Get("evidence"), acceptance.IndexPath, want)}
	}
	var out []string
	// An M5 stage closes only when every row left in its exit set passed (tech-spec
	// sec. 0.1), so its recorded legs lose the M2-DEC-4 failure exception.
	why, ok := judge(result, r, strings.EqualFold(r.Get("leg"), "recorded") && !m4.m5)
	if !ok {
		out = append(out, fmt.Sprintf("%s: %s", name, why))
	}
	if !executed(result) {
		if ok {
			return verdictOutOfScope, nil
		}
		return verdictBlocked, out
	}
	if out = append(out, evidenceBlockers(name, r)...); len(out) > 0 {
		return verdictBlocked, out
	}
	return verdictRan, nil
}

// rowInvariants are the checks every scenario row obeys whatever its venue, leg or
// evidence kind, so no filter or neutralisation may run before them: an M4 or M5 macOS
// or Safari row reads only ResultMacOSReturnStage (INV-15, D-2, D-M5-2), that label
// belongs on no other row, skip is never a result (TEC-5 rule 3, M4-DOD-3), and an M5
// row obeys its outcome vocabulary (m5RowInvariant). It returns the violation prefixed
// with name, or "".
func rowInvariants(r Row, name string, m4 rowRules) string {
	result := r.Get("result")
	label := strings.EqualFold(strings.TrimSpace(result), ResultMacOSReturnStage)
	mac := m4.macOS && m4.mac(r)
	switch {
	case mac && !label && m4.m5:
		return fmt.Sprintf("%s: a macOS or Safari row of an M5 stage reads %q; it is recorded %q, never passed or skip (macOS, D-M5-2)", name, result, ResultMacOSReturnStage)
	case mac && !label:
		return fmt.Sprintf("%s: a macOS or Safari row of an M4 stage reads %q; it is recorded %q, never pass or skip (INV-15, D-2)", name, result, ResultMacOSReturnStage)
	case label && !mac && m4.m5:
		return fmt.Sprintf("%s: result %q excludes only a macOS or Safari row of an M4 or M5 stage (DH-S-23..DH-S-59; D-2, D-M5-2), named by its variant or, in an M5 record, its OS or Platform column; here it counts as not run (M2-C-2)", name, result)
	case label && !mac:
		return fmt.Sprintf("%s: result %q excludes only a macOS or Safari row of an M4 stage (DH-S-23..DH-S-48; D-2); here it counts as not run (M2-C-2)", name, result)
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(result)), "skip"):
		why, _ := judge(result, r, false)
		return fmt.Sprintf("%s: %s", name, why)
	case m4.m5:
		if why := m5RowInvariant(r); why != "" {
			return fmt.Sprintf("%s: %s", name, why)
		}
	}
	return ""
}

// rowCounts is judgeRow's verdict for OpenSteps on a row of stage (the stage's index
// entry ID, so an M4 stage's macOS and Safari rows are judged as Ready judges them,
// INV-15): counts when the row ran and counts (verdictRan), or when its stage's
// vocabulary excludes it (verdictExcluded: an M4 or M5 macOS or Safari row recorded
// ResultMacOSReturnStage, D-2, or an M5 dropped or credential-policy row), which Ready
// does not hold open (M4-I-10); neutral when it is neither counted nor a
// blocker on its own (a replay row of a real-model entry, M3-C-6, or an applicable
// "out of scope (<decision>)", which did not run and so never closes its step, M2-C-2).
func rowCounts(stage string, want acceptance.Evidence, r Row) (counts, neutral bool) {
	v, _ := judgeRow(want, r, "", stageRules(stage))
	return v == verdictRan || v == verdictExcluded, v == verdictReplayed || v == verdictOutOfScope
}

// judge decides one result cell of row r: ok, or why it is not passed.
func judge(result string, r Row, recorded bool) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(result))
	switch {
	case lower == "":
		return "no result recorded; an empty result counts as not run (M2-C-2)", false
	case passedResult(lower):
		return "", true
	case strings.HasPrefix(lower, "out of scope"):
		return scopeDecision(strings.TrimSpace(result), r)
	case strings.HasPrefix(lower, "skip"):
		return fmt.Sprintf("result %q: skipped is not passed (M2-DEC-3); a row whose service is missing records %q (TEC-5 rule 3, M4-DOD-3)", result, PreflightFailure("<service>")), false
	case strings.HasPrefix(lower, "fail ("):
		m := preflightResult.FindStringSubmatch(lower)
		if m == nil || m[1] == "" {
			return fmt.Sprintf("result %q: a failed preflight reads %q (TEC-5 rule 3)", result, PreflightFailure("<service>")), false
		}
		return fmt.Sprintf("result %q: the preflight found %s missing, so the row did not run and stays open (TEC-5 rule 3, M4-DOD-3)", result, m[1]), false
	case strings.HasPrefix(lower, "not run"):
		if strings.TrimSpace(lower[len("not run"):]) == "" {
			return "result \"not run\" with no reason: not run counts as open, and its reason must be recorded (M2-C-2)", false
		}
		return fmt.Sprintf("result %q: not run counts as open (M2-C-2)", result), false
	case strings.HasPrefix(lower, "failed"):
		if recorded {
			return "", true // M2-DEC-4: a recorded leg must run; its failure is kept, not a blocker
		}
		return fmt.Sprintf("result %q: failed", result), false
	case strings.HasPrefix(lower, "blocked"):
		return fmt.Sprintf("result %q: blocked is not passed (impl.md sec. 7.3)", result), false
	case lower == "open":
		return "result \"open\": open never counts as passed (M2-C-2)", false
	case isManual(lower):
		return fmt.Sprintf("result %q: a manual run is recorded, never passed; it leaves its step open (M3-C-7)", result), false
	}
	return fmt.Sprintf("unknown result %q; want passed, failed, fail (preflight: <service>), not run (<reason>), blocked, manual or out of scope (<decision>)", result), false
}

// isManual reports whether a cell names a manual run: "manual", "manual (<what>)" or
// "manual: <what>", in any case.
func isManual(cell string) bool {
	lower := strings.ToLower(strings.TrimSpace(cell))
	return lower == "manual" || strings.HasPrefix(lower, "manual (") || strings.HasPrefix(lower, "manual:")
}

// builtBlockers are the --built conditions: steps, manual checks, owner defaults.
func builtBlockers(rec *Record) []string {
	var blockers []string
	add := func(format string, args ...any) { blockers = append(blockers, fmt.Sprintf(format, args...)) }
	need := func(t Table, heading string, cols ...string) bool {
		ok := true
		for _, c := range cols {
			if !t.Has(c) {
				add("%s has no %q column", heading, c)
				ok = false
			}
		}
		return ok
	}

	switch t := rec.Steps; {
	case !t.Present:
		add("no %q section: --built needs every step with its commit", StepsHeading)
	case !need(t, StepsHeading, "step", "commit"):
	case len(t.Rows) == 0:
		add("%s has no step row: --built needs every step with its commit", StepsHeading)
	default:
		for _, r := range t.Rows {
			name := "step " + r.Get("step")
			if d := r.Get("deliverable"); d != "" {
				name += " (" + d + ")"
			}
			if c := r.Get("commit"); c == "" {
				add("%s: no commit SHA recorded", name)
			} else if isManual(c) {
				add("%s: its only proof is a manual check (%q); a manual check never closes a step, which owes its merge commit (M3-C-7)", name, c)
			} else if !shaPattern.MatchString(c) {
				add("%s: commit %q is not a commit SHA (7 to 40 lower-case hex digits)", name, c)
			}
		}
	}

	switch t := rec.ManualChecks; {
	case !t.Present:
		add("no %q section: --built needs every manual check recorded", ManualChecksHeading)
	case !need(t, ManualChecksHeading, "step", "check", "seen", "operator", "commit", "label"):
	default:
		for _, r := range t.Rows {
			name := fmt.Sprintf("manual check of step %s (%q)", r.Get("step"), r.Get("check"))
			for _, col := range []string{"seen", "operator"} {
				if r.Get(col) == "" {
					add("%s: no %s recorded", name, col)
				}
			}
			if c := r.Get("commit"); !shaPattern.MatchString(c) {
				if c == "" {
					add("%s: no commit recorded", name)
				} else {
					add("%s: commit %q is not a commit SHA", name, c)
				}
			}
			if l := r.Get("label"); l != "manual" {
				add("%s: label %q, want manual (impl.md sec. 7.3)", name, l)
			}
		}
	}

	switch t := rec.OwnerDefaults; {
	case !t.Present:
		add("no %q section: --built needs the stage's owner defaults confirmed (M2-C-4)", OwnerDefaultsHeading)
	case !need(t, OwnerDefaultsHeading, "default", "confirmed", "by"):
	default:
		for _, r := range t.Rows {
			name := fmt.Sprintf("owner default %q", r.Get("default"))
			if src := r.Get("raised in"); src != "" {
				name += " (" + src + ")"
			}
			switch {
			case r.Get("confirmed") == "":
				add("%s: not confirmed; impl.md sec. 9.1 requires it before the stage closes (M2-C-4)", name)
			case r.Get("by") == "":
				add("%s: the confirmation names nobody (M2-C-4)", name)
			}
		}
	}
	return blockers
}

// Close is "harness-gate close": every Ready condition and the status line reading
// closed (implementation-plan Stage 1.1 step 3). It returns "" when the stage may
// close, or the refusal (NotYetClosed, ClosedButNotReady, StatusUnreadable) and its
// blockers. An open record is refused NotYetClosed whether or not it is ready; its
// ready blockers are returned with it.
func Close(x *acceptance.Index, stage string, rec *Record, built bool) (string, []string) {
	return closeOn(rec, Ready(x, stage, rec, built))
}

// closeOn adds the status line to the ready blockers of rec.
func closeOn(rec *Record, blockers []string) (string, []string) {
	switch rec.Status {
	case StatusMissing:
		return StatusUnreadable, append([]string{fmt.Sprintf("no %q line; want %q or %q", statusPrefix, statusPrefix+" open", statusPrefix+" closed")}, blockers...)
	case StatusInvalid:
		return StatusUnreadable, append([]string{fmt.Sprintf("the status line reads %q; want open or closed", rec.StatusValue)}, blockers...)
	case StatusOpen:
		return NotYetClosed, append([]string{"the status line reads open; the closing PR changes it to closed only after ready exits 0"}, blockers...)
	}
	if len(blockers) > 0 {
		return ClosedButNotReady, blockers
	}
	return "", nil
}
