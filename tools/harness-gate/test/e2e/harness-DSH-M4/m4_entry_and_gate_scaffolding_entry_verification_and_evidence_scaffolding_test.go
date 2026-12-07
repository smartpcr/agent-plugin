//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m4evWorld is the state of one scenario of the harness:DSH-M4 Stage 1.1 suite.
type m4evWorld struct {
	states map[string]closure.StageState

	scored32, build23 []string

	index    *acceptance.Index
	record   *closure.Record
	blockers []string

	held []closure.M4HeldItem
}

func m4evContainsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

func m4evNaming(blockers []string, parts ...string) []string {
	var out []string
	for _, b := range blockers {
		if m4evContainsAll(b, parts...) {
			out = append(out, b)
		}
	}
	return out
}

// m4evRepoRoot is the repository root, seen from tools/harness-gate/test/e2e/harness-DSH-M4.
func m4evRepoRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "harness-gate", "go.mod")); err != nil {
		return "", fmt.Errorf("%s is not the repository root: %w", root, err)
	}
	return root, nil
}

// --- Scenario: Acceptance run refused before M3 closes ---

// The stages a scored DH-S-32 run needs built besides DH-S-22 (its paired build stages).
var m4evBuiltBeforeD1 = []string{"DH-S-23", "DH-S-24", "DH-S-25", "DH-S-26", "DH-S-29", "DH-S-30", "DH-S-31"}

func (w *m4evWorld) fixtureM3Open() error {
	w.states = map[string]closure.StageState{}
	for n := 1; n <= 21; n++ {
		w.states[fmt.Sprintf("DH-S-%d", n)] = closure.StageState{Built: true, Closed: true, ClosedAt: "c0ffee1"}
	}
	w.states["DH-S-22"] = closure.StageState{OpenSteps: []string{"22.12"}}
	if s := w.states["DH-S-16"]; !s.Built {
		return fmt.Errorf("fixture: DH-S-16 not built")
	}
	return nil
}

func (w *m4evWorld) evaluateEntry() error {
	scored := map[string]closure.StageState{}
	for k, v := range w.states {
		scored[k] = v
	}
	for _, s := range m4evBuiltBeforeD1 {
		scored[s] = closure.StageState{Built: true}
	}
	var err error
	if w.scored32, err = closure.CheckStageEntry("DH-S-32", scored, true, ""); err != nil {
		return fmt.Errorf("scored DH-S-32: %w", err)
	}
	if w.build23, err = closure.CheckStageEntry("DH-S-23", w.states, false, ""); err != nil {
		return fmt.Errorf("DH-S-23 build start: %w", err)
	}
	return nil
}

func (w *m4evWorld) dhs32Refused() error {
	if len(w.scored32) != 1 {
		return fmt.Errorf("scored DH-S-32: refusals %q, want exactly one (D-1)", w.scored32)
	}
	if !m4evContainsAll(w.scored32[0], "DH-S-32", "DH-S-22", "step 22.12", "D-1") {
		return fmt.Errorf("scored DH-S-32 refusal %q does not name DH-S-22, step 22.12 and D-1", w.scored32[0])
	}
	// Closing DH-S-22 lifts the refusal: the message really comes from the open step.
	closed := map[string]closure.StageState{}
	for k, v := range w.states {
		closed[k] = v
	}
	for _, s := range m4evBuiltBeforeD1 {
		closed[s] = closure.StageState{Built: true}
	}
	closed["DH-S-22"] = closure.StageState{Built: true, Closed: true, ClosedAt: "c0ffee1"}
	got, err := closure.CheckStageEntry("DH-S-32", closed, true, "")
	if err != nil {
		return err
	}
	if n := m4evNaming(got, "DH-S-22"); len(n) != 0 {
		return fmt.Errorf("scored DH-S-32 with DH-S-22 closed still refused naming DH-S-22: %q", n)
	}
	return nil
}

func (w *m4evWorld) dhs23Admitted() error {
	if len(w.build23) != 0 {
		return fmt.Errorf("DH-S-23 build start: refusals %q, want it admitted", w.build23)
	}
	return nil
}

// m4evRepo writes a repository root with the acceptance index and, for each stage of
// closed, a record reading "Closure status: closed at <sha>"; DH-S-22 has none (22.12 open).
func m4evRepo(closed ...string) (string, error) {
	root, err := os.MkdirTemp("", "m4ev-entry-")
	if err != nil {
		return "", err
	}
	write := func(rel, text string) error {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, []byte(text), 0o644)
	}
	if err := write(acceptance.IndexPath, "built-through: DH-S-11\nstages:\n  DH-S-22: []\n  DH-S-32: []\n"); err != nil {
		return root, err
	}
	for _, s := range closed {
		story, ok := closure.StageStory(s)
		if !ok {
			return root, fmt.Errorf("%s has no story", s)
		}
		if err := write(closure.RecordPath(story, s), "# "+s+"\n\nClosure status: closed at c0ffee1\n"); err != nil {
			return root, err
		}
	}
	return root, nil
}

func (w *m4evWorld) sameFromDisk() error {
	closed := append([]string{"DH-S-14", "DH-S-16", "DH-S-17", "DH-S-18"}, m4evBuiltBeforeD1...)
	root, err := m4evRepo(closed...)
	defer os.RemoveAll(root)
	if err != nil {
		return err
	}
	got, err := closure.CheckStageEntryAt(root, "DH-S-32", true, "")
	if err != nil {
		return err
	}
	if len(got) != 1 || !m4evContainsAll(got[0], "DH-S-32", "DH-S-22", "step 22.12", "D-1") {
		return fmt.Errorf("on disk, scored DH-S-32: refusals %q, want one D-1 refusal naming DH-S-22 and step 22.12", got)
	}
	if got, err := closure.CheckStageEntryAt(root, "DH-S-23", false, ""); err != nil || len(got) != 0 {
		return fmt.Errorf("on disk, DH-S-23 build start: refusals %q (%v), want it admitted", got, err)
	}
	return nil
}

// --- Scenario: macOS row label enforced ---

const m4evIndex = `built-through: DH-S-11
stages:
  DH-S-39:
    - id: DH-E-HOST-8
      authored: DH-S-15
      credential: none
    - id: DH-E-EXEC-2
      authored: DH-S-39
      credential: none
    - id: DH-E-EXEC-4
      authored: DH-S-39
      credential: none
`

func m4evRow(id, variant, result string) string {
	return "| " + id + " | " + variant + " | acceptance | required | lane | 0123abc | " + result + " | run.txt |"
}

// m4evRecord is a DH-S-39 record with complete steps, manual checks and owner
// defaults, so only its scenario rows can hold it open.
func m4evRecord(rows ...string) string {
	return "# DH-S-39 evidence\n\nClosure status: open\n\n" +
		"## Steps\n\n| Step | Deliverable | Commit | Notes |\n| --- | --- | --- | --- |\n| 39.1 | DH-D-X | 0123abc | |\n\n" +
		"## Scenarios\n\n| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n" +
		strings.Join(rows, "\n") + "\n\n" +
		"## Manual checks register\n\n| Step | Check | Seen | Operator | Commit | Label |\n| --- | --- | --- | --- | --- | --- |\n| 39.2 | one check | answered | tester | 0123abc | `manual` |\n\n" +
		"## Owner defaults (M2-C-4)\n\n| Default | Raised in | Confirmed | By | Commit |\n| --- | --- | --- | --- | --- |\n| a default | U-1 | confirmed as is | owner | 0123abc |\n"
}

func (w *m4evWorld) macOSRecords(macPass, macExcluded, linuxSkip string) error {
	if macExcluded != closure.ResultMacOSReturnStage {
		return fmt.Errorf("feature label %q is not the gate's D-2 label %q", macExcluded, closure.ResultMacOSReturnStage)
	}
	x, err := acceptance.ParseIndex(strings.NewReader(m4evIndex))
	if err != nil {
		return fmt.Errorf("ParseIndex: %w", err)
	}
	rec, err := closure.ParseRecord("DH-S-39.md", strings.NewReader(m4evRecord(
		m4evRow("DH-E-HOST-8", "macOS", macPass),
		m4evRow("DH-E-EXEC-2", "macOS", macExcluded),
		m4evRow("DH-E-EXEC-4", "Linux", linuxSkip),
	)))
	if err != nil {
		return fmt.Errorf("ParseRecord: %w", err)
	}
	w.index, w.record = x, rec
	return nil
}

func (w *m4evWorld) closureRuns() error {
	w.blockers = closure.Ready(w.index, "DH-S-39", w.record, false)
	return nil
}

func (w *m4evWorld) macPassINV15(string) error {
	if got := m4evNaming(w.blockers, "DH-E-HOST-8 [macOS]", "INV-15"); len(got) != 1 {
		return fmt.Errorf("blockers %q, want one naming the macOS pass row as an INV-15 violation", w.blockers)
	}
	return nil
}

func (w *m4evWorld) linuxSkipTEC5(string) error {
	if got := m4evNaming(w.blockers, "DH-E-EXEC-4 [Linux]", "TEC-5 rule 3"); len(got) != 1 {
		return fmt.Errorf("blockers %q, want one naming the Linux skip row as a TEC-5 rule 3 violation", w.blockers)
	}
	if len(w.blockers) != 2 {
		return fmt.Errorf("blockers %q, want exactly the INV-15 and TEC-5 rule 3 ones", w.blockers)
	}
	return nil
}

func (w *m4evWorld) excludedRowNotOpen(string) error {
	if got := m4evNaming(w.blockers, "DH-E-EXEC-2"); len(got) != 0 {
		return fmt.Errorf("the %s row holds the stage open: %q", closure.ResultMacOSReturnStage, got)
	}
	// Alone beside passed rows it leaves nothing open.
	rec, err := closure.ParseRecord("DH-S-39.md", strings.NewReader(m4evRecord(
		m4evRow("DH-E-HOST-8", "Linux", "pass"),
		m4evRow("DH-E-EXEC-2", "macOS", closure.ResultMacOSReturnStage),
		m4evRow("DH-E-EXEC-4", "Windows", "passed"),
	)))
	if err != nil {
		return err
	}
	if b := closure.Ready(w.index, "DH-S-39", rec, false); len(b) != 0 {
		return fmt.Errorf("excluded macOS row beside passed rows: blockers %q, want none", b)
	}
	return nil
}

// --- Scenario: Index carries every M4 stage ---

func (w *m4evWorld) committedIndex(path string) error {
	if path != acceptance.IndexPath {
		return fmt.Errorf("feature path %q is not acceptance.IndexPath %q", path, acceptance.IndexPath)
	}
	root, err := m4evRepoRoot()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(path))); err != nil {
		return fmt.Errorf("committed index missing: %w", err)
	}
	return nil
}

func (w *m4evWorld) loadIndex() error {
	root, err := m4evRepoRoot()
	if err != nil {
		return err
	}
	w.index, err = acceptance.ReadIndex(root)
	return err
}

func (w *m4evWorld) m4StagesOpen(n int, first, last, status string) error {
	var stated []string
	for _, s := range w.index.Stages {
		if s.Status == acceptance.StageStatusUnstated {
			continue
		}
		stated = append(stated, s.ID)
		if string(s.Status) != status {
			return fmt.Errorf("%s is %q, want %q", s.ID, s.Status, status)
		}
	}
	a, _ := acceptance.StageNumber(first)
	b, _ := acceptance.StageNumber(last)
	var want []string
	for i := a; i <= b; i++ {
		want = append(want, fmt.Sprintf("DH-S-%d", i))
	}
	if len(want) != n || !slices.Equal(stated, want) {
		return fmt.Errorf("stages with a status = %v, want exactly the %d stages %s..%s", stated, n, first, last)
	}
	return nil
}

func (w *m4evWorld) acceptanceLists(s1, s2, s3 string, n1, n2, n3 int) error {
	for _, c := range []struct {
		id string
		n  int
	}{{s1, n1}, {s2, n2}, {s3, n3}} {
		s, ok := w.index.Stage(c.id)
		if !ok {
			return fmt.Errorf("index has no %s", c.id)
		}
		ids := map[string]bool{}
		for _, e := range s.Scenarios {
			if !strings.HasPrefix(e.ID, "DH-E-") {
				return fmt.Errorf("%s lists %q, not a scenario id", c.id, e.ID)
			}
			ids[e.ID] = true
		}
		if len(s.Scenarios) != c.n || len(ids) != c.n {
			return fmt.Errorf("%s lists %d entries (%d distinct ids), want %d", c.id, len(s.Scenarios), len(ids), c.n)
		}
	}
	return nil
}

func (w *m4evWorld) builtThrough(key, want string) error {
	if key != "built-through" {
		return fmt.Errorf("unknown index key %q", key)
	}
	if w.index.BuiltThrough != want {
		return fmt.Errorf("built-through = %s, want %s", w.index.BuiltThrough, want)
	}
	return nil
}

// --- Scenario: Held-open register is complete ---

func (w *m4evWorld) obligationsTable() error {
	w.held = slices.Clone(closure.M4HeldOpen)
	if len(w.held) == 0 {
		return fmt.Errorf("closure.M4HeldOpen is empty")
	}
	return nil
}

func (w *m4evWorld) enumerateRegister() error {
	seen := map[string]int{}
	for _, h := range w.held {
		seen[h.ID]++
	}
	for id, n := range seen {
		if n != 1 {
			return fmt.Errorf("%s listed %d times; want once", id, n)
		}
	}
	return nil
}

func m4evHeld(ids ...string) map[string]bool {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out
}

var (
	m4evClosedByM4 = m4evHeld("H-1", "H-2", "H-3", "H-4", "H-5", "H-6", "H-8", "H-9", "H-10", "H-11", "H-12", "H-22")
	m4evOpenedByM4 = m4evHeld("H-15", "H-16", "H-17", "H-18", "H-20")
)

func (w *m4evWorld) closingSteps() error {
	found := map[string]bool{}
	for _, h := range w.held {
		if !m4evClosedByM4[h.ID] {
			continue
		}
		found[h.ID] = true
		if h.OpeningStep != "" {
			return fmt.Errorf("%s names opening step %q; an item M4 closes has none", h.ID, h.OpeningStep)
		}
		stage, _, ok := strings.Cut(h.ClosingStep, ".")
		if !ok || h.ClosingStep == "" || strings.ContainsAny(h.ClosingStep, " ,;") {
			return fmt.Errorf("%s closing step %q is not exactly one step", h.ID, h.ClosingStep)
		}
		if !closure.M4Stage("DH-S-" + stage) {
			return fmt.Errorf("%s closes at %s, outside DH-S-23..DH-S-48", h.ID, h.ClosingStep)
		}
	}
	for id := range m4evClosedByM4 {
		if !found[id] {
			return fmt.Errorf("%s missing from the register", id)
		}
	}
	return nil
}

func (w *m4evWorld) openingSteps(m5a, m5b string) error {
	found := map[string]bool{}
	for _, h := range w.held {
		if !m4evOpenedByM4[h.ID] {
			if !m4evClosedByM4[h.ID] {
				return fmt.Errorf("%s is not an M4 held-open item", h.ID)
			}
			continue
		}
		found[h.ID] = true
		stage, _, ok := strings.Cut(h.OpeningStep, ".")
		if !ok || !closure.M4Stage("DH-S-"+stage) {
			return fmt.Errorf("%s opening step %q is not an M4 step", h.ID, h.OpeningStep)
		}
		if h.ClosingStep != m5a && h.ClosingStep != m5b {
			return fmt.Errorf("%s closes at %q, want the M5 step %s or %s", h.ID, h.ClosingStep, m5a, m5b)
		}
	}
	for id := range m4evOpenedByM4 {
		if !found[id] {
			return fmt.Errorf("%s missing from the register", id)
		}
	}
	return nil
}

func InitializeScenario_m4_entry_and_gate_scaffolding_entry_verification_and_evidence_scaffolding(ctx *godog.ScenarioContext) {
	w := &m4evWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = m4evWorld{}
		return c, nil
	})

	ctx.Step(`^an in-memory closure fixture in which DH-S-22 has step 22\.12 open and DH-S-16 is built$`, w.fixtureM3Open)
	ctx.Step(`^the entry check evaluates a scored DH-S-32 run and a DH-S-23 build start$`, w.evaluateEntry)
	ctx.Step(`^DH-S-32 is refused with a message naming DH-S-22 and step 22\.12$`, w.dhs32Refused)
	ctx.Step(`^DH-S-23 is admitted$`, w.dhs23Admitted)
	ctx.Step(`^the same answers come from evidence records on disk$`, w.sameFromDisk)

	ctx.Step(`^in-memory records for a stage with one macOS row "([^"]*)", one macOS row "([^"]*)" and one Linux row "([^"]*)"$`, w.macOSRecords)
	ctx.Step(`^the closure check runs$`, w.closureRuns)
	ctx.Step(`^it reports the macOS "([^"]*)" as an INV-15 violation$`, w.macPassINV15)
	ctx.Step(`^it reports the Linux "([^"]*)" as a TEC-5 rule 3 violation$`, w.linuxSkipTEC5)
	ctx.Step(`^the "([^"]*)" row alone does not hold the stage open$`, w.excludedRowNotOpen)

	ctx.Step(`^the committed "([^"]*)"$`, w.committedIndex)
	ctx.Step(`^the acceptance package loads it$`, w.loadIndex)
	ctx.Step(`^exactly (\d+) entries (DH-S-\d+)\.\.(DH-S-\d+) exist with status "([^"]*)"$`, w.m4StagesOpen)
	ctx.Step(`^the (DH-S-\d+), (DH-S-\d+) and (DH-S-\d+) lists hold (\d+), (\d+) and (\d+) scenario ids$`, w.acceptanceLists)
	ctx.Step(`^"([^"]*)" still reads "([^"]*)"$`, w.builtThrough)

	ctx.Step(`^the obligations table$`, w.obligationsTable)
	ctx.Step(`^the register test enumerates it$`, w.enumerateRegister)
	ctx.Step(`^H-1\.\.H-6, H-8\.\.H-12 and H-22 each name exactly one closing step$`, w.closingSteps)
	ctx.Step(`^H-15\.\.H-18 and H-20 each name an opening step and the closing M5 step ([\d.]+) or ([\d.]+)$`, w.openingSteps)
}

func TestE2E_m4_entry_and_gate_scaffolding_entry_verification_and_evidence_scaffolding(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_m4_entry_and_gate_scaffolding_entry_verification_and_evidence_scaffolding,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"m4_entry_and_gate_scaffolding_entry_verification_and_evidence_scaffolding.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
