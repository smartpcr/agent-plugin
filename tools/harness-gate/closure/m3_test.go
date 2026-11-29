package closure

import (
	"slices"
	"strings"
	"testing"
)

const m3Story = "harness:DSH-M3"

// m3Index lists the M3 guarded scenarios and a few DH-S-22 entries with their evidence
// kinds (tech-spec sec. 4.2).
const m3Index = `built-through: DH-S-11
stages:
  DH-S-19:
    - id: DH-E-STORAGE-1
      authored: DH-S-8
      credential: claude-session
      evidence: real-model
  DH-S-21:
    - id: DH-E-HUMAN-2
      authored: DH-S-21
      credential: claude-session
      evidence: real-model
    - id: DH-E-BOOT-2
      authored: DH-S-21
      credential: none
      evidence: no-model
  DH-S-22:
    - id: DH-E-HUMAN-1
      authored: DH-S-21
      credential: claude-session
      evidence: real-model
    - id: DH-E-UICONV-1
      authored: DH-S-21
      credential: none
      evidence: replay
`

// m3Record is a stage record with the given status and scenario rows, whose Scenarios
// table has the M3 Evidence column.
func m3Record(t *testing.T, status string, rows ...string) *Record {
	t.Helper()
	return record(t, "# evidence\n\nClosure status: "+status+`

## Scenarios

| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
`+strings.Join(rows, "\n")+"\n")
}

func m3Row(id, variant, venue, evidence, result string) string {
	return "| " + id + " | " + variant + " | " + venue + " | required | " + evidence + " | lane | 0123abc | " + result + " | run.txt |"
}

func naming(blockers []string, parts ...string) []string {
	var out []string
	for _, b := range blockers {
		if containsAll(b, parts...) {
			out = append(out, b)
		}
	}
	return out
}

// The M3 story's bounds agree with tech-spec sec. 3.2: 33 deliverables (28 P0, 5 P1),
// each built in one build stage, and every done-candidate a deliverable with a
// finishing stage of the story. M2 stays the default story.
func TestM3StoryBounds(t *testing.T) {
	s, ok := Stories[m3Story]
	if !ok {
		t.Fatalf("Stories has no %s", m3Story)
	}
	if DefaultStory != "harness:DSH-M2" {
		t.Errorf("DefaultStory = %q, want harness:DSH-M2", DefaultStory)
	}
	var p0, p1 int
	for id, p := range s.Deliverables {
		switch p {
		case "P0":
			p0++
		case "P1":
			p1++
		}
		if stage, ok := s.BuiltIn[id]; !ok || !slices.Contains(s.BuildStages, stage) {
			t.Errorf("%s: built in %q, want a build stage of %s", id, stage, m3Story)
		}
	}
	if len(s.Deliverables) != 33 || p0 != s.P0 || p1 != s.P1 || s.P0 != 28 || s.P1 != 5 {
		t.Errorf("%d deliverables (%d P0, %d P1), story says %d P0, %d P1; want 33 (28 P0, 5 P1)", len(s.Deliverables), p0, p1, s.P0, s.P1)
	}
	if len(s.DoneCandidates) != 17 || len(s.Finishing) != 17 {
		t.Errorf("%d done-candidates, %d finishing stages; want 17 (3 + 7 + 7)", len(s.DoneCandidates), len(s.Finishing))
	}
	for _, id := range s.DoneCandidates {
		if _, ok := s.Deliverables[id]; !ok {
			t.Errorf("done-candidate %s is not a deliverable", id)
		}
		if !slices.Contains(s.Stages, s.Finishing[id]) {
			t.Errorf("done-candidate %s finishes at %q, not a stage of %s", id, s.Finishing[id], m3Story)
		}
	}
	if built, known := s.Built("DH-S-22"); built || !known {
		t.Errorf("DH-S-22: built %v, known %v; want an acceptance stage", built, known)
	}
}

// Scenario: Replay row never passes a real-model entry (M3-C-6).
func TestM3ReplayNeverPassesRealModel(t *testing.T) {
	s, x := Stories[m3Story], index(t, m3Index)
	replay := m3Row("DH-E-HUMAN-1", "chromium", "acceptance", "replay", "passed")
	b := s.Ready(x, "DH-S-22", m3Record(t, "open", replay), false)
	if got := naming(b, "DH-E-HUMAN-1"); len(got) != 1 || !strings.Contains(got[0], "replay evidence cannot close a real-model row (M3-C-6)") {
		t.Errorf("replay row only: DH-E-HUMAN-1 blockers %q, want the M3-C-6 blocker", got)
	}
	real := m3Row("DH-E-HUMAN-1", "chromium", "acceptance", "real-model", "passed")
	if got := naming(s.Ready(x, "DH-S-22", m3Record(t, "open", replay, real), false), "DH-E-HUMAN-1"); len(got) != 0 {
		t.Errorf("replay and real-model rows: DH-E-HUMAN-1 blockers %q, want none", got)
	}
	// A real-model row of another variant does not close the replayed one.
	firefox := m3Row("DH-E-HUMAN-1", "firefox", "acceptance", "real-model", "passed")
	if got := naming(s.Ready(x, "DH-S-22", m3Record(t, "open", replay, firefox), false), "DH-E-HUMAN-1"); len(got) != 1 || !containsAll(got[0], "replay evidence cannot close a real-model row (M3-C-6)", "[chromium]") {
		t.Errorf("replayed chromium, real-model firefox: DH-E-HUMAN-1 blockers %q, want the M3-C-6 blocker naming [chromium]", got)
	}
	// Replay evidence counts for a replay entry.
	uiconv := m3Row("DH-E-UICONV-1", "chromium", "acceptance", "replay", "passed")
	if got := naming(s.Ready(x, "DH-S-22", m3Record(t, "open", real, uiconv), false), "DH-E-UICONV-1 [chromium]"); len(got) != 0 {
		t.Errorf("replay row of a replay entry: blockers %q, want none", got)
	}
}

// Scenario: Manual and per-browser rows block (M3-C-7, M3-DEC-4).
func TestM3ManualAndPerBrowserRowsBlock(t *testing.T) {
	s, x := Stories[m3Story], index(t, m3Index)
	rec := m3Record(t, "open",
		m3Row("DH-E-UIKIT-5", "firefox", "acceptance", "manual", "manual"),
		m3Row("DH-E-UIKIT-5", "safari", "acceptance", "manual", "passed"),
		m3Row("DH-E-UICONV-1", "chromium", "acceptance", "replay", "passed"),
	)
	b := s.Ready(x, "DH-S-22", rec, false)
	if got := naming(b, "DH-E-UIKIT-5 [firefox]", "manual", "never passed", "M3-C-7"); len(got) != 1 {
		t.Errorf("manual result: blockers %q, want one naming DH-E-UIKIT-5 [firefox] not passed", b)
	}
	if got := naming(b, "DH-E-UIKIT-5 [safari]", "evidence manual", "M3-C-7"); len(got) != 1 {
		t.Errorf("passed row with manual evidence: blockers %q, want one naming DH-E-UIKIT-5 [safari]", b)
	}
	for _, v := range []string{"firefox", "safari"} {
		if got := naming(b, "DH-E-UICONV-1 ["+v+"]", "has no row"); len(got) != 1 {
			t.Errorf("blockers %q name no owed DH-E-UICONV-1 [%s] row", b, v)
		}
	}
	if got := naming(b, "DH-E-UICONV-1 [chromium]"); len(got) != 0 {
		t.Errorf("the passed Chromium row is a blocker: %q", got)
	}
}

// The M3 milestone (M3-DOD-7): DH-S-22 closed and the guarded rows of DH-S-19 and
// DH-S-21 passed; each guarded stage is judged in its own record.
func TestM3MilestoneGuardedBy(t *testing.T) {
	s, x := Stories[m3Story], index(t, m3Index)
	var s22 []string
	for _, ob := range s.Obligations["DH-S-22"].Scenarios {
		ev := "replay"
		if ob.Scenario == "DH-E-HUMAN-1" {
			ev = "real-model"
		}
		s22 = append(s22, m3Row(ob.Scenario, ob.Variant, ob.Venue, ev, "passed"))
	}
	records := func(storage1, human2 string) map[string]*Record {
		return map[string]*Record{
			"DH-S-19": m3Record(t, "open", storage1),
			"DH-S-21": m3Record(t, "open", human2, m3Row("DH-E-BOOT-2", "Linux (WSL)", "guarded", "no-model", "passed")),
			"DH-S-22": m3Record(t, "closed", s22...),
		}
	}
	storage1 := m3Row("DH-E-STORAGE-1", "Linux (WSL)", "guarded", "real-model", "passed")
	human2 := m3Row("DH-E-HUMAN-2", "Linux (WSL)", "guarded", "real-model", "passed")
	if through, p := s.Check(x, records(storage1, human2)); len(p) != 0 || through != "DH-S-22" {
		t.Fatalf("all passed: built-through %q, problems %q; want DH-S-22 and none", through, p)
	}
	for _, tc := range []struct {
		name             string
		storage1, human2 string
		want             []string
	}{
		{"STORAGE-1 on the wrong lane", m3Row("DH-E-STORAGE-1", "Windows", "guarded", "real-model", "passed"), human2,
			[]string{"M3 refused", "guarded scenarios of DH-S-19", "DH-E-STORAGE-1 [Linux (WSL)]", "has no row"}},
		{"HUMAN-2 on replay", storage1, m3Row("DH-E-HUMAN-2", "Linux (WSL)", "guarded", "replay", "passed"),
			[]string{"M3 refused", "guarded scenarios of DH-S-21", "DH-E-HUMAN-2: replay evidence cannot close a real-model row", "[Linux (WSL)] (venue guarded, leg required)"}},
	} {
		through, p := s.Check(x, records(tc.storage1, tc.human2))
		if through != "" || len(p) != 1 || !containsAll(p[0], tc.want...) {
			t.Errorf("%s: built-through %q, problems %q; want one naming %q", tc.name, through, p, tc.want)
		}
	}
	recs := records(storage1, human2)
	// A real-model run on another lane does not close the replayed Linux (WSL) row.
	recs["DH-S-19"] = m3Record(t, "open",
		m3Row("DH-E-STORAGE-1", "Linux (WSL)", "guarded", "replay", "passed"),
		m3Row("DH-E-STORAGE-1", "Windows", "guarded", "real-model", "passed"))
	if through, p := s.Check(x, recs); through != "" || len(p) != 1 || !containsAll(p[0], "guarded scenarios of DH-S-19", "DH-E-STORAGE-1: replay evidence cannot close a real-model row", "[Linux (WSL)]") {
		t.Errorf("replayed Linux (WSL) row, real-model Windows row: built-through %q, problems %q; want the M3-C-6 refusal", through, p)
	}
	recs = records(storage1, human2)
	recs["DH-S-22"] = m3Record(t, "open", s22...)
	if _, p := s.Check(x, recs); len(p) != 1 || !containsAll(p[0], "M3 refused", "DH-S-22 is not closed", NotYetClosed) {
		t.Errorf("DH-S-22 open: problems %q, want one naming DH-S-22", p)
	}
}

// DH-S-19 --built owes a coverage figure of at least 85% for every touched package
// (QG) and the owner-defaults row citing m3-unconfirmed-defaults (M3-DOD-5); each
// missing one is its own blocker, and a fenced "Coverage:" line does not count.
func TestM3S19BuiltOwesCoverageAndDefaultsCite(t *testing.T) {
	s := Stories[m3Story]
	x := index(t, m3Index)
	src := readFixture(t, "closure", "m3", "ready_open", "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-19.md")
	if b := s.Ready(x, "DH-S-19", record(t, src), true); len(b) != 0 {
		t.Fatalf("ready_open DH-S-19: %q", b)
	}
	const cov = "Coverage: 85.0% of every touched package (go test -cover; fixture)\n"
	for _, c := range []struct{ name, old, new, want string }{
		{"no coverage", cov, "", "no coverage recorded"},
		{"fenced coverage", cov, "```\n" + cov + "```\n", "no coverage recorded"},
		{"below the floor", cov, "Coverage: host/web 91.2%, host/stream 80.4%\n", "coverage 80.4% is below 85%"},
		{"no citation", "impl.md sec. 9.1; m3-unconfirmed-defaults |", "impl.md sec. 9.1 |", "does not cite m3-unconfirmed-defaults"},
	} {
		broken := strings.Replace(src, c.old, c.new, 1)
		if broken == src {
			t.Fatalf("%s: fixture lacks %q", c.name, c.old)
		}
		b := s.Ready(x, "DH-S-19", record(t, broken), true)
		if len(b) != 1 || !strings.Contains(b[0], c.want) {
			t.Errorf("%s: blockers %q, want one naming %q", c.name, b, c.want)
		}
	}
}
