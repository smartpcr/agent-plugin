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
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m3rTrees and m3rCommands are the fixture trees and subcommands whose transcript the
// committed testdata/closure/m3/expected.golden records, in its order.
var m3rTrees = []string{"real_model_replay", "manual_row", "multi_browser", "boot1_one_leg", "guarded_missing", "guarded_bad_leg", "ready_open"}

var m3rCommands = [][]string{
	{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-22"},
	{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-21", "--built"},
	{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"},
	{"close", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"},
	{"milestone", "--story", "harness:DSH-M3"},
}

var (
	m3rBuildOnce sync.Once
	m3rGateBin   string
	m3rBuildErr  error
)

// m3rModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M3.
func m3rModuleRoot() (string, error) {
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

func m3rEnv() []string {
	return append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(strings.ToUpper(kv), "GOWORK=")
	}), "GOWORK=off")
}

func m3rBuildGate() (string, error) {
	m3rBuildOnce.Do(func() {
		root, err := m3rModuleRoot()
		if err != nil {
			m3rBuildErr = err
			return
		}
		dir, err := os.MkdirTemp("", "harness-gate-m3r-e2e-")
		if err != nil {
			m3rBuildErr = err
			return
		}
		name := "harness-gate"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		m3rGateBin = filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", m3rGateBin, ".")
		cmd.Dir = root
		cmd.Env = m3rEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			m3rBuildErr = fmt.Errorf("build harness-gate: %v\n%s", err, out)
		}
	})
	return m3rGateBin, m3rBuildErr
}

// m3rRunGate runs the built gate on a private copy of the fixture tree, so no run can
// touch the committed fixture.
func m3rRunGate(tree string, args []string) (int, string, string, error) {
	bin, err := m3rBuildGate()
	if err != nil {
		return 0, "", "", err
	}
	tmp, err := os.MkdirTemp("", "m3r-tree-")
	if err != nil {
		return 0, "", "", err
	}
	defer os.RemoveAll(tmp)
	if err := os.CopyFS(tmp, os.DirFS(tree)); err != nil {
		return 0, "", "", fmt.Errorf("copy %s: %w", tree, err)
	}
	cmd := exec.Command(bin, append(append([]string{}, args...), "--root", tmp)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return 0, "", "", fmt.Errorf("run %s: %w", strings.Join(args, " "), err)
		}
		code = exit.ExitCode()
	}
	return code, stdout.String(), stderr.String(), nil
}

// m3rRunEntered runs the gate on the M3 fixture tree laid over the committed
// testdata/entry/m3/m2_closed tree (as m3close_test.go's m3EnteredTree does), so the
// M3 entry holds (M3-DEC-1: M3 records may not precede it) and each tree is judged on
// its M3 records alone. The index is m2_closed's head followed by the tree's stages.
func m3rRunEntered(tree string, args []string) (int, string, string, error) {
	root, err := m3rModuleRoot()
	if err != nil {
		return 0, "", "", err
	}
	tmp, err := os.MkdirTemp("", "m3r-entered-")
	if err != nil {
		return 0, "", "", err
	}
	defer os.RemoveAll(tmp)
	if err := os.CopyFS(tmp, os.DirFS(filepath.Join(root, "testdata", "entry", "m3", "m2_closed"))); err != nil {
		return 0, "", "", err
	}
	if err := os.CopyFS(filepath.Join(tmp, "docs"), os.DirFS(filepath.Join(tree, "docs"))); err != nil {
		return 0, "", "", fmt.Errorf("copy %s: %w", tree, err)
	}
	read := func(dir string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(acceptance.IndexPath)))
		return strings.ReplaceAll(string(b), "\r\n", "\n"), err
	}
	m2, err := read(tmp)
	if err != nil {
		return 0, "", "", err
	}
	m3, err := read(tree)
	if err != nil {
		return 0, "", "", err
	}
	head, _, ok := strings.Cut(m2, "  # M3 stages\n")
	_, stages, ok2 := strings.Cut(m3, "\nstages:\n")
	if !ok || !ok2 {
		return 0, "", "", fmt.Errorf("cannot merge the indexes of m2_closed and %s", tree)
	}
	if err := os.WriteFile(filepath.Join(tmp, filepath.FromSlash(acceptance.IndexPath)), []byte(head+stages), 0o644); err != nil {
		return 0, "", "", err
	}
	return m3rRunGate(tmp, args)
}

func m3rHashTree(dir string) (map[string][32]byte, error) {
	out := map[string][32]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		out[filepath.ToSlash(rel)] = sha256.Sum256(b)
		return nil
	})
	return out, err
}

// m3rRecordHead opens a stage record whose Scenarios table has the M3 Evidence column.
const m3rRecordHead = `# evidence

Closure status: open

## Scenarios

| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
`

func m3rRow(id, variant, evidence, result string) string {
	return "| " + id + " | " + variant + " | acceptance | required | " + evidence + " | lane | 0123abc | " + result + " | run.txt |"
}

type m3rRun struct {
	tree, cmd, stdout string
	code              int
}

type m3rState struct {
	stage    string
	index    *acceptance.Index
	rows     []string
	blockers []string

	suites    []string
	testNames map[string][]string
	testOut   string

	m2Code   int
	m2Stdout string

	fixtureDir string
	hashes     map[string][32]byte
	runs       []m3rRun
	transcript string
}

func (s *m3rState) givenIndex(id, stage, evidence string) error {
	credential := "none"
	if evidence == "real-model" {
		credential = "claude-session"
	}
	src := "built-through: DH-S-11\nstages:\n  " + stage + ":\n    - id: " + id +
		"\n      authored: DH-S-21\n      credential: " + credential + "\n      evidence: " + evidence + "\n"
	x, err := acceptance.ParseIndex(strings.NewReader(src))
	if err != nil {
		return fmt.Errorf("ParseIndex: %v\n%s", err, src)
	}
	e, ok := x.Entry(id)
	if !ok || e.Evidence != acceptance.Evidence(evidence) {
		return fmt.Errorf("index entry %s: found %v, evidence %q; want %q", id, ok, e.Evidence, evidence)
	}
	s.index, s.stage = x, stage
	return nil
}

func (s *m3rState) givenOnlyRow(stage, id, evidence, result string) error {
	s.stage = stage
	s.rows = []string{m3rRow(id, "chromium", evidence, result)}
	return nil
}

func (s *m3rState) givenRows(stage string, table *godog.Table) error {
	if len(table.Rows) < 2 {
		return errors.New("the record table lists no rows")
	}
	s.stage = stage
	s.rows = nil
	for _, r := range table.Rows[1:] {
		if len(r.Cells) != 4 {
			return fmt.Errorf("row has %d cells, want scenario, variant, evidence, result", len(r.Cells))
		}
		s.rows = append(s.rows, m3rRow(r.Cells[0].Value, r.Cells[1].Value, r.Cells[2].Value, r.Cells[3].Value))
	}
	return nil
}

func (s *m3rState) addRow(id, evidence, result string) error {
	s.rows = append(s.rows, m3rRow(id, "chromium", evidence, result))
	return nil
}

func (s *m3rState) ready(story, stage string) error {
	st, ok := closure.Stories[story]
	if !ok {
		return fmt.Errorf("closure.Stories has no %s", story)
	}
	if s.index == nil {
		return errors.New("no index given")
	}
	src := m3rRecordHead + strings.Join(s.rows, "\n") + "\n"
	rec, err := closure.ParseRecord(stage+".md", strings.NewReader(src))
	if err != nil {
		return fmt.Errorf("ParseRecord: %v\n%s", err, src)
	}
	s.blockers = st.Ready(s.index, stage, rec, false)
	return nil
}

func (s *m3rState) naming(parts ...string) []string {
	var out []string
	for _, b := range s.blockers {
		all := true
		for _, p := range parts {
			if !strings.Contains(b, p) {
				all = false
				break
			}
		}
		if all {
			out = append(out, b)
		}
	}
	return out
}

func (s *m3rState) exactlyOne(id, text string) error {
	got := s.naming(id)
	if len(got) != 1 || !strings.Contains(got[0], text) {
		return fmt.Errorf("blockers for %s: %q; want exactly one reading %q (all blockers: %q)", id, got, text, s.blockers)
	}
	return nil
}

func (s *m3rState) none(id string) error {
	if got := s.naming(id); len(got) != 0 {
		return fmt.Errorf("blockers for %s: %q; want none", id, got)
	}
	return nil
}

func (s *m3rState) notPassed(target, label string) error {
	if got := s.naming(target, "never passed", label); len(got) != 1 {
		return fmt.Errorf("blockers %q: want one reporting %s not passed with %s", s.blockers, target, label)
	}
	return nil
}

func (s *m3rState) owedRow(target string) error {
	if got := s.naming(target, "has no row"); len(got) != 1 {
		return fmt.Errorf("blockers %q: want one reporting %s as an owed row with no row", s.blockers, target)
	}
	return nil
}

var m3rTestFunc = regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`)

func (s *m3rState) givenSuites(a, b, c string) error {
	root, err := m3rModuleRoot()
	if err != nil {
		return err
	}
	s.suites = []string{a, b, c}
	s.testNames = map[string][]string{}
	for _, rel := range s.suites {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		pkg := "."
		if d := filepath.ToSlash(filepath.Dir(rel)); d != "." {
			pkg = "./" + d
		}
		for _, m := range m3rTestFunc.FindAllStringSubmatch(string(src), -1) {
			s.testNames[pkg] = append(s.testNames[pkg], m[1])
		}
		if len(s.testNames[pkg]) == 0 {
			return fmt.Errorf("%s declares no test", rel)
		}
	}
	return nil
}

func (s *m3rState) runSuites() error {
	root, err := m3rModuleRoot()
	if err != nil {
		return err
	}
	var out strings.Builder
	for _, pkg := range []string{"./closure", "."} {
		names := s.testNames[pkg]
		if len(names) == 0 {
			return fmt.Errorf("no tests collected for %s", pkg)
		}
		cmd := exec.Command("go", "test", "-v", "-run", "^("+strings.Join(names, "|")+")$", pkg)
		cmd.Dir = root
		cmd.Env = m3rEnv()
		b, err := cmd.CombinedOutput()
		out.Write(b)
		if err != nil {
			return fmt.Errorf("go test %s: %v\n%s", pkg, err, b)
		}
	}
	s.testOut = out.String()
	return nil
}

func (s *m3rState) everyTestPasses() error {
	if strings.Contains(s.testOut, "--- FAIL") || strings.Contains(s.testOut, "--- SKIP") {
		return fmt.Errorf("a test failed or skipped:\n%s", s.testOut)
	}
	for _, names := range s.testNames {
		for _, n := range names {
			if !strings.Contains(s.testOut, "--- PASS: "+n+" ") {
				return fmt.Errorf("%s did not report PASS:\n%s", n, s.testOut)
			}
		}
	}
	return nil
}

func (s *m3rState) m2Default() error {
	if closure.DefaultStory != "harness:DSH-M2" {
		return fmt.Errorf("DefaultStory = %q, want harness:DSH-M2", closure.DefaultStory)
	}
	if _, ok := closure.Stories["harness:DSH-M3"]; !ok {
		return errors.New("closure.Stories has no harness:DSH-M3")
	}
	return nil
}

func (s *m3rState) runM2Ready(rel string) error {
	root, err := m3rModuleRoot()
	if err != nil {
		return err
	}
	code, stdout, stderr, err := m3rRunGate(filepath.Join(root, filepath.FromSlash(rel)), []string{"ready", "--stage", "DH-S-16", "--built"})
	if err != nil {
		return err
	}
	if stderr != "" {
		return fmt.Errorf("unexpected stderr: %s", stderr)
	}
	s.m2Code, s.m2Stdout = code, stdout
	return nil
}

func (s *m3rState) m2ReadsRecord(path string) error {
	want := "harness-gate ready: DH-S-16 (" + path + ", built): ready;"
	if s.m2Code != 0 || !strings.Contains(s.m2Stdout, want) {
		return fmt.Errorf("exit %d, stdout %q; want 0 and %q", s.m2Code, s.m2Stdout, want)
	}
	return nil
}

func (s *m3rState) givenTrees(rel string) error {
	root, err := m3rModuleRoot()
	if err != nil {
		return err
	}
	s.fixtureDir = filepath.Join(root, filepath.FromSlash(rel))
	for _, tree := range m3rTrees {
		for _, f := range []string{acceptance.IndexPath, closure.RecordPath("harness:DSH-M3", "DH-S-22")} {
			if _, err := os.Stat(filepath.Join(s.fixtureDir, tree, filepath.FromSlash(f))); err != nil {
				return fmt.Errorf("fixture tree %s: %w", tree, err)
			}
		}
	}
	s.hashes, err = m3rHashTree(s.fixtureDir)
	return err
}

func (s *m3rState) runM3Subcommands() error {
	var got strings.Builder
	for _, tree := range m3rTrees {
		for _, cmd := range m3rCommands {
			code, stdout, stderr, err := m3rRunEntered(filepath.Join(s.fixtureDir, tree), cmd)
			if err != nil {
				return err
			}
			line := strings.Join(cmd, " ")
			s.runs = append(s.runs, m3rRun{tree: tree, cmd: line, stdout: stdout, code: code})
			fmt.Fprintf(&got, "== %s: %s (exit %d)\n%s", tree, line, code, stdout)
			if stderr != "" {
				fmt.Fprintf(&got, "stderr: %s", stderr)
			}
		}
	}
	s.transcript = got.String()
	return nil
}

func (s *m3rState) matchGolden(rel string) error {
	root, err := m3rModuleRoot()
	if err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if norm := strings.ReplaceAll(string(want), "\r\n", "\n"); norm != s.transcript {
		return fmt.Errorf("output differs from %s\n--- got\n%s--- want\n%s", rel, s.transcript, norm)
	}
	return nil
}

func (s *m3rState) treesUnchanged() error {
	now, err := m3rHashTree(s.fixtureDir)
	if err != nil {
		return err
	}
	if len(now) != len(s.hashes) {
		return fmt.Errorf("fixture file count changed: %d, was %d", len(now), len(s.hashes))
	}
	for k, v := range s.hashes {
		if now[k] != v {
			return fmt.Errorf("fixture %s changed", k)
		}
	}
	return nil
}

func (s *m3rState) runNamed(tree, cmd string, code int, marker string) error {
	marker = strings.ReplaceAll(marker, `\"`, `"`)
	for _, r := range s.runs {
		if r.tree == tree && r.cmd == cmd {
			if r.code != code || !strings.Contains(r.stdout, marker) {
				return fmt.Errorf("%s: %s: exit %d, stdout:\n%swant exit %d naming %q", tree, cmd, r.code, r.stdout, code, marker)
			}
			return nil
		}
	}
	return fmt.Errorf("no run of %q on %s", cmd, tree)
}

func InitializeScenario_m3_entry_and_evidence_scaffolding_m3_story_registration_in_the_closure_gate(ctx *godog.ScenarioContext) {
	s := &m3rState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = m3rState{}
		return c, nil
	})
	ctx.Step(`^an in-memory index listing "([^"]*)" under "([^"]*)" with evidence "([^"]*)"$`, s.givenIndex)
	ctx.Step(`^an in-memory "([^"]*)" record whose only "([^"]*)" row reads evidence "([^"]*)" and result "([^"]*)"$`, s.givenOnlyRow)
	ctx.Step(`^an in-memory "([^"]*)" record with the rows:$`, s.givenRows)
	ctx.Step(`^a second "([^"]*)" row reading evidence "([^"]*)" and result "([^"]*)" is added$`, s.addRow)
	ctx.Step(`^the "([^"]*)" story's Ready evaluates "([^"]*)" without built$`, s.ready)
	ctx.Step(`^the blockers for "([^"]*)" are exactly one, reading "([^"]*)"$`, s.exactlyOne)
	ctx.Step(`^there are no blockers for "([^"]*)"$`, s.none)
	ctx.Step(`^a blocker reports "([^"]*)" not passed, naming "([^"]*)"$`, s.notPassed)
	ctx.Step(`^a blocker reports "([^"]*)" as an owed row with no row$`, s.owedRow)
	ctx.Step(`^no blocker names "([^"]*)"$`, s.none)
	ctx.Step(`^the existing suites "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.givenSuites)
	ctx.Step(`^they run after the change$`, s.runSuites)
	ctx.Step(`^every test they declare passes$`, s.everyTestPasses)
	ctx.Step(`^the M2 story is still the closure gate's default story$`, s.m2Default)
	ctx.Step(`^"harness-gate ready --stage DH-S-16 --built" runs with no --story on the committed tree "([^"]*)"$`, s.runM2Ready)
	ctx.Step(`^it exits 0 and reads the M2 record "([^"]*)"$`, s.m2ReadsRecord)
	ctx.Step(`^the committed trees under "([^"]*)"$`, s.givenTrees)
	ctx.Step(`^the M3 ready, close and milestone subcommands run on each tree$`, s.runM3Subcommands)
	ctx.Step(`^the exit codes and stdout equal "([^"]*)"$`, s.matchGolden)
	ctx.Step(`^the committed fixture trees are unchanged$`, s.treesUnchanged)
	ctx.Step(`^on "([^"]*)" "([^"]*)" exits (\d+) naming "((?:[^"\\]|\\.)*)"$`, s.runNamed)
}

func TestE2E_m3_entry_and_evidence_scaffolding_m3_story_registration_in_the_closure_gate(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_m3_entry_and_evidence_scaffolding_m3_story_registration_in_the_closure_gate,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"m3_entry_and_evidence_scaffolding_m3_story_registration_in_the_closure_gate.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
