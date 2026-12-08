package closure

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// M5Stages are the stages of harness:DSH-M5 (impl.md DH-S-49..DH-S-59): DH-S-58 is its
// acceptance stage, every other closes with --built.
var M5Stages = stages(49, 50, 51, 52, 53, 54, 55, 56, 57, 58, 59)

// m5StepCount is the number of impl.md steps each M5 stage record owes a row; DH-S-51
// owes 51.1..51.3, since DH-ADR-41 withdrew 51.4..51.6.
var m5StepCount = map[string]int{
	"DH-S-49": 15, "DH-S-50": 9, "DH-S-51": 3, "DH-S-52": 14, "DH-S-53": 7, "DH-S-54": 8,
	"DH-S-55": 8, "DH-S-56": 10, "DH-S-57": 12, "DH-S-58": 19, "DH-S-59": 15,
}

// M5Steps are the steps an M5 stage record owes a row, in order: "49.1".."49.15".
func M5Steps(stage string) []string {
	n, _ := acceptance.StageNumber(stage)
	var out []string
	for i := 1; i <= m5StepCount[stage]; i++ {
		out = append(out, strconv.Itoa(n)+"."+strconv.Itoa(i))
	}
	return out
}

// M5Built reports whether an M5 stage closes with --built (every one but DH-S-58) and
// whether it is an M5 stage at all.
func M5Built(stage string) (built, known bool) {
	return stage != "DH-S-58", slices.Contains(M5Stages, stage)
}

// M5ModeProblem names the mismatch when built is not the mode stage closes in, or "".
func M5ModeProblem(stage string, built bool) string {
	want, known := M5Built(stage)
	switch {
	case !known || want == built:
		return ""
	case want:
		return fmt.Sprintf("%s is a build stage of %s: it closes with --built", stage, M5Story)
	}
	return fmt.Sprintf("%s is the acceptance stage of %s: it closes without --built", stage, M5Story)
}

// ReadS48State is DH-S-48's state under root (ReadStageStates): closed only on a closed
// ClosureRecord that passes S48Ready, which rule D-M5-1 waits for.
func ReadS48State(root string, x *acceptance.Index) (StageState, error) {
	st, err := ReadStageStates(root, x, []string{dm51Prior})
	return st[dm51Prior], err
}

// M5BatchStates are the states of the guarded batches steps under root, each read from
// the record of the stage that runs it (GuardedBatchState).
func M5BatchStates(root string, steps []string, s48Closed bool) (map[string]BatchState, error) {
	out := map[string]BatchState{}
	for _, step := range steps {
		rec, err := readDocument(root, RecordPath(M5Story, guardedStage(step)))
		if err != nil {
			return nil, err
		}
		out[step], _ = GuardedBatchState(M5GuardedBatches[step], rec, s48Closed)
	}
	return out, nil
}

// CheckM5StageEntryAt is CheckM5StageEntry over the states the records and the
// acceptance index under root give.
func CheckM5StageEntryAt(root, stage string, run M5Run) ([]string, error) {
	e, ok := M5StageEntries[stage]
	if !ok {
		return nil, fmt.Errorf("%s has no %s entry line (DH-S-49..DH-S-59)", stage, M5Story)
	}
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		return nil, err
	}
	need := slices.Concat(e.Built, e.Closed, []string{dm51Prior})
	slices.Sort(need)
	states, err := ReadStageStates(root, x, slices.Compact(need))
	if err != nil {
		return nil, err
	}
	batches, err := M5BatchStates(root, e.Guarded, states[dm51Prior].Closed)
	if err != nil {
		return nil, err
	}
	return CheckM5StageEntry(stage, run, states, batches)
}

// M5ShapeProblems is ShapeProblems for an M5 stage record: the status line and the
// Steps and Scenarios sections with their columns. The closure record and the manual
// tables are judged at close, not in an open record's shape.
func M5ShapeProblems(rec *Record) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, rec.Path+": "+fmt.Sprintf(format, args...)) }
	switch rec.Status {
	case StatusMissing:
		add("no %q line", statusPrefix)
	case StatusInvalid:
		add("status line reads %q; want open or closed", rec.StatusValue)
	}
	for _, s := range []struct {
		heading string
		t       Table
		cols    []string
	}{
		{StepsHeading, rec.Steps, []string{"step", "deliverable", "commit"}},
		{ScenariosHeading, rec.Scenarios, []string{"scenario", "variant", "venue", "result", "artifacts"}},
	} {
		if !s.t.Present {
			add("no %q section", s.heading)
			continue
		}
		for _, c := range s.cols {
			if !s.t.Has(c) {
				add("%s has no %q column", s.heading, c)
			}
		}
	}
	return out
}

// CheckM5Records is "harness-gate records --story harness:DSH-M5": each of the eleven
// stage records exists with its shape and a row for every step it owes, and a record
// reading closed passes M5Close while DH-S-48 is in state s48.
func CheckM5Records(root string, x *acceptance.Index, s48 StageState) []string {
	var out []string
	for _, stage := range M5Stages {
		rec, err := ReadRecord(root, M5Story, stage)
		if err != nil {
			out = append(out, err.Error())
			continue
		}
		out = append(out, M5ShapeProblems(rec)...)
		for _, m := range (Obligations{Steps: M5Steps(stage)}).Missing(rec, true) {
			out = append(out, rec.Path+": "+m)
		}
		if rec.Status == StatusClosed {
			built, _ := M5Built(stage)
			if refusal, blockers := M5Close(x, stage, rec, built, s48); refusal != "" {
				out = append(out, fmt.Sprintf("%s: reads closed but close refuses it (%s): %s", rec.Path, refusal, summarize(blockers)))
			}
		}
	}
	return out
}

// M5MilestoneBlockers is the M5 milestone predicate over the stage records (M5-DOD-6):
// DH-S-58 and DH-S-59 close (M5Close) while DH-S-48 is in state s48, and the held-open
// register reads empty, an item closing only when its step has a commit in its stage
// record and that stage's guarded batches are complete (M5StepClosed).
func M5MilestoneBlockers(x *acceptance.Index, records map[string]*Record, s48 StageState) []string {
	var out []string
	for _, stage := range []string{"DH-S-58", "DH-S-59"} {
		rec := records[stage]
		if rec == nil {
			out = append(out, fmt.Sprintf("%s has no record %s", stage, RecordPath(M5Story, stage)))
			continue
		}
		built, _ := M5Built(stage)
		if refusal, blockers := M5Close(x, stage, rec, built, s48); refusal != "" {
			out = append(out, fmt.Sprintf("%s is not closed (%s): %s", stage, refusal, summarize(blockers)))
		}
	}
	return append(out, M5RegisterBlockers(M5StepClosed(records, s48.Closed))...)
}

// M5StepClosed reports, for a step of the held-open register, whether its stage record
// gives it a commit and every guarded batch that stage runs is complete (the register
// closes "when steps 50.8 and 52.13 are recorded built and their batches counted").
func M5StepClosed(records map[string]*Record, s48Closed bool) func(step string) bool {
	return func(step string) bool {
		stage := guardedStage(step)
		rec := records[stage]
		if rec == nil || !slices.ContainsFunc(rec.Steps.Rows, func(r Row) bool {
			return r.Get("step") == step && shaPattern.MatchString(r.Get("commit"))
		}) {
			return false
		}
		for k, b := range M5GuardedBatches {
			if guardedStage(k) != stage {
				continue
			}
			if st, _ := GuardedBatchState(b, rec, s48Closed); st != BatchComplete {
				return false
			}
		}
		return true
	}
}

var (
	scenarioHeading = regexp.MustCompile(`^#{2,6} (DH-E-[A-Z][A-Z0-9]*-[1-9][0-9]*)\b`)
	deliverableRef  = regexp.MustCompile(`\bDH-D-[A-Z][A-Z0-9]*-[1-9][0-9]*\b`)
)

// ProvesDirs are the design documents whose scenario sections name the deliverables
// each scenario proves ("- **Proves.** DH-D-..." under "#### DH-E-...").
var ProvesDirs = []string{"docs/harness/areas", "docs/harness/libs"}

// ReadProves maps each scenario to the deliverables it proves, from ProvesDirs under
// root; a missing directory gives none.
func ReadProves(root string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, dir := range ProvesDirs {
		files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(dir), "*.md"))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if err := readProves(f, out); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func readProves(path string, out map[string][]string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	var scenario string
	for sc.Scan() {
		line := sc.Text()
		if m := scenarioHeading.FindStringSubmatch(line); m != nil {
			scenario = m[1]
		} else if strings.HasPrefix(line, "#") {
			scenario = ""
		} else if scenario != "" && strings.HasPrefix(line, "- **Proves.**") {
			out[scenario] = append(out[scenario], deliverableRef.FindAllString(line, -1)...)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%s: %w", filepath.ToSlash(path), err)
	}
	return nil
}
