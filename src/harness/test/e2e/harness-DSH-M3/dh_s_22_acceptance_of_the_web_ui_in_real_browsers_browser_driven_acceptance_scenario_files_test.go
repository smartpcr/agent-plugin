//go:build e2e

package e2e

// The bridge's own scenarios (implementation-plan Stage 5.1): runScenario over
// testdata/bridgeprobe with the real go toolchain into a scratch evidence tree,
// and the DH-S-22 suite runner over the committed entry fixture of
// tools/harness-gate. This suite does not start through s22Run: it checks the
// entry, it is not a 22.x run.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// bafProbe is the probe package, relative to src/harness.
const bafProbe = "./test/e2e/harness-DSH-M3/testdata/bridgeprobe"

var bafOuterT *testing.T

// bafIndex lists the probe rows under DH-S-22, in the index's shape.
const bafIndex = `built-through: DH-S-11
stages:
  DH-S-22:
    - id: DH-E-PROBE-1
      authored: DH-S-21
      credential: none
      evidence: no-model
    - id: DH-E-PROBE-2
      authored: DH-S-21
      credential: none
      evidence: replay
    - id: DH-E-PROBE-3
      authored: DH-S-21
      credential: none
      evidence: no-model
`

const bafLivedoc = "# DH-S-22 evidence (scratch)\n\nClosure status: open\n\n## Scenarios\n\n" +
	"| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |\n" +
	"| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n"

type bafRun struct {
	run     *brgRun
	err     error
	printed string
}

type bafState struct {
	repo      string
	root      string
	livedoc   string
	repoMD    string
	runs      []bafRun
	tree      string
	err       error
	suiteRan  bool
	gateDir   string
	refused   *brgRefused
	scratchMD []string
}

// probeTagged checks the plan's precondition on testdata/bridgeprobe: the
// named tests are declared there, and only a build with the tag sees them.
func (s *bafState) probeTagged(a, b, c, tag string) error {
	repo, err := brgRepoRoot()
	if err != nil {
		return err
	}
	dir := filepath.Join(repo, "src", "harness", filepath.FromSlash(bafProbe))
	untagged := build.Default
	untagged.BuildTags = nil
	if p, err := untagged.ImportDir(dir, 0); err == nil && len(p.TestGoFiles)+len(p.XTestGoFiles) > 0 {
		return fmt.Errorf("the probe builds test files %q without the %q tag", append(p.TestGoFiles, p.XTestGoFiles...), tag)
	}
	tagged := build.Default
	tagged.BuildTags = []string{tag}
	p, err := tagged.ImportDir(dir, 0)
	if err != nil {
		return fmt.Errorf("the probe does not build under the %q tag: %v", tag, err)
	}
	declared := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range append(p.TestGoFiles, p.XTestGoFiles...) {
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			return err
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil {
				declared[fn.Name.Name] = true
			}
		}
	}
	for _, test := range []string{a, b, c} {
		if !declared[test] {
			return fmt.Errorf("the probe declares no %s under the %q tag", test, tag)
		}
	}
	return nil
}

func (s *bafState) scratchTree() error {
	var err error
	if s.repo, err = brgRepoRoot(); err != nil {
		return err
	}
	s.root = bafOuterT.TempDir()
	index := filepath.Join(s.root, filepath.FromSlash(brgIndex))
	s.livedoc = filepath.Join(s.root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-22.md")
	for p, text := range map[string]string{index: bafIndex, s.livedoc: bafLivedoc} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			return err
		}
	}
	s.repoMD, err = brgGit(s.repo, "status", "--porcelain", "--", "*.md")
	return err
}

func (s *bafState) runProbe(test, id string) error {
	var out bytes.Buffer
	b := &brgBridge{harness: filepath.Join(s.repo, "src", "harness"), pkg: bafProbe, root: s.root, out: &out}
	r, err := b.run(bafOuterT, id, test)
	if r == nil {
		return fmt.Errorf("the bridge did not run %s: %v", test, err)
	}
	s.runs = append(s.runs, bafRun{run: r, err: err, printed: out.String()})
	return nil
}

func (s *bafState) last() (bafRun, error) {
	if len(s.runs) == 0 {
		return bafRun{}, errors.New("no bridged run")
	}
	return s.runs[len(s.runs)-1], nil
}

func (s *bafState) stepPassed(want string) error {
	r, err := s.last()
	if err != nil {
		return err
	}
	if r.err != nil {
		return fmt.Errorf("the step failed: %v", r.err)
	}
	return bafResult(r, want)
}

func (s *bafState) stepFailed(want string) error {
	r, err := s.last()
	if err != nil {
		return err
	}
	if r.err == nil {
		return fmt.Errorf("the step passed for %s, want it failed", r.run.Test)
	}
	return bafResult(r, want)
}

func bafResult(r bafRun, want string) error {
	if r.run.Result != want {
		return fmt.Errorf("%s: the row result reads %q, want %q (exit %v, passes %v, fails %q, skips %q)",
			r.run.Test, r.run.Result, want, r.run.Exit, r.run.Passes, r.run.Fails, r.run.Skips)
	}
	return nil
}

// bafEvidence are the evidence: lines each probe test logs.
var bafEvidence = map[string][]string{
	"TestPass": {"evidence: probe passed", "evidence: probe leg passed"},
	"TestFail": {"evidence: probe failed"},
	"TestSkip": nil,
}

func (s *bafState) rawFiles(dir string) error {
	runs := filepath.Join(s.root, filepath.FromSlash(brgRuns))
	if !strings.HasSuffix(filepath.ToSlash(runs)+"/", dir) {
		return fmt.Errorf("the runs directory %s is not %s", runs, dir)
	}
	for _, r := range s.runs {
		want := filepath.Join(runs, fmt.Sprintf("%s-%s-%s.txt", brgStage, r.run.ID, r.run.Commit))
		if r.run.File != want {
			return fmt.Errorf("%s wrote %s, want %s", r.run.Test, r.run.File, want)
		}
		b, err := os.ReadFile(want)
		if err != nil {
			return err
		}
		text := string(b)
		head, output, ok := strings.Cut(text, "\noutput:\n")
		if !ok || !strings.Contains(output, "=== RUN   "+r.run.Test) {
			return fmt.Errorf("%s holds no full output of %s:\n%s", want, r.run.Test, text)
		}
		_, ev, ok := strings.Cut(head, "\nevidence:\n")
		if !ok {
			return fmt.Errorf("%s has no evidence: section:\n%s", want, text)
		}
		got := slices.DeleteFunc(strings.Split(strings.TrimSpace(ev), "\n"), func(l string) bool { return l == "" })
		if !slices.Equal(got, bafEvidence[r.run.Test]) {
			return fmt.Errorf("%s evidence lines %q, want %q", want, got, bafEvidence[r.run.Test])
		}
		if !strings.Contains(head, "row: "+r.run.Row) {
			return fmt.Errorf("%s does not carry its row %q", want, r.run.Row)
		}
	}
	return nil
}

func (s *bafState) oneRow(prefix string) error {
	for _, r := range s.runs {
		var rows []string
		for _, l := range strings.Split(r.printed, "\n") {
			if strings.HasPrefix(l, prefix) {
				rows = append(rows, l)
			}
		}
		if len(rows) != 1 {
			return fmt.Errorf("%s printed %d %q lines, want 1:\n%s", r.run.Test, len(rows), prefix, r.printed)
		}
		if name := "evidence/runs/" + filepath.Base(r.run.File); !strings.Contains(rows[0], name) {
			return fmt.Errorf("%s's row %q does not name %s", r.run.Test, rows[0], name)
		}
		if want := "| " + r.run.ID + " | "; !strings.HasPrefix(strings.TrimPrefix(rows[0], prefix+" "), want) {
			return fmt.Errorf("%s's row %q does not start with %q", r.run.Test, rows[0], want)
		}
	}
	return nil
}

func (s *bafState) noMarkdown() error {
	b, err := os.ReadFile(s.livedoc)
	if err != nil {
		return err
	}
	if string(b) != bafLivedoc {
		return fmt.Errorf("the livedoc %s was modified:\n%s", s.livedoc, b)
	}
	err = filepath.WalkDir(s.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.EqualFold(filepath.Ext(p), ".md") {
			s.scratchMD = append(s.scratchMD, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(s.scratchMD) != 1 || s.scratchMD[0] != s.livedoc {
		return fmt.Errorf("the scratch tree holds Markdown files %q, want only the livedoc", s.scratchMD)
	}
	now, err := brgGit(s.repo, "status", "--porcelain", "--", "*.md")
	if err != nil {
		return err
	}
	if now != s.repoMD {
		return fmt.Errorf("the checkout's Markdown changed during the runs:\nbefore:\n%s\nafter:\n%s", s.repoMD, now)
	}
	return nil
}

func (s *bafState) fixtureTree(rel string) error {
	repo, err := brgRepoRoot()
	if err != nil {
		return err
	}
	s.gateDir = filepath.Join(repo, "tools", "harness-gate")
	src := filepath.Join(s.gateDir, filepath.FromSlash(rel))
	if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
		return fmt.Errorf("the committed fixture tree %s is missing: %v", rel, err)
	}
	s.tree = bafOuterT.TempDir()
	return os.CopyFS(s.tree, os.DirFS(src))
}

func (s *bafState) startSuite() error {
	s.err = s22Start(bafOuterT, s.tree, func() { s.suiteRan = true })
	return nil
}

func (s *bafState) refusedWith(code int) error {
	if !errors.As(s.err, &s.refused) {
		return fmt.Errorf("the runner did not refuse on the entry: %v", s.err)
	}
	if s.refused.Code != code {
		return fmt.Errorf("harness-gate entry exited %d, want %d:\n%s%s", s.refused.Code, code, s.refused.Stdout, s.refused.Stderr)
	}
	return nil
}

func (s *bafState) suiteNeverRan() error {
	if s.suiteRan {
		return errors.New("the suite body ran after a refused entry")
	}
	return nil
}

func (s *bafState) entryGolden(rel string) error {
	if s.refused == nil {
		return errors.New("no refusal recorded")
	}
	want, err := os.ReadFile(filepath.Join(s.gateDir, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	got := strings.ReplaceAll(s.refused.Stdout, "\r\n", "\n")
	if w := strings.ReplaceAll(string(want), "\r\n", "\n"); got != w {
		return fmt.Errorf("the entry output differs from %s\n--- got\n%s--- want\n%s", rel, got, w)
	}
	return nil
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_browser_driven_acceptance_scenario_files(sc *godog.ScenarioContext) {
	s := &bafState{}
	sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = bafState{}
		return ctx, nil
	})
	sc.Step(`^the bridge probe declares "([^"]*)", "([^"]*)" and "([^"]*)" only under the "([^"]*)" build tag$`, s.probeTagged)
	sc.Step(`^a scratch evidence tree with a DH-S-22 livedoc and an index listing the probe rows$`, s.scratchTree)
	sc.Step(`^runScenario runs "([^"]*)" of the bridge probe as "([^"]*)"$`, s.runProbe)
	sc.Step(`^the step passed and the row result reads "([^"]*)"$`, s.stepPassed)
	sc.Step(`^the step failed and the row result reads "(.*)"$`, s.stepFailed)
	sc.Step(`^each run wrote its raw output file under the scratch "([^"]*)" with its evidence lines$`, s.rawFiles)
	sc.Step(`^each run printed exactly one "([^"]*)" line naming its run file$`, s.oneRow)
	sc.Step(`^no Markdown file was modified$`, s.noMarkdown)
	sc.Step(`^the committed fixture tree "([^"]*)" of tools/harness-gate$`, s.fixtureTree)
	sc.Step(`^the DH-S-22 suite runner is started with --root on that tree$`, s.startSuite)
	sc.Step(`^the runner refused with harness-gate entry exit (\d+)$`, s.refusedWith)
	sc.Step(`^the suite body never ran, so no browser was launched$`, s.suiteNeverRan)
	sc.Step(`^the entry output equals the golden "([^"]*)" of tools/harness-gate$`, s.entryGolden)
	c := &s22Catalogue{}
	sc.Step(`^the (\d+) scenario ids of the DH-S-22 rows in the committed acceptance index$`, c.readIndex)
	sc.Step(`^the catalogue lists the \*\.feature files of this suite$`, c.list)
	sc.Step(`^each id maps to exactly one feature with one binding file and every scenario opens with the preflight$`, c.eachOnce)
	sc.Step(`^the catalogue equals the golden "([^"]*)"$`, c.golden)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_browser_driven_acceptance_scenario_files(t *testing.T) {
	bafOuterT = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_browser_driven_acceptance_scenario_files",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_browser_driven_acceptance_scenario_files,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_22_acceptance_of_the_web_ui_in_real_browsers_browser_driven_acceptance_scenario_files.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("browser-driven acceptance scenario files scenarios failed")
	}
}
