//go:build e2e

package e2e

// The Stage 5.8 suite (implementation-plan Stage 5.8, impl.md step 22.8):
// TC-20s, DH-E-UICHAT-5 and the Chromium row of DH-E-UICONV-1, bridged to the
// scenario package's TestReplyVisibleWhileWritten and
// TestTranscriptStreamsWithHonestToolCardsAndInertScript (bridge_test.go) with
// the dsh this checkout builds, the replay model and a real Chromium. The
// UICHAT-5 run file's evidence: line is read back, so the growth count and the
// card's states are asserted here as well as by the scenario. Then the real
// harness-gate judges the Chromium row (M3-DEC-4): ready DH-S-22 must still owe
// DH-E-UICONV-1 [firefox] and [safari]. The judged record is the committed
// ready_open fixture tree with DH-E-UICONV-1 reduced to this run's Chromium row
// (golden), and, once the live record DH-S-22.md is committed, a copy of it
// holding the same row (state-relative).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

const (
	s58Feature = "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_transcript_and_streaming_in_chromium.feature"
	s58Chat    = "DH-E-UICHAT-5"
	s58Conv    = "DH-E-UICONV-1"
	s58Reply   = "TestReplyVisibleWhileWritten"
	s58Inert   = "TestTranscriptStreamsWithHonestToolCardsAndInertScript"
	s58Oracles = "TestUIConversationOraclesRefuseDishonestRuns"
	// s58Source is the scenario file whose replay inputs the Given step pins.
	s58Source = "internal/testkit/scenarios/ui_conversation_scenario_test.go"
	// s58Fixture is the committed tree whose DH-S-22 record is ready with
	// every row passed; s58Golden is ready's answer once DH-E-UICONV-1 there
	// holds only this run's Chromium row.
	s58Fixture = "testdata/closure/m3/ready_open"
	s58Golden  = "testdata/s58_uiconv_open.golden"
	s58Record  = "docs/stories/harness-DSH-M3/evidence/DH-S-22.md"
)

// s58Inputs are the replay inputs of the acceptance statement: 50 frames
// 100 ms apart, sampled every 100 ms, at least 5 growths.
var s58Inputs = map[string]string{
	"uiconvFrames":  `uiconvFrames\s*=\s*50\b`,
	"uiconvPace":    `uiconvPace\s*=\s*100 \* time\.Millisecond\b`,
	"uiconvSample":  `uiconvSample\s*=\s*100\b`,
	"uiconvGrowths": `uiconvGrowths\s*=\s*5\b`,
}

// s58Evidence is the evidence: line uiconvStreams logs.
var s58Evidence = regexp.MustCompile(`evidence: the live row grew (\d+) times before the final node \(final sampled: (true|false); (\d+) samples every (\d+) ms\); card states ([a-z,\-]*); model requests (\d+)`)

// s58CardOrder is the state machine of an approved (or unasked) call.
var s58CardOrder = []string{"preparing", "waiting-approval", "running", "finished"}

var s58T testing.TB

// s58Entry is the DH-S-22 entry's verdict, taken once per run, with the
// checkout's commit cell (brgCommit) read before any bridge run writes.
var s58Entry struct {
	once   sync.Once
	root   string
	live   bool
	commit string
	err    error
}

// s58Written are the run files this suite's bridge runs wrote into the live
// tree. They are untracked, so a later run would read the tree as dirty; the
// bridge moves them aside while it runs (s58Aside).
var s58Written []string

// s58Judged is one ready DH-S-22 run over a record holding the Chromium row.
type s58Judged struct {
	what           string
	code           int
	stdout, stderr string
}

type s58Scenario struct {
	pre     s22Preflight
	root    string
	repo    string
	chat    *brgRun
	chatOut string
	conv    *brgRun
	convOut string
	fixture *s58Judged
	live    *s58Judged
	hashes  map[string][32]byte
}

// entry runs harness-gate entry --story harness:DSH-M3 --stage DH-S-22 over
// this checkout. When it holds, the rows are the story's evidence; when it is
// refused (M3-DEC-1) the refusal must be the gate's own non-zero exit naming
// its cause, and the rows go to a scratch tree holding a copy of the index.
func (s *s58Scenario) entry() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	s58Entry.once.Do(func() {
		repo, err := brgRepoRoot()
		if err != nil {
			s58Entry.err = err
			return
		}
		if s58Entry.commit, _, err = brgCommit(filepath.Join(repo, "src", "harness")); err != nil {
			s58Entry.err = err
			return
		}
		s58T.Logf("the checkout before any Stage 5.8 bridge run: commit %s", s58Entry.commit)
		err = s22Entry(s58T, repo)
		var refused *brgRefused
		switch {
		case err == nil:
			s58Entry.root, s58Entry.live = repo, true
			return
		case !errors.As(err, &refused):
			s58Entry.err = fmt.Errorf("the DH-S-22 entry could not be evaluated: %w", err)
			return
		case refused.Code == 0 || !strings.Contains(refused.Stdout+refused.Stderr, "DH-S-22 entry"):
			s58Entry.err = fmt.Errorf("the DH-S-22 entry was refused without naming its cause: %w", err)
			return
		}
		s58T.Logf("the DH-S-22 entry does not hold yet (M3-DEC-1); rows go to a scratch tree")
		root, err := os.MkdirTemp("", "s58-root-")
		if err != nil {
			s58Entry.err = err
			return
		}
		s58T.Cleanup(func() { _ = os.RemoveAll(root) })
		index, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(brgIndex)))
		if err == nil {
			dst := filepath.Join(root, filepath.FromSlash(brgIndex))
			if err = os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
				err = os.WriteFile(dst, index, 0o644)
			}
		}
		s58Entry.root, s58Entry.err = root, err
	})
	s.root = s58Entry.root
	return s58Entry.err
}

func (s *s58Scenario) bridge(id, test string) (*brgRun, string, error) {
	if s.root == "" {
		return nil, "", errors.New("the DH-S-22 entry must decide where the rows go first")
	}
	b := &brgBridge{harness: filepath.Join(s.repo, "src", "harness"), pkg: brgScenarios, root: s.root, out: os.Stdout}
	var r *brgRun
	var err error
	if s.root == s.repo {
		restore, aerr := s58Aside(s58Written)
		if aerr != nil {
			return nil, "", aerr
		}
		r, err = b.run(s58T, id, test)
		if rerr := restore(); rerr != nil && err == nil {
			err = rerr
		}
		if r != nil && r.File != "" {
			s58Written = append(s58Written, r.File)
		}
	} else {
		r, err = b.run(s58T, id, test)
	}
	if r == nil {
		return nil, "", fmt.Errorf("the bridge did not run %s %s: %v", id, test, err)
	}
	data, rerr := os.ReadFile(r.File)
	if rerr != nil {
		return r, "", fmt.Errorf("%s's run file %s: %w", id, r.File, rerr)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.Contains(text, "result: "+r.Result+"\n") || !strings.Contains(text, "row: "+r.Row+"\n") {
		return r, "", fmt.Errorf("%s's run file %s does not record its result %q and row", id, r.File, r.Result)
	}
	return r, text, nil
}

// s58Aside takes a suite's earlier run files (written) out of the live tree, so the
// bridge's brgCommit reads the tree the suite started from rather than the
// suite's own untracked evidence; restore puts them back after the run (a file
// the new run rewrote is kept as written). Only outputs of this suite are moved:
// any other change still marks the run "+dirty".
func s58Aside(written []string) (restore func() error, err error) {
	held := map[string][]byte{}
	put := func() error {
		var errs []error
		for p, b := range held {
			if _, err := os.Stat(p); err == nil {
				continue
			}
			errs = append(errs, os.WriteFile(p, b, 0o644))
		}
		return errors.Join(errs...)
	}
	for _, p := range written {
		if _, ok := held[p]; ok {
			continue
		}
		b, rerr := os.ReadFile(p)
		if errors.Is(rerr, os.ErrNotExist) {
			continue
		}
		if rerr == nil {
			held[p] = b
			rerr = os.Remove(p)
		}
		if rerr != nil {
			return nil, errors.Join(fmt.Errorf("moving the suite's run file %s aside: %w", p, rerr), put())
		}
	}
	return put, nil
}

// replayInputs pins the scenario's replay to the acceptance statement.
func (s *s58Scenario) replayInputs() error {
	src, err := os.ReadFile(filepath.Join(s.repo, "src", "harness", filepath.FromSlash(s58Source)))
	if err != nil {
		return err
	}
	for name, re := range s58Inputs {
		if !regexp.MustCompile(re).Match(src) {
			return fmt.Errorf("%s does not declare %s as %s", s58Source, name, re)
		}
	}
	for _, want := range []string{"func " + s58Reply + "(", "//dsh:scenario " + s58Chat, "func " + s58Inert + "(", "//dsh:scenario " + s58Conv} {
		if !strings.Contains(string(src), want) {
			return fmt.Errorf("%s holds no %q", s58Source, want)
		}
	}
	return nil
}

func (s *s58Scenario) runChat() error {
	r, out, err := s.bridge(s58Chat, s58Reply)
	s.chat, s.chatOut = r, out
	if r != nil && out != "" {
		return nil
	}
	return err
}

func (s *s58Scenario) chatPassed() error {
	if s.chat == nil {
		return errors.New("DH-E-UICHAT-5 has not run")
	}
	if !s.chat.passed() || !strings.Contains(s.chat.Row, "| "+s58Chat+" | chromium | acceptance | required | replay |") {
		return fmt.Errorf("the DH-E-UICHAT-5 row %q reads %q, want a passed chromium replay row; the run's output is in %s:\n%s",
			s.chat.Row, s.chat.Result, s.chat.File, s.chatOut)
	}
	return nil
}

// sampled is the UICHAT-5 run's evidence: line, parsed.
func (s *s58Scenario) sampled() (growths int, final bool, every int, states []string, err error) {
	if err = s.chatPassed(); err != nil {
		return
	}
	// The run file's evidence section, not its output, which repeats the line.
	_, section, _ := strings.Cut(s.chatOut, "\nevidence:\n")
	section, _, _ = strings.Cut(section, "\noutput:\n")
	ms := s58Evidence.FindAllStringSubmatch(section, -1)
	if len(ms) != 1 {
		err = fmt.Errorf("the DH-E-UICHAT-5 run file %s holds %d sampler evidence lines, want 1:\n%s", s.chat.File, len(ms), s.chatOut)
		return
	}
	m := ms[0]
	growths, _ = strconv.Atoi(m[1])
	final = m[2] == "true"
	every, _ = strconv.Atoi(m[4])
	if m[5] != "" {
		states = strings.Split(m[5], ",")
	}
	if n, _ := strconv.Atoi(m[3]); n == 0 {
		err = fmt.Errorf("the sampler recorded no sample: %s", m[0])
	}
	return
}

func (s *s58Scenario) grewBeforeFinal(min int) error {
	growths, final, every, _, err := s.sampled()
	if err != nil {
		return err
	}
	if every != 100 {
		return fmt.Errorf("the sampler read the row every %d ms, want 100", every)
	}
	if !final || growths < min {
		return fmt.Errorf("the assistant row grew %d times before the final node (final sampled: %v), want at least %d", growths, final, min)
	}
	s58T.Logf("DH-E-UICHAT-5: the assistant row grew %d times before the final node", growths)
	return nil
}

func (s *s58Scenario) cardHonest(running, finished string) error {
	_, _, _, states, err := s.sampled()
	if err != nil {
		return err
	}
	if err := s58Honest(states, running, finished); err != nil {
		return err
	}
	s58T.Logf("DH-E-UICHAT-5: the tool card showed %s", strings.Join(states, " -> "))
	return nil
}

// s58Honest checks the card's sampled states in this suite, apart from the
// scenario's own oracle: only states of s58CardOrder, strictly forward,
// running among them and finished last.
func s58Honest(states []string, running, finished string) error {
	at := -1
	for _, st := range states {
		i := slices.Index(s58CardOrder, st)
		if i < 0 || i <= at {
			return fmt.Errorf("the card's states %q leave the order %q or step back at %q", states, s58CardOrder, st)
		}
		at = i
	}
	if !slices.Contains(states, running) || len(states) == 0 || states[len(states)-1] != finished {
		return fmt.Errorf("the card's states %q do not pass %q then end %q", states, running, finished)
	}
	return nil
}

// oracles runs the scenario package's oracle self-check (no browser): it
// fails unless the growth and card oracles refuse dishonest runs.
func (s *s58Scenario) oracles() error {
	cmd := exec.Command("go", "test", "-tags", "scenario", "-v", "-run", "^"+s58Oracles+"$", brgScenarios)
	cmd.Dir = filepath.Join(s.repo, "src", "harness")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+s58Oracles) {
		return fmt.Errorf("go test -run %s: %v\n%s", s58Oracles, err, out)
	}
	return nil
}

func (s *s58Scenario) runConv() error {
	r, out, err := s.bridge(s58Conv, s58Inert)
	s.conv, s.convOut = r, out
	if r == nil || out == "" {
		return err
	}
	if !r.passed() || r.Variant != "chromium" || !strings.Contains(r.Row, "| "+s58Conv+" | chromium | acceptance | required | replay |") {
		return fmt.Errorf("the DH-E-UICONV-1 row %q reads %q, want a passed chromium replay row; the run's output is in %s:\n%s",
			r.Row, r.Result, r.File, out)
	}
	if s.dirty() {
		return s.notProven()
	}
	return nil
}

// s58Splice returns record with its DH-E-UICONV-1 rows replaced by row alone.
// With strict, the record must hold the three engine rows (the fixture);
// otherwise any rows the live record holds are replaced, or row is appended
// to the Scenarios table (after its last DH-E- row, never into a later table).
func s58Splice(record, row string, strict bool) (string, error) {
	lines := strings.Split(strings.ReplaceAll(record, "\r\n", "\n"), "\n")
	var out []string
	var seen []string
	last := -1
	inScenarios, sawScenarios := false, false
	for _, l := range lines {
		if strings.HasPrefix(l, "## ") {
			inScenarios = strings.TrimSpace(l) == "## Scenarios"
			sawScenarios = sawScenarios || inScenarios
		}
		if strings.HasPrefix(l, "| "+s58Conv+" |") {
			c := strings.Split(strings.Trim(l, "|"), "|")
			seen = append(seen, strings.TrimSpace(c[1]))
			if len(seen) == 1 {
				out = append(out, row)
			}
			continue
		}
		if inScenarios && strings.HasPrefix(l, "| DH-E-") {
			last = len(out)
		}
		out = append(out, l)
	}
	if strict && !slices.Equal(slices.Sorted(slices.Values(seen)), []string{"chromium", "firefox", "safari"}) {
		return "", fmt.Errorf("the fixture's %s rows are %v, want chromium, firefox and safari", s58Conv, seen)
	}
	if len(seen) == 0 {
		if !sawScenarios {
			return "", errors.New("the record has no ## Scenarios section to add the chromium row to")
		}
		if last < 0 {
			return "", errors.New("the record's ## Scenarios section has no DH-E- row to add the chromium row after")
		}
		out = slices.Insert(out, last+1, row)
	}
	return strings.Join(out, "\n"), nil
}

func (s *s58Scenario) ready(cmdline string) error {
	if cmdline != "harness-gate "+strings.Join(s54ReadyS22, " ") {
		return fmt.Errorf("unexpected command %q", cmdline)
	}
	if s.conv == nil || !s.conv.passed() {
		return errors.New("the DH-E-UICONV-1 chromium run must pass first")
	}
	tree := filepath.Join(s.repo, "tools", "harness-gate", filepath.FromSlash(s58Fixture))
	var err error
	if s.hashes, err = s54HashTree(tree); err != nil {
		return err
	}
	record := filepath.FromSlash(s58Record)
	code, stdout, stderr, err := s54RunEnteredTree(s.repo, tree, func(root string) error {
		p := filepath.Join(root, record)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		spliced, err := s58Splice(string(b), s.conv.Row, true)
		if err != nil {
			return err
		}
		return os.WriteFile(p, []byte(spliced), 0o644)
	})
	if err != nil {
		return err
	}
	s.fixture = &s58Judged{what: "the ready_open fixture", code: code, stdout: stdout, stderr: stderr}
	s58T.Logf("ready DH-S-22 over %s with the chromium row (exit %d):\n%s%s", s58Fixture, code, stdout, stderr)

	live := filepath.Join(s.repo, record)
	if _, err := os.Stat(live); errors.Is(err, os.ErrNotExist) || !s58Entry.live {
		s58T.Logf("state-relative: the live record %s is not judged (entry holds: %v; %v); the fixture stands for it", s58Record, s58Entry.live, err)
		return nil
	}
	j, err := s.readyLive()
	s.live = j
	return err
}

// readyLive runs ready DH-S-22 over a private copy of this checkout's docs
// and index whose live record holds the run's chromium row.
func (s *s58Scenario) readyLive() (*s58Judged, error) {
	bin, err := s54BuildGate(s.repo)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "s58live")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := os.CopyFS(filepath.Join(tmp, "docs"), os.DirFS(filepath.Join(s.repo, "docs"))); err != nil {
		return nil, err
	}
	if err := os.CopyFS(filepath.Join(tmp, "test", "harness"), os.DirFS(filepath.Join(s.repo, "test", "harness"))); err != nil {
		return nil, err
	}
	p := filepath.Join(tmp, filepath.FromSlash(s58Record))
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	spliced, err := s58Splice(string(b), s.conv.Row, false)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(p, []byte(spliced), 0o644); err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, append(slices.Clone(s54ReadyS22), "--root", tmp)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, err
		}
		code = exit.ExitCode()
	}
	if code == 2 {
		return nil, fmt.Errorf("ready over the live record exits 2\n%s%s", stdout.String(), stderr.String())
	}
	s58T.Logf("ready DH-S-22 over the live record with the chromium row (exit %d):\n%s", code, stdout.String())
	return &s58Judged{what: "the live record", code: code, stdout: stdout.String(), stderr: stderr.String()}, nil
}

func (s *s58Scenario) judged() ([]*s58Judged, error) {
	if s.fixture == nil {
		return nil, errors.New("ready DH-S-22 has not run")
	}
	if s.live != nil {
		return []*s58Judged{s.fixture, s.live}, nil
	}
	return []*s58Judged{s.fixture}, nil
}

// dirty reports whether the Chromium run was taken on a tree with changes: its
// Commit cell is then "<sha7>+dirty", which the gate refuses as evidence, so
// the row cannot clear and the scenario cannot pass.
func (s *s58Scenario) dirty() bool {
	return s.conv != nil && strings.HasSuffix(s.conv.Commit, brgDirty)
}

// notProven is the failure of a Chromium run taken on a dirty tree: a required
// row the gate refuses stays open, never a pass.
func (s *s58Scenario) notProven() error {
	return fmt.Errorf("NOT PROVEN: the %s chromium run was taken on a dirty tree (commit %s; the checkout read %s before any Stage 5.8 bridge run), and the gate refuses a %q commit as evidence; commit or stash the changes and rerun",
		s58Conv, s.conv.Commit, s58Entry.commit, brgDirty)
}

// owed: over the fixture the only blockers are the two owed engine rows, each
// "has no row ... the stage owes it"; over the live record (whose Firefox and
// Safari rows may read manual or not run, Stage 5.11) both still block.
func (s *s58Scenario) owed() error {
	js, err := s.judged()
	if err != nil {
		return err
	}
	if s.dirty() {
		return s.notProven()
	}
	for _, j := range js {
		blockers := s54BlockersOf(j.stdout)
		if j.code != 1 {
			return fmt.Errorf("%s: ready exits %d, want 1 (DH-E-UICONV-1 stays open)\n%s%s", j.what, j.code, j.stdout, j.stderr)
		}
		for _, v := range []string{"firefox", "safari"} {
			prefix := s58Conv + " [" + v + "]"
			if j == s.fixture {
				prefix += " (venue acceptance, leg required) has no row in ## Scenarios; the stage owes it"
			}
			if !slices.ContainsFunc(blockers, func(b string) bool { return strings.HasPrefix(b, prefix) }) {
				return fmt.Errorf("%s: no blocker starts %q: %q", j.what, prefix, blockers)
			}
		}
		if j == s.fixture && len(blockers) != 2 {
			return fmt.Errorf("%s: blockers %q, want only the owed firefox and safari rows", j.what, blockers)
		}
	}
	return nil
}

// chromiumClear: no blocker names the passed Chromium row. A row taken on a
// dirty tree is refused by the gate, so this step fails rather than passing a
// row the run did not prove.
func (s *s58Scenario) chromiumClear() error {
	js, err := s.judged()
	if err != nil {
		return err
	}
	if s.dirty() {
		return s.notProven()
	}
	for _, j := range js {
		for _, b := range s54BlockersOf(j.stdout) {
			if strings.Contains(b, s58Conv+" [chromium]") {
				return fmt.Errorf("%s: ready names the passed chromium row: %q\n%s%s", j.what, b, j.stdout, j.stderr)
			}
		}
		if strings.Contains(j.stderr, s58Conv+" [chromium]") {
			return fmt.Errorf("%s: ready's stderr names the passed chromium row:\n%s", j.what, j.stderr)
		}
	}
	return nil
}

// s58Section is the "== <name>" section of a golden, up to the next one.
func s58Section(golden, name string) (string, error) {
	head := "== " + name + "\n"
	_, rest, ok := strings.Cut(golden, head)
	if !ok {
		return "", fmt.Errorf("the golden has no %q section", strings.TrimSpace(head))
	}
	if i := strings.Index(rest, "\n== "); i >= 0 {
		rest = rest[:i+1]
	}
	return rest, nil
}

func (s *s58Scenario) golden(rel string) error {
	if rel != s58Golden {
		return fmt.Errorf("unexpected golden %q", rel)
	}
	if s.fixture == nil {
		return errors.New("ready DH-S-22 has not run over the fixture")
	}
	want, err := os.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		return err
	}
	if s.dirty() {
		return s.notProven()
	}
	const name = "clean"
	w, err := s58Section(strings.ReplaceAll(string(want), "\r\n", "\n"), name)
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	got := fmt.Sprintf("exit %d\n%s", s.fixture.code, s.fixture.stdout)
	if s.fixture.stderr != "" {
		got += "stderr: " + s.fixture.stderr
	}
	if got != w {
		return fmt.Errorf("ready over the fixture differs from the %q section of %s\n--- got\n%s--- want\n%s", name, rel, got, w)
	}
	return nil
}

func (s *s58Scenario) fixtureUnchanged() error {
	h, err := s54HashTree(filepath.Join(s.repo, "tools", "harness-gate", filepath.FromSlash(s58Fixture)))
	if err != nil {
		return err
	}
	if s.hashes == nil || !maps.Equal(h, s.hashes) {
		return fmt.Errorf("the committed fixture tree %s changed", s58Fixture)
	}
	return nil
}

// TestS58SpliceAndHonest: the splice keeps only the run's chromium row and
// refuses a fixture without the three engine rows; the suite's card check
// refuses a card that never ran, stepped back or did not finish.
func TestS58SpliceAndHonest(t *testing.T) {
	rec := "| H |\n| DH-E-A-1 | chromium | x |\n| DH-E-UICONV-1 | chromium | old |\n| DH-E-UICONV-1 | firefox | p |\n| DH-E-UICONV-1 | safari | p |\ntail\n"
	got, err := s58Splice(rec, "| DH-E-UICONV-1 | chromium | new |", true)
	if err != nil || got != "| H |\n| DH-E-A-1 | chromium | x |\n| DH-E-UICONV-1 | chromium | new |\ntail\n" {
		t.Fatalf("splice: %q, %v", got, err)
	}
	if _, err := s58Splice("| DH-E-UICONV-1 | chromium | old |\n", "r", true); err == nil {
		t.Fatal("a fixture with only the chromium row was spliced")
	}
	live := "## Scenarios\n| H |\n| DH-E-A-1 | x |\n## Blockers\n| DH-E-B-1 | y |\nend"
	if got, err := s58Splice(live, "| DH-E-UICONV-1 | chromium | new |", false); err != nil || got != "## Scenarios\n| H |\n| DH-E-A-1 | x |\n| DH-E-UICONV-1 | chromium | new |\n## Blockers\n| DH-E-B-1 | y |\nend" {
		t.Fatalf("live splice without a row: %q, %v", got, err)
	}
	if _, err := s58Splice("| H |\n| DH-E-A-1 | x |\nend", "r", false); err == nil {
		t.Fatal("a live record without ## Scenarios was spliced")
	}
	if _, err := s58Splice("## Scenarios\n| H |\n## Blockers\n| DH-E-B-1 | y |\n", "r", false); err == nil {
		t.Fatal("a live record with no Scenarios row was spliced after a later table's row")
	}
	for _, c := range []struct {
		states []string
		ok     bool
	}{
		{[]string{"running", "finished"}, true},
		{[]string{"preparing", "waiting-approval", "running", "finished"}, true},
		{[]string{"preparing", "finished"}, false},
		{[]string{"running", "finished", "running"}, false},
		{[]string{"running", "outcome-unknown"}, false},
		{nil, false},
	} {
		if err := s58Honest(c.states, "running", "finished"); (err == nil) != c.ok {
			t.Errorf("s58Honest(%q) = %v, want ok %v", c.states, err, c.ok)
		}
	}
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_transcript_and_streaming_in_chromium(ctx *godog.ScenarioContext) {
	s := &s58Scenario{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		repo, err := brgRepoRoot()
		*s = s58Scenario{repo: repo}
		return c, err
	})
	ctx.Step(s22PreflightRe, func(c context.Context) error { return s.pre.step(s58T)(c) })
	ctx.Step(`^the DH-S-22 entry decides where the Stage 5\.8 rows are recorded$`, s.entry)
	ctx.Step(`^a replay reply of 50 text frames 100 ms apart and one shell call held running until the scenario releases it$`, s.replayInputs)
	ctx.Step(`^the bridge runs TestReplyVisibleWhileWritten for DH-E-UICHAT-5 with an in-page sampler reading the assistant row every 100 ms$`, s.runChat)
	ctx.Step(`^the DH-E-UICHAT-5 row reads passed$`, s.chatPassed)
	ctx.Step(`^the run's evidence shows the assistant row's text grew at least (\d+) times before the final node$`, s.grewBeforeFinal)
	ctx.Step(`^the run's evidence shows the tool card passed "([^"]*)" then "([^"]*)", never stepping back$`, s.cardHonest)
	ctx.Step(`^the growth and card oracles refuse a reply drawn at once and a card that never ran$`, s.oracles)
	ctx.Step(`^the bridge runs TestTranscriptStreamsWithHonestToolCardsAndInertScript for DH-E-UICONV-1 and its chromium row reads passed$`, s.runConv)
	ctx.Step(`^"([^"]*)" runs over the record holding that chromium row$`, s.ready)
	ctx.Step(`^it exits 1 and reports DH-E-UICONV-1 \[firefox\] and \[safari\] as owed rows$`, s.owed)
	ctx.Step(`^no blocker names DH-E-UICONV-1 \[chromium\]$`, s.chromiumClear)
	ctx.Step(`^over the fixture its exit code and stdout equal "([^"]*)"$`, s.golden)
	ctx.Step(`^the committed fixture tree is unchanged$`, s.fixtureUnchanged)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_transcript_and_streaming_in_chromium(t *testing.T) {
	s58T = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_transcript_and_streaming_in_chromium",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_transcript_and_streaming_in_chromium,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{s58Feature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.8 scenarios failed")
	}
}
