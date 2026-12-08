package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// The two-step stage-closure protocol (C57; M2-C-2; README.md, "Stage closure"):
//
//	harness-gate ready --stage DH-S-n [--built] [--story harness:DSH-M2] [--root dir]
//	harness-gate close --stage DH-S-n [--built] [--story harness:DSH-M2] [--root dir]
//	harness-gate records [--story harness:DSH-M2] [--root dir]
//	harness-gate ready|close --story harness:DSH-M4 --stage DH-S-48 [--root dir]
//
// ready checks a record that still reads "Closure status: open" and ignores the line;
// close re-runs every ready condition and requires the line to read closed. Both exit
// 0 when the stage passes, 1 naming each blocker, 2 on a usage or setup error.
// DH-S-48 is judged on its ClosureRecord alone (closureRecordStages).

// recordUnreadable is close's refusal when the record cannot be read or parsed
// (missing file, a section given twice, a malformed table). It is distinct from
// closure.NotYetClosed, which means the status line was read and reads open.
const recordUnreadable = "record-unreadable"

// entryUnmet is close's refusal when the story's records may not precede its entry and
// the entry does not hold (entryBlockers).
const entryUnmet = "entry-unmet"

// recordsFollowEntry are the stories whose evidence records may not precede their entry
// (M3-DEC-1: no harness:DSH-M3 stage record before M2 closes). For them records, ready
// and close first evaluate closure.Entries[story] whenever any file exists under the
// story's evidence directory. harness:DSH-M2 records predate its entry by design
// (Stage 1.1), so its commands are unchanged.
var recordsFollowEntry = map[string]bool{"harness:DSH-M3": true}

// entryBlockers returns, for a story whose records follow entry, one blocker naming
// the evidence files that precede the unmet entry and then each unmet entry condition,
// or none when the story's evidence directory is empty or the entry holds. A non-zero
// code is a setup error already reported on stderr.
func entryBlockers(name, root, story string, stderr io.Writer) ([]string, int) {
	if !recordsFollowEntry[story] {
		return nil, 0
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate %s: %v\n", name, err)
		return nil, 2
	}
	files, err := evidenceFiles(abs, story)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate %s: %v\n", name, err)
		return nil, 2
	}
	if len(files) == 0 {
		return nil, 0
	}
	e := closure.Entries[story]
	in, err := closure.ReadEntryInputs(abs, e)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate %s: %v\n", name, err)
		return nil, 2
	}
	unmet := e.Check(in)
	if len(unmet) == 0 {
		return nil, 0
	}
	out := []string{fmt.Sprintf("records may not precede entry (%s): %s exists while `harness-gate entry --story %s` is unmet",
		entryDecisions[story], strings.Join(files, ", "), story)}
	for _, c := range unmet {
		out = append(out, "entry: "+c)
	}
	return out, 0
}

// evidenceFiles are the files under story's evidence directory, as sorted
// slash-separated paths relative to root; none when the directory does not exist.
func evidenceFiles(root, story string) ([]string, error) {
	dir := filepath.Join(root, filepath.FromSlash(closure.EvidenceDir(story)))
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir && errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipDir
			}
			return err
		}
		if !d.IsDir() {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

type closeFlags struct {
	root, stage, story string
	built              bool
	s                  closure.Story
	cr                 *closureRecordStage // set when the stage closes on its ClosureRecord alone
	m5                 bool                // a harness:DSH-M5 stage (m5stage.go)
}

// closureRecordStage is an acceptance stage of a story the gate does not model as a
// closure.Story, which ready and close judge on its ClosureRecord table alone.
type closureRecordStage struct {
	heading string
	ready   func(*closure.Record) []string
	close   func(*closure.Record) (string, []string)
}

// closureRecordStages are those stages, by story (harness:DSH-M4 implementation-plan
// Stage 10.5): DH-S-48 closes only when every required row of its ClosureRecord
// passed on a real run (closure.S48Ready; M4-DOD-3, M4-SL-3).
var closureRecordStages = map[string]map[string]closureRecordStage{
	"harness:DSH-M4": {
		acceptance.S48Stage: {heading: closure.S48ClosureHeading, ready: closure.S48Ready, close: closure.S48Close},
	},
}

func parseCloseFlags(name string, args []string, stderr io.Writer) (closeFlags, bool) {
	var f closeFlags
	root, ok := subcommandFlags(name, args, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&f.stage, "stage", "", "the stage to check, e.g. DH-S-16")
		fs.StringVar(&f.story, "story", closure.DefaultStory, "the story whose evidence/<stage>.md is read")
		fs.BoolVar(&f.built, "built", false, "a build-stage close: steps, manual checks, owner defaults and guarded rows")
	})
	if !ok {
		return f, false
	}
	f.root = root
	if _, ok := acceptance.StageNumber(f.stage); !ok {
		fmt.Fprintf(stderr, "harness-gate %s: --stage %q is not a stage ID (DH-S-n)\n", name, f.stage)
		return f, false
	}
	story := strings.TrimSpace(f.story)
	if story == closure.M5Story {
		if !slices.Contains(closure.M5Stages, f.stage) {
			fmt.Fprintf(stderr, "harness-gate %s: %s is not a stage of %s (DH-S-49..DH-S-59)\n", name, f.stage, story)
			return f, false
		}
		if p := closure.M5ModeProblem(f.stage, f.built); p != "" {
			fmt.Fprintf(stderr, "harness-gate %s: %s\n", name, p)
			return f, false
		}
		f.story, f.m5 = story, true
		return f, true
	}
	if stages, ok := closureRecordStages[story]; ok {
		cr, ok := stages[f.stage]
		switch {
		case !ok:
			fmt.Fprintf(stderr, "harness-gate %s: %s of %s has no closure check here (closes: %s)\n", name, f.stage, story, strings.Join(slices.Sorted(maps.Keys(stages)), ", "))
			return f, false
		case f.built:
			fmt.Fprintf(stderr, "harness-gate %s: %s is an acceptance stage of %s: it closes on its ClosureRecord, without --built\n", name, f.stage, story)
			return f, false
		}
		f.story, f.cr = story, &cr
		return f, true
	}
	s, known := closure.Stories[story]
	if !known {
		fmt.Fprintf(stderr, "harness-gate %s: unknown story %q\n", name, f.story)
		return f, false
	}
	if p := s.ModeProblem(f.stage, f.built); p != "" {
		fmt.Fprintf(stderr, "harness-gate %s: %s\n", name, p)
		return f, false
	}
	f.s = s
	return f, true
}

// mode names the kind of close in the output.
func (f closeFlags) mode() string {
	if f.built {
		return "built"
	}
	return "acceptance"
}

// runReady is "harness-gate ready" (implementation-plan Stage 1.1 step 1).
func runReady(args []string, stdout, stderr io.Writer) int {
	f, ok := parseCloseFlags("ready", args, stderr)
	if !ok {
		return 2
	}
	head := fmt.Sprintf("harness-gate ready: %s (%s, %s)", f.stage, closure.RecordPath(f.story, f.stage), f.mode())
	if f.m5 {
		return runM5Ready(f, head, stdout, stderr)
	}
	if f.cr != nil {
		rec, err := readClosureRecordAt(f)
		if err != nil {
			printBlockers(stdout, head+": NOT READY", []string{err.Error()})
			return 1
		}
		if blockers := f.cr.ready(rec); len(blockers) > 0 {
			printBlockers(stdout, head+": NOT READY", blockers)
			return 1
		}
		fmt.Fprintf(stdout, "%s: ready; the status line is not read (it reads %s)\n", head, rec.Status)
		return 0
	}
	if blockers, code := entryBlockers("ready", f.root, f.story, stderr); code != 0 {
		return code
	} else if len(blockers) > 0 {
		printBlockers(stdout, head+": NOT READY", blockers)
		return 1
	}
	x, code := readIndexFor("ready", f.root, stderr)
	if x == nil {
		return code
	}
	rec, err := readRecordAt(f)
	if err != nil {
		printBlockers(stdout, head+": NOT READY", []string{err.Error()})
		return 1
	}
	if blockers := f.s.ReadyAfter(x, f.stage, rec, f.built, f.reader()); len(blockers) > 0 {
		printBlockers(stdout, head+": NOT READY", blockers)
		return 1
	}
	fmt.Fprintf(stdout, "%s: ready; the status line is not read (it reads %s)\n", head, rec.Status)
	return 0
}

// runClose is "harness-gate close" (implementation-plan Stage 1.1 step 3).
func runClose(args []string, stdout, stderr io.Writer) int {
	f, ok := parseCloseFlags("close", args, stderr)
	if !ok {
		return 2
	}
	head := fmt.Sprintf("harness-gate close: %s (%s, %s)", f.stage, closure.RecordPath(f.story, f.stage), f.mode())
	if f.m5 {
		return runM5Close(f, head, stdout, stderr)
	}
	if f.cr != nil {
		rec, err := readClosureRecordAt(f)
		if err != nil {
			printBlockers(stdout, head+": REFUSED "+recordUnreadable, []string{err.Error()})
			return 1
		}
		if refusal, blockers := f.cr.close(rec); refusal != "" {
			printBlockers(stdout, head+": REFUSED "+refusal, blockers)
			return 1
		}
		fmt.Fprintf(stdout, "%s: closed; every required ClosureRecord row passed and the status line reads %q\n", head, rec.StatusValue)
		return 0
	}
	if blockers, code := entryBlockers("close", f.root, f.story, stderr); code != 0 {
		return code
	} else if len(blockers) > 0 {
		printBlockers(stdout, head+": REFUSED "+entryUnmet, blockers)
		return 1
	}
	x, code := readIndexFor("close", f.root, stderr)
	if x == nil {
		return code
	}
	rec, err := readRecordAt(f)
	if err != nil {
		printBlockers(stdout, head+": REFUSED "+recordUnreadable, []string{err.Error()})
		return 1
	}
	if refusal, blockers := f.s.CloseAfter(x, f.stage, rec, f.built, f.reader()); refusal != "" {
		printBlockers(stdout, head+": REFUSED "+refusal, blockers)
		return 1
	}
	fmt.Fprintf(stdout, "%s: closed; every ready condition holds and the status line reads %q\n", head, rec.StatusValue)
	return 0
}

// runRecords is "harness-gate records": the shape of every stage record of the story
// and of its closure record (e2e-scenarios.md Phase 1, "Records and index skeleton").
func runRecords(args []string, stdout, stderr io.Writer) int {
	var story string
	root, ok := subcommandFlags("records", args, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&story, "story", closure.DefaultStory, "the story whose evidence records are checked")
	})
	if !ok {
		return 2
	}
	if strings.TrimSpace(story) == closure.M5Story {
		return runM5Records(root, stdout, stderr)
	}
	s, known := closure.Stories[story]
	if !known {
		fmt.Fprintf(stderr, "harness-gate records: unknown story %q\n", story)
		return 2
	}
	if blockers, code := entryBlockers("records", root, story, stderr); code != 0 {
		return code
	} else if len(blockers) > 0 {
		printBlockers(stdout, "harness-gate records: "+story+": FAILED", blockers)
		return 1
	}
	x, code := readIndexFor("records", root, stderr)
	if x == nil {
		return code
	}
	abs, _ := filepath.Abs(root)
	if problems := closure.CheckRecords(abs, s, x); len(problems) > 0 {
		printBlockers(stdout, "harness-gate records: "+story+": FAILED", problems)
		return 1
	}
	fmt.Fprintf(stdout, "harness-gate records: %s: %d stage records and %s hold their shape\n", story, len(s.Stages), closure.ClosureRecordPath(story))
	return 0
}

// runMilestone is "harness-gate milestone": the milestone predicate over the story's
// committed stage records (impl.md sec. 3.3; implementation-plan Stage 9.2). It exits 0
// when the closure record may declare the milestone reached, naming the built-through
// it advances to, and 1 naming each condition that refuses it.
func runMilestone(args []string, stdout, stderr io.Writer) int {
	var story string
	root, ok := subcommandFlags("milestone", args, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&story, "story", closure.DefaultStory, "the story whose milestone is checked")
	})
	if !ok {
		return 2
	}
	if strings.TrimSpace(story) == closure.M5Story {
		return runM5Milestone(root, stdout, stderr)
	}
	s, known := closure.Stories[story]
	if !known || s.Milestone.Name == "" {
		fmt.Fprintf(stderr, "harness-gate milestone: story %q has no milestone rule\n", story)
		return 2
	}
	x, code := readIndexFor("milestone", root, stderr)
	if x == nil {
		return code
	}
	abs, _ := filepath.Abs(root)
	records := map[string]*closure.Record{}
	var problems []string
	for _, stage := range s.Stages {
		rec, err := closure.ReadRecord(abs, s.ID, stage)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		records[stage] = rec
	}
	through, refused := s.Check(x, records)
	problems = append(problems, refused...)
	head := fmt.Sprintf("harness-gate milestone: %s %s", story, s.Milestone.Name)
	if len(problems) > 0 {
		printBlockers(stdout, head+": REFUSED", problems)
		return 1
	}
	fmt.Fprintf(stdout, "%s: reached; %s may read %q and built-through advances to %s\n", head, closure.ClosureRecordPath(story), s.Milestone.DeclarationPrefix()+" yes", through)
	return 0
}

func readIndexFor(name, root string, stderr io.Writer) (*acceptance.Index, int) {
	abs, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate %s: %v\n", name, err)
		return nil, 2
	}
	x, err := acceptance.ReadIndex(abs)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate %s: %v\n", name, err)
		return nil, 2
	}
	return x, 0
}

func readRecordAt(f closeFlags) (*closure.Record, error) {
	abs, err := filepath.Abs(f.root)
	if err != nil {
		return nil, err
	}
	return closure.ReadRecord(abs, f.story, f.stage)
}

// readClosureRecordAt reads the record of a closureRecordStage with its ClosureRecord
// table; the record's Path is relative to --root.
func readClosureRecordAt(f closeFlags) (*closure.Record, error) {
	abs, err := filepath.Abs(f.root)
	if err != nil {
		return nil, err
	}
	rel := closure.RecordPath(f.story, f.stage)
	r, err := os.Open(filepath.Join(abs, filepath.FromSlash(rel)))
	if err != nil {
		return nil, fmt.Errorf("no evidence record %s: %w", rel, err)
	}
	defer r.Close()
	return closure.ParseDocument(rel, r, f.cr.heading)
}

// reader reads the story's other stage records under --root, for the stages a record
// must follow built (closure.Obligations.BuiltAfter).
func (f closeFlags) reader() closure.RecordReader {
	return func(stage string) (*closure.Record, error) {
		abs, err := filepath.Abs(f.root)
		if err != nil {
			return nil, err
		}
		return closure.ReadRecord(abs, f.story, stage)
	}
}

func printBlockers(w io.Writer, head string, blockers []string) {
	noun := "blockers"
	if len(blockers) == 1 {
		noun = "blocker"
	}
	fmt.Fprintf(w, "%s, %d %s:\n", head, len(blockers), noun)
	for _, b := range blockers {
		fmt.Fprintf(w, "  - %s\n", b)
	}
}
