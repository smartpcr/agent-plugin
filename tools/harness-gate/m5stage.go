package main

import (
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// The harness:DSH-M5 commands (implementation-plan Stage 1.1, C238). closure.Stories
// and closure.Entries register the story, but rule D-M5-1 judges it per stage and run
// kind, so these commands dispatch before the generic ones:
//
//	harness-gate entry   --story harness:DSH-M5 [--stage DH-S-n [--run kind]] [--root dir]
//	harness-gate ready   --story harness:DSH-M5 --stage DH-S-n [--built] [--root dir]
//	harness-gate close   --story harness:DSH-M5 --stage DH-S-n [--built] [--root dir]
//	harness-gate records --story harness:DSH-M5 [--root dir]
//	harness-gate milestone --story harness:DSH-M5 [--root dir]

// m5RunKinds are the values of entry --run, the runs rule D-M5-1 sorts.
var m5RunKinds = map[string]closure.M5Run{
	"build":     closure.M5BuildStart,
	"gate":      closure.M5GateRow,
	"closure":   closure.M5StageClosure,
	"rehearsal": closure.M5GuardedRehearsal,
	"counted":   closure.M5GuardedCounted,
	"run":       closure.M5AcceptanceRun,
}

// runM5Entry is "harness-gate entry --story harness:DSH-M5 --stage DH-S-n [--run
// kind]": the stage's impl.md entry line (closure.M5StageEntries) and rule D-M5-1 over
// the records and the acceptance index under root (closure.CheckM5StageEntryAt). The
// run defaults to an acceptance run for DH-S-58 and a build start otherwise. Exit 0
// admits the run, 1 names each refusal, 2 is a usage error or an unreadable record or
// index. An admitted rehearsal of a stage that runs a guarded batch prints each
// condition its counted run still waits for as "not counted: <condition>" (P-213).
func runM5Entry(root, stage, run string, stdout, stderr io.Writer) int {
	if stage == "" && run == "" {
		return runM5StoryEntry(root, stdout, stderr)
	}
	if !slices.Contains(closure.M5Stages, stage) {
		fmt.Fprintf(stderr, "harness-gate entry: %s takes --stage DH-S-49..DH-S-59 with --run (got --stage %q)\n", closure.M5Story, stage)
		return 2
	}
	if run == "" {
		run = "build"
		if built, _ := closure.M5Built(stage); !built {
			run = "run"
		}
	}
	kind, ok := m5RunKinds[run]
	if !ok {
		fmt.Fprintf(stderr, "harness-gate entry: --run %q is not one of %s\n", run, strings.Join(slices.Sorted(maps.Keys(m5RunKinds)), ", "))
		return 2
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate entry: %v\n", err)
		return 2
	}
	refused, err := closure.CheckM5StageEntryAt(abs, stage, kind, m5Lint(abs))
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate entry: %s: %v\n", closure.M5Story, err)
		return 2
	}
	subject := fmt.Sprintf("%s: %s %s", closure.M5Story, stage, kind)
	if len(refused) > 0 {
		printBlockers(stdout, fmt.Sprintf("harness-gate entry: %s refused (impl.md %s \"Entry\"; D-M5-1); no run may start", subject, stage), refused)
		return 1
	}
	if closure.M5RehearsesUnbuilt(stage, kind) {
		open, err := closure.CheckM5StageEntryAt(abs, stage, closure.M5GuardedCounted, m5Lint(abs))
		if err != nil {
			fmt.Fprintf(stderr, "harness-gate entry: %s: %v\n", closure.M5Story, err)
			return 2
		}
		for _, o := range open {
			fmt.Fprintf(stdout, "not counted: %s\n", o)
		}
		fmt.Fprintf(stdout, "harness-gate entry: %s admitted: a rehearsal never counts (D-M5-1, P-213)\n", subject)
		return 0
	}
	fmt.Fprintf(stdout, "harness-gate entry: %s admitted: the impl.md %s entry line holds (D-M5-1)\n", subject, stage)
	return 0
}

// runM5StoryEntry is "harness-gate entry --story harness:DSH-M5": the story-wide part
// of rule D-M5-1, closure.Entries[harness:DSH-M5] (harness:DSH-M4 closed: DH-S-48 on a
// ClosureRecord that passes close). Builds and gate rows never wait for it; counted
// guarded batches, stage closures and DH-S-58 runs do, each with its stage's entry line
// (--stage). Exit 0 when it holds, 1 naming each unmet condition, 2 on an unreadable
// record or index.
func runM5StoryEntry(root string, stdout, stderr io.Writer) int {
	abs, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate entry: %v\n", err)
		return 2
	}
	e := closure.Entries[closure.M5Story]
	in, err := closure.ReadEntryInputs(abs, e)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate entry: %s: %v\n", closure.M5Story, err)
		return 2
	}
	if unmet := e.Check(in); len(unmet) > 0 {
		printBlockers(stdout, fmt.Sprintf("harness-gate entry: %s: %s is not closed (D-M5-1); builds and gate rows may start (--stage DH-S-n --run build), no counted guarded batch, stage closure or DH-S-58 run may", e.Story, e.Prior), unmet)
		return 1
	}
	fmt.Fprintf(stdout, "harness-gate entry: %s: %s is closed: %s; each run still needs its stage's entry (--stage DH-S-n --run kind)\n", e.Story, e.Prior, e.Summary())
	return 0
}

// m5Inputs reads what an M5 ready or close judges: the acceptance index, DH-S-48's
// state (rule D-M5-1) and the stage record. A non-zero code is a setup error already
// reported on stderr; a nil record with code 0 is an unreadable record, err.
func m5Inputs(name string, f closeFlags, stderr io.Writer) (x *acceptance.Index, s48 closure.StageState, rec *closure.Record, err error, code int) {
	if x, code = readIndexFor(name, f.root, stderr); x == nil {
		return nil, s48, nil, nil, code
	}
	abs, _ := filepath.Abs(f.root)
	if s48, err = closure.ReadS48State(abs, x); err != nil {
		fmt.Fprintf(stderr, "harness-gate %s: %v\n", name, err)
		return nil, s48, nil, nil, 2
	}
	rec, err = readRecordAt(f)
	return x, s48, rec, err, 0
}

// m5Lint is the record judgement every M5 command shares (closure.M5Lint): the
// evidence lint over root (lintM5Evidence) and the excluded or failed rows whose
// deliverables no design document under root names.
func m5Lint(root string) closure.EvidenceLint {
	proves, err := closure.ReadProves(root)
	return closure.M5Lint(func(rec *closure.Record) []string { return lintM5Evidence(root, rec) }, proves, err)
}

// m5NotDone is what ready and close report for an M5 record beyond its blockers: the
// deliverables it leaves built, not done, per platform (closure.BuiltNotDone over the
// Proves lines and Done when clauses of the area and library pages). A row it cannot
// map, or design documents it cannot read, is a blocker of m5Lint.
func m5NotDone(f closeFlags, rec *closure.Record) []string {
	abs, _ := filepath.Abs(f.root)
	proves, _ := closure.ReadProves(abs)
	notDone, _ := closure.BuiltNotDone(f.stage, rec, proves)
	return notDone
}

func printNotDone(w io.Writer, notDone []string) {
	if len(notDone) == 0 {
		return
	}
	fmt.Fprintf(w, "built, not done (tech-spec sec. 0.2, M5-EV-9), %d:\n", len(notDone))
	for _, d := range notDone {
		fmt.Fprintf(w, "  - %s\n", d)
	}
}

// runM5Ready is ready for an M5 stage: closure.M5Ready and the evidence lint.
func runM5Ready(f closeFlags, head string, stdout, stderr io.Writer) int {
	x, s48, rec, err, code := m5Inputs("ready", f, stderr)
	if code != 0 {
		return code
	}
	if err != nil {
		printBlockers(stdout, head+": NOT READY", []string{err.Error()})
		return 1
	}
	notDone := m5NotDone(f, rec)
	abs, _ := filepath.Abs(f.root)
	blockers := slices.Concat(closure.M5Ready(x, f.stage, rec, f.built, s48), m5Lint(abs)(rec))
	if len(blockers) > 0 {
		printBlockers(stdout, head+": NOT READY", blockers)
		printNotDone(stdout, notDone)
		return 1
	}
	fmt.Fprintf(stdout, "%s: ready; the status line is not read (it reads %s)\n", head, rec.Status)
	printNotDone(stdout, notDone)
	return 0
}

// runM5Close is close for an M5 stage: closure.M5Close and the evidence lint.
func runM5Close(f closeFlags, head string, stdout, stderr io.Writer) int {
	x, s48, rec, err, code := m5Inputs("close", f, stderr)
	if code != 0 {
		return code
	}
	if err != nil {
		printBlockers(stdout, head+": REFUSED "+recordUnreadable, []string{err.Error()})
		return 1
	}
	notDone := m5NotDone(f, rec)
	abs, _ := filepath.Abs(f.root)
	refusal, blockers := closure.M5CloseLinted(x, f.stage, rec, f.built, s48, m5Lint(abs))
	if refusal != "" {
		printBlockers(stdout, head+": REFUSED "+refusal, blockers)
		printNotDone(stdout, notDone)
		return 1
	}
	fmt.Fprintf(stdout, "%s: closed; every ready condition holds and the status line reads %q\n", head, rec.StatusValue)
	printNotDone(stdout, notDone)
	return 0
}

// runM5Records is "harness-gate records --story harness:DSH-M5": the eleven stage
// records' shape and owed step rows (closure.CheckM5Records) and the evidence lint of
// each record that exists.
func runM5Records(root string, stdout, stderr io.Writer) int {
	x, code := readIndexFor("records", root, stderr)
	if x == nil {
		return code
	}
	abs, _ := filepath.Abs(root)
	s48, err := closure.ReadS48State(abs, x)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate records: %v\n", err)
		return 2
	}
	problems := closure.CheckM5Records(abs, x, s48, m5Lint(abs))
	if len(problems) > 0 {
		printBlockers(stdout, "harness-gate records: "+closure.M5Story+": FAILED", problems)
		return 1
	}
	fmt.Fprintf(stdout, "harness-gate records: %s: %d stage records hold their shape\n", closure.M5Story, len(closure.M5Stages))
	return 0
}

// runM5Milestone is "harness-gate milestone --story harness:DSH-M5": DH-S-58 and
// DH-S-59 close and the held-open register reads empty (closure.M5MilestoneBlockers;
// M5-DOD-6).
func runM5Milestone(root string, stdout, stderr io.Writer) int {
	x, code := readIndexFor("milestone", root, stderr)
	if x == nil {
		return code
	}
	abs, _ := filepath.Abs(root)
	s48, err := closure.ReadS48State(abs, x)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate milestone: %v\n", err)
		return 2
	}
	records := map[string]*closure.Record{}
	var problems []string
	for _, stage := range closure.M5Stages {
		rec, err := closure.ReadRecord(abs, closure.M5Story, stage)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		records[stage] = rec
	}
	problems = append(problems, closure.M5MilestoneBlockers(x, records, s48, m5Lint(abs))...)
	head := "harness-gate milestone: " + closure.M5Story + " M5"
	if len(problems) > 0 {
		printBlockers(stdout, head+": REFUSED", problems)
		return 1
	}
	fmt.Fprintf(stdout, "%s: reached; DH-S-58 and DH-S-59 close and the held-open register reads empty (M5-DOD-6)\n", head)
	return 0
}
