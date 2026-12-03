//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// s54World is the state of one scenario of the harness:DSH-M4 Stage 5.4 suite.
type s54World struct {
	root     string // repository root
	src      string // the DH-S-32 record under check
	path     string // where src was read from or written to
	record   *closure.Record
	blockers []string
	tmp      []string
}

// s54RepoRoot is the repository root, seen from tools/harness-gate/test/e2e/harness-DSH-M4.
func s54RepoRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "harness-gate", "go.mod")); err != nil {
		return "", fmt.Errorf("%s is not the repository root: %w", root, err)
	}
	return root, nil
}

func (w *s54World) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dhs32-e2e-")
	if err == nil {
		w.tmp = append(w.tmp, d)
	}
	return d, err
}

func (w *s54World) load(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	w.src, w.path = strings.ReplaceAll(string(data), "\r\n", "\n"), path
	return nil
}

func (w *s54World) goldenRecord(passes int) error {
	if err := w.load(filepath.Join(w.root, "tools", "harness-gate", "closure", "testdata", "dhs32_closure", "closed", "DH-S-32.md")); err != nil {
		return err
	}
	if got := strings.Count(w.src, "| pass |"); got != passes || passes != len(acceptance.S32Rows) {
		return fmt.Errorf("golden record holds %d pass rows, acceptance.S32Rows has %d, want %d", got, len(acceptance.S32Rows), passes)
	}
	return nil
}

func (w *s54World) committedRecord() error {
	return w.load(filepath.Join(w.root, filepath.FromSlash(closure.RecordPath("harness:DSH-M4", "DH-S-32"))))
}

// setRow rewrites the one non-macOS ClosureRecord row of id, setting the cells
// set maps (column index -> value) of | Scenario | Step | OS | Credential | Run id | Commit | Result |.
func (w *s54World) setRow(id string, set map[int]string) error {
	lines := strings.Split(w.src, "\n")
	hit := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "| "+id+" | ") && !strings.Contains(l, "| macOS |") {
			if hit >= 0 {
				return fmt.Errorf("record holds row %s twice", id)
			}
			hit = i
		}
	}
	if hit < 0 {
		return fmt.Errorf("record has no row %s", id)
	}
	cells := strings.Split(strings.Trim(lines[hit], "|"), "|")
	if len(cells) != 7 {
		return fmt.Errorf("row %s has %d cells, want 7", id, len(cells))
	}
	for i, v := range set {
		cells[i] = " " + v + " "
	}
	lines[hit] = "|" + strings.Join(cells, "|") + "|"
	w.src = strings.Join(lines, "\n")
	return nil
}

func (w *s54World) rowFailedInTempCopy(id, result string) error {
	if err := w.setRow(id, map[int]string{6: result}); err != nil {
		return err
	}
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	w.path = filepath.Join(dir, "DH-S-32.md")
	if err := os.WriteFile(w.path, []byte(w.src), 0o644); err != nil {
		return err
	}
	return w.load(w.path)
}

func (w *s54World) rowRun(id, run, cred string) error {
	return w.setRow(id, map[int]string{3: cred, 4: "`" + run + "`"})
}

func (w *s54World) check() error {
	rec, err := closure.ParseDocument(w.path, strings.NewReader(w.src), closure.S32ClosureHeading)
	if err != nil {
		return err
	}
	w.record, w.blockers = rec, closure.S32Ready(rec)
	return nil
}

func (w *s54World) stateIs(want string) error {
	if got := closure.S32State(w.record); got != want {
		return fmt.Errorf("DH-S-32 is %s, want %s; blockers %q", got, want, w.blockers)
	}
	if want == "closed" && len(w.blockers) != 0 {
		return fmt.Errorf("closed with blockers %q", w.blockers)
	}
	if want == "open" {
		if refusal, _ := closure.S32Close(w.record); refusal == "" {
			return fmt.Errorf("S32Close admits an open record")
		}
	}
	return nil
}

func (w *s54World) oneBlockerNames(a, b, c string) error {
	if len(w.blockers) != 1 {
		return fmt.Errorf("blockers %q, want exactly one", w.blockers)
	}
	for _, p := range []string{a, b, c} {
		if !strings.Contains(w.blockers[0], p) {
			return fmt.Errorf("blocker %q does not name %q", w.blockers[0], p)
		}
	}
	return nil
}

func (w *s54World) scratchStates(wantClosed bool) error {
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, filepath.FromSlash(closure.RecordPath("harness:DSH-M4", "DH-S-32")))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(w.src), 0o644); err != nil {
		return err
	}
	st, err := closure.ReadStageStates(dir, &acceptance.Index{}, []string{"DH-S-32"})
	if err != nil {
		return err
	}
	if got := st["DH-S-32"]; got.Closed != wantClosed {
		return fmt.Errorf("stage state %+v, want closed=%v", got, wantClosed)
	}
	return nil
}

func (w *s54World) tableRows(n int) error {
	t := w.record.Extra[closure.S32ClosureHeading]
	if t == nil || !t.Present || len(t.Rows) != n {
		return fmt.Errorf("%s: want a %q table of %d rows", w.path, closure.S32ClosureHeading, n)
	}
	if n != len(acceptance.S32Rows)+1 {
		return fmt.Errorf("want %d rows, acceptance.S32Rows has %d plus the macOS half", n, len(acceptance.S32Rows))
	}
	return nil
}

func (w *s54World) closedIffReady() error {
	if closed := w.record.Status == closure.StatusClosed; closed != (len(w.blockers) == 0) {
		return fmt.Errorf("%s reads %s, but its ClosureRecord has %d blockers: %q", w.path, w.record.Status, len(w.blockers), w.blockers)
	}
	return nil
}

func (w *s54World) indexEntry(id, cred, evidence string) error {
	x, err := acceptance.ReadIndex(w.root)
	if err != nil {
		return err
	}
	st, _ := x.Stage("DH-S-32")
	for _, e := range st.Scenarios {
		if e.ID == id {
			if string(e.Credential) != cred || string(e.Evidence) != evidence {
				return fmt.Errorf("index entry %s = credential %q evidence %q, want %q %q", id, e.Credential, e.Evidence, cred, evidence)
			}
			return nil
		}
	}
	return fmt.Errorf("acceptance index has no DH-S-32 entry %s", id)
}

func InitializeScenario_core_acceptance_on_linux_core_acceptance_closure_record(ctx *godog.ScenarioContext) {
	w := &s54World{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		root, err := s54RepoRoot()
		*w = s54World{root: root}
		return c, err
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		for _, d := range w.tmp {
			_ = os.RemoveAll(d)
		}
		return c, nil
	})

	ctx.Step(`^the committed golden DH-S-32 record with (\d+) "pass" rows$`, w.goldenRecord)
	ctx.Step(`^the committed DH-S-32 evidence record of the repository$`, w.committedRecord)
	ctx.Step(`^tools/harness-gate/closure checks the DH-S-32 record$`, w.check)
	ctx.Step(`^DH-S-32 is "(closed|open)"$`, w.stateIs)
	ctx.Step(`^the stage states of a scratch repository holding the record read DH-S-32 closed$`, func() error { return w.scratchStates(true) })
	ctx.Step(`^the stage states of a scratch repository holding the record read DH-S-32 not closed$`, func() error { return w.scratchStates(false) })
	ctx.Step(`^the row "([^"]+)" is changed to "([^"]+)" in a copy in a temp dir$`, w.rowFailedInTempCopy)
	ctx.Step(`^the one blocker names "([^"]+)", "([^"]+)" and "([^"]+)"$`, w.oneBlockerNames)
	ctx.Step(`^the row "([^"]+)" records run id "([^"]+)" with credential "([^"]+)"$`, w.rowRun)
	ctx.Step(`^its ClosureRecord table holds (\d+) rows$`, w.tableRows)
	ctx.Step(`^the record reads closed exactly when it has no blocker$`, w.closedIffReady)
	ctx.Step(`^the acceptance index gives "([^"]+)" credential "([^"]+)" and evidence "([^"]+)"$`, w.indexEntry)
}

func TestE2E_core_acceptance_on_linux_core_acceptance_closure_record(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_acceptance_on_linux_core_acceptance_closure_record,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_acceptance_on_linux_core_acceptance_closure_record.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
