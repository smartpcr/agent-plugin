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
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

var (
	m2eEntry   = closure.Entries["harness:DSH-M3"]
	m2eM2Entry = closure.Entries["harness:DSH-M2"]
)

var (
	m2eBuildOnce sync.Once
	m2eGateBin   string
	m2eBuildErr  error
)

// m2eModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M3.
func m2eModuleRoot() (string, error) {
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

func m2eBuildGate() (string, error) {
	m2eBuildOnce.Do(func() {
		root, err := m2eModuleRoot()
		if err != nil {
			m2eBuildErr = err
			return
		}
		dir, err := os.MkdirTemp("", "harness-gate-m2e-e2e-")
		if err != nil {
			m2eBuildErr = err
			return
		}
		name := "harness-gate"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		m2eGateBin = filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", m2eGateBin, ".")
		cmd.Dir = root
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
			return strings.HasPrefix(strings.ToUpper(kv), "GOWORK=")
		}), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			m2eBuildErr = fmt.Errorf("build harness-gate: %v\n%s", err, out)
		}
	})
	return m2eGateBin, m2eBuildErr
}

type m2eRun struct {
	stdout, stderr string
	code           int
}

func m2eExec(args ...string) (m2eRun, error) {
	bin, err := m2eBuildGate()
	if err != nil {
		return m2eRun{}, err
	}
	cmd := exec.Command(bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return m2eRun{}, fmt.Errorf("run %v: %w", args, err)
		}
		code = exit.ExitCode()
	}
	return m2eRun{stdout: strings.ReplaceAll(stdout.String(), "\r\n", "\n"), stderr: stderr.String(), code: code}, nil
}

// m2eBlockers are the "  - " lines of a gate run's stdout.
func m2eBlockers(stdout string) []string {
	var out []string
	for _, line := range strings.Split(stdout, "\n") {
		if b, ok := strings.CutPrefix(line, "  - "); ok {
			out = append(out, b)
		}
	}
	return out
}

func m2eHashTree(dir string) (map[string][32]byte, error) {
	out := map[string][32]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = sha256.Sum256(data)
		return nil
	})
	return out, err
}

func m2eReadGolden(rel string) (string, error) {
	root, err := m2eModuleRoot()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n"), nil
}

type m2eState struct {
	texts  map[string]string // in-memory record texts, by repository-relative path
	unmet  []string
	ran    bool
	tree   string
	hashes map[string][32]byte
	run    m2eRun
	ran2   bool
	m2runs map[string]m2eRun
}

// --- in-process (string fixtures) -------------------------------------------------

// m2eTextPaths are every file the M3 entry reads, by repository-relative path.
func m2eTextPaths() []string {
	var out []string
	for _, st := range m2eM2Entry.PriorStages {
		out = append(out, closure.RecordPath(m2eM2Entry.Prior, st))
	}
	out = append(out, closure.ClosureRecordPath(m2eM2Entry.Prior))
	for _, st := range m2eEntry.PriorStages {
		out = append(out, closure.RecordPath(m2eEntry.Prior, st))
	}
	return append(out, closure.ClosureRecordPath(m2eEntry.Prior), acceptance.IndexPath)
}

func (s *m2eState) textsAllMet() error {
	root, err := m2eModuleRoot()
	if err != nil {
		return err
	}
	tree := filepath.Join(root, "testdata", "entry", "m3", "m2_closed")
	s.texts = map[string]string{}
	for _, rel := range m2eTextPaths() {
		data, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		s.texts[rel] = strings.ReplaceAll(string(data), "\r\n", "\n")
	}
	if n := len(m2eEntry.PriorStages); n != 7 {
		return fmt.Errorf("the M3 entry has %d prior stages, want seven", n)
	}
	return nil
}

var m2eStatusRe = regexp.MustCompile(`(?m)^Closure status:.*$`)

func (s *m2eState) setStatus(rel, line string) error {
	t, ok := s.texts[rel]
	if !ok {
		return fmt.Errorf("no in-memory text %s", rel)
	}
	if n := len(m2eStatusRe.FindAllString(t, -1)); n != 1 {
		return fmt.Errorf("%s has %d status lines, want 1", rel, n)
	}
	s.texts[rel] = m2eStatusRe.ReplaceAllLiteralString(t, line)
	return nil
}

func (s *m2eState) replaceOnce(rel, old, new string) error {
	t, ok := s.texts[rel]
	if !ok {
		return fmt.Errorf("no in-memory text %s", rel)
	}
	if strings.Count(t, old) != 1 {
		return fmt.Errorf("%s: %q occurs %d times, want once", rel, old, strings.Count(t, old))
	}
	s.texts[rel] = strings.Replace(t, old, new, 1)
	return nil
}

func (s *m2eState) m2RecordReads(stage, line string) error {
	if !slices.Contains(m2eEntry.PriorStages, stage) {
		return fmt.Errorf("%s is not an M2 stage", stage)
	}
	return s.setStatus(closure.RecordPath(m2eEntry.Prior, stage), line)
}

var (
	m2eChangeM1   = regexp.MustCompile(`^M1 record (DH-S-\d+) reads "([^"]*)"$`)
	m2eChangeDecl = regexp.MustCompile(`^M2 closure declares "([^"]*)"$`)
	m2eChangeRow  = regexp.MustCompile(`^DH-S-16 guarded row (\S+) \[([^\]]+)\] not run$`)
	m2eChangeBT   = regexp.MustCompile(`^built-through reads (DH-S-\d+)$`)
	m2eChangeDrop = regexp.MustCompile(`^M2 closure drops the (DH-D-[A-Z]+-\d+) row$`)
	m2eRowRe      = func(id, variant string) *regexp.Regexp {
		return regexp.MustCompile(`(?m)^\| ` + regexp.QuoteMeta(id) + ` \| ` + regexp.QuoteMeta(variant) + ` \| guarded \|.*$`)
	}
)

func (s *m2eState) change(desc string) error {
	m2Closure := closure.ClosureRecordPath(m2eEntry.Prior)
	switch {
	case m2eChangeM1.MatchString(desc):
		m := m2eChangeM1.FindStringSubmatch(desc)
		if !slices.Contains(m2eM2Entry.PriorStages, m[1]) {
			return fmt.Errorf("%s is not an M1 stage", m[1])
		}
		return s.setStatus(closure.RecordPath(m2eM2Entry.Prior, m[1]), m[2])
	case m2eChangeDecl.MatchString(desc):
		return s.replaceOnce(m2Closure, "M2 reached: yes.", m2eChangeDecl.FindStringSubmatch(desc)[1])
	case m2eChangeRow.MatchString(desc):
		m := m2eChangeRow.FindStringSubmatch(desc)
		rel := closure.RecordPath(m2eEntry.Prior, "DH-S-16")
		re := m2eRowRe(m[1], m[2])
		if n := len(re.FindAllString(s.texts[rel], -1)); n != 1 {
			return fmt.Errorf("%s: %d guarded rows %s [%s], want 1", rel, n, m[1], m[2])
		}
		s.texts[rel] = re.ReplaceAllLiteralString(s.texts[rel], "| "+m[1]+" | "+m[2]+" | guarded | required |  |  | not run |  |")
		return nil
	case m2eChangeBT.MatchString(desc):
		return s.replaceOnce(acceptance.IndexPath, "built-through: DH-S-18", "built-through: "+m2eChangeBT.FindStringSubmatch(desc)[1])
	case m2eChangeDrop.MatchString(desc):
		id := m2eChangeDrop.FindStringSubmatch(desc)[1]
		re := regexp.MustCompile(`(?m)^\| ` + regexp.QuoteMeta(id) + ` \|.*\n`)
		if n := len(re.FindAllString(s.texts[m2Closure], -1)); n != 1 {
			return fmt.Errorf("%s: %d rows for %s, want 1", m2Closure, n, id)
		}
		s.texts[m2Closure] = re.ReplaceAllLiteralString(s.texts[m2Closure], "")
		return nil
	}
	return fmt.Errorf("unknown change %q", desc)
}

func (s *m2eState) parse(rel string, extra ...string) (*closure.Record, error) {
	rec, err := closure.ParseDocument(rel, strings.NewReader(s.texts[rel]), extra...)
	if err != nil {
		return nil, fmt.Errorf("ParseDocument %s: %w", rel, err)
	}
	return rec, nil
}

// inputs assembles the M3 entry's inputs from the in-memory texts, the way
// ReadEntryInputs would from files.
func (s *m2eState) inputs() (closure.EntryInputs, error) {
	x, err := acceptance.ParseIndex(strings.NewReader(s.texts[acceptance.IndexPath]))
	if err != nil {
		return closure.EntryInputs{}, fmt.Errorf("ParseIndex: %w", err)
	}
	m2in := closure.EntryInputs{Records: map[string]*closure.Record{}, BuiltThrough: x.BuiltThrough}
	for _, st := range m2eM2Entry.PriorStages {
		if m2in.Records[st], err = s.parse(closure.RecordPath(m2eM2Entry.Prior, st)); err != nil {
			return m2in, err
		}
	}
	if m2in.Closure, err = s.parse(closure.ClosureRecordPath(m2eM2Entry.Prior), closure.DeliverablesHeading); err != nil {
		return m2in, err
	}
	in := closure.EntryInputs{
		Records:       map[string]*closure.Record{},
		BuiltThrough:  x.BuiltThrough,
		Required:      map[string]closure.EntryInputs{"harness:DSH-M2": m2in},
		Index:         x,
		ClosureSource: []byte(s.texts[closure.ClosureRecordPath(m2eEntry.Prior)]),
	}
	for _, st := range m2eEntry.PriorStages {
		if in.Records[st], err = s.parse(closure.RecordPath(m2eEntry.Prior, st)); err != nil {
			return in, err
		}
	}
	in.Closure, err = s.parse(closure.ClosureRecordPath(m2eEntry.Prior), closure.DeliverablesHeading)
	return in, err
}

func (s *m2eState) predicateRuns() error {
	in, err := s.inputs()
	if err != nil {
		return err
	}
	s.unmet, s.ran = m2eEntry.Check(in), true
	return nil
}

func (s *m2eState) checkRan() error {
	if !s.ran {
		return errors.New("the entry predicate did not run")
	}
	return nil
}

func (s *m2eState) none() error {
	if err := s.checkRan(); err != nil {
		return err
	}
	if len(s.unmet) != 0 {
		return fmt.Errorf("unmet %q, want none", s.unmet)
	}
	return nil
}

func (s *m2eState) failsWith(n int) error {
	if err := s.checkRan(); err != nil {
		return err
	}
	if len(s.unmet) != n {
		return fmt.Errorf("%d unmet %q, want %d", len(s.unmet), s.unmet, n)
	}
	return nil
}

func (s *m2eState) everyNames(text string) error {
	if err := s.checkRan(); err != nil {
		return err
	}
	for _, u := range s.unmet {
		if !strings.Contains(u, text) {
			return fmt.Errorf("unmet condition %q does not name %q", u, text)
		}
	}
	return nil
}

func (s *m2eState) unmetNames(text string) error {
	if err := s.checkRan(); err != nil {
		return err
	}
	if !slices.ContainsFunc(s.unmet, func(u string) bool { return strings.Contains(u, text) }) {
		return fmt.Errorf("no unmet condition names %q; unmet %q", text, s.unmet)
	}
	return nil
}

func (s *m2eState) equalsTreeReading(rel string) error {
	root, err := m2eModuleRoot()
	if err != nil {
		return err
	}
	in, err := closure.ReadEntryInputs(filepath.Join(root, filepath.FromSlash(rel)), m2eEntry)
	if err != nil {
		return fmt.Errorf("ReadEntryInputs: %w", err)
	}
	if got := m2eEntry.Check(in); !slices.Equal(got, s.unmet) {
		return fmt.Errorf("the tree reads %q, the in-memory texts %q", got, s.unmet)
	}
	return nil
}

// --- CLI over committed trees -------------------------------------------------------

func (s *m2eState) fixtureTree(rel string) error {
	root, err := m2eModuleRoot()
	if err != nil {
		return err
	}
	dir := filepath.Join(root, filepath.FromSlash(rel))
	for _, p := range m2eTextPaths() {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); err != nil {
			return fmt.Errorf("fixture tree %s: %w", rel, err)
		}
	}
	if s.hashes, err = m2eHashTree(dir); err != nil {
		return err
	}
	s.tree, s.ran2 = dir, false
	return nil
}

func (s *m2eState) runGate(args ...string) error {
	if s.tree == "" {
		return errors.New("no tree given")
	}
	r, err := m2eExec(append(args, "--root", s.tree)...)
	if err != nil {
		return err
	}
	if r.code == 2 {
		return fmt.Errorf("%v exited 2 (usage or read error): %s", args, r.stderr)
	}
	s.run, s.ran2 = r, true
	return nil
}

func (s *m2eState) runEntry() error {
	return s.runGate("entry", "--story", "harness:DSH-M3")
}

func (s *m2eState) runStageEntry() error {
	return s.runGate("entry", "--story", "harness:DSH-M3", "--stage", "DH-S-22")
}

func (s *m2eState) runReadyS19() error {
	return s.runGate("ready", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built")
}

func (s *m2eState) checkRun() error {
	if !s.ran2 {
		return errors.New("the gate did not run")
	}
	return nil
}

func (s *m2eState) exits(code int) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	if s.run.code != code {
		return fmt.Errorf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", s.run.code, code, s.run.stdout, s.run.stderr)
	}
	return nil
}

func (s *m2eState) exitsNonZero() error {
	if err := s.checkRun(); err != nil {
		return err
	}
	if s.run.code == 0 {
		return fmt.Errorf("exit 0, want non-zero\n%s", s.run.stdout)
	}
	if s.run.stderr != "" {
		return fmt.Errorf("unexpected stderr: %s", s.run.stderr)
	}
	return nil
}

func (s *m2eState) stdoutGolden(rel string) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	want, err := m2eReadGolden(rel)
	if err != nil {
		return err
	}
	if s.run.stdout != want {
		return fmt.Errorf("stdout differs from %s\n--- got\n%s--- want\n%s", rel, s.run.stdout, want)
	}
	return nil
}

func (s *m2eState) blockerCount(n int) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	if bs := m2eBlockers(s.run.stdout); len(bs) != n {
		return fmt.Errorf("%d blockers %q, want %d", len(bs), bs, n)
	}
	if !strings.Contains(s.run.stdout, fmt.Sprintf(", %d blockers:", n)) {
		return fmt.Errorf("head line does not count %d blockers:\n%s", n, s.run.stdout)
	}
	return nil
}

func (s *m2eState) blockerNames(text string) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	if bs := m2eBlockers(s.run.stdout); !slices.ContainsFunc(bs, func(b string) bool { return strings.Contains(b, text) }) {
		return fmt.Errorf("no blocker names %q:\n%s", text, s.run.stdout)
	}
	return nil
}

func (s *m2eState) noM2StatusLine() error {
	if err := s.checkRun(); err != nil {
		return err
	}
	for _, b := range m2eBlockers(s.run.stdout) {
		for _, st := range m2eEntry.PriorStages {
			if strings.HasPrefix(b, st+": ") || strings.Contains(b, closure.RecordPath(m2eEntry.Prior, st)+" reads") {
				return fmt.Errorf("blocker %q is an M2 status-line condition", b)
			}
		}
	}
	return nil
}

func (s *m2eState) stdoutReports(text string) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	if !strings.Contains(s.run.stdout, text) {
		return fmt.Errorf("stdout does not contain %q:\n%s", text, s.run.stdout)
	}
	if bs := m2eBlockers(s.run.stdout); len(bs) != 0 {
		return fmt.Errorf("a passing run printed blockers %q", bs)
	}
	return nil
}

func (s *m2eState) treeUnchanged() error {
	after, err := m2eHashTree(s.tree)
	if err != nil {
		return err
	}
	if len(after) != len(s.hashes) {
		return fmt.Errorf("fixture file count changed: %d -> %d", len(s.hashes), len(after))
	}
	for k, v := range s.hashes {
		if after[k] != v {
			return fmt.Errorf("fixture %s changed", k)
		}
	}
	return nil
}

func (s *m2eState) copyPlusRecord(tree, record string) error {
	root, err := m2eModuleRoot()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "m2e-tree-")
	if err != nil {
		return err
	}
	if err := os.CopyFS(tmp, os.DirFS(filepath.Join(root, filepath.FromSlash(tree)))); err != nil {
		return err
	}
	src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(record)))
	if err != nil {
		return err
	}
	ev := filepath.Join(tmp, filepath.FromSlash(closure.EvidenceDir("harness:DSH-M3")))
	if err := os.MkdirAll(ev, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ev, filepath.Base(record)), src, 0o644); err != nil {
		return err
	}
	s.tree, s.hashes, s.ran2 = tmp, nil, false
	return nil
}

// goldenSection is the output under the "<head>\n" line of a golden, up to the next line
// that starts with prefix.
func m2eGoldenSection(golden, head, prefix string) (string, error) {
	i := strings.Index(golden, head+"\n")
	if i < 0 {
		return "", fmt.Errorf("no section %q", head)
	}
	rest := golden[i+len(head)+1:]
	if j := strings.Index(rest, "\n"+prefix); j >= 0 {
		rest = rest[:j+1]
	}
	return rest, nil
}

func (s *m2eState) stdoutSection(head, rel string) error {
	if err := s.checkRun(); err != nil {
		return err
	}
	g, err := m2eReadGolden(rel)
	if err != nil {
		return err
	}
	want, err := m2eGoldenSection(g, head, "$ ")
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	if s.run.stdout != want {
		return fmt.Errorf("stdout differs from the %q section of %s\n--- got\n%s--- want\n%s", head, rel, s.run.stdout, want)
	}
	return nil
}

func (s *m2eState) runM2Ready(list string) error {
	root, err := m2eModuleRoot()
	if err != nil {
		return err
	}
	s.m2runs = map[string]m2eRun{}
	for _, tree := range strings.Split(list, ",") {
		tree = strings.TrimSpace(tree)
		tmp, err := os.MkdirTemp("", "m2e-m2-")
		if err != nil {
			return err
		}
		if err := os.CopyFS(tmp, os.DirFS(filepath.Join(root, "testdata", "closure", tree))); err != nil {
			return err
		}
		r, err := m2eExec("ready", "--stage", "DH-S-16", "--built", "--root", tmp)
		_ = os.RemoveAll(tmp)
		if err != nil {
			return err
		}
		s.m2runs[tree] = r
	}
	return nil
}

func (s *m2eState) m2ReadyGolden(rel string) error {
	if len(s.m2runs) == 0 {
		return errors.New("no M2 ready runs")
	}
	g, err := m2eReadGolden(rel)
	if err != nil {
		return err
	}
	for tree, r := range s.m2runs {
		head := fmt.Sprintf("== %s: ready --built (exit %d)", tree, r.code)
		want, err := m2eGoldenSection(g, head, "== ")
		if err != nil {
			return fmt.Errorf("%s (exit code may differ from the golden): %w", rel, err)
		}
		got := r.stdout
		if r.stderr != "" {
			got += "stderr: " + r.stderr
		}
		if got != want {
			return fmt.Errorf("%s: ready differs from %s\n--- got\n%s--- want\n%s", tree, rel, got, want)
		}
	}
	return nil
}

// --- live / oracle --------------------------------------------------------------------

func (s *m2eState) liveRepo() error {
	root, err := m2eModuleRoot()
	if err != nil {
		return err
	}
	repo := filepath.Dir(filepath.Dir(root))
	for _, story := range []string{"harness:DSH-M1", "harness:DSH-M2"} {
		if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(closure.EvidenceDir(story)))); err != nil {
			return fmt.Errorf("live %s evidence: %w", story, err)
		}
	}
	s.tree, s.hashes, s.ran2 = repo, nil, false
	return nil
}

var (
	m2eStatusLine = regexp.MustCompile(`^Closure status:\s*(.*?)\s*$`)
	m2eClosedAt   = regexp.MustCompile(`^closed( at [0-9a-f]{7,40})?$`)
	m2eSHA        = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

// m2eClosed reads a record's first status line without the closure package.
func m2eClosed(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, l := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if m := m2eStatusLine.FindStringSubmatch(l); m != nil {
			return m2eClosedAt.MatchString(m[1])
		}
	}
	return false
}

// m2eTable returns the rows (lower-case header -> cell, backticks trimmed) of the first
// markdown table under the "## <heading>" line of src.
func m2eTable(src, heading string) ([]map[string]string, bool) {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == heading })
	if start < 0 {
		return nil, false
	}
	var header []string
	var rows []map[string]string
	for _, l := range lines[start+1:] {
		tl := strings.TrimSpace(l)
		if strings.HasPrefix(tl, "#") {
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
	return rows, true
}

// m2eOwedGuarded are the step 16.8 guarded rows DH-S-16 owes (impl.md 16.8): each
// scenario on Linux (WSL), Windows and macOS, DH-E-STORE-2 on Linux (WSL) only.
var m2eOwedGuarded = []string{
	"DH-E-STORE-1 [Linux (WSL)]", "DH-E-STORE-1 [Windows]", "DH-E-STORE-1 [macOS]",
	"DH-E-STORE-2 [Linux (WSL)]",
	"DH-E-STORE-6 [Linux (WSL)]", "DH-E-STORE-6 [Windows]", "DH-E-STORE-6 [macOS]",
	"DH-E-FS-3 [Linux (WSL)]", "DH-E-FS-3 [Windows]", "DH-E-FS-3 [macOS]",
}

type m2eOracle struct {
	m2Code        int
	m2Blockers    []string
	notClosed     []string // M2 stages whose status line is not closed
	closureExists bool
	closureIssues []string // deliverable IDs the M2 closure table does not list well
	milestoneOpen []string // tokens: "DH-S-17 ", "DH-S-18 ", "<id> [<variant>]"
	declaration   string
	built         int
}

func (o m2eOracle) met() bool {
	return o.m2Code == 0 && len(o.notClosed) == 0 && o.closureExists && len(o.closureIssues) == 0 &&
		len(o.milestoneOpen) == 0 && o.declaration == "yes" && o.built >= 18
}

// m2eScenarioRowsUnmet reads an acceptance-stage record's "## Scenarios" table without
// the closure package and names each row an acceptance close cannot accept: a result
// other than passed, "out of scope (<decision>)" or a recorded leg's failure; a row that
// ran without its environment, commit SHA or artifacts; or a table with no row that ran.
// Rows whose evidence reads replay are left to the gate (they are judged against the
// index's real-model entries).
func m2eScenarioRowsUnmet(src string) []string {
	rows, ok := m2eTable(src, "## Scenarios")
	if !ok {
		return []string{"no ## Scenarios section"}
	}
	var unmet []string
	ran := false
	for _, r := range rows {
		if strings.EqualFold(r["evidence"], "replay") {
			continue
		}
		name := r["scenario"] + " [" + r["variant"] + "]"
		result := strings.ToLower(strings.TrimSpace(r["result"]))
		leg := strings.ToLower(r["leg"])
		passed := result == "passed" || strings.HasPrefix(result, "passed (")
		failed := strings.HasPrefix(result, "failed")
		venue, hasVenue := r["venue"]
		switch {
		case leg != "" && leg != "required" && leg != "recorded",
			hasVenue && !slices.Contains([]string{"guarded", "acceptance", "later"}, strings.ToLower(venue)):
			unmet = append(unmet, name)
			continue
		case passed, failed && leg == "recorded":
			if r["environment"] == "" || !m2eSHA.MatchString(r["commit"]) || r["artifacts"] == "" {
				unmet = append(unmet, name)
				continue
			}
			ran = true
		case strings.HasPrefix(result, "out of scope (") && strings.HasSuffix(result, ")") &&
			strings.TrimSpace(result[len("out of scope ("):len(result)-1]) != "":
		default:
			unmet = append(unmet, name)
		}
	}
	if !ran && len(unmet) == 0 {
		unmet = append(unmet, "no scenario row that ran")
	}
	return unmet
}

func m2eReadOracle(root string) (m2eOracle, error) {
	o := m2eOracle{built: -1}
	// The M2 entry conditions M3 entry repeats ("harness:DSH-M2 entry: ...") are taken
	// from "harness-gate entry --story harness:DSH-M2", which its own e2e suite tests
	// against the M1 records; here they are compared for parity, not re-derived.
	m2, err := m2eExec("entry", "--story", "harness:DSH-M2", "--root", root)
	if err != nil {
		return o, err
	}
	if m2.code == 2 {
		return o, fmt.Errorf("M2 entry exited 2: %s", m2.stderr)
	}
	o.m2Code, o.m2Blockers = m2.code, m2eBlockers(m2.stdout)
	ev := filepath.Join(root, filepath.FromSlash(closure.EvidenceDir(m2eEntry.Prior)))
	for _, st := range m2eEntry.PriorStages {
		if !m2eClosed(filepath.Join(ev, st+".md")) {
			o.notClosed = append(o.notClosed, st)
		}
	}
	src, err := os.ReadFile(filepath.Join(ev, "closure.md"))
	o.closureExists = err == nil
	if o.closureExists {
		rows, _ := m2eTable(string(src), closure.DeliverablesHeading)
		count := map[string]int{}
		for _, r := range rows {
			count[r["deliverable"]]++
		}
		for _, r := range rows {
			id := r["deliverable"]
			reason := r["reason"]
			if _, ok := r["reason"]; !ok {
				reason = r["finishing stage or held-open item"]
			}
			if !slices.Contains(m2eEntry.Deliverables, id) || count[id] != 1 ||
				(r["state"] != "done" && r["state"] != "built") || (r["state"] == "built" && reason == "") {
				o.closureIssues = append(o.closureIssues, id)
			}
		}
		for _, id := range m2eEntry.Deliverables {
			if count[id] == 0 {
				o.closureIssues = append(o.closureIssues, id)
			}
		}
		for _, l := range strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "M2 reached:"); ok {
				o.declaration = strings.TrimSuffix(strings.TrimSpace(v), ".")
				break
			}
		}
	}
	// DH-S-17 and DH-S-18 are read from the record contents (status line plus every
	// scenario row, m2eScenarioRowsUnmet) independently of the gate. The parts of the
	// close predicate those contents cannot show (the acceptance index's listing of the
	// stage's scenarios, scope-decision names, replay rows) are delegated to
	// "harness-gate close", which is tested separately; the two readings must agree
	// wherever the contents decide, so a close regression that accepts an unmet row fails
	// here instead of moving both sides together.
	for _, st := range []string{"DH-S-17", "DH-S-18"} {
		path := filepath.Join(ev, st+".md")
		if !m2eClosed(path) {
			o.milestoneOpen = append(o.milestoneOpen, st+" ")
			continue
		}
		var unmet []string
		if data, err := os.ReadFile(path); err != nil {
			unmet = []string{err.Error()}
		} else {
			unmet = m2eScenarioRowsUnmet(string(data))
		}
		c, err := m2eExec("close", "--story", m2eEntry.Prior, "--stage", st, "--root", root)
		if err != nil {
			return o, err
		}
		if len(unmet) > 0 && c.code == 0 {
			return o, fmt.Errorf("close accepts %s, whose record the oracle reads as unmet: %q\n%s", st, unmet, c.stdout)
		}
		if len(unmet) > 0 || c.code != 0 {
			o.milestoneOpen = append(o.milestoneOpen, st+" ")
		}
	}
	s16, err := os.ReadFile(filepath.Join(ev, "DH-S-16.md"))
	if err != nil {
		o.milestoneOpen = append(o.milestoneOpen, "DH-S-16")
	} else {
		rows, _ := m2eTable(string(s16), "## Scenarios")
		byKey := map[string][]map[string]string{}
		for _, r := range rows {
			if r["venue"] == "guarded" {
				k := r["scenario"] + " [" + r["variant"] + "]"
				byKey[k] = append(byKey[k], r)
			}
		}
		for _, k := range m2eOwedGuarded {
			rs := byKey[k]
			if len(rs) != 1 {
				o.milestoneOpen = append(o.milestoneOpen, k)
				continue
			}
			r := rs[0]
			switch {
			case strings.HasSuffix(k, "[macOS]") && r["result"] == "out of scope (platforms-windows-wsl)":
			case r["result"] == "passed" && r["environment"] != "" && m2eSHA.MatchString(r["commit"]) && r["artifacts"] != "":
			default:
				o.milestoneOpen = append(o.milestoneOpen, k)
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(acceptance.IndexPath))); err == nil {
		for _, l := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "built-through: DH-S-"); ok {
				if o.built, err = strconv.Atoi(strings.Fields(v)[0]); err != nil {
					return o, fmt.Errorf("built-through %q: %w", l, err)
				}
				break
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return o, err
	}
	return o, nil
}

func (s *m2eState) oracleIff() error {
	if err := s.checkRun(); err != nil {
		return err
	}
	o, err := m2eReadOracle(s.tree)
	if err != nil {
		return err
	}
	if met := o.met(); met != (s.run.code == 0) {
		return fmt.Errorf("entry exited %d but the oracle finds the conditions met=%v (%+v)\n%s", s.run.code, met, o, s.run.stdout)
	}
	if s.run.code != 0 && s.run.code != 1 {
		return fmt.Errorf("entry exited %d, want 0 or 1", s.run.code)
	}
	return nil
}

func (s *m2eState) oracleExact() error {
	if err := s.checkRun(); err != nil {
		return err
	}
	o, err := m2eReadOracle(s.tree)
	if err != nil {
		return err
	}
	closurePath := closure.ClosureRecordPath(m2eEntry.Prior)
	var required, stages, closureLines, refused []string
	var declared, closureMissing, low bool
	got := m2eBlockers(s.run.stdout)
	for _, b := range got {
		switch {
		case strings.HasPrefix(b, "harness:DSH-M2 entry: "):
			required = append(required, strings.TrimPrefix(b, "harness:DSH-M2 entry: "))
		case strings.HasPrefix(b, "DH-S-"):
			stages = append(stages, b[:strings.Index(b, ":")])
		case strings.HasPrefix(b, "no "+m2eEntry.Prior+" closure record "):
			closureMissing = true
		case strings.HasPrefix(b, closurePath+": "):
			closureLines = append(closureLines, b)
		case strings.HasPrefix(b, "M2 refused: "):
			refused = append(refused, b)
		case strings.HasPrefix(b, closurePath+":"):
			declared = true
		case strings.HasPrefix(b, "built-through in "), strings.HasPrefix(b, "no acceptance index "):
			low = true
		default:
			return fmt.Errorf("blocker %q names no M3 entry condition", b)
		}
	}
	if s.run.code != 0 && !strings.Contains(s.run.stdout, fmt.Sprintf(", %d blocker", len(got))) {
		return fmt.Errorf("head line does not count %d blockers:\n%s", len(got), s.run.stdout)
	}
	if !slices.Equal(required, o.m2Blockers) {
		return fmt.Errorf("M2 entry conditions %q; the M2 entry itself names %q", required, o.m2Blockers)
	}
	if !slices.Equal(stages, o.notClosed) {
		return fmt.Errorf("M2 records named %v, the status lines leave %v not closed", stages, o.notClosed)
	}
	if closureMissing == o.closureExists {
		return fmt.Errorf("closure-missing named %v; the record exists %v", closureMissing, o.closureExists)
	}
	if o.closureExists && len(closureLines) != len(o.closureIssues) {
		return fmt.Errorf("%d closure-table conditions %q, the oracle finds %d %v", len(closureLines), closureLines, len(o.closureIssues), o.closureIssues)
	}
	for _, id := range o.closureIssues {
		if !slices.ContainsFunc(closureLines, func(l string) bool { return strings.Contains(l, id) }) {
			return fmt.Errorf("no closure-table condition names %s", id)
		}
	}
	for _, tok := range o.milestoneOpen {
		if !slices.ContainsFunc(refused, func(l string) bool { return strings.Contains(l, tok) }) {
			return fmt.Errorf("no M2 milestone condition names %q:\n%s", tok, strings.Join(refused, "\n"))
		}
	}
	for _, l := range refused {
		if !slices.ContainsFunc(o.milestoneOpen, func(tok string) bool { return strings.Contains(l, tok) }) {
			return fmt.Errorf("M2 milestone condition %q names nothing the oracle finds open %q", l, o.milestoneOpen)
		}
	}
	if o.closureExists && ((o.declaration != "yes" && !declared) || (o.declaration == "yes" && len(refused) > 0 && declared)) {
		return fmt.Errorf("declaration %q, declaration condition named %v", o.declaration, declared)
	}
	if low != (o.built < 18) {
		return fmt.Errorf("built-through DH-S-%d, built-through condition named %v", o.built, low)
	}
	return nil
}

func (s *m2eState) equalsInProcess() error {
	if err := s.checkRun(); err != nil {
		return err
	}
	in, err := closure.ReadEntryInputs(s.tree, m2eEntry)
	if err != nil {
		return fmt.Errorf("ReadEntryInputs: %w", err)
	}
	if want, got := m2eEntry.Check(in), m2eBlockers(s.run.stdout); !slices.Equal(got, want) {
		return fmt.Errorf("CLI blockers %q differ from the in-process check %q", got, want)
	}
	return nil
}

func InitializeScenario_m3_entry_and_evidence_scaffolding_m2_closure_entry_check_for_m3(ctx *godog.ScenarioContext) {
	s := &m2eState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = m2eState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.tree != "" && strings.HasPrefix(filepath.Base(s.tree), "m2e-tree-") {
			_ = os.RemoveAll(s.tree)
		}
		return c, nil
	})
	ctx.Step(`^in-memory M2 entry texts in which every condition holds$`, s.textsAllMet)
	ctx.Step(`^the in-memory M2 record "([^"]*)" reads "([^"]*)"$`, s.m2RecordReads)
	ctx.Step(`^the in-memory text is changed: (.+)$`, s.change)
	ctx.Step(`^the M3 entry predicate runs$`, s.predicateRuns)
	ctx.Step(`^it returns no unmet condition$`, s.none)
	ctx.Step(`^it fails with exactly (\d+) unmet conditions?$`, s.failsWith)
	ctx.Step(`^every unmet condition names "([^"]*)"$`, s.everyNames)
	ctx.Step(`^an unmet condition names "((?:[^"\\]|\\.)*)"$`, func(t string) error { return s.unmetNames(strings.ReplaceAll(t, `\"`, `"`)) })
	ctx.Step(`^the in-process result equals the gate's reading of the committed tree "([^"]*)"$`, s.equalsTreeReading)
	ctx.Step(`^the committed fixture tree "([^"]*)"$`, s.fixtureTree)
	ctx.Step(`^"harness-gate entry --story harness:DSH-M3 --root [^"]*" runs$`, s.runEntry)
	ctx.Step(`^"harness-gate entry --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs$`, s.runStageEntry)
	ctx.Step(`^"harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built --root <tree>" runs$`, s.runReadyS19)
	ctx.Step(`^"harness-gate entry --story harness:DSH-M3" runs against the repository root$`, s.runEntry)
	ctx.Step(`^it exits (\d+)$`, s.exits)
	ctx.Step(`^it exits non-zero$`, s.exitsNonZero)
	ctx.Step(`^its stdout equals the committed "([^"]*)"$`, s.stdoutGolden)
	ctx.Step(`^its blockers are exactly (\d+)$`, s.blockerCount)
	ctx.Step(`^a blocker names "((?:[^"\\]|\\.)*)"$`, func(t string) error { return s.blockerNames(strings.ReplaceAll(t, `\"`, `"`)) })
	ctx.Step(`^no blocker is an M2 status-line condition$`, s.noM2StatusLine)
	ctx.Step(`^its stdout reports "([^"]*)"$`, s.stdoutReports)
	ctx.Step(`^the committed fixture tree is unchanged$`, s.treeUnchanged)
	ctx.Step(`^a copy of the committed fixture tree "([^"]*)" plus the M3 record "([^"]*)"$`, s.copyPlusRecord)
	ctx.Step(`^its stdout equals the "([^"]*)" section of "([^"]*)"$`, s.stdoutSection)
	ctx.Step(`^"harness-gate ready --stage DH-S-16 --built" runs on each M2 closure tree "([^"]*)"$`, s.runM2Ready)
	ctx.Step(`^each run equals its "ready --built" section of "([^"]*)"$`, s.m2ReadyGolden)
	ctx.Step(`^the repository's live M1 and M2 evidence records, closure records and acceptance index$`, s.liveRepo)
	ctx.Step(`^it exits 0 if and only if every entry condition read independently from the (?:live files|tree) holds$`, s.oracleIff)
	ctx.Step(`^its blockers name exactly the unmet (?:live conditions|conditions of the tree)$`, s.oracleExact)
	ctx.Step(`^its blockers equal the in-process Check over the live inputs$`, s.equalsInProcess)
}

func TestE2E_m3_entry_and_evidence_scaffolding_m2_closure_entry_check_for_m3(t *testing.T) {
	t.Cleanup(func() {
		if m2eGateBin != "" {
			_ = os.RemoveAll(filepath.Dir(m2eGateBin))
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_m3_entry_and_evidence_scaffolding_m2_closure_entry_check_for_m3,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"m3_entry_and_evidence_scaffolding_m2_closure_entry_check_for_m3.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
