//go:build e2e

package e2e

// The Stage 5.11 suite (implementation-plan Stage 5.11, impl.md step 22.12,
// TC-25m). The Firefox scenarios drive the DH-E-UIKIT-5 manual binding's
// recorder (s22RecordWalk, s22_steps_test.go) against the committed written
// checklist, writing into a scratch git tree so no row reaches the live
// evidence/ before the M3 entry (M3-DEC-1): over committed fixture walks
// (testdata/s511_walks) for the manual path, and over the operator's own walk
// file on the lane machine's firefox-geckodriver service -- Firefox from
// DSH_FIREFOX, geckodriver on PATH -- never a made-up walk. The "22.12 stays
// open" scenario runs the harness-gate built from
// this checkout over the committed manual_row fixture with its fourteen 22.12
// legs in the Stage 5.11 form (golden) and over the live record (state-relative).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

const (
	s511Feature = "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_firefox_and_safari_checklist.feature"
	// s511Fixture is the committed harness-gate tree whose DH-S-22 record closes
	// with the fourteen 22.12 legs, relative to tools/harness-gate.
	s511Fixture = "testdata/closure/m3/manual_row"
	s511Golden  = "testdata/s511_step12_open.golden"
	s511Record  = "docs/stories/harness-DSH-M3/evidence/DH-S-22.md"
	// s511Walks holds the committed fixture walk of each 22.12 row, and
	// s511Firefox is the Firefox the fixture examples declare for them.
	s511Walks   = "testdata/s511_walks/"
	s511Firefox = "Mozilla Firefox 140.0.2"
	s511Safari  = "not run (macos-return-stage)"
	// s511Commit is the commit cell of the fixture's 22.12 legs.
	s511Commit = "0a1b2c3"
	// s511EntryRefusal heads the output of a DH-S-22 entry refused on its prerequisites.
	s511EntryRefusal = "harness-gate entry: harness:DSH-M3 DH-S-22: the entry does not hold"
)

var (
	s511Manual = regexp.MustCompile(`^manual \(Firefox (\S+); (\d+) items: (\d+) pass, (\d+) differ\)$`)
	s511Sha    = regexp.MustCompile(`^[0-9a-f]{7}$`)
)

var s511T testing.TB

// s511Judged is one ready DH-S-22 run.
type s511Judged struct {
	code           int
	stdout, stderr string
}

type s511Scenario struct {
	repo string

	// The Firefox walk. firefox is the --version line the recorder holds the
	// walk to: declared by a fixture example, or probed on the lane machine.
	fixture   bool
	firefox   string
	probeErr  error
	checklist string
	items     []string
	row       string
	walkPath  string
	walk      string
	result    string
	rowLine   string
	recordErr error
	runFile   string
	scratch   []string

	// The 22.12 gate run. walks is the [firefox] result the recorder wrote for
	// each row's committed fixture walk.
	walks map[string]string
	open  *s511Judged
}

// givenFixture takes a committed fixture walk in place of the operator's file,
// with the Firefox version the example declares. It proves the recorder's
// manual path; it is never evidence and never reaches the live evidence/.
func (s *s511Scenario) givenFixture(walk, row, firefox string) error {
	if !strings.HasPrefix(walk, "testdata/s511_walks/") {
		return fmt.Errorf("%s is not a committed fixture walk", walk)
	}
	if _, err := os.Stat(filepath.FromSlash(walk)); err != nil {
		return err
	}
	s.fixture, s.walkPath, s.row, s.firefox, s.probeErr = true, filepath.FromSlash(walk), row, firefox, nil
	return nil
}

// probe is the firefox-geckodriver preflight of the lane machine: Firefox from
// DSH_FIREFOX and geckodriver on PATH. Either missing makes the service absent,
// so the recorder writes "not run (firefox absent: ...)" whatever the walk says.
func (s *s511Scenario) probe(ctx context.Context) error {
	s.firefox, s.probeErr = s22FirefoxVersion(ctx)
	if s.probeErr == nil {
		if gecko, err := exec.LookPath("geckodriver"); err != nil {
			s.probeErr = fmt.Errorf("geckodriver is not on PATH (%v)", err)
		} else {
			s511T.Logf("firefox-geckodriver: %s, geckodriver %s", s.firefox, gecko)
		}
	}
	if s.probeErr != nil {
		s511T.Logf("firefox-geckodriver: absent (%v); every lane [firefox] row must read not run", s.probeErr)
	}
	return nil
}

func (s *s511Scenario) checklistItems(row string) error {
	if !slices.Contains(s22Step12Rows, row) {
		return fmt.Errorf("%s is not a step 22.12 row %v", row, s22Step12Rows)
	}
	if s.row != "" && s.row != row {
		return fmt.Errorf("the walk is of %s, not %s", s.row, row)
	}
	b, err := os.ReadFile(filepath.Join(s.repo, s22Checklist))
	if err != nil {
		return fmt.Errorf("the written checklist: %w", err)
	}
	s.checklist = strings.ReplaceAll(string(b), "\r\n", "\n")
	if s.items, err = s22ChecklistItems(s.checklist, row); err != nil {
		return err
	}
	if len(s.items) < 2 {
		return fmt.Errorf("the checklist gives %s %d items, want the flow's steps", row, len(s.items))
	}
	s.row = row
	return nil
}

// scratchTree is a git tree holding a copy of the acceptance index and the
// checklist, committed so the recorded commit cell is a clean SHA.
func (s *s511Scenario) scratchTree() (string, error) {
	root, err := os.MkdirTemp("", "s511-root-")
	if err != nil {
		return "", err
	}
	s.scratch = append(s.scratch, root)
	for _, rel := range []string{filepath.FromSlash(brgIndex), s22Checklist} {
		b, err := os.ReadFile(filepath.Join(s.repo, rel))
		if err != nil {
			return "", err
		}
		dst := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return "", err
		}
	}
	id := []string{"-c", "user.name=s511", "-c", "user.email=s511@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-q", "-m", "s511 scratch"}} {
		if _, err := brgGit(root, append(slices.Clone(id), args...)...); err != nil {
			return "", err
		}
	}
	return root, nil
}

func (s *s511Scenario) recordFixture() error {
	if !s.fixture {
		return errors.New("no fixture walk was given")
	}
	return s.record("S511_FIXTURE_WALK")
}

// recordLane records the operator's own walk file only; with the variable
// unset the recorder writes "not run (no Firefox walk recorded ...)".
func (s *s511Scenario) recordLane(row, env string) error {
	if row != s.row {
		return fmt.Errorf("the checklist was read for %s, not %s", s.row, row)
	}
	if !strings.Contains(s.checklist, env) {
		return fmt.Errorf("the checklist does not name the walk file %s", env)
	}
	s.walkPath = strings.TrimSpace(os.Getenv(env))
	if s.walkPath == "" {
		s511T.Logf("%s is unset: no operator walk of %s exists on this machine", env, row)
	}
	return s.record(env)
}

func (s *s511Scenario) record(env string) error {
	root, err := s.scratchTree()
	if err != nil {
		return err
	}
	if s.walkPath != "" {
		if b, err := os.ReadFile(s.walkPath); err == nil {
			s.walk = strings.ReplaceAll(string(b), "\r\n", "\n")
		}
	}
	var out bytes.Buffer
	s.recordErr = s22RecordWalk(s511T, root, &out, s.row, s.walkPath, env, s.firefox, s.probeErr)
	for _, l := range strings.Split(out.String(), "\n") {
		if v, ok := strings.CutPrefix(l, "row: "); ok {
			s.rowLine = strings.TrimSpace(v)
		}
	}
	if s.rowLine == "" {
		return fmt.Errorf("the recorder printed no row: line (err %v)\n%s", s.recordErr, out.String())
	}
	cells := s511Cells(s.rowLine)
	if len(cells) != 9 {
		return fmt.Errorf("row %q has %d cells, want 9", s.rowLine, len(cells))
	}
	s.result = cells[7]
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(brgRuns), strings.TrimPrefix(cells[8], "evidence/runs/")))
	if err != nil {
		return fmt.Errorf("the run file of %q: %w", s.rowLine, err)
	}
	s.runFile = strings.ReplaceAll(string(b), "\r\n", "\n")
	return nil
}

func s511Cells(row string) []string {
	cells := strings.Split(strings.Trim(strings.TrimSpace(row), "|"), "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

func (s *s511Scenario) rowForm(row string) error {
	cells := s511Cells(s.rowLine)
	kind, err := brgEvidenceKind(filepath.Join(s.repo, filepath.FromSlash(brgIndex)), row)
	if err != nil {
		return err
	}
	want := map[int]string{0: row, 1: "firefox", 2: "acceptance", 3: "required", 4: kind, 5: runtime.GOOS + "/" + runtime.GOARCH}
	for i, w := range want {
		if cells[i] != w {
			return fmt.Errorf("row %q: cell %d is %q, want %q", s.rowLine, i+1, cells[i], w)
		}
	}
	if !s511Sha.MatchString(cells[6]) {
		return fmt.Errorf("row %q: commit %q is not the scratch tree's clean commit", s.rowLine, cells[6])
	}
	if want := "commit: " + cells[6] + " (tree clean)\n"; !strings.Contains(s.runFile, want) {
		return fmt.Errorf("row %q: the run file holds no %q, so the recorded commit is not a clean tree:\n%s", s.rowLine, want, s.runFile)
	}
	if name := fmt.Sprintf("evidence/runs/%s-%s-firefox-%s.txt", brgStage, row, cells[6]); cells[8] != name {
		return fmt.Errorf("row %q: artifacts %q, want %q", s.rowLine, cells[8], name)
	}
	return nil
}

// rowReads checks the exact result cell; a manual result must also have let
// the recording step pass.
func (s *s511Scenario) rowReads(row, want string) error {
	if row != s.row {
		return fmt.Errorf("the walk is of %s, not %s", s.row, row)
	}
	if s.result != want {
		return fmt.Errorf("%s [firefox] reads %q, want %q", row, s.result, want)
	}
	if strings.HasPrefix(want, "manual (") && s.recordErr != nil {
		return fmt.Errorf("%s [firefox] reads manual but the recording step failed: %w", row, s.recordErr)
	}
	return nil
}

func (s *s511Scenario) recordingFailed() error {
	if s.recordErr == nil {
		return fmt.Errorf("the recording step passed with %s [firefox] reading %q", s.row, s.result)
	}
	return nil
}

// laneResult judges the lane row by what the machine provides: the service and
// the operator's walk present make "manual" the only acceptable result;
// otherwise the row must be "not run" naming the absent part and the
// recording step must fail, so no absent walk ever reads as evidence.
func (s *s511Scenario) laneResult(row string) error {
	switch {
	case s.probeErr != nil:
		if want := "not run (firefox absent: "; !strings.HasPrefix(s.result, want) {
			return fmt.Errorf("the firefox-geckodriver service is absent (%v) but %s [firefox] reads %q, want prefix %q", s.probeErr, row, s.result, want)
		}
	case s.walkPath == "":
		if want := "not run (no Firefox walk recorded: "; !strings.HasPrefix(s.result, want) {
			return fmt.Errorf("no operator walk of %s exists but its [firefox] row reads %q, want prefix %q", row, s.result, want)
		}
	default:
		if s.recordErr != nil {
			return fmt.Errorf("Firefox %s and the operator's walk %s are present but %s was not recorded manual: %w", s.firefox, s.walkPath, row, s.recordErr)
		}
		m := s511Manual.FindStringSubmatch(s.result)
		if m == nil {
			return fmt.Errorf("%s [firefox] reads %q, want manual (Firefox <version>; <n> items: <p> pass, <d> differ)", row, s.result)
		}
		if !slices.Contains(strings.Fields(s.firefox), m[1]) {
			return fmt.Errorf("%s [firefox] names Firefox %s, the lane machine has %s", row, m[1], s.firefox)
		}
		n, _ := strconv.Atoi(m[2])
		p, _ := strconv.Atoi(m[3])
		d, _ := strconv.Atoi(m[4])
		if n != len(s.items) || p+d != n {
			return fmt.Errorf("%s [firefox] reads %q, want one result for each of the %d checklist items", row, s.result, len(s.items))
		}
		return s.itemResults()
	}
	if s.recordErr == nil {
		return fmt.Errorf("%s [firefox] reads %q but the recording step passed", row, s.result)
	}
	s511T.Logf("NOT PROVEN on this machine: %s [firefox] reads %q (the operator's walk in Firefox is owed)", row, s.result)
	return nil
}

// runFileHolds checks the run file's header, row and walk, with the Firefox
// line the recorder writes: the --version line, or why the service is absent.
func (s *s511Scenario) runFileHolds(firefox string) error {
	if s.probeErr != nil {
		firefox = "absent (" + s.probeErr.Error() + ")"
	}
	for _, want := range []string{
		fmt.Sprintf("%s %s firefox (manual leg, TC-25m)\n", brgStage, s.row),
		"result: " + s.result + "\n",
		"row: " + s.rowLine + "\n",
		"walk:\nfirefox: " + firefox + "\n" + s.walk,
	} {
		if !strings.Contains(s.runFile, want) {
			return fmt.Errorf("the run file holds no %q:\n%s", want, s.runFile)
		}
	}
	return nil
}

func (s *s511Scenario) runFileFixture(firefox string) error { return s.runFileHolds(firefox) }

func (s *s511Scenario) runFileLane() error { return s.runFileHolds(s.firefox) }

// itemResults checks the run file holds one pass or differs line per item.
func (s *s511Scenario) itemResults() error {
	for _, it := range s.items {
		re := regexp.MustCompile(`(?m)^(pass: ` + regexp.QuoteMeta(it) + `|differs: ` + regexp.QuoteMeta(it) + ` -- \S.*)$`)
		if n := len(re.FindAllString(s.runFile, -1)); n != 1 {
			return fmt.Errorf("the run file holds %d results for checklist item %s, want 1", n, it)
		}
	}
	return nil
}

func (s *s511Scenario) itemResultsOf(row string) error {
	if row != s.row {
		return fmt.Errorf("the walk is of %s, not %s", s.row, row)
	}
	return s.itemResults()
}

// s511Rows are the fourteen 22.12 legs in the record's form (s22Row): each
// [firefox] leg reads firefox(id), each [safari] leg safari(id). Each leg's
// evidence kind is read from the fixture tree's acceptance index with
// brgEvidenceKind, as the recorder (s22Record) does.
func (s *s511Scenario) s511Rows(firefox, safari func(id string) string) (string, error) {
	index := filepath.Join(s.repo, "tools", "harness-gate", filepath.FromSlash(s511Fixture), filepath.FromSlash(brgIndex))
	kinds := map[string]string{}
	for _, id := range s22Step12Rows {
		kind, err := brgEvidenceKind(index, id)
		if err != nil {
			return "", fmt.Errorf("the evidence kind of %s in %s: %w", id, index, err)
		}
		kinds[id] = kind
	}
	var b strings.Builder
	for _, v := range []struct {
		variant string
		result  func(string) string
	}{{"firefox", firefox}, {"safari", safari}} {
		for _, id := range s22Step12Rows {
			name := fmt.Sprintf("%s-%s-%s-%s.txt", brgStage, id, v.variant, s511Commit)
			b.WriteString(s22Row(id, v.variant, kinds[id], "windows/amd64", s511Commit, v.result(id), name) + "\n")
		}
	}
	return b.String(), nil
}

func s511Each(result string) func(string) string { return func(string) string { return result } }

// s511Ready runs ready DH-S-22 over the entered manual_row fixture with its
// 22.12 legs (the rows from DH-E-UIKIT-5 [firefox] to the end) replaced by rows.
func (s *s511Scenario) s511Ready(rows string) (*s511Judged, error) {
	tree := filepath.Join(s.repo, "tools", "harness-gate", filepath.FromSlash(s511Fixture))
	code, stdout, stderr, err := s54RunEnteredTree(s.repo, tree, func(root string) error {
		p := filepath.Join(root, filepath.FromSlash(s511Record))
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		src := strings.ReplaceAll(string(b), "\r\n", "\n")
		i := strings.Index(src, "| DH-E-UIKIT-5 | firefox |")
		if i < 0 {
			return fmt.Errorf("%s holds no DH-E-UIKIT-5 [firefox] row", s511Fixture)
		}
		tail := strings.Split(strings.TrimSuffix(src[i:], "\n"), "\n")
		if len(tail) != 2*len(s22Step12Rows) {
			return fmt.Errorf("%s closes with %d rows after DH-E-UIKIT-5 [firefox], want the %d 22.12 legs", s511Fixture, len(tail), 2*len(s22Step12Rows))
		}
		for _, l := range tail {
			if !strings.Contains(l, " | firefox | ") && !strings.Contains(l, " | safari | ") {
				return fmt.Errorf("%s: a row after DH-E-UIKIT-5 [firefox] is no 22.12 leg: %q", s511Fixture, l)
			}
		}
		return os.WriteFile(p, []byte(src[:i]+rows), 0o644)
	})
	if err != nil {
		return nil, err
	}
	return &s511Judged{code: code, stdout: stdout, stderr: stderr}, nil
}

// givenOpen records the committed fixture walk of every 22.12 row with the
// Stage 5.11 recorder (s22RecordWalk), as the first scenario does, so each
// [firefox] leg the gate judges is the exact result the recorder writes.
func (s *s511Scenario) givenOpen() error {
	s.walks = map[string]string{}
	for _, id := range s22Step12Rows {
		r := &s511Scenario{repo: s.repo}
		err := r.givenFixture(s511Walks+id+".txt", id, s511Firefox)
		if err == nil {
			err = r.checklistItems(id)
		}
		if err == nil {
			err = r.recordFixture()
		}
		s.scratch = append(s.scratch, r.scratch...)
		if err == nil {
			err = r.recordErr
		}
		if err != nil {
			return fmt.Errorf("recording the fixture walk of %s: %w", id, err)
		}
		if m := s511Manual.FindStringSubmatch(r.result); m == nil || m[2] != strconv.Itoa(len(r.items)) {
			return fmt.Errorf("the fixture walk of %s records %q, want manual with its %d checklist items", id, r.result, len(r.items))
		}
		s.walks[id] = r.result
	}
	return nil
}

func (s *s511Scenario) walkOf(id string) string { return s.walks[id] }

func (s *s511Scenario) whenReady(cmdline string) error {
	if cmdline != "harness-gate "+strings.Join(s54ReadyS22, " ") {
		return fmt.Errorf("unexpected command %q", cmdline)
	}
	if len(s.walks) != len(s22Step12Rows) {
		return errors.New("the fixture walks have not been recorded")
	}
	rows, err := s.s511Rows(s.walkOf, s511Each(s511Safari))
	if err != nil {
		return err
	}
	j, err := s.s511Ready(rows)
	if err != nil {
		return err
	}
	s.open = j
	s511T.Logf("ready DH-S-22 over %s with the Stage 5.11 legs (exit %d):\n%s%s", s511Fixture, j.code, j.stdout, j.stderr)
	return nil
}

// s511Want are ready's blockers over the Stage 5.11 legs: each [firefox] leg a
// manual run (as recorded from its fixture walk), never passed, each [safari]
// leg not run.
func (s *s511Scenario) s511Want() []string {
	var want []string
	for _, id := range s22Step12Rows {
		want = append(want, fmt.Sprintf("%s [firefox]: result %q: a manual run is recorded, never passed; it leaves its step open (M3-C-7)", id, s.walks[id]))
	}
	for _, id := range s22Step12Rows {
		want = append(want, fmt.Sprintf("%s [safari]: result %q: not run counts as open (M2-C-2)", id, s511Safari))
	}
	return want
}

func (s *s511Scenario) exactLegs() error {
	if s.open == nil {
		return errors.New("ready DH-S-22 has not run")
	}
	got := s54BlockersOf(s.open.stdout)
	if s.open.code != 1 || s.open.stderr != "" || !slices.Equal(got, s.s511Want()) {
		return fmt.Errorf("ready DH-S-22: exit %d, want 1 naming exactly the 22.12 legs\ngot:\n%s\nwant:\n%s\nstderr:\n%s",
			s.open.code, strings.Join(got, "\n"), strings.Join(s.s511Want(), "\n"), s.open.stderr)
	}
	return nil
}

func (s *s511Scenario) legsReported(variant, says string) error {
	if s.open == nil {
		return errors.New("ready DH-S-22 has not run")
	}
	blockers := s54BlockersOf(s.open.stdout)
	for _, id := range s22Step12Rows {
		prefix := id + " [" + variant + "]: "
		if !slices.ContainsFunc(blockers, func(b string) bool { return strings.HasPrefix(b, prefix) && strings.Contains(b, says) }) {
			return fmt.Errorf("ready names no %q blocker saying %q: %q", prefix, says, blockers)
		}
	}
	return nil
}

func (s *s511Scenario) firefoxNotPassed() error {
	return s.legsReported("firefox", "a manual run is recorded, never passed")
}

func (s *s511Scenario) safariNotRun() error {
	return s.legsReported("safari", "not run counts as open")
}

func (s *s511Scenario) golden(rel string) error {
	if rel != s511Golden {
		return fmt.Errorf("unexpected golden %q", rel)
	}
	if s.open == nil {
		return errors.New("ready DH-S-22 has not run")
	}
	want, err := os.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		return err
	}
	got := fmt.Sprintf("exit %d\n%s", s.open.code, s.open.stdout)
	if s.open.stderr != "" {
		got += "stderr: " + s.open.stderr
	}
	if w := strings.ReplaceAll(string(want), "\r\n", "\n"); got != w {
		return fmt.Errorf("ready over the fixture differs from %s\n--- got\n%s--- want\n%s", rel, got, w)
	}
	return nil
}

func (s *s511Scenario) passedCloses() error {
	rows, err := s.s511Rows(s511Each("passed"), s511Each("passed"))
	if err != nil {
		return err
	}
	j, err := s.s511Ready(rows)
	if err != nil {
		return err
	}
	if j.code != 0 {
		return fmt.Errorf("ready DH-S-22 with every 22.12 leg passed: exit %d, want 0, so the legs are the owed rows\n%s%s", j.code, j.stdout, j.stderr)
	}
	return nil
}

// liveOpen is state-relative: without the live record the DH-S-22 entry must
// refuse on its prerequisites (M3-DEC-1); with it, ready never exits 0 and names
// every 22.12 leg the record holds, each in the Stage 5.11 form.
func (s *s511Scenario) liveOpen() error {
	b, err := os.ReadFile(filepath.Join(s.repo, filepath.FromSlash(s511Record)))
	if errors.Is(err, os.ErrNotExist) {
		err := s22Entry(s511T, s.repo)
		var refused *brgRefused
		switch {
		case err == nil:
			return fmt.Errorf("the DH-S-22 entry holds but %s is missing; its 22.12 legs are owed", s511Record)
		case !errors.As(err, &refused):
			return fmt.Errorf("the DH-S-22 entry could not be evaluated: %w", err)
		case refused.Code != 1 || refused.Stderr != "" || !strings.HasPrefix(refused.Stdout, s511EntryRefusal) || !strings.Contains(refused.Stdout, "\n  - "):
			return fmt.Errorf("the DH-S-22 entry did not refuse on its prerequisites: %w", err)
		}
		s511T.Logf("state-relative: no live %s; the DH-S-22 entry refuses (M3-DEC-1), so step 22.12 is open", s511Record)
		return nil
	}
	if err != nil {
		return err
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	bin, err := s54BuildGate(s.repo)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append(slices.Clone(s54ReadyS22), "--root", s.repo)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return err
		}
		code = exit.ExitCode()
	}
	s511T.Logf("live ready DH-S-22 (exit %d):\n%s%s", code, stdout.String(), stderr.String())
	if code != 1 {
		return fmt.Errorf("ready DH-S-22 exits %d over the live record, want 1: step 22.12 stays open (M3-C-7)\n%s%s", code, stdout.String(), stderr.String())
	}
	blockers := s54BlockersOf(stdout.String())
	for _, l := range strings.Split(src, "\n") {
		cells := s511Cells(l)
		if !strings.HasPrefix(strings.TrimSpace(l), "|") || len(cells) < 9 || !slices.Contains(s22Step12Rows, cells[0]) {
			continue
		}
		id, v, result := cells[0], cells[1], cells[7]
		switch {
		case v == "firefox" && strings.EqualFold(result, "passed"):
			return fmt.Errorf("the live record holds %s [firefox] passed; Firefox is walked manual, never passed", id)
		case v == "safari" && result != s511Safari:
			return fmt.Errorf("the live record holds %s [safari] %q, want %q", id, result, s511Safari)
		case v != "firefox" && v != "safari":
			continue
		}
		if !slices.ContainsFunc(blockers, func(b string) bool { return strings.HasPrefix(b, id+" ["+v+"]") }) {
			return fmt.Errorf("live ready does not name %s [%s] (result %q) as open", id, v, result)
		}
	}
	return nil
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_firefox_and_safari_checklist(ctx *godog.ScenarioContext) {
	s := &s511Scenario{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		repo, err := brgRepoRoot()
		*s = s511Scenario{repo: repo}
		return c, err
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range s.scratch {
			_ = os.RemoveAll(d)
		}
		return c, err
	})
	ctx.Step(`^the committed fixture walk "([^"]*)" stands in for the operator's walk of `+s22RowPattern+` in Firefox "([^"]*)"$`, s.givenFixture)
	ctx.Step(`^the written checklist lists the items of `+s22RowPattern+`$`, s.checklistItems)
	ctx.Step(`^the recorder records the walk into a scratch record$`, s.recordFixture)
	ctx.Step(`^the `+s22RowPattern+` \[firefox\] row is venue acceptance, leg required, with the index's evidence kind$`, s.rowForm)
	ctx.Step(`^the `+s22RowPattern+` \[firefox\] row reads "([^"]*)"$`, s.rowReads)
	ctx.Step(`^the recording step fails$`, s.recordingFailed)
	ctx.Step(`^the run file names Firefox "([^"]*)" and holds the walk$`, s.runFileFixture)
	ctx.Step(`^the run file holds one pass or differs result for each checklist item of `+s22RowPattern+`$`, s.itemResultsOf)

	ctx.Step(`^the firefox-geckodriver service of the lane machine is probed: Firefox from DSH_FIREFOX and geckodriver on PATH$`, s.probe)
	ctx.Step(`^the operator's walk of `+s22RowPattern+` named by (DSH_\w+) is recorded into a scratch record$`, s.recordLane)
	ctx.Step(`^with the service and the operator's walk present the `+s22RowPattern+` \[firefox\] row reads "manual" with the installed version and one result per checklist item, else "not run" naming what is absent$`, s.laneResult)
	ctx.Step(`^the run file names the Firefox of the lane machine and holds the walk$`, s.runFileLane)

	ctx.Step(`^the manual_row fixture's DH-S-22 record with every 22\.12 \[firefox\] leg "manual" and every \[safari\] leg "not run \(macos-return-stage\)"$`, s.givenOpen)
	ctx.Step(`^"([^"]*)" runs over it$`, s.whenReady)
	ctx.Step(`^it exits 1 naming exactly the 22\.12 legs$`, s.exactLegs)
	ctx.Step(`^every \[firefox\] leg is reported a manual run, never passed$`, s.firefoxNotPassed)
	ctx.Step(`^every \[safari\] leg is reported not run$`, s.safariNotRun)
	ctx.Step(`^its exit code and stdout equal "([^"]*)"$`, s.golden)
	ctx.Step(`^the same legs reading passed make ready exit 0, so their results alone keep 22\.12 open$`, s.passedCloses)
	ctx.Step(`^over the live record step 22\.12 stays open$`, s.liveOpen)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_firefox_and_safari_checklist(t *testing.T) {
	s511T = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_firefox_and_safari_checklist",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_firefox_and_safari_checklist,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{s511Feature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.11 scenarios failed")
	}
}
