package closure

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// M5Story is the story of DH-S-49..DH-S-59 (C238).
const M5Story = "harness:DSH-M5"

// dm51Prior is the stage rule D-M5-1 waits for: DH-S-48, the M4 milestone, is open at
// M5 entry, and no M5 record counts until its ClosureRecord is closed.
const dm51Prior = acceptance.S48Stage

// M5StageEntries are the entry lines of DH-S-49..DH-S-59 (impl.md, each stage's
// "Entry." paragraph; harness:DSH-M5 implementation-plan Stage 1.1). DH-S-48 in a
// Closed list is held by D-M5-1 (CheckDM51), not by the entry line: a build start is
// admitted while it is open.
var M5StageEntries = map[string]StageEntry{
	"DH-S-49": {Stage: "DH-S-49", Kind: BuildStage, Closed: stages(48)},
	"DH-S-50": {Stage: "DH-S-50", Kind: BuildStage, Closed: stages(48)},
	"DH-S-51": {Stage: "DH-S-51", Kind: BuildStage, Built: stages(35, 43)},
	"DH-S-52": {Stage: "DH-S-52", Kind: BuildStage, Built: stages(25, 29, 31, 33, 34, 37, 43)},
	"DH-S-53": {Stage: "DH-S-53", Kind: BuildStage, Built: stages(33, 41)},
	"DH-S-54": {Stage: "DH-S-54", Kind: BuildStage, Built: stages(13, 26, 41, 42, 52)},
	"DH-S-55": {Stage: "DH-S-55", Kind: BuildStage, Built: stages(27, 29, 30, 42, 43, 52)},
	"DH-S-56": {Stage: "DH-S-56", Kind: BuildStage, Built: stages(38, 44, 49, 50, 52)},
	"DH-S-57": {Stage: "DH-S-57", Kind: BuildStage, Built: stages(21, 23, 41, 42, 43)},
	"DH-S-58": {Stage: "DH-S-58", Kind: AcceptanceStage, Built: stages(49, 50, 51, 52, 53, 54, 55, 56, 57),
		Guarded: []string{"50.9", "52.14", "54.7", "56.10"}, Closed: stages(48)},
	"DH-S-59": {Stage: "DH-S-59", Kind: BuildStage, Closed: stages(58)},
}

// GuardedBatch is one M5 guarded batch: the step that runs it and its scenarios.
type GuardedBatch struct {
	Step      string
	Scenarios []string
	// Lanes maps a scenario to the lanes that must each have a counted row of it; the
	// scenario counts only then. A scenario it lacks counts by any one counted row.
	Lanes map[string][]string
	// LaneBatch is the runner batch ("harness-gate guarded --batch") whose records the
	// Lanes rows name (LaneRecord).
	LaneBatch string
}

// LaneRecord is the file name every runner record of a runner batch with a key of its
// own takes on lane, so a row that names the record also names the batch and lane that
// made it: DH-S-50-guarded-50.9u-wsl-<commit>.txt.
func LaneRecord(stage, batch, lane string) string {
	return stage + "-guarded-" + batch + "-" + lane + "-<commit>.txt"
}

// M5RunsDir is where the runner records of harness:DSH-M5 are committed.
const M5RunsDir = "docs/stories/harness-DSH-M5/evidence/runs"

var recordCommit = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// IsLaneRecord reports whether ref, a slash path with an optional #anchor, is
// LaneRecord(stage, batch, lane) of some commit under M5RunsDir, written from the
// repository root or from the evidence directory a stage record links from.
func IsLaneRecord(ref, stage, batch, lane string) bool {
	file, _, _ := strings.Cut(ref, "#")
	dir, base := path.Split(file)
	if dir != "runs/" && dir != M5RunsDir+"/" {
		return false
	}
	pre, post, _ := strings.Cut(LaneRecord(stage, batch, lane), "<commit>")
	commit, okPre := strings.CutPrefix(base, pre)
	commit, okPost := strings.CutSuffix(commit, post)
	return okPre && okPost && recordCommit.MatchString(commit)
}

// namesLaneRecord reports whether cell holds the path of a runner record, bare or as
// a Markdown link, that lane made of b's LaneBatch (IsLaneRecord).
func (b GuardedBatch) namesLaneRecord(cell, lane string) bool {
	return slices.ContainsFunc(refTokens.Split(cell, -1), func(tok string) bool {
		return IsLaneRecord(tok, guardedStage(b.Step), b.LaneBatch, lane)
	})
}

// offLane reports whether r names a platform other than lane's: a macOS or Safari row
// (rowRules.mac) belongs to lane macos only, a Windows one to windows, a Linux or WSL
// one to wsl. A row that names no platform is on whatever lane it says.
func offLane(rules rowRules, r Row, lane string) bool {
	if rules.mac(r) {
		return lane != "macos"
	}
	named := strings.ToLower(r.Get("variant") + " " + r.Get("os") + " " + r.Get("platform"))
	for name, on := range map[string]string{"windows": "windows", "linux": "wsl", "wsl": "wsl"} {
		if strings.Contains(named, name) && lane != on {
			return true
		}
	}
	return false
}

// M5GuardedBatches are the guarded batches of harness:DSH-M5 by step (impl.md 50.9,
// 52.14, 54.7, 56.10); DH-S-58 starts only when each is complete.
var M5GuardedBatches = map[string]GuardedBatch{
	"50.9": {Step: "50.9", Scenarios: []string{"DH-E-STORE-3", "DH-E-STORE-4", "DH-E-VIEW-4", "DH-E-ELECTRONUPDATER-2", "DH-E-WEBAPP-3"},
		Lanes: map[string][]string{"DH-E-ELECTRONUPDATER-2": {"wsl", "windows"}}, LaneBatch: "50.9u"},
	"52.14": {Step: "52.14", Scenarios: []string{"DH-E-BOOT-5", "DH-E-EXT-3", "DH-E-CONNECT-3", "DH-E-UISET-5"}},
	"54.7":  {Step: "54.7", Scenarios: []string{"DH-E-XFORGE-1", "DH-E-XFORGE-2", "DH-E-XFORGE-4", "DH-E-SUBAGENT-7", "DH-E-XFORGE-3"}},
	"56.10": {Step: "56.10", Scenarios: []string{"DH-E-XINSPECT-4"}},
}

// M5Run is what a harness:DSH-M5 record or run is, as rule D-M5-1 sorts them.
type M5Run string

const (
	M5BuildStart       M5Run = "build start"
	M5GateRow          M5Run = "gate row"
	M5StageClosure     M5Run = "stage closure record"
	M5GuardedRehearsal M5Run = "guarded record marked rehearsal"
	M5GuardedCounted   M5Run = "guarded record marked counted"
	M5AcceptanceRun    M5Run = "run"
)

// CheckDM51 is rule D-M5-1 on a run of stage while DH-S-48 is in state s48: a build
// start and a gate row are admitted, and so is a guarded record marked rehearsal
// (which never counts); a stage closure record, a guarded record marked counted and
// any DH-S-58 or DH-S-59 record but a gate row are refused while DH-S-48 has no closed
// ClosureRecord. It returns the refusal, naming DH-S-48 and D-M5-1, or "".
func CheckDM51(stage string, run M5Run, s48 StageState) string {
	if s48.Closed || run == M5GateRow {
		return ""
	}
	what := string(run)
	switch {
	case stage == "DH-S-58" || stage == "DH-S-59":
		what = "a " + stage + " " + what + " (any " + stage + " record)"
	case run == M5BuildStart, run == M5GuardedRehearsal:
		return ""
	default:
		what = "a " + what
	}
	return fmt.Sprintf("%s: %s is refused while %s has no closed ClosureRecord%s (D-M5-1)", stage, what, dm51Prior, openSteps(s48))
}

// M5RehearsesUnbuilt reports whether run of stage is a guarded rehearsal of a stage
// that runs a guarded batch: DH-S-50, -52, -54 and -56, the stages of the
// M5GuardedBatches keys, never a stage's Kind (P-213).
func M5RehearsesUnbuilt(stage string, run M5Run) bool {
	if run != M5GuardedRehearsal {
		return false
	}
	for step := range M5GuardedBatches {
		if guardedStage(step) == stage {
			return true
		}
	}
	return false
}

// CheckM5StageEntry reports why run of stage may not start or be recorded, nothing
// when it may: the stage's impl.md entry line over states (a stage states lacks is
// neither built nor closed) and batches (the state of each guarded batch, by step;
// GuardedBatchState), then rule D-M5-1 over DH-S-48's state. A gate row is always
// admitted (D-M5-1). A guarded rehearsal of a stage that runs a guarded batch
// (M5RehearsesUnbuilt) starts while the built stages of its entry line are not built
// (P-213): it never counts, and every run that counts still needs them.
func CheckM5StageEntry(stage string, run M5Run, states map[string]StageState, batches map[string]BatchState) ([]string, error) {
	e, ok := M5StageEntries[stage]
	if !ok {
		return nil, fmt.Errorf("%s has no %s entry line (DH-S-49..DH-S-59)", stage, M5Story)
	}
	if run == M5GateRow {
		return nil, nil
	}
	var out []string
	rehearsal := M5RehearsesUnbuilt(stage, run)
	for _, s := range e.Built {
		if !rehearsal && !states[s].Built {
			out = append(out, fmt.Sprintf("%s: entry needs %s built; it is not", stage, s))
		}
	}
	for _, g := range e.Guarded {
		if b := batches[g]; b != BatchComplete {
			if b == "" {
				b = BatchMissing
			}
			out = append(out, fmt.Sprintf("%s: entry needs guarded batch %s complete; it is %s (D-M5-1)", stage, g, b))
		}
	}
	for _, s := range e.Closed {
		if s == dm51Prior || states[s].Closed {
			continue
		}
		state := "it is not"
		if states[s].Built {
			state = "it is built, not closed (no closed ClosureRecord)"
		}
		out = append(out, fmt.Sprintf("%s: entry needs %s closed; %s%s", stage, s, state, openSteps(states[s])))
	}
	if why := CheckDM51(stage, run, states[dm51Prior]); why != "" {
		out = append(out, why)
	}
	return out, nil
}

// BatchState is the state of one M5 guarded batch.
type BatchState string

const (
	BatchComplete   BatchState = "complete"
	BatchRehearsed  BatchState = "rehearsed, not counted"
	BatchIncomplete BatchState = "incomplete"
	BatchMissing    BatchState = "not recorded"
)

// GuardedBatchState is the batch-complete rule (D-M5-1) over rec, the record holding
// batch b's guarded rows, while DH-S-48 is closed or not: a record marked rehearsal is
// "rehearsed, not counted" whatever its rows; a record marked counted is complete
// when DH-S-48 is closed and each scenario of the batch has a guarded row that ran and
// counts or that the M5 vocabulary excludes (an excluded row still leaves its
// deliverables built, not done, BuiltNotDone). The rows may come from several runner
// records, so where the table has a "run kind" column, or the batch has Lanes, a row
// counts only when its own run kind reads counted, and a rehearsal row blocks the batch.
// A scenario of the batch's Lanes needs such a row on each of its lanes, naming that
// lane's runner record. The blockers say why it is not complete.
func GuardedBatchState(b GuardedBatch, rec *Record, s48Closed bool) (BatchState, []string) {
	if rec == nil {
		return BatchMissing, []string{fmt.Sprintf("guarded batch %s: no guarded record", b.Step)}
	}
	switch rec.RunKind {
	case RunKindRehearsal:
		return BatchRehearsed, []string{fmt.Sprintf("guarded batch %s: rehearsed, not counted; a rehearsal never counts, and the batch is re-run once %s closes (D-M5-1)", b.Step, dm51Prior)}
	case RunKindCounted:
	default:
		return BatchIncomplete, []string{fmt.Sprintf("guarded batch %s: run kind %q; a guarded record reads %q or %q (D-M5-1)", b.Step, rec.RunKind, runKindPrefix+" "+RunKindCounted, runKindPrefix+" "+RunKindRehearsal)}
	}
	if !s48Closed {
		return BatchIncomplete, []string{fmt.Sprintf("guarded batch %s: a guarded record marked counted is refused while %s has no closed ClosureRecord (D-M5-1)", b.Step, dm51Prior)}
	}
	rules := stageRules(guardedStage(b.Step))
	rowKinds := len(b.Lanes) > 0 || rec.Scenarios.Has("run kind")
	counted, onLane := map[string]bool{}, map[[2]string]bool{}
	var out []string
	for _, r := range rec.Scenarios.Rows {
		id := r.Get("scenario")
		if !slices.Contains(b.Scenarios, id) || (rec.Scenarios.Has("venue") && !strings.EqualFold(r.Get("venue"), "guarded")) {
			continue
		}
		if kind := strings.ToLower(r.Get("run kind")); rowKinds && kind != RunKindCounted {
			if kind == RunKindRehearsal {
				out = append(out, fmt.Sprintf("guarded batch %s: %s is a rehearsal row; a rehearsal never counts (D-M5-1)", b.Step, rowName(r)))
			} else {
				out = append(out, fmt.Sprintf("guarded batch %s: %s has run kind %q; a guarded row reads %q or %q (D-M5-1)", b.Step, rowName(r), kind, RunKindCounted, RunKindRehearsal))
			}
			continue
		}
		lane := strings.ToLower(strings.TrimSpace(r.Get("lane")))
		if len(b.Lanes[id]) > 0 && offLane(rules, r, lane) {
			out = append(out, fmt.Sprintf("guarded batch %s: %s is recorded on lane %q, which is not its platform's lane", b.Step, rowName(r), lane))
			continue
		}
		switch v, why := judgeRow(acceptance.EvidenceUnstated, r, rowName(r), rules); {
		case v == verdictExcluded, v == verdictRan && passedResult(r.Get("result")):
			switch {
			case !slices.Contains(b.Lanes[id], lane):
				counted[id] = true
			case b.namesLaneRecord(r.Get("record"), lane):
				onLane[[2]string{id, lane}] = true
			default:
				out = append(out, fmt.Sprintf("guarded batch %s: %s on lane %s: record %q names no runner record of batch %s on that lane (%s/%s)", b.Step, rowName(r), lane, r.Get("record"), b.LaneBatch, M5RunsDir, LaneRecord(guardedStage(b.Step), b.LaneBatch, lane)))
			}
		case v == verdictRan:
			// A recorded leg's failure counts as ran for a stage, never for a batch:
			// every applicable row of a complete batch passed (tech-spec sec. 0.2).
			out = append(out, fmt.Sprintf("guarded batch %s: %s reads %q; a fail makes the batch incomplete (tech-spec sec. 0.2)", b.Step, rowName(r), r.Get("result")))
		case v == verdictBlocked:
			out = append(out, why...)
		}
	}
	for _, id := range b.Scenarios {
		for _, lane := range b.Lanes[id] {
			if !onLane[[2]string{id, lane}] {
				out = append(out, fmt.Sprintf("guarded batch %s: %s has no counted row on lane %s", b.Step, id, lane))
			}
		}
		if len(b.Lanes[id]) == 0 && !counted[id] {
			out = append(out, fmt.Sprintf("guarded batch %s: %s has no guarded row that ran and counts", b.Step, id))
		}
	}
	if len(out) > 0 {
		return BatchIncomplete, out
	}
	return BatchComplete, nil
}

// M5Ready is Ready for an M5 stage in its own mode (M5ModeProblem) with the step rows
// it owes (M5Steps) and its guarded batch: with built, every guarded batch the stage
// runs (50.9 for DH-S-50, and so on) must be complete in rec while DH-S-48 is in state
// s48, so a rehearsed batch leaves the stage unclosable (D-M5-1).
func M5Ready(x *acceptance.Index, stage string, rec *Record, built bool, s48 StageState) []string {
	var blockers []string
	if p := M5ModeProblem(stage, built); p != "" {
		blockers = append(blockers, p)
		built, _ = M5Built(stage)
	}
	blockers = append(blockers, Ready(x, stage, rec, built)...)
	if !built {
		return blockers
	}
	blockers = append(blockers, m5Story.Obligations[stage].Missing(rec, true)...)
	var steps []string
	for k := range M5GuardedBatches {
		if guardedStage(k) == stage {
			steps = append(steps, k)
		}
	}
	slices.Sort(steps)
	for _, step := range steps {
		if st, why := GuardedBatchState(M5GuardedBatches[step], rec, s48.Closed); st != BatchComplete {
			blockers = append(blockers, why...)
		}
	}
	return blockers
}

// M5Close is Close for an M5 stage: M5Ready's blockers, and D-M5-1's refusal of a
// stage closure record while DH-S-48 has no closed ClosureRecord.
func M5Close(x *acceptance.Index, stage string, rec *Record, built bool, s48 StageState) (string, []string) {
	blockers := M5Ready(x, stage, rec, built, s48)
	if why := CheckDM51(stage, M5StageClosure, s48); why != "" {
		blockers = append(blockers, why)
	}
	return closeOn(rec, blockers)
}
