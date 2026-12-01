//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

const (
	s512EvDir     = "docs/stories/harness-DSH-M3/evidence"
	s512Open      = "Closure status: open"
	s512Entry     = `harness-gate entry: harness:DSH-M3 DH-S-22: the entry does not hold (M3-DEC-1; impl.md DH-S-22 "Entry"); no run may start, `
	s512FixtureMn = "testdata/closure/m3/"
)

var (
	s512SHA          = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	s512BuiltThrough = regexp.MustCompile(`(?m)^built-through:\s*(\S+)\s*$`)
	s512NotReached   = regexp.MustCompile(`(?m)^M3 reached: no\.?\s*$`)
	s512Reached      = regexp.MustCompile(`(?m)^M3 reached: yes\.?\s*$`)
	// The M3 stages; built-through may reach one only once its record closes (impl.md
	// sec. 3.3: a stage raises built-through when it closes).
	s512M3Stages = []string{"DH-S-19", "DH-S-20", "DH-S-21", "DH-S-22"}
	// The closing PR's commands, in the order the golden transcript records them.
	s512Cmds = map[string][]string{
		"ready":     {"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-22"},
		"close":     {"close", "--story", "harness:DSH-M3", "--stage", "DH-S-22"},
		"records":   {"records", "--story", "harness:DSH-M3"},
		"milestone": {"milestone", "--story", "harness:DSH-M3"},
	}
)

type s512Run struct {
	args   []string
	code   int
	stdout string
}

type s512State struct {
	repo, mod string
	tree      string
	tmpDirs   []string
	hashes    map[string]map[string][32]byte
	runs      []*s512Run
	byName    map[string]*s512Run
	problems  []string
	checked   bool
}

func (s *s512State) init() error {
	mod, err := m3rModuleRoot()
	if err != nil {
		return err
	}
	s.mod, s.repo = mod, filepath.Dir(filepath.Dir(mod))
	if _, err := os.Stat(filepath.Join(s.repo, filepath.FromSlash(acceptance.IndexPath))); err != nil {
		return fmt.Errorf("repository root %s holds no acceptance index: %v", s.repo, err)
	}
	return nil
}

// s512Gate runs the built gate with --root root; exit 2 (usage or internal error) is
// never an answer.
func s512Gate(root string, args ...string) (*s512Run, error) {
	bin, err := m3rBuildGate()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, append(append([]string{}, args...), "--root", root)...)
	cmd.Env = m3rEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("run %s: %w", strings.Join(args, " "), err)
		}
		code = exit.ExitCode()
	}
	if code == 2 || stderr.Len() != 0 {
		return nil, fmt.Errorf("%s exits %d\nstdout:\n%sstderr:\n%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
	}
	return &s512Run{args, code, stdout.String()}, nil
}

func s512Read(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.ReplaceAll(string(b), "\r\n", "\n"), err
}

// s512Entered lays the M3 fixture tree over a private copy of testdata/entry/m3/m2_closed
// (as m3close_test.go's m3EnteredTree does), so the M3 entry holds (M3-DEC-1) and the
// tree is judged on its M3 records alone. The committed trees are hashed first.
func (s *s512State) s512Entered(name string) (string, error) {
	src := filepath.Join(s.mod, "testdata", "closure", "m3", name)
	base := filepath.Join(s.mod, "testdata", "entry", "m3", "m2_closed")
	for _, d := range []string{base, src} {
		if _, seen := s.hashes[d]; !seen {
			h, err := m3rHashTree(d)
			if err != nil {
				return "", err
			}
			s.hashes[d] = h
		}
	}
	tmp, err := os.MkdirTemp("", "s512-entered-")
	if err != nil {
		return "", err
	}
	s.tmpDirs = append(s.tmpDirs, tmp)
	if err := os.CopyFS(tmp, os.DirFS(base)); err != nil {
		return "", err
	}
	if err := os.CopyFS(filepath.Join(tmp, "docs"), os.DirFS(filepath.Join(src, "docs"))); err != nil {
		return "", fmt.Errorf("copy %s: %w", src, err)
	}
	idx := func(dir string) string { return filepath.Join(dir, filepath.FromSlash(acceptance.IndexPath)) }
	m2, err := s512Read(idx(tmp))
	if err != nil {
		return "", err
	}
	m3, err := s512Read(idx(src))
	if err != nil {
		return "", err
	}
	head, _, ok := strings.Cut(m2, "  # M3 stages\n")
	_, stages, ok2 := strings.Cut(m3, "\nstages:\n")
	if !ok || !ok2 {
		return "", fmt.Errorf("cannot merge the indexes of m2_closed and %s", name)
	}
	if err := os.WriteFile(idx(tmp), []byte(head+stages), 0o644); err != nil {
		return "", err
	}
	return tmp, nil
}

func s512Record(root, file string) string {
	return filepath.Join(root, filepath.FromSlash(s512EvDir), file)
}

// s512Blockers are the "  - " lines of a gate report.
func s512Blockers(stdout string) []string {
	var out []string
	for _, l := range strings.Split(stdout, "\n") {
		if b, ok := strings.CutPrefix(l, "  - "); ok {
			out = append(out, b)
		}
	}
	return out
}

// s512Table is the first table under the heading line, one map per row keyed by the
// lower-cased header, cells trimmed of spaces and backticks.
func s512Table(src, heading string) []map[string]string {
	lines := strings.Split(src, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == heading })
	if start < 0 {
		return nil
	}
	var header []string
	var rows []map[string]string
	for _, l := range lines[start+1:] {
		tl := strings.TrimSpace(l)
		if strings.HasPrefix(tl, "#") || (header != nil && !strings.HasPrefix(tl, "|")) {
			break
		}
		if !strings.HasPrefix(tl, "|") || strings.HasPrefix(strings.ReplaceAll(tl, " ", ""), "|---") {
			continue
		}
		c := strings.Split(strings.Trim(tl, "|"), "|")
		for i := range c {
			c[i] = strings.Trim(strings.TrimSpace(c[i]), "`")
		}
		if header == nil {
			header = c
			for i := range header {
				header[i] = strings.ToLower(header[i])
			}
			continue
		}
		r := map[string]string{}
		for i, h := range header {
			if i < len(c) {
				r[h] = c[i]
			}
		}
		rows = append(rows, r)
	}
	return rows
}

// s512OpenLegs are "ID [variant]" of the record's scenario rows whose result is not
// passed: on a record whose 22.1..22.11 rows passed, exactly the 22.12 legs.
func s512OpenLegs(src string) []string {
	var out []string
	for _, r := range s512Table(src, "## Scenarios") {
		if r["result"] != "passed" {
			out = append(out, r["scenario"]+" ["+r["variant"]+"]")
		}
	}
	return out
}

// ---- Scenario: Closure line follows the record ----

func (s *s512State) givenFixture(rel string) error {
	name, ok := strings.CutPrefix(rel, s512FixtureMn)
	if !ok {
		return fmt.Errorf("fixture %q is not under %s", rel, s512FixtureMn)
	}
	tree, err := s.s512Entered(name)
	if err != nil {
		return err
	}
	s.tree = tree
	return nil
}

func (s *s512State) recordOpen(line string) error {
	src, err := s512Read(s512Record(s.tree, "DH-S-22.md"))
	if err != nil {
		return err
	}
	if !strings.Contains(src, "\n"+line+"\n") {
		return fmt.Errorf("DH-S-22.md does not read %q", line)
	}
	steps := s512Table(src, "## Steps")
	if len(steps) != 12 {
		return fmt.Errorf("DH-S-22.md has %d step rows, want 12 (22.1..22.12)", len(steps))
	}
	for i, r := range steps {
		want := fmt.Sprintf("22.%d", i+1)
		if r["step"] != want {
			return fmt.Errorf("step row %d is %q, want %s", i, r["step"], want)
		}
		if has := s512SHA.MatchString(r["commit"]); has != (want != "22.12") {
			return fmt.Errorf("step %s commit %q: want a commit on 22.1..22.11 and none on 22.12", want, r["commit"])
		}
	}
	legs := s512OpenLegs(src)
	if len(legs) == 0 || !slices.Contains(legs, "DH-E-UICONV-1 [firefox]") || !slices.Contains(legs, "DH-E-UICONV-1 [safari]") {
		return fmt.Errorf("the record's open rows %q do not hold the DH-E-UICONV-1 Firefox and Safari legs", legs)
	}
	for _, l := range legs {
		if !strings.HasSuffix(l, " [firefox]") && !strings.HasSuffix(l, " [safari]") {
			return fmt.Errorf("open row %s is not a 22.12 Firefox or Safari leg", l)
		}
	}
	return nil
}

func (s *s512State) closureDeclares(decl string) error {
	src, err := s512Read(s512Record(s.tree, "closure.md"))
	if err != nil {
		return err
	}
	if decl != "M3 reached: no" || !s512NotReached.MatchString(src) {
		return fmt.Errorf("closure.md does not declare %q", decl)
	}
	return nil
}

func (s *s512State) runsOnTree(cmdline string) error {
	rest, ok := strings.CutPrefix(cmdline, "harness-gate ")
	if !ok {
		return fmt.Errorf("not a harness-gate command: %q", cmdline)
	}
	name, _, _ := strings.Cut(rest, " ")
	want, ok := s512Cmds[name]
	if !ok || rest != strings.Join(want, " ") {
		return fmt.Errorf("unexpected command %q", cmdline)
	}
	run, err := s512Gate(s.tree, want...)
	if err != nil {
		return err
	}
	s.runs = append(s.runs, run)
	s.byName[name] = run
	return nil
}

func (s *s512State) run(name string) (*s512Run, error) {
	r, ok := s.byName[name]
	if !ok {
		return nil, fmt.Errorf("%s has not run on the tree", name)
	}
	return r, nil
}

func (s *s512State) readyNamesOpenRows() error {
	r, err := s.run("ready")
	if err != nil {
		return err
	}
	src, err := s512Read(s512Record(s.tree, "DH-S-22.md"))
	if err != nil {
		return err
	}
	want := s512OpenLegs(src)
	var got []string
	for _, b := range s512Blockers(r.stdout) {
		leg, _, _ := strings.Cut(b, ": ")
		got = append(got, leg)
	}
	if r.code != 1 || !slices.Equal(got, want) {
		return fmt.Errorf("ready exits %d naming %q, want 1 naming exactly %q\n%s", r.code, got, want, r.stdout)
	}
	if !strings.Contains(r.stdout, "DH-E-UICONV-1 [firefox]") || !strings.Contains(r.stdout, "DH-E-UICONV-1 [safari]") {
		return fmt.Errorf("ready does not name DH-E-UICONV-1 (M3-DEC-4)\n%s", r.stdout)
	}
	return nil
}

func (s *s512State) statusStillOpen(line string) error {
	src, err := s512Read(s512Record(s.tree, "DH-S-22.md"))
	if err != nil {
		return err
	}
	if !strings.Contains(src, "\n"+line+"\n") || strings.Contains(src, "\nClosure status: closed") {
		return fmt.Errorf("after ready, DH-S-22.md does not read %q", line)
	}
	return nil
}

func (s *s512State) closeRefuses(reason string) error {
	r, err := s.run("close")
	if err != nil {
		return err
	}
	if reason != closure.NotYetClosed || r.code != 1 || !strings.Contains(r.stdout, "REFUSED "+reason) {
		return fmt.Errorf("close exits %d, want 1 refusing %s\n%s", r.code, reason, r.stdout)
	}
	if !strings.Contains(r.stdout, "the status line reads open") {
		return fmt.Errorf("close does not name the open status line\n%s", r.stdout)
	}
	return nil
}

func (s *s512State) recordsZero() error {
	r, err := s.run("records")
	if err != nil {
		return err
	}
	if r.code != 0 {
		return fmt.Errorf("records exits %d, want 0 (M3 reached: no is valid shape)\n%s", r.code, r.stdout)
	}
	return nil
}

func (s *s512State) milestoneRefuses(verdict string) error {
	r, err := s.run("milestone")
	if err != nil {
		return err
	}
	b := s512Blockers(r.stdout)
	if r.code != 1 || !strings.Contains(r.stdout, verdict) || len(b) != 1 {
		return fmt.Errorf("milestone exits %d with %d blocker(s), want 1 printing %q with one blocker\n%s", r.code, len(b), verdict, r.stdout)
	}
	if !strings.Contains(b[0], "DH-S-22 is not closed ("+closure.NotYetClosed+")") {
		return fmt.Errorf("milestone blocker does not refuse DH-S-22 as %s: %s", closure.NotYetClosed, b[0])
	}
	_, open, ok := strings.Cut(b[0], "open steps: ")
	if !ok || !strings.HasPrefix(open, "22.12 (") || strings.Count(open, "(") != 1 {
		return fmt.Errorf("milestone open steps %q, want 22.12 alone", open)
	}
	if !strings.Contains(open, "DH-E-UICONV-1 [firefox]") || !strings.Contains(open, "DH-E-UICONV-1 [safari]") {
		return fmt.Errorf("milestone does not name DH-E-UICONV-1 under 22.12: %s", open)
	}
	return nil
}

func (s *s512State) transcriptGolden(rel string) error {
	if len(s.runs) != 4 {
		return fmt.Errorf("%d runs, want the four of the closing PR", len(s.runs))
	}
	var got strings.Builder
	for _, r := range s.runs {
		fmt.Fprintf(&got, "$ harness-gate %s\nexit %d\n%s\n", strings.Join(r.args, " "), r.code, r.stdout)
	}
	want, err := s512Read(filepath.Join(s.mod, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if got.String() != want {
		return fmt.Errorf("the transcript differs from %s\n--- got\n%s--- want\n%s", rel, got.String(), want)
	}
	return nil
}

// liveFollows is state-relative over the repository. While the live DH-S-22 record is
// absent the M3 entry must refuse on its prerequisites (M3-DEC-1: the record may not
// precede it), ready and close must name the missing record and milestone must refuse.
// Once present: while ready is not met (22.12 open) close refuses not-yet-closed,
// records exits 0, milestone refuses naming 22.12 and DH-E-UICONV-1, and closure.md
// reads "M3 reached: no"; whatever the state, closure.md declares "M3 reached: yes"
// only when milestone exits 0.
func (s *s512State) liveFollows() error {
	runs := map[string]*s512Run{}
	for name, args := range s512Cmds {
		r, err := s512Gate(s.repo, args...)
		if err != nil {
			return fmt.Errorf("live: %v", err)
		}
		runs[name] = r
	}
	ready, cls, rec, ms := runs["ready"], runs["close"], runs["records"], runs["milestone"]
	if ms.code == 0 {
		if src, err := s512Read(s512Record(s.repo, "closure.md")); err != nil || !s512Reached.MatchString(src) {
			return fmt.Errorf("live milestone exits 0 but closure.md does not declare \"M3 reached: yes\"\n%s", ms.stdout)
		}
	} else if src, err := s512Read(s512Record(s.repo, "closure.md")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	} else if err == nil && s512Reached.MatchString(src) {
		return fmt.Errorf("live closure.md declares \"M3 reached: yes\" but milestone exits %d\n%s", ms.code, ms.stdout)
	}
	if _, err := os.Stat(s512Record(s.repo, "DH-S-22.md")); errors.Is(err, os.ErrNotExist) {
		entry, err := s512Gate(s.repo, "entry", "--story", "harness:DSH-M3", "--stage", "DH-S-22")
		if err != nil {
			return fmt.Errorf("live entry: %v", err)
		}
		if entry.code != 1 || !strings.HasPrefix(entry.stdout, s512Entry) || len(s512Blockers(entry.stdout)) == 0 {
			return fmt.Errorf("no live DH-S-22 record, yet the M3 entry does not refuse on its prerequisites (exit %d)\n%s", entry.code, entry.stdout)
		}
		missing := "no evidence record " + s512EvDir + "/DH-S-22.md"
		for name, r := range map[string]*s512Run{"ready": ready, "close": cls, "milestone": ms} {
			if r.code != 1 || !strings.Contains(r.stdout, missing) {
				return fmt.Errorf("no live DH-S-22 record: %s exits %d, want 1 naming it\n%s", name, r.code, r.stdout)
			}
		}
		if !strings.Contains(ms.stdout, "M3: REFUSED") {
			return fmt.Errorf("no live DH-S-22 record, yet milestone does not refuse M3\n%s", ms.stdout)
		}
		return nil
	} else if err != nil {
		return err
	}
	if ready.code == 0 {
		return nil
	}
	if !strings.Contains(ready.stdout, "DH-E-UICONV-1 [") {
		return fmt.Errorf("live ready DH-S-22 exits %d without naming DH-E-UICONV-1\n%s", ready.code, ready.stdout)
	}
	if cls.code != 1 || !strings.Contains(cls.stdout, "REFUSED "+closure.NotYetClosed) {
		return fmt.Errorf("live close DH-S-22 exits %d, want 1 refusing %s while ready is not met\n%s", cls.code, closure.NotYetClosed, cls.stdout)
	}
	if rec.code != 0 {
		return fmt.Errorf("live records exits %d, want 0\n%s", rec.code, rec.stdout)
	}
	for _, w := range []string{"M3: REFUSED", "22.12 (", "DH-E-UICONV-1 ["} {
		if ms.code != 1 || !strings.Contains(ms.stdout, w) {
			return fmt.Errorf("live milestone exits %d, want 1 naming %q\n%s", ms.code, w, ms.stdout)
		}
	}
	src, err := s512Read(s512Record(s.repo, "DH-S-22.md"))
	if err != nil {
		return err
	}
	if !strings.Contains(src, "\n"+s512Open+"\n") {
		return errors.New("live DH-S-22.md does not read \"Closure status: open\" while ready is not met")
	}
	if cl, err := s512Read(s512Record(s.repo, "closure.md")); err != nil || !s512NotReached.MatchString(cl) {
		return errors.New("live closure.md does not declare \"M3 reached: no\" while 22.12 is open (M3-DOD-7)")
	}
	return nil
}

func (s *s512State) fixturesUnchanged() error {
	if len(s.hashes) == 0 {
		return errors.New("no fixture tree was hashed")
	}
	for dir, before := range s.hashes {
		after, err := m3rHashTree(dir)
		if err != nil {
			return err
		}
		if len(after) != len(before) {
			return fmt.Errorf("%s: %d files after the runs, %d before", dir, len(after), len(before))
		}
		for f, h := range before {
			if after[f] != h {
				return fmt.Errorf("%s/%s changed during the runs", dir, f)
			}
		}
	}
	return nil
}

// ---- Scenario: Index not ahead of evidence ----

// s512IndexAhead is the index check: every M3 stage at or below built-through must
// have a record that close accepts (--built for DH-S-19..21); a stage past the last
// closed one is never marked built. One problem per stage marked built too early.
func s512IndexAhead(root string) ([]string, error) {
	src, err := s512Read(filepath.Join(root, filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		return nil, err
	}
	m := s512BuiltThrough.FindStringSubmatch(src)
	if m == nil {
		return nil, errors.New("the index has no built-through line")
	}
	through, ok := acceptance.StageNumber(m[1])
	if !ok {
		return nil, fmt.Errorf("built-through %q is not a stage ID", m[1])
	}
	var out []string
	for _, stage := range s512M3Stages {
		if n, _ := acceptance.StageNumber(stage); n > through {
			continue
		}
		args := []string{"close", "--story", "harness:DSH-M3", "--stage", stage}
		if stage != "DH-S-22" {
			args = append(args, "--built")
		}
		r, err := s512Gate(root, args...)
		if err != nil {
			return nil, err
		}
		if r.code != 0 {
			first, _, _ := strings.Cut(r.stdout, "\n")
			out = append(out, fmt.Sprintf("built-through %s marks %s built, but close exits %d: %s", m[1], stage, r.code, first))
		}
	}
	return out, nil
}

func (s *s512State) givenIndex(rel string) error {
	if rel != acceptance.IndexPath {
		return fmt.Errorf("index %q, want %q", rel, acceptance.IndexPath)
	}
	if _, err := acceptance.ReadIndex(s.repo); err != nil {
		return fmt.Errorf("the committed acceptance index does not load: %v", err)
	}
	return nil
}

func (s *s512State) indexCheck() error {
	p, err := s512IndexAhead(s.repo)
	if err != nil {
		return err
	}
	s.problems, s.checked = p, true
	return nil
}

func (s *s512State) notAhead() error {
	if !s.checked {
		return errors.New("the index check has not run")
	}
	if len(s.problems) != 0 {
		return fmt.Errorf("the live index is ahead of the evidence:\n%s", strings.Join(s.problems, "\n"))
	}
	return nil
}

func (s *s512State) fixtureHolds(name string) error {
	root, err := s.s512Entered(name)
	if err != nil {
		return err
	}
	p, err := s512IndexAhead(root)
	if err != nil {
		return err
	}
	if len(p) != 0 {
		return fmt.Errorf("%s: %q", name, p)
	}
	return nil
}

func (s *s512State) fixtureRaised(name, through, stages string) error {
	root, err := s.s512Entered(name)
	if err != nil {
		return err
	}
	idx := filepath.Join(root, filepath.FromSlash(acceptance.IndexPath))
	src, err := s512Read(idx)
	if err != nil {
		return err
	}
	if !s512BuiltThrough.MatchString(src) {
		return fmt.Errorf("%s index has no built-through line", name)
	}
	if err := os.WriteFile(idx, []byte(s512BuiltThrough.ReplaceAllString(src, "built-through: "+through)), 0o644); err != nil {
		return err
	}
	got, err := s512IndexAhead(root)
	if err != nil {
		return err
	}
	want := strings.Split(stages, ", ")
	if len(got) != len(want) {
		return fmt.Errorf("built-through %s: %d problems %q, want one per %v", through, len(got), got, want)
	}
	for i, stage := range want {
		if !strings.Contains(got[i], "marks "+stage+" built") {
			return fmt.Errorf("problem %d %q does not name %s", i, got[i], stage)
		}
	}
	return nil
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_s_22_record_and_m3_closure(ctx *godog.ScenarioContext) {
	s := &s512State{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = s512State{hashes: map[string]map[string][32]byte{}, byName: map[string]*s512Run{}}
		return c, s.init()
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range s.tmpDirs {
			_ = os.RemoveAll(d)
		}
		return c, err
	})

	ctx.Step(`^the DH-S-22 fixture tree "([^"]*)" entered over the closed M2 tree$`, s.givenFixture)
	ctx.Step(`^its DH-S-22 record reads "([^"]*)" with steps 22\.1\.\.22\.11 carrying commits and step 22\.12 without one$`, s.recordOpen)
	ctx.Step(`^its closure record declares "([^"]*)"$`, s.closureDeclares)
	ctx.Step(`^"([^"]*)" runs on the tree$`, s.runsOnTree)
	ctx.Step(`^ready exits 1 naming exactly the open 22\.12 rows of the record, DH-E-UICONV-1 among them$`, s.readyNamesOpenRows)
	ctx.Step(`^the DH-S-22 status line still reads "([^"]*)"$`, s.statusStillOpen)
	ctx.Step(`^close exits 1 refusing "([^"]*)"$`, s.closeRefuses)
	ctx.Step(`^records exits 0$`, s.recordsZero)
	ctx.Step(`^milestone exits 1 printing "([^"]*)" with step 22\.12 and DH-E-UICONV-1 among its blockers and no other open step$`, s.milestoneRefuses)
	ctx.Step(`^the transcript of the four runs equals "([^"]*)"$`, s.transcriptGolden)
	ctx.Step(`^over the live repository the closure commands follow the committed record and milestone attainment is not claimed$`, s.liveFollows)
	ctx.Step(`^the committed S22 fixture trees are unchanged$`, s.fixturesUnchanged)

	ctx.Step(`^the committed acceptance index "([^"]*)" of the repository$`, s.givenIndex)
	ctx.Step(`^the index check compares built-through with the M3 stage records$`, s.indexCheck)
	ctx.Step(`^no step past the last passed one is marked built$`, s.notAhead)
	ctx.Step(`^over the fixture tree "([^"]*)" the index check holds$`, s.fixtureHolds)
	ctx.Step(`^over the fixture tree "([^"]*)" with built-through raised to "([^"]*)" the index check names "([^"]*)"$`, s.fixtureRaised)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_s_22_record_and_m3_closure(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_s_22_record_and_m3_closure,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_s_22_record_and_m3_closure.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("DH-S-22 record and M3 closure scenarios failed")
	}
}
