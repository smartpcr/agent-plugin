//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// s75World is the state of one scenario of the harness:DSH-M4 Stage 7.5 suite.
type s75World struct {
	root     string // repository root
	src      string // the DH-S-39 record under check
	path     string // where src was read from or written to
	record   *closure.Record
	blockers []string
	changed  []string // the commit diff fixture
	reopens  []closure.S39Reopen
	scratch  string // a scratch git repository holding a closed DH-S-39 record
	state    closure.StageState
	tmp      []string
	stubbed  bool
	prev     func(root, commit string) ([]string, error)
}

const s75GoldenCommit = "0123abcd"

func (w *s75World) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dhs39-e2e-")
	if err == nil {
		w.tmp = append(w.tmp, d)
	}
	return d, err
}

// stub replaces closure.S39ChangedSince for the scenario; After restores it.
func (w *s75World) stub(f func(root, commit string) ([]string, error)) {
	if !w.stubbed {
		w.prev, w.stubbed = closure.S39ChangedSince, true
	}
	closure.S39ChangedSince = f
}

func (w *s75World) load(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	w.src, w.path = strings.ReplaceAll(string(data), "\r\n", "\n"), path
	return nil
}

func (w *s75World) goldenRecord(required, macos int) error {
	if err := w.load(filepath.Join(w.root, "tools", "harness-gate", "closure", "testdata", "dhs39_closure", "closed", "DH-S-39.md")); err != nil {
		return err
	}
	if n := len(acceptance.S39Rows()); n != required {
		return fmt.Errorf("acceptance.S39Rows has %d rows, want %d", n, required)
	}
	if got := strings.Count(w.src, "| pass |"); got != required {
		return fmt.Errorf("golden record holds %d pass rows, want %d", got, required)
	}
	if got := strings.Count(w.src, "| macOS | -- | -- | -- | not run (macos-return-stage) |"); got != macos {
		return fmt.Errorf("golden record holds %d macOS rows, want %d", got, macos)
	}
	return nil
}

func (w *s75World) noChangesSinceRuns() error {
	w.stub(func(_, commit string) ([]string, error) {
		if commit != s75GoldenCommit {
			return nil, fmt.Errorf("changes asked since %q, want the 39.20 run commit %s", commit, s75GoldenCommit)
		}
		return nil, nil
	})
	return nil
}

func (w *s75World) committedRecord() error {
	return w.load(filepath.Join(w.root, filepath.FromSlash(closure.RecordPath("harness:DSH-M4", acceptance.S39Stage))))
}

// setRow sets the Result cell of the one ClosureRecord row of id whose OS cell is osCell,
// in | Scenario | Step | OS | Credential | Run id | Commit | Result |.
func (w *s75World) setRow(osCell, id, result string) error {
	lines := strings.Split(w.src, "\n")
	hit := -1
	for i, l := range lines {
		if !strings.HasPrefix(l, "| "+id+" | ") {
			continue
		}
		cells := strings.Split(strings.Trim(l, "|"), "|")
		if len(cells) != 7 || strings.TrimSpace(cells[2]) != osCell {
			continue
		}
		if hit >= 0 {
			return fmt.Errorf("record holds the %s row %s twice", osCell, id)
		}
		hit = i
	}
	if hit < 0 {
		return fmt.Errorf("record has no ClosureRecord row %s on %s", id, osCell)
	}
	cells := strings.Split(strings.Trim(lines[hit], "|"), "|")
	cells[6] = " " + result + " "
	lines[hit] = "|" + strings.Join(cells, "|") + "|"
	w.src = strings.Join(lines, "\n")
	return nil
}

func (w *s75World) rowChangedInTempCopy(osCell, id, result string) error {
	if err := w.setRow(osCell, id, result); err != nil {
		return err
	}
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	w.path = filepath.Join(dir, "DH-S-39.md")
	if err := os.WriteFile(w.path, []byte(w.src), 0o644); err != nil {
		return err
	}
	return w.load(w.path)
}

func (w *s75World) check() error {
	rec, err := closure.ParseDocument(w.path, strings.NewReader(w.src), closure.S39ClosureHeading)
	if err != nil {
		return err
	}
	w.record, w.blockers = rec, closure.S39Ready(rec)
	return nil
}

func (w *s75World) stateIs(want string) error {
	if got := closure.S39State(w.record); got != want {
		return fmt.Errorf("DH-S-39 is %s, want %s; blockers %q", got, want, w.blockers)
	}
	refusal, _ := closure.S39Close(w.record)
	if want == "closed" && (len(w.blockers) != 0 || refusal != "") {
		return fmt.Errorf("closed with refusal %q and blockers %q", refusal, w.blockers)
	}
	if want == "open" && refusal == "" {
		return fmt.Errorf("S39Close admits an open record")
	}
	return nil
}

func s75Names(s string, parts ...string) error {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return fmt.Errorf("%q does not name %q", s, p)
		}
	}
	return nil
}

func (w *s75World) oneBlockerNames(a, b, c, d string) error {
	if len(w.blockers) != 1 {
		return fmt.Errorf("blockers %q, want exactly one", w.blockers)
	}
	return s75Names(w.blockers[0], a, b, c, d)
}

func (w *s75World) aBlockerNames(a, b, c string) error {
	for _, bl := range w.blockers {
		if s75Names(bl, a, b, c) == nil {
			return nil
		}
	}
	return fmt.Errorf("no blocker of %q names %q, %q and %q", w.blockers, a, b, c)
}

func (w *s75World) readScratchStates(src string) error {
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, filepath.FromSlash(closure.RecordPath("harness:DSH-M4", acceptance.S39Stage)))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		return err
	}
	st, err := closure.ReadStageStates(dir, &acceptance.Index{}, []string{acceptance.S39Stage})
	if err != nil {
		return err
	}
	w.state = st[acceptance.S39Stage]
	return nil
}

func (w *s75World) scratchClosedAt(commit string) error {
	if err := w.readScratchStates(w.src); err != nil {
		return err
	}
	if !w.state.Closed || w.state.ClosedAt != commit || len(w.state.OpenSteps) != 0 {
		return fmt.Errorf("stage state %+v, want closed at %s with no open step", w.state, commit)
	}
	return nil
}

func (w *s75World) scratchState(want string) error {
	if err := w.readScratchStates(w.src); err != nil {
		return err
	}
	return w.stateReads(want)
}

func (w *s75World) stateReads(want string) error {
	if closed := want == "closed"; w.state.Closed != closed {
		return fmt.Errorf("stage state %+v, want %s", w.state, want)
	}
	return nil
}

func (w *s75World) tableRows(n int) error {
	t := w.record.Extra[closure.S39ClosureHeading]
	if t == nil || !t.Present || len(t.Rows) != n {
		return fmt.Errorf("%s: want a %q table of %d rows", w.path, closure.S39ClosureHeading, n)
	}
	if n != len(acceptance.S39Rows())+5 {
		return fmt.Errorf("want %d rows, acceptance.S39Rows has %d plus 5 macOS rows", n, len(acceptance.S39Rows()))
	}
	return nil
}

func (w *s75World) closedIffReady() error {
	if closed := w.record.Status == closure.StatusClosed; closed != (len(w.blockers) == 0) {
		return fmt.Errorf("%s reads %s, but its ClosureRecord has %d blockers: %q", w.path, w.record.Status, len(w.blockers), w.blockers)
	}
	return nil
}

func (w *s75World) closedOnlyIfAllPass(want string) error {
	var notPass []string
	for _, r := range w.record.Extra[closure.S39ClosureHeading].Rows {
		if strings.EqualFold(strings.TrimSpace(r.Get("os")), "macOS") {
			continue
		}
		if res := strings.TrimSpace(r.Get("result")); res != want {
			notPass = append(notPass, fmt.Sprintf("%s [%s] %s", r.Get("scenario"), r.Get("os"), res))
		}
	}
	state := closure.S39State(w.record)
	if state == "closed" && len(notPass) != 0 {
		return fmt.Errorf("DH-S-39 reads closed with %d non-macOS rows not %q: %q", len(notPass), want, notPass)
	}
	if state == "open" && len(notPass) == 0 && len(w.blockers) == 0 && w.record.Status == closure.StatusClosed {
		return fmt.Errorf("every non-macOS row is %q and the record reads closed, yet DH-S-39 is open", want)
	}
	return nil
}

func (w *s75World) indexAgrees() error {
	x, err := acceptance.ReadIndex(w.root)
	if err != nil {
		return err
	}
	want := acceptance.StageStatusOpen
	if w.record.Status == closure.StatusClosed {
		want = acceptance.StageStatusClosed
	}
	if st, _ := x.Stage(acceptance.S39Stage); st.Status != want {
		return fmt.Errorf("acceptance index stage-status %s = %q, want %q as its record reads", acceptance.S39Stage, st.Status, want)
	}
	return nil
}

func (w *s75World) diffTouching(paths string) error {
	w.changed = nil
	for _, p := range strings.Split(paths, ",") {
		if p = strings.TrimSpace(p); p != "" {
			w.changed = append(w.changed, p)
		}
	}
	changed := w.changed
	w.stub(func(_, commit string) ([]string, error) {
		if commit != s75GoldenCommit {
			return nil, fmt.Errorf("changes asked since %q, want the 39.20 run commit %s", commit, s75GoldenCommit)
		}
		return changed, nil
	})
	return nil
}

func (w *s75World) evaluateObligations() error {
	w.reopens = closure.S39Reopens(w.changed)
	return nil
}

func (w *s75World) step3920Reported(verdict, owner string) error {
	switch verdict {
	case "reopened":
		if len(w.reopens) != 1 || w.reopens[0].Step != closure.S39WheelStep {
			return fmt.Errorf("diff %q reopens %+v, want step 39.20", w.changed, w.reopens)
		}
		return s75Names(w.reopens[0].String(), "39.20 reopened", owner, "DH-E-PYSDK-1..3", "M4-C-12")
	case "not reopened":
		if len(w.reopens) != 0 {
			return fmt.Errorf("diff %q reopens %+v, want nothing", w.changed, w.reopens)
		}
		return nil
	}
	return fmt.Errorf("unknown verdict %q", verdict)
}

func (w *s75World) scratchReads(want string) error {
	if err := w.scratchState(want); err != nil {
		return err
	}
	if want == "closed" {
		if len(w.state.OpenSteps) != 0 {
			return fmt.Errorf("closed with open steps %q", w.state.OpenSteps)
		}
		return nil
	}
	if len(w.state.OpenSteps) != 1 || !strings.Contains(w.state.OpenSteps[0], "39.20 reopened") {
		return fmt.Errorf("stage state %+v, want only step 39.20 reopened", w.state)
	}
	return nil
}

func (w *s75World) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", w.scratch, "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (w *s75World) writeScratch(rel, body string) error {
	p := filepath.Join(w.scratch, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(body), 0o644)
}

// scratchRepoCitingBase builds a git repository holding the Python client, the Windows
// signature script and the golden DH-S-39 record rewritten to cite its base commit.
func (w *s75World) scratchRepoCitingBase() error {
	golden, err := os.ReadFile(filepath.Join(w.root, "tools", "harness-gate", "closure", "testdata", "dhs39_closure", "closed", "DH-S-39.md"))
	if err != nil {
		return err
	}
	if w.scratch, err = w.tempDir(); err != nil {
		return err
	}
	if _, err := w.git("init", "-q"); err != nil {
		return err
	}
	for rel, body := range map[string]string{
		"src/sdk/python/dsh_sdk/client.py":  "x = 1\n",
		"tools/goreleaser/windows-sign.ps1": "# sign\n",
	} {
		if err := w.writeScratch(rel, body); err != nil {
			return err
		}
	}
	if _, err := w.git("add", "-A"); err != nil {
		return err
	}
	if _, err := w.git("commit", "-q", "-m", "base"); err != nil {
		return err
	}
	base, err := w.git("rev-parse", "--short=12", "HEAD")
	if err != nil {
		return err
	}
	src := strings.ReplaceAll(strings.ReplaceAll(string(golden), "\r\n", "\n"), s75GoldenCommit, base)
	if err := w.writeScratch(closure.RecordPath("harness:DSH-M4", acceptance.S39Stage), src); err != nil {
		return err
	}
	if _, err := w.git("add", "-A"); err != nil {
		return err
	}
	_, err = w.git("commit", "-q", "-m", "record DH-S-39 closed")
	return err
}

func (w *s75World) laterCommitChanges(rel string) error {
	if err := w.writeScratch(rel, "changed after the 39.20 runs\n"); err != nil {
		return err
	}
	if _, err := w.git("commit", "-q", "-am", "change "+rel); err != nil {
		return err
	}
	return nil
}

func (w *s75World) readScratchRepoStates() error {
	st, err := closure.ReadStageStates(w.scratch, &acceptance.Index{}, []string{acceptance.S39Stage})
	if err != nil {
		return err
	}
	w.state = st[acceptance.S39Stage]
	return nil
}

func (w *s75World) scratchRepoReads(state, verdict string) error {
	if err := w.stateReads(state); err != nil {
		return err
	}
	reopened := false
	for _, s := range w.state.OpenSteps {
		if strings.Contains(s, "39.20 reopened") {
			reopened = true
		}
	}
	if want := verdict == "reopened"; reopened != want || (want && len(w.state.OpenSteps) != 1) {
		return fmt.Errorf("stage state %+v, want step 39.20 %s", w.state, verdict)
	}
	return nil
}

func InitializeScenario_platform_acceptance_on_real_systems_platform_acceptance_closure_record(ctx *godog.ScenarioContext) {
	w := &s75World{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		root, err := s54RepoRoot()
		*w = s75World{root: root}
		return c, err
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		if w.stubbed {
			closure.S39ChangedSince = w.prev
		}
		for _, d := range w.tmp {
			_ = os.RemoveAll(d)
		}
		return c, nil
	})

	ctx.Step(`^the committed golden DH-S-39 record with (\d+) required "pass" rows and (\d+) macOS rows$`, w.goldenRecord)
	ctx.Step(`^no commit after the DH-S-39 runs changes any path$`, w.noChangesSinceRuns)
	ctx.Step(`^the committed DH-S-39 evidence record of the repository$`, w.committedRecord)
	ctx.Step(`^tools/harness-gate/closure checks the DH-S-39 record$`, w.check)
	ctx.Step(`^DH-S-39 is "(closed|open)"$`, w.stateIs)
	ctx.Step(`^the stage states of a scratch repository holding the record read DH-S-39 closed at "([0-9a-f]+)"$`, w.scratchClosedAt)
	ctx.Step(`^the stage states of a scratch repository holding the record read DH-S-39 not closed$`, func() error { return w.scratchState("not closed") })
	ctx.Step(`^the stage states of a scratch repository holding the record read DH-S-39 "(closed|not closed)"$`, w.scratchReads)
	ctx.Step(`^the "([^"]+)" row "([^"]+)" is changed to "([^"]+)" in a copy in a temp dir$`, w.rowChangedInTempCopy)
	ctx.Step(`^the one blocker names "([^"]+)", "([^"]+)", "([^"]+)" and "([^"]+)"$`, w.oneBlockerNames)
	ctx.Step(`^a blocker names "([^"]+)", "([^"]+)" and "([^"]+)"$`, w.aBlockerNames)
	ctx.Step(`^its ClosureRecord table holds (\d+) rows$`, w.tableRows)
	ctx.Step(`^the record reads closed exactly when it has no blocker$`, w.closedIffReady)
	ctx.Step(`^DH-S-39 reads closed only if every non-macOS row is "([^"]+)"$`, w.closedOnlyIfAllPass)
	ctx.Step(`^the acceptance index stage-status of DH-S-39 agrees with the record$`, w.indexAgrees)
	ctx.Step(`^a commit diff touching "([^"]+)"$`, w.diffTouching)
	ctx.Step(`^the closure check evaluates the DH-S-39 obligations$`, w.evaluateObligations)
	ctx.Step(`^step 39\.20 is reported "(reopened|not reopened)" through "([^"]+)"$`, w.step3920Reported)
	ctx.Step(`^a scratch git repository whose closed DH-S-39 record cites its base commit$`, w.scratchRepoCitingBase)
	ctx.Step(`^a later commit in it changes "([^"]+)"$`, w.laterCommitChanges)
	ctx.Step(`^the closure check reads the stage states of the scratch repository$`, w.readScratchRepoStates)
	ctx.Step(`^the scratch DH-S-39 reads "(closed|not closed)" with step 39\.20 "(reopened|not reopened)"$`, w.scratchRepoReads)
}

func TestE2E_platform_acceptance_on_real_systems_platform_acceptance_closure_record(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_platform_acceptance_on_real_systems_platform_acceptance_closure_record,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"platform_acceptance_on_real_systems_platform_acceptance_closure_record.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
