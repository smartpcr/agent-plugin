package main

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// entryDecisions name the decision each entry condition enforces, for the output.
var entryDecisions = map[string]string{
	"harness:DSH-M2": "M2-DEC-1",
	"harness:DSH-M3": "M3-DEC-1",
	"harness:DSH-M5": "D-M5-1",
}

// stageEntry is a stage's own entry, checked by --stage on top of the story entry:
// the story's build stage whose record must pass ready --built, and the prior story's
// stage whose record must read closed.
type stageEntry struct {
	built, closed string
}

// stageEntries are the stage entries --stage accepts, by story and stage: impl.md
// DH-S-22 "Entry" is DH-S-21 built with its 21.13 guarded rows passed, and DH-S-17
// closed.
var stageEntries = map[string]map[string]stageEntry{
	"harness:DSH-M3": {"DH-S-22": {built: "DH-S-21", closed: "DH-S-17"}},
}

// runEntry is "harness-gate entry [--story harness:DSH-M2] [--stage DH-S-n] [--root dir]"
// (implementation-plan Stage 1.2; M2-DEC-1 as amended by M1 gap-closure step 12.1.9;
// harness:DSH-M3 Stage 1.3, M3-DEC-1): the mandatory first step of every guarded and
// acceptance run of the story (risk M2-R-04). It exits 0 when the prior story is
// closed, 1 naming each unmet condition, 2 on a usage error or an unreadable record or
// index. --stage (harness:DSH-M3 DH-S-22 only; any other value is a usage error) also
// checks the stage's own entry. The gate venue does not call it.
func runEntry(args []string, stdout, stderr io.Writer) int {
	var story, stage, step, run string
	var scored bool
	root, ok := subcommandFlags("entry", args, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&story, "story", closure.DefaultStory, "the story whose entry condition is checked")
		fs.StringVar(&stage, "stage", "", "also check this stage's own entry (harness:DSH-M3: DH-S-22; harness:DSH-M4: DH-S-23..DH-S-48)")
		fs.BoolVar(&scored, "scored", false, "harness:DSH-M4: the run is a scored acceptance run (D-1, M4-C-1)")
		fs.StringVar(&step, "step", "", "harness:DSH-M4: one step started on its own, e.g. 27.8")
		fs.StringVar(&run, "run", "", "harness:DSH-M5: build, gate, closure, rehearsal, counted or run (D-M5-1)")
	})
	if !ok {
		return 2
	}
	story, stage, step, run = strings.TrimSpace(story), strings.TrimSpace(stage), strings.TrimSpace(step), strings.TrimSpace(run)
	if story == closure.M5Story {
		if scored || step != "" {
			fmt.Fprintf(stderr, "harness-gate entry: --scored and --step are harness:DSH-M4 flags; %s takes --run\n", story)
			return 2
		}
		return runM5Entry(root, stage, run, stdout, stderr)
	}
	if run != "" {
		fmt.Fprintf(stderr, "harness-gate entry: --run is a %s flag, not %s's\n", closure.M5Story, story)
		return 2
	}
	if story == m4Story {
		return runM4Entry(root, stage, scored, step, stdout, stderr)
	}
	if scored || step != "" {
		fmt.Fprintf(stderr, "harness-gate entry: --scored and --step are harness:DSH-M4 flags, not %s's\n", story)
		return 2
	}
	e, known := closure.Entries[story]
	if !known {
		fmt.Fprintf(stderr, "harness-gate entry: story %q has no entry condition\n", story)
		return 2
	}
	se, staged := stageEntries[story][stage]
	if stage != "" && !staged {
		fmt.Fprintf(stderr, "harness-gate entry: --stage %q has no stage entry in %s\n", stage, story)
		return 2
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate entry: %v\n", err)
		return 2
	}
	in, err := closure.ReadEntryInputs(abs, e)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate entry: %v\n", err)
		return 2
	}
	unmet := e.Check(in)
	subject := e.Story
	head := fmt.Sprintf("harness-gate entry: %s: %s is not closed (%s)", subject, e.Prior, entryDecisions[e.Story])
	if staged {
		unmet = append(unmet, stageEntryBlockers(abs, e, stage, se, in)...)
		subject += " " + stage
		head = fmt.Sprintf("harness-gate entry: %s: the entry does not hold (%s; impl.md %s \"Entry\")", subject, entryDecisions[e.Story], stage)
	}
	if len(unmet) > 0 {
		printBlockers(stdout, head+"; no run may start", unmet)
		return 1
	}
	if staged {
		fmt.Fprintf(stdout, "harness-gate entry: %s: %s is closed: %s; %s passes ready --built and %s reads closed\n",
			subject, e.Prior, e.Summary(), closure.RecordPath(e.Story, se.built), closure.RecordPath(e.Prior, se.closed))
		return 0
	}
	fmt.Fprintf(stdout, "harness-gate entry: %s: %s is closed: %s\n", e.Story, e.Prior, e.Summary())
	return 0
}

// stageEntryBlockers are the stage entry's own conditions, each prefixed "<stage>
// entry: ": the story's build stage passes Story.Ready with --built (a missing or
// unreadable record is itself the condition), and the prior stage's record reads
// closed. The index is the one the story entry read (in.Index): a missing index is
// named here too, since ready cannot be judged without it, and never hides the rest.
func stageEntryBlockers(root string, e closure.Entry, stage string, se stageEntry, in closure.EntryInputs) []string {
	var out []string
	prefix := fmt.Sprintf("%s entry: %s built (%s): ", stage, se.built, closure.RecordPath(e.Story, se.built))
	if rec, err := closure.ReadRecord(root, e.Story, se.built); err != nil {
		out = append(out, prefix+err.Error())
	} else if in.Index == nil {
		out = append(out, prefix+"no acceptance index "+acceptance.IndexPath+": ready --built cannot be judged")
	} else {
		for _, b := range closure.Stories[e.Story].Ready(in.Index, se.built, rec, true) {
			out = append(out, prefix+b)
		}
	}
	rel := closure.RecordPath(e.Prior, se.closed)
	switch r := in.Records[se.closed]; {
	case r == nil:
		out = append(out, fmt.Sprintf("%s entry: %s closed: no evidence record %s", stage, se.closed, rel))
	case r.Status != closure.StatusClosed:
		out = append(out, fmt.Sprintf("%s entry: %s closed: %s reads %q; want closed", stage, se.closed, rel, "Closure status: "+r.StatusValue))
	}
	return out
}

// m4Story is harness:DSH-M4, whose entry is per stage: no story-wide entry holds its
// build stages, and rule D-1 holds its scored acceptance runs (M4-C-1).
const m4Story = "harness:DSH-M4"

// runM4Entry is "harness-gate entry --story harness:DSH-M4 --stage DH-S-n [--scored]
// [--step n.m]" (implementation-plan Stage 1.1): the stage's impl.md entry line
// (closure.M4StageEntries) over the states the evidence records and the acceptance
// index give (closure.CheckStageEntryAt); a scored run of DH-S-32, DH-S-39 or
// DH-S-48 is refused while DH-S-22 has no closed record (D-1). Exit 0 admits the
// run, 1 names each refusal, 2 is a usage error or an unreadable record or index.
func runM4Entry(root, stage string, scored bool, step string, stdout, stderr io.Writer) int {
	if stage == "" {
		fmt.Fprintf(stderr, "harness-gate entry: %s has no story-wide entry; --stage DH-S-23..DH-S-48 is required\n", m4Story)
		return 2
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate entry: %v\n", err)
		return 2
	}
	refused, err := closure.CheckStageEntryAt(abs, stage, scored, step)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate entry: %s: %v\n", m4Story, err)
		return 2
	}
	run := stage + " build start"
	if scored {
		run = "scored run of " + stage
	}
	if step != "" {
		run += " (step " + step + ")"
	}
	if len(refused) > 0 {
		printBlockers(stdout, fmt.Sprintf("harness-gate entry: %s: %s refused (impl.md %s \"Entry\"; M4-C-1); no run may start", m4Story, run, stage), refused)
		return 1
	}
	fmt.Fprintf(stdout, "harness-gate entry: %s: %s admitted: the impl.md %s entry line holds\n", m4Story, run, stage)
	if x, err := acceptance.ReadIndex(abs); err == nil {
		if states, err := closure.ReadStageStates(abs, x, closure.StageEntryNeeds(stage, step)); err == nil {
			for _, c := range closure.ClosureCitations(stage, states) {
				fmt.Fprintf(stdout, "  %s\n", c)
			}
		}
	}
	return 0
}
