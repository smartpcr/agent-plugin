//go:build e2e

package e2e

// The lane-record scenarios of Stage 1.3: the stage's gate records on its final
// evidence commit and the P-54 acceptance of its Windows record, read from the
// committed files, the git history and the stage PR's description.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cucumber/godog"
)

// m5arImplSubject is the subject prefix of the stage's squashed impl commit.
const m5arImplSubject = "[impl] M5 Architecture Rules and Default Off Composition (#"

var (
	m5arGateRecord     = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)\.txt$`)
	m5arRehearseRecord = regexp.MustCompile(`^wsl-([0-9a-f]{7})-(\d{8}T\d{4}Z)-rehearse\.txt$`)
)

// m5arLaneRecord is one record's parsed header and trailer.
type m5arLaneRecord struct {
	rel, name string
	data      []byte
	lines     []string
	commit    string
	exit      int
	hasExit   bool
	trailer   string
	sum       string
}

type m5arLaneState struct {
	dir        string
	squash, pr string
	// head is the stage PR's head commit, fetched once the gate records name
	// the final evidence commit, which only that head reaches after the squash.
	head     string
	added    []string
	records  map[string]*m5arLaneRecord
	commit   string
	win, wsl *m5arLaneRecord
	rehearse *m5arLaneRecord
	// The P-54 scenario: the operator's recorded answer, the stage PR's
	// description and each accepted test's package (relative to src/harness).
	answer string
	prBody string
	p54    *m5arLaneRecord
	tests  []string
	pkgs   map[string]string
}

func m5arGit(args ...string) (string, error) {
	root, err := m5arRepoRoot()
	if err != nil {
		return "", err
	}
	stdout, stderr, exit, err := m5arRun(root, "git", append([]string{"--no-pager"}, args...)...)
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), exit, strings.TrimSpace(stderr))
	}
	return stdout, nil
}

// m5arParseRecord reads the first commit line, the last exit line and the
// sha256 trailer, which must hash every byte before it.
func m5arParseRecord(root, rel string) (*m5arLaneRecord, error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	r := &m5arLaneRecord{rel: rel, name: path.Base(rel), data: data}
	body := bytes.TrimSuffix(data, []byte("\n"))
	i := bytes.LastIndexByte(body, '\n')
	last := string(body[i+1:])
	hexsum, ok := strings.CutPrefix(last, "sha256: ")
	if !ok {
		return nil, fmt.Errorf("%s: last line %q is no sha256 trailer", rel, last)
	}
	sum := sha256.Sum256(data[:i+1])
	r.trailer, r.sum = hexsum, hex.EncodeToString(sum[:])
	r.lines = strings.Split(string(body[:i+1]), "\n")
	for _, l := range r.lines {
		if c, ok := strings.CutPrefix(l, "commit: "); ok && r.commit == "" {
			r.commit = strings.Fields(c)[0]
		}
		if e, ok := strings.CutPrefix(l, "exit: "); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(e)); err == nil {
				r.exit, r.hasExit = n, true
			}
		}
	}
	return r, nil
}

func (r *m5arLaneRecord) sealed() error {
	if r.trailer != r.sum {
		return fmt.Errorf("%s: sha256 trailer %s, the preceding bytes hash to %s", r.name, r.trailer, r.sum)
	}
	return nil
}

func (r *m5arLaneRecord) has(line string) bool {
	for _, l := range r.lines {
		if l == line || strings.HasPrefix(l, line+" ") {
			return true
		}
	}
	return false
}

// lastOutput is the last line of the record's gate output.
func (r *m5arLaneRecord) lastOutput() string {
	for i, l := range r.lines {
		if l == "--- end of output ---" && i > 0 {
			return r.lines[i-1]
		}
	}
	return ""
}

// m5arStageSquash is the stage's squashed impl commit on HEAD and its PR number.
func m5arStageSquash() (string, string, error) {
	out, err := m5arGit("log", "--format=%H%x09%s", "HEAD")
	if err != nil {
		return "", "", err
	}
	for _, l := range strings.Split(out, "\n") {
		h, subj, _ := strings.Cut(l, "\t")
		if rest, ok := strings.CutPrefix(subj, m5arImplSubject); ok {
			pr, _, _ := strings.Cut(rest, ")")
			return h, pr, nil
		}
	}
	return "", "", fmt.Errorf("no commit of HEAD's history has the subject %q", m5arImplSubject+"<n>)")
}

func (s *m5arState) committedLaneRecords(dir string) error {
	var err error
	if s.lanes.squash, s.lanes.pr, err = m5arStageSquash(); err != nil {
		return err
	}
	s.lanes.dir = strings.TrimSuffix(dir, "/")
	out, err := m5arGit("show", "--diff-filter=A", "--name-only", "--format=", s.lanes.squash, "--", s.lanes.dir)
	if err != nil {
		return err
	}
	for _, f := range strings.Fields(out) {
		if path.Dir(f) == s.lanes.dir && (m5arGateRecord.MatchString(path.Base(f)) || m5arRehearseRecord.MatchString(path.Base(f))) {
			s.lanes.added = append(s.lanes.added, f)
		}
	}
	if len(s.lanes.added) == 0 {
		return fmt.Errorf("the stage's commit %.8s (#%s) adds no lane record under %s", s.lanes.squash, s.lanes.pr, dir)
	}
	fmt.Printf("    | %.8s (#%s) adds %s\n", s.lanes.squash, s.lanes.pr, strings.Join(s.lanes.added, ", "))
	return nil
}

func (s *m5arState) headersAndTrailersRead() error {
	root, err := m5arRepoRoot()
	if err != nil {
		return err
	}
	s.lanes.records = map[string]*m5arLaneRecord{}
	for _, f := range s.lanes.added {
		r, err := m5arParseRecord(root, f)
		if err != nil {
			return err
		}
		s.lanes.records[r.name] = r
	}
	return nil
}

func (s *m5arState) oneGateRecordEach(_, _ string) error {
	for _, r := range s.lanes.records {
		m := m5arGateRecord.FindStringSubmatch(r.name)
		if m == nil {
			continue
		}
		if r.commit == "" || !strings.HasPrefix(r.commit, m[2]) {
			return fmt.Errorf("%s names commit %q, not one starting %s", r.name, r.commit, m[2])
		}
		if s.lanes.commit != "" && r.commit != s.lanes.commit {
			return fmt.Errorf("the gate records name two commits: %s and %s", s.lanes.commit, r.commit)
		}
		s.lanes.commit = r.commit
		prev := &s.lanes.win
		if m[1] == "wsl" {
			prev = &s.lanes.wsl
		}
		if *prev != nil {
			return fmt.Errorf("two %s gate records: %s and %s", m[1], (*prev).name, r.name)
		}
		*prev = r
	}
	if s.lanes.win == nil || s.lanes.wsl == nil {
		return fmt.Errorf("gate records: win %v, wsl %v; want one each", s.lanes.win != nil, s.lanes.wsl != nil)
	}
	// The final evidence commit is part of the stage's branch. The stage was
	// squash-merged, so only the PR head reaches it; fetch that head first.
	head, err := s.m5arPRHead()
	if err != nil {
		return err
	}
	s.lanes.head = head
	if _, err := m5arGit("cat-file", "-e", s.lanes.commit+"^{commit}"); err != nil {
		return fmt.Errorf("the final evidence commit %s is not in this clone after fetching the PR head %s: %w", s.lanes.commit, head, err)
	}
	if _, err := m5arGit("merge-base", "--is-ancestor", s.lanes.commit, head); err != nil {
		return fmt.Errorf("the final evidence commit %s is not on the PR head %s: %w", s.lanes.commit, head, err)
	}
	fmt.Printf("    | final evidence commit %s: %s, %s\n", s.lanes.commit, s.lanes.win.name, s.lanes.wsl.name)
	return nil
}

func (s *m5arState) gateRecordsCleanAndSealed(_, _ string) error {
	for _, r := range []*m5arLaneRecord{s.lanes.win, s.lanes.wsl} {
		if !r.has("tree: clean") {
			return fmt.Errorf("%s has no tree: clean line", r.name)
		}
		if err := r.sealed(); err != nil {
			return err
		}
	}
	return nil
}

func (s *m5arState) wslRecordPassed(_, last string) error {
	r := s.lanes.wsl
	if !r.hasExit || r.exit != 0 {
		return fmt.Errorf("%s: exit %d (found %v), want exit: 0", r.name, r.exit, r.hasExit)
	}
	if got := r.lastOutput(); got != last {
		return fmt.Errorf("%s ends %q, want %q", r.name, got, last)
	}
	return nil
}

// m5arP55Windows is the one Windows gate record P-55 (1) admits as the latest
// complete Windows run with a non-zero exit, and the gates it failed; the
// scenario "The 4fc1a226 Windows record is settled as P-54 records" checks
// its P-54 (A) acceptance.
const (
	m5arP55Windows      = "win-4fc1a22-20261213T1418Z.txt"
	m5arP55WindowsGates = "test coverage budget"
)

// m5arP55WSL maps the one WSL gate record whose lanerun logs P-55 (2) admits
// under another stamp to that stamp; every other run's logs carry their gate
// record's stamp (P-44 (10)).
var m5arP55WSL = map[string]string{"wsl-4fc1a22-20261213T1558Z.txt": "20261213T1418Z"}

// m5arFailedGates are the gates a record's "harness-gate: FAIL <gate>" lines name.
func m5arFailedGates(r *m5arLaneRecord) []string {
	var gates []string
	for _, l := range r.lines {
		if rest, ok := strings.CutPrefix(l, "harness-gate: FAIL "); ok {
			gates = append(gates, strings.Fields(rest)[0])
		}
	}
	return gates
}

// windowsRecordAccepted: exit 0, or exactly the record P-55 (1) admits, with
// exit 1 and the failed gates test, coverage and budget only.
func (s *m5arState) windowsRecordAccepted(_, name, exit, gates string) error {
	r := s.lanes.win
	if !r.hasExit {
		return fmt.Errorf("%s has no exit line", r.name)
	}
	if r.exit == 0 {
		return nil
	}
	if name != m5arP55Windows || gates != m5arP55WindowsGates {
		return fmt.Errorf("the feature names %s (%s), P-55 (1) admits only %s (%s)", name, gates, m5arP55Windows, m5arP55WindowsGates)
	}
	if r.name != name || "exit: "+strconv.Itoa(r.exit) != exit {
		return fmt.Errorf("%s ends exit: %d; only %s with %q is admitted (P-55 (1))", r.name, r.exit, name, exit)
	}
	got := m5arFailedGates(r)
	if strings.Join(got, " ") != gates {
		return fmt.Errorf("%s fails gates %q, P-55 (1) admits it failing only %q", r.name, got, gates)
	}
	want := "harness-gate: --keep-going: ran 14 of 14 gates, failed 3: " + gates
	if !r.has(want) {
		return fmt.Errorf("%s holds no line %q", r.name, want)
	}
	fmt.Printf("    | %s: exit %d, failed %s only; admitted by P-55 (1)\n", r.name, r.exit, gates)
	return nil
}

func (s *m5arState) rehearseRecord(_ string) error {
	var found []*m5arLaneRecord
	stamp := m5arGateRecord.FindStringSubmatch(s.lanes.wsl.name)[3]
	for _, r := range s.lanes.records {
		if m := m5arRehearseRecord.FindStringSubmatch(r.name); m != nil && m[2] == stamp {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		return fmt.Errorf("%d rehearse records of the wsl.sh run %s, want 1", len(found), stamp)
	}
	r := found[0]
	if r.commit != s.lanes.commit || !r.hasExit || r.exit != 0 {
		return fmt.Errorf("%s: commit %q exit %d (found %v), want %s and exit: 0", r.name, r.commit, r.exit, r.hasExit, s.lanes.commit)
	}
	if err := r.sealed(); err != nil {
		return err
	}
	s.lanes.rehearse = r
	return nil
}

// m5arPRHead is the stage PR's head commit, fetched when the clone lacks it.
func (s *m5arState) m5arPRHead() (string, error) {
	ref := "refs/pull/" + s.lanes.pr + "/head"
	out, err := m5arGit("ls-remote", "origin", ref)
	if err != nil {
		return "", fmt.Errorf("the stage's PR head %s: %w", ref, err)
	}
	f := strings.Fields(out)
	if len(f) < 1 {
		return "", fmt.Errorf("origin has no %s", ref)
	}
	if _, err := m5arGit("cat-file", "-e", f[0]+"^{commit}"); err != nil {
		if _, err := m5arGit("fetch", "--no-tags", "origin", ref); err != nil {
			return "", err
		}
	}
	return f[0], nil
}

func (s *m5arState) addingCommitChangesOnlyRunRecords() error {
	head := s.lanes.head
	if head == "" {
		return errors.New("the stage's PR head was not fetched")
	}
	paths := []string{s.lanes.win.rel, s.lanes.wsl.rel, s.lanes.rehearse.rel}
	adders := map[string]bool{}
	for _, p := range paths {
		out, err := m5arGit("log", "--diff-filter=A", "--format=%H", head, "--", p)
		if err != nil {
			return err
		}
		c := strings.Fields(out)
		if len(c) != 1 {
			return fmt.Errorf("%d commits of the PR add %s, want 1", len(c), p)
		}
		adders[c[0]] = true
	}
	if len(adders) != 1 {
		return fmt.Errorf("the three records are added by %d commits, want one", len(adders))
	}
	var adder string
	for c := range adders {
		adder = c
	}
	out, err := m5arGit("show", "--name-status", "--format=", adder)
	if err != nil {
		return err
	}
	var files []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 || f[0] != "A" || path.Dir(f[1]) != s.lanes.dir {
			return fmt.Errorf("%.8s changes %q, not only an added file under %s", adder, l, s.lanes.dir)
		}
		files = append(files, f[1])
	}
	want, err := s.m5arLaneRunFiles(head, files)
	if err != nil {
		return fmt.Errorf("%.8s: %w", adder, err)
	}
	slices.Sort(files)
	slices.Sort(want)
	if !slices.Equal(files, want) {
		return fmt.Errorf("%.8s adds %q, want exactly %q (the three records and their lane runs' lanerun logs)", adder, files, want)
	}
	fmt.Printf("    | %.8s adds exactly these %d files: %s\n", adder, len(files), strings.Join(files, ", "))
	return nil
}

// m5arLaneRunFiles is the exact file set the records commit may add: the
// three records plus, because the plan counts `lanerun` files as lane records
// for every rule that commits a run's files (P-44 (10)), the Windows lane's
// `lanerun-win-<sha7>-<stamp>.txt` and the WSL lane's
// `lanerun-wsl-<sha7>-<stamp>.txt` with its supervisor's `-inner.txt`. Each
// lanerun log must be present exactly once in added, read from head, sealed,
// and end with the exit of the lane's gate record; the Windows one runs win.ps1
// in the worktree that wrote the Windows record. Each carries its gate
// record's stamp, except the WSL pair P-55 (2) admits under its committed one.
func (s *m5arState) m5arLaneRunFiles(head string, added []string) ([]string, error) {
	sha7 := s.lanes.commit[:7]
	winStamp := m5arGateRecord.FindStringSubmatch(s.lanes.win.name)[3]
	wslStamp := m5arGateRecord.FindStringSubmatch(s.lanes.wsl.name)[3]
	one := func(re *regexp.Regexp) (string, string, error) {
		var hit []string
		var stamp string
		for _, f := range added {
			if m := re.FindStringSubmatch(path.Base(f)); m != nil {
				hit, stamp = append(hit, f), m[1]
			}
		}
		if len(hit) != 1 {
			return "", "", fmt.Errorf("%d files match %s, want 1: %q", len(hit), re, hit)
		}
		return hit[0], stamp, nil
	}
	q := regexp.QuoteMeta
	win, ws, err := one(regexp.MustCompile(`^lanerun-win-` + q(sha7) + `-(\d{8}T\d{4}Z)\.txt$`))
	if err != nil {
		return nil, err
	}
	wsl, os1, err := one(regexp.MustCompile(`^lanerun-wsl-` + q(sha7) + `-(\d{8}T\d{4}Z)\.txt$`))
	if err != nil {
		return nil, err
	}
	inner, os2, err := one(regexp.MustCompile(`^lanerun-wsl-` + q(sha7) + `-(\d{8}T\d{4}Z)-inner\.txt$`))
	if err != nil {
		return nil, err
	}
	if ws != winStamp {
		return nil, fmt.Errorf("%s has stamp %s, the Windows record %s", path.Base(win), ws, winStamp)
	}
	if os1 != os2 {
		return nil, fmt.Errorf("WSL lanerun stamps %s and %s, want one stamp", os1, os2)
	}
	if admitted, ok := m5arP55WSL[s.lanes.wsl.name]; os1 != wslStamp && !(ok && os1 == admitted && admitted <= wslStamp) {
		return nil, fmt.Errorf("WSL lanerun stamp %s: P-44 (10) names them with the WSL record's stamp %s, and P-55 (2) admits no other stamp for %s", os1, wslStamp, s.lanes.wsl.name)
	}
	winDir, _, ok := strings.Cut(m5arCommandEvidence(s.lanes.win), `\docs\`)
	if !ok {
		return nil, fmt.Errorf("%s names no --evidence path under a worktree", s.lanes.win.name)
	}
	for _, c := range []struct {
		file, command string
		exit          int
	}{
		{win, q(winDir + `\tools\harness-gate\lanes\win.ps1`), s.lanes.win.exit},
		{wsl, `^wsl\.exe .*` + q(sha7), s.lanes.wsl.exit},
		{inner, `^bash tools/harness-gate/lanes/wsl\.sh$`, s.lanes.wsl.exit},
	} {
		blob, err := m5arGit("show", head+":"+c.file)
		if err != nil {
			return nil, err
		}
		if err := m5arCheckLanerun(path.Base(c.file), blob, regexp.MustCompile(c.command), c.exit); err != nil {
			return nil, err
		}
	}
	return []string{s.lanes.win.rel, s.lanes.wsl.rel, s.lanes.rehearse.rel, win, wsl, inner}, nil
}

func m5arCommandEvidence(r *m5arLaneRecord) string {
	for _, l := range r.lines {
		if c, ok := strings.CutPrefix(l, "command: "); ok {
			if _, ev, ok := strings.Cut(c, "--evidence "); ok {
				return strings.Fields(ev)[0]
			}
		}
	}
	return ""
}

// m5arCheckLanerun verifies a lanerun log's sha256 trailer over the preceding
// bytes, its single "lanerun: command" line against command and its last
// "lanerun: exit N" line against exit.
func m5arCheckLanerun(name, blob string, command *regexp.Regexp, exit int) error {
	body := strings.TrimSuffix(blob, "\n")
	i := strings.LastIndexByte(body, '\n')
	if i < 0 {
		return fmt.Errorf("%s: no content before the sha256 trailer", name)
	}
	hexsum, ok := strings.CutPrefix(body[i+1:], "sha256: ")
	if !ok {
		return fmt.Errorf("%s: last line %q is no sha256 trailer", name, body[i+1:])
	}
	if sum := sha256.Sum256([]byte(blob[:i+1])); hex.EncodeToString(sum[:]) != hexsum {
		return fmt.Errorf("%s: sha256 trailer %s, the preceding bytes hash to %x", name, hexsum, sum)
	}
	var cmds []string
	got := -1
	for _, l := range strings.Split(body[:i], "\n") {
		if c, ok := strings.CutPrefix(l, "lanerun: command "); ok {
			cmds = append(cmds, c)
		}
		if e, ok := strings.CutPrefix(l, "lanerun: exit "); ok {
			n, err := strconv.Atoi(e)
			if err != nil {
				return fmt.Errorf("%s: unreadable %q", name, l)
			}
			got = n
		}
	}
	if len(cmds) != 1 || !command.MatchString(cmds[0]) {
		return fmt.Errorf("%s: commands %q, want one matching %s", name, cmds, command)
	}
	if got != exit {
		return fmt.Errorf("%s: lanerun exit %d, want the gate record's exit %d", name, got, exit)
	}
	return nil
}

// ---- Scenario: The 4fc1a226 Windows record is settled as P-54 records ----

const (
	m5arRunsDir  = "docs/stories/harness-DSH-M1/evidence/runs"
	m5arPlanFile = "docs/stories/harness-DSH-M5/implementation-plan.md"
)

// m5arFailedPackages are the harness packages a gate record's output fails:
// its "FAIL <path> <duration>" package results and the coverage gate's
// "<dir>: ... exit status 1; failing tests:" lines.
func m5arFailedPackages(r *m5arLaneRecord) map[string]bool {
	failed := map[string]bool{}
	for _, l := range r.lines {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "FAIL" && strings.Contains(f[1], "/src/harness/") {
			failed[f[1]] = true
		}
		if _, rest, ok := strings.Cut(l, "src/harness/"); ok && strings.Contains(l, "exit status 1; failing tests:") {
			failed[m5arPkg(strings.TrimSuffix(strings.Fields(rest)[0], ":"))] = true
		}
	}
	return failed
}

func m5arNextLine(lines []string, i int) string {
	for j := i + 1; j < len(lines); j++ {
		if t := strings.TrimSpace(lines[j]); t != "" && t != "```" {
			return t
		}
	}
	return ""
}

// m5arCheckP54Block finds, for each test, a "-count=3" command running only
// that test in "./<package>" whose next line is "ok <package>", and a git diff
// check of "src/harness/<package>" whose next line is "(empty". It returns
// each test's package relative to src/harness.
func m5arCheckP54Block(where string, block, tests []string) (map[string]string, error) {
	pkgs := map[string]string{}
	var errs []error
	for _, test := range tests {
		var pkg string
		for i, l := range block {
			if !strings.Contains(l, "-count=3") || !strings.Contains(l, "^"+test+"$") {
				continue
			}
			f := strings.Fields(l)
			p, ok := strings.CutPrefix(strings.Trim(f[len(f)-1], "`"), "./")
			next := strings.Fields(m5arNextLine(block, i))
			if ok && len(next) >= 2 && next[0] == "ok" && next[1] == m5arPkg(p) {
				pkg = p
				break
			}
		}
		if pkg == "" {
			errs = append(errs, fmt.Errorf("%s: no \"-count=3 -run ^%s$ ./<package>\" command whose output ends \"ok <package>\"", where, test))
			continue
		}
		diff := false
		for i, l := range block {
			if strings.Contains(l, "git diff") && slices.Contains(strings.Fields(l), "src/harness/"+pkg) && strings.HasPrefix(m5arNextLine(block, i), "(empty") {
				diff = true
			}
		}
		if !diff {
			errs = append(errs, fmt.Errorf("%s: %s has no git diff check of src/harness/%s with empty output", where, test, pkg))
		}
		pkgs[test] = pkg
	}
	return pkgs, errors.Join(errs...)
}

func (s *m5arState) p54RecordsAndPR(win, wsl string) error {
	squash, pr, err := m5arStageSquash()
	if err != nil {
		return err
	}
	s.lanes.squash, s.lanes.pr, s.lanes.dir = squash, pr, m5arRunsDir
	root, err := m5arRepoRoot()
	if err != nil {
		return err
	}
	for name, dst := range map[string]**m5arLaneRecord{win: &s.lanes.win, wsl: &s.lanes.wsl} {
		rel := m5arRunsDir + "/" + name
		out, err := m5arGit("log", "--diff-filter=A", "--format=%H", "HEAD", "--", rel)
		if err != nil {
			return err
		}
		if !slices.Contains(strings.Fields(out), squash) {
			return fmt.Errorf("%s is not added by the stage's commit %.8s (#%s)", rel, squash, pr)
		}
		if *dst, err = m5arParseRecord(root, rel); err != nil {
			return err
		}
		if err := (*dst).sealed(); err != nil {
			return err
		}
	}
	if s.lanes.win.commit == "" || s.lanes.win.commit != s.lanes.wsl.commit {
		return fmt.Errorf("%s names commit %q and %s %q, want one commit", win, s.lanes.win.commit, wsl, s.lanes.wsl.commit)
	}
	s.lanes.commit = s.lanes.win.commit
	stdout, stderr, exit, err := m5arRun(root, "gh", "pr", "view", pr, "--json", "body", "-q", ".body")
	if err != nil {
		return fmt.Errorf("gh pr view %s: %w", pr, err)
	}
	if exit != 0 {
		return fmt.Errorf("gh pr view %s: exit %d: %s", pr, exit, strings.TrimSpace(stderr))
	}
	s.lanes.prBody = strings.ReplaceAll(stdout, "\r\n", "\n")
	fmt.Printf("    | commit %s; PR #%s description: %d bytes\n", s.lanes.commit, pr, len(s.lanes.prBody))
	return nil
}

// recordedAnswer reads the operator's answer P-54's decision records.
func (s *m5arState) recordedAnswer(question string) error {
	root, err := m5arRepoRoot()
	if err != nil {
		return err
	}
	plan, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(m5arPlanFile)))
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`\*Decision:\* \*\*\(([A-D])\), by the operator's answer to Open Question ` + "`" + regexp.QuoteMeta(question) + "`")
	m := re.FindAllStringSubmatch(string(plan), -1)
	if len(m) != 1 {
		return fmt.Errorf("%s records %d decisions by the answer to %s, want 1", m5arPlanFile, len(m), question)
	}
	s.lanes.answer = m[0][1]
	fmt.Printf("    | %s: answer (%s)\n", question, s.lanes.answer)
	return nil
}

func (s *m5arState) p54WSLEnds(last string) error {
	if got := s.lanes.wsl.lastOutput(); got != last || !s.lanes.wsl.hasExit || s.lanes.wsl.exit != 0 {
		return fmt.Errorf("%s ends %q with exit %d, want %q and exit: 0", s.lanes.wsl.name, got, s.lanes.wsl.exit, last)
	}
	return nil
}

func (s *m5arState) answerIsA() error {
	if s.lanes.answer != "A" {
		return fmt.Errorf("the recorded answer is (%s); this scenario checks answer (A)'s evidence", s.lanes.answer)
	}
	return nil
}

// p54RecordSealed checks the committed record of (A) (iv)'s run: its trailer,
// its commit, an ok line per test in its log section, and that the tests'
// packages are exactly those the Windows record failed. Its own summary must
// pass the block check the PR's block is held to.
func (s *m5arState) p54RecordSealed(name, tests string) error {
	if err := s.answerIsA(); err != nil {
		return err
	}
	root, err := m5arRepoRoot()
	if err != nil {
		return err
	}
	rel := m5arRunsDir + "/" + name
	if _, err := m5arGit("cat-file", "-e", "HEAD:"+rel); err != nil {
		return fmt.Errorf("%s is not committed: %w", rel, err)
	}
	r, err := m5arParseRecord(root, rel)
	if err != nil {
		return err
	}
	if err := r.sealed(); err != nil {
		return err
	}
	if r.commit != s.lanes.commit {
		return fmt.Errorf("%s names commit %q, want %s", name, r.commit, s.lanes.commit)
	}
	start, end := slices.Index(r.lines, "--- log ---"), slices.Index(r.lines, "--- end of log ---")
	if start < 0 || end < start {
		return fmt.Errorf("%s has no \"--- log ---\" ... \"--- end of log ---\" section", name)
	}
	s.lanes.tests = m5arList(tests)
	pkgs, err := m5arCheckP54Block(name+" summary", r.lines[:start], s.lanes.tests)
	if err != nil {
		return err
	}
	logLines := r.lines[start+1 : end]
	got := map[string]bool{}
	for _, test := range s.lanes.tests {
		pkg := m5arPkg(pkgs[test])
		got[pkg] = true
		if !slices.ContainsFunc(logLines, func(l string) bool { f := strings.Fields(l); return len(f) >= 2 && f[0] == "ok" && f[1] == pkg }) {
			return fmt.Errorf("%s's log section holds no \"ok %s\" line (%s)", name, pkg, test)
		}
	}
	failed := m5arFailedPackages(s.lanes.win)
	if !maps.Equal(got, failed) {
		return fmt.Errorf("%s re-runs packages %v, %s failed %v", name, slices.Sorted(maps.Keys(got)), s.lanes.win.name, slices.Sorted(maps.Keys(failed)))
	}
	s.lanes.p54, s.lanes.pkgs = r, pkgs
	fmt.Printf("    | %s: sealed, commit %.12s, ok lines for %d packages, the ones %s failed\n", name, r.commit, len(got), s.lanes.win.name)
	return nil
}

// prBlockNamesTests reads the *Accepted failures (P-54)* block of the PR
// description (from its line to the next heading outside a code fence).
func (s *m5arState) prBlockNamesTests() error {
	if err := s.answerIsA(); err != nil {
		return err
	}
	if s.lanes.p54 == nil {
		return errors.New("the P-54 record was not read")
	}
	lines := strings.Split(s.lanes.prBody, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "Accepted failures (P-54)") })
	if start < 0 {
		return fmt.Errorf("PR #%s's description holds no \"Accepted failures (P-54)\" block; P-54 (A) closes the lane step only when it names %s there", s.lanes.pr, s.lanes.p54.name)
	}
	end, fence := len(lines), false
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
			fence = !fence
		}
		if !fence && strings.HasPrefix(lines[i], "#") {
			end = i
			break
		}
	}
	block := lines[start:end]
	pkgs, err := m5arCheckP54Block(fmt.Sprintf("PR #%s's Accepted failures (P-54) block", s.lanes.pr), block, s.lanes.tests)
	if err != nil {
		return err
	}
	if !maps.Equal(pkgs, s.lanes.pkgs) {
		return fmt.Errorf("PR #%s's block runs %v, %s %v", s.lanes.pr, pkgs, s.lanes.p54.name, s.lanes.pkgs)
	}
	text := strings.Join(block, "\n")
	for _, want := range []string{s.lanes.p54.name, s.lanes.p54.trailer} {
		if !strings.Contains(text, want) {
			return fmt.Errorf("PR #%s's Accepted failures (P-54) block does not name %q", s.lanes.pr, want)
		}
	}
	fmt.Printf("    | PR #%s's block names %s and %s\n", s.lanes.pr, strings.Join(s.lanes.tests, ", "), s.lanes.p54.name)
	return nil
}

func m5arLaneSteps(ctx *godog.ScenarioContext, s *m5arState) {
	ctx.Step(`^the stage's committed lane records under "([^"]*)"$`, s.committedLaneRecords)
	ctx.Step(`^their headers and trailers are read$`, s.headersAndTrailersRead)
	ctx.Step(`^exactly one "([^"]*)" and one "([^"]*)" gate record name the stage's final evidence commit$`, s.oneGateRecordEach)
	ctx.Step(`^each gate record has "([^"]*)" and a "([^"]*)" line equal to the SHA-256 of the file's preceding bytes$`, s.gateRecordsCleanAndSealed)
	ctx.Step(`^the WSL gate record has "([^"]*)" and ends "([^"]*)"$`, s.wslRecordPassed)
	ctx.Step(`^the Windows gate record has "([^"]*)" or is the one record "([^"]*)" P-55 \(1\) admits, with "([^"]*)" and failed gates "([^"]*)" only$`, s.windowsRecordAccepted)
	ctx.Step(`^exactly one "([^"]*)" from the same wsl\.sh run carries that commit, "exit: 0" and a matching "sha256" line$`, s.rehearseRecord)
	ctx.Step(`^the commit adding these three records adds exactly them and their lane runs' three sealed lanerun logs, named with their gate records' stamps or as P-55 \(2\) admits, whose exits match the gate records'$`, s.addingCommitChangesOnlyRunRecords)
	ctx.Step(`^the committed records "([^"]*)" and "([^"]*)" and Stage 1\.3's PR description$`, s.p54RecordsAndPR)
	ctx.Step(`^they are read against the recorded answer to "([^"]*)"$`, s.recordedAnswer)
	ctx.Step(`^the WSL record ends "([^"]*)"$`, s.p54WSLEnds)
	ctx.Step(`^under answer \(A\) the committed record "([^"]*)" of the 3-of-3 run has a "sha256:" trailer equal to the SHA-256 of every byte before it, and its log section holds an "ok" line for the package of each of "([^"]*)", the packages the Windows record failed$`, s.p54RecordSealed)
	ctx.Step(`^the PR's "Accepted failures \(P-54\)" block names each of those tests with an empty diff check and a "-count=3" command whose output ends "ok", and names that record with its sha256 trailer$`, s.prBlockNamesTests)
}
