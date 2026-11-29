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
	out = append(out, e.closureProblems(in.Closure)...)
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
		rec, err := readDocument(root, RecordPath(e.Prior, stage))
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
	fmt.Fprintf(&b, "%s .. %s read closed, %s lists all %d deliverables",
		e.PriorStages[0], e.PriorStages[len(e.PriorStages)-1], ClosureRecordPath(e.Prior), len(e.Deliverables))
	if m := Stories[e.Prior].Milestone; e.PriorMilestone {
		fmt.Fprintf(&b, ", the %s milestone holds and the closure record reads %q", m.Name, m.DeclarationPrefix()+" yes")
	}
	fmt.Fprintf(&b, ", built-through is at least %s", e.BuiltThrough)
	return b.String()
}
