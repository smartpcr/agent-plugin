package closure

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

var m2Entry = Entries["harness:DSH-M2"]

func entryRecord(t *testing.T, stage, status string) *Record {
	t.Helper()
	src := fmt.Sprintf("# %s evidence\n\nClosure status: %s\n\nHistory: the **Closure status: closed** of an old stage is prose, not the line.\n", stage, status)
	rec, err := ParseRecord(RecordPath("harness:DSH-M1", stage), strings.NewReader(src))
	if err != nil {
		t.Fatalf("ParseRecord: %v", err)
	}
	return rec
}

// m1ClosureRecord lists every M1 deliverable, the first done and the rest built with
// a reason, plus the extra rows given.
func m1ClosureRecord(t *testing.T, extra ...string) *Record {
	t.Helper()
	var b strings.Builder
	b.WriteString("# harness:DSH-M1 closure record\n\n## Deliverables\n\n| Deliverable | State | Reason |\n| --- | --- | --- |\n")
	for i, id := range m2Entry.Deliverables {
		if i == 0 {
			fmt.Fprintf(&b, "| %s | done | |\n", id)
			continue
		}
		fmt.Fprintf(&b, "| %s | built | done when its DH-E passes in DH-S-17 |\n", id)
	}
	for _, r := range extra {
		b.WriteString(r + "\n")
	}
	rec, err := ParseDocument(ClosureRecordPath("harness:DSH-M1"), strings.NewReader(b.String()), DeliverablesHeading)
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}
	return rec
}

func closedInputs(t *testing.T) EntryInputs {
	t.Helper()
	in := EntryInputs{Records: map[string]*Record{}, Closure: m1ClosureRecord(t), BuiltThrough: "DH-S-11"}
	for _, s := range m2Entry.PriorStages {
		in.Records[s] = entryRecord(t, s, "closed at 1a2b3c4")
	}
	return in
}

// Scenario "Entry refused while an M1 record is open" (implementation-plan Stage 1.2).
func TestEntryRefusedWhileAnM1RecordIsOpen(t *testing.T) {
	in := closedInputs(t)
	in.Records["DH-S-11"] = entryRecord(t, "DH-S-11", "open")
	got := m2Entry.Check(in)
	if len(got) != 1 || !strings.HasPrefix(got[0], "DH-S-11: ") || !strings.Contains(got[0], `"Closure status: open"`) {
		t.Fatalf("one open record: got %q, want one condition naming DH-S-11", got)
	}
	if got := m2Entry.Check(closedInputs(t)); len(got) != 0 {
		t.Fatalf("all eleven closed, a closure record and built-through DH-S-11: got %q, want a pass", got)
	}
}

func TestEntryNamesEachUnmetCondition(t *testing.T) {
	in := EntryInputs{Records: map[string]*Record{}, BuiltThrough: "DH-S-8"}
	for _, s := range m2Entry.PriorStages[:9] {
		in.Records[s] = entryRecord(t, s, "open")
	}
	missingLine, err := ParseRecord("x.md", strings.NewReader("# DH-S-10\n"))
	if err != nil {
		t.Fatal(err)
	}
	in.Records["DH-S-10"] = missingLine
	got := m2Entry.Check(in)
	if len(got) != 13 {
		t.Fatalf("got %d conditions, want 13 (nine open, one without a status line, one missing, the closure record, built-through):\n%s", len(got), strings.Join(got, "\n"))
	}
	for i, s := range m2Entry.PriorStages {
		if !strings.HasPrefix(got[i], s+": ") {
			t.Errorf("condition %d = %q, want it to name %s", i, got[i], s)
		}
	}
	for i, want := range []string{"has no \"Closure status:\" line", "no evidence record docs/stories/harness-DSH-M1/evidence/DH-S-11.md", "no harness:DSH-M1 closure record docs/stories/harness-DSH-M1/evidence/closure.md", "built-through in test/harness/acceptance-index.yaml reads DH-S-8; want DH-S-11 or later"} {
		if !strings.Contains(got[9+i], want) {
			t.Errorf("condition %d = %q, want it to contain %q", 9+i, got[9+i], want)
		}
	}
}

func TestEntryStatusLineMustReadClosed(t *testing.T) {
	for _, status := range []string{"closed at main", "done"} {
		in := closedInputs(t)
		in.Records["DH-S-3"] = entryRecord(t, "DH-S-3", status)
		if got := m2Entry.Check(in); len(got) != 1 || !strings.HasPrefix(got[0], "DH-S-3: ") {
			t.Errorf("status %q: got %q, want one condition naming DH-S-3", status, got)
		}
	}
}

func TestEntryBuiltThroughAtLeast(t *testing.T) {
	for bt, ok := range map[string]bool{"DH-S-10": false, "DH-S-11": true, "DH-S-12": true, "": false} {
		in := closedInputs(t)
		in.BuiltThrough = bt
		if got := m2Entry.Check(in); (len(got) == 0) != ok {
			t.Errorf("built-through %q: got %q, want pass=%v", bt, got, ok)
		}
	}
}

func TestEntryClosureRecordContent(t *testing.T) {
	cases := map[string]struct {
		rec  func(t *testing.T) *Record
		want []string
	}{
		"no deliverables table": {
			rec: func(t *testing.T) *Record {
				r, err := ParseDocument("c.md", strings.NewReader("# closure\n"), DeliverablesHeading)
				if err != nil {
					t.Fatal(err)
				}
				return r
			},
			want: []string{`no "## Deliverables" section`},
		},
		"bad rows": {
			rec: func(t *testing.T) *Record {
				return m1ClosureRecord(t,
					"| DH-D-TOOLCHAIN-1 | built | twice |",
					"| DH-D-VIEW-10 | done | |",
					"| DH-D-BOGUS | done | |",
					"| DH-D-CONTEXT-1 | open | |",
				)
			},
			want: []string{"DH-D-TOOLCHAIN-1 is listed twice", "DH-D-VIEW-10 is not a deliverable of harness:DSH-M1", `deliverable "DH-D-BOGUS" is not a deliverable ID`, `DH-D-CONTEXT-1: state "open"`},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			in := closedInputs(t)
			in.Closure = c.rec(t)
			got := strings.Join(m2Entry.Check(in), "\n")
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("want a condition containing %q; got:\n%s", w, got)
				}
			}
		})
	}
	t.Run("built without reason and missing rows", func(t *testing.T) {
		src := "## Deliverables\n\n| Deliverable | State |\n| --- | --- |\n| DH-D-TOOLCHAIN-1 | built |\n"
		rec, err := ParseDocument("c.md", strings.NewReader(src), DeliverablesHeading)
		if err != nil {
			t.Fatal(err)
		}
		in := closedInputs(t)
		in.Closure = rec
		got := m2Entry.Check(in)
		joined := strings.Join(got, "\n")
		for _, w := range []string{`has no "reason" column`, "DH-D-TOOLCHAIN-1 reads built but gives no reason", "deliverable DH-D-CONTEXT-1 has no row"} {
			if !strings.Contains(joined, w) {
				t.Errorf("want %q; got:\n%s", w, joined)
			}
		}
		if n := strings.Count(joined, "has no row"); n != len(m2Entry.Deliverables)-1 {
			t.Errorf("%d missing-row conditions, want %d", n, len(m2Entry.Deliverables)-1)
		}
	})
}

// The deliverable list is impl.md steps 1.1 to 11.7: each step's first DH-D link.
func TestM1DeliverablesMatchImpl(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "harness", "impl.md"))
	if err != nil {
		t.Skipf("impl.md not readable from the tools module: %v", err)
	}
	step := regexp.MustCompile(`^- \[[ x]\] \*\*([0-9]+)\.[0-9]+\*\*\s+(?:Part of )?\[?(DH-D-[A-Z0-9]+-[0-9]+)`)
	var want []string
	for _, line := range strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n") {
		m := step.FindStringSubmatch(line)
		if m == nil || len(m[1]) > 2 || (len(m[1]) == 2 && m[1] > "11") {
			continue
		}
		if !slices.Contains(want, m[2]) {
			want = append(want, m[2])
		}
	}
	if !slices.Equal(want, m2Entry.Deliverables) {
		t.Errorf("m1Deliverables differ from impl.md steps 1.1 to 11.7:\n got %q\nwant %q", m2Entry.Deliverables, want)
	}
	if len(want) != 99 {
		t.Errorf("impl.md steps 1.1 to 11.7 name %d deliverables, the M1 tech-spec 99", len(want))
	}
}

func TestEntryIndexMissingIsACondition(t *testing.T) {
	e := Entries["harness:DSH-M2"]
	got := e.Check(EntryInputs{Records: map[string]*Record{}, IndexMissing: true, BuiltThrough: "DH-S-11"})
	if len(got) != 13 || !strings.HasPrefix(got[12], "no acceptance index test/harness/acceptance-index.yaml") {
		t.Fatalf("want 13 conditions ending in the missing index, got %d:\n%s", len(got), strings.Join(got, "\n"))
	}
}

var m3Entry = Entries["harness:DSH-M3"]

// m2ClosedInputs are the M3 entry's inputs read from the committed tree
// testdata/entry/m3/m2_closed, where every condition is met; each case below then
// replaces one record or the declaration in memory with a string fixture.
func m2ClosedInputs(t *testing.T) EntryInputs {
	t.Helper()
	in, err := ReadEntryInputs(filepath.Join("..", "testdata", "entry", "m3", "m2_closed"), m3Entry)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// m2Record parses src, the committed M2 record of stage with old replaced by new.
func m2Record(t *testing.T, stage, old, new string) *Record {
	t.Helper()
	path := RecordPath("harness:DSH-M2", stage)
	src, err := os.ReadFile(filepath.Join("..", "testdata", "entry", "m3", "m2_closed", filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Replace(strings.ReplaceAll(string(src), "\r\n", "\n"), old, new, 1)
	if doc == string(src) {
		t.Fatalf("%s: %q not found", stage, old)
	}
	rec, err := ParseRecord(path, strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// Scenario "Entry refused while an M2 record is open" (implementation-plan Stage 1.3):
// DH-S-17 open is named; with every status line closed, each of an open M1 record,
// "M2 reached: no" and a DH-S-16 guarded row not run is named alone; all met is none.
func TestM3EntryNamesEachUnmetCondition(t *testing.T) {
	if got := m3Entry.Check(m2ClosedInputs(t)); len(got) != 0 {
		t.Fatalf("every condition met: got %q, want none", got)
	}
	s17Open := m2ClosedInputs(t)
	s17Open.Records["DH-S-17"] = m2Record(t, "DH-S-17", "Closure status: closed", "Closure status: open")
	m1Open := m2ClosedInputs(t)
	m1Open.Required["harness:DSH-M2"].Records["DH-S-4"] = entryRecord(t, "DH-S-4", "open")
	reachedNo := m2ClosedInputs(t)
	reachedNo.ClosureSource = []byte(strings.Replace(string(reachedNo.ClosureSource), "M2 reached: yes.", "M2 reached: no.", 1))
	notRun := m2ClosedInputs(t)
	notRun.Records["DH-S-16"] = m2Record(t, "DH-S-16", "| DH-E-FS-3 | Windows | guarded | required | scratch home | 0a1b2c3 | passed | run-dh-e-fs-3.txt |", "| DH-E-FS-3 | Windows | guarded | required |  |  | not run |  |")
	for _, tc := range []struct {
		name string
		in   EntryInputs
		want [][]string // each condition's parts, in the reported order
	}{
		// The status line and the milestone both name DH-S-17; the declaration's yes is
		// not repeated while the milestone fails.
		{"DH-S-17 open", s17Open, [][]string{{"DH-S-17: ", `"Closure status: open"`}, {"M2 refused", "DH-S-17 is not closed"}}},
		{"an M1 record open", m1Open, [][]string{{"harness:DSH-M2 entry: DH-S-4: ", `"Closure status: open"`}}},
		{"M2 reached: no", reachedNo, [][]string{{"closure.md:5: ", `reads "M2 reached: no"`, `want "M2 reached: yes"`}}},
		{"a guarded row not run", notRun, [][]string{{"M2 refused", "guarded scenarios of DH-S-16", "DH-E-FS-3 [Windows]", "not run"}}},
	} {
		got := m3Entry.Check(tc.in)
		if len(got) != len(tc.want) {
			t.Errorf("%s: got %d conditions %q, want %d", tc.name, len(got), got, len(tc.want))
			continue
		}
		for i, w := range tc.want {
			if !containsAll(got[i], w...) {
				t.Errorf("%s: condition %d = %q, want %q", tc.name, i, got[i], w)
			}
		}
	}
	low := m2ClosedInputs(t)
	low.BuiltThrough = "DH-S-17"
	if got := m3Entry.Check(low); len(got) != 1 || !strings.HasPrefix(got[0], "built-through in ") {
		t.Errorf("built-through DH-S-17: got %q, want the built-through condition alone", got)
	}
}

// The M3 entry's deliverables are the keys of m2Deliverables, each once.
func TestM3EntryDeliverablesAreTheM2Set(t *testing.T) {
	var keys []string
	for id := range m2Deliverables {
		keys = append(keys, id)
	}
	got := slices.Clone(m3Entry.Deliverables)
	slices.Sort(got)
	slices.Sort(keys)
	if !slices.Equal(got, keys) || len(got) != 35 {
		t.Errorf("M3 entry deliverables %q, want the 35 keys of m2Deliverables %q", m3Entry.Deliverables, keys)
	}
	if !slices.Equal(m3Entry.Requires, []string{"harness:DSH-M2"}) || !m3Entry.PriorMilestone || m2Entry.PriorMilestone || len(m2Entry.Requires) != 0 {
		t.Errorf("M3 entry must require harness:DSH-M2 and the prior milestone; the M2 entry neither")
	}
}

// m4States is an in-memory closure fixture: DH-S-1..DH-S-21 built and closed except
// DH-S-22, which is open with step 22.12 (M4-I-1).
func m4States() map[string]StageState {
	st := map[string]StageState{}
	for n := 1; n <= 21; n++ {
		st[fmt.Sprintf("DH-S-%d", n)] = StageState{Built: true, Closed: true, ClosedAt: "c0ffee1"}
	}
	st["DH-S-22"] = StageState{OpenSteps: []string{"22.12"}}
	return st
}

// Scenario: Acceptance run refused before M3 closes (D-1, M4-C-1).
func TestM4AcceptanceRefusedBeforeM3Closes(t *testing.T) {
	st := m4States()
	for _, s := range []string{"DH-S-23", "DH-S-24", "DH-S-25", "DH-S-26", "DH-S-29", "DH-S-30", "DH-S-31"} {
		st[s] = StageState{Built: true}
	}
	got, err := CheckStageEntry("DH-S-32", st, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !containsAll(got[0], "DH-S-32", "DH-S-22", "step 22.12", "D-1", "M4-C-1") {
		t.Errorf("scored DH-S-32: refusals %q, want one naming DH-S-22 and step 22.12 under D-1", got)
	}
	if got, err := CheckStageEntry("DH-S-23", m4States(), false, ""); err != nil || len(got) != 0 {
		t.Errorf("DH-S-23 build start: refusals %q (%v), want it admitted", got, err)
	}
	// Each D-1 stage is refused when scored; once DH-S-22 closes the D-1 refusal goes.
	for _, s := range D1Stages {
		got, _ := CheckStageEntry(s, m4States(), true, "")
		if n := len(naming(got, "D-1", "DH-S-22")); n != 1 {
			t.Errorf("scored %s: refusals %q, want one D-1 refusal", s, got)
		}
		closed := m4States()
		closed["DH-S-22"] = StageState{Built: true, Closed: true, ClosedAt: "c0ffee1"}
		got, _ = CheckStageEntry(s, closed, true, "")
		if n := len(naming(got, "DH-S-22")); n != 0 {
			t.Errorf("scored %s with DH-S-22 closed: refusals %q name DH-S-22", s, got)
		}
	}
}

// Step 27.8 also needs DH-S-21 and DH-S-24; the rest of DH-S-27 does not.
func TestM4StepEntry(t *testing.T) {
	st := m4States()
	st["DH-S-21"] = StageState{}
	st["DH-S-26"] = StageState{Built: true}
	if got, _ := CheckStageEntry("DH-S-27", st, false, ""); len(got) != 0 {
		t.Errorf("DH-S-27: refusals %q, want none", got)
	}
	got, _ := CheckStageEntry("DH-S-27", st, false, "27.8")
	if len(got) != 2 || len(naming(got, "DH-S-21")) != 1 || len(naming(got, "DH-S-24")) != 1 {
		t.Errorf("DH-S-27 step 27.8: refusals %q, want DH-S-21 and DH-S-24", got)
	}
	if _, err := CheckStageEntry("DH-S-49", st, false, ""); err == nil {
		t.Error("DH-S-49 has an M4 entry line")
	}
}

var (
	entryHeading = regexp.MustCompile(`^### (DH-S-\d+):`)
	entryLink    = regexp.MustCompile(`\[(DH-S-(\d+))\]\(#dh-s-\d+\)(?: to \[DH-S-(\d+)\]\(#dh-s-\d+\))?`)
)

// M4StageEntries agrees with impl.md: every stage an entry paragraph links (up to
// "External") is in the table, and a build or release stage's table names no other.
func TestM4StageEntriesMatchImpl(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "harness", "impl.md"))
	if err != nil {
		t.Fatal(err)
	}
	paragraph := map[string]string{}
	var cur string
	var in bool
	for _, line := range strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n") {
		if m := entryHeading.FindStringSubmatch(line); m != nil {
			cur, in = m[1], false
			continue
		}
		if strings.HasPrefix(line, "**Entry.**") && paragraph[cur] == "" {
			in = true
		}
		if in && strings.TrimSpace(line) == "" {
			in = false
		}
		if in {
			paragraph[cur] += " " + line
		}
	}
	if len(M4StageEntries) != 26 {
		t.Errorf("%d M4 entry lines, want 26 (DH-S-23..DH-S-48)", len(M4StageEntries))
	}
	for n := 23; n <= 48; n++ {
		stage := fmt.Sprintf("DH-S-%d", n)
		e, ok := M4StageEntries[stage]
		if !ok || e.Stage != stage {
			t.Errorf("%s: no entry line", stage)
			continue
		}
		text, _, _ := strings.Cut(paragraph[stage], "External")
		var doc []string
		for _, m := range entryLink.FindAllStringSubmatch(text, -1) {
			from, _ := strconv.Atoi(m[2])
			to := from
			if m[3] != "" {
				to, _ = strconv.Atoi(m[3])
			}
			for i := from; i <= to; i++ {
				doc = append(doc, fmt.Sprintf("DH-S-%d", i))
			}
		}
		if len(doc) == 0 {
			t.Errorf("%s: impl.md entry paragraph links no stage", stage)
		}
		table := append(slices.Clone(e.Built), e.Closed...)
		for _, g := range e.Guarded {
			table = append(table, guardedStage(g))
		}
		for _, need := range e.StepNeeds {
			table = append(table, need...)
		}
		for _, d := range doc {
			if !slices.Contains(table, d) {
				t.Errorf("%s: impl.md entry names %s; the table does not", stage, d)
			}
		}
		if e.Kind == AcceptanceStage {
			continue // "the paired build stages" are named by the pairing, not linked
		}
		for _, s := range table {
			if !slices.Contains(doc, s) {
				t.Errorf("%s: the table names %s; impl.md's entry does not", stage, s)
			}
		}
	}
}

// m4Repo is a repository root holding the acceptance index (built-through DH-S-11)
// and, for each stage of closed, a record of its story reading "Closure status:
// closed"; DH-S-22 has no record unless closed names it.
func m4Repo(t *testing.T, closed ...string) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, text string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(acceptance.IndexPath, "built-through: DH-S-11\nstages:\n  DH-S-22: []\n  DH-S-32: []\n")
	for _, s := range closed {
		story, _ := StageStory(s)
		write(RecordPath(story, s), "# "+s+"\n\nClosure status: closed at c0ffee1\n")
	}
	return root
}

// Scenario: Acceptance run refused before M3 closes, read from records on disk: the
// states come from the evidence records and the index, not from a fixture map.
func TestM4EntryReadFromRecords(t *testing.T) {
	root := m4Repo(t, "DH-S-14", "DH-S-16")
	if got, err := CheckStageEntryAt(root, "DH-S-23", false, ""); err != nil || len(got) != 0 {
		t.Errorf("DH-S-23 build start: refusals %q (%v), want it admitted", got, err)
	}
	got, err := CheckStageEntryAt(root, "DH-S-32", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if d1 := naming(got, "DH-S-32", "D-1", "DH-S-22", "step 22.12"); len(d1) != 1 {
		t.Errorf("scored DH-S-32 with no DH-S-22 record: refusals %q, want one D-1 refusal naming step 22.12", got)
	}
	got, _ = CheckStageEntryAt(m4Repo(t, "DH-S-14", "DH-S-16", "DH-S-22"), "DH-S-32", true, "")
	if len(naming(got, "DH-S-22")) != 0 || len(naming(got, "DH-S-23 built")) != 1 {
		t.Errorf("scored DH-S-32 with DH-S-22 closed: refusals %q, want no DH-S-22 refusal and DH-S-23 not built", got)
	}
	if _, err := CheckStageEntryAt(root, "DH-S-22", false, ""); err == nil {
		t.Error("DH-S-22 is not an M4 stage; want an error")
	}
	if _, err := CheckStageEntryAt(root, "DH-S-27", false, "28.3"); err == nil {
		t.Error("step 28.3 is not a step of DH-S-27; want an error")
	}
	// Without DH-S-16's record DH-S-23 may not start.
	if got, _ := CheckStageEntryAt(m4Repo(t, "DH-S-14"), "DH-S-23", false, ""); len(naming(got, "DH-S-16")) != 1 {
		t.Errorf("no DH-S-16 record: refusals %q, want one naming DH-S-16", got)
	}
}
