//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m5erWorld is the state of one scenario of the harness:DSH-M5 Stage 1.1 suite.
type m5erWorld struct {
	states                  map[string]closure.StageState
	build49, close49, run58 []string
	batchStep               string
	batchRec                *closure.Record
	batchState              closure.BatchState
	batchWhy                []string
	outcomeRec              *closure.Record
	outcomeBlockers         []string
	fixtures                string
	fixtureHashes           map[string][32]byte
	entryOpen, entryClosed  m5erRun
	composite               string
	recordsOut, readyOut    m5erRun
}

var (
	m5erS48Open   = closure.StageState{OpenSteps: []string{"48.1"}}
	m5erS48Closed = closure.StageState{Built: true, Closed: true, ClosedAt: "0123abcd"}
)

func m5erContainsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

func m5erAnyNaming(lines []string, parts ...string) bool {
	return slices.ContainsFunc(lines, func(s string) bool { return m5erContainsAll(s, parts...) })
}

// --- Scenario: Closure refused while M4 is open ---

func (w *m5erWorld) m4Open() error {
	w.states = map[string]closure.StageState{"DH-S-48": m5erS48Open, "DH-S-49": {Built: true}}
	return nil
}

func (w *m5erWorld) evaluateM5Runs() error {
	var err error
	if w.build49, err = closure.CheckM5StageEntry("DH-S-49", closure.M5BuildStart, w.states, nil); err != nil {
		return fmt.Errorf("DH-S-49 build start: %w", err)
	}
	if w.close49, err = closure.CheckM5StageEntry("DH-S-49", closure.M5StageClosure, w.states, nil); err != nil {
		return fmt.Errorf("DH-S-49 closure record: %w", err)
	}
	if w.run58, err = closure.CheckM5StageEntry("DH-S-58", closure.M5AcceptanceRun, w.states, nil); err != nil {
		return fmt.Errorf("DH-S-58 run: %w", err)
	}
	return nil
}

func (w *m5erWorld) build49Admitted() error {
	if len(w.build49) != 0 {
		return fmt.Errorf("DH-S-49 build start: refusals %q, want it admitted while DH-S-48 is open", w.build49)
	}
	return nil
}

func (w *m5erWorld) close49Refused() error {
	if len(w.close49) != 1 || !m5erContainsAll(w.close49[0], "DH-S-49", "stage closure record", "DH-S-48", "D-M5-1", "step 48.1") {
		return fmt.Errorf("DH-S-49 closure record: refusals %q, want one naming DH-S-48, its open step 48.1 and D-M5-1", w.close49)
	}
	return nil
}

func (w *m5erWorld) run58Refused() error {
	// DH-S-58 also needs DH-S-49..57 built and the guarded batches complete; the D-M5-1
	// refusal must be among its refusals, naming DH-S-48.
	if !m5erAnyNaming(w.run58, "DH-S-58", "run", "DH-S-48", "no closed ClosureRecord", "D-M5-1") {
		return fmt.Errorf("DH-S-58 run: refusals %q lack one naming DH-S-48 and D-M5-1", w.run58)
	}
	return nil
}

func (w *m5erWorld) close49AdmittedOnceClosed() error {
	closed := map[string]closure.StageState{"DH-S-48": m5erS48Closed, "DH-S-49": {Built: true}}
	got, err := closure.CheckM5StageEntry("DH-S-49", closure.M5StageClosure, closed, nil)
	if err != nil || len(got) != 0 {
		return fmt.Errorf("DH-S-49 closure record with DH-S-48 closed: refusals %q (%v), want admitted", got, err)
	}
	if got := closure.CheckDM51("DH-S-58", closure.M5AcceptanceRun, m5erS48Closed); got != "" {
		return fmt.Errorf("D-M5-1 on a DH-S-58 run with DH-S-48 closed: %q, want admitted", got)
	}
	return nil
}

// --- Scenario: Rehearsal never counts ---

// m5erBatchStage is the stage that runs guarded batch step: DH-S-52 for 52.14.
func m5erBatchStage(step string) string {
	prefix, _, _ := strings.Cut(step, ".")
	return "DH-S-" + prefix
}

// m5erBatchRecord is the record of the stage running batch step: every owed step
// committed, status closed, the given run kind, and one guarded row per scenario of
// batch step, each with the given result.
func m5erBatchRecord(step, runKind, result string) (*closure.Record, error) {
	batch, ok := closure.M5GuardedBatches[step]
	if !ok {
		return nil, fmt.Errorf("no guarded batch %s", step)
	}
	stage := m5erBatchStage(step)
	owed := closure.M5Steps(stage)
	if len(owed) == 0 {
		return nil, fmt.Errorf("guarded batch %s: stage %s owes no M5 steps", step, stage)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\nClosure status: closed\nRun kind: %s\n", stage, runKind)
	fmt.Fprintf(&b, "\n%s\n\n| Step | Deliverable | Commit |\n| --- | --- | --- |\n", closure.StepsHeading)
	for _, s := range owed {
		fmt.Fprintf(&b, "| %s | -- | 0123abcd |\n", s)
	}
	fmt.Fprintf(&b, "\n%s\n\n| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts |\n| --- | --- | --- | --- | --- | --- | --- |\n", closure.ScenariosHeading)
	for _, id := range batch.Scenarios {
		fmt.Fprintf(&b, "| %s | Windows | guarded | win | 0123abcd | %s | `%s-win` |\n", id, result, step)
	}
	fmt.Fprintf(&b, "\n%s\n\n| Step | Check | Seen | Operator | Commit | Label |\n| --- | --- | --- | --- | --- | --- |\n", closure.ManualChecksHeading)
	fmt.Fprintf(&b, "\n%s\n\n| Default | Raised in | Confirmed | By | Commit |\n| --- | --- | --- | --- | --- |\n", closure.OwnerDefaultsHeading)
	return closure.ParseRecord(stage+".md", strings.NewReader(b.String()))
}

func (w *m5erWorld) rehearsedBatch(step, runKind, result string) error {
	rec, err := m5erBatchRecord(step, runKind, result)
	if err != nil {
		return err
	}
	if rec.RunKind != closure.RunKindRehearsal {
		return fmt.Errorf("record run kind %q, want %q", rec.RunKind, closure.RunKindRehearsal)
	}
	if n := len(rec.Scenarios.Rows); n != len(closure.M5GuardedBatches[step].Scenarios) {
		return fmt.Errorf("record holds %d guarded rows, want one per scenario of batch %s", n, step)
	}
	w.batchStep, w.batchRec = step, rec
	return nil
}

func (w *m5erWorld) batchRuleRuns() error {
	// DH-S-48 closed: even then a rehearsal never counts.
	w.batchState, w.batchWhy = closure.GuardedBatchState(closure.M5GuardedBatches[w.batchStep], w.batchRec, true)
	return nil
}

func (w *m5erWorld) batchReported(want string) error {
	step := w.batchStep
	if string(w.batchState) != want {
		return fmt.Errorf("batch %s: state %q (%q), want %q", step, w.batchState, w.batchWhy, want)
	}
	if !m5erAnyNaming(w.batchWhy, "guarded batch "+step, want) {
		return fmt.Errorf("batch %s: reasons %q lack %q", step, w.batchWhy, want)
	}
	if st, _ := closure.GuardedBatchState(closure.M5GuardedBatches[step], w.batchRec, false); st != closure.BatchRehearsed {
		return fmt.Errorf("batch %s with DH-S-48 open: %q, want %q", step, st, closure.BatchRehearsed)
	}
	return nil
}

func (w *m5erWorld) stageUnclosable(stage string) error {
	step := w.batchStep
	if got := m5erBatchStage(step); got != stage {
		return fmt.Errorf("batch %s runs in %s, not %s", step, got, stage)
	}
	x := &acceptance.Index{}
	for _, s48 := range []closure.StageState{m5erS48Closed, m5erS48Open} {
		refusal, blockers := closure.M5Close(x, stage, w.batchRec, true, s48)
		if refusal != closure.ClosedButNotReady {
			return fmt.Errorf("close %s (DH-S-48 closed %v): refusal %q (%q), want %s", stage, s48.Closed, refusal, blockers, closure.ClosedButNotReady)
		}
		if !m5erAnyNaming(blockers, step, "rehearsed, not counted") {
			return fmt.Errorf("close %s (DH-S-48 closed %v): blockers %q lack the rehearsed batch %s", stage, s48.Closed, blockers, step)
		}
	}
	return nil
}

func (w *m5erWorld) countedCompletes(runKind string) error {
	step, stage := w.batchStep, m5erBatchStage(w.batchStep)
	batch := closure.M5GuardedBatches[step]
	rec, err := m5erBatchRecord(step, runKind, "passed")
	if err != nil {
		return err
	}
	if st, why := closure.GuardedBatchState(batch, rec, true); st != closure.BatchComplete {
		return fmt.Errorf("batch %s marked %s, DH-S-48 closed: %q %q, want complete", step, runKind, st, why)
	}
	if refusal, blockers := closure.M5Close(&acceptance.Index{}, stage, rec, true, m5erS48Closed); m5erAnyNaming(blockers, step) {
		return fmt.Errorf("close %s with batch %s counted: %q %q, want no batch blocker", stage, step, refusal, blockers)
	}
	if st, why := closure.GuardedBatchState(batch, rec, false); st != closure.BatchIncomplete || !m5erAnyNaming(why, "DH-S-48", "D-M5-1") {
		return fmt.Errorf("batch %s marked %s, DH-S-48 open: %q %q, want incomplete naming DH-S-48 and D-M5-1", step, runKind, st, why)
	}
	return nil
}

// --- Scenario: Outcome vocabulary enforced ---

func (w *m5erWorld) outcomeRows(table *godog.Table) error {
	var b strings.Builder
	b.WriteString("# DH-S-58\n\nClosure status: open\n\n## Scenarios\n\n")
	b.WriteString("| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts | Preflight |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for i, row := range table.Rows {
		if i == 0 {
			continue
		}
		if len(row.Cells) != 3 {
			return fmt.Errorf("row %d: %d cells, want Scenario, Variant, Result", i, len(row.Cells))
		}
		id, variant, result := row.Cells[0].Value, row.Cells[1].Value, row.Cells[2].Value
		env, commit, artifacts := "--", "--", "--"
		if result == "passed" {
			env, commit, artifacts = "lane", "0123abcd", "`s58-run`"
		}
		// No row carries a preflight link: the dropped row must be refused for it.
		fmt.Fprintf(&b, "| %s | %s | acceptance | %s | %s | %s | %s | -- |\n", id, variant, env, commit, result, artifacts)
	}
	rec, err := closure.ParseRecord("DH-S-58.md", strings.NewReader(b.String()))
	if err != nil {
		return err
	}
	if len(rec.Scenarios.Rows) != len(table.Rows)-1 {
		return fmt.Errorf("parsed %d rows, want %d", len(rec.Scenarios.Rows), len(table.Rows)-1)
	}
	w.outcomeRec = rec
	return nil
}

func (w *m5erWorld) closureCheckRuns() error {
	x := &acceptance.Index{Stages: []acceptance.Stage{{ID: "DH-S-58"}}}
	w.outcomeBlockers = closure.Ready(x, "DH-S-58", w.outcomeRec, false)
	return nil
}

// m5erRowBlockers are the blockers reported for the rows of scenario id (each starts
// "<id> [<variant>]"); a mention of id inside another row's message does not count.
func m5erRowBlockers(blockers []string, id string) []string {
	return slices.DeleteFunc(slices.Clone(blockers), func(s string) bool { return !strings.HasPrefix(s, id+" [") })
}

func (w *m5erWorld) onlyAccepted(id string) error {
	if named := m5erRowBlockers(w.outcomeBlockers, id); len(named) != 0 {
		return fmt.Errorf("%s: blockers %q; want its row accepted", id, named)
	}
	if len(w.outcomeBlockers) != len(w.outcomeRec.Scenarios.Rows)-1 {
		return fmt.Errorf("blockers %q: want exactly one per refused row (%d)", w.outcomeBlockers, len(w.outcomeRec.Scenarios.Rows)-1)
	}
	return nil
}

// m5erRuleText is a row blocker without its "<id> [<variant>]: " row name and any
// `result "<result>": ` echo of the result cell. Neither part names a rule, and the row
// name or result alone ("[macOS]", "skip") would otherwise satisfy any rule check.
func m5erRuleText(blocker string) string {
	_, rest, ok := strings.Cut(blocker, "]: ")
	if !ok {
		return ""
	}
	if r, ok := strings.CutPrefix(rest, "result "); ok {
		if q, err := strconv.QuotedPrefix(r); err == nil {
			if after, ok := strings.CutPrefix(r[len(q):], ": "); ok {
				rest = after
			}
		}
	}
	return rest
}

func (w *m5erWorld) eachReportedWithRule(table *godog.Table) error {
	for i, row := range table.Rows {
		if i == 0 {
			continue
		}
		if len(row.Cells) != 3 {
			return fmt.Errorf("row %d: %d cells, want Scenario, Rule, Reason", i, len(row.Cells))
		}
		id, rule, reason := row.Cells[0].Value, row.Cells[1].Value, row.Cells[2].Value
		named := m5erRowBlockers(w.outcomeBlockers, id)
		if len(named) != 1 {
			return fmt.Errorf("%s: blockers %q, want exactly one naming it", id, named)
		}
		if text := m5erRuleText(named[0]); !m5erContainsAll(text, rule, reason) {
			return fmt.Errorf("%s: blocker %q does not report rule %s (%q) beyond its row name and result", id, named[0], rule, reason)
		}
	}
	// Control: with its preflight record linked, the dropped row is accepted.
	var b strings.Builder
	b.WriteString("# DH-S-58\n\nClosure status: open\n\n## Scenarios\n\n")
	b.WriteString("| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts | Preflight |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	b.WriteString("| DH-E-OAR-1 | Linux (WSL) | acceptance | -- | -- | dropped (environment unavailable: oar-node) | -- | `preflight/oar-node.json` |\n")
	rec, err := closure.ParseRecord("DH-S-58.md", strings.NewReader(b.String()))
	if err != nil {
		return err
	}
	if got := closure.Ready(&acceptance.Index{Stages: []acceptance.Stage{{ID: "DH-S-58"}}}, "DH-S-58", rec, false); len(m5erRowBlockers(got, "DH-E-OAR-1")) != 0 {
		return fmt.Errorf("DH-E-OAR-1 dropped with its preflight linked: blockers %q, want it accepted", got)
	}
	return nil
}

// --- CLI scenarios (service:repo-files) ---

var (
	m5erBuildOnce sync.Once
	m5erGateBin   string
	m5erBuildErr  error
)

// m5erModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M5.
func m5erModuleRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	if !bytes.Contains(data, []byte("module github.com/smartpcr/agent-plugin/tools/harness-gate")) {
		return "", fmt.Errorf("%s is not the harness-gate module", root)
	}
	return root, nil
}

// m5erBuildGate builds the harness-gate binary once, with GOWORK=off as the module's
// "go -C tools/harness-gate run ." does.
func m5erBuildGate() (string, error) {
	m5erBuildOnce.Do(func() {
		root, err := m5erModuleRoot()
		if err != nil {
			m5erBuildErr = err
			return
		}
		dir, err := os.MkdirTemp("", "harness-gate-m5er-e2e-")
		if err != nil {
			m5erBuildErr = err
			return
		}
		name := "harness-gate"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		m5erGateBin = filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", m5erGateBin, ".")
		cmd.Dir = root
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
			return strings.HasPrefix(strings.ToUpper(kv), "GOWORK=")
		}), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			m5erBuildErr = fmt.Errorf("build harness-gate: %v\n%s", err, out)
		}
	})
	return m5erGateBin, m5erBuildErr
}

type m5erRun struct {
	out  string
	code int
}

func m5erExec(args ...string) (m5erRun, error) {
	bin, err := m5erBuildGate()
	if err != nil {
		return m5erRun{}, err
	}
	cmd := exec.Command(bin, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return m5erRun{}, fmt.Errorf("run %v: %w", args, err)
		}
		code = exit.ExitCode()
	}
	return m5erRun{out: strings.ReplaceAll(out.String(), "\r\n", "\n"), code: code}, nil
}

func m5erHashTree(dir string) (map[string][32]byte, error) {
	out := map[string][32]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = sha256.Sum256(data)
		return nil
	})
	return out, err
}

func (w *m5erWorld) committedFixtures(rel string) error {
	mod, err := m5erModuleRoot()
	if err != nil {
		return err
	}
	rel = strings.TrimPrefix(strings.TrimSuffix(rel, "/"), "tools/harness-gate/")
	w.fixtures = filepath.Join(mod, filepath.FromSlash(rel))
	for _, name := range []string{"open", "closed", "skeletons"} {
		p := filepath.Join(w.fixtures, name, filepath.FromSlash(closure.RecordPath("harness:DSH-M4", "DH-S-48")))
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("committed fixture %s lacks its DH-S-48 record: %w", name, err)
		}
	}
	w.fixtureHashes, err = m5erHashTree(w.fixtures)
	return err
}

func (w *m5erWorld) entryRuns(command string) error {
	args := strings.Fields(strings.TrimPrefix(command, "harness-gate "))
	var err error
	if w.entryOpen, err = m5erExec(append(slices.Clone(args), "--root", filepath.Join(w.fixtures, "open"))...); err != nil {
		return err
	}
	w.entryClosed, err = m5erExec(append(slices.Clone(args), "--root", filepath.Join(w.fixtures, "closed"))...)
	return err
}

func (w *m5erWorld) entryOpenRefused() error {
	r := w.entryOpen
	if r.code != 1 {
		return fmt.Errorf("entry on the open fixture: exit %d, want 1\n%s", r.code, r.out)
	}
	if !m5erContainsAll(r.out, "DH-S-58 run refused", "DH-S-48 has no closed ClosureRecord (D-M5-1)") {
		return fmt.Errorf("entry on the open fixture does not name DH-S-48 and D-M5-1:\n%s", r.out)
	}
	return nil
}

func (w *m5erWorld) entryClosedAdmitted() error {
	r := w.entryClosed
	if r.code != 0 || !strings.Contains(r.out, "DH-S-58 run admitted") || strings.Contains(r.out, "DH-S-48 has no closed") {
		return fmt.Errorf("entry on the closed fixture: exit %d, want 0 admitting the DH-S-58 run\n%s", r.code, r.out)
	}
	return nil
}

func (w *m5erWorld) fixturesUnchanged() error {
	after, err := m5erHashTree(w.fixtures)
	if err != nil {
		return err
	}
	if len(after) != len(w.fixtureHashes) {
		return fmt.Errorf("committed fixtures: %d files before the run, %d after", len(w.fixtureHashes), len(after))
	}
	for p, h := range w.fixtureHashes {
		if after[p] != h {
			return fmt.Errorf("committed fixture %s changed during the run", p)
		}
	}
	return nil
}

// skeletonsWithClosedS48 composes, in a temporary root, the committed skeleton records
// with the committed closed DH-S-48 ClosureRecord; the committed tree is only read.
func (w *m5erWorld) skeletonsWithClosedS48(rel string) error {
	if err := w.committedFixtures(rel); err != nil {
		return err
	}
	root, err := os.MkdirTemp("", "m5er-skeletons-")
	if err != nil {
		return err
	}
	w.composite = root
	if err := os.CopyFS(root, os.DirFS(filepath.Join(w.fixtures, "skeletons"))); err != nil {
		return err
	}
	s48 := filepath.FromSlash(closure.RecordPath("harness:DSH-M4", "DH-S-48"))
	closed, err := os.ReadFile(filepath.Join(w.fixtures, "closed", s48))
	if err != nil {
		return err
	}
	if !bytes.Contains(closed, []byte("Closure status: closed at ")) {
		return fmt.Errorf("the closed fixture's DH-S-48 record does not read closed")
	}
	if err := os.WriteFile(filepath.Join(root, s48), closed, 0o644); err != nil {
		return err
	}
	for _, stage := range closure.M5Stages {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(closure.RecordPath(closure.M5Story, stage)))); err != nil {
			return fmt.Errorf("skeleton record %s: %w", stage, err)
		}
	}
	if len(closure.M5Stages) != 11 {
		return fmt.Errorf("%d M5 stages, want eleven", len(closure.M5Stages))
	}
	return nil
}

func (w *m5erWorld) recordsAndReadyRun(records, ready string) error {
	var err error
	if w.recordsOut, err = m5erExec(append(strings.Fields(strings.TrimPrefix(records, "harness-gate ")), "--root", w.composite)...); err != nil {
		return err
	}
	w.readyOut, err = m5erExec(append(strings.Fields(strings.TrimPrefix(ready, "harness-gate ")), "--root", w.composite)...)
	return err
}

func (w *m5erWorld) recordsReports(n int) error {
	r := w.recordsOut
	if r.code != 0 || !strings.Contains(r.out, fmt.Sprintf("harness:DSH-M5: %d stage records hold their shape", n)) {
		return fmt.Errorf("records: exit %d, want 0 reporting %d stage records\n%s", r.code, n, r.out)
	}
	return nil
}

func (w *m5erWorld) readyNamesSteps(first, last int, stage string) error {
	r := w.readyOut
	if r.code != 1 {
		return fmt.Errorf("ready %s --built: exit %d, want 1\n%s", stage, r.code, r.out)
	}
	if !strings.Contains(r.out, fmt.Sprintf("%s (", stage)) || !strings.Contains(r.out, fmt.Sprintf("NOT READY, %d blockers", last-first+1)) {
		return fmt.Errorf("ready %s --built: want NOT READY with %d blockers\n%s", stage, last-first+1, r.out)
	}
	n := strings.TrimPrefix(stage, "DH-S-")
	for s := first; s <= last; s++ {
		if want := fmt.Sprintf("  - step %s.%d (--): no commit SHA recorded\n", n, s); !strings.Contains(r.out, want) {
			return fmt.Errorf("ready %s --built does not name unbuilt step %s.%d\n%s", stage, n, s, r.out)
		}
	}
	return nil
}

func (w *m5erWorld) neitherSays(text string) error {
	for name, r := range map[string]m5erRun{"records": w.recordsOut, "ready": w.readyOut} {
		if strings.Contains(strings.ToLower(r.out), strings.ToLower(text)) {
			return fmt.Errorf("%s output says %q:\n%s", name, text, r.out)
		}
	}
	return nil
}

func InitializeScenario_m5_entry_and_gate_scaffolding_m5_entry_rule_and_outcome_vocabulary(ctx *godog.ScenarioContext) {
	w := &m5erWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = m5erWorld{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if w.composite != "" {
			os.RemoveAll(w.composite)
		}
		return c, err
	})

	ctx.Step(`^in-memory stage records where DH-S-48 has "Closure status: open" and DH-S-49 has every step built$`, w.m4Open)
	ctx.Step(`^the checker evaluates a DH-S-49 build start, a DH-S-49 closure record and a DH-S-58 run$`, w.evaluateM5Runs)
	ctx.Step(`^the DH-S-49 build start is admitted$`, w.build49Admitted)
	ctx.Step(`^the DH-S-49 closure record is refused with a message naming DH-S-48 and D-M5-1$`, w.close49Refused)
	ctx.Step(`^the DH-S-58 run is refused with a message naming DH-S-48 and D-M5-1$`, w.run58Refused)
	ctx.Step(`^once DH-S-48 closes the DH-S-49 closure record is admitted$`, w.close49AdmittedOnceClosed)

	ctx.Step(`^in-memory guarded records for batch ([\d.]+) marked "([^"]*)" with every row "([^"]*)"$`, w.rehearsedBatch)
	ctx.Step(`^the batch-complete rule runs$`, w.batchRuleRuns)
	ctx.Step(`^the batch is reported "([^"]*)"$`, w.batchReported)
	ctx.Step(`^(DH-S-\d+) stays unclosable$`, w.stageUnclosable)
	ctx.Step(`^the same rows marked "([^"]*)" complete the batch once DH-S-48 is closed$`, w.countedCompletes)

	ctx.Step(`^in-memory DH-S-58 rows:$`, w.outcomeRows)
	ctx.Step(`^the closure check runs$`, w.closureCheckRuns)
	ctx.Step(`^only the (DH-E-[A-Z]+-\d+) row is accepted$`, w.onlyAccepted)
	ctx.Step(`^each other row is reported with its rule:$`, w.eachReportedWithRule)

	ctx.Step(`^the committed fixtures under "([^"]*)"$`, w.committedFixtures)
	ctx.Step(`^"([^"]*)" runs against the open and the closed DH-S-48 fixture$`, w.entryRuns)
	ctx.Step(`^it exits 1 naming DH-S-48 for the open fixture$`, w.entryOpenRefused)
	ctx.Step(`^it exits 0 for the closed fixture$`, w.entryClosedAdmitted)
	ctx.Step(`^the committed fixtures are unchanged$`, w.fixturesUnchanged)

	ctx.Step(`^the closed DH-S-48 fixture and the eleven M5 skeleton records under "([^"]*)"$`, w.skeletonsWithClosedS48)
	ctx.Step(`^"([^"]*)" and "([^"]*)" run$`, w.recordsAndReadyRun)
	ctx.Step(`^records exits 0 reporting (\d+) stage records$`, w.recordsReports)
	ctx.Step(`^ready exits 1 naming the unbuilt steps \d+\.(\d+) to \d+\.(\d+) of (DH-S-\d+)$`, w.readyNamesSteps)
	ctx.Step(`^neither output says "([^"]*)"$`, w.neitherSays)
}

func TestE2E_m5_entry_and_gate_scaffolding_m5_entry_rule_and_outcome_vocabulary(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_m5_entry_and_gate_scaffolding_m5_entry_rule_and_outcome_vocabulary,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"m5_entry_and_gate_scaffolding_m5_entry_rule_and_outcome_vocabulary.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	t.Cleanup(func() {
		if m5erGateBin != "" {
			os.RemoveAll(filepath.Dir(m5erGateBin))
		}
	})
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
