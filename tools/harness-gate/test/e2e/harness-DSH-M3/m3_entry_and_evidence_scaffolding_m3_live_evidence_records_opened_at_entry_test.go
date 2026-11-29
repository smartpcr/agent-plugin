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
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

const lerStory = "harness:DSH-M3"

// lerOpened is the committed tree of the records Stage 1.4 opens at entry. It is never a
// stand-in for the live records (see liveRecords).
const lerOpened = "testdata/closure/m3/opened_at_entry"

var (
	lerBuildOnce sync.Once
	lerGateBin   string
	lerBuildErr  error
)

// lerModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M3.
func lerModuleRoot() (string, error) {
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

func lerEnv() []string {
	return append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(strings.ToUpper(kv), "GOWORK=")
	}), "GOWORK=off")
}

func lerBuildGate() (string, error) {
	lerBuildOnce.Do(func() {
		root, err := lerModuleRoot()
		if err != nil {
			lerBuildErr = err
			return
		}
		dir, err := os.MkdirTemp("", "harness-gate-ler-e2e-")
		if err != nil {
			lerBuildErr = err
			return
		}
		name := "harness-gate"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		lerGateBin = filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", lerGateBin, ".")
		cmd.Dir = root
		cmd.Env = lerEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			lerBuildErr = fmt.Errorf("build harness-gate: %v\n%s", err, out)
		}
	})
	return lerGateBin, lerBuildErr
}

type lerRun struct {
	args   []string
	code   int
	stdout string
	stderr string
}

func lerExec(args ...string) (lerRun, error) {
	bin, err := lerBuildGate()
	if err != nil {
		return lerRun{}, err
	}
	cmd := exec.Command(bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	r := lerRun{args: args}
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return r, fmt.Errorf("run harness-gate %s: %w", strings.Join(args, " "), err)
		}
		r.code = exit.ExitCode()
	}
	r.stdout, r.stderr = stdout.String(), stderr.String()
	return r, nil
}

func lerNorm(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func lerReadModuleFile(rel string) (string, error) {
	root, err := lerModuleRoot()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	return lerNorm(string(b)), err
}

func lerBlockers(stdout string) []string {
	var out []string
	for _, l := range strings.Split(stdout, "\n") {
		if b, ok := strings.CutPrefix(l, "  - "); ok {
			out = append(out, b)
		}
	}
	return out
}

func lerHashTree(dir string) (map[string][32]byte, error) {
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

// lerEnteredTree lays the M3 fixture tree over a private copy of the committed
// testdata/entry/m3/m2_closed tree (as m3close_test.go's m3EnteredTree does), so the M3
// entry holds and the tree is judged on its M3 records alone. The index is m2_closed's
// head followed by the M3 tree's stages.
func lerEnteredTree(m3Rel, baseRel string) (_ string, err error) {
	root, err := lerModuleRoot()
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "ler-entered-")
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(tmp)
		}
	}()
	if err := os.CopyFS(tmp, os.DirFS(filepath.Join(root, filepath.FromSlash(baseRel)))); err != nil {
		return "", err
	}
	src := filepath.Join(root, filepath.FromSlash(m3Rel))
	if err := os.CopyFS(filepath.Join(tmp, "docs"), os.DirFS(filepath.Join(src, "docs"))); err != nil {
		return "", fmt.Errorf("copy %s: %w", m3Rel, err)
	}
	read := func(dir string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(acceptance.IndexPath)))
		return lerNorm(string(b)), err
	}
	base, err := read(tmp)
	if err != nil {
		return "", err
	}
	m3, err := read(src)
	if err != nil {
		return "", err
	}
	head, _, ok := strings.Cut(base, "  # M3 stages\n")
	_, stages, ok2 := strings.Cut(m3, "\nstages:\n")
	if !ok || !ok2 {
		return "", fmt.Errorf("cannot merge the indexes of %s and %s", baseRel, m3Rel)
	}
	if err := os.WriteFile(filepath.Join(tmp, filepath.FromSlash(acceptance.IndexPath)), []byte(head+stages), 0o644); err != nil {
		return "", err
	}
	return tmp, nil
}

type lerState struct {
	root       string // the tree the gate reads
	temp       bool   // root is a private copy to remove after the scenario
	fixture    string // the committed fixture tree, hashed to prove it unchanged
	hashes     map[string][32]byte
	run        *lerRun
	ran        bool
	transcript strings.Builder
}

func (s *lerState) reset() {
	if s.temp && s.root != "" {
		_ = os.RemoveAll(s.root)
	}
	*s = lerState{}
}

func (s *lerState) useTree(root string, temp bool, fixture string) error {
	if s.temp && s.root != "" {
		_ = os.RemoveAll(s.root)
	}
	s.root, s.temp, s.fixture, s.hashes, s.run, s.ran = root, temp, fixture, nil, nil, false
	s.transcript.Reset()
	if fixture != "" {
		h, err := lerHashTree(fixture)
		if err != nil {
			return err
		}
		s.hashes = h
	}
	return nil
}

// liveRecords selects the committed M3 records. When the repository commits any file
// under docs/stories/harness-DSH-M3/evidence/, the repository root is the input and the
// live entry must hold (records may not precede it). While it commits none, Stage 1.4 is
// blocked on the entry (M3-DEC-1); that state is asserted against the live gate and the
// step then returns godog.ErrPending, so the live scenarios stay open instead of passing.
func (s *lerState) liveRecords() error {
	mod, err := lerModuleRoot()
	if err != nil {
		return err
	}
	repo := filepath.Clean(filepath.Join(mod, "..", ".."))
	dir := filepath.Join(repo, filepath.FromSlash(closure.EvidenceDir(lerStory)))
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	entry, err := lerExec("entry", "--story", lerStory, "--root", repo)
	if err != nil {
		return err
	}
	if len(files) > 0 {
		if entry.code != 0 {
			return fmt.Errorf("%d live M3 records exist but `harness-gate entry --story %s` exits %d (records may not precede entry):\n%s", len(files), lerStory, entry.code, entry.stdout)
		}
		return s.useTree(repo, false, "")
	}
	if entry.code == 0 {
		return fmt.Errorf("`harness-gate entry --story %s` exits 0 but %s holds no record: Stage 1.4 owes the live records now", lerStory, closure.EvidenceDir(lerStory))
	}
	rec, err := lerExec("records", "--story", lerStory, "--root", repo)
	if err != nil {
		return err
	}
	want := []string{}
	for _, st := range closure.Stories[lerStory].Stages {
		want = append(want, "no evidence record "+closure.RecordPath(lerStory, st))
	}
	want = append(want, "no closure record "+closure.ClosureRecordPath(lerStory))
	got := lerBlockers(lerNorm(rec.stdout))
	if rec.code != 1 || len(got) != len(want) {
		return fmt.Errorf("live records before entry: exit %d with %d blockers, want exit 1 naming the %d absent records\n%s", rec.code, len(got), len(want), rec.stdout)
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i], w) {
			return fmt.Errorf("live records before entry: blocker %d is %q, want it to start %q", i+1, got[i], w)
		}
	}
	// The blocked state is proven, but a blocked required scenario stays open: report it
	// pending (Strict fails the suite) rather than substituting the committed fixture.
	return fmt.Errorf("%w: no live M3 record under %s; `harness-gate entry --story %s` is unmet with %d blockers, so the live-record scenario stays open until Stage 1.4 commits the records (the %s fixture is not live evidence)",
		godog.ErrPending, closure.EvidenceDir(lerStory), lerStory, len(lerBlockers(lerNorm(entry.stdout))), lerOpened)
}

func (s *lerState) fixtureOver(m3Rel, baseRel string) error {
	mod, err := lerModuleRoot()
	if err != nil {
		return err
	}
	tree, err := lerEnteredTree(m3Rel, baseRel)
	if err != nil {
		return err
	}
	return s.useTree(tree, true, filepath.Join(mod, filepath.FromSlash(m3Rel)))
}

func (s *lerState) copyPlusRecord(treeRel, recordRel string) (err error) {
	mod, err := lerModuleRoot()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "ler-tree-")
	if err != nil {
		return err
	}
	defer func() {
		// Before useTree takes ownership, nothing else removes tmp; afterwards reset does,
		// and a second RemoveAll of the same path is harmless.
		if err != nil {
			_ = os.RemoveAll(tmp)
		}
	}()
	fixture := filepath.Join(mod, filepath.FromSlash(treeRel))
	if err := os.CopyFS(tmp, os.DirFS(fixture)); err != nil {
		return err
	}
	src, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(recordRel)))
	if err != nil {
		return err
	}
	ev := filepath.Join(tmp, filepath.FromSlash(closure.EvidenceDir(lerStory)))
	if err := os.MkdirAll(ev, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ev, filepath.Base(recordRel)), src, 0o644); err != nil {
		return err
	}
	return s.useTree(tmp, true, fixture)
}

func (s *lerState) readTreeFile(rel string) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
	return lerNorm(string(b)), err
}

func (s *lerState) closureReads(line string) error {
	src, err := s.readTreeFile(closure.ClosureRecordPath(lerStory))
	if err != nil {
		return err
	}
	d := closure.Stories[lerStory].Milestone.ReadDeclaration([]byte(src))
	want := strings.TrimSpace(strings.TrimPrefix(line, "M3 reached:"))
	if d.Count != 1 || d.Value != want {
		return fmt.Errorf("closure record declares %q (%d lines), want exactly one %q", d.Value, d.Count, line)
	}
	return nil
}

func (s *lerState) recordReads(stage, line string) error {
	rec, err := closure.ReadRecord(s.root, lerStory, stage)
	if err != nil {
		return err
	}
	if got := "Closure status: " + rec.StatusValue; got != line {
		return fmt.Errorf("%s reads %q, want %q", rec.Path, got, line)
	}
	return nil
}

func (s *lerState) runCmd(cmd string) error {
	if s.root == "" {
		return errors.New("no tree selected")
	}
	args := strings.Fields(strings.TrimPrefix(strings.TrimSuffix(cmd, " --root <tree>"), "harness-gate "))
	r, err := lerExec(append(args, "--root", s.root)...)
	if err != nil {
		return err
	}
	r.stdout = lerNorm(r.stdout)
	s.run, s.ran = &r, true
	fmt.Fprintf(&s.transcript, "== %s: %s (exit %d)\n%s", filepath.Base(s.fixture), strings.Join(args, " "), r.code, r.stdout)
	if r.stderr != "" {
		fmt.Fprintf(&s.transcript, "stderr: %s", r.stderr)
	}
	return nil
}

func (s *lerState) checkRun() error {
	if !s.ran || s.run == nil {
		return errors.New("no harness-gate command ran")
	}
	return nil
}

func (s *lerState) exits(code int) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	if s.run.code != code {
		return fmt.Errorf("harness-gate %s exited %d, want %d\nstdout:\n%sstderr:\n%s", strings.Join(s.run.args, " "), s.run.code, code, s.run.stdout, s.run.stderr)
	}
	return nil
}

func (s *lerState) stdoutReports(text string) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	if !strings.Contains(s.run.stdout, text) {
		return fmt.Errorf("stdout does not report %q:\n%s", text, s.run.stdout)
	}
	return nil
}

func (s *lerState) firstLine(want string) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	if got, _, _ := strings.Cut(s.run.stdout, "\n"); got != want {
		return fmt.Errorf("first line is %q, want %q", got, want)
	}
	return nil
}

func (s *lerState) blockerCount(n int) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	if got := lerBlockers(s.run.stdout); len(got) != n {
		return fmt.Errorf("%d blockers, want %d:\n%s", len(got), n, s.run.stdout)
	}
	return nil
}

func (s *lerState) blockerNames(text string) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	for _, b := range lerBlockers(s.run.stdout) {
		if strings.Contains(b, text) {
			return nil
		}
	}
	return fmt.Errorf("no blocker names %q:\n%s", text, s.run.stdout)
}

func (s *lerState) stdoutGolden(rel string) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	want, err := lerReadModuleFile(rel)
	if err != nil {
		return err
	}
	if s.run.stdout != want {
		return fmt.Errorf("stdout differs from %s\n--- got\n%s--- want\n%s", rel, s.run.stdout, want)
	}
	return nil
}

func (s *lerState) transcriptGolden(rel string) error {
	want, err := lerReadModuleFile(rel)
	if err != nil {
		return err
	}
	if got := s.transcript.String(); got != want {
		return fmt.Errorf("transcript differs from %s\n--- got\n%s--- want\n%s", rel, got, want)
	}
	return nil
}

func (s *lerState) stdoutSection(head, rel string) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	g, err := lerReadModuleFile(rel)
	if err != nil {
		return err
	}
	i := strings.Index(g, head+"\n")
	if i < 0 {
		return fmt.Errorf("%s has no section %q", rel, head)
	}
	want := g[i+len(head)+1:]
	if j := strings.Index(want, "\n$ "); j >= 0 {
		want = want[:j+1]
	}
	if s.run.stdout != want {
		return fmt.Errorf("stdout differs from the %q section of %s\n--- got\n%s--- want\n%s", head, rel, s.run.stdout, want)
	}
	return nil
}

// stageRecords reads every M3 stage record of the selected tree in-process, as an oracle
// independent of the gate's output.
func (s *lerState) stageRecords() ([]*closure.Record, error) {
	var out []*closure.Record
	for _, st := range closure.Stories[lerStory].Stages {
		rec, err := closure.ReadRecord(s.root, lerStory, st)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func (s *lerState) noMissingRow() error {
	recs, err := s.stageRecords()
	if err != nil {
		return err
	}
	story := closure.Stories[lerStory]
	var problems []string
	for i, rec := range recs {
		ob := story.Obligations[story.Stages[i]]
		for _, m := range ob.Missing(rec, true) {
			problems = append(problems, rec.Path+": "+m)
		}
		// Exactly the owed scenario rows: no extra row beyond what m3Obligations owes.
		if got, want := len(rec.Scenarios.Rows), len(ob.Scenarios); got != want {
			problems = append(problems, fmt.Sprintf("%s: %d scenario rows, m3Obligations owes %d", rec.Path, got, want))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("owed rows missing:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

func (s *lerState) noShapeProblem() error {
	recs, err := s.stageRecords()
	if err != nil {
		return err
	}
	var problems []string
	for _, rec := range recs {
		problems = append(problems, closure.ShapeProblems(rec)...)
	}
	if len(problems) > 0 {
		return fmt.Errorf("shape problems:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

func (s *lerState) everyRecordReads(line string) error {
	recs, err := s.stageRecords()
	if err != nil {
		return err
	}
	for _, rec := range recs {
		if rec.Status != closure.StatusOpen || "Closure status: "+rec.StatusValue != line {
			return fmt.Errorf("%s reads %q, want %q", rec.Path, "Closure status: "+rec.StatusValue, line)
		}
	}
	return nil
}

func (s *lerState) noDeclarationProblem() error {
	x, err := acceptance.ReadIndex(s.root)
	if err != nil {
		return err
	}
	recs, err := s.stageRecords()
	if err != nil {
		return err
	}
	story := closure.Stories[lerStory]
	byStage := map[string]*closure.Record{}
	for i, rec := range recs {
		byStage[story.Stages[i]] = rec
	}
	rel := closure.ClosureRecordPath(lerStory)
	src, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if p := story.DeclarationProblems(rel, src, x, byStage); len(p) > 0 {
		return fmt.Errorf("declaration problems: %q", p)
	}
	if err := s.checkRun(); err != nil {
		return err
	}
	if strings.Contains(s.run.stdout, "reached") {
		return fmt.Errorf("records output names a declaration problem:\n%s", s.run.stdout)
	}
	return nil
}

func (s *lerState) closureLine(n int, want string) error {
	src, err := s.readTreeFile(closure.ClosureRecordPath(lerStory))
	if err != nil {
		return err
	}
	lines := strings.Split(src, "\n")
	if n < 1 || n > len(lines) || strings.TrimSpace(lines[n-1]) != want {
		return fmt.Errorf("line %d of %s is not %q", n, closure.ClosureRecordPath(lerStory), want)
	}
	return nil
}

func (s *lerState) treeUnchanged() error {
	if s.fixture == "" {
		return errors.New("no committed fixture tree selected")
	}
	now, err := lerHashTree(s.fixture)
	if err != nil {
		return err
	}
	if len(now) != len(s.hashes) {
		return fmt.Errorf("%s: %d files, %d before", s.fixture, len(now), len(s.hashes))
	}
	for k, h := range s.hashes {
		if now[k] != h {
			return fmt.Errorf("%s: %s changed", s.fixture, k)
		}
	}
	return nil
}

func InitializeScenario_m3_entry_and_evidence_scaffolding_m3_live_evidence_records_opened_at_entry(ctx *godog.ScenarioContext) {
	s := &lerState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		s.reset()
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.reset()
		return c, nil
	})

	ctx.Step(`^the committed M3 evidence records$`, s.liveRecords)
	ctx.Step(`^the committed fixture tree "([^"]*)" laid over "([^"]*)"$`, s.fixtureOver)
	ctx.Step(`^a copy of the committed fixture tree "([^"]*)" plus the M3 record "([^"]*)"$`, s.copyPlusRecord)
	ctx.Step(`^the M3 closure record reads "([^"]*)"$`, s.closureReads)
	ctx.Step(`^the M3 record "([^"]*)" reads "([^"]*)"$`, s.recordReads)
	ctx.Step(`^"(harness-gate [^"]*)" runs(?: on them)?$`, s.runCmd)
	ctx.Step(`^it exits (\d+)$`, s.exits)
	ctx.Step(`^its stdout reports "([^"]*)"$`, s.stdoutReports)
	ctx.Step(`^its first line is "([^"]*)"$`, s.firstLine)
	ctx.Step(`^its blockers are exactly (\d+)$`, s.blockerCount)
	ctx.Step(`^a blocker names "((?:[^"\\]|\\.)*)"$`, func(text string) error {
		return s.blockerNames(strings.ReplaceAll(text, `\"`, `"`))
	})
	ctx.Step(`^its stdout equals the committed "([^"]*)"$`, s.stdoutGolden)
	ctx.Step(`^the transcript equals the committed "([^"]*)"$`, s.transcriptGolden)
	ctx.Step(`^its stdout equals the "([^"]*)" section of "([^"]*)"$`, s.stdoutSection)
	ctx.Step(`^no stage record misses a row m3Obligations owes$`, s.noMissingRow)
	ctx.Step(`^no stage record has a shape problem$`, s.noShapeProblem)
	ctx.Step(`^every stage record reads "([^"]*)"$`, s.everyRecordReads)
	ctx.Step(`^the closure record has no declaration problem$`, s.noDeclarationProblem)
	ctx.Step(`^line (\d+) of the M3 closure record reads "([^"]*)"$`, s.closureLine)
	ctx.Step(`^the committed fixture tree is unchanged$`, s.treeUnchanged)
}

func TestE2E_m3_entry_and_evidence_scaffolding_m3_live_evidence_records_opened_at_entry(t *testing.T) {
	t.Cleanup(func() {
		if lerGateBin != "" {
			_ = os.RemoveAll(filepath.Dir(lerGateBin))
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_m3_entry_and_evidence_scaffolding_m3_live_evidence_records_opened_at_entry,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"m3_entry_and_evidence_scaffolding_m3_live_evidence_records_opened_at_entry.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
