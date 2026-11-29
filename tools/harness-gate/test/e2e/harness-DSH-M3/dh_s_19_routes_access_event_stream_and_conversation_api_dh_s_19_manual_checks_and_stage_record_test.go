//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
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

	liveSrc      string
	liveExists   bool
	liveReady    *s19Run
	liveBlockers []string
	walk         *s19Walk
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
	if !slices.ContainsFunc(defaults, func(r map[string]string) bool {
		return slices.ContainsFunc(slices.Collect(maps.Values(r)), func(v string) bool { return strings.Contains(v, "m3-unconfirmed-defaults") })
	}) {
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

// s19Walk is the report TestS19ManualWalks (src/harness internal/testkit/scenarios,
// build tag scenario) writes to DSH_S19_WALK_OUT after walking TC-26m against the real
// dsh web binary, signed in on a scratch home, with a real Chromium (browser.Require).
type s19Walk struct {
	Browser string `json:"browser"`
	Session string `json:"session"`
	Cuts    []struct {
		Client string   `json:"client"`
		Before []string `json:"before"`
		After  []string `json:"after"`
	} `json:"cuts"`
	Refusals []struct {
		Request string `json:"request"`
		Client  string `json:"client"`
		Status  int    `json:"status"`
		Code    string `json:"code"`
	} `json:"refusals"`
}

var (
	s19WalkOnce sync.Once
	s19WalkRep  *s19Walk
	s19WalkErr  error
)

// walkHost runs the walks once per process: the browser preflight's never-skip tests
// and TestS19ManualWalks, which fails (never skips) when no Chromium is found. Any
// non-pass, a skip, or a missing report fails the scenario.
func (s *s19State) walkHost() error {
	s19WalkOnce.Do(func() {
		dir, err := os.MkdirTemp("", "s19-walk-")
		if err != nil {
			s19WalkErr = err
			return
		}
		defer os.RemoveAll(dir)
		out := filepath.Join(dir, "walk.json")
		pkgs := map[string][]string{
			"./internal/testkit/browser":   {"TestRequireFailsAndNeverSkipsWithoutABrowser", "TestPreflightUnavailable"},
			"./internal/testkit/scenarios": {"TestS19ManualWalks"},
		}
		for _, pkg := range []string{"./internal/testkit/browser", "./internal/testkit/scenarios"} {
			args := []string{"-C", filepath.Join(s.repo, "src", "harness"), "test", "-tags", "scenario", "-v",
				"-run", "^(" + strings.Join(pkgs[pkg], "|") + ")$", pkg}
			cmd := exec.Command("go", args...)
			// src/harness resolves through the repository's go.work, as its own lanes do.
			cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
				return strings.HasPrefix(strings.ToUpper(kv), "GOWORK=")
			}), "DSH_S19_WALK_OUT="+out)
			got, err := cmd.CombinedOutput()
			if err != nil {
				s19WalkErr = fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, got)
				return
			}
			if bytes.Contains(got, []byte("--- SKIP")) {
				s19WalkErr = fmt.Errorf("go %s skipped a required walk test\n%s", strings.Join(args, " "), got)
				return
			}
			for _, n := range pkgs[pkg] {
				if !bytes.Contains(got, []byte("--- PASS: "+n+" ")) {
					s19WalkErr = fmt.Errorf("%s did not pass\n%s", n, got)
					return
				}
			}
		}
		b, err := os.ReadFile(out)
		if err != nil {
			s19WalkErr = fmt.Errorf("TestS19ManualWalks passed but wrote no report: %v", err)
			return
		}
		rep := &s19Walk{}
		if err := json.Unmarshal(b, rep); err != nil {
			s19WalkErr = fmt.Errorf("walk report: %v\n%s", err, b)
			return
		}
		if rep.Browser == "" || rep.Session == "" {
			s19WalkErr = fmt.Errorf("walk report names no browser or session\n%s", b)
			return
		}
		s19WalkRep = rep
	})
	s.walk = s19WalkRep
	return s19WalkErr
}

// walkReconnect checks the walk cut the stream over plain HTTP and inside Chromium,
// each with event ids on both sides of the cut, all of the walked session.
func (s *s19State) walkReconnect() error {
	if s.walk == nil {
		return errors.New("no walk report")
	}
	clients := map[string]bool{}
	for _, c := range s.walk.Cuts {
		if len(c.Before) == 0 || len(c.After) == 0 {
			return fmt.Errorf("%s cut has no event id before or after the cut", c.Client)
		}
		for _, id := range append(slices.Clone(c.Before), c.After...) {
			if !strings.HasPrefix(id, s.walk.Session+":") {
				return fmt.Errorf("%s cut: event %q is not of session %s", c.Client, id, s.walk.Session)
			}
		}
		clients[c.Client] = true
	}
	if !clients["http"] || !clients["Chromium"] {
		return fmt.Errorf("walk cut the stream for %v, want http and Chromium", clients)
	}
	return nil
}

// walkForgery checks the walk made two refused state-changing requests, one from
// Chromium without the form token and one with a foreign Origin.
func (s *s19State) walkForgery() error {
	if s.walk == nil {
		return errors.New("no walk report")
	}
	var token, origin bool
	for _, r := range s.walk.Refusals {
		if r.Status != 403 || r.Code != "web/forgery" {
			return fmt.Errorf("%s (%s): %d %s, want 403 web/forgery", r.Request, r.Client, r.Status, r.Code)
		}
		token = token || r.Client == "Chromium" && strings.Contains(r.Request, "without the form token")
		origin = origin || strings.Contains(r.Request, "with Origin ")
	}
	if !token || !origin {
		return fmt.Errorf("walk refusals %+v: want one without the form token from Chromium and one with a foreign Origin", s.walk.Refusals)
	}
	return nil
}

const s19OriginCheck = "a state-changing request with a foreign Origin: the refusal"

// s19ReconnectSeen renders the walk's cuts as a 19.3 Seen cell.
func (w *s19Walk) reconnectSeen() string {
	var parts []string
	for _, c := range w.Cuts {
		parts = append(parts, fmt.Sprintf("%s before cut: %s; after cut: %s", c.Client, strings.Join(c.Before, " "), strings.Join(c.After, " ")))
	}
	return "walked in Chrome " + w.Browser + "; " + strings.Join(parts, "; ")
}

// forgeryRows renders the walk's refusals as 19.2 register rows.
func (w *s19Walk) forgeryRows() string {
	var rows []string
	for _, r := range w.Refusals {
		check := s19ForgeryCheck
		if strings.Contains(r.Request, "with Origin ") {
			check = s19OriginCheck
		}
		rows = append(rows, s19Row(s19ForgeryStep, check, fmt.Sprintf("%s (%s): %d %s", r.Request, r.Client, r.Status, r.Code)))
	}
	return strings.Join(rows, "\n")
}

// walkRecorded writes the walk's rows into a ready_open copy in place of the open
// row, then requires the verdict to pass and ready --built to agree (exit 0).
func (s *s19State) walkRecorded(step string) func() error {
	return func() error {
		if s.walk == nil {
			return errors.New("no walk report")
		}
		open := s19Row(step, s19ReconnectCheck, "seen as described")
		rows, verdict := s19Row(step, s19ReconnectCheck, s.walk.reconnectSeen()), s19ReconnectVerdict
		if step == s19ForgeryStep {
			open, rows, verdict = s19Row(step, s19ForgeryCheck, "seen as described"), s.walk.forgeryRows(), s19ForgeryVerdict
		}
		return s.liveCase("walk "+step, func(root string) error { return s19Edit(root, open, rows) }, verdict, "", 0)
	}
}

func (s *s19State) forgeryRecorded(code string) error {
	if code != "web/forgery" {
		return fmt.Errorf("forgery code %q, want web/forgery", code)
	}
	return s.walkRecorded(s19ForgeryStep)()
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

// liveRow judges the live record's row for step: present, it must pass the same
// verdict as the walk's rows; absent (or no record), ready --built must refuse naming
// the record, the M3 entry or the check, so an unrecorded walk is open, never a pass.
func (s *s19State) liveRow(step string) error {
	check, verdict := s19ReconnectCheck, s19ReconnectVerdict
	if step == s19ForgeryStep {
		check, verdict = s19ForgeryCheck, s19ForgeryVerdict
	}
	r, _, err := s.s19ReadyAgrees(s.repo)
	if err != nil {
		return err
	}
	if err := verdict(s19Register(s.liveSrc)); !errors.Is(err, errS19Unrecorded) {
		if err != nil {
			return fmt.Errorf("%s: %v", s19LiveRecord, err)
		}
		return nil
	}
	named := s19Names(r.stdout, func(l string) bool {
		return strings.Contains(l, check) || strings.Contains(l, "## Manual checks register") ||
			strings.Contains(l, "M3-DEC-1") || strings.Contains(l, "no evidence record "+s19LiveRecord)
	})
	if r.code != 1 || !named {
		return fmt.Errorf("manual check of step %s is unrecorded but ready exits %d without naming it\n%s", step, r.code, r.stdout)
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

// s19Accept is the stage's --built acceptance verdict over root: ready --built exits 0
// AND the record states coverage AND its owner-defaults row cites
// m3-unconfirmed-defaults. The gate does not read the last two (closure/obligations.go
// has no such obligation), so this oracle owns them and names each as a blocker;
// blockers also carries every gate blocker line.
func (s *s19State) s19Accept(root string) (*s19Run, []string, error) {
	run, unmet, err := s.s19ReadyAgrees(root)
	if err != nil {
		return nil, nil, err
	}
	blockers := s19Blockers(run.stdout)
	for _, u := range unmet {
		if !u.gate {
			blockers = append(blockers, u.what)
		}
	}
	if run.code != 0 && len(blockers) == 0 {
		return run, nil, fmt.Errorf("ready exits %d naming no blocker\n%s", run.code, run.stdout)
	}
	return run, blockers, nil
}

func (s *s19State) readyIffOracle() error {
	run, blockers, err := s.s19Accept(s.repo)
	if err != nil {
		return err
	}
	s.liveReady, s.liveBlockers = run, blockers
	return nil
}

// whenZeroObligations: the live record is accepted only when ready exits 0 and the
// record states coverage and cites cite; a ready exit 0 without them is a failure.
func (s *s19State) whenZeroObligations(cite string) error {
	if s.liveReady.code != 0 {
		if len(s.liveBlockers) == 0 {
			return errors.New("the live record is refused but no blocker is named")
		}
		return nil
	}
	var miss []string
	if !s19Coverage.MatchString(s.liveSrc) {
		miss = append(miss, "coverage of the touched packages")
	}
	if !strings.Contains(s19Section(s.liveSrc, "## Owner defaults"), cite) {
		miss = append(miss, "the owner-defaults row citing "+cite)
	}
	if len(miss) > 0 {
		return fmt.Errorf("ready --built exits 0 over the live record, but the stage is not accepted; blockers: %s", strings.Join(miss, "; "))
	}
	return nil
}

const (
	s19CoverageLine = "Coverage: 85.0% of the touched packages (go test -cover, Stage 2.12 QG).\n"
	s19DefaultsRow  = "| The six continuation failure codes | impl.md sec. 9.1 | confirmed as is | owner | 0a1b2c3 |"
	s19DefaultsCite = "| The six continuation failure codes | impl.md sec. 9.1; m3-unconfirmed-defaults | confirmed as is | owner | 0a1b2c3 |"
)

// s19Complete adds the two acceptance conditions the ready_open fixture lacks:
// a coverage figure and the m3-unconfirmed-defaults citation.
func s19Complete(root string) error {
	if err := s19Edit(root, "Closure status: open\n", "Closure status: open\n\n"+s19CoverageLine); err != nil {
		return err
	}
	return s19Edit(root, s19DefaultsRow, s19DefaultsCite)
}

func s19Has(blockers []string, want string) bool {
	return slices.ContainsFunc(blockers, func(b string) bool { return strings.Contains(b, want) })
}

func (s *s19State) builtLive() error {
	const cov, cite = "coverage of the touched packages", "citing m3-unconfirmed-defaults"
	// Intact ready_open: the gate's ready exits 0, but coverage and the citation are
	// absent, so the stage is refused naming both.
	root, err := s.s19Entered("testdata/closure/m3/ready_open")
	if err != nil {
		return err
	}
	run, blockers, err := s.s19Accept(root)
	if err != nil {
		return err
	}
	if run.code != 0 || !s19Has(blockers, cov) || !s19Has(blockers, cite) {
		return fmt.Errorf("intact ready_open: ready exit %d, blockers %q; want exit 0 and refused naming %s and %s", run.code, blockers, cov, cite)
	}
	// Completed: every condition holds, accepted with no blocker.
	if root, err = s.s19Entered("testdata/closure/m3/ready_open"); err != nil {
		return err
	}
	if err := s19Complete(root); err != nil {
		return err
	}
	if run, blockers, err = s.s19Accept(root); err != nil {
		return err
	} else if run.code != 0 || len(blockers) != 0 {
		return fmt.Errorf("completed ready_open: ready exit %d, blockers %q; want accepted\n%s", run.code, blockers, run.stdout)
	}
	// Each condition broken alone on the completed record is refused naming it.
	for _, c := range []struct{ name, old, new, want string }{
		{"step without commit", "| 19.4 |  | 0a1b2c3 |", "| 19.4 |  |  |", "step 19.4"},
		{"storage replay", "| real-model | scratch home |", "| replay | scratch home |", "DH-E-STORAGE-1"},
		{"storage not run", "| 0a1b2c3 | passed | run-dh-e-storage-1.txt |", "|  | not run (later) |  |", "DH-E-STORAGE-1"},
		{"manual check unseen", "| seen as described | operator | 0a1b2c3 | `manual` |\n| 19.2", "|  | operator | 0a1b2c3 | `manual` |\n| 19.2", "the event stream opened"},
		{"owner default unconfirmed", "| confirmed as is | owner |", "|  | owner |", s19OwnerDefault},
		{"coverage missing", s19CoverageLine, "", cov},
		{"defaults citation missing", "; m3-unconfirmed-defaults |", " |", cite},
	} {
		root, err := s.s19Entered("testdata/closure/m3/ready_open")
		if err != nil {
			return err
		}
		if err := s19Complete(root); err != nil {
			return err
		}
		if err := s19Edit(root, c.old, c.new); err != nil {
			return fmt.Errorf("%s: %v", c.name, err)
		}
		run, blockers, err := s.s19Accept(root)
		if err != nil {
			return fmt.Errorf("%s: %v", c.name, err)
		}
		if !s19Has(blockers, c.want) {
			return fmt.Errorf("%s: ready exit %d, blockers %q; want refused naming %q", c.name, run.code, blockers, c.want)
		}
		for _, other := range []string{cov, cite} {
			if other != c.want && s19Has(blockers, other) {
				return fmt.Errorf("%s: blockers %q also name %q, which holds", c.name, blockers, other)
			}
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

	ctx.Step(`^the S19 walk host: a real Chromium found by browser\.Require \(DSH_BROWSER or the installed Chrome\) and the real dsh web signed in on a scratch home; no browser fails the run, never skips$`, s.walkHost)
	ctx.Step(`^the committed live record "([^"]*)"$`, s.givenLiveRecord)
	ctx.Step(`^manual check 1 is walked: the session event stream is cut and resumed with Last-Event-ID over HTTP and inside Chromium$`, s.walkReconnect)
	ctx.Step(`^manual check 2 is walked: a prompt POST from Chromium without the form token and one with a foreign Origin$`, s.walkForgery)
	ctx.Step(`^the walk's 19\.3 manual row, written into the record, holds the event ids before and after each cut, contiguous and without repeats, and ready --built accepts it$`, s.walkRecorded(s19ReconnectStep))
	ctx.Step(`^the walk's two 19\.2 manual rows, written into the record, each show status 403 and code "([^"]*)", and ready --built accepts them$`, s.forgeryRecorded)
	ctx.Step(`^the live record's (19\.\d) row passes the same verdict when present, and while absent ready --built names it as a blocker$`, s.liveRow)
	ctx.Step(`^the reconnect check is live: over ready_open a contiguous row passes, a gap or a repeat is refused, and a missing row is a ready blocker$`, s.reconnectLive)
	ctx.Step(`^the forgery check is live: over ready_open two refusal rows pass, one row or a row without the code is refused, and a missing row is a ready blocker$`, s.forgeryLive)

	ctx.Step(`^the committed live record "([^"]*)" and the acceptance index$`, s.givenLiveRecordAndIndex)
	ctx.Step(`^"([^"]*)" runs on the repository$`, s.readyOnRepo)
	ctx.Step(`^ready exits 0 if and only if the stage oracle finds every gate condition met, and otherwise names each blocker$`, s.readyIffOracle)
	ctx.Step(`^the stage is accepted only if ready exits 0 and the record also states coverage and its owner-defaults row cites "([^"]*)"$`, s.whenZeroObligations)
	ctx.Step(`^the built check is live over ready_open: intact it is refused for coverage and the citation, completed it is accepted, and each condition broken alone is named by a blocker$`, s.builtLive)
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
