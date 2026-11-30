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
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

const (
	s21LiveRecord = "docs/stories/harness-DSH-M3/evidence/DH-S-21.md"
	s21EvDir      = "docs/stories/harness-DSH-M3/evidence"
	s21Golden     = "testdata/closure/m3/expected.golden"
	s21RealCheck  = "against the real model: a prompt sent, one tool call approved, one rejected, a directory granted for the session, a reload mid-stream: what the page showed"
	s21ScriptTag  = "a script tag pasted as a prompt: it is inert"
	s21ManualStep = "| 21.1 |  | manual (Chromium check) |"
)

var (
	s21ReadyArgs = []string{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-21", "--built"}
	s21S20Args   = []string{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-20", "--built"}
	s21SHA       = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	s21Percent   = regexp.MustCompile(`(\d+(?:\.\d+)?)\s?%`)

	// The impl.md sec. 10.3 items held open when DH-S-21 runs, each with its closing
	// step (H-7 is withdrawn; H-11 and H-12 open only at S 25; H-22 opened at S 20).
	s21HeldOpen = [][2]string{
		{"H-1", "30.7"}, {"H-2", "23.13"}, {"H-3", "23.13"}, {"H-4", "30.7"}, {"H-5", "23.13"}, {"H-6", "25.8"},
		{"H-8", "41.10"}, {"H-9", "34.8"}, {"H-10", "29.7"}, {"H-22", "43.2"},
	}
)

type s21Run struct {
	args   []string
	code   int
	stdout string
}

type s21Condition struct {
	what  string
	match func(string) bool
}

type s21State struct {
	repo, mod string

	tree    string
	tmpDirs []string
	hashes  map[string]map[string][32]byte
	runs    []*s21Run

	liveSrc    string
	liveExists bool
	liveRun    *s21Run
}

func (s *s21State) init() error {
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

// s21Gate runs the built gate with --root root; exit 2 (usage or internal error) is
// never an answer.
func s21Gate(root string, args ...string) (*s21Run, error) {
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
	return &s21Run{args, code, stdout.String()}, nil
}

// s21Entered lays the M3 fixture tree over a private copy of testdata/entry/m3/m2_closed
// (as m3close_test.go's m3EnteredTree does), so the M3 entry holds (M3-DEC-1) and the
// tree is judged on its M3 records alone.
func (s *s21State) s21Entered(name string) (string, error) {
	src := filepath.Join(s.mod, "testdata", "closure", "m3", name)
	base := filepath.Join(s.mod, "testdata", "entry", "m3", "m2_closed")
	tmp, err := os.MkdirTemp("", "s21-entered-")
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
		return s21Read(filepath.Join(dir, filepath.FromSlash(acceptance.IndexPath)))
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
		return "", fmt.Errorf("cannot merge the indexes of m2_closed and %s", name)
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

func s21Read(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.ReplaceAll(string(b), "\r\n", "\n"), err
}

func s21StagePath(root, stage string) string {
	return filepath.Join(root, filepath.FromSlash(s21EvDir), stage+".md")
}

// s21Edit replaces the single occurrence of old in the tree's record of stage.
func s21Edit(root, stage, old, new string) error {
	path := s21StagePath(root, stage)
	src, err := s21Read(path)
	if err != nil {
		return err
	}
	if n := strings.Count(src, old); n != 1 {
		return fmt.Errorf("%s holds %d %q, want 1", path, n, old)
	}
	return os.WriteFile(path, []byte(strings.Replace(src, old, new, 1)), 0o644)
}

// s21Blockers are the "  - " lines of a ready report.
func s21Blockers(stdout string) []string {
	var out []string
	for _, l := range strings.Split(stdout, "\n") {
		if b, ok := strings.CutPrefix(l, "  - "); ok {
			out = append(out, b)
		}
	}
	return out
}

func s21Names(stdout string, match func(string) bool) bool {
	return slices.ContainsFunc(s21Blockers(stdout), match)
}

// s21Table is the first table under the first heading line starting with heading,
// one map per row keyed by the lower-cased header, cells trimmed of spaces and
// backticks.
func s21Table(src, heading string) []map[string]string {
	lines := strings.Split(src, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), heading) })
	if start < 0 {
		return nil
	}
	var header []string
	var rows []map[string]string
	for _, l := range lines[start+1:] {
		tl := strings.TrimSpace(l)
		if strings.HasPrefix(tl, "#") {
			break
		}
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

// s21GuardedUnmet judges one 21.13 guarded row: every counted Linux (WSL) guarded
// required row of id (a replay row of a real-model scenario is recorded, never
// counted, M3-C-6) is passed with the given evidence, environment, commit and
// artifacts, and at least one is counted.
func s21GuardedUnmet(scen []map[string]string, id, evidence string) bool {
	counted := 0
	for _, r := range scen {
		if r["scenario"] != id || r["variant"] != "Linux (WSL)" || r["venue"] != "guarded" || r["leg"] != "required" {
			continue
		}
		if evidence == "real-model" && r["evidence"] == "replay" {
			continue
		}
		counted++
		if r["result"] != "passed" || r["evidence"] != evidence || r["environment"] == "" || !s21SHA.MatchString(r["commit"]) || r["artifacts"] == "" {
			return true
		}
	}
	return counted == 0
}

// s21Oracle reads a DH-S-21 record with Stage 4.15's conditions, independently of the
// closure package (mirrors m3S21GateOracle of m3s21close_test.go, which is not
// importable from here). s20Built is the DH-S-20 entry condition.
func s21Oracle(src string, s20Built bool) []s21Condition {
	var out []s21Condition
	add := func(what string, match func(string) bool) { out = append(out, s21Condition{what, match}) }
	contains := func(s string) func(string) bool { return func(l string) bool { return strings.Contains(l, s) } }

	steps := s21Table(src, "## Steps")
	for i := 1; i <= 13; i++ {
		st := fmt.Sprintf("21.%d", i)
		j := slices.IndexFunc(steps, func(r map[string]string) bool { return r["step"] == st })
		if j < 0 || !s21SHA.MatchString(steps[j]["commit"]) {
			add("step "+st+" with a commit SHA", func(l string) bool {
				return strings.HasPrefix(l, "step "+st+" ") || strings.HasPrefix(l, "step "+st+":") || strings.Contains(l, "## Steps")
			})
		}
	}

	manual := s21Table(src, "## Manual checks register")
	for _, c := range []struct{ step, check string }{{"21.7", s21RealCheck}, {"21.1", s21ScriptTag}} {
		j := slices.IndexFunc(manual, func(r map[string]string) bool { return r["step"] == c.step && r["check"] == c.check })
		if j < 0 || manual[j]["seen"] == "" || manual[j]["operator"] == "" || !s21SHA.MatchString(manual[j]["commit"]) || manual[j]["label"] != "manual" {
			add("manual check of step "+c.step+" recorded", func(l string) bool {
				return strings.Contains(l, c.check) || strings.Contains(l, "manual check of step "+c.step) || strings.Contains(l, "## Manual checks register")
			})
		}
	}

	scen := s21Table(src, "## Scenarios")
	for _, g := range []struct{ id, evidence string }{{"DH-E-HUMAN-2", "real-model"}, {"DH-E-BOOT-2", "no-model"}} {
		if s21GuardedUnmet(scen, g.id, g.evidence) {
			add(g.id+" [Linux (WSL)] passed with "+g.evidence+" evidence", contains(g.id))
		}
	}
	for _, r := range scen {
		if id := r["scenario"]; strings.EqualFold(r["venue"], "guarded") && r["result"] != "passed" && id != "DH-E-HUMAN-2" && id != "DH-E-BOOT-2" {
			add("guarded row "+id+" passed", contains(id))
		}
	}

	figures, fence := 0, false
	for _, l := range strings.Split(src, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			fence = !fence
			continue
		}
		v, ok := strings.CutPrefix(t, "Coverage:")
		if fence || !ok {
			continue
		}
		for _, m := range s21Percent.FindAllStringSubmatch(v, -1) {
			figures++
			if f, _ := strconv.ParseFloat(m[1], 64); f < 85 {
				fig := m[1]
				add("coverage "+fig+"% at least 85%", func(l string) bool { return strings.HasPrefix(l, "coverage "+fig+"% is below") })
			}
		}
	}
	if figures == 0 {
		add("a coverage figure recorded (QG)", func(l string) bool { return strings.HasPrefix(l, "no coverage recorded") })
	}

	if !strings.Contains(src, "\n## Open list") {
		add("the ## Open list section", contains(`no "## Open list" section`))
	} else {
		held := s21Table(src, "## Open list")
		if len(held) > 0 {
			for _, c := range []string{"item", "closing step", "state"} {
				if _, ok := held[0][c]; !ok {
					add("the open list "+c+" column", contains(`## Open list has no "`+c+`" column`))
				}
			}
		}
		for _, r := range held {
			id := r["item"]
			if !slices.ContainsFunc(s21HeldOpen, func(h [2]string) bool { return h[0] == id }) {
				add("open-list item "+id+" held open", contains(`open-list item "`+id+`" is not held open`))
			}
		}
		for _, h := range s21HeldOpen {
			id, step := h[0], h[1]
			var rows []map[string]string
			for _, r := range held {
				if r["item"] == id {
					rows = append(rows, r)
				}
			}
			state := ""
			if len(rows) == 1 {
				state = strings.ToLower(rows[0]["state"])
			}
			if len(rows) != 1 || strings.TrimSpace(strings.TrimPrefix(strings.ToLower(rows[0]["closing step"]), "step")) != step ||
				state != "open" && !strings.HasPrefix(state, "open (") {
				add("held-open item "+id+" listed once, open, closing at step "+step, func(l string) bool {
					return strings.HasPrefix(l, "held-open item "+id+" ") || strings.HasPrefix(l, "held-open item "+id+":") || strings.Contains(l, "## Open list has no")
				})
			}
		}
	}

	if !s20Built {
		add("DH-S-20 built", func(l string) bool { return strings.HasPrefix(l, "DH-S-20 is not built") })
	}
	return out
}

// s21Agrees runs ready --built on root and checks it against root's files: records
// while the M3 entry is unmet, exit 1 naming M3-DEC-1; no DH-S-21 record, exit 1
// naming it; otherwise exit 0 if and only if the oracle finds every condition met,
// each unmet condition named by a blocker.
func (s *s21State) s21Agrees(root string) (*s21Run, []s21Condition, error) {
	run, err := s21Gate(root, s21ReadyArgs...)
	if err != nil {
		return nil, nil, err
	}
	if entries, _ := os.ReadDir(filepath.Join(root, filepath.FromSlash(s21EvDir))); len(entries) > 0 {
		entry, err := s21Gate(root, "entry", "--story", "harness:DSH-M3")
		if err != nil {
			return nil, nil, err
		}
		if entry.code != 0 {
			if run.code != 1 || !s21Names(run.stdout, func(l string) bool { return strings.HasPrefix(l, "records may not precede entry (M3-DEC-1)") }) {
				return run, nil, fmt.Errorf("M3 records exist while the M3 entry exits %d: ready exit %d, want 1 naming M3-DEC-1\n%s", entry.code, run.code, run.stdout)
			}
			return run, nil, nil
		}
	}
	src, err := s21Read(s21StagePath(root, "DH-S-21"))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		if run.code != 1 || !strings.Contains(run.stdout, "no evidence record "+s21LiveRecord) {
			return run, nil, fmt.Errorf("no DH-S-21 record: ready exit %d, want 1 naming the record\n%s", run.code, run.stdout)
		}
		return run, nil, nil
	}
	s20, err := s21Gate(root, s21S20Args...)
	if err != nil {
		return nil, nil, err
	}
	unmet := s21Oracle(src, s20.code == 0)
	for _, u := range unmet {
		if !s21Names(run.stdout, u.match) {
			return run, unmet, fmt.Errorf("the oracle finds %s unmet; no ready blocker names it\n%s", u.what, run.stdout)
		}
	}
	if (run.code == 0) == (len(unmet) > 0) {
		return run, unmet, fmt.Errorf("ready exits %d but the oracle finds %d condition(s) unmet\n%s", run.code, len(unmet), run.stdout)
	}
	return run, unmet, nil
}

// s21GoldenSection is the body of the "== <tree>: <args> (exit <code>)" section.
func (s *s21State) s21GoldenSection(rel, key string) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.mod, filepath.FromSlash(rel)))
	if err != nil {
		return "", err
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
	want, ok := sections[key]
	if !ok {
		return "", fmt.Errorf("%s has no section %q", rel, key)
	}
	return want, nil
}

func (s *s21State) s21MatchesGolden(tree string, run *s21Run, rel string) error {
	key := fmt.Sprintf("%s: %s (exit %d)", tree, strings.Join(run.args, " "), run.code)
	want, err := s.s21GoldenSection(rel, key)
	if err != nil {
		return fmt.Errorf("%v\ngot stdout:\n%s", err, run.stdout)
	}
	if run.stdout != want {
		return fmt.Errorf("%s stdout differs from %s\n--- got\n%s--- want\n%s", key, rel, run.stdout, want)
	}
	return nil
}

// ---- Scenario: Built check over the live record ----

func (s *s21State) givenLive(rel string) error {
	if rel != s21LiveRecord {
		return fmt.Errorf("live record %q, want %q", rel, s21LiveRecord)
	}
	if _, err := acceptance.ReadIndex(s.repo); err != nil {
		return fmt.Errorf("the committed acceptance index does not load: %v", err)
	}
	src, err := s21Read(s21StagePath(s.repo, "DH-S-21"))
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

func (s *s21State) readyOnRepo(cmdline string) error {
	if cmdline != "harness-gate "+strings.Join(s21ReadyArgs, " ") {
		return fmt.Errorf("unexpected command %q", cmdline)
	}
	run, _, err := s.s21Agrees(s.repo)
	if err != nil {
		return err
	}
	s.liveRun = run
	return nil
}

// liveVerdict: ready over the repository already agreed with the oracle; while the
// record is absent ready exits 1 naming it (open, never a pass).
func (s *s21State) liveVerdict() error {
	if s.liveRun == nil {
		return errors.New("ready has not run on the repository")
	}
	if !s.liveExists && s.liveRun.code == 0 {
		return fmt.Errorf("no live DH-S-21 record, yet ready exits 0\n%s", s.liveRun.stdout)
	}
	if s.liveRun.code != 0 && len(s21Blockers(s.liveRun.stdout)) == 0 {
		return fmt.Errorf("ready exits %d naming no blocker\n%s", s.liveRun.code, s.liveRun.stdout)
	}
	return nil
}

// liveRecordObligations: what the gate does not read, owed by a ready record.
func (s *s21State) liveRecordObligations() error {
	if s.liveRun.code != 0 {
		return nil
	}
	later := s21Table(s.liveSrc, "### Authored here, run later")
	for _, id := range []string{"DH-E-UICONV-2", "DH-E-UICONV-4", "DH-E-UICONV-5"} {
		if !slices.ContainsFunc(later, func(r map[string]string) bool {
			return r["scenario"] == id && strings.HasPrefix(r["result"], "not run")
		}) {
			return fmt.Errorf("ready exits 0 but %s has no authored-not-run row %s", s21LiveRecord, id)
		}
	}
	if !strings.Contains(s.liveSrc, "\nCleanup evidence:") {
		return fmt.Errorf("ready exits 0 but %s records no 21.13 cleanup evidence", s21LiveRecord)
	}
	if !strings.Contains(s.liveSrc, "TC-11g") {
		return fmt.Errorf("ready exits 0 but %s does not name the TC-11g corpus", s21LiveRecord)
	}
	return nil
}

const (
	s21Human2 = "| DH-E-HUMAN-2 | Linux (WSL) | guarded | required | real-model | scratch home | 0a1b2c3 | passed | runs/DH-S-21-guarded-0a1b2c3.txt |\n"
	s21Boot2  = "| DH-E-BOOT-2 | Linux (WSL) | guarded | required | no-model | scratch home | 0a1b2c3 | passed | runs/DH-S-21-guarded-0a1b2c3.txt |\n"
)

// builtLive: the intact ready_s21 (every condition met) makes ready exit 0; each
// condition of the scenario broken alone makes ready exit 1 with one blocker naming it.
func (s *s21State) builtLive() error {
	root, err := s.s21Entered("ready_s21")
	if err != nil {
		return err
	}
	if run, _, err := s.s21Agrees(root); err != nil {
		return err
	} else if run.code != 0 {
		return fmt.Errorf("ready over the intact ready_s21 exits %d, want 0\n%s", run.code, run.stdout)
	}
	for _, c := range []struct {
		name, stage, old, new string
		want                  []string
	}{
		{"step 21.5 without commit", "DH-S-21", "| 21.5 | DH-D-UICONV-3 | 0a1b2c3 |", "| 21.5 | DH-D-UICONV-3 |  |", []string{"step 21.5"}},
		{"step 21.13 row deleted", "DH-S-21", "| 21.13 |  | 0a1b2c3 | guarded batch runs/DH-S-21-guarded-0a1b2c3.txt |\n", "", []string{"step 21.13 has no row"}},
		{"step 21.4 proved by a manual check only", "DH-S-21", "| 21.4 | DH-D-UICONV-1 | 0a1b2c3 |", "| 21.4 | DH-D-UICONV-1 | manual |", []string{"step 21.4", "M3-C-7"}},
		{"real-model manual check row deleted", "DH-S-21", "| 21.7 | " + s21RealCheck + " | seen as described | operator | 0a1b2c3 | `manual` |\n", "", []string{"21.7"}},
		{"script-tag manual check row deleted", "DH-S-21", "| 21.1 | " + s21ScriptTag + " | seen as described | operator | 0a1b2c3 | `manual` |\n", "", []string{s21ScriptTag}},
		{"HUMAN-2 replayed only", "DH-S-21", s21Human2, strings.Replace(s21Human2, "| real-model |", "| replay |", 1), []string{"DH-E-HUMAN-2", "M3-C-6"}},
		{"HUMAN-2 no-model", "DH-S-21", s21Human2, strings.Replace(s21Human2, "| real-model |", "| no-model |", 1), []string{"DH-E-HUMAN-2", "real-model"}},
		{"HUMAN-2 failed", "DH-S-21", s21Human2, strings.Replace(s21Human2, "| passed |", "| failed |", 1), []string{"DH-E-HUMAN-2"}},
		{"BOOT-2 real-model", "DH-S-21", s21Boot2, strings.Replace(s21Boot2, "| no-model |", "| real-model |", 1), []string{"DH-E-BOOT-2", "no-model"}},
		{"BOOT-2 not run", "DH-S-21", s21Boot2, strings.Replace(s21Boot2, "| 0a1b2c3 | passed |", "|  | not run (lane down) |", 1), []string{"DH-E-BOOT-2", "not run"}},
		{"coverage below 85%", "DH-S-21", "app/web 85.4%", "app/web 84.9%", []string{"coverage 84.9% is below 85%"}},
		{"open list section absent", "DH-S-21", "## Open list\n", "## Open items\n", []string{`no "## Open list" section`}},
		{"open list item H-22 missing", "DH-S-21", "| H-22 | 43.2 | open |\n", "", []string{"held-open item H-22", "43.2"}},
		{"open list names an item not held open", "DH-S-21", "| H-10 | 29.7 | open |\n", "| H-10 | 29.7 | open |\n| H-11 | 36.5 | open |\n", []string{`"H-11" is not held open`}},
		{"open list H-6 closing step wrong", "DH-S-21", "| H-6 | 25.8 |", "| H-6 | 26.1 |", []string{"held-open item H-6", "25.8"}},
		{"open list H-2 closing step empty", "DH-S-21", "| H-2 | 23.13 |", "| H-2 |  |", []string{"held-open item H-2", "23.13"}},
		{"DH-S-20 not built", "DH-S-20", "| 20.7 | DH-D-UICORE-5 | 0a1b2c3 |", "| 20.7 | DH-D-UICORE-5 |  |", []string{"DH-S-20 is not built", "step 20.7"}},
	} {
		root, err := s.s21Entered("ready_s21")
		if err != nil {
			return err
		}
		if err := s21Edit(root, c.stage, c.old, c.new); err != nil {
			return fmt.Errorf("%s: %v", c.name, err)
		}
		run, _, err := s.s21Agrees(root)
		if err != nil {
			return fmt.Errorf("%s: %v", c.name, err)
		}
		b := s21Blockers(run.stdout)
		if run.code != 1 || len(b) != 1 {
			return fmt.Errorf("%s: ready exits %d with %d blocker(s), want 1 with one\n%s", c.name, run.code, len(b), run.stdout)
		}
		for _, w := range c.want {
			if !strings.Contains(b[0], w) {
				return fmt.Errorf("%s: the blocker does not name %q\n%s", c.name, w, run.stdout)
			}
		}
	}
	return nil
}

func (s *s21State) readyOpenGolden(tree, tree2, rel string) error {
	if tree != tree2 {
		return fmt.Errorf("tree %q but golden section %q", tree, tree2)
	}
	root, err := s.s21Entered(tree)
	if err != nil {
		return err
	}
	run, _, err := s.s21Agrees(root)
	if err != nil {
		return err
	}
	return s.s21MatchesGolden(tree, run, rel)
}

func (s *s21State) fixturesUnchanged() error {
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

// ---- Scenario: Manual check never closes a step ----

func (s *s21State) givenFixture(rel string) error {
	name, ok := strings.CutPrefix(rel, "testdata/closure/m3/")
	if !ok {
		return fmt.Errorf("fixture %q is not under testdata/closure/m3/", rel)
	}
	tree, err := s.s21Entered(name)
	if err != nil {
		return err
	}
	s.tree = tree
	return nil
}

// manualOnly: the tree's 21.1 step row carries no commit, only the manual check, and
// that check is recorded in the register (so the manual row exists and is the step's
// only proof).
func (s *s21State) manualOnly() error {
	src, err := s21Read(s21StagePath(s.tree, "DH-S-21"))
	if err != nil {
		return err
	}
	steps := s21Table(src, "## Steps")
	i := slices.IndexFunc(steps, func(r map[string]string) bool { return r["step"] == "21.1" })
	if i < 0 {
		return errors.New("the record has no step 21.1 row")
	}
	if c := steps[i]["commit"]; s21SHA.MatchString(c) || !strings.Contains(strings.ToLower(c), "manual") || !strings.Contains(c, "Chromium") {
		return fmt.Errorf("step 21.1 commit cell %q, want the manual Chromium check and no SHA", c)
	}
	manual := s21Table(src, "## Manual checks register")
	if !slices.ContainsFunc(manual, func(r map[string]string) bool {
		return r["step"] == "21.1" && r["check"] == s21ScriptTag && r["label"] == "manual" && r["seen"] != ""
	}) {
		return fmt.Errorf("the register has no seen manual row for step 21.1 %q", s21ScriptTag)
	}
	for _, st := range steps {
		if st["step"] != "21.1" && !s21SHA.MatchString(st["commit"]) {
			return fmt.Errorf("step %s also lacks a commit; 21.1 must be the only step open", st["step"])
		}
	}
	return nil
}

func (s *s21State) runsOnTree(cmdline string) error {
	rest, ok := strings.CutPrefix(cmdline, "harness-gate ")
	if !ok {
		return fmt.Errorf("not a harness-gate command: %q", cmdline)
	}
	args, ok := strings.CutSuffix(rest, " --root <tree>")
	if !ok {
		return fmt.Errorf("command %q does not end in --root <tree>", cmdline)
	}
	if args != strings.Join(s21ReadyArgs, " ") {
		return fmt.Errorf("unexpected command %q", cmdline)
	}
	run, _, err := s.s21Agrees(s.tree)
	if err != nil {
		return err
	}
	s.runs = append(s.runs, run)
	return nil
}

func (s *s21State) last() (*s21Run, error) {
	if len(s.runs) == 0 {
		return nil, errors.New("ready has not run on the tree")
	}
	return s.runs[len(s.runs)-1], nil
}

func (s *s21State) oneBlocker(step, code string) error {
	run, err := s.last()
	if err != nil {
		return err
	}
	b := s21Blockers(run.stdout)
	if run.code != 1 || len(b) != 1 {
		return fmt.Errorf("ready exits %d with %d blocker(s), want 1 with one\n%s", run.code, len(b), run.stdout)
	}
	if !strings.HasPrefix(b[0], "step "+step+":") || !strings.Contains(b[0], code) || !strings.Contains(b[0], "manual check") {
		return fmt.Errorf("blocker %q does not refuse step %s's manual-only proof under %s", b[0], step, code)
	}
	return nil
}

func (s *s21State) manualGolden(tree, rel string) error {
	run, err := s.last()
	if err != nil {
		return err
	}
	return s.s21MatchesGolden(tree, run, rel)
}

func (s *s21State) commitChanged(sha string) error {
	return s21Edit(s.tree, "DH-S-21", s21ManualStep, "| 21.1 |  | "+sha+" |")
}

func (s *s21State) readyZero() error {
	run, err := s.last()
	if err != nil {
		return err
	}
	if run.code != 0 {
		return fmt.Errorf("ready exits %d, want 0\n%s", run.code, run.stdout)
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_dh_s_21_stage_record_and_m3_open_list(ctx *godog.ScenarioContext) {
	s := &s21State{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = s21State{hashes: map[string]map[string][32]byte{}}
		return c, s.init()
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range s.tmpDirs {
			_ = os.RemoveAll(d)
		}
		return c, err
	})

	ctx.Step(`^the committed DH-S-21 live record "([^"]*)" and the acceptance index$`, s.givenLive)
	ctx.Step(`^"([^"]*)" runs on the repository$`, s.readyOnRepo)
	ctx.Step(`^ready exits 0 only when 21\.1\.\.21\.13 carry commits, both manual checks have rows, DH-E-HUMAN-2 and DH-E-BOOT-2 read passed with real-model and no-model evidence, and the open list names a closing step for each item; otherwise it names each blocker$`, s.liveVerdict)
	ctx.Step(`^when it exits 0 the live record also holds the authored-not-run rows, the 21\.13 cleanup evidence and the TC-11g corpus$`, s.liveRecordObligations)
	ctx.Step(`^the S21 built check is live over ready_s21: intact it exits 0, and with each condition broken alone ready exits 1 with one blocker naming it$`, s.builtLive)
	ctx.Step(`^over the fixture tree "([^"]*)" its stdout equals the "([^"]*)" DH-S-21 section of "([^"]*)"$`, s.readyOpenGolden)
	ctx.Step(`^the committed S21 fixture trees are unchanged$`, s.fixturesUnchanged)

	ctx.Step(`^the S21 fixture tree "([^"]*)" entered over the closed M2 tree$`, s.givenFixture)
	ctx.Step(`^in its DH-S-21 record step 21\.1's only proof is the manual Chromium check$`, s.manualOnly)
	ctx.Step(`^"([^"]*)" runs$`, s.runsOnTree)
	ctx.Step(`^ready exits 1 with one blocker for step (21\.\d+) naming "([^"]*)"$`, s.oneBlocker)
	ctx.Step(`^its stdout equals the "([^"]*)" DH-S-21 section of "([^"]*)"$`, s.manualGolden)
	ctx.Step(`^step 21\.1's commit alone is changed to "([^"]*)"$`, s.commitChanged)
	ctx.Step(`^ready exits 0$`, s.readyZero)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_dh_s_21_stage_record_and_m3_open_list(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_dh_s_21_stage_record_and_m3_open_list,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_dh_s_21_stage_record_and_m3_open_list.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("DH-S-21 stage record and M3 open list scenarios failed")
	}
}
