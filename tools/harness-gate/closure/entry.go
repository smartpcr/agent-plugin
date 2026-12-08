package closure

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// Entry is the entry condition of a story whose first scenario run and first stage
// closure wait for an earlier story to close (M2-DEC-1 as amended by M1 gap-closure
// step 12.1.9; implementation-plan Stage 1.2): every stage record of the prior story
// reads closed, the prior story's closure record lists each of its deliverables as
// done or built with a reason, and built-through has reached the prior story's last
// stage.
//
// Closed status lines and a complete deliverable table are necessary but not
// sufficient for a prior story that has a milestone (M3-DEC-1; implementation-plan
// Stage 1.3): Requires names the entries that must pass first (the prior story's own
// entry), and PriorMilestone also requires the prior story's milestone predicate
// (Story.Check) to hold and its closure record to declare the milestone reached. Both
// are zero in the harness:DSH-M2 entry, whose behaviour they leave unchanged.
type Entry struct {
	Story          string   // the story that is entered
	Prior          string   // the story that must be closed first
	PriorStages    []string // the prior story's stages, each with an evidence record
	BuiltThrough   string   // the least built-through of the acceptance index
	Deliverables   []string // every deliverable the prior closure record must list
	Requires       []string // the entries (by story entered) that must themselves pass first
	PriorMilestone bool     // the prior story's milestone must be met and declared reached
	// ClosesOn, when set, is the prior stage whose ClosureRecord closes the prior story
	// (harness:DSH-M4: DH-S-48, S48Ready; M4-DOD-3). It replaces the closure record
	// closure.md, which such a story does not keep; an empty BuiltThrough is not checked.
	ClosesOn string
}

// Entries are the entry conditions the gate knows, by the story entered.
var Entries = map[string]Entry{
	"harness:DSH-M2": {
		Story:        "harness:DSH-M2",
		Prior:        "harness:DSH-M1",
		PriorStages:  []string{"DH-S-1", "DH-S-2", "DH-S-3", "DH-S-4", "DH-S-5", "DH-S-6", "DH-S-7", "DH-S-8", "DH-S-9", "DH-S-10", "DH-S-11"},
		BuiltThrough: "DH-S-11",
		Deliverables: m1Deliverables,
	},
	// M3-DEC-1; harness:DSH-M3 tech-spec sec. 3.1 table (b), first row: "M2 closed:
	// DH-S-17, DH-S-18 closed; 16.8 guarded batch passed (needs M1 closed)".
	"harness:DSH-M3": {
		Story:          "harness:DSH-M3",
		Prior:          "harness:DSH-M2",
		PriorStages:    []string{"DH-S-12", "DH-S-13", "DH-S-14", "DH-S-15", "DH-S-16", "DH-S-17", "DH-S-18"},
		BuiltThrough:   "DH-S-18",
		Deliverables:   m2DeliverableOrder,
		Requires:       []string{"harness:DSH-M2"},
		PriorMilestone: true,
	},
	// D-M5-1 (C238): harness:DSH-M5 builds and gate rows start while M4 is open; its
	// counted guarded batches, stage closures and DH-S-58 runs wait for M4 closed, which
	// is DH-S-48 closed on a ClosureRecord that passes S48Ready. Per stage,
	// CheckM5StageEntryAt applies the same condition with the stage's entry line.
	M5Story: {
		Story:       M5Story,
		Prior:       "harness:DSH-M4",
		PriorStages: []string{acceptance.S48Stage},
		ClosesOn:    acceptance.S48Stage,
	},
}

// m2DeliverableOrder are the 35 keys of m2Deliverables in harness:DSH-M2 tech-spec
// sec. 3.2 order.
var m2DeliverableOrder = []string{
	"DH-D-VIEW-10", "DH-D-FS-4", "DH-D-SANDBOX-1", "DH-D-HUMAN-4", "DH-D-FS-6",
	"DH-D-SANDBOX-2", "DH-D-SANDBOX-3", "DH-D-SANDBOX-4", "DH-D-EXEC-3", "DH-D-EXEC-4",
	"DH-D-EXEC-8", "DH-D-EXEC-9", "DH-D-CONTEXT-2", "DH-D-BUNDLE-1", "DH-D-BUNDLE-2",
	"DH-D-BUNDLE-4", "DH-D-BUNDLE-5", "DH-D-BUNDLE-6", "DH-D-HOST-1", "DH-D-HOST-2",
	"DH-D-HOST-3", "DH-D-API-1", "DH-D-SDK-3", "DH-D-SDK-4", "DH-D-SDK-5",
	"DH-D-SDK-6", "DH-D-BUNDLE-3", "DH-D-CLI-2", "DH-D-CLI-4", "DH-D-CLI-5",
	"DH-D-CLI-9", "DH-D-SDK-8", "DH-D-UTIL-7", "DH-D-UTIL-8", "DH-D-VIEW-4",
}

// m1Deliverables are the 99 deliverables of impl.md steps 1.1 to 11.7, in step order:
// each step's first DH-D link, whether it builds the deliverable or a part of it.
var m1Deliverables = []string{
	"DH-D-TOOLCHAIN-1", "DH-D-TOOLCHAIN-2", "DH-D-TOOLCHAIN-3", "DH-D-TOOLCHAIN-4", "DH-D-TOOLCHAIN-5",
	"DH-D-CORDIS-1", "DH-D-CORDIS-2", "DH-D-CORDIS-3", "DH-D-CORDIS-4", "DH-D-CORDIS-7", "DH-D-CORDIS-5",
	"DH-D-CORDIS-8", "DH-D-CORDIS-9",
	"DH-D-LOADER-1", "DH-D-LOADER-3", "DH-D-LOADER-4", "DH-D-LOADER-6", "DH-D-LOADER-7", "DH-D-LOADER-10",
	"DH-D-LOADER-8", "DH-D-LOADER-11", "DH-D-LOADER-13",
	"DH-D-SDK-1", "DH-D-UTIL-1", "DH-D-SDK-2", "DH-D-UTIL-4", "DH-D-LLM-11", "DH-D-FS-1", "DH-D-FS-2",
	"DH-D-FS-3", "DH-D-UTIL-3", "DH-D-LOADER-2", "DH-D-BOOT-4", "DH-D-LOADER-5", "DH-D-LOADER-12",
	"DH-D-BOOT-1", "DH-D-SESSION-1", "DH-D-SESSION-8", "DH-D-STORE-1", "DH-D-STORE-5", "DH-D-SESSION-2",
	"DH-D-SESSION-3", "DH-D-SESSION-4", "DH-D-SESSION-5", "DH-D-LLM-1", "DH-D-AGENT-1", "DH-D-AGENT-4",
	"DH-D-HUMAN-1", "DH-D-VIEW-1",
	"DH-D-UTIL-5", "DH-D-EXEC-1", "DH-D-EXEC-2", "DH-D-BOOT-2", "DH-D-STORAGE-2", "DH-D-HUMAN-7",
	"DH-D-BOOT-3", "DH-D-CLI-1", "DH-D-CLI-3", "DH-D-HOST-7", "DH-D-BOOT-5", "DH-D-BOOT-6", "DH-D-BOOT-7",
	"DH-D-STORAGE-8", "DH-D-HOST-4", "DH-D-UTIL-2", "DH-D-UTIL-6",
	"DH-D-STORE-2", "DH-D-STORE-3", "DH-D-STORE-4", "DH-D-STORE-7", "DH-D-STORE-8", "DH-D-STORE-6",
	"DH-D-STORAGE-1", "DH-D-VIEW-2", "DH-D-VIEW-3", "DH-D-STORAGE-7", "DH-D-VIEW-5", "DH-D-STORAGE-5",
	"DH-D-STORAGE-3",
	"DH-D-LLM-2", "DH-D-LLM-3", "DH-D-LLM-6",
	"DH-D-TOOLS-1", "DH-D-TOOLS-5", "DH-D-HUMAN-2", "DH-D-TOOLS-2", "DH-D-TOOLS-3", "DH-D-STORAGE-6",
	"DH-D-AGENT-2", "DH-D-HUMAN-5", "DH-D-HUMAN-6", "DH-D-HUMAN-3",
	"DH-D-AGENT-7", "DH-D-AGENT-10", "DH-D-AGENT-3", "DH-D-AGENT-5", "DH-D-AGENT-6", "DH-D-SUBAGENT-1",
	"DH-D-CONTEXT-1",
}

// EntryStates are the states of a prior deliverable in its closure record: done, or
// built and not done, which must give its reason (the scenario and stage that finish
// it, or the item that holds it open).
var EntryStates = []string{"done", "built"}

// EntryInputs is what Entry.Check reads: the prior story's stage records (a stage
// absent from Records has none), its closure record (nil when there is none) and the
// acceptance index's built-through (IndexMissing when there is no index). For an entry
// with Requires, Required holds each required entry's inputs; for one with
// PriorMilestone, Index is the acceptance index the prior milestone is judged against
// (nil when there is none) and ClosureSource the closure record's bytes, whose
// declaration line is read.
type EntryInputs struct {
	Records       map[string]*Record
	Closure       *Record
	BuiltThrough  string
	IndexMissing  bool
	Required      map[string]EntryInputs
	Index         *acceptance.Index
	ClosureSource []byte
}

// Check returns every unmet entry condition, in a fixed order: each required entry's
// conditions (prefixed "<story> entry: "), each stage record that does not read closed,
// then the closure record, then (PriorMilestone) the prior milestone predicate and the
// closure record's declaration, then built-through. No condition means the story may
// be entered.
func (e Entry) Check(in EntryInputs) []string {
	var out []string
	for _, r := range e.Requires {
		req, known := Entries[r]
		if !known {
			out = append(out, fmt.Sprintf("%s entry: the gate knows no such entry condition", r))
			continue
		}
		for _, c := range req.Check(in.Required[r]) {
			out = append(out, r+" entry: "+c)
		}
	}
	for _, stage := range e.PriorStages {
		rel := RecordPath(e.Prior, stage)
		rec := in.Records[stage]
		switch {
		case rec == nil:
			out = append(out, fmt.Sprintf("%s: no evidence record %s", stage, rel))
		case rec.Status == StatusMissing:
			out = append(out, fmt.Sprintf("%s: %s has no %q line; want closed", stage, rel, statusPrefix))
		case rec.Status != StatusClosed:
			out = append(out, fmt.Sprintf("%s: %s reads %q; want closed", stage, rel, statusPrefix+" "+rec.StatusValue))
		}
	}
	if e.ClosesOn != "" {
		out = append(out, e.closesOnProblems(in.Records[e.ClosesOn])...)
	} else {
		out = append(out, e.closureProblems(in.Closure)...)
	}
	if e.BuiltThrough == "" {
		return out
	}
	want, _ := acceptance.StageNumber(e.BuiltThrough)
	got, gotOK := acceptance.StageNumber(in.BuiltThrough)
	builtThroughMet := !in.IndexMissing && gotOK && got >= want
	if e.PriorMilestone {
		out = append(out, e.milestoneProblems(in, builtThroughMet)...)
	}
	if in.IndexMissing {
		out = append(out, fmt.Sprintf("no acceptance index %s: built-through cannot be read; want %s or later", acceptance.IndexPath, e.BuiltThrough))
	} else if !builtThroughMet {
		out = append(out, fmt.Sprintf("built-through in %s reads %s; want %s or later", acceptance.IndexPath, in.BuiltThrough, e.BuiltThrough))
	}
	return out
}

// milestoneProblems are the prior milestone's conditions: Stories[Prior].Check over the
// prior stage records (each problem already reads "<milestone> refused: ..."), then the
// closure record's declaration, which must read "<milestone> reached: yes". A yes line's
// DeclarationProblems are reported only while the predicate and built-through hold:
// otherwise each would repeat a milestone or built-through condition already named.
func (e Entry) milestoneProblems(in EntryInputs, builtThroughMet bool) []string {
	s, known := Stories[e.Prior]
	if !known || s.Milestone.Name == "" {
		return []string{fmt.Sprintf("%s has no milestone rule", e.Prior)}
	}
	x := in.Index
	if x == nil {
		x = &acceptance.Index{}
	}
	records := in.Records
	if records == nil {
		records = map[string]*Record{}
	}
	_, out := s.Check(x, records)
	if in.Closure == nil {
		// The missing closure record is already a condition; it declares nothing.
		return out
	}
	rel := ClosureRecordPath(e.Prior)
	m := s.Milestone
	switch d := m.ReadDeclaration(in.ClosureSource); {
	case d.Count == 1 && d.Value == "no":
		out = append(out, fmt.Sprintf("%s:%d: reads %q; want %q", rel, d.Line, m.DeclarationPrefix()+" no", m.DeclarationPrefix()+" yes"))
	case d.Count == 1 && d.Value == "yes":
		if len(out) == 0 && builtThroughMet {
			out = append(out, s.DeclarationProblems(rel, in.ClosureSource, x, records)...)
		}
	default:
		out = append(out, s.DeclarationProblems(rel, in.ClosureSource, x, records)...)
	}
	return out
}

// closesOnProblems are the problems of the ClosureRecord of rec, the ClosesOn stage's
// record (S48Ready), when it reads closed; a record that is missing or not closed is
// already a PriorStages condition.
func (e Entry) closesOnProblems(rec *Record) []string {
	if rec == nil || rec.Status != StatusClosed {
		return nil
	}
	var out []string
	for _, b := range S48Ready(rec) {
		out = append(out, fmt.Sprintf("%s: reads closed, but its ClosureRecord does not pass close (M4-DOD-3): %s", RecordPath(e.Prior, e.ClosesOn), b))
	}
	return out
}

// closureProblems checks the prior closure record: a "## Deliverables" table with
// Deliverable, State and Reason, one row per prior deliverable, each done or built,
// and every built row with its reason. A table without a Reason column whose
// "Finishing stage or held-open item" column is present (the harness:DSH-M2 closure
// record's form, ClosureProblems) gives its reason there.
func (e Entry) closureProblems(rec *Record) []string {
	rel := ClosureRecordPath(e.Prior)
	if rec == nil {
		return []string{fmt.Sprintf("no %s closure record %s: it must list every %s deliverable as done or built with a reason", e.Prior, rel, e.Prior)}
	}
	var out []string
	add := func(format string, args ...any) { out = append(out, rel+": "+fmt.Sprintf(format, args...)) }
	d := rec.Extra[DeliverablesHeading]
	if d == nil || !d.Present {
		add("no %q section", DeliverablesHeading)
		return out
	}
	reason := "reason"
	if !d.Has(reason) && d.Has(finishingColumn) {
		reason = finishingColumn
	}
	for _, c := range []string{"deliverable", "state", reason} {
		if !d.Has(c) {
			add("%s has no %q column", DeliverablesHeading, c)
		}
	}
	seen := map[string]bool{}
	for _, r := range d.Rows {
		id := r.Get("deliverable")
		switch {
		case !deliverablePattern.MatchString(id):
			add("line %d: deliverable %q is not a deliverable ID (DH-D-<AREA>-<n>)", r.Line, id)
			continue
		case seen[id]:
			add("%s is listed twice", id)
		case !slices.Contains(e.Deliverables, id):
			add("%s is not a deliverable of %s", id, e.Prior)
		}
		seen[id] = true
		switch state := r.Get("state"); {
		case !slices.Contains(EntryStates, state):
			add("%s: state %q, want done or built (built, not done, with a reason)", id, state)
		case state == "built" && r.Get(reason) == "":
			add("%s reads built but gives no reason it is not done", id)
		}
	}
	for _, id := range e.Deliverables {
		if !seen[id] {
			add("deliverable %s has no row", id)
		}
	}
	return out
}

// finishingColumn is the harness:DSH-M2 closure record's column that names, for a row
// not done, the stage or held-open item that finishes it (ClosureProblems).
const finishingColumn = "finishing stage or held-open item"

// ReadEntryInputs reads e's inputs under root, and those of every entry it Requires. A
// missing record, closure record or acceptance index is left absent, for Check to name
// with every other unmet condition; an input that exists but cannot be read or parsed
// is returned as an error.
func ReadEntryInputs(root string, e Entry) (EntryInputs, error) {
	in := EntryInputs{Records: map[string]*Record{}}
	for _, r := range e.Requires {
		req, known := Entries[r]
		if !known {
			continue
		}
		rin, err := ReadEntryInputs(root, req)
		if err != nil {
			return in, err
		}
		if in.Required == nil {
			in.Required = map[string]EntryInputs{}
		}
		in.Required[r] = rin
	}
	for _, stage := range e.PriorStages {
		var extra []string
		if stage == e.ClosesOn {
			extra = append(extra, S32ClosureHeading)
		}
		rec, err := readDocument(root, RecordPath(e.Prior, stage), extra...)
		if err != nil {
			return in, err
		}
		if rec != nil {
			in.Records[stage] = rec
		}
	}
	rec, err := readDocument(root, ClosureRecordPath(e.Prior), DeliverablesHeading)
	if err != nil {
		return in, err
	}
	in.Closure = rec
	if rec != nil && e.PriorMilestone {
		rel := ClosureRecordPath(e.Prior)
		if in.ClosureSource, err = os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			return in, fmt.Errorf("%s: %w", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(acceptance.IndexPath))); errors.Is(err, fs.ErrNotExist) {
		in.IndexMissing = true
		return in, nil
	}
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		return in, err
	}
	in.BuiltThrough = x.BuiltThrough
	if e.PriorMilestone {
		in.Index = x
	}
	return in, nil
}

// readDocument parses the markdown file rel under root, or returns nil, nil when it
// does not exist.
func readDocument(root, rel string, extra ...string) (*Record, error) {
	f, err := os.Open(filepath.Join(root, filepath.FromSlash(rel)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	defer f.Close()
	return ParseDocument(rel, f, extra...)
}

// Summary is the pass line's description of what held.
func (e Entry) Summary() string {
	var b strings.Builder
	for _, r := range e.Requires {
		fmt.Fprintf(&b, "%s entry holds (%s is closed), ", r, Entries[r].Prior)
	}
	if e.ClosesOn != "" {
		fmt.Fprintf(&b, "%s reads closed on a ClosureRecord that passes close", RecordPath(e.Prior, e.ClosesOn))
		return b.String()
	}
	fmt.Fprintf(&b, "%s .. %s read closed, %s lists all %d deliverables",
		e.PriorStages[0], e.PriorStages[len(e.PriorStages)-1], ClosureRecordPath(e.Prior), len(e.Deliverables))
	if m := Stories[e.Prior].Milestone; e.PriorMilestone {
		fmt.Fprintf(&b, ", the %s milestone holds and the closure record reads %q", m.Name, m.DeclarationPrefix()+" yes")
	}
	fmt.Fprintf(&b, ", built-through is at least %s", e.BuiltThrough)
	return b.String()
}

// StageKind is what a stage of harness:DSH-M4 does when it starts: builds, runs a
// scored acceptance, or prepares a release.
type StageKind string

const (
	BuildStage      StageKind = "build"
	AcceptanceStage StageKind = "acceptance"
	ReleaseStage    StageKind = "release"
)

// StageEntry is the impl.md entry line of one stage: the stages that must be built,
// the guarded steps whose rows must have passed (a build stage is not built until
// they pass, impl.md sec. 7.4, so each names its stage as built), the stages whose
// ClosureRecord must read closed, and the stages one step alone needs.
type StageEntry struct {
	Stage     string
	Kind      StageKind
	Built     []string
	Guarded   []string
	Closed    []string
	StepNeeds map[string][]string
}

// StageState is what the entry check knows of one stage: built, closed (its
// ClosureRecord reads closed), the closure commit its status line cites ("closed at
// <sha>"; empty when it reads plain closed), and the steps still open.
type StageState struct {
	Built, Closed bool
	ClosedAt      string
	OpenSteps     []string
}

// d1Prior is the stage whose closure rule D-1 waits for (M4-C-1): step 22.12 of
// DH-S-22 is open at M4 entry (M4-I-1).
const d1Prior = "DH-S-22"

// D1Stages are the acceptance stages rule D-1 holds: no scored run of them while
// DH-S-22 has no closed ClosureRecord (M4-C-1).
var D1Stages = []string{"DH-S-32", "DH-S-39", "DH-S-48"}

func stages(ns ...int) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = fmt.Sprintf("DH-S-%d", n)
	}
	return out
}

// M4StageEntries are the entry lines of DH-S-23..DH-S-48 (impl.md, each stage's
// "Entry." paragraph; harness:DSH-M4 tech-spec sec. 3.1).
var M4StageEntries = map[string]StageEntry{
	"DH-S-23": {Stage: "DH-S-23", Kind: BuildStage, Built: stages(16, 7, 8, 9, 11, 14)},
	"DH-S-24": {Stage: "DH-S-24", Kind: BuildStage, Built: stages(23, 12, 13)},
	"DH-S-25": {Stage: "DH-S-25", Kind: BuildStage, Built: stages(23, 24, 13, 14)},
	"DH-S-26": {Stage: "DH-S-26", Kind: BuildStage, Built: stages(16, 10, 8)},
	"DH-S-27": {Stage: "DH-S-27", Kind: BuildStage, Built: stages(26, 13), StepNeeds: map[string][]string{"27.8": stages(21, 24)}},
	"DH-S-28": {Stage: "DH-S-28", Kind: BuildStage, Built: stages(27)},
	"DH-S-29": {Stage: "DH-S-29", Kind: BuildStage, Built: stages(23, 11, 14)},
	"DH-S-30": {Stage: "DH-S-30", Kind: BuildStage, Built: stages(29, 26, 8)},
	"DH-S-31": {Stage: "DH-S-31", Kind: BuildStage, Built: stages(26, 29, 13)},
	"DH-S-32": {Stage: "DH-S-32", Kind: AcceptanceStage, Built: stages(23, 24, 25, 26, 29, 30, 31),
		Guarded: []string{"23.14", "30.8"}, Closed: stages(17, 18, 22)},
	"DH-S-33": {Stage: "DH-S-33", Kind: BuildStage, Built: stages(23, 13, 10)},
	"DH-S-34": {Stage: "DH-S-34", Kind: BuildStage, Built: stages(33, 25, 23)},
	"DH-S-35": {Stage: "DH-S-35", Kind: BuildStage, Built: stages(34, 33, 23)},
	"DH-S-36": {Stage: "DH-S-36", Kind: BuildStage, Built: stages(25, 23, 13)},
	"DH-S-37": {Stage: "DH-S-37", Kind: BuildStage, Built: stages(33, 15, 16, 26)},
	"DH-S-38": {Stage: "DH-S-38", Kind: BuildStage, Built: stages(34, 28), StepNeeds: map[string][]string{"38.4": stages(21)}},
	"DH-S-39": {Stage: "DH-S-39", Kind: AcceptanceStage, Built: stages(27, 28, 33, 34, 35, 36, 37, 38),
		Guarded: []string{"27.8", "27.9", "28.3", "34.9", "35.7", "38.4"}, Closed: stages(22, 32)},
	"DH-S-40": {Stage: "DH-S-40", Kind: BuildStage, Built: stages(26, 27, 19, 20)},
	"DH-S-41": {Stage: "DH-S-41", Kind: BuildStage, Built: stages(40, 25, 30, 33, 35, 24, 21)},
	"DH-S-42": {Stage: "DH-S-42", Kind: BuildStage, Built: stages(40, 41, 36, 23)},
	"DH-S-43": {Stage: "DH-S-43", Kind: BuildStage, Built: stages(40, 41, 42, 34, 33, 25)},
	"DH-S-44": {Stage: "DH-S-44", Kind: BuildStage, Built: stages(41, 42, 29, 30, 31, 24)},
	"DH-S-45": {Stage: "DH-S-45", Kind: BuildStage, Built: stages(21, 23, 43)},
	"DH-S-46": {Stage: "DH-S-46", Kind: ReleaseStage, Built: stages(45), Closed: stages(39)},
	"DH-S-47": {Stage: "DH-S-47", Kind: ReleaseStage, Built: stages(46), Closed: stages(32, 39)},
	// impl.md links DH-S-46 and DH-S-47; DH-S-48 pairs with the build stages DH-S-40..DH-S-46
	// and runs their browser scenarios, so each of DH-S-40..DH-S-47 must be built
	// (implementation-plan Stage 10.1).
	"DH-S-48": {Stage: "DH-S-48", Kind: AcceptanceStage, Built: stages(40, 41, 42, 43, 44, 45, 46, 47),
		Guarded: []string{"42.8", "43.9", "46.7"}, Closed: stages(39)},
}

// guardedStage is the stage of a guarded step "n.m": DH-S-n.
func guardedStage(step string) string {
	n, _, _ := strings.Cut(step, ".")
	return "DH-S-" + n
}

// CheckStageEntry reports why stage may not start, nothing when it may: a scored
// run (an acceptance whose rows count) or a build start, and step when one step is
// started on its own (for example 27.8, which also needs DH-S-21 and DH-S-24).
// states holds what is known of each stage; a stage it lacks is neither built nor
// closed. A scored run of DH-S-32, DH-S-39 or DH-S-48 is refused while DH-S-22 has
// no closed ClosureRecord, naming its open steps (D-1, M4-C-1, M4-I-1).
func CheckStageEntry(stage string, states map[string]StageState, scored bool, step string) ([]string, error) {
	e, ok := M4StageEntries[stage]
	if !ok {
		return nil, fmt.Errorf("%s has no harness:DSH-M4 entry line (DH-S-23..DH-S-48)", stage)
	}
	var out []string
	built := slices.Clone(e.Built)
	guarded := map[string][]string{}
	for _, g := range e.Guarded {
		s := guardedStage(g)
		if !slices.Contains(built, s) {
			built = append(built, s)
		}
		guarded[s] = append(guarded[s], g)
	}
	if step != "" {
		built = append(built, e.StepNeeds[step]...)
	}
	for _, s := range built {
		if states[s].Built {
			continue
		}
		msg := fmt.Sprintf("%s: entry needs %s built; it is not", stage, s)
		if g := guarded[s]; len(g) > 0 {
			msg += " (the guarded rows of step " + strings.Join(g, ", step ") + " have not passed)"
		}
		out = append(out, msg)
	}
	d1 := scored && slices.Contains(D1Stages, stage)
	for _, s := range e.Closed {
		if states[s].Closed || (d1 && s == d1Prior) {
			continue
		}
		// A built stage is not closed: only its closed ClosureRecord admits the run.
		state := "it is not"
		if states[s].Built {
			state = "it is built, not closed (no closed ClosureRecord)"
		}
		out = append(out, fmt.Sprintf("%s: entry needs %s closed; %s%s", stage, s, state, openSteps(states[s])))
	}
	if d1 && !states[d1Prior].Closed {
		out = append(out, fmt.Sprintf("%s: a scored run is refused while %s has no closed ClosureRecord%s (D-1, M4-C-1, M4-I-1)", stage, d1Prior, openSteps(states[d1Prior])))
	}
	if slices.Contains(CitedClosureStages, stage) {
		for _, s := range citedPrereqs(e, stage) {
			if st := states[s]; st.Closed && st.ClosedAt == "" {
				out = append(out, fmt.Sprintf("%s: entry needs %s's closure commit cited; its record reads closed with no commit (want \"Closure status: closed at <sha>\", tech-spec sec. 3.1)", stage, s))
			}
		}
	}
	return out, nil
}

// CitedClosureStages are the stages whose entry confirmation cites the closure commit
// of each closed prerequisite from its ClosureRecord (implementation-plan Stage 5.1,
// tech-spec sec. 3.1): a prerequisite whose record reads plain "closed" refuses the
// run. Other stages keep the plain closed status convention.
var CitedClosureStages = []string{"DH-S-32"}

// citedPrereqs are the closed prerequisites of stage, DH-S-22 included for a D-1 stage.
func citedPrereqs(e StageEntry, stage string) []string {
	need := slices.Clone(e.Closed)
	if slices.Contains(D1Stages, stage) && !slices.Contains(need, d1Prior) {
		need = append(need, d1Prior)
	}
	return need
}

// ClosureCitations are the closure lines of stage's closed prerequisites, DH-S-22
// included for a D-1 stage, each citing the closure commit of its ClosureRecord
// (tech-spec sec. 3.1, M4-C-1): "DH-S-17 closed at <sha>", or "DH-S-17 closed (its
// record cites no closure commit)". An acceptance record copies them as the
// confirmation of its entry.
func ClosureCitations(stage string, states map[string]StageState) []string {
	var out []string
	for _, s := range citedPrereqs(M4StageEntries[stage], stage) {
		st := states[s]
		switch {
		case !st.Closed:
			continue
		case st.ClosedAt != "":
			out = append(out, s+" closed at "+st.ClosedAt)
		default:
			out = append(out, s+" closed (its record cites no closure commit)")
		}
	}
	return out
}

func openSteps(s StageState) string {
	if len(s.OpenSteps) == 0 {
		return ""
	}
	return " (open: step " + strings.Join(s.OpenSteps, ", step ") + ")"
}

// StageStory is the story whose evidence directory holds stage's record: DH-S-1..11
// harness:DSH-M1, 12..18 harness:DSH-M2, 19..22 harness:DSH-M3, 23..48 harness:DSH-M4,
// 49..59 harness:DSH-M5.
func StageStory(stage string) (string, bool) {
	n, ok := acceptance.StageNumber(stage)
	switch {
	case !ok || n < 1 || n > 59:
		return "", false
	case n <= 11:
		return "harness:DSH-M1", true
	case n <= 18:
		return "harness:DSH-M2", true
	case n <= 22:
		return "harness:DSH-M3", true
	case n <= 48:
		return "harness:DSH-M4", true
	}
	return M5Story, true
}

// StageEntryNeeds are the stages whose state CheckStageEntry reads for stage (and
// step): its built, guarded and closed stages, the step's own, and DH-S-22 for D-1.
func StageEntryNeeds(stage, step string) []string {
	e := M4StageEntries[stage]
	need := slices.Concat(e.Built, e.Closed, e.StepNeeds[step])
	for _, g := range e.Guarded {
		need = append(need, guardedStage(g))
	}
	if slices.Contains(D1Stages, stage) {
		need = append(need, d1Prior)
	}
	slices.Sort(need)
	return slices.Compact(need)
}

// ReadStageStates derives the StageState of each stage from the evidence records
// under root and the acceptance index x (M4-C-1):
//   - closed when its record's status line reads closed (for DH-S-32, DH-S-39 and
//     DH-S-48, and its ClosureRecord passes S32Ready, S39Ready or S48Ready; for an M5
//     stage, and close accepts its record, M5Close; a closed DH-S-39 whose
//     step 39.20 a later commit reopens (M4-C-12, S39Reopens) is not closed and
//     lists that step open);
//   - built when closed, when built-through has reached it, or when its story is
//     known to the gate, it is a build stage, and its record passes ready --built (an
//     M5 stage: M5BuiltBlockers, its steps, manual checks and owner defaults only);
//   - open steps from its story's obligations (Obligations.OpenSteps). A missing
//     record owes every row, so its open steps are those of an empty record.
//
// A missing record is no error (the stage is neither built nor closed); an
// unreadable one is.
func ReadStageStates(root string, x *acceptance.Index, stages []string) (map[string]StageState, error) {
	through, _ := acceptance.StageNumber(x.BuiltThrough)
	out := map[string]StageState{}
	var s48 StageState
	s48Read := false
	for _, stage := range stages {
		story, ok := StageStory(stage)
		if !ok {
			return nil, fmt.Errorf("%s is not a stage of harness:DSH-M1..M5", stage)
		}
		var extra []string
		if stage == s32Stage || stage == acceptance.S39Stage || stage == acceptance.S48Stage {
			extra = append(extra, S32ClosureHeading)
		}
		rec, err := readDocument(root, RecordPath(story, stage), extra...)
		if err != nil {
			return nil, err
		}
		var st StageState
		n, _ := acceptance.StageNumber(stage)
		s, known := Stories[story]
		st.Closed = rec != nil && rec.Status == StatusClosed
		if st.Closed && stage == s32Stage {
			// DH-S-32 is closed only on its ClosureRecord of 17 real passes (M4-DOD-3,
			// M4-C-20); a status line alone does not admit DH-S-39 or DH-S-47.
			st.Closed = len(S32Ready(rec)) == 0
		}
		if st.Closed && stage == acceptance.S39Stage {
			// Likewise DH-S-39, on its ClosureRecord of every required row (M4-DOD-3).
			st.Closed = len(S39Ready(rec)) == 0
		}
		if st.Closed && stage == acceptance.S48Stage {
			// And DH-S-48, the M4 milestone, on its ClosureRecord (M4-DOD-3, M4-SL-3).
			st.Closed = len(S48Ready(rec)) == 0
		}
		if st.Closed && story == M5Story {
			// An M5 stage, DH-S-58 above all (DH-S-59's entry), is closed only when close
			// accepts its record (M5Close) while DH-S-48 is in its state; a status line
			// alone does not admit a later stage. The evidence lint is applied by
			// CheckM5StageEntryAt, which has it.
			if !s48Read {
				if s48, err = ReadS48State(root, x); err != nil {
					return nil, err
				}
				s48Read = true
			}
			built, _ := M5Built(stage)
			refusal, _ := M5Close(x, stage, rec, built, s48)
			st.Closed = refusal == ""
		}
		if st.Closed {
			st.ClosedAt, _ = strings.CutPrefix(rec.StatusValue, "closed at ")
			if st.ClosedAt == "closed" {
				st.ClosedAt = ""
			}
		}
		var reopened []string
		if st.Closed && stage == acceptance.S39Stage {
			// A later change to the Python client, the wheel tool or the binary lookup
			// after the 39.20 runs' commits reopens step 39.20 (M4-C-12): DH-S-39 is not
			// closed until those runs are recorded again at a later commit.
			if reopened, err = s39Reopened(root, st.ClosedAt, rec); err != nil {
				return nil, err
			}
			if len(reopened) > 0 {
				st.Closed, st.ClosedAt = false, ""
			}
		}
		st.Built = st.Closed || n <= through
		switch b, _ := s.Built(stage); {
		case st.Built || !known || !b || rec == nil:
		case story == M5Story:
			// Built never waits for a guarded or DH-S-58 scenario (tech-spec sec. 0.2).
			st.Built = len(M5BuiltBlockers(stage, rec)) == 0
		default:
			st.Built = len(s.Ready(x, stage, rec, true)) == 0
		}
		if !st.Closed && known {
			if rec == nil {
				rec = &Record{}
			}
			entry, _ := x.Stage(stage)
			st.OpenSteps = s.Obligations[stage].OpenSteps(entry, rec)
		}
		st.OpenSteps = append(st.OpenSteps, reopened...)
		out[stage] = st
	}
	return out, nil
}

// CheckStageEntryAt is CheckStageEntry over the states ReadStageStates derives from
// the records under root and the acceptance index there.
func CheckStageEntryAt(root, stage string, scored bool, step string) ([]string, error) {
	if _, ok := M4StageEntries[stage]; !ok {
		return nil, fmt.Errorf("%s has no harness:DSH-M4 entry line (DH-S-23..DH-S-48)", stage)
	}
	if e := M4StageEntries[stage]; step != "" && guardedStage(step) != stage {
		return nil, fmt.Errorf("step %q is not a step of %s", step, e.Stage)
	}
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		return nil, err
	}
	states, err := ReadStageStates(root, x, StageEntryNeeds(stage, step))
	if err != nil {
		return nil, err
	}
	return CheckStageEntry(stage, states, scored, step)
}
