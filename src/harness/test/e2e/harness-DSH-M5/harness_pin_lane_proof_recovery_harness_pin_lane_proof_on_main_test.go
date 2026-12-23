//go:build e2e

// Stage 14.1 of harness:DSH-M5 (Harness Pin Lane Proof on Main): the e2e
// reading of its merged PR. Every check reads this clone's git history and the
// PR description (gh pr view), read-only; harness-gate is built from the PR
// head in a temporary worktree for lanediag --check. The PR description holds
// the "Lanes end (P-174)" block, so each scenario is read as P-174 (6) says;
// the clauses P-174 (6) keeps are checked generically and print their counts.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

const (
	plpFeature = "harness_pin_lane_proof_recovery_harness_pin_lane_proof_on_main.feature"
	plpDSH     = "docs/stories/harness-DSH-M5/evidence/DH-S-49.md"
	plpRuns    = "docs/stories/harness-DSH-M1/evidence/runs/"
	plpIntr    = plpRuns + "interrupted/"
	plpLock    = `C:\ProgramData\dsh-lanes\lanes.lock`
)

// plpSuite holds what every scenario reads once: the fetched PR, its history
// and the lanediag result.
var plpSuite struct {
	t        *testing.T
	repo     string
	fetched  bool
	pr       *plpPR
	hist     *plpHist
	lanediag *plpLanediag
}

type plpPR struct {
	number          int
	squash, h, b    string
	md              *plpMD
	headRefOid, sha string
}

type plpNS struct {
	status string
	paths  []string
}

type plpCommit struct {
	sha, author, subject string
	parents              []string
	ns                   []plpNS
	removed, added       map[string][]string
}

type plpHist struct {
	commits []*plpCommit // first-parent non-merge commits of b..h, oldest first
	merges  [][]string   // first-parent merges of b..h: hash, parents
	ns      []plpNS      // git diff --name-status b h
	dsh     []*plpCommit // the commits that change DH-S-49.md
	es      []*plpCommit // E 1 .. E n
	k       *plpCommit   // K (P-174 (2))
}

func (h *plpHist) finalE() *plpCommit {
	if len(h.es) == 0 {
		return nil
	}
	return h.es[len(h.es)-1]
}

func (h *plpHist) eSha7s() map[string]int {
	m := map[string]int{}
	for i, e := range h.es {
		m[e.sha[:7]] = i + 1
	}
	return m
}

type plpLanediag struct {
	exit int
	out  string
}

// git and gh helpers.

func plpGitExit(args ...string) (string, int, error) {
	c := exec.Command("git", append([]string{"-C", plpSuite.repo}, args...)...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return stdout.String() + stderr.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return "", -1, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), 0, nil
}

func plpGit(args ...string) (string, error) {
	out, code, err := plpGitExit(args...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), code, plpCut(strings.TrimSpace(out), 400))
	}
	return out, nil
}

func plpGh(args ...string) (string, int, error) {
	c := exec.Command("gh", args...)
	c.Dir = plpSuite.repo
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return stdout.String() + stderr.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return "", -1, fmt.Errorf("gh %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), 0, nil
}

func plpAncestor(a, b string) (int, error) {
	_, code, err := plpGitExit("merge-base", "--is-ancestor", a, b)
	return code, err
}

func plpLines(s string) []string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// plpRawLines splits git output on "\n" only, so a "\r" stays and byte
// comparisons stay exact.
func plpRawLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func plpCut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func plpNameStatus(out string) []plpNS {
	var ns []plpNS
	for _, l := range plpLines(out) {
		f := strings.Split(l, "\t")
		if len(f) < 2 {
			continue
		}
		ns = append(ns, plpNS{status: f[0], paths: f[1:]})
	}
	return ns
}

// plpU0 reads a "git diff -U0" listing into each file's removed and added
// lines (the header lines before a file's first "@@" are skipped).
func plpU0(out string) (removed, added map[string][]string) {
	removed, added = map[string][]string{}, map[string][]string{}
	cur, hunk := "", false
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			cur, hunk = "", false
			if i := strings.LastIndex(l, " b/"); i >= 0 {
				cur = l[i+3:]
			}
		case strings.HasPrefix(l, "@@"):
			hunk = true
		case !hunk:
		case strings.HasPrefix(l, "-"):
			removed[cur] = append(removed[cur], l[1:])
		case strings.HasPrefix(l, "+"):
			added[cur] = append(added[cur], l[1:])
		}
	}
	return removed, added
}

// plpSealed reports whether b ends with a "sha256: <hex>" line that is the
// SHA-256 of every byte before it.
func plpSealed(b []byte) bool {
	if !bytes.HasSuffix(b, []byte("\n")) {
		return false
	}
	body := b[:len(b)-1]
	i := bytes.LastIndexByte(body, '\n') + 1
	last := string(body[i:])
	want, ok := strings.CutPrefix(last, "sha256: ")
	if !ok {
		return false
	}
	sum := sha256.Sum256(b[:i])
	return hex.EncodeToString(sum[:]) == want
}

func plpSealedLines(ls []string) bool {
	if len(ls) == 0 {
		return false
	}
	return plpSealed([]byte(strings.Join(ls, "\n") + "\n"))
}

func plpStamp(s string) (time.Time, error) { return time.Parse("20060102T1504Z", s) }

// The PR description as markdown: lines, fence membership and headings.

type plpFence struct {
	open, close int // line indexes of the opening and closing fence lines
	body        []string
}

type plpMD struct {
	lines   []string
	inFence []bool
	fences  []plpFence
	h3, h4  []string // the level-3 and level-4 heading each line is under
}

func plpParseMD(text string) *plpMD {
	m := &plpMD{lines: plpLines(text)}
	m.inFence = make([]bool, len(m.lines))
	m.h3, m.h4 = make([]string, len(m.lines)), make([]string, len(m.lines))
	ticks := func(s string) int { return len(s) - len(strings.TrimLeft(s, "`")) }
	open, n := -1, 0
	cur3, cur4 := "", ""
	for i, l := range m.lines {
		t := strings.TrimLeft(l, " ")
		switch {
		case open < 0 && ticks(t) >= 3:
			open, n = i, ticks(t)
			m.inFence[i] = true
		case open >= 0:
			m.inFence[i] = true
			if tt := strings.TrimSpace(l); ticks(tt) >= n && len(tt) == ticks(tt) {
				m.fences = append(m.fences, plpFence{open: open, close: i, body: m.lines[open+1 : i]})
				open = -1
			}
		case strings.HasPrefix(l, "### "):
			cur3, cur4 = strings.TrimSpace(l[4:]), ""
		case strings.HasPrefix(l, "#### "):
			cur4 = strings.TrimSpace(l[5:])
		case strings.HasPrefix(l, "## ") || strings.HasPrefix(l, "# "):
			cur3, cur4 = "", ""
		}
		m.h3[i], m.h4[i] = cur3, cur4
	}
	return m
}

// block is the line range of the "### <name>" section, up to the next
// heading of level 3 or higher.
func (m *plpMD) block(name string) (int, int, error) {
	from := -1
	for i, l := range m.lines {
		if !m.inFence[i] && strings.TrimSpace(l) == "### "+name {
			if from >= 0 {
				return 0, 0, fmt.Errorf("the PR description holds two %q blocks (lines %d and %d)", name, from+1, i+1)
			}
			from = i
		}
	}
	if from < 0 {
		return 0, 0, fmt.Errorf("the PR description holds no %q block (no line \"### %s\")", name, name)
	}
	to := len(m.lines)
	for i := from + 1; i < len(m.lines); i++ {
		if !m.inFence[i] && (strings.HasPrefix(m.lines[i], "### ") || strings.HasPrefix(m.lines[i], "## ") || strings.HasPrefix(m.lines[i], "# ")) {
			to = i
			break
		}
	}
	return from, to, nil
}

// sub is the line range of the "#### <name>" sub-heading inside [from,to).
func (m *plpMD) sub(from, to int, name string) (int, int, bool) {
	for i := from; i < to; i++ {
		if !m.inFence[i] && strings.TrimSpace(m.lines[i]) == "#### "+name {
			end := to
			for j := i + 1; j < to; j++ {
				if !m.inFence[j] && strings.HasPrefix(m.lines[j], "#### ") {
					end = j
					break
				}
			}
			return i, end, true
		}
	}
	return 0, 0, false
}

func (m *plpMD) fencesIn(from, to int) []plpFence {
	var fs []plpFence
	for _, f := range m.fences {
		if f.open >= from && f.close < to {
			fs = append(fs, f)
		}
	}
	return fs
}

// text is the non-fence lines of [from,to), trimmed.
func (m *plpMD) text(from, to int) []string {
	var ls []string
	for i := from; i < to; i++ {
		if !m.inFence[i] {
			ls = append(ls, strings.TrimSpace(m.lines[i]))
		}
	}
	return ls
}

// Lane launches, sessions, lane logs and records.

var (
	plpTicketRE  = regexp.MustCompile(`^([0-9a-f]{7})-(win|wsl)$`)
	plpLaneLogRE = regexp.MustCompile(`^(lanerun|lockbusy|lockturn)-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(.*)\.txt$`)
	plpRecordRE  = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(.*)\.txt$`)
	plpMarkRE    = regexp.MustCompile("`([^`]+)`")
	plpMarks     = []string{
		"session", "session refused", "session failed (P-149)",
		"session interrupted (exit 122), no result", "session setup stop, no test ran",
		"session setup stop, not launched", "session plan gap",
	}
)

type plpInv struct {
	raw, ticket, sha7, lane, wait, hold, lock, log, logName string
}

var (
	plpEHeadRE  = regexp.MustCompile(`^E (\d+)\b`)
	plpSessLogR = regexp.MustCompile(`^lanerun-(win|wsl)-([0-9a-f]{7})-(Test\w+)-(\d{8}T\d{4}Z)(-r1)?-session\.txt$`)
	plpStep5RE  = regexp.MustCompile(`^step 5: .* -run '\^(Test\w+)\$'`)
)

// plpEOf is the E whose "#### E <k>" sub-heading a quoted launch or session
// is under, or nil.
func plpEOf(h *plpHist, h4 string) *plpCommit {
	m := plpEHeadRE.FindStringSubmatch(h4)
	if m == nil {
		return nil
	}
	k, _ := strconv.Atoi(m[1])
	if k < 1 || k > len(h.es) {
		return nil
	}
	return h.es[k-1]
}

func plpParseInv(line string) plpInv {
	v := plpInv{raw: line}
	flag := func(name string) string {
		m := regexp.MustCompile(`(?:^|\s)` + regexp.QuoteMeta(name) + `\s+(\S+)`).FindStringSubmatch(line)
		if m == nil {
			return ""
		}
		return m[1]
	}
	v.ticket, v.wait, v.hold, v.lock = flag("--ticket"), flag("--wait"), flag("--hold"), flag("--lock")
	if l := flag("--log"); l != "" {
		v.log, v.logName = l, l[strings.LastIndexAny(l, `\/`)+1:]
	}
	if m := plpTicketRE.FindStringSubmatch(v.ticket); m != nil {
		v.sha7, v.lane = m[1], m[2]
	}
	return v
}

type plpLaunch struct {
	at       int
	h3, h4   string
	started  time.Time
	inv      plpInv
	endedBy  time.Time
	hasEnded bool
	log      *plpLaneLog
}

type plpSession struct {
	at, close          int
	h3, h4             string
	mark               string
	console            []string
	started            time.Time
	inv                plpInv
	launcherExit       int
	returned, cleanup  time.Time
	hasRet, hasCleanup bool
	log                []string
	root, head         string
	step3              []string
	test               string     // the top-level test its --log names
	retry              bool       // a P-64 (3) retry (<stamp>-r1)
	record             *plpRecord // the record of E it is a session of
}

// budget tells a BudgetEnv session (30m, a TestBudget* test of the budget
// gate) from a coverage session (45m).
func (s *plpSession) budget() bool { return strings.HasPrefix(s.test, "TestBudget") }

// key is the session's test and record (P-121 (2)'s one allowance each).
func (s *plpSession) key() string {
	r := "<no record>"
	if s.record != nil {
		r = s.record.name
	}
	return r + " " + s.test
}

func (s *plpSession) acquired() bool { return plpHas(s.log, "lanerun: acquired after") }

func (s *plpSession) end() (time.Time, bool) {
	if s.inv.lane == "wsl" {
		return s.cleanup, s.hasCleanup
	}
	return s.returned, s.hasRet
}

func plpHas(ls []string, prefix string) bool {
	for _, l := range ls {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

func plpValue(ls []string, prefix string) (string, bool) {
	for _, l := range ls {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

func plpTime(ls []string, prefix string) (time.Time, bool) {
	v, ok := plpValue(ls, prefix)
	if !ok {
		return time.Time{}, false
	}
	f := strings.Fields(v)
	if len(f) == 0 {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, f[0])
	return t, err == nil
}

// plpMark is the nearest session mark before a session fence: the closest
// non-fence line, back to the sub-heading or the previous session fence,
// that holds a backticked mark.
func plpMark(m *plpMD, open, stop int) string {
	for i := open - 1; i > stop; i-- {
		if m.inFence[i] {
			continue
		}
		var found []string
		for _, g := range plpMarkRE.FindAllStringSubmatch(m.lines[i], -1) {
			if slices.Contains(plpMarks, g[1]) && !slices.Contains(found, g[1]) {
				found = append(found, g[1])
			}
		}
		switch len(found) {
		case 0:
		case 1:
			return found[0]
		default:
			return "ambiguous: " + strings.Join(found, ", ")
		}
		if strings.HasPrefix(m.lines[i], "#### ") || strings.HasPrefix(m.lines[i], "### ") {
			break
		}
	}
	return ""
}

// plpQuoted reads every lane launch, every session and every "lanerun ended
// by:" line the PR description quotes.
func plpQuoted(m *plpMD) (launches []*plpLaunch, sessions []*plpSession, err error) {
	prevSession := -1
	for _, f := range m.fences {
		b := plpLines(strings.Join(f.body, "\n"))
		switch {
		case plpHas(b, "session started: "):
			s := &plpSession{at: f.open, close: f.close, h3: m.h3[f.open], h4: m.h4[f.open], console: b, launcherExit: -1}
			stop := prevSession
			for i := f.open - 1; i > stop; i-- {
				if !m.inFence[i] && (strings.HasPrefix(m.lines[i], "#### ") || strings.HasPrefix(m.lines[i], "### ")) {
					stop = i - 1
					break
				}
			}
			s.mark = plpMark(m, f.open, stop)
			var ok bool
			if s.started, ok = plpTime(b, "session started: "); !ok {
				return nil, nil, fmt.Errorf("the session quoted at line %d has no readable \"session started:\" time", f.open+1)
			}
			if v, ok := plpValue(b, "invocation: "); ok {
				s.inv = plpParseInv(v)
			}
			if mm := plpSessLogR.FindStringSubmatch(s.inv.logName); mm != nil {
				s.test, s.retry = mm[3], mm[5] != ""
			}
			if v, ok := plpValue(b, "launcher exit: "); ok {
				if s.launcherExit, err = strconv.Atoi(v); err != nil {
					return nil, nil, fmt.Errorf("the session quoted at line %d: launcher exit %q", f.open+1, v)
				}
			}
			s.returned, s.hasRet = plpTime(b, "launcher returned: ")
			s.cleanup, s.hasCleanup = plpTime(b, "cleanup confirmed: ")
			for _, l := range b {
				if v, ok := strings.CutPrefix(l, "log| "); ok {
					s.log = append(s.log, v)
				}
				if strings.HasPrefix(l, "step 3: ") {
					s.step3 = append(s.step3, l)
				}
				if mm := regexp.MustCompile(`^runner: pid \d+; worktree (.+?) HEAD (\S+)`).FindStringSubmatch(l); mm != nil {
					s.root, s.head = mm[1], mm[2]
				}
			}
			sessions = append(sessions, s)
			prevSession = f.close
		case plpHas(b, "launcher started: "):
			l := &plpLaunch{at: f.open, h3: m.h3[f.open], h4: m.h4[f.open]}
			var ok bool
			if l.started, ok = plpTime(b, "launcher started: "); !ok {
				return nil, nil, fmt.Errorf("the launch quoted at line %d has no readable \"launcher started:\" time", f.open+1)
			}
			v, _ := plpValue(b, "invocation: ")
			l.inv = plpParseInv(v)
			launches = append(launches, l)
		case plpHas(b, "lanerun ended by: "):
			t, ok := plpTime(b, "lanerun ended by: ")
			if !ok {
				return nil, nil, fmt.Errorf("the \"lanerun ended by:\" line at line %d is not a time", f.open+1)
			}
			if len(launches) == 0 {
				return nil, nil, fmt.Errorf("the \"lanerun ended by:\" line at line %d follows no lane launch", f.open+1)
			}
			last := launches[len(launches)-1]
			if last.hasEnded {
				return nil, nil, fmt.Errorf("the lane launch at line %d has two \"lanerun ended by:\" lines", last.at+1)
			}
			last.endedBy, last.hasEnded = t, true
		}
	}
	return launches, sessions, nil
}

type plpLaneLog struct {
	path, name, kind, lane, sha7, stamp, suffix string
	interrupted                                 bool
	at                                          time.Time
	content                                     []byte
	lines                                       []string
}

func (l *plpLaneLog) busy() bool { return strings.HasSuffix(l.name, "-busy.txt") }

// exit is the exit a refusal log's name gives (P-64, lanerun.go).
func (l *plpLaneLog) exit() int {
	switch {
	case l.kind == "lockbusy":
		return 121
	case l.kind == "lockturn" && l.busy():
		return 125
	case l.kind == "lockturn":
		return 124
	}
	return -1
}

type plpRecord struct {
	path, name, lane, sha7, stamp string
	interrupted                   bool
	content                       []byte
	header                        map[string]string
	output                        []string
	ended, exit                   string
	started                       time.Time
}

// plpRunsFiles lists the files under runs/ and runs/interrupted/ at rev.
func plpRunsFiles(rev string) ([]string, error) {
	out, err := plpGit("ls-tree", "-r", "--name-only", rev, "--", plpRuns)
	if err != nil {
		return nil, err
	}
	var fs []string
	for _, p := range plpLines(out) {
		if d := path.Dir(p) + "/"; d == plpRuns || d == plpIntr {
			fs = append(fs, p)
		}
	}
	return fs, nil
}

func plpShow(rev, p string) ([]byte, error) {
	out, err := plpGit("show", rev+":"+p)
	return []byte(out), err
}

func plpReadLaneLog(rev, p string) (*plpLaneLog, error) {
	m := plpLaneLogRE.FindStringSubmatch(path.Base(p))
	if m == nil {
		return nil, nil
	}
	l := &plpLaneLog{path: p, name: path.Base(p), kind: m[1], lane: m[2], sha7: m[3], stamp: m[4], suffix: m[5], interrupted: path.Dir(p)+"/" == plpIntr}
	var err error
	if l.at, err = plpStamp(l.stamp); err != nil {
		return nil, fmt.Errorf("%s: stamp %q: %v", p, l.stamp, err)
	}
	if l.content, err = plpShow(rev, p); err != nil {
		return nil, err
	}
	l.lines = plpLines(string(l.content))
	return l, nil
}

func plpReadRecord(rev, p string) (*plpRecord, error) {
	m := plpRecordRE.FindStringSubmatch(path.Base(p))
	if m == nil {
		return nil, nil
	}
	r := &plpRecord{path: p, name: path.Base(p), lane: m[1], sha7: m[2], stamp: m[3], interrupted: path.Dir(p)+"/" == plpIntr, header: map[string]string{}}
	var err error
	if r.content, err = plpShow(rev, p); err != nil {
		return nil, err
	}
	ls := plpLines(string(r.content))
	out := -1
	for i, l := range ls {
		if l == "--- output ---" {
			out = i
			break
		}
		if k, v, ok := strings.Cut(l, ": "); ok {
			if _, seen := r.header[k]; !seen {
				r.header[k] = v
			}
		}
	}
	if out < 0 {
		return nil, fmt.Errorf("%s has no \"--- output ---\" line", p)
	}
	for i := out + 1; i < len(ls); i++ {
		if ls[i] == "--- end of output ---" {
			r.output = ls[out+1 : i]
			r.ended, _ = plpValue(ls[i+1:], "ended: ")
			r.exit, _ = plpValue(ls[i+1:], "exit: ")
			break
		}
	}
	if s, ok := r.header["started"]; ok {
		r.started, _ = time.Parse(time.RFC3339, s)
	}
	return r, nil
}

// Scenario state.

type plpState struct {
	lk, lend string // L(k) with its literal "<k>", and L(end)

	// The re-pin lane proof PR.
	dshBefore, dshAtH []string
	squashes          [][2]string // name, hash
	subjects          map[string]string
	ancestorExit      map[string]int

	// Both lanes.
	records []*plpRecord
	gomod   string

	// Under the lock.
	logs     []*plpLaneLog
	launches []*plpLaunch
	sessions []*plpSession

	// E 1.
	e1, recordCommit string
	s16, s18         string
	diff1            []plpNS
	diff2            string
	carrying         map[string][]string
}

func (s *plpState) pr() *plpPR { return plpSuite.pr }

func (s *plpState) l(k int) string { return strings.ReplaceAll(s.lk, "<k>", strconv.Itoa(k)) }

// Background.

func (s *plpState) gitPreflight() error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("fail (preflight: git): git is not on PATH: %v", err)
	}
	out, err := plpGit("rev-parse", "--is-shallow-repository")
	if err != nil {
		return fmt.Errorf("fail (preflight: git): %v", err)
	}
	if strings.TrimSpace(out) != "false" {
		return errors.New("fail (preflight: git): this clone is shallow; the scenarios need full history (fetch-depth: 0)")
	}
	fmt.Printf("    repository %s, full history\n", plpSuite.repo)
	return nil
}

func (s *plpState) ghSignedIn() error {
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("fail (preflight: gh): gh is not on PATH: %v", err)
	}
	out, code, err := plpGh("auth", "status")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	if code != 0 {
		return fmt.Errorf("fail (preflight: gh): gh auth status exits %d; sign gh in as Forge's agent\n%s", code, plpCut(out, 600))
	}
	return nil
}

func (s *plpState) mainFetched() error {
	if !plpSuite.fetched {
		if _, err := plpGit("fetch", "--quiet", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
			return fmt.Errorf("fail (preflight: fetch origin/main): %v", err)
		}
		plpSuite.fetched = true
	}
	out, err := plpGit("rev-parse", "--verify", "origin/main")
	if err != nil {
		return err
	}
	fmt.Printf("    origin/main = %s\n", strings.TrimSpace(out))
	return nil
}

func (s *plpState) prFound(title string) error {
	if plpSuite.pr != nil {
		fmt.Printf("    PR #%d, squash %s\n", plpSuite.pr.number, plpSuite.pr.squash)
		return nil
	}
	re := regexp.MustCompile(`^\[impl\] ` + regexp.QuoteMeta(title) + ` \(#(\d+)\)$`)
	out, err := plpGit("log", "--first-parent", "--format=%H %s", "origin/main")
	if err != nil {
		return err
	}
	var found [][2]string
	for _, l := range plpLines(out) {
		sha, subj, _ := strings.Cut(l, " ")
		if m := re.FindStringSubmatch(subj); m != nil {
			found = append(found, [2]string{sha, m[1]})
		}
	}
	if len(found) != 1 {
		return fmt.Errorf("origin/main holds %d first-parent commits with subject \"[impl] %s (#<n>)\", want one", len(found), title)
	}
	n, _ := strconv.Atoi(found[0][1])
	js, code, err := plpGh("pr", "view", strconv.Itoa(n), "--json", "number,state,headRefOid,mergeCommit,body")
	if err != nil || code != 0 {
		return fmt.Errorf("gh pr view %d: exit %d %v: %s", n, code, err, plpCut(js, 400))
	}
	var v struct {
		Number      int    `json:"number"`
		State       string `json:"state"`
		HeadRefOid  string `json:"headRefOid"`
		MergeCommit struct {
			Oid string `json:"oid"`
		} `json:"mergeCommit"`
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(js), &v); err != nil {
		return fmt.Errorf("gh pr view %d: %v", n, err)
	}
	if v.State != "MERGED" || v.MergeCommit.Oid != found[0][0] {
		return fmt.Errorf("PR #%d is %s with merge commit %q, want MERGED as %s", n, v.State, v.MergeCommit.Oid, found[0][0])
	}
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(v.HeadRefOid) {
		return fmt.Errorf("PR #%d: headRefOid %q is not a full hash", n, v.HeadRefOid)
	}
	plpSuite.pr = &plpPR{number: n, squash: found[0][0], h: v.HeadRefOid, md: plpParseMD(v.Body)}
	fmt.Printf("    PR #%d, MERGED as %s, head %s, description %d lines\n", n, found[0][0], v.HeadRefOid, len(plpSuite.pr.md.lines))
	return nil
}

func (s *plpState) headFetched() error {
	p := s.pr()
	if p == nil {
		return errors.New("no PR was found")
	}
	if p.b == "" {
		if _, err := plpGit("fetch", "--quiet", "origin", fmt.Sprintf("refs/pull/%d/head", p.number)); err != nil {
			return fmt.Errorf("fail (preflight: fetch the PR head): %v", err)
		}
		if _, err := plpGit("cat-file", "-e", p.h+"^{commit}"); err != nil {
			return fmt.Errorf("the PR head %s is not reachable after the fetch: %v", p.h, err)
		}
		out, err := plpGit("merge-base", "origin/main", p.h)
		if err != nil {
			return err
		}
		p.b = strings.TrimSpace(out)
	}
	fmt.Printf("    h = %s, b = %s\n", p.h, p.b)
	return nil
}

func (s *plpState) lanesEndHeld(name string) error {
	from, to, err := s.pr().md.block(name)
	if err != nil {
		return fmt.Errorf("%v: P-174 (6)'s readings need it", err)
	}
	if len(slices.DeleteFunc(s.pr().md.text(from+1, to), func(l string) bool { return l == "" })) == 0 {
		return fmt.Errorf("the %q block is empty", name)
	}
	fmt.Printf("    %q block: lines %d to %d\n", name, from+1, to)
	return nil
}

func (s *plpState) lkLine(d *godog.DocString) error {
	s.lk = strings.TrimRight(d.Content, "\r\n")
	if strings.Count(s.lk, "<k>") != 1 || !strings.HasSuffix(s.lk, "(Stage 14.1 E <k>).") || strings.Contains(s.lk, "\n") {
		return fmt.Errorf("L(k) must be one line ending \"(Stage 14.1 E <k>).\": %q", s.lk)
	}
	return nil
}

func (s *plpState) lendLine(d *godog.DocString) error {
	s.lend = strings.TrimRight(d.Content, "\r\n")
	if !strings.HasSuffix(s.lend, "(Stage 14.1 E 3).") || strings.Contains(s.lend, "\n") {
		return fmt.Errorf("L(end) must be one line ending \"(Stage 14.1 E 3).\": %q", s.lend)
	}
	return nil
}

// hist reads b..h once: the diff, the first-parent commits with each one's
// name-status and -U0 diff, and E 1 .. E n and K from DH-S-49.md's lines.
func (s *plpState) hist() (*plpHist, error) {
	if plpSuite.hist != nil {
		return plpSuite.hist, nil
	}
	p := s.pr()
	if p == nil || p.b == "" {
		return nil, errors.New("the PR head and b are not read")
	}
	h := &plpHist{}
	out, err := plpGit("diff", "--name-status", p.b, p.h)
	if err != nil {
		return nil, err
	}
	h.ns = plpNameStatus(out)
	if out, err = plpGit("log", "--first-parent", "--no-merges", "--reverse", "--format=%H %ae %P", p.b+".."+p.h); err != nil {
		return nil, err
	}
	for _, l := range plpLines(out) {
		f := strings.Fields(l)
		if len(f) < 2 {
			return nil, fmt.Errorf("git log line %q", l)
		}
		c := &plpCommit{sha: f[0], author: f[1], parents: f[2:]}
		if c.subject, err = plpGit("log", "-1", "--format=%s", c.sha); err != nil {
			return nil, err
		}
		c.subject = strings.TrimSpace(c.subject)
		ns, err := plpGit("diff", "--name-status", c.sha+"~1", c.sha)
		if err != nil {
			return nil, err
		}
		c.ns = plpNameStatus(ns)
		u0, err := plpGit("diff", "-U0", c.sha+"~1", c.sha)
		if err != nil {
			return nil, err
		}
		c.removed, c.added = plpU0(u0)
		h.commits = append(h.commits, c)
		for _, e := range c.ns {
			if slices.Contains(e.paths, plpDSH) {
				h.dsh = append(h.dsh, c)
				break
			}
		}
	}
	if out, err = plpGit("log", "--first-parent", "--merges", "--format=%H %P", p.b+".."+p.h); err != nil {
		return nil, err
	}
	for _, l := range plpLines(out) {
		h.merges = append(h.merges, strings.Fields(l))
	}
	for _, c := range h.dsh {
		if k := len(h.es) + 1; slices.Equal(c.added[plpDSH], []string{s.l(k)}) {
			h.es = append(h.es, c)
			continue
		}
		if h.k == nil && slices.Equal(c.added[plpDSH], []string{s.lend}) {
			h.k = c
		}
		break
	}
	plpSuite.hist = h
	return h, nil
}

// Scenario 1: the re-pin lane proof PR is evidence commits plus lane files.

func (s *plpState) diffListed() error {
	h, err := s.hist()
	if err != nil {
		return err
	}
	fmt.Printf("    git diff --name-status b h: %d entries\n", len(h.ns))
	return nil
}

func (s *plpState) logRead() error {
	h, err := s.hist()
	if err != nil {
		return err
	}
	fmt.Printf("    %d first-parent non-merge commits, %d first-parent merges; DH-S-49.md changed by %d\n", len(h.commits), len(h.merges), len(h.dsh))
	if len(h.es) == 0 {
		return errors.New("no commit of b..h changes DH-S-49.md by adding exactly L(1): E 1 is not found")
	}
	return nil
}

func (s *plpState) dshRead(p string) error {
	if p != plpDSH {
		return fmt.Errorf("the step names %q, want %q", p, plpDSH)
	}
	h, err := s.hist()
	if err != nil {
		return err
	}
	if len(h.es) == 0 || len(h.es[0].parents) != 1 {
		return errors.New("E 1 with one parent is not found")
	}
	before, err := plpGit("show", h.es[0].sha+"~1:"+p)
	if err != nil {
		return err
	}
	at, err := plpGit("show", s.pr().h+":"+p)
	if err != nil {
		return err
	}
	s.dshBefore, s.dshAtH = plpRawLines(before), plpRawLines(at)
	fmt.Printf("    %s: %d lines at E 1~1, %d lines at h\n", path.Base(p), len(s.dshBefore), len(s.dshAtH))
	return nil
}

func (s *plpState) squashesRead(p, sq, s9, s15 string) error {
	h, err := s.hist()
	if err != nil {
		return err
	}
	e := h.finalE()
	if e == nil {
		return errors.New("no final E")
	}
	s.squashes = [][2]string{{"P", p}, {"S", sq}, {"S9", s9}, {"S15", s15}}
	s.subjects, s.ancestorExit = map[string]string{}, map[string]int{}
	for _, x := range s.squashes {
		out, err := plpGit("log", "-1", "--format=%s", x[1])
		if err != nil {
			return err
		}
		s.subjects[x[0]] = strings.TrimSpace(out)
		if s.ancestorExit[x[0]], err = plpAncestor(x[1], e.sha); err != nil {
			return err
		}
		fmt.Printf("    %s %s: %q, is-ancestor of %s: exit %d\n", x[0], x[1][:8], s.subjects[x[0]], e.sha[:8], s.ancestorExit[x[0]])
	}
	return nil
}

func (s *plpState) diffOnly(dsh, runs, intr string) error {
	if dsh != plpDSH || runs != plpRuns || runs+intr != plpIntr {
		return fmt.Errorf("the step names %q, %q, %q", dsh, runs, intr)
	}
	h, _ := s.hist()
	n := 0
	for _, e := range h.ns {
		for _, p := range e.paths {
			if d := path.Dir(p) + "/"; p != plpDSH && d != plpRuns && d != plpIntr {
				return fmt.Errorf("git diff --name-status b h lists %s %s, outside DH-S-49.md and runs/", e.status, p)
			}
			n++
		}
	}
	if n == 0 {
		return errors.New("git diff --name-status b h lists nothing")
	}
	fmt.Printf("    %d paths, all DH-S-49.md or under runs/\n", n)
	return nil
}

func (s *plpState) mergesExcluded() error {
	h, _ := s.hist()
	for _, m := range h.merges {
		if len(m) != 3 {
			return fmt.Errorf("first-parent merge %s has %d parents, want 2", m[0], len(m)-1)
		}
		if code, err := plpAncestor(m[2], "origin/main"); err != nil || code != 0 {
			return fmt.Errorf("merge %s: its second parent %s is not on origin/main (exit %d, %v)", m[0][:8], m[2][:8], code, err)
		}
		tree, err := plpGit("merge-tree", "--write-tree", m[1], m[2])
		if err != nil {
			return fmt.Errorf("merge %s is not a clean merge: %v", m[0][:8], err)
		}
		want, err := plpGit("rev-parse", m[0]+"^{tree}")
		if err != nil {
			return err
		}
		if strings.TrimSpace(tree) != strings.TrimSpace(want) {
			return fmt.Errorf("merge %s's tree %s is not the clean merge %s of its parents", m[0][:8], strings.TrimSpace(want), strings.TrimSpace(tree))
		}
	}
	fmt.Printf("    %d merges, each a clean merge of an origin/main commit (P-57)\n", len(h.merges))
	return nil
}

func plpOnlyM(c *plpCommit) error {
	if len(c.parents) != 1 {
		return fmt.Errorf("%s has %d parents, want one", c.sha[:8], len(c.parents))
	}
	if len(c.ns) != 1 || c.ns[0].status != "M" || len(c.ns[0].paths) != 1 || c.ns[0].paths[0] != plpDSH {
		return fmt.Errorf("%s lists %v, want only M %s", c.sha[:8], c.ns, plpDSH)
	}
	return nil
}

func (s *plpState) dshCommits(status string) error {
	if status != "M" {
		return fmt.Errorf("the step names %q, want M", status)
	}
	h, _ := s.hist()
	if len(h.es) != 3 || h.k == nil || len(h.dsh) != 4 {
		var shas []string
		for _, c := range h.dsh {
			shas = append(shas, c.sha[:8])
		}
		return fmt.Errorf("DH-S-49.md is changed by %v; found %d E and K=%v, want E 1, E 2, E 3 then K", shas, len(h.es), h.k != nil)
	}
	for i, c := range h.dsh {
		if (i < 3 && c != h.es[i]) || (i == 3 && c != h.k) {
			return fmt.Errorf("commit %d changing DH-S-49.md is %s, out of order", i+1, c.sha[:8])
		}
		if err := plpOnlyM(c); err != nil {
			return err
		}
	}
	fmt.Printf("    E 1 %s, E 2 %s, E 3 %s, K %s\n", h.es[0].sha[:8], h.es[1].sha[:8], h.es[2].sha[:8], h.k.sha[:8])
	return nil
}

func (s *plpState) e1Bullet(start string) error {
	h, _ := s.hist()
	from := -1
	for i, l := range s.dshBefore {
		if strings.HasPrefix(l, start) {
			if from >= 0 {
				return fmt.Errorf("the file at E 1~1 holds two lines starting %q", start)
			}
			from = i
		}
	}
	if from < 0 {
		return fmt.Errorf("the file at E 1~1 holds no line starting %q", start)
	}
	to := from + 1
	for to < len(s.dshBefore) && s.dshBefore[to] != "" {
		to++
	}
	if to == len(s.dshBefore) {
		return errors.New("no blank line follows the bullet at E 1~1")
	}
	bullet := s.dshBefore[from:to]
	e1 := h.es[0]
	if !slices.Equal(e1.removed[plpDSH], bullet) {
		return fmt.Errorf("E 1 removes %q, want the %d-line bullet %q", e1.removed[plpDSH], len(bullet), bullet)
	}
	if !slices.Equal(e1.added[plpDSH], []string{s.l(1)}) {
		return fmt.Errorf("E 1 adds %q, want L(1)", e1.added[plpDSH])
	}
	fmt.Printf("    E 1 removes the %d-line bullet (lines %d to %d) and adds L(1)\n", len(bullet), from+1, to)
	return nil
}

func (s *plpState) eSteps(suffix string) error {
	h, _ := s.hist()
	if len(h.es) > 3 {
		return fmt.Errorf("%d E commits, want at most 3", len(h.es))
	}
	for k := 1; k <= len(h.es); k++ {
		want := strings.ReplaceAll(suffix, "<k>", strconv.Itoa(k))
		if !strings.HasSuffix(s.l(k), want) {
			return fmt.Errorf("L(%d) does not end %q", k, want)
		}
		if k == 1 {
			continue
		}
		e := h.es[k-1]
		if !slices.Equal(e.removed[plpDSH], []string{s.l(k - 1)}) || !slices.Equal(e.added[plpDSH], []string{s.l(k)}) {
			return fmt.Errorf("E %d %s removes %q and adds %q, want L(%d) and L(%d)", k, e.sha[:8], e.removed[plpDSH], e.added[plpDSH], k-1, k)
		}
		fmt.Printf("    E %d %s: L(%d) -> L(%d), ends %q\n", k, e.sha[:8], k-1, k, want)
	}
	return nil
}

func (s *plpState) kStep(pick, p string) error {
	h, _ := s.hist()
	if h.k == nil || len(h.es) != 3 {
		return errors.New("K or E 3 is not found")
	}
	if !slices.Equal(h.k.removed[plpDSH], []string{s.l(3)}) || !slices.Equal(h.k.added[plpDSH], []string{s.lend}) {
		return fmt.Errorf("K %s removes %q and adds %q, want L(3) and L(end)", h.k.sha[:8], h.k.removed[plpDSH], h.k.added[plpDSH])
	}
	out, err := plpGit("log", "--format=%H", "-S", pick, s.pr().h, "--", p)
	if err != nil {
		return err
	}
	if got := plpLines(out); !slices.Equal(got, []string{h.es[2].sha}) {
		return fmt.Errorf("git log -S %q h prints %v, want E 3 %s alone", pick, got, h.es[2].sha)
	}
	fmt.Printf("    K %s: L(3) -> L(end); -S %q prints E 3 alone\n", h.k.sha[:8], pick)
	return nil
}

func (s *plpState) openItems(start, gone, gone2 string) error {
	sec := -1
	for i, l := range s.dshAtH {
		if strings.HasPrefix(l, "## Evidence record, RM-1") {
			sec = i
			break
		}
	}
	if sec < 0 {
		return errors.New("DH-S-49.md at h has no \"## Evidence record, RM-1\" section")
	}
	from := -1
	for i := sec + 1; i < len(s.dshAtH) && !strings.HasPrefix(s.dshAtH[i], "## "); i++ {
		if s.dshAtH[i] == "### Open items" {
			from = i
			break
		}
	}
	if from < 0 {
		return errors.New("the RM-1 record at h has no \"### Open items\" list")
	}
	to := from + 1
	for to < len(s.dshAtH) && !strings.HasPrefix(s.dshAtH[to], "#") {
		to++
	}
	var hits []string
	for _, l := range s.dshAtH[from+1 : to] {
		if strings.HasPrefix(l, start) {
			hits = append(hits, l)
		}
		if strings.Contains(l, gone) || strings.HasPrefix(l, gone2) {
			return fmt.Errorf("the Open items list at h holds %q", l)
		}
	}
	if len(hits) != 1 || hits[0] != s.lend {
		return fmt.Errorf("the Open items list at h holds %d lines starting %q (%q), want L(end) alone", len(hits), start, hits)
	}
	fmt.Printf("    Open items (lines %d to %d): one %q line, L(end)\n", from+1, to, start)
	return nil
}

var plpLaneFileRE = regexp.MustCompile(`^(win|wsl|lanerun-win|lanerun-wsl|lockbusy|lockturn|diag|class)-`)

func (s *plpState) laneFileName(p string) error {
	name := path.Base(p)
	if !plpLaneFileRE.MatchString(name) {
		return fmt.Errorf("%s is not named for a lane file", p)
	}
	h, _ := s.hist()
	for sha7 := range h.eSha7s() {
		if strings.Contains(name, "-"+sha7+"-") {
			return nil
		}
	}
	return fmt.Errorf("%s carries no -<sha7 of an E>-", p)
}

func (s *plpState) otherCommits() error {
	h, _ := s.hist()
	n, files := 0, 0
	for _, c := range h.commits {
		if slices.Contains(h.dsh, c) {
			continue
		}
		n++
		if len(c.parents) != 1 {
			return fmt.Errorf("%s has %d parents, want one", c.sha[:8], len(c.parents))
		}
		if len(c.ns) == 0 {
			return fmt.Errorf("%s changes nothing", c.sha[:8])
		}
		for _, e := range c.ns {
			switch {
			case e.status == "A" && len(e.paths) == 1 && path.Dir(e.paths[0])+"/" == plpRuns:
			case e.status == "R100" && len(e.paths) == 2 && path.Dir(e.paths[0])+"/" == plpRuns && e.paths[1] == plpIntr+path.Base(e.paths[0]):
			default:
				return fmt.Errorf("%s lists %s %v, not an A under runs/ or an R100 to runs/interrupted/", c.sha[:8], e.status, e.paths)
			}
			if err := s.laneFileName(e.paths[len(e.paths)-1]); err != nil {
				return fmt.Errorf("%s: %v", c.sha[:8], err)
			}
			files++
		}
	}
	fmt.Printf("    %d other commits, one parent each, %d lane files of an E\n", n, files)
	return nil
}

func (s *plpState) lastAdder(sha, a, b string) error {
	h, _ := s.hist()
	var last *plpCommit
	for _, c := range h.commits {
		for _, e := range c.ns {
			if e.status == "A" && path.Dir(e.paths[0])+"/" == plpRuns {
				last = c
			}
		}
	}
	if last == nil || last.sha != sha {
		return fmt.Errorf("the last commit adding files under runs/ is %v, want %s", last, sha)
	}
	var added []string
	for _, e := range last.ns {
		added = append(added, path.Base(e.paths[0]))
	}
	sort.Strings(added)
	want := []string{a, b}
	sort.Strings(want)
	if !slices.Equal(added, want) {
		return fmt.Errorf("%s adds %v, want exactly %v", sha[:8], added, want)
	}
	for _, c := range h.commits {
		if c == last {
			break
		}
		for _, e := range c.ns {
			if slices.Contains(want, path.Base(e.paths[len(e.paths)-1])) {
				return fmt.Errorf("the earlier commit %s also adds %s", c.sha[:8], e.paths)
			}
		}
	}
	fmt.Printf("    %s adds exactly %s and %s; no records commit follows\n", sha[:8], a, b)
	return nil
}

func (s *plpState) subjectsEnd(p, sq, s9, s15 string) error {
	for i, suffix := range []string{p, sq, s9, s15} {
		name := s.squashes[i][0]
		if !strings.HasSuffix(s.subjects[name], suffix) {
			return fmt.Errorf("%s's subject %q does not end %q", name, s.subjects[name], suffix)
		}
		if s.ancestorExit[name] != 0 {
			return fmt.Errorf("git merge-base --is-ancestor %s <final E> exits %d", name, s.ancestorExit[name])
		}
	}
	return nil
}

// gateRow checks one "Forge's gates on <X>" row of the Re-pin block and its
// P-169 (1) (a) to (c) quotes.
func (s *plpState) gateRow(from, to int, name string, c *plpCommit, row string) error {
	md := s.pr().md
	at := -1
	for i := from; i < to; i++ {
		l := md.lines[i]
		if !md.inFence[i] && strings.HasPrefix(l, "**Forge's gates on ") && strings.Contains(l, "(`"+c.sha+"`)") && strings.Contains(l, "`"+row+": build-") {
			at = i
			break
		}
	}
	if at < 0 {
		return fmt.Errorf("the block has no \"Forge's gates on %s (`%s`)\" row with `%s: build-...`", name, c.sha, row)
	}
	m := regexp.MustCompile(`build-(\d+)-\d+\.log`).FindStringSubmatch(md.lines[at])
	it := regexp.MustCompile(` iter (\d+): `).FindStringSubmatch(c.subject)
	if m == nil || it == nil || m[1] != it[1] {
		return fmt.Errorf("%s's row names %v and its subject %q names iteration %v; want the same n", name, m, c.subject, it)
	}
	n := m[1]
	gr := regexp.MustCompile("`(" + regexp.QuoteMeta(row) + ": [^`]*)`").FindStringSubmatch(md.lines[at])
	if gr == nil || strings.Contains(gr[1], "test-") {
		return fmt.Errorf("%s's gate row %v names a test log or is not backticked; P-169 (1) needs a build- log only", name, gr)
	}
	end := to
	for i := at + 1; i < to; i++ {
		if !md.inFence[i] && strings.HasPrefix(md.lines[i], "**") {
			end = i
			break
		}
	}
	var a, b bool
	for _, f := range md.fencesIn(at, end) {
		if slices.Contains(f.body, "harness-gate: PASSED all 3 gates") && slices.Contains(f.body, "changed-coverage: no changed package") && slices.Contains(f.body, "FAIL-type lines: 0") {
			if plpHas(f.body, "harness-gate: FAIL") {
				return fmt.Errorf("%s's (a) quote holds a harness-gate: FAIL line", name)
			}
			a = true
		}
		for j, l := range f.body {
			mb, ok := strings.CutPrefix(l, "$ git merge-base origin/main ")
			if !ok || mb != c.sha || j+2 >= len(f.body) {
				continue
			}
			base := f.body[j+1]
			if f.body[j+2] != "$ git diff --name-only --no-renames "+base+" "+c.sha {
				continue
			}
			var quoted []string
			for _, q := range f.body[j+3:] {
				if strings.HasPrefix(q, "$ ") {
					break
				}
				quoted = append(quoted, q)
			}
			for _, x := range []string{c.sha, "origin/main"} {
				if code, err := plpAncestor(base, x); err != nil || code != 0 {
					return fmt.Errorf("%s's (b) merge base %s is not an ancestor of %s", name, base, x)
				}
			}
			out, err := plpGit("diff", "--name-only", "--no-renames", base, c.sha)
			if err != nil {
				return err
			}
			got := plpLines(out)
			if !slices.Equal(got, quoted) || len(got) == 0 {
				return fmt.Errorf("%s's (b) quote lists %v; git diff lists %v", name, quoted, got)
			}
			for _, p := range got {
				if !strings.HasPrefix(p, "docs/") || !strings.Contains(p, "/evidence/") || path.Base(p) == "go.mod" {
					return fmt.Errorf("%s's (b) diff lists %s, not a docs/ evidence path (P-165 (6))", name, p)
				}
			}
			b = true
			fmt.Printf("    %s (b): merge base %s, %d docs/ evidence paths, recomputed\n", name, base[:8], len(got))
		}
	}
	cc := false
	for _, l := range md.text(at, end) {
		if strings.Contains(l, "finds 0 lines") && strings.Contains(l, "iter="+n) {
			cc = true
		}
	}
	if !a || !b || !cc {
		return fmt.Errorf("%s's row quotes (a) %v, (b) %v, (c) %v; want all", name, a, b, cc)
	}
	fmt.Printf("    %s %s: %s build-%s, (a) to (c) shown\n", name, c.sha[:8], row, n)
	return nil
}

func (s *plpState) gateRows(block, row string) error {
	h, _ := s.hist()
	if len(h.es) != 3 || h.k == nil {
		return errors.New("E 3 or K is not found")
	}
	from, to, err := s.pr().md.block(block)
	if err != nil {
		return err
	}
	if err := s.gateRow(from, to, "E 3", h.es[2], row); err != nil {
		return err
	}
	return s.gateRow(from, to, "K", h.k, row)
}

// Scenario 2: both lanes prove the re-pin on E.

func (s *plpState) recordsOf(dir string, sha7s map[string]int) error {
	if dir != plpRuns {
		return fmt.Errorf("the step names %q, want %q", dir, plpRuns)
	}
	files, err := plpRunsFiles(s.pr().h)
	if err != nil {
		return err
	}
	s.records = nil
	for _, p := range files {
		if m := plpRecordRE.FindStringSubmatch(path.Base(p)); m == nil || sha7s[m[2]] == 0 {
			continue
		}
		r, err := plpReadRecord(s.pr().h, p)
		if err != nil {
			return err
		}
		s.records = append(s.records, r)
	}
	return nil
}

func (s *plpState) finalRecords(dir string) error {
	h, err := s.hist()
	if err != nil {
		return err
	}
	e := h.finalE()
	if e == nil {
		return errors.New("no final E")
	}
	if err := s.recordsOf(dir, map[string]int{e.sha[:7]: 1}); err != nil {
		return err
	}
	launches, sessions, err := plpQuoted(s.pr().md)
	if err != nil {
		return err
	}
	s.launches, s.sessions = launches, sessions
	fmt.Printf("    final E %s: %d lane records at h\n", e.sha[:8], len(s.records))
	return nil
}

func (s *plpState) recordsListed() error {
	sort.SliceStable(s.records, func(i, j int) bool { return s.records[i].started.Before(s.records[j].started) })
	for _, r := range s.records {
		if r.started.IsZero() {
			return fmt.Errorf("%s has no readable started: line", r.name)
		}
		fmt.Printf("    %s %s started %s, %d output lines, exit %s\n", r.lane, r.name, r.started.Format(time.RFC3339), len(r.output), r.exit)
	}
	return nil
}

func (s *plpState) lanediagRuns(out string) error {
	if out != strings.TrimSuffix(plpRuns, "/") {
		return fmt.Errorf("the step names %q", out)
	}
	if plpSuite.lanediag == nil {
		tmp, err := os.MkdirTemp("", "plp-lanediag-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		wt := filepath.Join(tmp, "wt")
		if _, err := plpGit("worktree", "add", "--quiet", "--detach", wt, s.pr().h); err != nil {
			return err
		}
		defer func() {
			_, _ = plpGit("worktree", "remove", "--force", wt)
			_, _ = plpGit("worktree", "prune")
		}()
		bin := filepath.Join(tmp, "harness-gate")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		build := exec.Command("go", "-C", filepath.Join(wt, "tools", "harness-gate"), "build", "-o", bin, ".")
		build.Env = append(os.Environ(), "GOWORK=off")
		if b, err := build.CombinedOutput(); err != nil {
			return fmt.Errorf("GOWORK=off go -C tools/harness-gate build: %v\n%s", err, plpCut(string(b), 1500))
		}
		run := exec.Command(bin, "lanediag", "--check", "--out", filepath.Join(wt, filepath.FromSlash(out)))
		run.Dir = wt
		b, err := run.CombinedOutput()
		res := &plpLanediag{out: string(b)}
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			res.exit = ee.ExitCode()
		case err != nil:
			return fmt.Errorf("harness-gate lanediag --check: %v", err)
		}
		plpSuite.lanediag = res
	}
	fmt.Printf("    lanediag --check: exit %d: %s\n", plpSuite.lanediag.exit, plpCut(strings.TrimSpace(plpSuite.lanediag.out), 300))
	return nil
}

func (s *plpState) blockRead(name string) error {
	from, to, err := s.pr().md.block(name)
	if err != nil {
		return err
	}
	fmt.Printf("    %q: lines %d to %d, %d quoted launches and %d sessions in the PR\n", name, from+1, to, len(s.launches), len(s.sessions))
	return nil
}

func (s *plpState) gomodRead(p string) error {
	h, _ := s.hist()
	out, err := plpGit("show", h.finalE().sha+":"+p)
	if err != nil {
		return err
	}
	s.gomod = out
	return nil
}

func (s *plpState) finalIsE3(sha string) error {
	h, _ := s.hist()
	if len(h.es) != 3 || h.finalE().sha != sha {
		return fmt.Errorf("the final E is E %d %s, want E 3 %s", len(h.es), h.finalE().sha, sha)
	}
	return nil
}

func (s *plpState) onlyRecord(name, summary string) error {
	h, _ := s.hist()
	e := h.finalE()
	if len(s.records) != 1 {
		var names []string
		for _, r := range s.records {
			names = append(names, r.name)
		}
		return fmt.Errorf("E 3 has %d lane records %v, want only %s", len(s.records), names, name)
	}
	r := s.records[0]
	switch {
	case r.name != name || r.interrupted || r.lane != "win":
		return fmt.Errorf("E 3's record is %s (interrupted %v), want %s under runs/", r.path, r.interrupted, name)
	case r.header["commit"] != e.sha:
		return fmt.Errorf("%s: commit: %q, want %s", name, r.header["commit"], e.sha)
	case !strings.HasPrefix(r.header["tree"], "clean"):
		return fmt.Errorf("%s: tree: %q is not clean", name, r.header["tree"])
	case r.exit != "1":
		return fmt.Errorf("%s: exit: %q, want 1", name, r.exit)
	case !slices.Contains(r.output, summary):
		return fmt.Errorf("%s's output holds no line %q", name, summary)
	case !plpSealed(r.content):
		return fmt.Errorf("%s's sha256: seal does not match its bytes", name)
	}
	fmt.Printf("    %s: Windows attempt 1, commit %s, %s, exit 1, sealed; ended %s\n", name, e.sha[:8], r.header["tree"], r.ended)
	return nil
}

func (s *plpState) noWSL() error {
	h, _ := s.hist()
	sha7 := h.finalE().sha[:7]
	for _, r := range s.records {
		if r.lane == "wsl" {
			return fmt.Errorf("E 3 has the wsl- record %s", r.name)
		}
	}
	for _, x := range s.sessions {
		if x.inv.sha7 == sha7 {
			return fmt.Errorf("the PR quotes a session of E 3 at line %d", x.at+1)
		}
	}
	files, err := plpRunsFiles(s.pr().h)
	if err != nil {
		return err
	}
	for _, p := range files {
		if strings.HasPrefix(path.Base(p), "wsl-"+sha7+"-") || strings.HasPrefix(path.Base(p), "lanerun-wsl-"+sha7+"-") {
			return fmt.Errorf("runs/ holds %s", p)
		}
	}
	return nil
}

var plpGrepRE = regexp.MustCompile(`^\$ git show ([0-9a-f]+):(\S+) \| grep -nF -- '(.*)'$`)

func (s *plpState) fragments(block string, t *godog.Table) error {
	md := s.pr().md
	from, to, err := md.block(block)
	if err != nil {
		return err
	}
	type cmd struct {
		rev, path string
		out       []string
	}
	cmds := map[string]*cmd{}
	for _, f := range md.fencesIn(from, to) {
		var cur *cmd
		for _, l := range f.body {
			if m := plpGrepRE.FindStringSubmatch(l); m != nil {
				if _, dup := cmds[m[3]]; dup {
					return fmt.Errorf("the block greps %q twice", m[3])
				}
				cur = &cmd{rev: m[1], path: m[2]}
				cmds[m[3]] = cur
				continue
			}
			if strings.HasPrefix(l, "$ ") {
				cur = nil
				continue
			}
			if cur != nil {
				cur.out = append(cur.out, l)
			}
		}
	}
	if len(t.Rows) < 2 || len(t.Rows[0].Cells) != 1 || t.Rows[0].Cells[0].Value != "fragment" {
		return errors.New("the fragment table needs a \"fragment\" header and rows")
	}
	for _, row := range t.Rows[1:] {
		frag := row.Cells[0].Value
		c := cmds[frag]
		if c == nil {
			return fmt.Errorf("the %q block greps no fragment %q", block, frag)
		}
		if c.path != plpRuns+s.records[0].name {
			return fmt.Errorf("the grep of %q reads %s, not E 3's record", frag, c.path)
		}
		b, err := plpShow(c.rev, c.path)
		if err != nil {
			return err
		}
		if !bytes.Equal(b, s.records[0].content) {
			return fmt.Errorf("%s at %s differs from the record at h", c.path, c.rev)
		}
		var want []string
		for i, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			if strings.Contains(l, frag) {
				want = append(want, strconv.Itoa(i+1)+":"+l)
			}
		}
		if len(want) == 0 || !slices.Equal(want, c.out) {
			return fmt.Errorf("grep -nF %q prints %q; the block quotes %q", frag, want, c.out)
		}
		fmt.Printf("    %q: %d line(s), first %s\n", frag, len(want), plpCut(want[0], 70))
	}
	return nil
}

func (s *plpState) blockReads(block, want string) error {
	from, to, err := s.pr().md.block(block)
	if err != nil {
		return err
	}
	got := slices.DeleteFunc(s.pr().md.text(from+1, to), func(l string) bool { return l == "" })
	if len(got) != 1 || (got[0] != want && got[0] != want+".") {
		return fmt.Errorf("the %q block reads %q, want %q", block, got, want)
	}
	return nil
}

func (s *plpState) stage17(block string) error {
	md := s.pr().md
	from, to, err := md.block(block)
	if err != nil {
		return err
	}
	for _, l := range md.text(from+1, to) {
		if strings.Contains(l, "Stage 17.1") && strings.Contains(l, "two-lane proof") && strings.Contains(l, "(P-174 (4))") {
			fmt.Printf("    %s\n", plpCut(l, 160))
			return nil
		}
	}
	return fmt.Errorf("the %q block names no Stage 17.1 two-lane proof (P-174 (4))", block)
}

func (s *plpState) lanediagExit0() error {
	ld := plpSuite.lanediag
	if ld == nil {
		return errors.New("lanediag --check did not run")
	}
	if ld.exit != 0 {
		return fmt.Errorf("lanediag --check exits %d:\n%s", ld.exit, plpCut(ld.out, 1500))
	}
	return nil
}

func (s *plpState) gomodRequires(req string) error {
	for _, l := range plpLines(s.gomod) {
		f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(l), "require "))
		if len(f) >= 2 && f[0]+" "+f[1] == req {
			return nil
		}
	}
	return fmt.Errorf("E's go.mod does not require %q", req)
}

// Scenario 3: the re-pin lanes ran under the lock in order and within their
// bounds.

func (s *plpState) laneFilesOf(dir string) error {
	h, err := s.hist()
	if err != nil {
		return err
	}
	sha7s := h.eSha7s()
	if err := s.recordsOf(dir, sha7s); err != nil {
		return err
	}
	files, err := plpRunsFiles(s.pr().h)
	if err != nil {
		return err
	}
	s.logs = nil
	for _, p := range files {
		l, err := plpReadLaneLog(s.pr().h, p)
		if err != nil {
			return err
		}
		if l != nil && sha7s[l.sha7] > 0 {
			s.logs = append(s.logs, l)
		}
	}
	sort.SliceStable(s.logs, func(i, j int) bool { return s.logs[i].at.Before(s.logs[j].at) })
	fmt.Printf("    %d lane records and %d lanerun/lockbusy/lockturn logs carry an E's sha7\n", len(s.records), len(s.logs))
	return nil
}

func (s *plpState) logsRead(a, b, c string) error {
	for _, n := range []string{a, b, c} {
		if _, _, err := s.pr().md.block(n); err != nil {
			return err
		}
	}
	launches, sessions, err := plpQuoted(s.pr().md)
	if err != nil {
		return err
	}
	s.launches, s.sessions = launches, sessions
	h, _ := s.hist()
	sha7s := h.eSha7s()
	used := map[*plpLaunch]bool{}
	// A launch's --log is lanerun-<lane>-<sha7>-<stamp>.txt; a refusal log is
	// committed as lockbusy-/lockturn- under the same lane, sha7 and stamp, and
	// an acquired lane log may be filed under its record's stamp, a minute or
	// two after the launch.
	for _, l := range s.logs {
		if l.kind == "lanerun" && strings.Contains(l.suffix, "-inner") {
			continue
		}
		key := "lanerun-" + l.lane + "-" + l.sha7 + "-" + l.stamp + strings.TrimSuffix(l.suffix, "-busy") + ".txt"
		for _, x := range launches {
			if !used[x] && x.inv.logName == key {
				x.log, used[x] = l, true
				break
			}
		}
	}
	for _, l := range s.logs {
		if l.kind != "lanerun" || strings.Contains(l.suffix, "-inner") || slices.ContainsFunc(launches, func(x *plpLaunch) bool { return x.log == l }) {
			continue
		}
		for _, x := range launches {
			if d := l.at.Sub(x.started.Truncate(time.Minute)); !used[x] && x.inv.sha7 == l.sha7 && x.inv.lane == l.lane && d >= 0 && d <= 3*time.Minute {
				x.log, used[x] = l, true
				break
			}
		}
	}
	// A session is of the record of the latest acquired lane run of its E and
	// lane that started before it (P-121 (2): its ticket is that record's).
	for _, x := range sessions {
		var last *plpLaunch
		for _, y := range launches {
			if y.inv.sha7 == x.inv.sha7 && y.inv.lane == x.inv.lane && y.log != nil && y.log.kind == "lanerun" &&
				plpHas(y.log.lines, "lanerun: acquired after") && y.started.Before(x.started) && (last == nil || y.started.After(last.started)) {
				last = y
			}
		}
		if last != nil {
			x.record = s.recordAt(last.log)
		}
	}
	n, sn := 0, 0
	for _, x := range launches {
		if sha7s[x.inv.sha7] > 0 {
			n++
		}
	}
	for _, x := range sessions {
		if sha7s[x.inv.sha7] > 0 {
			sn++
		}
	}
	fmt.Printf("    the PR quotes %d lane launches and %d sessions on an E\n", n, sn)
	return nil
}

var plpQ = []*regexp.Regexp{
	regexp.MustCompile(`^lanerun: build [0-9a-f]{40}$`),
	regexp.MustCompile(`^lanerun: lock ` + regexp.QuoteMeta(plpLock) + `$`),
	regexp.MustCompile(`^lanerun: queue C:\\ProgramData\\dsh-lanes\\queue head \S+$`),
	regexp.MustCompile(`^lanerun: queue state .* lane lock free$`),
	regexp.MustCompile(`^lanerun: acquired after [0-9.]+ s$`),
	regexp.MustCompile(`^lanerun: command .*\\tools\\harness-gate\\lanes\\(win\.ps1|wsl\.sh)\b`),
	regexp.MustCompile(`^lanerun: hold 4h0m0s$`),
}

// plpQPrefix gives the Q index of each line of ls that is a Q line, in order.
func plpQPrefix(ls []string) ([]int, []string) {
	var idx []int
	var qs []string
	for _, l := range ls {
		for i, re := range plpQ {
			if re.MatchString(l) {
				idx, qs = append(idx, i), append(qs, l)
				break
			}
		}
	}
	return idx, qs
}

func plpIsPrefix(idx []int) bool {
	for i, q := range idx {
		if q != i {
			return false
		}
	}
	return true
}

func (s *plpState) recordAt(l *plpLaneLog) *plpRecord {
	for _, r := range s.records {
		if r.lane == l.lane && r.sha7 == l.sha7 && r.stamp == l.stamp {
			return r
		}
	}
	return nil
}

func (s *plpState) qFull() error {
	n := 0
	for _, l := range s.logs {
		if l.kind != "lanerun" || l.interrupted || strings.Contains(l.suffix, "-inner") || !plpHas(l.lines, "lanerun: acquired after") {
			continue
		}
		idx, qs := plpQPrefix(l.lines)
		if len(idx) != len(plpQ) || !plpIsPrefix(idx) {
			return fmt.Errorf("%s holds the Q lines %v (%q), want all seven in order", l.name, idx, qs)
		}
		script := map[string]string{"win": "win.ps1", "wsl": "wsl.sh"}[l.lane]
		cmd := qs[5]
		if !strings.Contains(cmd, script) {
			return fmt.Errorf("%s: %q does not name %s", l.name, cmd, script)
		}
		r := s.recordAt(l)
		if r == nil {
			return fmt.Errorf("%s has no lane record of its stamp", l.name)
		}
		h, _ := s.hist()
		if !slices.ContainsFunc(h.es, func(e *plpCommit) bool { return e.sha == r.header["commit"] && e.sha[:7] == l.sha7 }) {
			return fmt.Errorf("%s's record %s has commit: %q, not its E", l.name, r.name, r.header["commit"])
		}
		root, _, ok := strings.Cut(r.header["command"], `\docs\stories\`)
		if i := strings.LastIndex(root, "--evidence "); ok && i >= 0 {
			root = root[i+len("--evidence "):]
		} else {
			return fmt.Errorf("%s: command: %q names no --evidence root", r.name, r.header["command"])
		}
		if !strings.Contains(cmd, root+`\tools\harness-gate\lanes\`) {
			return fmt.Errorf("%s: %q is not a script of the worktree %s that recorded %s at E", l.name, cmd, root, r.name)
		}
		if !plpSealed(l.content) {
			return fmt.Errorf("%s's seal does not match its bytes", l.name)
		}
		n++
		fmt.Printf("    %s: Q in order, worktree %s\n", l.name, root)
	}
	if n == 0 {
		return errors.New("no outer lanerun log of an acquired lane run is kept under runs/")
	}
	return nil
}

func (s *plpState) qPrefix() error {
	n := 0
	for _, l := range s.logs {
		if l.kind != "lanerun" || !l.interrupted || strings.Contains(l.suffix, "-inner") {
			continue
		}
		idx, qs := plpQPrefix(l.lines)
		if !plpIsPrefix(idx) {
			return fmt.Errorf("%s holds the Q lines %v (%q), not an ordered prefix of Q", l.name, idx, qs)
		}
		n++
	}
	fmt.Printf("    %d outer lanerun logs under runs/interrupted/, each an ordered prefix of Q\n", n)
	return nil
}

// plpCheckLaunch is one quoted lane launch's invocation, read against the E
// its sub-heading names: its ticket is that E's sha7 and the lane its --log
// and command name, and its committed log is of the same E and lane.
func plpCheckLaunch(x *plpLaunch, e *plpCommit, lock, wait, hold string) error {
	v := x.inv
	if e == nil {
		return fmt.Errorf("the lane launch at line %d is under %q, no \"E <k>\" sub-heading of an E", x.at+1, x.h4)
	}
	if v.ticket == "" || v.sha7 == "" {
		return fmt.Errorf("the lane launch at line %d has no --ticket <sha7>-<lane> (%q)", x.at+1, v.ticket)
	}
	if v.sha7 != e.sha[:7] {
		return fmt.Errorf("the lane launch at line %d under %q has the ticket %s, not E's sha7 %s", x.at+1, x.h4, v.ticket, e.sha[:7])
	}
	m := plpLaneLogRE.FindStringSubmatch(v.logName)
	if m == nil || m[1] != "lanerun" || m[2] != v.lane || m[3] != v.sha7 {
		return fmt.Errorf("the lane launch at line %d: --log %q is not lanerun-%s-%s-<stamp>.txt of its ticket", x.at+1, v.logName, v.lane, v.sha7)
	}
	script := map[string]string{"win": `\lanes\win.ps1`, "wsl": `/lanes/wsl.sh`}[v.lane]
	if !strings.Contains(strings.ReplaceAll(v.raw, `\`, "/"), strings.ReplaceAll(script, `\`, "/")) {
		return fmt.Errorf("the lane launch at line %d with the ticket %s does not run %s", x.at+1, v.ticket, script)
	}
	if v.lock != lock || v.wait != wait || v.hold != hold {
		return fmt.Errorf("the lane launch at line %d: %q, want --lock %s, --wait %s and --hold %s", x.at+1, v.raw, lock, wait, hold)
	}
	if x.log == nil {
		return fmt.Errorf("the lane launch at line %d (%s) has no committed lane log", x.at+1, v.logName)
	}
	if x.log.sha7 != v.sha7 || x.log.lane != v.lane {
		return fmt.Errorf("the lane launch at line %d with the ticket %s has the log %s of another E or lane", x.at+1, v.ticket, x.log.name)
	}
	return nil
}

func (s *plpState) launchInvocations(lock, wait, hold string) error {
	h, _ := s.hist()
	n := 0
	for _, x := range s.launches {
		if err := plpCheckLaunch(x, plpEOf(h, x.h4), lock[len("--lock "):], wait[len("--wait "):], hold[len("--hold "):]); err != nil {
			return err
		}
		n++
		fmt.Printf("    launch at line %d: ticket %s under %q, log %s\n", x.at+1, x.inv.ticket, x.h4, x.log.name)
	}
	for _, l := range s.logs {
		if l.kind == "lanerun" && strings.Contains(l.suffix, "-inner") {
			continue
		}
		if !slices.ContainsFunc(s.launches, func(x *plpLaunch) bool { return x.log == l }) {
			return fmt.Errorf("the committed lane log %s has no lane launch quoted in the PR", l.name)
		}
	}
	if n == 0 {
		return errors.New("the PR quotes no lane launch on an E")
	}
	fmt.Printf("    %d lane launches, each under its E with its own ticket, %s, %s and %s; every committed lane log has its launch\n", n, lock, wait, hold)
	return nil
}

// plpCheckSessionLaunch is one quoted session launch: its ticket is its E's
// and its --log's, the test its --log names is the one step 5 runs, its hold
// is 30m for a BudgetEnv session and 45m for a coverage one, and its runner's
// worktree is at E.
func plpCheckSessionLaunch(x *plpSession, e *plpCommit) error {
	v := x.inv
	if e == nil {
		return fmt.Errorf("the session at line %d is under %q, no \"E <k>\" sub-heading of an E", x.at+1, x.h4)
	}
	if v.ticket == "" || v.sha7 != e.sha[:7] {
		return fmt.Errorf("the session at line %d under %q has the ticket %q, want %s-<lane>", x.at+1, x.h4, v.ticket, e.sha[:7])
	}
	m := plpSessLogR.FindStringSubmatch(v.logName)
	if m == nil || m[1] != v.lane || m[2] != v.sha7 {
		return fmt.Errorf("the session at line %d: --log %q is not lanerun-%s-%s-<Test>-<stamp>-session.txt of its ticket", x.at+1, v.logName, v.lane, v.sha7)
	}
	for _, l := range x.console {
		if mm := plpStep5RE.FindStringSubmatch(l); mm != nil && mm[1] != x.test {
			return fmt.Errorf("the session at line %d runs %s at step 5, its --log names %s", x.at+1, mm[1], x.test)
		}
	}
	want := "45m"
	if x.budget() {
		want = "30m"
	}
	if v.wait != "0s" || v.hold != want {
		return fmt.Errorf("the session at line %d of %s: --wait %q --hold %q, want --wait 0s --hold %s", x.at+1, x.test, v.wait, v.hold, want)
	}
	if x.launcherExit < 0 {
		return fmt.Errorf("the session at line %d has no \"launcher exit:\" line", x.at+1)
	}
	if x.head != "" && x.head != e.sha {
		return fmt.Errorf("the session at line %d ran in a worktree at %s, not E %s", x.at+1, x.head, e.sha)
	}
	if x.record != nil && (x.record.sha7 != v.sha7 || x.record.lane != v.lane) {
		return fmt.Errorf("the session at line %d with the ticket %s is of the record %s", x.at+1, v.ticket, x.record.name)
	}
	return nil
}

func (s *plpState) sessionLaunches() error {
	h, _ := s.hist()
	for _, x := range s.sessions {
		if x.mark == "session setup stop, not launched" {
			continue
		}
		if x.mark == "" || strings.HasPrefix(x.mark, "ambiguous") {
			return fmt.Errorf("the session at line %d has no single mark (%q)", x.at+1, x.mark)
		}
		if err := plpCheckSessionLaunch(x, plpEOf(h, x.h4)); err != nil {
			return err
		}
		v := x.inv
		fmt.Printf("    session at line %d: %s of %s, ticket %s, --hold %s\n", x.at+1, x.test, x.key(), v.ticket, v.hold)
		if len(x.log) > 0 && !plpSealedLines(x.log) && plpHas(x.log, "lanerun: exit") {
			return fmt.Errorf("the session at line %d quotes a lanerun log whose seal does not match", x.at+1)
		}
		ai, ei := -1, -1
		for i, l := range x.log {
			if strings.HasPrefix(l, "lanerun: acquired after") && ai < 0 {
				ai = i
			}
			if strings.HasPrefix(l, "lanerun: exit ") {
				ei = i
			}
		}
		if ai < 0 {
			continue
		}
		hold := "lanerun: hold " + strings.TrimSuffix(v.hold, "m") + "m0s"
		var mid []string
		stop := len(x.log)
		if ei > ai {
			stop = ei
		}
		for _, l := range x.log[ai+1 : stop] {
			if strings.HasPrefix(l, "lanerun: command ") {
				mid = append(mid, "command")
			} else if strings.HasPrefix(l, "lanerun: hold ") {
				mid = append(mid, l)
			}
		}
		full := []string{"command", hold}
		if ei > ai && !slices.Equal(mid, full) || ei < ai && !slices.Equal(mid, full[:min(len(mid), 2)]) {
			return fmt.Errorf("the session at line %d holds %q after acquiring, want lanerun: command then %q", x.at+1, mid, hold)
		}
		fmt.Printf("    session %s (line %d, %s): acquired, command then %s\n", x.started.Format(time.RFC3339), x.at+1, x.mark, hold)
	}
	fmt.Printf("    %d quoted sessions read\n", len(s.sessions))
	return nil
}

type plpRefusal struct {
	name  string
	exit  int
	lines []string
	at    time.Time
	sha7  string
	lane  string
	sess  *plpSession
	first string // the refused launch's --log path
	retry bool   // a P-64 (3) retry (-r1, or a --log under \r1\)
}

func (s *plpState) refusals() []plpRefusal {
	var rs []plpRefusal
	for _, l := range s.logs {
		if l.kind == "lockbusy" || l.kind == "lockturn" {
			r := plpRefusal{name: l.name, exit: l.exit(), lines: l.lines, at: l.at, sha7: l.sha7, lane: l.lane, retry: strings.Contains(l.suffix, "-r1")}
			for _, x := range s.launches {
				if x.log == l {
					r.first, r.retry = x.inv.log, r.retry || strings.Contains(x.inv.log, `\r1\`)
				}
			}
			rs = append(rs, r)
		}
	}
	for _, x := range s.sessions {
		if x.h3 == "Lock refusals (P-64)" {
			rs = append(rs, plpRefusal{name: x.inv.logName, exit: x.launcherExit, lines: x.log, at: x.started, sha7: x.inv.sha7, lane: x.inv.lane, sess: x, first: x.inv.log, retry: x.retry})
		}
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].at.Before(rs[j].at) })
	return rs
}

var (
	plpHeadRE    = regexp.MustCompile(`^lanerun: queue C:\\ProgramData\\dsh-lanes\\queue head \S+$`)
	plpTurnRE    = regexp.MustCompile(`^lanerun: turn of [0-9a-f]{7} (win|wsl) until (\S+)$`)
	plpTicketsRE = regexp.MustCompile(`^lanerun: queue [0-9a-f]{7}-(win|wsl) `)
)

func plpAny(ls []string, f func(string) bool) bool { return slices.ContainsFunc(ls, f) }

// plpOrdered: each predicate matches a line after the line the one before it
// matched.
func plpOrdered(ls []string, preds ...func(string) bool) bool {
	i := 0
	for _, p := range preds {
		j := slices.IndexFunc(ls[i:], p)
		if j < 0 {
			return false
		}
		i += j + 1
	}
	return true
}

func plpExitEvidence(r plpRefusal) error {
	for _, p := range []string{"lanerun: acquired after", "lanerun: command", "lanerun: hold"} {
		if plpHas(r.lines, p) {
			return fmt.Errorf("the refused try %s holds a %q line", r.name, p)
		}
	}
	head := plpAny(r.lines, plpHeadRE.MatchString)
	state := func(end string) func(string) bool {
		return func(l string) bool { return strings.HasPrefix(l, "lanerun: queue state ") && strings.HasSuffix(l, end) }
	}
	lock := func(l string) bool { return l == "lanerun: lock "+plpLock }
	ok := false
	// Each exit's lines in the order lanerun.go (162-236) and lanequeue.go
	// (420-421) write them.
	switch r.exit {
	case 121:
		ok = plpOrdered(r.lines, lock, plpHeadRE.MatchString, state(" lane lock busy"), func(l string) bool { return l == "lanerun: not acquired within 0s" })
	case 124:
		ok = plpOrdered(r.lines, lock, plpHeadRE.MatchString, state(" lane lock free"), plpTurnRE.MatchString, plpTicketsRE.MatchString)
	case 125:
		ok = !head && plpOrdered(r.lines, lock, func(l string) bool { return strings.HasPrefix(l, "lanerun: queue busy after ") })
	case 120:
		ok = plpHas(r.lines, "lanerun: lock error:")
	}
	if !ok {
		return fmt.Errorf("the refused try %s (exit %d) does not hold its exit's evidence: %q", r.name, r.exit, r.lines)
	}
	if !plpSealedLines(r.lines) {
		return fmt.Errorf("the refused try %s's seal does not match", r.name)
	}
	return nil
}

func (s *plpState) refusedEvidence() error {
	rs := s.refusals()
	for _, r := range rs {
		if err := plpExitEvidence(r); err != nil {
			return err
		}
		fmt.Printf("    %s: exit %d, its evidence held, no acquired/command/hold line\n", r.name, r.exit)
	}
	if len(rs) == 0 {
		return errors.New("no refused try of an E is read")
	}
	return nil
}

func (s *plpState) refusalMarks(block, mark, earlier string) error {
	for _, x := range s.sessions {
		if x.h3 == block && (x.mark != mark || x.acquired()) {
			return fmt.Errorf("the session at line %d in %q is marked %q (acquired %v), want %q", x.at+1, block, x.mark, x.acquired(), mark)
		}
		if x.acquired() && x.h3 != earlier {
			return fmt.Errorf("the acquired session at line %d is under %q, not %q", x.at+1, x.h3, earlier)
		}
	}
	return nil
}

// plpSupervisor reads a wsl- session's console (its log| lines aside) as
// P-121 (2) *The supervisor log, captured* prints it: the start check
// "sl 0"/"ts <n>", the supervisor log <sl> from "lanerun: command" to its
// "sha256:" line, then the tree-state check's output.
func plpSupervisor(console []string) (sl []string, treeState string, err error) {
	var c []string
	for _, l := range console {
		if !strings.HasPrefix(l, "log| ") {
			c = append(c, l)
		}
	}
	i := slices.Index(c, "sl 0")
	if i < 0 || i+1 >= len(c) || (c[i+1] != "ts 0" && c[i+1] != "ts 1") {
		return nil, "", errors.New("no start check \"sl 0\" then \"ts <n>\"")
	}
	j := i + 2
	if j >= len(c) || !strings.HasPrefix(c[j], "lanerun: command") {
		return nil, "", errors.New("no supervisor log, starting \"lanerun: command\", after the start check")
	}
	for k := j; k < len(c); k++ {
		if strings.HasPrefix(c[k], "sha256: ") {
			sl = c[j : k+1]
			if k+1 < len(c) {
				treeState = c[k+1]
			}
			return sl, treeState, nil
		}
	}
	return nil, "", errors.New("the supervisor log does not end in its \"sha256:\" line")
}

// plpCheck122 is P-121 (2)'s *122* evidence of a session marked
// "session interrupted (exit 122), no result".
func plpCheck122(x *plpSession) error {
	if x.launcherExit != 122 {
		return fmt.Errorf("launcher exit %d, want 122", x.launcherExit)
	}
	if x.inv.lane != "wsl" {
		d := "lanerun: killed at hold deadline " + strings.TrimSuffix(x.inv.hold, "m") + "m0s"
		if !slices.Contains(x.log, d) && !slices.Contains(x.log, "lanerun: killed on interrupt") {
			return fmt.Errorf("its lanerun log holds neither %q nor \"lanerun: killed on interrupt\"", d)
		}
		return nil
	}
	inner := "43m0s"
	if x.budget() {
		inner = "28m0s"
	}
	sl, ts, err := plpSupervisor(x.console)
	if err != nil {
		return err
	}
	if !plpSealedLines(sl) {
		return errors.New("its supervisor log's seal does not match")
	}
	var stops []string
	for _, l := range sl {
		if strings.HasPrefix(l, "lanerun: killed ") && !strings.HasPrefix(l, "lanerun: killed leftover") {
			stops = append(stops, l)
		}
		for _, bad := range []string{"lanerun: tree not emptied", "lanerun: tree-state error", "lanerun: killed leftover", "lanerun: sweep error"} {
			if strings.HasPrefix(l, bad) {
				return fmt.Errorf("its supervisor log holds %q", l)
			}
		}
		if strings.HasPrefix(l, "lanerun: exit ") {
			return fmt.Errorf("its supervisor log ends %q, no stop", l)
		}
	}
	allowed := []string{"lanerun: killed at hold deadline " + inner, "lanerun: killed at end of input", "lanerun: killed on interrupt"}
	if len(stops) != 1 || !slices.Contains(allowed, stops[0]) {
		return fmt.Errorf("its supervisor log's stop lines are %q, want one of %q", stops, allowed)
	}
	if ts != "0" {
		return fmt.Errorf("its tree-state check prints %q, want 0", ts)
	}
	outer122 := slices.Contains(x.log, "lanerun: exit 122")
	outerKill := !plpHas(x.log, "lanerun: exit ") && x.acquired()
	if !outer122 && !(outerKill && slices.Contains(x.console, "recovery wait: 0")) {
		return errors.New("its outer log has neither \"lanerun: exit 122\" nor an outer kill whose Recovery printed \"recovery wait: 0\"")
	}
	if slices.Contains(x.console, "recovery wait: 1") {
		return errors.New("its Recovery printed \"recovery wait: 1\" (123's terminal case)")
	}
	return nil
}

func (s *plpState) interruptedSessions() error {
	seen122, seenSetup := map[string]bool{}, map[string]bool{}
	n := 0
	for _, x := range s.sessions {
		key := x.key()
		end, hasEnd := x.end()
		switch x.mark {
		case "session interrupted (exit 122), no result":
			if seen122[key] {
				return fmt.Errorf("two sessions of %s are marked interrupted", key)
			}
			seen122[key] = true
			if err := plpCheck122(x); err != nil {
				return fmt.Errorf("the session at line %d is marked interrupted: %v", x.at+1, err)
			}
		case "session setup stop, no test ran", "session setup stop, not launched":
			if seenSetup[key] {
				return fmt.Errorf("two sessions of %s are marked as a setup stop", key)
			}
			seenSetup[key] = true
			if x.mark == "session setup stop, no test ran" && (!slices.Contains(x.log, "lanerun: exit "+strconv.Itoa(x.launcherExit)) || plpHas(x.console, "step 5:")) {
				return fmt.Errorf("the setup stop at line %d lacks lanerun: exit %d or holds a step 5: line", x.at+1, x.launcherExit)
			}
		default:
			continue
		}
		if !hasEnd || end.IsZero() {
			return fmt.Errorf("the session at line %d has no end line", x.at+1)
		}
		n++
	}
	fmt.Printf("    %d sessions marked interrupted or a setup stop\n", n)
	return nil
}

func (s *plpState) buildHashes(block string) error {
	from, to, err := s.pr().md.block(block)
	if err != nil {
		return err
	}
	text := strings.Join(s.pr().md.lines[from:to], "\n")
	n := 0
	for _, l := range s.logs {
		if (l.kind != "lanerun" || strings.Contains(l.suffix, "-inner")) && l.kind != "lockturn" {
			continue
		}
		v, ok := plpValue(l.lines, "lanerun: build ")
		if !ok {
			continue
		}
		if !strings.Contains(text, v) {
			return fmt.Errorf("%s's build %s is not named in %q", l.name, v, block)
		}
		n++
	}
	fmt.Printf("    %d build hashes named in %q\n", n, block)
	return nil
}

type plpSpan struct {
	what       string
	start, end time.Time
	hasEnd     bool
	sha7, lane string
}

func (s *plpState) inOrder() error {
	h, _ := s.hist()
	sha7s := h.eSha7s()
	var spans []plpSpan
	attempts := map[string]int{}
	for _, x := range s.launches {
		if sha7s[x.inv.sha7] == 0 || x.log == nil || x.log.kind != "lanerun" || !plpHas(x.log.lines, "lanerun: acquired after") {
			continue
		}
		attempts[x.inv.sha7+"-"+x.inv.lane]++
		spans = append(spans, plpSpan{"lane launch " + x.log.name, x.started, x.endedBy, x.hasEnded, x.inv.sha7, x.inv.lane})
	}
	for _, x := range s.sessions {
		if sha7s[x.inv.sha7] == 0 || !x.acquired() {
			continue
		}
		end, ok := x.end()
		spans = append(spans, plpSpan{"session " + x.inv.logName, x.started, end, ok, x.inv.sha7, x.inv.lane})
	}
	for k, n := range attempts {
		if n > 3 {
			return fmt.Errorf("%s has %d acquired lane launches, want at most three attempts", k, n)
		}
	}
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].start.Before(spans[j].start) })
	for i, sp := range spans {
		if !sp.hasEnd {
			return fmt.Errorf("the acquired %s has no end line", sp.what)
		}
		if i > 0 && !sp.start.After(spans[i-1].end) {
			return fmt.Errorf("the %s started %s, not after the end %s of the %s before it", sp.what, sp.start.Format(time.RFC3339), spans[i-1].end.Format(time.RFC3339), spans[i-1].what)
		}
		fmt.Printf("    %s: %s to %s\n", sp.what, sp.start.Format(time.RFC3339), sp.end.Format(time.RFC3339))
	}
	// The first WSL launch on an E starts after the Windows run on that E ended.
	for sha7 := range sha7s {
		var winEnd time.Time
		for _, sp := range spans {
			if sp.sha7 != sha7 {
				continue
			}
			if sp.lane == "win" && sp.end.After(winEnd) {
				winEnd = sp.end
			}
			if sp.lane == "wsl" && !sp.start.After(winEnd) {
				return fmt.Errorf("the WSL %s on %s starts before the Windows run on it ended", sp.what, sha7)
			}
		}
	}
	if len(spans) == 0 {
		return errors.New("no acquired launch or session on an E is quoted")
	}
	return nil
}

// plpRun is one lane launch on an E for the retry order: refused, or acquired
// with its outcome and the end line that settles it.
type plpRun struct {
	name, lane string
	at         time.Time
	refused    bool
	outcome    string // interrupted, qualifying, budget-pending, covered, open or gap
	settled    time.Time
}

// plpNextLane is the lane the *Covered-attempt sessions on E* step's retry
// order names next, or "" when it names none: Windows first; then (1) WSL
// attempt 1 once the latest Windows run is qualifying, budget-pending or a
// covered attempt; (2) the next Windows attempt when Windows is pending; (3)
// the next WSL attempt when WSL is pending.
func plpNextLane(attempts map[string]int, latest map[string]string) string {
	done := func(l string) bool { return latest[l] == "qualifying" || (l == "win" && latest[l] == "budget-pending") }
	pending := func(l string) bool {
		return !done(l) && attempts[l] > 0 && attempts[l] < 3 && (latest[l] == "interrupted" || latest[l] == "covered")
	}
	switch w := latest["win"]; {
	case attempts["win"] == 0:
		return "win"
	case attempts["wsl"] == 0 && (w == "qualifying" || w == "budget-pending" || w == "covered"):
		return "wsl"
	case pending("win"):
		return "win"
	case pending("wsl"):
		return "wsl"
	}
	return ""
}

// plpRetryOrder checks that every lane launch on one E is the one the retry
// order names at its start, after the run before it settled, with at most
// three attempts a lane and none after the E ended in a plan gap.
func plpRetryOrder(runs []plpRun) (ended time.Time, err error) {
	attempts, latest := map[string]int{}, map[string]string{}
	var settled time.Time
	prev := ""
	for _, r := range runs {
		if !ended.IsZero() {
			return ended, fmt.Errorf("%s starts after the E ended at %s (%s)", r.name, prev, ended.Format(time.RFC3339))
		}
		want := plpNextLane(attempts, latest)
		if want == "" {
			return ended, fmt.Errorf("%s starts though the retry order names no lane (attempts %v, latest %v)", r.name, attempts, latest)
		}
		if r.lane != want {
			return ended, fmt.Errorf("%s is a %s launch; the retry order names %s (attempts %v, latest %v)", r.name, r.lane, want, attempts, latest)
		}
		if !settled.IsZero() && !r.at.After(settled) {
			return ended, fmt.Errorf("%s starts %s, not after %s settled at %s", r.name, r.at.Format(time.RFC3339), prev, settled.Format(time.RFC3339))
		}
		if r.refused {
			continue
		}
		attempts[r.lane]++
		if attempts[r.lane] > 3 {
			return ended, fmt.Errorf("%s is %s attempt %d on the E, at most three", r.name, r.lane, attempts[r.lane])
		}
		latest[r.lane], settled, prev = r.outcome, r.settled, r.name
		if r.outcome == "gap" {
			ended = r.settled
		}
	}
	return ended, nil
}

var plpFailedRE = regexp.MustCompile(`^harness-gate: --keep-going: ran \d+ of \d+ gates, failed \d+: (.+)$`)

// plpSessionPassed is P-132 (4) (e) *Results*' pass.
func plpSessionPassed(x *plpSession) bool {
	if x.launcherExit != 0 || !slices.Contains(x.log, "lanerun: exit 0") {
		return false
	}
	if x.inv.lane == "wsl" && !x.hasCleanup {
		return false
	}
	i := slices.IndexFunc(x.console, func(l string) bool { return strings.HasPrefix(l, "step 5: ") })
	if i < 0 {
		return false
	}
	out := x.console[i+1:]
	if plpAny(out, func(l string) bool { return strings.HasPrefix(l, "FAIL") }) {
		return false
	}
	if x.budget() {
		return plpAny(out, func(l string) bool { return strings.HasPrefix(l, "ok ") || strings.HasPrefix(l, "ok\t") })
	}
	n := 0
	for _, l := range out {
		if strings.HasPrefix(l, "--- PASS: ") {
			n++
		}
	}
	return n == 3 && slices.Contains(out, "PASS")
}

// outcome decides an acquired lane run of attempt n by P-88 (4): (a) an
// interruption, (b) qualifying, a budget-pending final record (P-153 (2)
// (iii)), (c) a covered attempt once its sessions have all passed, or (d)
// (and a failed session, P-149) a plan gap that ends the E.
func (s *plpState) outcome(x *plpLaunch, n int) (string, time.Time, error) {
	if x.log.interrupted {
		return "interrupted", x.endedBy, nil
	}
	r := s.recordAt(x.log)
	if r == nil {
		return "", time.Time{}, fmt.Errorf("the acquired run %s has no record", x.log.name)
	}
	var failed []string
	for _, l := range r.output {
		if m := plpFailedRE.FindStringSubmatch(l); m != nil {
			failed = strings.Fields(m[1])
		}
	}
	md := s.pr().md
	names := func(block string) bool {
		from, to, err := md.block(block)
		return err == nil && strings.Contains(strings.Join(md.lines[from:to], "\n"), r.name)
	}
	within := func(set ...string) bool {
		return !slices.ContainsFunc(failed, func(g string) bool { return !slices.Contains(set, g) })
	}
	switch {
	case len(failed) == 0 && r.exit == "0":
		return "qualifying", x.endedBy, nil
	case len(failed) > 0 && within("test") && names("Accepted failures (P-45)"):
		return "qualifying", x.endedBy, nil
	case r.lane == "win" && slices.Contains(failed, "budget") && within("budget", "test") && names("Pending budget (P-153)"):
		return "budget-pending", x.endedBy, nil
	case len(failed) == 0 || n >= 3 || !within("test", "budget", "coverage"):
		return "gap", x.endedBy, nil
	}
	end, out := x.endedBy, "open"
	ys := slices.Clone(s.sessions)
	sort.SliceStable(ys, func(i, j int) bool { return ys[i].started.Before(ys[j].started) })
	for _, y := range ys {
		if y.record != r || y.mark == "session refused" {
			continue
		}
		e, _ := y.end()
		if e.IsZero() {
			e = y.started
		}
		switch {
		case y.mark == "session" && plpSessionPassed(y):
			end, out = e, "covered"
		case y.mark == "session interrupted (exit 122), no result" || strings.HasPrefix(y.mark, "session setup stop"):
			end, out = e, "open"
		default:
			return "gap", e, nil
		}
	}
	return out, end, nil
}

func (s *plpState) retryOrder() error {
	h, _ := s.hist()
	for k, e := range h.es {
		var runs []plpRun
		var ls []*plpLaunch
		for _, x := range s.launches {
			if x.inv.sha7 == e.sha[:7] {
				ls = append(ls, x)
			}
		}
		sort.SliceStable(ls, func(i, j int) bool { return ls[i].started.Before(ls[j].started) })
		n := map[string]int{}
		for _, x := range ls {
			r := plpRun{name: x.log.name, lane: x.inv.lane, at: x.started, refused: x.log.kind != "lanerun"}
			if !r.refused {
				n[r.lane]++
				var err error
				if r.outcome, r.settled, err = s.outcome(x, n[r.lane]); err != nil {
					return err
				}
				if r.settled.IsZero() {
					return fmt.Errorf("the acquired run %s has no end line", r.name)
				}
			}
			runs = append(runs, r)
			fmt.Printf("    E %d: %s %s at %s: refused %v, outcome %q, settled %s\n", k+1, r.lane, r.name, r.at.Format(time.RFC3339), r.refused, r.outcome, r.settled.Format(time.RFC3339))
		}
		ended, err := plpRetryOrder(runs)
		if err != nil {
			return fmt.Errorf("E %d: %v", k+1, err)
		}
		for _, y := range s.sessions {
			if y.inv.sha7 != e.sha[:7] {
				continue
			}
			if !ended.IsZero() && y.started.After(ended) {
				return fmt.Errorf("E %d: the session at line %d starts after the E ended at %s", k+1, y.at+1, ended.Format(time.RFC3339))
			}
			if y.mark != "session refused" && y.record == nil {
				return fmt.Errorf("E %d: the session at line %d follows no acquired run of its lane", k+1, y.at+1)
			}
		}
		fmt.Printf("    E %d: %d lane launches in the retry order; ended %v\n", k+1, len(runs), !ended.IsZero())
	}
	return nil
}

type plpRow struct {
	cells []string
	line  int
}

func (s *plpState) refusalRows(from, to int) []plpRow {
	md := s.pr().md
	var rows []plpRow
	for i := from; i < to; i++ {
		l := md.lines[i]
		if md.inFence[i] || !strings.HasPrefix(l, "| ") {
			continue
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(l), "|"), "|"), "|")
		for j := range cells {
			cells[j] = strings.TrimSpace(cells[j])
		}
		if len(cells) >= 10 && cells[0] != "" && cells[0][0] >= '0' && cells[0][0] <= '9' {
			rows = append(rows, plpRow{cells, i})
		}
	}
	return rows
}

var plpHolderRE = regexp.MustCompile("^\\d+ \\(ticket `([0-9a-f]{7})-(win|wsl)`\\)")

func (s *plpState) refusalsListed() error {
	h, _ := s.hist()
	md := s.pr().md
	from, to, err := md.block("Lock refusals (P-64)")
	if err != nil {
		return err
	}
	rs := s.refusals()
	for k, e := range h.es {
		sha7 := e.sha[:7]
		var mine []plpRefusal
		for _, r := range rs {
			if r.sha7 == sha7 {
				mine = append(mine, r)
			}
		}
		sf, st, ok := md.sub(from, to, "E "+strconv.Itoa(k+1))
		if !ok {
			if len(mine) == 0 {
				continue
			}
			return fmt.Errorf("the Lock refusals block has no \"E %d\" sub-heading for its %d refusals", k+1, len(mine))
		}
		rows := s.refusalRows(sf, st)
		if len(rows) != len(mine) {
			return fmt.Errorf("E %d: the block lists %d refusals, %d were read", k+1, len(rows), len(mine))
		}
		held := 0
		var counted []time.Time
		var heldAt []time.Time
		isCounted := map[string]bool{}
		for _, r := range mine {
			var row *plpRow
			for i := range rows {
				c := rows[i].cells[1]
				if (r.sess == nil && strings.Contains(c, "`runs/"+r.name+"`")) || (r.sess != nil && strings.Contains(c, "not committed") && strings.Contains(c, r.name)) {
					row = &rows[i]
				}
			}
			if row == nil {
				return fmt.Errorf("E %d: the refusal %s is not listed", k+1, r.name)
			}
			if !strings.HasPrefix(row.cells[2], strconv.Itoa(r.exit)) {
				return fmt.Errorf("E %d: %s is listed with exit %q, want %d", k+1, r.name, row.cells[2], r.exit)
			}
			kind := row.cells[len(row.cells)-1]
			if kind == "" {
				return fmt.Errorf("E %d: %s is listed with no case", k+1, r.name)
			}
			hm := plpHolderRE.FindStringSubmatch(row.cells[4])
			own := hm != nil && hm[1] == sha7
			found := strings.HasPrefix(row.cells[3], "holder found")
			isHeld := strings.Contains(kind, "held") && strings.Contains(kind, "declared") && !strings.Contains(kind, "undeclared") && hm != nil && found
			if isHeld && !own {
				held++
				heldAt = append(heldAt, r.at)
			}
			if !own && (isHeld || (r.exit == 124 && strings.Contains(kind, "undeclared")) || strings.HasSuffix(r.name, "-busy.txt")) {
				counted = append(counted, r.at)
				isCounted[r.name] = true
			}
			if r.exit == 121 && !found && !r.retry {
				next, err := plpImmediateRetry(s.triesOf(sha7), r.name)
				if err != nil {
					return fmt.Errorf("E %d: %v", k+1, err)
				}
				if err := plpRetryLink(md.text(sf, st), r, next.name); err != nil {
					return fmt.Errorf("E %d: %v", k+1, err)
				}
			}
			fmt.Printf("    E %d: %s, exit %d, %s\n", k+1, r.name, r.exit, kind)
		}
		if held > 6 {
			return fmt.Errorf("E %d has %d held refusals, want at most six", k+1, held)
		}
		t := plpStop(counted, heldAt)
		if !t.IsZero() {
			var tNames []string
			for _, r := range mine {
				if r.at.Equal(t) && isCounted[r.name] {
					tNames = append(tNames, r.name)
				} else if r.sess == nil && r.at.After(t.Truncate(time.Minute)) {
					return fmt.Errorf("E %d: the refusal log %s is stamped after P-64 (4)'s stop at %s", k+1, r.name, t)
				}
			}
			if len(tNames) != 1 {
				return fmt.Errorf("E %d: P-64 (4)'s stop at %s is no one refusal (%q)", k+1, t, tNames)
			}
			if err := plpAfterStop(s.triesOf(sha7), tNames[0]); err != nil {
				return fmt.Errorf("E %d: %v", k+1, err)
			}
			if !plpGapNamed(md.text(0, len(md.lines)), tNames[0]) {
				return fmt.Errorf("E %d reaches P-64 (4)'s stop at %s and no line of the PR names its plan gap with the log stamped then (%s)", k+1, t.Format(time.RFC3339), tNames[0])
			}
		}
		fmt.Printf("    E %d: %d refusals, %d held (at most six), %d counted, P-64 (4) stop %v\n", k+1, len(mine), held, len(counted), !t.IsZero())
	}
	return nil
}

// plpStop is P-64 (4)'s stopping stamp T of one E from its counted refusals
// and its held ones, in stamp order: the earlier of the sixth held refusal and
// the first counted refusal stamped more than 1440 minutes after the first.
func plpStop(counted, held []time.Time) time.Time {
	var t time.Time
	if len(counted) > 0 {
		for _, c := range counted {
			if c.After(counted[0].Add(1440 * time.Minute)) {
				t = c
				break
			}
		}
	}
	if len(held) >= 6 && (t.IsZero() || held[5].Before(t)) {
		t = held[5]
	}
	return t
}

// plpTry is one try on an E, a lane launch or a session launch, for P-64 (3).
type plpTry struct {
	name, group string // group: the lane, or the session's record and test
	at          time.Time
	retry       bool
}

func (s *plpState) triesOf(sha7 string) []plpTry {
	var ts []plpTry
	for _, x := range s.launches {
		if x.inv.sha7 == sha7 && x.log != nil {
			ts = append(ts, plpTry{x.log.name, x.inv.lane, x.started, strings.Contains(x.log.suffix, "-r1") || strings.Contains(x.inv.log, `\r1\`)})
		}
	}
	for _, x := range s.sessions {
		if x.inv.sha7 == sha7 {
			ts = append(ts, plpTry{x.inv.logName, x.key(), x.started, x.retry})
		}
	}
	sort.SliceStable(ts, func(i, j int) bool { return ts[i].at.Before(ts[j].at) })
	return ts
}

// plpImmediateRetry: the try right after a holderless 121 that is not itself
// a retry is its one retry (P-64 (3)), of the same lane or session.
func plpImmediateRetry(tries []plpTry, name string) (plpTry, error) {
	i := slices.IndexFunc(tries, func(t plpTry) bool { return t.name == name })
	if i < 0 {
		return plpTry{}, fmt.Errorf("the holderless 121 %s is no quoted try", name)
	}
	if i+1 >= len(tries) {
		return plpTry{}, fmt.Errorf("the holderless 121 %s is not followed by its immediate retry", name)
	}
	n := tries[i+1]
	if !n.retry || n.group != tries[i].group {
		return plpTry{}, fmt.Errorf("the try after the holderless 121 %s is %s (%s, retry %v), not its -r1 retry of %s", name, n.name, n.group, n.retry, tries[i].group)
	}
	return n, nil
}

// plpFirstLog is P-64 (5)'s <first log> of a refusal: a lane refusal's
// committed file name, or a refused session's quoted --log path.
func plpFirstLog(r plpRefusal) string {
	if r.sess != nil {
		return r.first
	}
	return r.name
}

// plpRetryLink: the block's entry for the retry (a line naming the retry)
// holds "retry of <first log>" (P-64 (5)).
func plpRetryLink(lines []string, r plpRefusal, retry string) error {
	want := "retry of " + plpFirstLog(r)
	for _, l := range lines {
		l = strings.ReplaceAll(l, "`", "")
		if strings.Contains(l, retry) && (strings.Contains(l, want+";") || strings.HasSuffix(strings.TrimRight(l, " |."), want) || strings.Contains(l, want+" |")) {
			return nil
		}
	}
	return fmt.Errorf("no entry of the retry %s of the holderless 121 %s holds %q", retry, r.name, want)
}

// plpAfterStop: the try stamped T is the last try of its E, by the
// second-precision start of every lane launch and session (P-64 (4)).
func plpAfterStop(tries []plpTry, tName string) error {
	i := slices.IndexFunc(tries, func(t plpTry) bool { return t.name == tName })
	if i < 0 {
		return fmt.Errorf("P-64 (4)'s stopping refusal %s is no quoted try", tName)
	}
	for j, t := range tries {
		if j != i && !t.at.Before(tries[i].at) {
			return fmt.Errorf("%s starts %s, not before P-64 (4)'s stopping try %s at %s", t.name, t.at.Format(time.RFC3339), tName, tries[i].at.Format(time.RFC3339))
		}
	}
	return nil
}

// plpLineHolds: some line holds every one of the parts.
func plpLineHolds(lines []string, parts ...string) bool {
	return slices.ContainsFunc(lines, func(l string) bool {
		return !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(l, p) })
	})
}

// plpGapNamed: one line declares P-64 (4)'s plan gap with the log stamped T.
func plpGapNamed(lines []string, name string) bool {
	low := make([]string, len(lines))
	for i, l := range lines {
		low[i] = strings.ToLower(l)
	}
	return plpLineHolds(low, "p-64 (4)", "plan gap", strings.ToLower(name))
}

func (s *plpState) busyAndTurn() error {
	byLane := map[string][]plpRefusal{}
	for _, r := range s.refusals() {
		if r.sess == nil {
			byLane[r.sha7+"-"+r.lane] = append(byLane[r.sha7+"-"+r.lane], r)
		}
	}
	for k, rs := range byLane {
		for i := 1; i < len(rs); i++ {
			if strings.HasSuffix(rs[i].name, "-busy.txt") && strings.HasSuffix(rs[i-1].name, "-busy.txt") {
				return fmt.Errorf("%s: %s and %s are consecutive -busy logs", k, rs[i-1].name, rs[i].name)
			}
		}
	}
	n := 0
	for _, l := range s.logs {
		if l.kind != "lockturn" || l.exit() != 124 {
			continue
		}
		var until time.Time
		for _, x := range l.lines {
			if m := plpTurnRE.FindStringSubmatch(x); m != nil {
				t, err := time.Parse(time.RFC3339Nano, m[2])
				if err != nil {
					return fmt.Errorf("%s: turn window end %q: %v", l.name, m[2], err)
				}
				until = t
			}
		}
		if until.IsZero() {
			return fmt.Errorf("%s names no turn window end", l.name)
		}
		if l.at.Sub(until) > 60*time.Second {
			return fmt.Errorf("%s is stamped %s, more than 60 s after its window end %s", l.name, l.stamp, until.Format(time.RFC3339Nano))
		}
		n++
		fmt.Printf("    %s: stamped %s, window end %s\n", l.name, l.stamp, until.Format(time.RFC3339Nano))
	}
	fmt.Printf("    no consecutive -busy logs; %d exit-124 turn logs within 60 s of their window end\n", n)
	return nil
}

func (s *plpState) noForeignSha7() error {
	h, _ := s.hist()
	sha7s := h.eSha7s()
	out, err := plpGit("diff", "--name-only", s.pr().b, s.pr().h)
	if err != nil {
		return err
	}
	n := 0
	for _, p := range plpLines(out) {
		if d := path.Dir(p) + "/"; d != plpRuns && d != plpIntr {
			continue
		}
		sha7 := ""
		if m := plpRecordRE.FindStringSubmatch(path.Base(p)); m != nil {
			sha7 = m[2]
		} else if m := plpLaneLogRE.FindStringSubmatch(path.Base(p)); m != nil {
			sha7 = m[3]
		} else {
			continue
		}
		if sha7s[sha7] == 0 {
			return fmt.Errorf("%s names %s, not the sha7 of an E of this stage", p, sha7)
		}
		n++
	}
	fmt.Printf("    %d lane files in b..h, each naming an E\n", n)
	return nil
}

func (s *plpState) nothingAfter(frag, ended string) error {
	t, err := time.Parse(time.RFC3339, ended)
	if err != nil {
		return err
	}
	h, _ := s.hist()
	e3 := h.es[2].sha[:7]
	if frag != "-"+e3+"-" {
		return fmt.Errorf("the step names %q, want -%s-", frag, e3)
	}
	var rec *plpRecord
	for _, r := range s.records {
		if r.sha7 == e3 {
			rec = r
		}
	}
	if rec == nil || rec.ended != ended {
		return fmt.Errorf("E 3's record ends %v, want %s", rec, ended)
	}
	for _, x := range s.launches {
		if x.inv.sha7 == e3 && x.started.After(t) {
			return fmt.Errorf("the launch of E 3 at line %d started %s, after %s", x.at+1, x.started.Format(time.RFC3339), ended)
		}
	}
	for _, x := range s.sessions {
		if x.inv.sha7 == e3 && x.started.After(t) {
			return fmt.Errorf("the session of E 3 at line %d started after %s", x.at+1, ended)
		}
	}
	for _, l := range s.logs {
		if (l.kind == "lockbusy" || l.kind == "lockturn") && strings.Contains(l.name, frag) && l.at.After(t) {
			return fmt.Errorf("%s is stamped after %s", l.name, ended)
		}
	}
	return nil
}

// Scenario 4: E 1 ends unaccepted and the final E holds the budget repair.

func (s *plpState) e1AndRecord(e1, rc string) error {
	h, err := s.hist()
	if err != nil {
		return err
	}
	if len(h.es) == 0 || h.es[0].sha != e1 {
		return fmt.Errorf("E 1 of b..h is not %s", e1)
	}
	full, err := plpGit("rev-parse", "--verify", rc+"^{commit}")
	if err != nil {
		return err
	}
	s.e1, s.recordCommit = e1, strings.TrimSpace(full)
	if !slices.ContainsFunc(h.commits, func(c *plpCommit) bool { return c.sha == s.recordCommit }) {
		return fmt.Errorf("the record commit %s is not a first-parent commit of b..h", rc)
	}
	return nil
}

func (s *plpState) squashOf(name, head string) error {
	out, code, err := plpGh("pr", "list", "--state", "merged", "--head", head, "--json", "number,mergeCommit")
	if err != nil || code != 0 {
		return fmt.Errorf("gh pr list --head %s: exit %d %v: %s", head, code, err, plpCut(out, 300))
	}
	var prs []struct {
		Number      int `json:"number"`
		MergeCommit struct {
			Oid string `json:"oid"`
		} `json:"mergeCommit"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return err
	}
	if len(prs) != 1 || prs[0].MergeCommit.Oid == "" {
		return fmt.Errorf("%d merged PRs have the head %s, want one", len(prs), head)
	}
	if name == "S16" {
		s.s16 = prs[0].MergeCommit.Oid
	} else {
		s.s18 = prs[0].MergeCommit.Oid
	}
	fmt.Printf("    %s = %s (#%d)\n", name, prs[0].MergeCommit.Oid, prs[0].Number)
	return nil
}

func (s *plpState) e1Diffs(a, b, c, p1, p2 string) error {
	if a != b || !strings.HasPrefix(s.recordCommit, a) || c != a {
		return fmt.Errorf("the step names %s, %s and %s, want the record commit", a, b, c)
	}
	out, err := plpGit("diff", "--name-status", s.recordCommit+"~1", s.recordCommit)
	if err != nil {
		return err
	}
	s.diff1 = plpNameStatus(out)
	if s.diff2, err = plpGit("diff", s.recordCommit, s.pr().h, "--", p1, p2); err != nil {
		return err
	}
	s.carrying = map[string][]string{"p1": {p1}, "p2": {p2}}
	return nil
}

func (s *plpState) e1Ancestors() error {
	h, _ := s.hist()
	if s.ancestorExit == nil {
		s.ancestorExit = map[string]int{}
	}
	for _, x := range [][2]string{{"S16", s.s16}, {"S18", s.s18}} {
		code, err := plpAncestor(x[1], h.finalE().sha)
		if err != nil {
			return err
		}
		s.ancestorExit[x[0]] = code
		fmt.Printf("    git merge-base --is-ancestor %s %s: exit %d\n", x[0], h.finalE().sha[:8], code)
	}
	return nil
}

func (s *plpState) carryingListed(a, b string) error {
	out, err := plpGit("diff", "--name-only", s.pr().b, s.pr().h)
	if err != nil {
		return err
	}
	for _, p := range plpLines(out) {
		if d := path.Dir(p) + "/"; d != plpRuns && d != plpIntr {
			continue
		}
		for _, f := range []string{a, b} {
			if strings.Contains(path.Base(p), f) {
				s.carrying[f] = append(s.carrying[f], p)
			}
		}
	}
	fmt.Printf("    %s: %d files; %s: %d files\n", a, len(s.carrying[a]), b, len(s.carrying[b]))
	return nil
}

func (s *plpState) firstDiffs() error {
	want := []string{s.carrying["p1"][0], s.carrying["p2"][0]}
	var got []string
	for _, e := range s.diff1 {
		if e.status != "A" {
			return fmt.Errorf("the record commit lists %s %v, want only A", e.status, e.paths)
		}
		got = append(got, e.paths...)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("the record commit adds %v, want exactly %v", got, want)
	}
	if s.diff2 != "" {
		return fmt.Errorf("the two files changed after the record commit:\n%s", plpCut(s.diff2, 600))
	}
	return nil
}

func (s *plpState) e1Files(a, x, y, z string) error {
	want := []string{path.Base(s.carrying["p1"][0]), path.Base(s.carrying["p2"][0]), x, y, z}
	var got []string
	limit, _ := plpStamp("20261220T1730Z")
	for _, p := range s.carrying[a] {
		got = append(got, path.Base(p))
		if strings.Contains(path.Base(p), "wsl-") {
			return fmt.Errorf("E 1 has the WSL file %s", p)
		}
		if m := regexp.MustCompile(`-(\d{8}T\d{4}Z)`).FindStringSubmatch(path.Base(p)); m == nil {
			return fmt.Errorf("%s carries no stamp", p)
		} else if t, _ := plpStamp(m[1]); t.After(limit) {
			return fmt.Errorf("%s is stamped after the 1730Z session", p)
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("the files carrying %s are %v, want %v", a, got, want)
	}
	return nil
}

func (s *plpState) e1FinalE3() error {
	h, _ := s.hist()
	if len(h.es) != 3 || h.finalE() != h.es[2] {
		return fmt.Errorf("the final E is E %d, want E 3", len(h.es))
	}
	for _, n := range []string{"S16", "S18"} {
		if s.ancestorExit[n] != 0 {
			return fmt.Errorf("%s is not an ancestor of E 3 (exit %d)", n, s.ancestorExit[n])
		}
	}
	return nil
}

func (s *plpState) e2File(frag, name, block, sub, line string) error {
	if len(s.carrying[frag]) != 1 || path.Base(s.carrying[frag][0]) != name {
		return fmt.Errorf("the files carrying %s are %v, want %s alone", frag, s.carrying[frag], name)
	}
	md := s.pr().md
	from, to, err := md.block(block)
	if err != nil {
		return err
	}
	sf, st, ok := md.sub(from, to, sub)
	if !ok {
		return fmt.Errorf("the %q block has no sub-heading %q", block, sub)
	}
	if !slices.Contains(md.text(sf, st), line) {
		return fmt.Errorf("the %q sub-heading holds no line %q", sub, line)
	}
	if !strings.Contains(strings.Join(md.lines[sf:st], "\n"), name) {
		return fmt.Errorf("the %q sub-heading does not name %s", sub, name)
	}
	return nil
}

func (s *plpState) e1Session(block, sub, mark, started, ticket, wait, hold, exit, line string) error {
	md := s.pr().md
	from, to, err := md.block(block)
	if err != nil {
		return err
	}
	sf, st, ok := md.sub(from, to, sub)
	if !ok {
		return fmt.Errorf("the %q block has no sub-heading %q", block, sub)
	}
	if s.sessions == nil {
		if _, s.sessions, err = plpQuoted(md); err != nil {
			return err
		}
	}
	var x *plpSession
	for _, c := range s.sessions {
		if c.at > sf && c.close < st && slices.Contains(c.console, started) {
			x = c
		}
	}
	switch {
	case x == nil:
		return fmt.Errorf("the %q sub-heading quotes no session with %q", sub, started)
	case x.mark != mark:
		return fmt.Errorf("the 1730Z session is marked %q, want %q", x.mark, mark)
	case !strings.Contains(x.inv.logName, "-20261220T1730Z-"):
		return fmt.Errorf("the session's --log %q is not the 1730Z session", x.inv.logName)
	case x.inv.ticket != strings.TrimPrefix(ticket, "--ticket ") || "--wait "+x.inv.wait != wait || "--hold "+x.inv.hold != hold:
		return fmt.Errorf("the session's invocation %q does not hold %s, %s and %s", x.inv.raw, ticket, wait, hold)
	case !slices.Contains(x.console, exit):
		return fmt.Errorf("the session quotes no %q line", exit)
	case !x.hasRet || !plpSealedLines(x.log) || !plpHas(x.log, "lanerun: exit "):
		return errors.New("the 1730Z session is not quoted whole: no launcher returned: line or no sealed lanerun log")
	case !slices.Contains(md.text(sf, st), line):
		return fmt.Errorf("the %q sub-heading holds no line %q", sub, line)
	}
	fmt.Printf("    1730Z session at line %d: %s, %d console lines, sealed lanerun log of %d lines\n", x.at+1, x.mark, len(x.console), len(x.log))
	return nil
}

func (s *plpState) noAcceptedE1(block string) error {
	from, to, err := s.pr().md.block(block)
	if err != nil {
		return err
	}
	for _, l := range s.pr().md.lines[from+1 : to] {
		if strings.Contains(l, s.e1[:7]) || regexp.MustCompile(`\bE 1\b`).MatchString(l) {
			return fmt.Errorf("the %q block names E 1: %q", block, l)
		}
	}
	return nil
}

var plpTmpRE = regexp.MustCompile(`\b(TMP|TEMP|TMPDIR)=\[([^\]]*)\]`)

func (s *plpState) budgetTmp(under, mark string) error {
	h, _ := s.hist()
	later := map[string]bool{}
	for _, e := range h.es[1:] {
		later[e.sha[:7]] = true
	}
	judged := 0
	for _, x := range s.sessions {
		ok, err := plpCheckBudgetTmp(x, later, under, mark)
		if err != nil {
			return err
		}
		if ok {
			judged++
		}
	}
	fmt.Printf("    %d BudgetEnv sessions of E 2 or E 3 reached step 3 (each under its worktree's .budget-tmp-)\n", judged)
	return nil
}

// plpCheckBudgetTmp judges one quoted session for the budgetTmp step: a
// session of a wsl- record must not name mark in a "step 3:" line, and a
// BudgetEnv session of a win- record of a later E (E 2 or E 3) that reached
// step 3 must put TMP, TEMP and TMPDIR under its worktree root + under.
// Coverage sessions (45m) are not BudgetEnv sessions and are not judged.
// judged reports whether the session was one the TMP rule applies to.
func plpCheckBudgetTmp(x *plpSession, later map[string]bool, under, mark string) (judged bool, err error) {
	for _, l := range x.step3 {
		if x.inv.lane == "wsl" && strings.Contains(l, mark) {
			return false, fmt.Errorf("the WSL session at line %d names %s in %q", x.at+1, mark, l)
		}
	}
	if x.inv.lane != "win" || !x.budget() || !later[x.inv.sha7] || len(x.step3) == 0 {
		return false, nil
	}
	if x.root == "" {
		return false, fmt.Errorf("the session at line %d names no worktree root", x.at+1)
	}
	got := map[string]string{}
	for _, m := range plpTmpRE.FindAllStringSubmatch(x.step3[0], -1) {
		got[m[1]] = m[2]
	}
	for _, v := range []string{"TMP", "TEMP", "TMPDIR"} {
		if !strings.HasPrefix(got[v], x.root+under) {
			return false, fmt.Errorf("the session at line %d: %s=[%s], want under %s%s", x.at+1, v, got[v], x.root, under)
		}
	}
	return true, nil
}

// Step trace.

// plpKW is each scenario's step keywords in feature order, the Background's
// first: godog's pickle steps carry no keyword.
var plpKW map[string][]string

func plpKeywords() (map[string][]string, error) { return plpKeywordsOf(plpFeature) }

func plpKeywordsOf(feature string) (map[string][]string, error) {
	f, err := os.Open(feature)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string][]string{}
	var bg []string
	cur, inBG := "", false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(t, "Background:") {
			inBG = true
			continue
		}
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur, inBG = strings.TrimSpace(n), false
			m[cur] = slices.Clone(bg)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if strings.HasPrefix(t, k) {
				if inBG {
					bg = append(bg, strings.TrimSpace(k))
				} else if cur != "" {
					m[cur] = append(m[cur], strings.TrimSpace(k))
				}
			}
		}
	}
	return m, sc.Err()
}

type plpTraced struct {
	id, text string
	done     bool
}

// plpTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every step was traced
// in order and ended "-> done.".
type plpTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []plpTraced
	start   time.Time
	failed  bool
}

func plpSecs(d float64) string { return strconv.FormatFloat(d, 'f', 3, 64) + "s" }

func (tr *plpTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = plpTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(plpKW[tr.name]) {
			kw = plpKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, plpTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", st.Text, plpSecs(d))
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%s)\n", strings.SplitN(err.Error(), "\n", 2)[0], plpSecs(d))
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%s)\n", plpSecs(d))
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%s)\n", status, plpSecs(d))
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := plpKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_harness_pin_lane_proof_recovery_harness_pin_lane_proof_on_main(ctx *godog.ScenarioContext) {
	s := &plpState{}
	(&plpTrace{}).register(ctx)
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = plpState{}
		return c, nil
	})

	// Background.
	ctx.Step(`^git is on PATH and this clone has full history$`, s.gitPreflight)
	ctx.Step(`^gh is signed in as Forge's agent$`, s.ghSignedIn)
	ctx.Step(`^origin/main is fetched$`, s.mainFetched)
	ctx.Step(`^Stage 14\.1's merged PR "([^"]*)" is found on origin/main and read with gh pr view$`, s.prFound)
	ctx.Step(`^its head at merge h is fetched from origin and b is "git merge-base origin/main h"$`, s.headFetched)
	ctx.Step(`^the PR description holds the "([^"]*)" block, so P-174 \(6\)'s readings apply$`, s.lanesEndHeld)
	ctx.Step(`^L\(k\) is the line:$`, s.lkLine)
	ctx.Step(`^L\(end\) is the line:$`, s.lendLine)

	// The re-pin lane proof PR is evidence commits plus lane files.
	ctx.Step(`^"git diff --name-status b h" is listed$`, s.diffListed)
	ctx.Step(`^"git log --first-parent --no-merges --format='%H %ae %P' b\.\.h" is read with each listed commit's name-status and -U0 diff$`, s.logRead)
	ctx.Step(`^"([^"]*)" is read at E 1's one parent and at h$`, s.dshRead)
	ctx.Step(`^the subjects and ancestry of P "([0-9a-f]{40})", S "([0-9a-f]{40})", S9 "([0-9a-f]{40})" and S15 "([0-9a-f]{40})" are read against the final E$`, s.squashesRead)
	ctx.Step(`^the diff holds only "([^"]*)" and files under "([^"]*)" or its "([^"]*)" folder$`, s.diffOnly)
	ctx.Step(`^every first-parent merge of b\.\.h is a merge of origin/main, excluded under P-57$`, s.mergesExcluded)
	ctx.Step(`^the commits that change DH-S-49\.md are E 1, E 2 and E 3 in order and then K, each with one parent and listing only "([^"]*)" for that file$`, s.dshCommits)
	ctx.Step(`^E 1's -U0 diff removes exactly the bullet that starts "([^"]*)" in the file at E 1's parent and adds exactly L\(1\)$`, s.e1Bullet)
	ctx.Step(`^each E k after E 1 removes exactly L\(k-1\) and adds exactly L\(k\), ending with "([^"]*)" byte for byte$`, s.eSteps)
	ctx.Step(`^K removes exactly L\(3\) and adds exactly L\(end\), and "git log --format=%H -S '([^']*)' h -- (\S+)" prints E 3 alone$`, s.kStep)
	ctx.Step(`^at h the Open items list holds exactly one line starting "([^"]*)", L\(end\), and no line holding "([^"]*)" or starting "([^"]*)"$`, s.openItems)
	ctx.Step(`^every other listed commit has one parent and lists only "A" files under runs/ or "R100" moves from runs/ to runs/interrupted/, each named for a lane file of an E$`, s.otherCommits)
	ctx.Step(`^no records commit exists and the last commit that adds files under runs/ is "([0-9a-f]{40})", adding exactly "([^"]*)" and "([^"]*)"$`, s.lastAdder)
	ctx.Step(`^the subjects end "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)" respectively and each ancestor check exits 0$`, s.subjectsEnd)
	ctx.Step(`^the "([^"]*)" block names E 3 and K by full hash, each with Forge's gate row "([^"]*)" whose quotes show P-169 \(1\) \(a\) to \(c\)$`, s.gateRows)

	// Both lanes prove the re-pin on E.
	ctx.Step(`^the committed lane records of the final E under "([^"]*)" at h and the PR description$`, s.finalRecords)
	ctx.Step(`^each lane's records of E are listed by "started" and their headers and "--- output ---" sections read$`, s.recordsListed)
	ctx.Step(`^"harness-gate lanediag --check --out (\S+)" runs with harness-gate built from h by "GOWORK=off go -C tools/harness-gate build"$`, s.lanediagRuns)
	ctx.Step(`^the "([^"]*)" block is read$`, s.blockRead)
	ctx.Step(`^"git show <E>:(\S+)" is read$`, s.gomodRead)
	ctx.Step(`^the final E is E 3 "([0-9a-f]{40})"$`, s.finalIsE3)
	ctx.Step(`^its only lane record is the complete Windows record "([^"]*)", Windows attempt 1, with E 3's full hash on its "commit:" line, a clean "tree:" line, "exit: 1" and the summary line "([^"]*)"$`, s.onlyRecord)
	ctx.Step(`^no "wsl-" record and no session of E 3 exists$`, s.noWSL)
	ctx.Step(`^each fragment output in the "([^"]*)" block matches "git show" of that record and prints at least one line, for the fragments:$`, s.fragments)
	ctx.Step(`^the "([^"]*)" block reads "([^"]*)"$`, s.blockReads)
	ctx.Step(`^the "([^"]*)" block names Stage 17\.1 as the re-pin's two-lane proof \(P-174 \(4\)\)$`, s.stage17)
	ctx.Step(`^"lanediag --check" exits 0, though P-174 \(6\) does not require it$`, s.lanediagExit0)
	ctx.Step(`^E's go\.mod requires "([^"]*)"$`, s.gomodRequires)

	// The re-pin lanes ran under the lock in order and within their bounds.
	ctx.Step(`^the committed files under "([^"]*)" at h whose names carry an E's sha7 and the PR description$`, s.laneFilesOf)
	ctx.Step(`^every outer lanerun, lockbusy and lockturn log of an E is read with the PR's "([^"]*)", "([^"]*)" and "([^"]*)" blocks$`, s.logsRead)
	ctx.Step(`^each outer lanerun log of an acquired lane run kept under runs/ holds all seven lines of Q in Q's order, its command naming win\.ps1 or wsl\.sh of a worktree of E$`, s.qFull)
	ctx.Step(`^each outer lanerun log under runs/interrupted/ holds an ordered prefix of Q$`, s.qPrefix)
	ctx.Step(`^every lane launch on an E that the PR records has an invocation line holding "([^"]*)", "--ticket <sha7>-<lane>", "([^"]*)" and "([^"]*)", its ticket that of the E it is quoted under and of its --log, and each committed lane log of an E has its launch of the same E and lane$`, s.launchInvocations)
	ctx.Step(`^every quoted session launch has a "session started:" line, an invocation with the ticket of its E and lane, "--wait 0s" and "--hold 30m" for a BudgetEnv session or "--hold 45m" for a coverage session, and a "launcher exit:" line, and an acquired session log holds "lanerun: command" then the hold its invocation gives$`, s.sessionLaunches)
	ctx.Step(`^every refused try holds no "lanerun: acquired after", "lanerun: command" or "lanerun: hold" line and holds the evidence of its exit$`, s.refusedEvidence)
	ctx.Step(`^every session the "([^"]*)" block quotes is marked "([^"]*)", and every quoted session log that acquired the lock is in the "([^"]*)" block$`, s.refusalMarks)
	ctx.Step(`^no two sessions marked as interrupted or as a setup stop share a test and a record, and each has its exit evidence and end line$`, s.interruptedSessions)
	ctx.Step(`^every outer lanerun and lockturn log that holds a "lanerun: build" line has its hash named in the "([^"]*)" block$`, s.buildHashes)
	ctx.Step(`^every launch or session on an E that acquired the lock, after the first, started later than the end line of the acquired one before it$`, s.inOrder)
	ctx.Step(`^every lane launch on an E is the one the retry order names at its start, Windows first and the first WSL launch after the Windows run it follows has settled, and no lane or session is started on an E after that lane's qualifying record or after the E ended$`, s.retryOrder)
	ctx.Step(`^each refusal of an E is listed with its exit and case, the held ones of each E number at most six, and P-64 \(4\)'s stop holds at its earliest event$`, s.refusalsListed)
	ctx.Step(`^no two consecutive "-busy" logs share an E and a lane, and no lockturn log of exit 124 is stamped more than 60 s after the window end it names$`, s.busyAndTurn)
	ctx.Step(`^no lane record, lanerun, lockbusy or lockturn file in "git diff --name-only b h" names the sha7 of a commit that is not an E of this stage$`, s.noForeignSha7)
	ctx.Step(`^no "launcher started:" or "session started:" line of E 3, and no lockbusy or lockturn log carrying "([^"]*)", is later than "([^"]*)", the record's "ended:" time$`, s.nothingAfter)

	// E 1 ends unaccepted and the final E holds the budget repair.
	ctx.Step(`^E 1 "([0-9a-f]{40})" and the record commit "([0-9a-f]+)"$`, s.e1AndRecord)
	ctx.Step(`^(S16|S18) is the merge commit of the one merged PR with head "([^"]*)"$`, s.squashOf)
	ctx.Step(`^"git diff --name-status ([0-9a-f]+)~1 ([0-9a-f]+)" and "git diff ([0-9a-f]+) h -- (\S+) (\S+)" run$`, s.e1Diffs)
	ctx.Step(`^"git merge-base --is-ancestor <S16> <final E>" and "git merge-base --is-ancestor <S18> <final E>" run$`, s.e1Ancestors)
	ctx.Step(`^the files under runs/ in "git diff --name-only b h" whose names carry "([^"]*)" or "([^"]*)" are listed$`, s.carryingListed)
	ctx.Step(`^the first diff lists exactly "A" of those two files and the second prints nothing$`, s.firstDiffs)
	ctx.Step(`^the files carrying "([^"]*)" are exactly those two and "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.e1Files)
	ctx.Step(`^the final E is E 3 and both ancestor checks exit 0$`, s.e1FinalE3)
	ctx.Step(`^the only file carrying "([^"]*)" is "([^"]*)", which the "([^"]*)" block names under a sub-heading "([^"]*)" with the line "([^"]*)"$`, s.e2File)
	ctx.Step(`^the "([^"]*)" block has a sub-heading "([^"]*)" that quotes the 1730Z session whole, marked "([^"]*)", with "([^"]*)", an invocation holding "([^"]*)", "([^"]*)" and "([^"]*)", "([^"]*)" and the line "([^"]*)"$`, s.e1Session)
	ctx.Step(`^no "([^"]*)" entry names E 1$`, s.noAcceptedE1)
	ctx.Step(`^every BudgetEnv session quoted for a win- record of E 2 or E 3 that reached step 3 names TMP, TEMP and TMPDIR under its worktree root followed by "([^"]*)", and no session quoted for a wsl- record names "([^"]*)" in a "step 3:" line$`, s.budgetTmp)
}

func TestE2E_harness_pin_lane_proof_recovery_harness_pin_lane_proof_on_main(t *testing.T) {
	plpSuite.t = t
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: git): the repository root: %v", err)
	}
	plpSuite.repo = filepath.FromSlash(strings.TrimSpace(string(top)))
	if plpKW, err = plpKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "harness_pin_lane_proof_recovery_harness_pin_lane_proof_on_main",
		ScenarioInitializer: InitializeScenario_harness_pin_lane_proof_recovery_harness_pin_lane_proof_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{plpFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 14.1 lane proof scenarios failed")
	}
}

func plpErrOf(_ plpTry, err error) error { return err }

// TestPLPChecks_harness_pin_lane_proof_on_main feeds the Scenario 3 checks
// the synthetic cases PR #828's history does not hold (no WSL run, no
// interrupted session, no holderless 121, no P-64 (4) stop), so each check
// is shown to refuse what the plan forbids.
func TestPLPChecks_harness_pin_lane_proof_on_main(t *testing.T) {
	const sha = "50a7f5fb7272cc25390b5827950d0f1dad71062c"
	e := &plpCommit{sha: sha}
	other := &plpCommit{sha: "a87b5d9" + sha[7:]}
	at := func(m int) time.Time {
		return time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC).Add(time.Duration(m) * time.Minute)
	}
	seal := func(ls ...string) []string {
		sum := sha256.Sum256([]byte(strings.Join(ls, "\n") + "\n"))
		return append(ls, "sha256: "+hex.EncodeToString(sum[:]))
	}
	want := func(t *testing.T, err error, ok bool) {
		t.Helper()
		if ok && err != nil {
			t.Fatalf("want a pass, got %v", err)
		}
		if !ok && err == nil {
			t.Fatal("want a refusal, got a pass")
		}
	}

	launch := func(ticket, log, script string, lg *plpLaneLog) *plpLaunch {
		line := `lanerun.exe --lock C:\ProgramData\dsh-lanes\lanes.lock --ticket ` + ticket + ` --wait 0s --hold 240m --log D:\l\` + log + ` -- pwsh ` + script
		return &plpLaunch{h4: "E 3 (P-174)", inv: plpParseInv(line), log: lg}
	}
	winLog := &plpLaneLog{name: "lanerun-win-50a7f5f-20261222T0122Z.txt", lane: "win", sha7: "50a7f5f"}
	lock, wait, hold := `C:\ProgramData\dsh-lanes\lanes.lock`, "0s", "240m"
	t.Run("launch/ok", func(t *testing.T) {
		want(t, plpCheckLaunch(launch("50a7f5f-win", winLog.name, `C:\w\tools\harness-gate\lanes\win.ps1`, winLog), e, lock, wait, hold), true)
	})
	t.Run("launch/ticket-of-another-E", func(t *testing.T) {
		want(t, plpCheckLaunch(launch("a87b5d9-win", "lanerun-win-a87b5d9-20261222T0122Z.txt", `C:\w\tools\harness-gate\lanes\win.ps1`, winLog), e, lock, wait, hold), false)
	})
	t.Run("launch/no-ticket", func(t *testing.T) {
		want(t, plpCheckLaunch(launch("", winLog.name, `C:\w\tools\harness-gate\lanes\win.ps1`, winLog), e, lock, wait, hold), false)
	})
	t.Run("launch/log-of-another-lane", func(t *testing.T) {
		want(t, plpCheckLaunch(launch("50a7f5f-win", "lanerun-wsl-50a7f5f-20261222T0122Z.txt", `C:\w\tools\harness-gate\lanes\win.ps1`, winLog), e, lock, wait, hold), false)
	})
	t.Run("launch/script-of-another-lane", func(t *testing.T) {
		want(t, plpCheckLaunch(launch("50a7f5f-win", winLog.name, `/w/tools/harness-gate/lanes/wsl.sh`, winLog), e, lock, wait, hold), false)
	})
	t.Run("launch/committed-log-of-another-E", func(t *testing.T) {
		lg := &plpLaneLog{name: "lanerun-win-a87b5d9-20261222T0122Z.txt", lane: "win", sha7: "a87b5d9"}
		want(t, plpCheckLaunch(launch("50a7f5f-win", winLog.name, `C:\w\tools\harness-gate\lanes\win.ps1`, lg), e, lock, wait, hold), false)
	})
	t.Run("launch/no-E-heading", func(t *testing.T) {
		want(t, plpCheckLaunch(launch("50a7f5f-win", winLog.name, `C:\w\tools\harness-gate\lanes\win.ps1`, winLog), nil, lock, wait, hold), false)
	})

	rec := &plpRecord{name: "win-50a7f5f-20261222T0122Z.txt", lane: "win", sha7: "50a7f5f"}
	session := func(ticket, test, hold string) *plpSession {
		log := `D:\l\lanerun-win-` + ticket[:7] + "-" + test + "-20261222T0400Z-session.txt"
		return &plpSession{h4: "E 3", test: test, launcherExit: 0, head: sha, record: rec,
			inv: plpParseInv("lanerun.exe --ticket " + ticket + " --wait 0s --hold " + hold + " --log " + log)}
	}
	t.Run("session/budget-30m", func(t *testing.T) {
		want(t, plpCheckSessionLaunch(session("50a7f5f-win", "TestBudgetEnv", "30m"), e), true)
	})
	t.Run("session/coverage-45m", func(t *testing.T) {
		want(t, plpCheckSessionLaunch(session("50a7f5f-win", "TestSofficeMain", "45m"), e), true)
	})
	t.Run("session/budget-45m", func(t *testing.T) {
		want(t, plpCheckSessionLaunch(session("50a7f5f-win", "TestBudgetEnv", "45m"), e), false)
	})
	t.Run("session/coverage-30m", func(t *testing.T) {
		want(t, plpCheckSessionLaunch(session("50a7f5f-win", "TestSofficeMain", "30m"), e), false)
	})
	t.Run("session/ticket-of-another-E", func(t *testing.T) {
		want(t, plpCheckSessionLaunch(session("50a7f5f-win", "TestBudgetEnv", "30m"), other), false)
	})
	t.Run("session/no-ticket", func(t *testing.T) {
		x := session("50a7f5f-win", "TestBudgetEnv", "30m")
		x.inv.ticket, x.inv.sha7 = "", ""
		want(t, plpCheckSessionLaunch(x, e), false)
	})
	t.Run("session/record-of-another-lane", func(t *testing.T) {
		x := session("50a7f5f-win", "TestBudgetEnv", "30m")
		x.record = &plpRecord{name: "wsl-50a7f5f-20261222T0122Z.txt", lane: "wsl", sha7: "50a7f5f"}
		want(t, plpCheckSessionLaunch(x, e), false)
	})
	t.Run("session/worktree-not-at-E", func(t *testing.T) {
		x := session("50a7f5f-win", "TestBudgetEnv", "30m")
		x.head = other.sha
		want(t, plpCheckSessionLaunch(x, e), false)
	})

	laterE := map[string]bool{"50a7f5f": true}
	const under, mark = `\.budget-tmp-`, ".budget-tmp-"
	tmpSession := func(test, hold, tmp string) *plpSession {
		x := session("50a7f5f-win", test, hold)
		x.root = `C:\w\wt-50a7f5f`
		x.step3 = []string{"step 3: TMP=[" + tmp + "] TEMP=[" + tmp + "] TMPDIR=[" + tmp + "]"}
		return x
	}
	t.Run("tmp/budget-under-budget-tmp", func(t *testing.T) {
		ok, err := plpCheckBudgetTmp(tmpSession("TestBudgetEnv", "30m", `C:\w\wt-50a7f5f\.budget-tmp-1234`), laterE, under, mark)
		want(t, err, true)
		if !ok {
			t.Fatal("a BudgetEnv session of E 3 was not judged")
		}
	})
	t.Run("tmp/budget-outside-budget-tmp", func(t *testing.T) {
		_, err := plpCheckBudgetTmp(tmpSession("TestBudgetEnv", "30m", `C:\Users\x\AppData\Local\Temp`), laterE, under, mark)
		want(t, err, false)
	})
	t.Run("tmp/coverage-with-system-tmp", func(t *testing.T) {
		ok, err := plpCheckBudgetTmp(tmpSession("TestSofficeMain", "45m", `C:\Users\x\AppData\Local\Temp`), laterE, under, mark)
		want(t, err, true)
		if ok {
			t.Fatal("a coverage session was judged by the BudgetEnv TMP rule")
		}
	})

	sl := func(stop ...string) []string {
		return seal(append([]string{"lanerun: command bash -c go test", "lanerun: hold 28m0s"}, stop...)...)
	}
	wsl122 := func(sl []string, ts string, outer []string, rest ...string) *plpSession {
		c := append(append([]string{"sl 0", "ts 0"}, sl...), ts)
		return &plpSession{test: "TestBudgetEnv", launcherExit: 122, inv: plpInv{lane: "wsl", hold: "30m"}, console: append(c, rest...), log: outer}
	}
	exit122 := []string{"lanerun: acquired after 0 s", "lanerun: exit 122"}
	killed := []string{"lanerun: acquired after 0 s", "lanerun: command x"}
	t.Run("122/wsl-ok", func(t *testing.T) {
		want(t, plpCheck122(wsl122(sl("lanerun: killed at hold deadline 28m0s"), "0", exit122)), true)
	})
	t.Run("122/wsl-outer-kill-recovered", func(t *testing.T) {
		want(t, plpCheck122(wsl122(sl("lanerun: killed on interrupt"), "0", killed, "recovery wait: 0")), true)
	})
	t.Run("122/wsl-outer-kill-no-recovery", func(t *testing.T) {
		want(t, plpCheck122(wsl122(sl("lanerun: killed on interrupt"), "0", killed)), false)
	})
	t.Run("122/wsl-recovery-wait-1", func(t *testing.T) {
		want(t, plpCheck122(wsl122(sl("lanerun: killed on interrupt"), "0", killed, "recovery wait: 0", "recovery wait: 1")), false)
	})
	t.Run("122/wsl-tree-state-1", func(t *testing.T) {
		want(t, plpCheck122(wsl122(sl("lanerun: killed at hold deadline 28m0s"), "1", exit122)), false)
	})
	t.Run("122/wsl-unsealed", func(t *testing.T) {
		s := sl("lanerun: killed at hold deadline 28m0s")
		s[0] = "lanerun: command bash -c go vet"
		want(t, plpCheck122(wsl122(s, "0", exit122)), false)
	})
	t.Run("122/wsl-two-stops", func(t *testing.T) {
		want(t, plpCheck122(wsl122(sl("lanerun: killed at end of input", "lanerun: killed on interrupt"), "0", exit122)), false)
	})
	t.Run("122/wsl-coverage-deadline-on-budget", func(t *testing.T) {
		want(t, plpCheck122(wsl122(sl("lanerun: killed at hold deadline 43m0s"), "0", exit122)), false)
	})
	t.Run("122/wsl-tree-not-emptied", func(t *testing.T) {
		want(t, plpCheck122(wsl122(sl("lanerun: killed on interrupt", "lanerun: tree not emptied"), "0", exit122)), false)
	})
	t.Run("122/wsl-no-start-check", func(t *testing.T) {
		x := wsl122(sl("lanerun: killed on interrupt"), "0", exit122)
		x.console = x.console[1:]
		want(t, plpCheck122(x), false)
	})
	t.Run("122/win-kill-line", func(t *testing.T) {
		x := &plpSession{launcherExit: 122, inv: plpInv{lane: "win", hold: "30m"}, log: []string{"lanerun: killed at hold deadline 30m0s"}}
		want(t, plpCheck122(x), true)
		x.log = []string{"lanerun: killed"}
		want(t, plpCheck122(x), false)
	})

	run := func(name, lane string, m int, outcome string) plpRun {
		return plpRun{name: name, lane: lane, at: at(m), outcome: outcome, settled: at(m + 30)}
	}
	retry := func(t *testing.T, ok bool, runs ...plpRun) {
		t.Helper()
		_, err := plpRetryOrder(runs)
		want(t, err, ok)
	}
	t.Run("order/win-then-wsl", func(t *testing.T) {
		retry(t, true, run("w1", "win", 0, "qualifying"), run("l1", "wsl", 40, "qualifying"))
	})
	t.Run("order/covered-win-then-wsl-then-win", func(t *testing.T) {
		retry(t, true, run("w1", "win", 0, "covered"), run("l1", "wsl", 40, "qualifying"), run("w2", "win", 80, "qualifying"))
	})
	t.Run("order/refused-then-win", func(t *testing.T) {
		retry(t, true, plpRun{name: "b1", lane: "win", at: at(0), refused: true}, run("w1", "win", 5, "qualifying"))
	})
	t.Run("order/wsl-first", func(t *testing.T) {
		retry(t, false, run("l1", "wsl", 0, "qualifying"))
	})
	t.Run("order/wsl-refused-first", func(t *testing.T) {
		retry(t, false, plpRun{name: "b1", lane: "wsl", at: at(0), refused: true})
	})
	t.Run("order/wsl-before-win-settles", func(t *testing.T) {
		retry(t, false, run("w1", "win", 0, "qualifying"), run("l1", "wsl", 20, "qualifying"))
	})
	t.Run("order/wsl-after-open-win", func(t *testing.T) {
		retry(t, false, run("w1", "win", 0, "interrupted"), run("l1", "wsl", 40, "qualifying"))
	})
	t.Run("order/win-after-qualifying", func(t *testing.T) {
		retry(t, false, run("w1", "win", 0, "qualifying"), run("w2", "win", 40, "qualifying"))
	})
	t.Run("order/any-after-both-qualify", func(t *testing.T) {
		retry(t, false, run("w1", "win", 0, "qualifying"), run("l1", "wsl", 40, "qualifying"), run("l2", "wsl", 80, "qualifying"))
	})
	t.Run("order/after-gap", func(t *testing.T) {
		retry(t, false, run("w1", "win", 0, "gap"), run("w2", "win", 40, "qualifying"))
	})
	t.Run("order/fourth-attempt", func(t *testing.T) {
		retry(t, false, run("w1", "win", 0, "interrupted"), run("w2", "win", 40, "interrupted"), run("w3", "win", 80, "interrupted"), run("w4", "win", 120, "qualifying"))
	})
	t.Run("order/win-while-wsl-pending", func(t *testing.T) {
		retry(t, false, run("w1", "win", 0, "qualifying"), run("l1", "wsl", 40, "interrupted"), run("w2", "win", 80, "qualifying"))
	})

	tries := []plpTry{
		{name: "lockbusy-win-50a7f5f-20261222T0100Z.txt", group: "win", at: at(0)},
		{name: "lockbusy-win-50a7f5f-20261222T0101Z-r1.txt", group: "win", at: at(1), retry: true},
		{name: "lanerun-win-50a7f5f-TestBudgetEnv-20261222T0200Z-session.txt", group: "rec TestBudgetEnv", at: at(60)},
		{name: "lanerun-win-50a7f5f-TestBudgetEnv-20261222T0300Z-session.txt", group: "rec TestBudgetEnv", at: at(120)},
	}
	t.Run("p64/holderless-121-retried-at-once", func(t *testing.T) {
		want(t, plpErrOf(plpImmediateRetry(tries, tries[0].name)), true)
	})
	t.Run("p64/holderless-121-retried-later", func(t *testing.T) {
		want(t, plpErrOf(plpImmediateRetry(tries, tries[2].name)), false)
	})
	t.Run("p64/holderless-121-last-try", func(t *testing.T) {
		want(t, plpErrOf(plpImmediateRetry(tries[:1], tries[0].name)), false)
	})
	t.Run("p64/holderless-121-retry-of-another-lane", func(t *testing.T) {
		ts := slices.Clone(tries[:2])
		ts[1].group = "wsl"
		want(t, plpErrOf(plpImmediateRetry(ts, ts[0].name)), false)
	})
	t.Run("p64/stop-sixth-held", func(t *testing.T) {
		held := []time.Time{at(0), at(10), at(20), at(30), at(40), at(50)}
		if got := plpStop(held, held); !got.Equal(at(50)) {
			t.Fatalf("T = %v, want the sixth held refusal %v", got, at(50))
		}
		if got := plpStop(held, held[:5]); !got.IsZero() {
			t.Fatalf("T = %v with five held refusals within 1440 minutes, want none", got)
		}
	})
	t.Run("p64/stop-1440-before-sixth", func(t *testing.T) {
		counted := []time.Time{at(0), at(1441), at(1500)}
		held := []time.Time{at(0), at(1441), at(1500), at(1501), at(1502), at(1503)}
		if got := plpStop(counted, held); !got.Equal(at(1441)) {
			t.Fatalf("T = %v, want the first counted refusal past 1440 minutes %v", got, at(1441))
		}
	})
	t.Run("p64/stop-precision-same-minute", func(t *testing.T) {
		noon := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		stop := plpTry{name: "lanerun-win-50a7f5f-TestBudgetEnv-20261222T1200Z-session.txt", group: "rec TestBudgetEnv", at: noon.Add(10 * time.Second)}
		before := plpTry{name: "lockbusy-win-50a7f5f-20261222T1159Z.txt", group: "win", at: noon.Add(-50 * time.Second)}
		after := plpTry{name: "lockbusy-win-50a7f5f-20261222T1200Z.txt", group: "win", at: noon.Add(30 * time.Second)}
		want(t, plpAfterStop([]plpTry{before, stop}, stop.name), true)
		want(t, plpAfterStop([]plpTry{before, stop, after}, stop.name), false)
		want(t, plpAfterStop([]plpTry{before, after}, stop.name), false)
	})
	laneRef := plpRefusal{name: "lockbusy-win-50a7f5f-20261222T0100Z.txt", first: `D:\l\lanerun-win-50a7f5f-20261222T0100Z.txt`}
	const laneRetry = "lockbusy-win-50a7f5f-20261222T0101Z-r1.txt"
	t.Run("p64/lane-retry-link-names-committed-file", func(t *testing.T) {
		row := "| 2 | `runs/" + laneRetry + "` | 121 | holder found | 4242 | x | x | 240m | x | held, declared, retry of lockbusy-win-50a7f5f-20261222T0100Z.txt |"
		want(t, plpRetryLink([]string{row}, laneRef, laneRetry), true)
	})
	t.Run("p64/lane-retry-link-names-invocation-log", func(t *testing.T) {
		row := "| 2 | `runs/" + laneRetry + "` | 121 | holder found | 4242 | x | x | 240m | x | held, declared, retry of lanerun-win-50a7f5f-20261222T0100Z.txt |"
		want(t, plpRetryLink([]string{row}, laneRef, laneRetry), false)
	})
	t.Run("p64/lane-retry-link-on-another-line", func(t *testing.T) {
		lines := []string{"| 2 | `runs/" + laneRetry + "` | 121 | held |", "retry of lockbusy-win-50a7f5f-20261222T0100Z.txt"}
		want(t, plpRetryLink(lines, laneRef, laneRetry), false)
	})
	t.Run("p64/lane-retry-link-terminal", func(t *testing.T) {
		row := "| 2 | `runs/" + laneRetry + "` | 121 | no holder found | — | | | | | no holder (P-64 (3)), retry of lockbusy-win-50a7f5f-20261222T0100Z.txt; no further try |"
		want(t, plpRetryLink([]string{row}, laneRef, laneRetry), true)
	})
	t.Run("p64/session-retry-link-names-quoted-log", func(t *testing.T) {
		x := &plpSession{}
		r := plpRefusal{name: "lanerun-win-50a7f5f-TestBudgetEnv-20261222T0100Z-session.txt", sess: x, first: `D:\l\lanerun-win-50a7f5f-TestBudgetEnv-20261222T0100Z-session.txt`}
		retryName := "lanerun-win-50a7f5f-TestBudgetEnv-20261222T0100Z-r1-session.txt"
		good := `result (pass), quoted in *Earlier records (P-138)* as D:\l\` + retryName + `, retry of D:\l\lanerun-win-50a7f5f-TestBudgetEnv-20261222T0100Z-session.txt`
		want(t, plpRetryLink([]string{good}, r, retryName), true)
		bad := `result (pass), quoted in *Earlier records (P-138)* as D:\l\` + retryName + `, retry of lanerun-win-50a7f5f-TestBudgetEnv-20261222T0100Z-session.txt`
		want(t, plpRetryLink([]string{bad}, r, retryName), false)
	})
	sealed := func(ls ...string) plpRefusal {
		return plpRefusal{name: "lockturn-win-50a7f5f-20261222T0100Z-busy.txt", exit: 125, lines: seal(ls...)}
	}
	t.Run("exit125/lock-then-queue-busy", func(t *testing.T) {
		want(t, plpExitEvidence(sealed("lanerun: build abc", "lanerun: lock "+plpLock, "lanerun: queue busy after 30s")), true)
	})
	t.Run("exit125/queue-busy-before-lock", func(t *testing.T) {
		want(t, plpExitEvidence(sealed("lanerun: build abc", "lanerun: queue busy after 30s", "lanerun: lock "+plpLock)), false)
	})
	t.Run("exit121/out-of-order", func(t *testing.T) {
		r := plpRefusal{name: "lockbusy-win-50a7f5f-20261222T0100Z.txt", exit: 121}
		head := `lanerun: queue C:\ProgramData\dsh-lanes\queue head 50a7f5f-win`
		r.lines = seal("lanerun: lock "+plpLock, head, "lanerun: queue state held 3 lane lock busy", "lanerun: not acquired within 0s")
		want(t, plpExitEvidence(r), true)
		r.lines = seal("lanerun: lock "+plpLock, "lanerun: not acquired within 0s", head, "lanerun: queue state held 3 lane lock busy")
		want(t, plpExitEvidence(r), false)
	})
	gapLines := []string{"Plan gap (P-64 (4)): E 3 stops at lockbusy-win-50a7f5f-20261222T0150Z.txt."}
	t.Run("p64/gap-names-T", func(t *testing.T) {
		if !plpGapNamed(gapLines, "lockbusy-win-50a7f5f-20261222T0150Z.txt") {
			t.Fatal("the plan-gap line naming T is not found")
		}
	})
	t.Run("p64/gap-names-another-log", func(t *testing.T) {
		if plpGapNamed(gapLines, "lockbusy-win-50a7f5f-20261222T0100Z.txt") {
			t.Fatal("a plan-gap line naming another log is accepted for T")
		}
		if plpGapNamed([]string{"a plan gap", "P-64 (4) lockbusy-win-50a7f5f-20261222T0150Z.txt"}, "lockbusy-win-50a7f5f-20261222T0150Z.txt") {
			t.Fatal("parts on separate lines are accepted as one declaration")
		}
	})
}
