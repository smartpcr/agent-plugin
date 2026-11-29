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
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// The two impl.md DH-S-19 manual checks exactly as the gate's m3Obligations name them
// (closure/obligations.go); a register row matches by step and check text.
const (
	s19ReconnectStep  = "19.3"
	s19ReconnectCheck = "the event stream opened with a valid cookie, the connection dropped and resumed with the last event id: no event missing or repeated"
	s19ForgeryStep    = "19.2"
	s19ForgeryCheck   = "a state-changing request without the form token: the refusal"
	s19OwnerDefault   = "The six continuation failure codes"
	s19LiveRecord     = "docs/stories/harness-DSH-M3/evidence/DH-S-19.md"
)

var (
	s19ReadyArgs = []string{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"}
	s19CloseArgs = []string{"close", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"}
	s19SHA       = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	s19Coverage  = regexp.MustCompile(`(?i)coverage[^\n]*?\d+(?:\.\d+)?\s?%`)
	// One "before cut: ...; after cut: ..." pair of a 19.3 Seen cell.
	s19CutPair = regexp.MustCompile(`(?i)before(?: the)? cut:\s*([^;|]*?)\s*;\s*after(?: the)? cut:\s*([^;|]*)`)
	s19EventID = regexp.MustCompile(`([A-Za-z0-9_.-]+):(\d+)`)

	errS19Unrecorded = errors.New("not recorded")
)

type s19Run struct {
	args   []string
	code   int
	stdout string
}

type s19State struct {
	repo, mod string

	tree    string
	tmpDirs []string
	hashes  map[string]map[string][32]byte
	ready   *s19Run
	closes  []*s19Run

	liveSrc    string
	liveExists bool
	liveReady  *s19Run
	manual     []map[string]string
}

func (s *s19State) init() error {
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

// s19Gate runs the built gate with --root root and returns exit code and stdout; exit
// 2 (usage or internal error) is never an answer.
func s19Gate(root string, args ...string) (*s19Run, error) {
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
	if code == 2 {
		return nil, fmt.Errorf("%s exits 2\nstdout:\n%sstderr:\n%s", strings.Join(args, " "), stdout.String(), stderr.String())
	}
	return &s19Run{args, code, stdout.String()}, nil
}

// s19Entered lays the M3 fixture tree over a private copy of testdata/entry/m3/m2_closed
// (as m3close_test.go's m3EnteredTree does), so the M3 entry holds (M3-DEC-1) and the
// tree is judged on its M3 records alone.
func (s *s19State) s19Entered(rel string) (string, error) {
	src := filepath.Join(s.mod, filepath.FromSlash(rel))
	base := filepath.Join(s.mod, "testdata", "entry", "m3", "m2_closed")
	tmp, err := os.MkdirTemp("", "s19-entered-")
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
	read := func(dir string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(acceptance.IndexPath)))
		return strings.ReplaceAll(string(b), "\r\n", "\n"), err
	}
	m2, err := read(tmp)
	if err != nil {
		return "", err
	}
	m3, err := read(src)
	if err != nil {
		return "", err
	}
	head, _, ok := strings.Cut(m2, "  # M3 stages\n")
	_, stages, ok2 := strings.Cut(m3, "\nstages:\n")
	if !ok || !ok2 {
		return "", fmt.Errorf("cannot merge the indexes of m2_closed and %s", rel)
	}
	if err := os.WriteFile(filepath.Join(tmp, filepath.FromSlash(acceptance.IndexPath)), []byte(head+stages), 0o644); err != nil {
		return "", err
	}
	for _, d := range []string{base, src} {
		if _, seen := s.hashes[d]; !seen {
			h, err := m3rHashTree(d)
			if err != nil {
				return "", err
			}
			s.hashes[d] = h
		}
	}
	return tmp, nil
}

func s19RecordPath(root string) string { return filepath.Join(root, filepath.FromSlash(s19LiveRecord)) }

func s19Read(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.ReplaceAll(string(b), "\r\n", "\n"), err
}

// s19Edit replaces the single occurrence of old in the tree's DH-S-19 record.
func s19Edit(root, old, new string) error {
	path := s19RecordPath(root)
	src, err := s19Read(path)
	if err != nil {
		return err
	}
	if n := strings.Count(src, old); n != 1 {
		return fmt.Errorf("%s holds %d %q, want 1", path, n, old)
	}
	return os.WriteFile(path, []byte(strings.Replace(src, old, new, 1)), 0o644)
}

// s19Blockers are the "  - " lines of a ready or close report.
func s19Blockers(stdout string) []string {
	var out []string
	for _, l := range strings.Split(stdout, "\n") {
		if b, ok := strings.CutPrefix(l, "  - "); ok {
			out = append(out, b)
		}
	}
	return out
}

func s19Names(stdout string, match func(string) bool) bool {
	return slices.ContainsFunc(s19Blockers(stdout), match)
}

// s19Section is the text under the first heading line starting with heading, up to
// the next heading.
func s19Section(src, heading string) string {
	lines := strings.Split(src, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), heading) })
	if start < 0 {
		return ""
	}
	var b strings.Builder
	for _, l := range lines[start+1:] {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			break
		}
		b.WriteString(l + "\n")
	}
	return b.String()
}

// s19Table is the first table under heading, one map per row keyed by the lower-cased
// header, cells trimmed of spaces and backticks.
func s19Table(src, heading string) []map[string]string {
	var header []string
	var rows []map[string]string
	for _, l := range strings.Split(s19Section(src, heading), "\n") {
		tl := strings.TrimSpace(l)
		if !strings.HasPrefix(tl, "|") {
			if header != nil && tl != "" {
				break
			}
			continue
		}
		if strings.HasPrefix(strings.ReplaceAll(tl, " ", ""), "|---") {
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

func s19Register(src string) []map[string]string { return s19Table(src, "## Manual checks register") }

// s19ReconnectVerdict judges manual check 1 in a register: errS19Unrecorded when no
// 19.3 row names the check; else every such row is labelled manual and carries at
// least one before/after-cut pair whose ids, read in order, are one session's seqs
// each exactly one above the last (contiguous, no repeats).
func s19ReconnectVerdict(rows []map[string]string) error {
	var pairs int
	found := false
	for _, r := range rows {
		if r["step"] != s19ReconnectStep || r["check"] != s19ReconnectCheck {
			continue
		}
		found = true
		if r["label"] != "manual" {
			return fmt.Errorf("the 19.3 row is labelled %q, want manual", r["label"])
		}
		for _, m := range s19CutPair.FindAllStringSubmatch(r["seen"], -1) {
			pairs++
			before, after := s19EventID.FindAllStringSubmatch(m[1], -1), s19EventID.FindAllStringSubmatch(m[2], -1)
			if len(before) == 0 || len(after) == 0 {
				return fmt.Errorf("the 19.3 row's pair %q lists no event id before or after the cut", m[0])
			}
			ids := append(before, after...)
			for i := 1; i < len(ids); i++ {
				prev, _ := strconv.Atoi(ids[i-1][2])
				cur, _ := strconv.Atoi(ids[i][2])
				switch {
				case ids[i][1] != ids[0][1]:
					return fmt.Errorf("the 19.3 row's pair %q mixes sessions %s and %s", m[0], ids[0][1], ids[i][1])
				case cur <= prev:
					return fmt.Errorf("the 19.3 row's pair %q repeats event %s (after %s)", m[0], ids[i][0], ids[i-1][0])
				case cur != prev+1:
					return fmt.Errorf("the 19.3 row's pair %q misses events between %s and %s", m[0], ids[i-1][0], ids[i][0])
				}
			}
		}
	}
	if !found {
		return errS19Unrecorded
	}
	if pairs == 0 {
		return errors.New(`the 19.3 row records no "before cut: <sid>:<seq> ...; after cut: ..." event ids`)
	}
	return nil
}

// s19ForgeryVerdict judges manual check 2: errS19Unrecorded when no 19.2 row names
// the check; else at least two 19.2 rows, the named check among them, each labelled
// manual and showing status 403 and code web/forgery.
func s19ForgeryVerdict(rows []map[string]string) error {
	var refusals []map[string]string
	found := false
	for _, r := range rows {
		if r["step"] != s19ForgeryStep {
			continue
		}
		if r["check"] == s19ForgeryCheck {
			found = true
		}
		refusals = append(refusals, r)
	}
	if !found {
		return errS19Unrecorded
	}
	if len(refusals) < 2 {
		return fmt.Errorf("the record holds %d 19.2 row(s), want two (no form token; a foreign Origin)", len(refusals))
	}
	for _, r := range refusals {
		if r["label"] != "manual" || !strings.Contains(r["seen"], "403") || !strings.Contains(r["seen"], "web/forgery") {
			return fmt.Errorf("19.2 row %q: label %q, seen %q; want manual showing 403 and web/forgery", r["check"], r["label"], r["seen"])
		}
	}
	return nil
}

// s19Condition is one --built condition the oracle finds unmet; gate says whether the
// gate owns it, match how a blocker naming it is recognised.
type s19Condition struct {
	what  string
	gate  bool
	match func(string) bool
}

// s19Oracle reads a DH-S-19 record with Stage 2.12's conditions (mirrors m3S19Oracle
// of m3close_test.go, which is not importable from here).
func s19Oracle(src string) []s19Condition {
	var out []s19Condition
	gate := func(what string, match func(string) bool) { out = append(out, s19Condition{what, true, match}) }
	contains := func(s string) func(string) bool { return func(l string) bool { return strings.Contains(l, s) } }

	steps := s19Table(src, "## Steps")
	for _, st := range []string{"19.1", "19.2", "19.3", "19.4", "19.5", "19.6", "19.7"} {
		i := slices.IndexFunc(steps, func(r map[string]string) bool { return r["step"] == st })
		if i < 0 || !s19SHA.MatchString(steps[i]["commit"]) {
			gate("step "+st+" with a commit SHA", func(l string) bool {
				return strings.HasPrefix(l, "step "+st) && !strings.Contains(l, "manual check") || strings.Contains(l, "## Steps")
			})
		}
	}

	const storage = "DH-E-STORAGE-1"
	scen := s19Table(src, "## Scenarios")
	i := slices.IndexFunc(scen, func(r map[string]string) bool {
		return r["scenario"] == storage && r["variant"] == "Linux (WSL)" && r["venue"] == "guarded" && r["leg"] == "required"
	})
	if i < 0 {
		gate(storage+" [Linux (WSL)] guarded row", contains(storage))
	} else if r := scen[i]; r["result"] != "passed" || r["evidence"] != "real-model" || r["environment"] == "" || !s19SHA.MatchString(r["commit"]) || r["artifacts"] == "" {
		judged := r["result"] != "passed" || r["evidence"] == "replay" || r["environment"] == "" || !s19SHA.MatchString(r["commit"]) || r["artifacts"] == ""
		out = append(out, s19Condition{storage + " [Linux (WSL)] passed with real-model evidence", judged, contains(storage)})
	}

	manual := s19Register(src)
	for _, c := range []struct{ step, check string }{{s19ReconnectStep, s19ReconnectCheck}, {s19ForgeryStep, s19ForgeryCheck}} {
		i := slices.IndexFunc(manual, func(r map[string]string) bool { return r["step"] == c.step && r["check"] == c.check })
		if i < 0 || manual[i]["seen"] == "" || manual[i]["operator"] == "" || !s19SHA.MatchString(manual[i]["commit"]) || manual[i]["label"] != "manual" {
			gate("manual check of step "+c.step+" recorded", func(l string) bool {
				return strings.Contains(l, c.check) || strings.Contains(l, "## Manual checks register")
			})
		}
	}

	defaults := s19Table(src, "## Owner defaults")
	i = slices.IndexFunc(defaults, func(r map[string]string) bool { return r["default"] == s19OwnerDefault })
	if i < 0 || defaults[i]["confirmed"] == "" || defaults[i]["by"] == "" {
		gate("owner default "+s19OwnerDefault+" confirmed", func(l string) bool {
			return strings.Contains(l, s19OwnerDefault) || strings.Contains(l, "## Owner defaults")
		})
	}
	if !strings.Contains(s19Section(src, "## Owner defaults"), "m3-unconfirmed-defaults") {
		out = append(out, s19Condition{"the owner-defaults row citing m3-unconfirmed-defaults (M3-DOD-5)", false, nil})
	}
	if !s19Coverage.MatchString(src) {
		out = append(out, s19Condition{"coverage of the touched packages recorded (QG)", false, nil})
	}
	return out
}

// s19ReadyAgrees runs ready --built on root and checks it against root's files: with
// no record it exits 1 naming the record; with M3 records before the M3 entry passes
// it exits 1 naming M3-DEC-1; otherwise it exits 0 iff the oracle finds every gate
// condition met, and each unmet gate condition is named by a blocker.
func (s *s19State) s19ReadyAgrees(root string) (*s19Run, []s19Condition, error) {
	run, err := s19Gate(root, s19ReadyArgs...)
	if err != nil {
		return nil, nil, err
	}
	evDir := filepath.Dir(s19RecordPath(root))
	if entries, _ := os.ReadDir(evDir); len(entries) > 0 {
		entry, err := s19Gate(root, "entry", "--story", "harness:DSH-M3")
		if err != nil {
			return nil, nil, err
		}
		if entry.code != 0 {
			if run.code != 1 || !s19Names(run.stdout, func(l string) bool { return strings.HasPrefix(l, "records may not precede entry (M3-DEC-1)") }) {
				return run, nil, fmt.Errorf("M3 records exist while the M3 entry exits %d: ready exit %d, want 1 naming M3-DEC-1\n%s", entry.code, run.code, run.stdout)
			}
			return run, nil, nil
		}
	}
	src, err := s19Read(s19RecordPath(root))
	if err != nil {
		if run.code != 1 || !s19Names(run.stdout, func(l string) bool { return strings.Contains(l, "DH-S-19") }) {
			return run, nil, fmt.Errorf("no DH-S-19 record (%v): ready exit %d, want 1 naming the record\n%s", err, run.code, run.stdout)
		}
		return run, nil, nil
	}
	unmet := s19Oracle(src)
	gateUnmet := false
	for _, u := range unmet {
		if !u.gate {
			continue
		}
		gateUnmet = true
		if !s19Names(run.stdout, u.match) {
			return run, unmet, fmt.Errorf("the oracle finds %s unmet; no ready blocker names it\n%s", u.what, run.stdout)
		}
	}
	if (run.code == 0) == gateUnmet {
		return run, unmet, fmt.Errorf("ready exits %d but the oracle finds a gate condition unmet=%v\n%s", run.code, gateUnmet, run.stdout)
	}
	return run, unmet, nil
}

// ---- Scenario: Close refuses a record still open ----

func (s *s19State) givenFixture(rel string) error {
	tree, err := s.s19Entered(rel)
	if err != nil {
		return err
	}
	s.tree = tree
	return nil
}

func (s *s19State) whenRuns(cmdline string) error {
	args, ok := strings.CutPrefix(cmdline, "harness-gate ")
	if !ok {
		return fmt.Errorf("not a harness-gate command: %q", cmdline)
	}
	run, err := s19Gate(s.tree, strings.Fields(args)...)
	if err != nil {
		return err
	}
	switch run.args[0] {
	case "ready":
		s.ready = run
	case "close":
		s.closes = append(s.closes, run)
	default:
		return fmt.Errorf("unexpected subcommand %q", run.args[0])
	}
	return nil
}

func (s *s19State) readyZeroCloseRefuses(marker string) error {
	if s.ready == nil || len(s.closes) == 0 {
		return errors.New("ready and close have not both run")
	}
	c := s.closes[len(s.closes)-1]
	if s.ready.code != 0 {
		return fmt.Errorf("ready exits %d, want 0\n%s", s.ready.code, s.ready.stdout)
	}
	if c.code != 1 || !strings.Contains(c.stdout, marker) {
		return fmt.Errorf("close exits %d, want 1 with %q\n%s", c.code, marker, c.stdout)
	}
	return nil
}

func (s *s19State) stdoutsEqualGolden(tree, rel string) error {
	b, err := os.ReadFile(filepath.Join(s.mod, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	sections := map[string]string{}
	var head string
	var body strings.Builder
	flush := func() {
		if head != "" {
			sections[head] = body.String()
		}
		body.Reset()
	}
	for _, l := range strings.SplitAfter(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if h, ok := strings.CutPrefix(l, "== "); ok {
			flush()
			head = strings.TrimSuffix(h, "\n")
			continue
		}
		body.WriteString(l)
	}
	flush()
	for _, r := range []*s19Run{s.ready, s.closes[0]} {
		key := fmt.Sprintf("%s: %s (exit %d)", tree, strings.Join(r.args, " "), r.code)
		want, ok := sections[key]
		if !ok {
			return fmt.Errorf("%s has no section %q", rel, key)
		}
		if r.stdout != want {
			return fmt.Errorf("%s stdout differs from %s\n--- got\n%s--- want\n%s", key, rel, r.stdout, want)
		}
	}
	return nil
}

func (s *s19State) statusLineChanged(line string) error {
	return s19Edit(s.tree, "Closure status: open\n", line+"\n")
}

func (s *s19State) closeZero(marker string) error {
	c := s.closes[len(s.closes)-1]
	want := `: closed; every ready condition holds and the status line reads "` + marker + `"`
	if c.code != 0 || !strings.Contains(c.stdout, want) {
		return fmt.Errorf("close after the status line reads closed: exit %d, want 0 with %q\n%s", c.code, want, c.stdout)
	}
	return nil
}

func (s *s19State) fixturesUnchanged() error {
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

// ---- Manual walks ----

var (
	s19PreflightOnce sync.Once
	s19PreflightErr  error
)

// walkHost runs the service:chromium preflight contract of src/harness's
// internal/testkit/browser: on a gate host (DSH_BROWSER unset) that a missing or
// broken browser fails the run with browser/unavailable and never skips; on a lane
// machine (DSH_BROWSER set) also the real-browser driver test behind browser.Preflight,
// which must pass.
func (s *s19State) walkHost() error {
	s19PreflightOnce.Do(func() {
		tests := []string{"TestRequireFailsAndNeverSkipsWithoutABrowser", "TestPreflightUnavailable"}
		args := []string{"-C", filepath.Join(s.repo, "src", "harness"), "test", "-v"}
		if os.Getenv("DSH_BROWSER") != "" {
			tests = append(tests, "TestDriverRecordsAPageAgainstARealBrowser")
			args = append(args, "-tags", "scenario")
		}
		args = append(args, "-run", "^("+strings.Join(tests, "|")+")$", "./internal/testkit/browser")
		cmd := exec.Command("go", args...)
		cmd.Env = m3rEnv()
		out, err := cmd.CombinedOutput()
		if err != nil {
			s19PreflightErr = fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, out)
			return
		}
		if bytes.Contains(out, []byte("--- SKIP")) {
			s19PreflightErr = fmt.Errorf("the browser preflight tests skipped\n%s", out)
			return
		}
		for _, n := range tests {
			if !bytes.Contains(out, []byte("--- PASS: "+n+" ")) {
				s19PreflightErr = fmt.Errorf("%s did not pass\n%s", n, out)
				return
			}
		}
	})
	return s19PreflightErr
}

func (s *s19State) givenLiveRecord(rel string) error {
	if rel != s19LiveRecord {
		return fmt.Errorf("live record %q, want %q", rel, s19LiveRecord)
	}
	src, err := s19Read(s19RecordPath(s.repo))
	switch {
	case err == nil:
		s.liveSrc, s.liveExists = src, true
	case errors.Is(err, os.ErrNotExist):
		s.liveExists = false
	default:
		return err
	}
	return nil
}

func (s *s19State) givenLiveRecordAndIndex(rel string) error {
	if _, err := acceptance.ReadIndex(s.repo); err != nil {
		return fmt.Errorf("the committed acceptance index does not load: %v", err)
	}
	return s.givenLiveRecord(rel)
}

func (s *s19State) readManualCheck(n int) error {
	if n != 1 && n != 2 {
		return fmt.Errorf("DH-S-19 has manual checks 1 and 2, not %d", n)
	}
	s.manual = s19Register(s.liveSrc)
	run, _, err := s.s19ReadyAgrees(s.repo)
	if err != nil {
		return err
	}
	s.liveReady = run
	return nil
}

// whileUnrecorded: when the live record does not hold the check (or holds no record),
// ready --built must refuse naming the record, the M3 entry or the check itself; an
// unrecorded walk is open, never a pass.
func (s *s19State) whileUnrecorded(step string) error {
	check, verdict := s19ReconnectCheck, s19ReconnectVerdict
	if step == s19ForgeryStep {
		check, verdict = s19ForgeryCheck, s19ForgeryVerdict
	}
	if err := verdict(s.manual); !errors.Is(err, errS19Unrecorded) {
		return nil
	}
	r := s.liveReady
	named := s19Names(r.stdout, func(l string) bool {
		return strings.Contains(l, check) || strings.Contains(l, "## Manual checks register") ||
			strings.Contains(l, "M3-DEC-1") || strings.Contains(l, "no evidence record "+s19LiveRecord)
	})
	if r.code != 1 || !named {
		return fmt.Errorf("manual check of step %s is unrecorded but ready exits %d without naming it\n%s", step, r.code, r.stdout)
	}
	return nil
}

func (s *s19State) reconnectRecorded() error {
	if err := s19ReconnectVerdict(s.manual); err != nil && !errors.Is(err, errS19Unrecorded) {
		return fmt.Errorf("%s: %v", s19LiveRecord, err)
	}
	return nil
}

func (s *s19State) forgeryRecorded(code string) error {
	if code != "web/forgery" {
		return fmt.Errorf("forgery code %q, want web/forgery", code)
	}
	if err := s19ForgeryVerdict(s.manual); err != nil && !errors.Is(err, errS19Unrecorded) {
		return fmt.Errorf("%s: %v", s19LiveRecord, err)
	}
	return nil
}

const s19OpenSeen = "| seen as described | operator | 0a1b2c3 | `manual` |"

func s19Row(step, check, seen string) string {
	return "| " + step + " | " + check + " | " + seen + " | operator | 0a1b2c3 | `manual` |"
}

// liveCase edits a fresh ready_open copy, then checks the verdict over its register
// and, when wantReady is set, that ready agrees (0 when every gate condition holds, 1
// naming a missing check).
func (s *s19State) liveCase(name string, edit func(root string) error, verdict func([]map[string]string) error, wantErr string, wantReady int) error {
	root, err := s.s19Entered("testdata/closure/m3/ready_open")
	if err != nil {
		return err
	}
	if err := edit(root); err != nil {
		return fmt.Errorf("%s: %v", name, err)
	}
	src, err := s19Read(s19RecordPath(root))
	if err != nil {
		return err
	}
	got := verdict(s19Register(src))
	switch {
	case wantErr == "" && got != nil:
		return fmt.Errorf("%s: refused: %v", name, got)
	case wantErr != "" && (got == nil || !strings.Contains(got.Error(), wantErr)):
		return fmt.Errorf("%s: verdict %v, want an error naming %q", name, got, wantErr)
	}
	run, _, err := s.s19ReadyAgrees(root)
	if err != nil {
		return fmt.Errorf("%s: %v", name, err)
	}
	if run.code != wantReady {
		return fmt.Errorf("%s: ready exits %d, want %d\n%s", name, run.code, wantReady, run.stdout)
	}
	return nil
}

func (s *s19State) reconnectLive() error {
	open := s19Row(s19ReconnectStep, s19ReconnectCheck, "seen as described")
	if !strings.HasSuffix(open, s19OpenSeen) {
		return errors.New("internal: row shape drifted")
	}
	seen := func(v string) func(string) error {
		return func(root string) error { return s19Edit(root, open, s19Row(s19ReconnectStep, s19ReconnectCheck, v)) }
	}
	for _, c := range []struct {
		name, seen, want string
	}{
		{"contiguous", "seen as described; curl before cut: s1:4 s1:5 s1:6; after cut: s1:7 s1:8; Chromium before cut: s2:11 s2:12; after cut: s2:13", ""},
		{"gap", "seen as described; curl before cut: s1:4 s1:5; after cut: s1:7 s1:8", "misses events between s1:5 and s1:7"},
		{"repeat", "seen as described; curl before cut: s1:4 s1:5; after cut: s1:5 s1:6", "repeats event s1:5"},
		{"no ids", "seen as described", "records no"},
	} {
		if err := s.liveCase("reconnect/"+c.name, seen(c.seen), s19ReconnectVerdict, c.want, 0); err != nil {
			return err
		}
	}
	return s.liveCase("reconnect/missing row", func(root string) error { return s19Edit(root, open+"\n", "") },
		s19ReconnectVerdict, errS19Unrecorded.Error(), 1)
}

func (s *s19State) forgeryLive() error {
	open := s19Row(s19ForgeryStep, s19ForgeryCheck, "seen as described")
	origin := "a state-changing request with a foreign Origin: the refusal"
	two := func(first, second string) func(string) error {
		return func(root string) error {
			return s19Edit(root, open, s19Row(s19ForgeryStep, s19ForgeryCheck, first)+"\n"+s19Row(s19ForgeryStep, origin, second))
		}
	}
	for _, c := range []struct {
		name string
		edit func(string) error
		want string
	}{
		{"two refusals", two("403 web/forgery", "403 web/forgery"), ""},
		{"one row", func(root string) error {
			return s19Edit(root, open, s19Row(s19ForgeryStep, s19ForgeryCheck, "403 web/forgery"))
		}, "want two"},
		{"no code", two("403 web/forgery", "403"), "want manual showing 403 and web/forgery"},
	} {
		if err := s.liveCase("forgery/"+c.name, c.edit, s19ForgeryVerdict, c.want, 0); err != nil {
			return err
		}
	}
	return s.liveCase("forgery/missing row", func(root string) error { return s19Edit(root, open+"\n", "") },
		s19ForgeryVerdict, errS19Unrecorded.Error(), 1)
}

// ---- Scenario: Built check over the live record ----

func (s *s19State) readyOnRepo(cmdline string) error {
	if cmdline != "harness-gate "+strings.Join(s19ReadyArgs, " ") {
		return fmt.Errorf("unexpected command %q", cmdline)
	}
	return nil
}

func (s *s19State) readyIffOracle() error {
	run, _, err := s.s19ReadyAgrees(s.repo)
	if err != nil {
		return err
	}
	s.liveReady = run
	return nil
}

func (s *s19State) whenZeroObligations(cite string) error {
	if s.liveReady.code != 0 {
		return nil
	}
	if !s19Coverage.MatchString(s.liveSrc) {
		return errors.New("ready exits 0 but the live record states no coverage figure")
	}
	if !strings.Contains(s19Section(s.liveSrc, "## Owner defaults"), cite) {
		return fmt.Errorf("ready exits 0 but the owner-defaults section does not cite %s (M3-DOD-5)", cite)
	}
	return nil
}

func (s *s19State) builtLive() error {
	root, err := s.s19Entered("testdata/closure/m3/ready_open")
	if err != nil {
		return err
	}
	if run, _, err := s.s19ReadyAgrees(root); err != nil {
		return err
	} else if run.code != 0 {
		return fmt.Errorf("ready over the intact ready_open exits %d, want 0\n%s", run.code, run.stdout)
	}
	for _, c := range []struct{ name, old, new, want string }{
		{"step without commit", "| 19.4 |  | 0a1b2c3 |", "| 19.4 |  |  |", "step 19.4"},
		{"storage replay", "| real-model | scratch home |", "| replay | scratch home |", "DH-E-STORAGE-1"},
		{"storage not run", "| 0a1b2c3 | passed | run-dh-e-storage-1.txt |", "|  | not run (later) |  |", "DH-E-STORAGE-1"},
		{"manual check unseen", "| seen as described | operator | 0a1b2c3 | `manual` |\n| 19.2", "|  | operator | 0a1b2c3 | `manual` |\n| 19.2", "the event stream opened"},
		{"owner default unconfirmed", "| confirmed as is | owner |", "|  | owner |", s19OwnerDefault},
	} {
		root, err := s.s19Entered("testdata/closure/m3/ready_open")
		if err != nil {
			return err
		}
		if err := s19Edit(root, c.old, c.new); err != nil {
			return fmt.Errorf("%s: %v", c.name, err)
		}
		run, _, err := s.s19ReadyAgrees(root)
		if err != nil {
			return fmt.Errorf("%s: %v", c.name, err)
		}
		if run.code != 1 || !strings.Contains(run.stdout, c.want) {
			return fmt.Errorf("%s: ready exits %d, want 1 naming %q\n%s", c.name, run.code, c.want, run.stdout)
		}
	}
	return nil
}

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_dh_s_19_manual_checks_and_stage_record(ctx *godog.ScenarioContext) {
	s := &s19State{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = s19State{hashes: map[string]map[string][32]byte{}}
		return c, s.init()
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range s.tmpDirs {
			_ = os.RemoveAll(d)
		}
		return c, err
	})

	ctx.Step(`^the fixture tree "([^"]*)" entered over the closed M2 tree$`, s.givenFixture)
	ctx.Step(`^"([^"]*)" runs on the tree$`, s.whenRuns)
	ctx.Step(`^ready exits 0 and close exits 1 with "([^"]*)"$`, s.readyZeroCloseRefuses)
	ctx.Step(`^both stdouts equal their "([^"]*)" sections of "([^"]*)"$`, s.stdoutsEqualGolden)
	ctx.Step(`^the tree's DH-S-19 status line alone is changed to "([^"]*)"$`, s.statusLineChanged)
	ctx.Step(`^close exits 0 reporting "([^"]*)"$`, s.closeZero)
	ctx.Step(`^the committed fixture tree is unchanged$`, s.fixturesUnchanged)

	ctx.Step(`^the S19 walk host: browser\.Preflight passes with DSH_BROWSER on a lane machine and fails, never skips, without it$`, s.walkHost)
	ctx.Step(`^the committed live record "([^"]*)"$`, s.givenLiveRecord)
	ctx.Step(`^the operator's manual check (\d+) is read from the live record$`, s.readManualCheck)
	ctx.Step(`^while it is unrecorded, ready --built names the (19\.\d) manual check as a blocker$`, s.whileUnrecorded)
	ctx.Step(`^once recorded, the 19\.3 row is labelled manual and its event ids before and after the cut are contiguous and without repeats$`, s.reconnectRecorded)
	ctx.Step(`^the reconnect check is live: over ready_open a contiguous row passes, a gap or a repeat is refused, and a missing row is a ready blocker$`, s.reconnectLive)
	ctx.Step(`^once recorded, the record holds two 19\.2 manual rows each showing status 403 and code "([^"]*)"$`, s.forgeryRecorded)
	ctx.Step(`^the forgery check is live: over ready_open two refusal rows pass, one row or a row without the code is refused, and a missing row is a ready blocker$`, s.forgeryLive)

	ctx.Step(`^the committed live record "([^"]*)" and the acceptance index$`, s.givenLiveRecordAndIndex)
	ctx.Step(`^"([^"]*)" runs on the repository$`, s.readyOnRepo)
	ctx.Step(`^it exits 0 if and only if the stage oracle finds every condition met, and otherwise names each blocker$`, s.readyIffOracle)
	ctx.Step(`^when it exits 0 the record states coverage and its owner-defaults section cites "([^"]*)"$`, s.whenZeroObligations)
	ctx.Step(`^the built check is live over ready_open: each broken condition is named by a blocker$`, s.builtLive)
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_dh_s_19_manual_checks_and_stage_record(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_dh_s_19_manual_checks_and_stage_record,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_dh_s_19_manual_checks_and_stage_record.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("DH-S-19 manual checks and stage record scenarios failed")
	}
}
