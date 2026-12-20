//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/yamlx"
)

// Stage 3.10 "Dispatch Only Test Signing Workflow on Main" reads its facts from
// git and gh only (proof: service:repo-files). "This stage's branch head" H is
// the stage PR's head, fetched as refs/remotes/origin/pr/<n>; the PR
// description is read as P-87 (3) reads it.

const (
	dtsFeature  = "senders_uploads_importer_and_updater_dispatch_only_test_signing_workflow_on_main.feature"
	dtsBranch   = "ws/harness-DSH-M5/phase-senders-uploads-importer-and-updater-stage-dispatch-only-test-signing-workflow-on-main"
	dtsWorkflow = ".github/workflows/harness-testsign.yml"
	dtsStage36  = "a66f5f94"
	dtsRuns     = "docs/stories/harness-DSH-M1/evidence/runs/"
	dtsPlan     = "docs/stories/harness-DSH-M5/implementation-plan.md"
	dtsCoverage = "tools/harness-gate/coverage.go"
	dtsSoffice  = "testkit/fakesoffice/cmd/soffice"
	dtsB        = "805a750a655062bfe531a2faca50e96e0fb0e7da"
	dtsM        = "25fc90867cb59da681c668060744d2fe07a34853"
	dtsS312     = "[impl] Operator Test Gate Commit on Main"
	dtsS39      = "[impl] Harness Gate Tests Within the Per Iteration Limit"
	dtsDiagLog  = `E:\work\lanes\dhs310m5-diag-0ae2470.log`
	dtsDiagSHA  = "C99A75A38219BE8CF8D8176D89851724E831966FA992AA212D32199F9E199D51"
	dtsFenceSHA = "0433E887759E384F206673EAF33E57581F09699551B20243E05933012AF193C4"
	dtsLanerun  = `lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock --ticket `
	dtsEngineer = "forge-engineer@local"
	dtsMerger   = "forge-merger@local"

	dtsSpan1Mark = "span 1 bound reached (P-139 (1))"
	dtsBoundMark = "bound reached (P-64 (4))"
	dtsT2None    = "T2: none (P-148)"
	dtsTriesHead = "**Lane tries on E (P-139).**"
	dtsEndHead   = "**Lanes end (P-139).**"

	// P-148's fixed facts.
	dts148E        = "0228ed97d41ee6806662d208c067cf5e77efcb5a"
	dts148E7       = "0228ed9"
	dts148F1       = dtsRuns + "lockbusy-win-0228ed9-20261219T1109Z.txt"
	dts148T1       = dtsRuns + "lockbusy-win-0228ed9-20261220T1115Z.txt"
	dts148T1Stamp  = "20261220T1115Z"
	dts148Rec      = dtsRuns + "win-0228ed9-20261220T1428Z.txt"
	dts148Outer    = dtsRuns + "lanerun-win-0228ed9-20261220T1428Z.txt"
	dts148Int1Rec  = dtsRuns + "interrupted/win-0228ed9-20261220T0405Z.txt"
	dts148Int1Out  = dtsRuns + "interrupted/lanerun-win-0228ed9-20261220T0405Z.txt"
	dts148Build    = "a189da4ff2f99b8f23e215c588b1fdd9a0dd79f8"
	dts148RecLine  = "ran 14 of 14 gates, failed 3: coverage budget self"
	dts148Sentence = "Stage 3.10's lanes end on E under P-148 at Windows attempt 2 in span 2; no lane record of E qualifies."
	dts139Sentence = "Stage 3.10's lanes end on E under P-139 (1) after its second span; no lane record of E qualifies."
)

// The six superseded files of 9364d1e (P-61).
var dtsSuperseded = []string{
	"lanerun-win-9364d1e-20261213T2247Z.txt",
	"win-9364d1e-20261213T2247Z.txt",
	"lanerun-wsl-9364d1e-20261214T0014Z.txt",
	"lanerun-wsl-9364d1e-20261214T0014Z-inner.txt",
	"wsl-9364d1e-20261214T0014Z.txt",
	"wsl-9364d1e-20261214T0014Z-rehearse.txt",
}

// P-148 (2)'s four summary lines and the raw fragments each one's grep -nF
// output must hold.
var dts148Summaries = []struct {
	line  string
	frags []string
}{
	{"coverage: internal/boot/profile, test binary exit 2, nil-pointer panic at forward.go:72", []string{
		"FAIL src/harness/internal/boot/profile: ",
		"panic: runtime error: invalid memory address or nil pointer dereference",
		"src/harness/internal/wire/sdkserver/forward.go:72",
	}},
	{"coverage: internal/world/ssh TestRemoteWatchPollResyncsAfterADropBetweenPolls", []string{
		"FAIL src/harness/internal/world/ssh: ",
		"--- FAIL: TestRemoteWatchPollResyncsAfterADropBetweenPolls",
	}},
	{"budget: util/search TestBudgetDirSourceFirstMatches", []string{
		"--- FAIL: TestBudgetDirSourceFirstMatches",
		"budget_test.go:117: p95 = ",
	}},
	{"self: tools/harness-gate TestLanediagPassesItsTicketAndYields/the_queue_lock_is_busy_at_its_yield", []string{
		"FAIL tools/harness-gate: go test",
		"--- FAIL: TestLanediagPassesItsTicketAndYields/the_queue_lock_is_busy_at_its_yield",
	}},
}

var (
	dtsHashRE   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	dtsStampRE  = regexp.MustCompile(`(\d{8}T\d{4}Z)`)
	dtsEntryRE  = regexp.MustCompile("^(\\d+)\\.\\s+`([^`]+)`")
	dtsFieldRE  = regexp.MustCompile(`^\s+-\s+([a-z][a-z ]*):\s?(.*)$`)
	dtsHeadRE   = regexp.MustCompile(`^#{1,3}\s`)
	dtsEMainRE  = regexp.MustCompile("\\*\\*E = (?:(?:G|R) = )?`([0-9a-f]{40})`")
	dtsEEndRE   = regexp.MustCompile("E = `([0-9a-f]{40})`")
	dtsCandRE   = regexp.MustCompile("\\*\\*(G|R) = `([0-9a-f]{40})`, kind `([^`]+)`")
	dtsRunsRefs = regexp.MustCompile("`(" + regexp.QuoteMeta(dtsRuns) + "[^`\\s]+)`")
)

// ---- the stage's shared facts ----

type dtsSuite struct {
	once sync.Once
	err  error
	root string // repository top level
	slug string // owner/name of origin
	pr   int
	head string   // H, the PR head's SHA
	runs []string // every path under dtsRuns at H

	descOnce sync.Once
	desc     string
	descErr  error

	mu     sync.Mutex
	merges map[string]error // clean Forge merge verdict per commit
}

var dts = &dtsSuite{merges: map[string]error{}}

func (s *dtsSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *dtsSuite) setup() error {
	for _, tool := range []string{"git", "gh"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", tool, err)
		}
	}
	if _, err := dtsOut("", "gh", "auth", "status"); err != nil {
		return fmt.Errorf("fail (preflight: gh auth status): gh is not signed in: %v", err)
	}
	top, err := dtsOut("", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: git checkout): %v", err)
	}
	s.root = strings.TrimSpace(top)
	url, err := s.git("remote", "get-url", "origin")
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`github\.com[:/]([^/]+/[^/]+?)(\.git)?/?$`).FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return fmt.Errorf("fail (preflight: origin): %q is no GitHub remote", strings.TrimSpace(url))
	}
	s.slug = m[1]
	if out, _ := s.git("rev-parse", "--is-shallow-repository"); strings.TrimSpace(out) == "true" {
		fmt.Printf("    $ git fetch --unshallow origin\n")
		if _, err := s.git("fetch", "-q", "--unshallow", "origin"); err != nil {
			return fmt.Errorf("fail (preflight: full history): %v", err)
		}
	}
	fmt.Printf("    $ git fetch origin main\n")
	if _, err := s.git("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	fmt.Printf("    $ gh pr list -R %s --head %s --state all\n", s.slug, dtsBranch)
	out, err := s.gh("pr", "list", "-R", s.slug, "--head", dtsBranch, "--state", "all", "--json", "number,headRefOid", "--limit", "5")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) == 0 {
		return fmt.Errorf("no PR has the head branch %s (%v)", dtsBranch, err)
	}
	s.pr = prs[0].Number
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	fmt.Printf("    $ git fetch origin refs/pull/%d/head\n", s.pr)
	if _, err := s.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref)); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	if s.head, err = s.rev(ref); err != nil {
		return err
	}
	if s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	if s.runs, err = s.lines("ls-tree", "-r", "--name-only", s.head, "--", dtsRuns); err != nil {
		return err
	}
	fmt.Printf("    PR #%d head H = %s; %d files under %s\n", s.pr, s.head, len(s.runs), dtsRuns)
	return nil
}

// dtsOut runs name in dir and returns its stdout; a failure carries the stderr.
func dtsOut(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return string(b), fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(b), nil
}

func (s *dtsSuite) git(args ...string) (string, error) { return dtsOut(s.root, "git", args...) }
func (s *dtsSuite) gh(args ...string) (string, error)  { return dtsOut(s.root, "gh", args...) }

func (s *dtsSuite) rev(r string) (string, error) {
	out, err := s.git("rev-parse", "--verify", "-q", r+"^{commit}")
	return strings.TrimSpace(out), err
}

// lines is git's output as non-empty lines.
func (s *dtsSuite) lines(args ...string) ([]string, error) {
	out, err := s.git(args...)
	if err != nil {
		return nil, err
	}
	return dtsNonEmpty(out), nil
}

// show is the blob at rev:p with LF line endings kept as stored.
func (s *dtsSuite) show(rev, p string) (string, error) { return s.git("show", rev+":"+p) }

// ancestor reports whether git merge-base --is-ancestor a b exits 0; an exit
// other than 0 or 1 is an error.
func (s *dtsSuite) ancestor(a, b string) (bool, error) {
	_, err := s.git("merge-base", "--is-ancestor", a, b)
	if err == nil {
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func (s *dtsSuite) mustAncestor(a, b string) error {
	ok, err := s.ancestor(a, b)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("git merge-base --is-ancestor %s %s exits 1", a, b)
	}
	return nil
}

// commit returns c's parents and author email.
func (s *dtsSuite) commit(c string) ([]string, string, error) {
	out, err := s.git("log", "-1", "--format=%P%n%ae", c)
	if err != nil {
		return nil, "", err
	}
	ls := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	if len(ls) < 2 {
		return nil, "", fmt.Errorf("git log -1 %s: %q", c, out)
	}
	return strings.Fields(ls[0]), strings.TrimSpace(ls[1]), nil
}

// cleanMerge is nil when c is a clean Forge merge of main (P-57): two
// parents, authored by Forge's merger, its tree what git merge-tree writes for
// its parents, and its second parent on origin/main.
func (s *dtsSuite) cleanMerge(c string) error {
	s.mu.Lock()
	if err, ok := s.merges[c]; ok {
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	err := func() error {
		ps, ae, err := s.commit(c)
		if err != nil {
			return err
		}
		if len(ps) != 2 {
			return fmt.Errorf("%s has %d parents", c[:12], len(ps))
		}
		if ae != dtsMerger {
			return fmt.Errorf("%s is authored %s, not %s", c[:12], ae, dtsMerger)
		}
		tree, err := s.git("rev-parse", c+"^{tree}")
		if err != nil {
			return err
		}
		mt, err := s.git("merge-tree", "--write-tree", ps[0], ps[1])
		if err != nil {
			return fmt.Errorf("git merge-tree --write-tree %s %s: not clean: %v", ps[0][:12], ps[1][:12], err)
		}
		if w := dtsNonEmpty(mt); len(w) == 0 || w[0] != strings.TrimSpace(tree) {
			return fmt.Errorf("%s's tree %s is not git merge-tree's %q", c[:12], strings.TrimSpace(tree), mt)
		}
		if err := s.mustAncestor(ps[1], "refs/remotes/origin/main"); err != nil {
			return fmt.Errorf("%s's second parent is not on main: %v", c[:12], err)
		}
		return nil
	}()
	s.mu.Lock()
	s.merges[c] = err
	s.mu.Unlock()
	return err
}

// addedBy is the first first-parent commit of H that adds p.
func (s *dtsSuite) addedBy(p string) (string, error) {
	ls, err := s.lines("log", "--first-parent", "--reverse", "--diff-filter=A", "--format=%H", s.head, "--", p)
	if err != nil {
		return "", err
	}
	if len(ls) == 0 {
		return "", fmt.Errorf("no first-parent commit of H adds %s", p)
	}
	return ls[0], nil
}

// nameStatus is git diff --name-status c^1 c.
func (s *dtsSuite) nameStatus(c string) ([]string, error) {
	return s.lines("diff", "--name-status", c+"^1", c)
}

func (s *dtsSuite) squash(subject string) (string, error) {
	ls, err := s.lines("log", "refs/remotes/origin/main", "--format=%H", "--fixed-strings", "--grep", subject)
	if err != nil {
		return "", err
	}
	if len(ls) != 1 {
		return "", fmt.Errorf("git log origin/main --grep %q prints %d hashes, want one", subject, len(ls))
	}
	return ls[0], nil
}

// description is the PR description as P-87 (3) reads it: the body, each
// "Evidence comment <id>: <heading>" line replaced by that comment's body.
func (s *dtsSuite) description() (string, error) {
	s.descOnce.Do(func() {
		if s.descErr = s.ready(); s.descErr != nil {
			return
		}
		fmt.Printf("    $ gh pr view %d --repo %s --json body -q .body\n", s.pr, s.slug)
		body, err := s.gh("pr", "view", strconv.Itoa(s.pr), "--repo", s.slug, "--json", "body", "-q", ".body")
		if err != nil {
			s.descErr = fmt.Errorf("fail (preflight: gh): %v", err)
			return
		}
		ptr := regexp.MustCompile(`^Evidence comment (\d+): (.+)$`)
		var out []string
		for _, l := range strings.Split(dtsLF(body), "\n") {
			m := ptr.FindStringSubmatch(strings.TrimSpace(l))
			if m == nil {
				out = append(out, l)
				continue
			}
			raw, err := s.gh("api", "repos/"+s.slug+"/issues/comments/"+m[1])
			if err != nil {
				s.descErr = fmt.Errorf("evidence comment %s: %v", m[1], err)
				return
			}
			var c struct {
				IssueURL string `json:"issue_url"`
				Body     string `json:"body"`
			}
			if err := json.Unmarshal([]byte(raw), &c); err != nil {
				s.descErr = fmt.Errorf("evidence comment %s: %v", m[1], err)
				return
			}
			if !strings.HasSuffix(c.IssueURL, fmt.Sprintf("/issues/%d", s.pr)) {
				s.descErr = fmt.Errorf("evidence comment %s belongs to %s, not PR #%d", m[1], c.IssueURL, s.pr)
				return
			}
			if cb := dtsLF(c.Body); !strings.HasPrefix(cb, m[2]) {
				s.descErr = fmt.Errorf("evidence comment %s does not begin with %q", m[1], m[2])
				return
			} else {
				out = append(out, strings.TrimRight(cb, "\n"))
			}
		}
		s.desc = strings.Join(out, "\n")
	})
	return s.desc, s.descErr
}

// ---- text helpers ----

func dtsLF(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func dtsNonEmpty(s string) []string {
	var ls []string
	for _, l := range strings.Split(dtsLF(s), "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, l)
		}
	}
	return ls
}

// dtsLines splits a blob into its lines, without the empty one after a final LF.
func dtsLines(blob string) []string {
	ls := strings.Split(blob, "\n")
	if len(ls) > 0 && ls[len(ls)-1] == "" {
		ls = ls[:len(ls)-1]
	}
	return ls
}

// dtsSection is the part of desc from the first line holding marker up to the
// next heading of level 1 to 3 outside a code fence.
func dtsSection(desc, marker string) (string, bool) {
	ls := strings.Split(desc, "\n")
	for i, l := range ls {
		if !strings.Contains(l, marker) {
			continue
		}
		b := []string{l}
		fence := ""
		for _, n := range ls[i+1:] {
			t := strings.TrimSpace(n)
			if fence == "" && dtsHeadRE.MatchString(n) {
				break
			}
			if strings.HasPrefix(t, "```") {
				tick := t[:strings.LastIndex(t, "`")+1]
				switch {
				case fence == "":
					fence = tick
				case strings.TrimRight(t, "`") == "" && len(t) >= len(fence):
					fence = ""
				}
			}
			b = append(b, n)
		}
		return strings.Join(b, "\n"), true
	}
	return "", false
}

// dtsAcceptedBlocks is every Accepted failures block of desc. A block starts
// only at a marker line outside a code fence: a level 1 to 3 heading naming
// Accepted failures, or a line beginning **Accepted failures. A prose line
// that merely mentions the words starts no block.
func dtsAcceptedBlocks(desc string) []string {
	ls := strings.Split(desc, "\n")
	var out []string
	fence := ""
	for i, l := range ls {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			tick := t[:strings.LastIndex(t, "`")+1]
			switch {
			case fence == "":
				fence = tick
			case strings.TrimRight(t, "`") == "" && len(t) >= len(fence):
				fence = ""
			}
			continue
		}
		if fence != "" {
			continue
		}
		if (dtsHeadRE.MatchString(l) && strings.Contains(l, "Accepted failures")) || strings.HasPrefix(t, "**Accepted failures") {
			if b, ok := dtsSection(strings.Join(ls[i:], "\n"), l); ok {
				out = append(out, b)
			}
		}
	}
	return out
}

func (st *dtsState) section(marker string) (string, error) {
	desc, err := st.s.description()
	if err != nil {
		return "", err
	}
	b, ok := dtsSection(desc, marker)
	if !ok {
		return "", fmt.Errorf("the PR description has no %q block", marker)
	}
	return b, nil
}

func dtsBase(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

func dtsStamp(name string) (time.Time, string, bool) {
	m := dtsStampRE.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, "", false
	}
	t, err := time.Parse("20060102T1504Z", m[1])
	return t, m[1], err == nil
}

func dtsHasLine(text, line string) bool {
	return slices.Contains(strings.Split(text, "\n"), line)
}

// ---- E's lane files, entries and refusal classes ----

type dtsLog struct {
	path, name, lane string
	refusal          bool // lockbusy- or lockturn-; else an outer lanerun- log
	stamp            time.Time
	stampText        string
	added            string // <A>
	beforeP0         bool
	class            string // held, undeclared or -busy (refusals)
	entry            int    // index of the entry naming it
}

type dtsEntry struct {
	n      int
	name   string // the base name of the entry's log
	fields [][2]string
	log    *dtsLog
}

func (e *dtsEntry) get(key string) []string {
	var v []string
	for _, f := range e.fields {
		if f[0] == key {
			v = append(v, f[1])
		}
	}
	return v
}

func dtsEntries(block string) []*dtsEntry {
	var es []*dtsEntry
	var cur *dtsEntry
	for _, l := range strings.Split(block, "\n") {
		if m := dtsEntryRE.FindStringSubmatch(l); m != nil {
			n, _ := strconv.Atoi(m[1])
			cur = &dtsEntry{n: n, name: dtsBase(m[2])}
			es = append(es, cur)
			continue
		}
		if cur == nil {
			continue
		}
		if m := dtsFieldRE.FindStringSubmatch(l); m != nil {
			cur.fields = append(cur.fields, [2]string{m[1], strings.TrimSpace(m[2])})
			continue
		}
		if strings.TrimSpace(l) != "" && !strings.HasPrefix(l, " ") {
			cur = nil
		}
	}
	return es
}

// dtsELogs is every committed refusal log and outer lanerun- log of e7 under
// runs/ at H, in name-stamp order.
func (s *dtsSuite) eLogs(e7 string) []*dtsLog {
	ref := regexp.MustCompile(`^(?:lockbusy|lockturn)-(win|wsl)-` + e7 + `-(\d{8}T\d{4}Z)(-busy)?\.txt$`)
	out := regexp.MustCompile(`^lanerun-(win|wsl)-` + e7 + `-(\d{8}T\d{4}Z)\.txt$`)
	var logs []*dtsLog
	for _, p := range s.runs {
		n := dtsBase(p)
		var m []string
		r := false
		if m = ref.FindStringSubmatch(n); m != nil {
			r = true
		} else if m = out.FindStringSubmatch(n); m == nil {
			continue
		}
		t, st, _ := dtsStamp(n)
		l := &dtsLog{path: p, name: n, lane: m[1], refusal: r, stamp: t, stampText: st, entry: -1}
		if r && len(m) > 3 && m[3] == "-busy" {
			l.class = "-busy"
		}
		logs = append(logs, l)
	}
	slices.SortStableFunc(logs, func(a, b *dtsLog) int { return a.stamp.Compare(b.stamp) })
	return logs
}

// classify reads each refusal's class from its row of the Lock refusals block.
func dtsClassify(logs []*dtsLog, refusals string) error {
	for _, l := range logs {
		if !l.refusal || l.class != "" {
			continue
		}
		for _, row := range strings.Split(refusals, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(row), "|") || !strings.Contains(row, l.name) {
				continue
			}
			switch {
			case strings.Contains(row, "undeclared"):
				l.class = "undeclared"
			case strings.Contains(row, "held"):
				l.class = "held"
			}
		}
		if l.class == "" {
			return fmt.Errorf("the Lock refusals (P-64) block classes no row of %s", l.name)
		}
	}
	return nil
}

// dtsBound is P-139 (1)'s bound over refs from index from: the sixth held
// refusal, or the first refusal stamped more than 1440 minutes after the
// span's first.
func dtsBound(refs []*dtsLog) *dtsLog {
	if len(refs) == 0 {
		return nil
	}
	held := 0
	for _, r := range refs {
		if r.stamp.Sub(refs[0].stamp) > 1440*time.Minute {
			return r
		}
		if r.class == "held" {
			if held++; held == 6 {
				return r
			}
		}
	}
	return nil
}

// dtsMarked is every log base name a table row of block marks with mark.
func dtsMarked(block, mark string, logNames []string) []string {
	var got []string
	for _, row := range strings.Split(block, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(row), "|") || !strings.Contains(row, mark) {
			continue
		}
		for _, n := range logNames {
			if strings.Contains(row, n) && !slices.Contains(got, n) {
				got = append(got, n)
			}
		}
	}
	return got
}

// dtsOuterResult is what P-139 (5) *At completion* reads from an outer
// lanerun- log: the prefix the entry's result must start with, and whether the
// log is sealed.
func dtsOuterResult(blob string) (string, error) {
	ls := dtsLines(dtsLF(blob))
	if len(ls) == 0 {
		return "", fmt.Errorf("the log is empty")
	}
	last := ls[len(ls)-1]
	if !strings.HasPrefix(last, "sha256:") {
		return fmt.Sprintf(`unsealed, last line "%s", interrupted (P-62 (B3))`, last), nil
	}
	i := len(ls) - 2
	var diag []string
	for ; i >= 0 && strings.HasPrefix(ls[i], "lanerun: release"); i-- {
		// P-139 (5) admits only these two release diagnostics between the
		// outcome and the seal; any other release line is no reading of it.
		if !strings.HasPrefix(ls[i], "lanerun: release unrecorded:") && !strings.HasPrefix(ls[i], "lanerun: release: ") {
			return "", fmt.Errorf("line %d %q lies between the outcome and the seal but is no P-139 (5) release diagnostic", i+1, ls[i])
		}
		diag = append([]string{`"` + ls[i] + `"`}, diag...)
	}
	if i < 0 {
		return "", fmt.Errorf("the sealed log has no outcome line")
	}
	L := ls[i]
	code := -1
	switch {
	case strings.HasPrefix(L, "lanerun: exit "):
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(L, "lanerun: exit ")))
		if err != nil {
			return "", fmt.Errorf("outcome %q: %v", L, err)
		}
		code = n
	case strings.HasPrefix(L, "lanerun: killed at hold deadline "), L == "lanerun: killed on interrupt":
		code = 122
	case strings.HasPrefix(L, "lanerun: tree not emptied: "):
		code = 123
	case strings.HasPrefix(L, "lanerun: set-up error:"):
		code = 120
	default:
		return "", fmt.Errorf("outcome line %q is none P-139 (5) reads", L)
	}
	d := "none"
	if len(diag) > 0 {
		d = strings.Join(diag, "; ")
	}
	return fmt.Sprintf(`exit %d, outcome "%s", release %s`, code, L, d), nil
}

// ---- per-scenario state ----

type dtsState struct {
	s *dtsSuite

	wfText string
	wf     yamlx.Value

	wfDiff, wfOld, wfNew string
	stageFiles           []string

	that       string // "that commit"
	hasEnd     bool
	p148       bool
	mainRepair string

	e, e7     string
	p0        string
	logs      []*dtsLog
	entries   []*dtsEntry
	tries     string
	refusals  string
	ending    string
	t1, f2, t *dtsLog
	c1, k     string
}

func (st *dtsState) ready() error { return st.s.ready() }

// ---- Scenario: Workflow is dispatch-only and holds no secret ----

func (st *dtsState) parseWorkflow() error {
	text, err := st.s.show(st.s.head, dtsWorkflow)
	if err != nil {
		return err
	}
	st.wfText = text
	doc, err := yamlx.Parse(dtsWorkflow, []byte(text))
	if err != nil {
		return fmt.Errorf("parse %s: %v", dtsWorkflow, err)
	}
	st.wf = doc.Value()
	if st.wf.Kind != yamlx.Map {
		return fmt.Errorf("%s is a %s, not a mapping", dtsWorkflow, st.wf.Kind)
	}
	return nil
}

func dtsKeys(v yamlx.Value) []string {
	var ks []string
	for _, f := range v.Fields {
		ks = append(ks, f.Key)
	}
	return ks
}

func (st *dtsState) onDispatchOnly() error {
	on, ok := st.wf.Get("on")
	if !ok || on.Kind != yamlx.Map {
		return fmt.Errorf("the workflow has no on: mapping")
	}
	if ks := dtsKeys(on); !slices.Equal(ks, []string{"workflow_dispatch"}) {
		return fmt.Errorf("on: has the keys %q, want exactly [workflow_dispatch]", ks)
	}
	wd, _ := on.Get("workflow_dispatch")
	inputs, ok := wd.Get("inputs")
	if !ok || inputs.Kind != yamlx.Map {
		return fmt.Errorf("workflow_dispatch has no inputs: mapping")
	}
	job, ok := inputs.Get("job")
	if !ok || job.Kind != yamlx.Map {
		return fmt.Errorf("workflow_dispatch has no job input")
	}
	if typ, _ := job.Get("type"); typ.Kind != yamlx.String || typ.Text != "choice" {
		return fmt.Errorf("the job input's type is %q, want choice", typ.Text)
	}
	opts, ok := job.Get("options")
	if !ok || opts.Kind != yamlx.Seq {
		return fmt.Errorf("the job input has no options list")
	}
	var got []string
	for _, o := range opts.Items {
		got = append(got, o.Text)
	}
	if !slices.Equal(got, []string{"testsign", "updater2-windows"}) {
		return fmt.Errorf("the job input's options are %q, want [testsign updater2-windows]", got)
	}
	return nil
}

func (st *dtsState) permissionsRead() error {
	p, ok := st.wf.Get("permissions")
	if !ok || p.Kind != yamlx.Map {
		return fmt.Errorf("the workflow has no permissions: mapping")
	}
	if ks := dtsKeys(p); !slices.Equal(ks, []string{"contents"}) {
		return fmt.Errorf("permissions has the keys %q, want exactly [contents]", ks)
	}
	if c, _ := p.Get("contents"); c.Kind != yamlx.String || c.Text != "read" {
		return fmt.Errorf("permissions.contents is %q, want read", c.Text)
	}
	return nil
}

func (st *dtsState) noSecret() error {
	for _, bad := range []string{"secrets.", "environment:"} {
		if strings.Contains(st.wfText, bad) {
			for i, l := range strings.Split(st.wfText, "\n") {
				if strings.Contains(l, bad) {
					return fmt.Errorf("line %d holds %q: %s", i+1, bad, strings.TrimSpace(l))
				}
			}
		}
	}
	return nil
}

func (st *dtsState) testsignIf() error {
	jobs, ok := st.wf.Get("jobs")
	if !ok || jobs.Kind != yamlx.Map {
		return fmt.Errorf("the workflow has no jobs: mapping")
	}
	ts, ok := jobs.Get("testsign")
	if !ok {
		return fmt.Errorf("the workflow has no testsign job")
	}
	cond, ok := ts.Get("if")
	if !ok || cond.Kind != yamlx.String || cond.Text != "inputs.job == 'testsign'" {
		return fmt.Errorf("the testsign job's if: is %q, want %q", cond.Text, "inputs.job == 'testsign'")
	}
	return nil
}

// ---- Scenario: Only the trigger differs from Stage 3.6's file ----

func (st *dtsState) readyStage36() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	if _, err := st.s.git("cat-file", "-e", dtsStage36+"^{commit}"); err != nil {
		return fmt.Errorf("fail (preflight: full history): %s is not reachable: %v", dtsStage36, err)
	}
	return nil
}

func (st *dtsState) listDiffs() error {
	var err error
	if st.wfDiff, err = st.s.git("diff", "-U0", dtsStage36, st.s.head, "--", dtsWorkflow); err != nil {
		return err
	}
	if st.wfOld, err = st.s.show(dtsStage36, dtsWorkflow); err != nil {
		return err
	}
	if st.wfNew, err = st.s.show(st.s.head, dtsWorkflow); err != nil {
		return err
	}
	fmt.Printf("    $ git diff --name-only origin/main...%s\n", st.s.head[:12])
	st.stageFiles, err = st.s.lines("diff", "--name-only", "refs/remotes/origin/main..."+st.s.head)
	return err
}

// dtsWfShape is where a workflow text's header comments end, its pull_request
// block lies and its testsign job lies, as 1-based line ranges.
type dtsWfShape struct {
	header       int // first line that is not a header comment
	prFrom, prTo int // pull_request: up to the line before workflow_dispatch:
	tsFrom, tsTo int // the testsign job
	lines        []string
}

func dtsShape(text string) dtsWfShape {
	ls := dtsLines(dtsLF(text))
	sh := dtsWfShape{lines: ls}
	sh.header = len(ls) + 1
	for i, l := range ls {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "#") {
			sh.header = i + 1
			break
		}
	}
	for i, l := range ls {
		switch {
		case l == "  pull_request:":
			sh.prFrom = i + 1
		case l == "  workflow_dispatch:" && sh.prFrom > 0 && sh.prTo == 0:
			sh.prTo = i
		case l == "  testsign:":
			sh.tsFrom = i + 1
		case sh.tsFrom > 0 && sh.tsTo == 0 && i+1 > sh.tsFrom && regexp.MustCompile(`^(  \S|\S)`).MatchString(l):
			sh.tsTo = i
		}
	}
	if sh.tsFrom > 0 && sh.tsTo == 0 {
		sh.tsTo = len(ls)
	}
	return sh
}

func (st *dtsState) wfChangedLines() error {
	old, cur := dtsShape(st.wfOld), dtsShape(st.wfNew)
	if old.prFrom == 0 || old.prTo < old.prFrom {
		return fmt.Errorf("Stage 3.6's file at %s has no pull_request: trigger to remove", dtsStage36)
	}
	if cur.prFrom != 0 {
		return fmt.Errorf("the head's file still has a pull_request: trigger")
	}
	for i, l := range strings.Split(dtsLF(st.wfNew), "\n") {
		if t := strings.TrimSpace(l); !strings.HasPrefix(t, "#") && strings.Contains(t, "pull_request") {
			return fmt.Errorf("the head's file still names pull_request outside a comment at line %d: %q", i+1, l)
		}
	}
	if cur.tsFrom == 0 {
		return fmt.Errorf("the head's file has no testsign job")
	}
	hunk := regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	var o, n int
	var bad []string
	removedTrigger := false
	for _, l := range strings.Split(dtsLF(st.wfDiff), "\n") {
		if m := hunk.FindStringSubmatch(l); m != nil {
			o, _ = strconv.Atoi(m[1])
			n, _ = strconv.Atoi(m[3])
			if m[2] == "0" {
				o++
			}
			if m[4] == "0" {
				n++
			}
			continue
		}
		if strings.HasPrefix(l, "---") || strings.HasPrefix(l, "+++") || l == "" || (l[0] != '-' && l[0] != '+') {
			continue
		}
		side, text := l[0], l[1:]
		t := strings.TrimSpace(text)
		sh, at := cur, n
		if side == '-' {
			sh, at = old, o
			o++
		} else {
			n++
		}
		ok := false
		switch {
		case at < sh.header && (t == "" || strings.HasPrefix(t, "#")):
			ok = true // a header comment line
		case side == '-' && at >= old.prFrom && at <= old.prTo:
			ok = true // the removed pull_request trigger and its paths
			if t == "pull_request:" {
				removedTrigger = true
			}
		case at >= sh.tsFrom && at <= sh.tsTo && strings.HasPrefix(t, "if:"):
			ok = side == '-' || t == "if: inputs.job == 'testsign'"
		case at >= sh.tsFrom && at <= sh.tsTo && strings.HasPrefix(t, "ref:"):
			ok = true // the testsign job's checkout ref
		}
		if !ok {
			bad = append(bad, fmt.Sprintf("%c%d: %s", side, at, text))
		}
	}
	if !removedTrigger {
		return fmt.Errorf("the diff from %s does not remove the pull_request: trigger", dtsStage36)
	}
	if len(bad) > 0 {
		return fmt.Errorf("the diff from %s changes %d other lines:\n%s", dtsStage36, len(bad), strings.Join(bad, "\n"))
	}
	return nil
}

func (st *dtsState) mainRepairs() (string, error) {
	if st.mainRepair != "" {
		return st.mainRepair, nil
	}
	b, err := st.section("### Main repairs (P-100)")
	st.mainRepair = b
	return b, err
}

// addedAlone checks that p is added by a one-parent commit of H whose diff
// adds only p, and returns that commit.
func (st *dtsState) addedAlone(p string) (string, error) {
	c, err := st.s.addedBy(p)
	if err != nil {
		return "", err
	}
	ps, _, err := st.s.commit(c)
	if err != nil {
		return "", err
	}
	if len(ps) != 1 {
		return "", fmt.Errorf("%s is added by %s, which has %d parents", p, c[:12], len(ps))
	}
	ns, err := st.s.nameStatus(c)
	if err != nil {
		return "", err
	}
	if len(ns) != 1 || ns[0] != "A\t"+p {
		return "", fmt.Errorf("%s is added by %s, whose diff is %q, not only A of it", p, c[:12], ns)
	}
	return c, nil
}

func (st *dtsState) stageFilesAllowed() error {
	mr, err := st.mainRepairs()
	if err != nil {
		return err
	}
	s9, err := st.s.squash(dtsS39)
	if err != nil {
		return err
	}
	lane := regexp.MustCompile(`^(?:interrupted/)?(?:lanerun-)?(?:win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z(?:-inner|-rehearse)?\.txt$`)
	refusal := regexp.MustCompile(`^(?:interrupted/)?(?:lockbusy|lockturn)-(?:win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z(?:-busy)?\.txt$`)
	gatelog := regexp.MustCompile(`^(gatetest|p125)-([0-9a-f]{7})-\d{8}T\d{4}Z\.txt$`)
	lanebase := regexp.MustCompile(`^lanebase-[0-9a-f]{7}\.txt$`)
	var bad []string
	for _, f := range st.stageFiles {
		rel, inRuns := strings.CutPrefix(f, dtsRuns)
		var why error
		switch {
		case f == dtsWorkflow:
		case inRuns && (lane.MatchString(rel) || refusal.MatchString(rel)):
		case inRuns && gatelog.MatchString(rel):
			m := gatelog.FindStringSubmatch(rel)
			cands, err := st.candidates()
			switch {
			case err != nil:
				why = err
			case !slices.ContainsFunc(cands, func(c dtsCand) bool { return c.hash[:7] == m[2] }):
				why = fmt.Errorf("its sha7 %s is that of no G or R the Main repairs (P-100) block names (%v)", m[2], cands)
			default:
				_, why = st.addedAlone(f)
			}
		case inRuns && lanebase.MatchString(rel):
			why = st.lanebaseOK(f, mr, s9)
		case f == dtsCoverage:
			why = st.coverageOK()
		default:
			why = errors.New("no rule admits it")
		}
		if why != nil {
			bad = append(bad, fmt.Sprintf("%s: %v", f, why))
		}
	}
	if !slices.Contains(st.stageFiles, dtsWorkflow) {
		bad = append(bad, dtsWorkflow+": not in the stage's diff")
	}
	if len(bad) > 0 {
		return fmt.Errorf("the stage's diff lists files no rule admits:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (st *dtsState) lanebaseOK(f, mr, s9 string) error {
	blob, err := st.s.show(st.s.head, f)
	if err != nil {
		return err
	}
	line := strings.TrimSuffix(blob, "\n")
	if strings.Contains(line, "\n") {
		return fmt.Errorf("it holds more than one line")
	}
	c, err := st.addedAlone(f)
	if err != nil {
		return err
	}
	if _, ae, _ := st.s.commit(c); ae != dtsEngineer {
		return fmt.Errorf("its commit %s is authored %s, not %s", c[:12], ae, dtsEngineer)
	}
	p108 := fmt.Sprintf("lane base (P-108): S9 %s, (m) %s, B %s", s9, dtsM, dtsB)
	switch {
	case line == p108:
		if !strings.Contains(mr, "G = `"+c+"`") {
			return fmt.Errorf("its commit %s is not the G the Main repairs (P-100) block names", c[:12])
		}
	case strings.HasPrefix(line, "lane base (P-106 (3)): MR "):
		m := regexp.MustCompile(`^lane base \(P-106 \(3\)\): MR ([0-9a-f]{40}), B ([0-9a-f]{40})$`).FindStringSubmatch(line)
		if m == nil || !strings.Contains(mr, "(ii)") || !strings.Contains(mr, m[1]) || !strings.Contains(mr, m[2]) {
			return fmt.Errorf("%q is not a P-106 (3) note the Main repairs (P-100) block names under case (ii)", line)
		}
		if err := st.s.cleanMerge(m[1]); err != nil {
			return fmt.Errorf("its MR is no clean Forge merge: %v", err)
		}
	default:
		return fmt.Errorf("its line %q is neither P-108 (7)'s %q nor a P-106 (3) note", line, p108)
	}
	return nil
}

func (st *dtsState) coverageOK() error {
	ns, err := st.s.git("diff", "--numstat", "refs/remotes/origin/main..."+st.s.head, "--", dtsCoverage)
	if err != nil {
		return err
	}
	if strings.TrimSpace(ns) != "0\t1\t"+dtsCoverage {
		return fmt.Errorf("its numstat is %q, want 0 1", strings.TrimSpace(ns))
	}
	d, err := st.s.git("diff", "-U0", "refs/remotes/origin/main..."+st.s.head, "--", dtsCoverage)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(dtsLF(d), "\n") {
		if strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---") && !strings.Contains(l, dtsSoffice) {
			return fmt.Errorf("it deletes %q, not the %s line", l, dtsSoffice)
		}
	}
	return nil
}

func (st *dtsState) noOtherGithub() error {
	for _, f := range st.stageFiles {
		if strings.HasPrefix(f, ".github/") && f != dtsWorkflow {
			return fmt.Errorf("the stage's diff lists %s", f)
		}
	}
	return nil
}

// ---- Scenario: The lanes run on a head that holds Stage 3.12's repair ----

func (st *dtsState) readyDesc() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	_, err := st.s.description()
	return err
}

func (st *dtsState) mainE() (string, error) {
	mr, err := st.mainRepairs()
	if err != nil {
		return "", err
	}
	m := dtsEMainRE.FindStringSubmatch(mr)
	if m == nil {
		return "", fmt.Errorf("the Main repairs (P-100) block names no E")
	}
	return m[1], nil
}

func (st *dtsState) pickThat() error {
	e, err := st.mainE()
	if err != nil {
		return err
	}
	desc, _ := st.s.description()
	if end, ok := dtsSection(desc, dtsEndHead); ok {
		st.hasEnd, st.ending = true, end
		st.p148 = strings.Contains(end, dtsT2None)
		m := dtsEEndRE.FindStringSubmatch(end)
		if m == nil {
			return fmt.Errorf("the Lanes end (P-139) block names no E")
		}
		if m[1] != e {
			return fmt.Errorf("the Lanes end (P-139) block's E %s is not the Main repairs (P-100) block's %s", m[1], e)
		}
		st.that = e
		fmt.Printf("    that commit = E %s (Lanes end (P-139) block; P-148: %v)\n", e, st.p148)
		return nil
	}
	var commits []string
	for _, lane := range []string{"win", "wsl"} {
		p, err := st.latestRecord(lane, "")
		if err != nil {
			return err
		}
		blob, err := st.s.show(st.s.head, p)
		if err != nil {
			return err
		}
		m := regexp.MustCompile(`(?m)^commit: ([0-9a-f]{40})\r?$`).FindStringSubmatch(blob)
		if m == nil {
			return fmt.Errorf("%s has no commit: line", p)
		}
		commits = append(commits, m[1])
	}
	if commits[0] != commits[1] {
		return fmt.Errorf("the latest win- and wsl- records name %s and %s", commits[0], commits[1])
	}
	st.that = commits[0]
	fmt.Printf("    that commit = %s (the latest win- and wsl- records)\n", st.that)
	return nil
}

// latestRecord is the latest top-level <lane>-<e7>-<stamp>.txt record under
// runs/ (any e7 when e7 is empty).
func (st *dtsState) latestRecord(lane, e7 string) (string, error) {
	sha := `[0-9a-f]{7}`
	if e7 != "" {
		sha = e7
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(dtsRuns) + lane + `-` + sha + `-\d{8}T\d{4}Z\.txt$`)
	best, bt := "", time.Time{}
	for _, p := range st.s.runs {
		if !re.MatchString(p) {
			continue
		}
		if t, _, _ := dtsStamp(dtsBase(p)); best == "" || t.After(bt) {
			best, bt = p, t
		}
	}
	if best == "" {
		return "", fmt.Errorf("H holds no %s- record under %s", lane, dtsRuns)
	}
	return best, nil
}

func (st *dtsState) thatHolds() error {
	s312, err := st.s.squash(dtsS312)
	if err != nil {
		return err
	}
	s9, err := st.s.squash(dtsS39)
	if err != nil {
		return err
	}
	for _, c := range []string{s312, dtsB, s9} {
		if err := st.s.mustAncestor(c, st.that); err != nil {
			return err
		}
	}
	return nil
}

func (st *dtsState) thatSelected() error {
	mr, err := st.mainRepairs()
	if err != nil {
		return err
	}
	for _, never := range []string{dtsB, dtsM} {
		if st.that == never {
			return fmt.Errorf("that commit is %s", never[:8])
		}
	}
	if st.s.cleanMerge(st.that) == nil {
		return fmt.Errorf("that commit %s is a clean Forge merge", st.that[:12])
	}
	if e, err := st.mainE(); err != nil || e != st.that {
		return fmt.Errorf("the Main repairs (P-100) block's E is %q, not that commit %s (%v)", e, st.that, err)
	}
	cands, err := st.candidates()
	if err != nil {
		return err
	}
	g := cands[0]
	chain, err := st.s.lines("rev-list", "--first-parent", g.hash+"^1.."+st.s.head)
	if err != nil {
		return err
	}
	pos := map[string]int{} // 0 is H, the newest
	for i, c := range chain {
		pos[c] = i
	}
	named := map[string]bool{}
	for _, c := range cands {
		if _, ok := pos[c.hash]; !ok {
			return fmt.Errorf("%s %s is not on the first-parent chain %s^1..H", c.kind, c.hash[:12], g.hash[:12])
		}
		named[c.hash] = true
	}
	// An R is a one-parent commit after G that changes a file of the stage's
	// own diff; the block must name each one. Under a Lanes end block, commits
	// after its record commit are P-148 (4)'s and select no new E.
	stop := 0
	if st.hasEnd {
		k, err := st.recordsCommit(st.that, st.that[:7])
		if err != nil {
			return err
		}
		stop = pos[k]
	}
	for _, c := range chain[stop:pos[g.hash]] {
		if named[c] || st.s.cleanMerge(c) == nil {
			continue
		}
		fs, err := st.s.lines("diff", "--name-only", c+"^1", c)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(fs, func(f string) bool { return f == dtsWorkflow || f == dtsCoverage }) {
			return fmt.Errorf("%s after G changes the stage's own diff %q but the Main repairs (P-100) block names it as no R", c[:12], fs)
		}
	}
	var eligible []dtsCand
	for i, c := range cands {
		var why error
		if c.kind == "G" {
			why = st.eligibleG(c.hash)
		} else {
			why = st.eligibleR(c.hash, g.hash, cands[:i])
		}
		if why != nil {
			fmt.Printf("    %s %s: not eligible: %v\n", c.kind, c.hash[:12], why)
			continue
		}
		fmt.Printf("    %s %s: eligible (P-108 (5%s))\n", c.kind, c.hash[:12], map[string]string{"G": "a", "R": "b"}[c.kind])
		eligible = append(eligible, c)
	}
	if len(eligible) == 0 {
		return fmt.Errorf("no candidate the Main repairs (P-100) block names is eligible, so P-108 (5c) selects no E")
	}
	sel := slices.MinFunc(eligible, func(a, b dtsCand) int { return pos[a.hash] - pos[b.hash] })
	if sel.hash != st.that {
		return fmt.Errorf("P-108 (5c) selects %s %s, the newest eligible candidate, not that commit %s", sel.kind, sel.hash[:12], st.that[:12])
	}
	rule := map[string]string{"G": "P-108 (5a) is met", "R": "P-108 (5b)"}[sel.kind]
	for _, l := range strings.Split(mr, "\n") {
		if dtsEMainRE.MatchString(l) && strings.Contains(l, rule) {
			fmt.Printf("    that commit is %s, selected under P-108 (5c)\n", sel.kind)
			return nil
		}
	}
	return fmt.Errorf("the block's E line does not state %q for that commit", rule)
}

type dtsCand struct{ kind, hash string }

// candidates is G and each R the Main repairs (P-100) block names, G first,
// each with the kind P-108 (5c) gives it.
func (st *dtsState) candidates() ([]dtsCand, error) {
	mr, err := st.mainRepairs()
	if err != nil {
		return nil, err
	}
	var cs []dtsCand
	for _, m := range dtsCandRE.FindAllStringSubmatch(mr, -1) {
		want := map[string]string{"G": "base note (P-108)", "R": "repair (P-108 (5b))"}[m[1]]
		if m[3] != want {
			return nil, fmt.Errorf("%s %s has kind %q, want %q", m[1], m[2][:12], m[3], want)
		}
		if slices.ContainsFunc(cs, func(c dtsCand) bool { return c.hash == m[2] }) {
			continue
		}
		cs = append(cs, dtsCand{m[1], m[2]})
	}
	if len(cs) == 0 || cs[0].kind != "G" || slices.ContainsFunc(cs[1:], func(c dtsCand) bool { return c.kind == "G" }) {
		return nil, fmt.Errorf("the Main repairs (P-100) block names candidates %v, want one G first and then any R", cs)
	}
	return cs, nil
}

// heldBy checks that S9, (m), B and S (P-100 (3), P-61) are ancestors of c and
// that c's coverage.go has no soffice entry.
func (st *dtsState) heldBy(c string) error {
	s9, err := st.s.squash(dtsS39)
	if err != nil {
		return err
	}
	s312, err := st.s.squash(dtsS312)
	if err != nil {
		return err
	}
	for _, a := range []string{s9, dtsM, dtsB, s312} {
		if err := st.s.mustAncestor(a, c); err != nil {
			return err
		}
	}
	return st.s.sofficeGone(c)
}

// namedGateLogs checks every gatetest- or p125- log of c the block names.
func (st *dtsState) namedGateLogs(c string) error {
	mr, _ := st.mainRepairs()
	re := regexp.MustCompile(`\b(gatetest|p125)-` + c[:7] + `-\d{8}T\d{4}Z\.txt`)
	for _, n := range slices.Compact(slices.Sorted(slices.Values(re.FindAllString(mr, -1)))) {
		if err := st.gateLogOK(c, n); err != nil {
			return err
		}
	}
	return nil
}

// eligibleG is P-108 (5a) as the repository shows it.
func (st *dtsState) eligibleG(g string) error {
	ps, ae, err := st.s.commit(g)
	if err != nil {
		return err
	}
	if len(ps) != 1 || ae != dtsEngineer {
		return fmt.Errorf("it has %d parents and author %s, want one and %s", len(ps), ae, dtsEngineer)
	}
	ns, err := st.s.nameStatus(g)
	if err != nil {
		return err
	}
	if len(ns) != 1 || !regexp.MustCompile(`^A\t`+regexp.QuoteMeta(dtsRuns)+`lanebase-[0-9a-f]{7}\.txt$`).MatchString(ns[0]) {
		return fmt.Errorf("its diff is %q, not only A of one lanebase- path", ns)
	}
	if err := st.heldBy(g); err != nil {
		return err
	}
	return st.namedGateLogs(g)
}

// eligibleR is P-108 (5b) as the repository shows it; earlier is the
// candidates named before r.
func (st *dtsState) eligibleR(r, g string, earlier []dtsCand) error {
	ps, ae, err := st.s.commit(r)
	if err != nil {
		return err
	}
	if len(ps) != 1 || ae != dtsEngineer {
		return fmt.Errorf("it has %d parents and author %s, want one and %s", len(ps), ae, dtsEngineer)
	}
	fs, err := st.s.lines("diff", "--name-only", r+"^1", r)
	if err != nil {
		return err
	}
	if len(fs) == 0 || slices.ContainsFunc(fs, func(f string) bool { return f != dtsWorkflow && f != dtsCoverage }) {
		return fmt.Errorf("its diff %q names files outside the stage's own diff", fs)
	}
	if err := st.s.mustAncestor(g, r); err != nil {
		return err
	}
	gns, err := st.s.nameStatus(g)
	if err != nil || len(gns) != 1 {
		return fmt.Errorf("G's base note: %q, %v", gns, err)
	}
	if _, err := st.s.git("diff", "--exit-code", g, r, "--", strings.TrimPrefix(gns[0], "A\t")); err != nil {
		return fmt.Errorf("G's base note differs at it: %v", err)
	}
	if err := st.heldBy(r); err != nil {
		return err
	}
	var c7s []string
	isR := map[string]bool{}
	for _, c := range earlier {
		c7s = append(c7s, c.hash[:7])
		isR[c.hash] = c.kind == "R"
	}
	between, err := st.s.lines("rev-list", "--first-parent", g+".."+r+"^1")
	if err != nil {
		return err
	}
	ev := regexp.MustCompile(`^(?:A|R100\t\S+)\t` + regexp.QuoteMeta(dtsRuns) + `(?:interrupted/)?\S*-(` + strings.Join(c7s, "|") + `)-\S*$`)
	for _, c := range between {
		if isR[c] || st.s.cleanMerge(c) == nil {
			continue
		}
		cps, _, err := st.s.commit(c)
		if err != nil {
			return err
		}
		ns, err := st.s.nameStatus(c)
		if err != nil {
			return err
		}
		ok := len(cps) == 1 && len(ns) > 0
		for _, l := range ns {
			ok = ok && ev.MatchString(l)
		}
		if !ok {
			return fmt.Errorf("%s between G and it is no earlier R, clean Forge merge or evidence commit of an earlier candidate: %q", c[:12], ns)
		}
	}
	return st.namedGateLogs(r)
}

func (st *dtsState) noSoffice() error {
	return st.s.sofficeGone(st.that)
}

// sofficeGone is P-100 (2)'s grep: c's coverage.go names no soffice entry.
func (s *dtsSuite) sofficeGone(c string) error {
	out, err := s.git("grep", "-F", dtsSoffice, c, "--", dtsCoverage)
	var ee *exec.ExitError
	if err != nil && errors.As(err, &ee) && ee.ExitCode() == 1 {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("git grep at %s prints:\n%s", c[:12], strings.TrimSpace(out))
}

func (st *dtsState) gateFailures() error {
	b, err := st.section("### Gate failures outside the diff (P-108)")
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`(?i)both red runs on[^\n]*` + dtsM[:8] + `[^\n]*not accepted`).MatchString(b) {
		return fmt.Errorf("the block does not name both red runs on %s as not accepted", dtsM[:8])
	}
	for _, run := range []string{"- First run:", "- Retry:"} {
		if !strings.Contains(b, run) {
			return fmt.Errorf("the block names no %q run", strings.TrimPrefix(run, "- "))
		}
	}
	return nil
}

func (st *dtsState) namesMorMR() error {
	mr, err := st.mainRepairs()
	if err != nil {
		return err
	}
	if regexp.MustCompile("\\(m\\) = `[0-9a-f]{40}`").MatchString(mr) || regexp.MustCompile("\\bMR\\b = `[0-9a-f]{40}`").MatchString(mr) {
		return nil
	}
	return fmt.Errorf("the Main repairs (P-100) block names neither (m) nor MR")
}

func (st *dtsState) gateLogs() error {
	mr, err := st.mainRepairs()
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`\b(gatetest|p125)-` + st.that[:7] + `-\d{8}T\d{4}Z\.txt`)
	names := slices.Compact(slices.Sorted(slices.Values(re.FindAllString(mr, -1))))
	if strings.Contains(mr, "covered (P-125)") && !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "p125-") }) {
		return fmt.Errorf("the block names that commit's src/harness gate covered (P-125) but no p125- log")
	}
	for _, n := range names {
		if err := st.gateLogOK(st.that, n); err != nil {
			return err
		}
		fmt.Printf("    %s: commit %s, tree clean, passing\n", n, st.that[:12])
	}
	return nil
}

// gateLogOK checks that the gatetest- or p125- log n is committed under runs/
// at H and passes on c (P-126 (1), (2)).
func (st *dtsState) gateLogOK(c, n string) error {
	blob, err := st.s.show(st.s.head, dtsRuns+n)
	if err != nil {
		return fmt.Errorf("%s is not committed under runs/: %v", n, err)
	}
	ls := dtsLines(dtsLF(blob))
	if !slices.Contains(ls, "commit: "+c) || !slices.Contains(ls, "tree: clean") {
		return fmt.Errorf("%s lacks commit: %s or tree: clean", n, c)
	}
	if strings.HasPrefix(n, "gatetest-") {
		if !slices.ContainsFunc(ls, func(l string) bool {
			return regexp.MustCompile(`^ok\s+github\.com/smartpcr/agent-plugin/tools/harness-gate\s`).MatchString(l)
		}) {
			return fmt.Errorf("%s has no ok line of the root package", n)
		}
		for _, l := range ls {
			if strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "panic:") {
				return fmt.Errorf("%s holds %q", n, l)
			}
		}
		if len(ls) == 0 || ls[len(ls)-1] != "exit: 0" {
			return fmt.Errorf("%s does not end exit: 0", n)
		}
		return nil
	}
	for _, l := range ls {
		if strings.HasPrefix(l, "exit:") && l != "exit: 0" {
			return fmt.Errorf("%s holds %q", n, l)
		}
	}
	return nil
}

func (st *dtsState) records() error {
	if st.hasEnd {
		if st.p148 {
			fmt.Printf("    the Lanes end (P-139) block holds %s: these clauses are the P-148 scenario's\n", dtsT2None)
		} else {
			fmt.Printf("    the Lanes end (P-139) block is present: these clauses are the P-139 scenario's\n")
		}
		return nil
	}
	e7 := st.that[:7]
	win, err := st.latestRecord("win", e7)
	if err != nil {
		return err
	}
	wsl, err := st.latestRecord("wsl", e7)
	if err != nil {
		return err
	}
	desc, _ := st.s.description()
	figure := regexp.MustCompile(`^coverage: github\.com/smartpcr/agent-plugin/src/harness/internal/` + regexp.QuoteMeta(dtsSoffice) + ` (\d+(?:\.\d+)?)%$`)
	for _, p := range []string{win, wsl} {
		blob, err := st.s.show(st.s.head, p)
		if err != nil {
			return err
		}
		ls := dtsLines(dtsLF(blob))
		fig := -1.0
		for _, l := range ls {
			if m := figure.FindStringSubmatch(l); m != nil {
				fig, _ = strconv.ParseFloat(m[1], 64)
			}
			if strings.HasSuffix(l, "(CoverageDebt pin)") || strings.HasSuffix(l, "remove its CoverageDebt entry") {
				return fmt.Errorf("%s holds %q", p, l)
			}
		}
		if fig < 85 {
			return fmt.Errorf("%s's %s figure is %v, want at least 85", p, dtsSoffice, fig)
		}
		passed := slices.Contains(ls, "harness-gate: PASSED all 14 gates")
		if p == wsl {
			if !passed {
				return fmt.Errorf("%s does not end harness-gate: PASSED all 14 gates", p)
			}
			reh, err := st.s.show(st.s.head, strings.TrimSuffix(p, ".txt")+"-rehearse.txt")
			if err != nil || !dtsHasLine(dtsLF(reh), "exit: 0") {
				return fmt.Errorf("%s's rehearsal record has no exit: 0 (%v)", p, err)
			}
			continue
		}
		for _, g := range []string{"coverage", "budget"} {
			if !slices.ContainsFunc(ls, func(l string) bool { return strings.HasPrefix(l, "harness-gate: PASS "+g+" ") }) {
				return fmt.Errorf("%s's %s gate does not print harness-gate: PASS", p, g)
			}
		}
		accepted := slices.ContainsFunc(dtsAcceptedBlocks(desc), func(b string) bool { return strings.Contains(b, dtsBase(p)) })
		if !passed && !accepted {
			return fmt.Errorf("%s neither passes nor is accepted under P-45", p)
		}
	}
	return nil
}

func (st *dtsState) superseded() error {
	b, err := st.section("### Superseded lane records of")
	if err != nil {
		return err
	}
	if !strings.Contains(b, "superseded by P-61") {
		return fmt.Errorf("the block does not say superseded by P-61")
	}
	for _, n := range dtsSuperseded {
		if !strings.Contains(b, "`"+n+"`") {
			return fmt.Errorf("the block does not name %s", n)
		}
		if !slices.Contains(st.s.runs, dtsRuns+n) {
			return fmt.Errorf("%s is not committed under runs/", n)
		}
	}
	return nil
}

// diagFence is the Diagnostic baseline block's four-backtick fence lines.
func (st *dtsState) diagFence() ([]string, string, error) {
	b, err := st.section("### Diagnostic baseline")
	if err != nil {
		return nil, "", err
	}
	var fence []string
	in, closed := false, false
	for _, l := range strings.Split(b, "\n") {
		switch {
		case !in && !closed && strings.TrimSpace(l) == "````":
			in = true
		case in && strings.TrimSpace(l) == "````":
			in, closed = false, true
		case in:
			fence = append(fence, l)
		}
	}
	if !closed {
		return nil, "", fmt.Errorf("the Diagnostic baseline block has no closed four-backtick fence")
	}
	return fence, b, nil
}

func (st *dtsState) diagBaseline() error {
	fence, b, err := st.diagFence()
	if err != nil {
		return err
	}
	var header string
	for _, l := range strings.Split(b, "\n") {
		if strings.Contains(l, "`"+dtsDiagLog+"`") && strings.Contains(l, "lines") {
			header = l
			break
		}
	}
	if header == "" {
		return fmt.Errorf("the block has no header line naming %s", dtsDiagLog)
	}
	for _, want := range []string{"1721 lines", dtsDiagSHA, "511 to 1721", "996 lines beginning `ok `"} {
		if !strings.Contains(header, want) {
			return fmt.Errorf("the header line lacks %q: %s", want, header)
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(fence, "\n") + "\n"))
	if got := strings.ToUpper(hex.EncodeToString(sum[:])); got != dtsFenceSHA {
		return fmt.Errorf("the fence's %d lines hash to %s, want %s", len(fence), got, dtsFenceSHA)
	}
	return nil
}

func (st *dtsState) diagNotCommitted() error {
	fence, _, err := st.diagFence()
	if err != nil {
		return err
	}
	files, err := st.s.lines("diff", "--name-only", "refs/remotes/origin/main..."+st.s.head)
	if err != nil {
		return err
	}
	// Lines only the diagnostic run prints: its wrapper's exit line, its
	// ten-gate summary and its log's name.
	var marks []string
	for _, l := range fence {
		if strings.HasPrefix(l, "diag-exit:") || strings.Contains(l, "ran 10 of 10 gates") {
			marks = append(marks, l)
		}
	}
	marks = append(marks, "dhs310m5-diag")
	whole := strings.Join(fence, "\n")
	for _, f := range files {
		if strings.Contains(f, "diag") {
			return fmt.Errorf("the stage's diff lists %s", f)
		}
		blob, err := st.s.show(st.s.head, f)
		if err != nil {
			continue // deleted at H
		}
		blob = dtsLF(blob)
		if strings.Contains(blob, whole) {
			return fmt.Errorf("%s holds the diagnostic log's quoted lines", f)
		}
		for _, m := range marks {
			if dtsHasLine(blob, m) || (m == "dhs310m5-diag" && strings.Contains(blob, m)) {
				return fmt.Errorf("%s holds %q of the diagnostic log", f, m)
			}
		}
	}
	return nil
}

// recordsCommit is the newest first-parent non-merge commit after from that
// adds a top-level win- or wsl- record of e7.
func (st *dtsState) recordsCommit(from, e7 string) (string, error) {
	ls, err := st.s.lines(append([]string{"log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", from + ".." + st.s.head, "--"},
		":(glob)"+dtsRuns+"win-"+e7+"-*", ":(glob)"+dtsRuns+"wsl-"+e7+"-*")...)
	if err != nil {
		return "", err
	}
	if len(ls) == 0 {
		return "", fmt.Errorf("no commit after %s adds a win- or wsl- record of %s under runs/", from[:12], e7)
	}
	return ls[0], nil
}

func (st *dtsState) chainAfterThat() error {
	e7 := st.that[:7]
	k, err := st.recordsCommit(st.that, e7)
	if err != nil {
		return err
	}
	cs, err := st.s.lines("rev-list", "--first-parent", st.that+".."+k)
	if err != nil {
		return err
	}
	of := regexp.MustCompile(`^A\t` + regexp.QuoteMeta(dtsRuns) + `(?:interrupted/)?[a-z0-9]+(?:-(?:win|wsl))?-` + e7 + `-\d{8}T\d{4}Z(?:-[a-z]+)?\.txt$`)
	for _, c := range cs {
		if c == k {
			continue
		}
		if st.s.cleanMerge(c) == nil {
			continue
		}
		ps, ae, err := st.s.commit(c)
		if err != nil {
			return err
		}
		ns, err := st.s.nameStatus(c)
		if err != nil {
			return err
		}
		ok := len(ps) == 1 && ae == dtsEngineer && len(ns) > 0
		for _, l := range ns {
			ok = ok && of.MatchString(l)
		}
		if !ok {
			return fmt.Errorf("%s between that commit and the records commit %s is neither a clean Forge merge nor a refusal, record or gate-run log commit of %s: parents %d, author %s, diff %q",
				c[:12], k[:12], e7, len(ps), ae, ns)
		}
	}
	fmt.Printf("    records commit %s; %d first-parent commits after that commit checked\n", k[:12], len(cs))
	return nil
}

// ---- Scenario: lane tries over two spans (P-139) ----

func (st *dtsState) eAndP0() error {
	e, err := st.mainE()
	if err != nil {
		return err
	}
	st.e, st.e7 = e, e[:7]
	ls, err := st.s.lines("log", "--first-parent", "--reverse", "--format=%H", "-S", dtsTriesHead, st.s.head, "--", dtsPlan)
	if err != nil {
		return err
	}
	if len(ls) > 0 {
		st.p0 = ls[0]
	}
	fmt.Printf("    E = %s, P0 = %q\n", st.e, st.p0)
	return nil
}

func (st *dtsState) eLogs() error {
	st.logs = st.s.eLogs(st.e7)
	if len(st.logs) == 0 {
		return fmt.Errorf("H holds no refusal or outer lanerun- log of %s", st.e7)
	}
	fmt.Printf("    %d committed refusal and outer lanerun- logs of %s\n", len(st.logs), st.e7)
	return nil
}

func (st *dtsState) readTries() error {
	var err error
	if st.tries, err = st.section(dtsTriesHead); err != nil {
		return err
	}
	if st.refusals, err = st.section("### Lock refusals (P-64)"); err != nil {
		return err
	}
	desc, _ := st.s.description()
	st.ending, st.hasEnd = dtsSection(desc, dtsEndHead)
	st.p148 = st.hasEnd && strings.Contains(st.ending, dtsT2None)
	for _, l := range st.logs {
		if !l.refusal {
			continue
		}
		if l.added, err = st.s.addedBy(l.path); err != nil {
			return err
		}
		if st.p0 != "" {
			if l.beforeP0, err = st.s.ancestor(l.added, st.p0); err != nil {
				return err
			}
		}
	}
	if err := st.link(); err != nil {
		return err
	}
	var refs []*dtsLog
	for _, l := range st.logs {
		if l.refusal {
			refs = append(refs, l)
		}
	}
	st.t1 = dtsBound(refs)
	if st.t1 != nil {
		var after []*dtsLog
		for _, r := range refs {
			if r.stamp.After(st.t1.stamp) {
				after = append(after, r)
			}
		}
		if len(after) > 0 {
			st.f2 = after[0]
		}
		st.t = dtsBound(after)
	}
	fmt.Printf("    %d entries; T1 %v, F2 %v, T %v\n", len(st.entries), dtsName(st.t1), dtsName(st.f2), dtsName(st.t))
	return nil
}

func dtsName(l *dtsLog) string {
	if l == nil {
		return "none"
	}
	return l.name
}

// link classes E's refusals as the Lock refusals (P-64) block does and ties
// each entry of the Lane tries on E (P-139) block to its committed log.
func (st *dtsState) link() error {
	if err := dtsClassify(st.logs, st.refusals); err != nil {
		return err
	}
	st.entries = dtsEntries(st.tries)
	if len(st.entries) == 0 {
		return fmt.Errorf("the Lane tries on E (P-139) block has no entry")
	}
	byName := map[string]*dtsLog{}
	for _, l := range st.logs {
		byName[l.name] = l
	}
	for i, e := range st.entries {
		e.log = byName[e.name]
		if e.log == nil {
			return fmt.Errorf("entry %d names %s, no committed refusal or outer lanerun- log of %s", e.n, e.name, st.e7)
		}
		if e.log.entry < 0 {
			e.log.entry = i
		}
	}
	return nil
}

// dtsSpanCounts is the held, undeclared and -busy refusals among logs whose
// name stamps lie from from to to, both included (P-139 (3)).
func dtsSpanCounts(logs []*dtsLog, from, to *dtsLog) [3]int {
	var c [3]int
	if from == nil || to == nil {
		return c
	}
	for _, r := range logs {
		if !r.refusal || r.stamp.Before(from.stamp) || r.stamp.After(to.stamp) {
			continue
		}
		switch r.class {
		case "held":
			c[0]++
		case "undeclared":
			c[1]++
		case "-busy":
			c[2]++
		}
	}
	return c
}

var dtsCountsRE = regexp.MustCompile("(\\d+) held, (\\d+) undeclared, (\\d+) `-busy`")

// dtsBlockCounts is the held, undeclared and -busy counts the Lanes end block
// gives on its one count line naming tag ("Span 1" or "Span 2").
func dtsBlockCounts(block, tag string) ([3]int, error) {
	var got [][3]int
	for _, l := range strings.Split(block, "\n") {
		if !strings.Contains(l, tag) {
			continue
		}
		if m := dtsCountsRE.FindStringSubmatch(l); m != nil {
			var c [3]int
			for i := range c {
				c[i], _ = strconv.Atoi(m[i+1])
			}
			got = append(got, c)
		}
	}
	if len(got) != 1 {
		return [3]int{}, fmt.Errorf("the Lanes end (P-139) block gives %d held, undeclared and -busy count lines for %s, want one", len(got), tag)
	}
	return got[0], nil
}

// dtsLaneFileRE is a lane file of P-139 (2): a win-, wsl- or rehearsal record,
// or an outer or -inner lanerun- log, under runs/ or runs/interrupted/.
var dtsLaneFileRE = regexp.MustCompile(`^(?:interrupted/)?(lanerun-)?(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-inner|-rehearse)?\.txt$`)

type dtsLaneFile struct {
	path, lane, span string
	attempt          int
	added            bool // added by the Lanes end record commit
}

// laneFiles is every lane file of E at H, each with the attempt and span of
// the entry of the acquired try whose outer lanerun- log shares its lane and
// stamp, and whether it is among added.
func (st *dtsState) laneFiles(added []string) ([]dtsLaneFile, error) {
	outer := map[string]*dtsEntry{}
	for _, e := range st.entries {
		if e.log != nil && !e.log.refusal {
			outer[e.log.lane+" "+e.log.stampText] = e
		}
	}
	att := regexp.MustCompile(`^([1-3]) of 3 \((win|wsl)\)$`)
	var fs []dtsLaneFile
	for _, p := range st.s.runs {
		m := dtsLaneFileRE.FindStringSubmatch(strings.TrimPrefix(p, dtsRuns))
		if m == nil || m[3] != st.e7 {
			continue
		}
		e := outer[m[2]+" "+m[4]]
		if e == nil {
			return nil, fmt.Errorf("lane file %s belongs to no entry of an outer lanerun- log of lane %s stamped %s", p, m[2], m[4])
		}
		a, sp := e.get("attempt"), e.get("span")
		var am []string
		if len(a) == 1 {
			am = att.FindStringSubmatch(a[0])
		}
		if am == nil || am[2] != m[2] || len(sp) != 1 {
			return nil, fmt.Errorf("entry %d of lane file %s reads attempt: %q and span: %q", e.n, p, a, sp)
		}
		k, _ := strconv.Atoi(am[1])
		fs = append(fs, dtsLaneFile{path: p, lane: m[2], span: sp[0], attempt: k, added: slices.Contains(added, p)})
	}
	return fs, nil
}

// dtsCheckLaneFiles checks that the Lanes end block lists each of files once,
// with its lane, attempt, span, "not accepted" and the commit mark the
// evidence gives it, and lists no other lane file of e7.
func dtsCheckLaneFiles(block, e7 string, files []dtsLaneFile) error {
	listed := map[string]string{}
	for _, l := range strings.Split(block, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "- `") {
			continue
		}
		m := dtsRunsRefs.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if lm := dtsLaneFileRE.FindStringSubmatch(strings.TrimPrefix(m[1], dtsRuns)); lm == nil || lm[3] != e7 {
			continue
		}
		if _, dup := listed[m[1]]; dup {
			return fmt.Errorf("the Lanes end (P-139) block lists %s twice", m[1])
		}
		listed[m[1]] = l
	}
	words := map[string]string{"win": "Windows, ", "wsl": "WSL, "}
	for _, f := range files {
		l, ok := listed[f.path]
		if !ok {
			return fmt.Errorf("the Lanes end (P-139) block does not list lane file %s", f.path)
		}
		delete(listed, f.path)
		mark, other := "committed earlier", "added by the Lanes end record commit"
		if f.added {
			mark, other = other, mark
		}
		for _, want := range []string{words[f.lane], fmt.Sprintf("attempt %d of 3", f.attempt), "span " + f.span + ",", "not accepted", mark} {
			if !strings.Contains(l, want) {
				return fmt.Errorf("the block's line for %s lacks %q, which the evidence gives it: %s", f.path, want, strings.TrimSpace(l))
			}
		}
		if strings.Contains(l, other) {
			return fmt.Errorf("the block marks %s %q, but the evidence says %q", f.path, other, mark)
		}
	}
	if len(listed) > 0 {
		return fmt.Errorf("the Lanes end (P-139) block lists %q, no lane files of %s at H", slices.Sorted(maps.Keys(listed)), e7)
	}
	return nil
}

func (st *dtsState) p0Named() error {
	if st.p0 == "" {
		return fmt.Errorf("no first-parent commit of H adds %q to %s", dtsTriesHead, dtsPlan)
	}
	if !strings.Contains(st.tries, st.p0) {
		return fmt.Errorf("the Lane tries on E (P-139) block does not name P0 %s", st.p0)
	}
	return nil
}

func (st *dtsState) entryPerLog() error {
	count := map[string]int{}
	for _, e := range st.entries {
		count[e.name]++
	}
	for _, l := range st.logs {
		if count[l.name] != 1 {
			return fmt.Errorf("%s is named by %d entries, want exactly one", l.path, count[l.name])
		}
	}
	var prev time.Time
	for _, e := range st.entries {
		t, _, ok := dtsStamp(e.name)
		if !ok {
			return fmt.Errorf("entry %d's log %s has no name stamp", e.n, e.name)
		}
		if t.Before(prev) {
			return fmt.Errorf("entry %d's stamp %s is before the previous entry's", e.n, t.Format("20060102T1504Z"))
		}
		prev = t
	}
	return nil
}

func (st *dtsState) captured(e *dtsEntry) bool { return !e.log.refusal || !e.log.beforeP0 }

func (st *dtsState) capturedLines() error {
	var prev time.Time
	for _, e := range st.entries {
		if !st.captured(e) {
			continue
		}
		ls, ps, inv := e.get("launcher started"), e.get("pid"), e.get("invocation")
		if len(ls) != 1 || len(ps) != 1 || len(inv) != 1 {
			return fmt.Errorf("entry %d (%s) holds %d launcher started:, %d pid: and %d invocation: lines, want one each", e.n, e.name, len(ls), len(ps), len(inv))
		}
		if _, err := strconv.Atoi(ps[0]); err != nil {
			return fmt.Errorf("entry %d's pid: %q is no number", e.n, ps[0])
		}
		want := dtsLanerun + st.e7 + "-" + e.log.lane + " --wait 0s --hold 240m"
		if !strings.Contains(inv[0], want) {
			return fmt.Errorf("entry %d's invocation: does not hold %q", e.n, want)
		}
		t, err := time.Parse(time.RFC3339, ls[0])
		if err != nil {
			return fmt.Errorf("entry %d's launcher started: %q is no UTC stamp", e.n, ls[0])
		}
		if !t.After(prev) {
			return fmt.Errorf("entry %d's launcher started: %s does not rise", e.n, ls[0])
		}
		prev = t
	}
	return nil
}

func (st *dtsState) notCaptured() error {
	const nc = "not captured (before P-139)"
	for _, e := range st.entries {
		if st.captured(e) {
			for _, f := range e.fields {
				if strings.Contains(f[1], "not captured") {
					return fmt.Errorf("entry %d (%s) says %s: %s but is captured", e.n, e.name, f[0], f[1])
				}
			}
			continue
		}
		if !slices.Equal(e.get("launcher started"), []string{nc}) || !slices.Equal(e.get("invocation"), []string{nc}) || len(e.get("pid")) != 0 {
			return fmt.Errorf("entry %d (%s), added before P0, does not read launcher started: and invocation: %s with no pid: line", e.n, e.name, nc)
		}
	}
	return nil
}

func (st *dtsState) results() error {
	for _, e := range st.entries {
		rs := e.get("result")
		if len(rs) != 1 {
			return fmt.Errorf("entry %d (%s) holds %d result: lines, want one", e.n, e.name, len(rs))
		}
		r := rs[0]
		if e.log.refusal {
			if !regexp.MustCompile(`^exit \d+, \S`).MatchString(r) {
				return fmt.Errorf("entry %d's result: %q is not exit <code>, <case>", e.n, r)
			}
			continue
		}
		if r == "running" {
			return fmt.Errorf("entry %d still reads result: running", e.n)
		}
		blob, err := st.s.show(st.s.head, e.log.path)
		if err != nil {
			return err
		}
		want, err := dtsOuterResult(blob)
		if err != nil {
			return fmt.Errorf("entry %d's log %s: %v", e.n, e.log.path, err)
		}
		if r != want && !strings.HasPrefix(r, want+", ") {
			return fmt.Errorf("entry %d's result: %q, want it to begin %q (read from %s)", e.n, r, want, e.log.path)
		}
	}
	return nil
}

func (st *dtsState) attempts() error {
	n := map[string]int{}
	for _, e := range st.entries {
		at := e.get("attempt")
		acquired := false
		if !e.log.refusal {
			blob, err := st.s.show(st.s.head, e.log.path)
			if err != nil {
				return err
			}
			acquired = strings.Contains(blob, "\nlanerun: acquired after ") || strings.HasPrefix(blob, "lanerun: acquired after ")
		}
		if !acquired {
			if len(at) != 0 {
				return fmt.Errorf("entry %d (%s) acquired no lock but reads attempt: %s", e.n, e.name, at[0])
			}
			continue
		}
		n[e.log.lane]++
		want := fmt.Sprintf("%d of 3 (%s)", n[e.log.lane], e.log.lane)
		if n[e.log.lane] > 3 {
			return fmt.Errorf("entry %d is %s's attempt %d, over three", e.n, e.log.lane, n[e.log.lane])
		}
		if !slices.Equal(at, []string{want}) {
			return fmt.Errorf("entry %d (%s) reads attempt: %q, want exactly %q", e.n, e.name, at, want)
		}
	}
	return nil
}

func (st *dtsState) spans() error {
	t1 := len(st.entries)
	if st.t1 != nil {
		t1 = st.t1.entry
	}
	for i, e := range st.entries {
		want := "1"
		if i > t1 {
			want = "2"
		}
		if got := e.get("span"); !slices.Equal(got, []string{want}) {
			return fmt.Errorf("entry %d (%s) reads span: %q, want exactly %q", e.n, e.name, got, want)
		}
		for _, inv := range e.get("invocation") {
			if strings.HasPrefix(inv, "not captured") {
				continue
			}
			if !strings.Contains(inv, "--ticket "+st.e7+"-"+e.log.lane+" ") {
				return fmt.Errorf("entry %d's invocation does not name --ticket %s-%s", e.n, st.e7, e.log.lane)
			}
		}
	}
	return nil
}

func (st *dtsState) refusalNames() []string {
	var ns []string
	for _, l := range st.logs {
		if l.refusal {
			ns = append(ns, l.name)
		}
	}
	return ns
}

func (st *dtsState) t1Rule() error {
	marked := dtsMarked(st.refusals, dtsSpan1Mark, st.refusalNames())
	if st.t1 == nil {
		if len(marked) != 0 {
			return fmt.Errorf("no refusal reaches span 1's bound, yet %q are marked %s", marked, dtsSpan1Mark)
		}
		return nil
	}
	if !slices.Equal(marked, []string{st.t1.name}) {
		return fmt.Errorf("the logs marked %s are %q, want only T1 %s", dtsSpan1Mark, marked, st.t1.name)
	}
	for i, e := range st.entries {
		if i > st.t1.entry && e.log.refusal && !e.log.stamp.After(st.t1.stamp) {
			return fmt.Errorf("refusal log %s, stamped up to T1, lies after T1's entry", e.name)
		}
	}
	fmt.Printf("    T1 = %s (%.0f minutes after F1)\n", st.t1.name, st.t1.stamp.Sub(st.firstRefusal().stamp).Minutes())
	return nil
}

func (st *dtsState) firstRefusal() *dtsLog {
	for _, l := range st.logs {
		if l.refusal {
			return l
		}
	}
	return nil
}

// spanS is the pathspecs of E's lane files and refusal logs.
func dtsSpecs(e7 string) []string {
	var s []string
	for _, p := range []string{"win-", "wsl-", "lanerun-*-", "lockbusy-*-", "lockturn-*-"} {
		s = append(s, ":(glob)"+dtsRuns+"**/"+p+e7+"-*")
	}
	return s
}

func (st *dtsState) tRule() error {
	marked := dtsMarked(st.refusals, dtsBoundMark, st.refusalNames())
	if st.t == nil {
		if len(marked) != 0 {
			return fmt.Errorf("T does not exist, yet %q are marked %s", marked, dtsBoundMark)
		}
		if st.hasEnd && !st.p148 {
			return fmt.Errorf("T does not exist, yet the PR holds a Lanes end (P-139) block without %s", dtsT2None)
		}
		if st.p148 {
			fmt.Printf("    T does not exist; the Lanes end (P-139) block holds %s and is the P-148 scenario's\n", dtsT2None)
		}
		return nil
	}
	if st.t1 == nil || st.t1.entry >= st.t.entry {
		return fmt.Errorf("T %s exists without T1's entry before it", st.t.name)
	}
	if !slices.Equal(marked, []string{st.t.name}) {
		return fmt.Errorf("the logs marked %s are %q, want only T %s", dtsBoundMark, marked, st.t.name)
	}
	if st.t.entry != len(st.entries)-1 {
		return fmt.Errorf("T's entry is not the last of the Lane tries on E (P-139) block")
	}
	for _, l := range st.logs {
		if l.refusal && l.stamp.After(st.t.stamp) {
			return fmt.Errorf("refusal log %s is stamped after T", l.name)
		}
	}
	if !st.hasEnd || st.p148 {
		return fmt.Errorf("T exists but the PR holds no P-139 Lanes end (P-139) block")
	}
	ct, err := st.s.addedBy(st.t.path)
	if err != nil {
		return err
	}
	ks, err := st.s.lines(append([]string{"log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", ct + ".." + st.s.head, "--"}, dtsSpecs(st.e7)...)...)
	if err != nil {
		return err
	}
	var marks []string
	for _, l := range strings.Split(st.ending, "\n") {
		if strings.Contains(l, "added by the Lanes end record commit") {
			for _, m := range dtsRunsRefs.FindAllStringSubmatch(l, -1) {
				marks = append(marks, m[1])
			}
		}
	}
	slices.Sort(marks)
	var addedK []string
	switch len(ks) {
	case 0:
		if len(marks) != 0 {
			return fmt.Errorf("the block marks %q added by the Lanes end record commit, but no commit after T adds a file of E", marks)
		}
	case 1:
		ps, _, err := st.s.commit(ks[0])
		if err != nil {
			return err
		}
		if len(ps) != 1 {
			return fmt.Errorf("the Lanes end record commit %s has %d parents", ks[0][:12], len(ps))
		}
		added, err := st.s.lines(append([]string{"diff", "--name-only", "--diff-filter=A", ks[0] + "^1", ks[0], "--"}, dtsSpecs(st.e7)...)...)
		if err != nil {
			return err
		}
		slices.Sort(added)
		if !slices.Equal(added, marks) {
			return fmt.Errorf("the Lanes end record commit adds %q, the block marks %q", added, marks)
		}
		for _, a := range added {
			if strings.Contains(a, "/lockbusy-") || strings.Contains(a, "/lockturn-") {
				return fmt.Errorf("the Lanes end record commit adds refusal log %s", a)
			}
		}
		addedK = added
	default:
		return fmt.Errorf("%d commits after T add files of E, want at most one", len(ks))
	}
	for _, m := range dtsRunsRefs.FindAllStringSubmatch(st.ending, -1) {
		if !slices.Contains(st.s.runs, m[1]) {
			return fmt.Errorf("the Lanes end (P-139) block lists %s, which H lacks", m[1])
		}
	}
	f1 := st.firstRefusal()
	for _, want := range []string{st.e, f1.path, st.t1.path, st.f2.path, st.t.path, dts139Sentence} {
		if !strings.Contains(st.ending, want) {
			return fmt.Errorf("the Lanes end (P-139) block does not name %q", want)
		}
	}
	for _, sp := range []struct {
		tag      string
		from, to *dtsLog
	}{{"Span 1", f1, st.t1}, {"Span 2", st.f2, st.t}} {
		got, err := dtsBlockCounts(st.ending, sp.tag)
		if err != nil {
			return err
		}
		if want := dtsSpanCounts(st.logs, sp.from, sp.to); got != want {
			return fmt.Errorf("the block gives %s %v held, undeclared and -busy; the logs and the Lock refusals (P-64) block give %v", sp.tag, got, want)
		}
	}
	files, err := st.laneFiles(addedK)
	if err != nil {
		return err
	}
	if err := dtsCheckLaneFiles(st.ending, st.e7, files); err != nil {
		return err
	}
	return st.noAcceptedOfE()
}

func (st *dtsState) noAcceptedOfE() error {
	desc, _ := st.s.description()
	for _, b := range dtsAcceptedBlocks(desc) {
		if strings.Contains(b, "-"+st.e7+"-") {
			return fmt.Errorf("an Accepted failures block names a file of %s", st.e7)
		}
	}
	return nil
}

// ---- Scenario: lanes end under P-148 ----

func (st *dtsState) p148Given() error {
	st.e, st.e7 = dts148E, dts148E7
	ls, err := st.s.lines("log", "--first-parent", "--reverse", "--diff-filter=A", "--format=%H", st.s.head, "--", dts148T1)
	if err != nil {
		return err
	}
	if len(ls) == 0 {
		return fmt.Errorf("no first-parent commit of H adds %s", dts148T1)
	}
	st.c1 = ls[0]
	fmt.Printf("    C1 = %s\n", st.c1)
	return nil
}

func (st *dtsState) p148Read() error {
	var err error
	if st.ending, err = st.section(dtsEndHead); err != nil {
		return err
	}
	if !strings.Contains(st.ending, dtsT2None) {
		return fmt.Errorf("the Lanes end (P-139) block does not hold %s", dtsT2None)
	}
	if st.tries, err = st.section(dtsTriesHead); err != nil {
		return err
	}
	if st.refusals, err = st.section("### Lock refusals (P-64)"); err != nil {
		return err
	}
	st.logs = st.s.eLogs(st.e7)
	if err := st.link(); err != nil {
		return err
	}
	ks, err := st.s.lines(append([]string{"log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", st.c1 + ".." + st.s.head, "--"}, dtsSpecs(st.e7)...)...)
	if err != nil {
		return err
	}
	if len(ks) != 1 {
		return fmt.Errorf("git log --first-parent --no-merges --diff-filter=A C1..H -- <S> prints %d hashes, want exactly one: %q", len(ks), ks)
	}
	st.k = ks[0]
	fmt.Printf("    K = %s\n", st.k)
	return nil
}

func (st *dtsState) p148Spans() error {
	b := st.ending
	for _, want := range []string{"E = `" + st.e + "`", "F1: `" + dts148F1 + "`", "T1: `" + dts148T1 + "`", "F2: none; " + dtsT2None} {
		if !strings.Contains(b, want) {
			return fmt.Errorf("the Lanes end (P-139) block does not hold %q", want)
		}
	}
	f1, t1 := st.firstRefusal(), st.logByPath(dts148T1)
	if f1 == nil || f1.path != dts148F1 || t1 == nil {
		return fmt.Errorf("E's first refusal is %s and T1's log %v, want %s and %s", dtsName(f1), dtsName(t1), dts148F1, dts148T1)
	}
	var after *dtsLog
	for _, l := range st.logs {
		if l.refusal && l.stamp.After(t1.stamp) && after == nil {
			after = l
		}
	}
	for _, sp := range []struct {
		tag      string
		want     [3]int
		from, to *dtsLog
	}{{"Span 1", [3]int{4, 0, 0}, f1, t1}, {"Span 2", [3]int{}, after, st.logs[len(st.logs)-1]}} {
		got, err := dtsBlockCounts(b, sp.tag)
		if err != nil {
			return err
		}
		if got != sp.want {
			return fmt.Errorf("%s's counts are %v, want %v", sp.tag, got, sp.want)
		}
		if ev := dtsSpanCounts(st.logs, sp.from, sp.to); ev != got {
			return fmt.Errorf("the block gives %s %v; the logs and the Lock refusals (P-64) block give %v", sp.tag, got, ev)
		}
	}
	return nil
}

func (st *dtsState) logByPath(p string) *dtsLog {
	for _, l := range st.logs {
		if l.path == p {
			return l
		}
	}
	return nil
}

func (st *dtsState) p148Marks() error {
	names := st.refusalNames()
	if got := dtsMarked(st.refusals, dtsSpan1Mark, names); !slices.Equal(got, []string{dtsBase(dts148T1)}) {
		return fmt.Errorf("the logs marked %s are %q, want only %s", dtsSpan1Mark, got, dtsBase(dts148T1))
	}
	if got := dtsMarked(st.refusals, dtsBoundMark, names); len(got) != 0 {
		return fmt.Errorf("logs %q are marked %s", got, dtsBoundMark)
	}
	for _, l := range st.logs {
		if l.refusal && l.stampText > dts148T1Stamp {
			return fmt.Errorf("H holds refusal log %s, stamped after %s", l.path, dts148T1Stamp)
		}
	}
	return nil
}

func (st *dtsState) p148LastEntry() error {
	last := st.entries[len(st.entries)-1]
	if last.name != dtsBase(dts148Outer) {
		return fmt.Errorf("the last entry names %s, want %s", last.name, dtsBase(dts148Outer))
	}
	if !slices.Equal(last.get("attempt"), []string{"2 of 3 (win)"}) || !slices.Equal(last.get("span"), []string{"2"}) {
		return fmt.Errorf("the last entry reads attempt: %q and span: %q, want 2 of 3 (win) and 2", last.get("attempt"), last.get("span"))
	}
	if inv := last.get("invocation"); len(inv) != 1 || !strings.Contains(inv[0], "--ticket 0228ed9-win") {
		return fmt.Errorf("the last entry's invocation: %q does not hold --ticket 0228ed9-win", inv)
	}
	if rs := last.get("result"); len(rs) != 1 || !strings.HasPrefix(rs[0], `exit 1, outcome "lanerun: exit 1", `) {
		return fmt.Errorf("the last entry's result: %q does not begin exit 1, outcome \"lanerun: exit 1\", ", rs)
	}
	for _, e := range st.entries {
		for _, a := range e.get("attempt") {
			if a == "3 of 3 (win)" || strings.HasSuffix(a, "(wsl)") {
				return fmt.Errorf("entry %d reads attempt: %s", e.n, a)
			}
		}
	}
	return nil
}

func (st *dtsState) p148K() error {
	ps, _, err := st.s.commit(st.k)
	if err != nil {
		return err
	}
	if len(ps) != 1 {
		return fmt.Errorf("K %s has %d parents", st.k[:12], len(ps))
	}
	ns, err := st.s.nameStatus(st.k)
	if err != nil {
		return err
	}
	want := []string{"A\t" + dts148Outer, "A\t" + dts148Rec}
	if !slices.Equal(ns, want) {
		return fmt.Errorf("git diff --name-status K^1 K prints %q, want %q", ns, want)
	}
	return nil
}

func (st *dtsState) p148Files() error {
	want := map[string][]string{
		dts148Int1Rec: {"Windows, attempt 1 of 3, span 1", "interrupted (P-62 (B3))", "committed earlier"},
		dts148Int1Out: {"Windows, attempt 1 of 3, span 1", "interrupted (P-62 (B3))", "committed earlier"},
		dts148Rec:     {"Windows, attempt 2 of 3, span 2", "added by the Lanes end record commit"},
		dts148Outer:   {"Windows, attempt 2 of 3, span 2", "added by the Lanes end record commit"},
	}
	lane := regexp.MustCompile(`^(?:interrupted/)?(?:lanerun-)?(?:win|wsl)-` + st.e7 + `-`)
	got := map[string]string{}
	for _, l := range strings.Split(st.ending, "\n") {
		for _, m := range dtsRunsRefs.FindAllStringSubmatch(l, -1) {
			if lane.MatchString(strings.TrimPrefix(m[1], dtsRuns)) && strings.HasPrefix(strings.TrimSpace(l), "- `") {
				got[m[1]] = l
			}
		}
	}
	if len(got) != len(want) {
		return fmt.Errorf("the block lists %d lane files of E, want exactly four: %q", len(got), slices.Sorted(func(y func(string) bool) {
			for k := range got {
				if !y(k) {
					return
				}
			}
		}))
	}
	for p, parts := range want {
		l, ok := got[p]
		if !ok {
			return fmt.Errorf("the block does not list %s", p)
		}
		for _, part := range append(parts, "not accepted") {
			if !strings.Contains(l, part) {
				return fmt.Errorf("the block's line for %s lacks %q", p, part)
			}
		}
		if !slices.Contains(st.s.runs, p) {
			return fmt.Errorf("H does not hold %s", p)
		}
	}
	ns, err := st.s.nameStatus(st.k)
	if err != nil {
		return err
	}
	var addedK []string
	for _, l := range ns {
		if a, ok := strings.CutPrefix(l, "A\t"); ok {
			addedK = append(addedK, a)
		}
	}
	files, err := st.laneFiles(addedK)
	if err != nil {
		return err
	}
	if len(files) != len(want) {
		return fmt.Errorf("H holds %d lane files of E, want four", len(files))
	}
	return dtsCheckLaneFiles(st.ending, st.e7, files)
}

func (st *dtsState) recordAtK() ([]string, error) {
	blob, err := st.s.show(st.k, dts148Rec)
	if err != nil {
		return nil, err
	}
	return dtsLines(blob), nil
}

func (st *dtsState) p148Record() error {
	ls, err := st.recordAtK()
	if err != nil {
		return err
	}
	if !slices.Contains(ls, "commit: "+st.e) {
		return fmt.Errorf("the record has no line commit: %s", st.e)
	}
	var ends []string
	gates := map[string]bool{}
	for _, l := range ls {
		if strings.HasSuffix(l, dts148RecLine) {
			ends = append(ends, l)
		}
		if g, ok := strings.CutPrefix(l, "harness-gate: FAIL "); ok {
			gates[strings.Fields(g)[0]] = true
		}
	}
	if len(ends) != 1 {
		return fmt.Errorf("%d record lines end %q, want exactly one", len(ends), dts148RecLine)
	}
	if !dtsHasLine(st.ending, ends[0]) {
		return fmt.Errorf("the Lanes end (P-139) block does not hold %q byte for byte", ends[0])
	}
	if names := slices.Sorted(func(y func(string) bool) {
		for g := range gates {
			if !y(g) {
				return
			}
		}
	}); !slices.Equal(names, []string{"budget", "coverage", "self"}) {
		return fmt.Errorf("the harness-gate: FAIL lines name %q, want coverage, budget and self", names)
	}
	for _, s := range dts148Summaries {
		for _, f := range s.frags {
			if !slices.ContainsFunc(ls, func(l string) bool { return strings.Contains(l, f) }) {
				return fmt.Errorf("grep -F %q prints nothing of the record", f)
			}
		}
	}
	return nil
}

func (st *dtsState) p148Quotes() error {
	ls, err := st.recordAtK()
	if err != nil {
		return err
	}
	block := strings.Split(st.ending, "\n")
	grepLine := regexp.MustCompile(`^(\d+):(.*)$`)
	for _, s := range dts148Summaries {
		at := -1
		for i, l := range block {
			if l == s.line {
				if at >= 0 {
					return fmt.Errorf("the block holds %q twice", s.line)
				}
				at = i
			}
		}
		if at < 0 {
			return fmt.Errorf("the block does not hold the summary line %q", s.line)
		}
		var out []string
		in := false
		for _, l := range block[at+1:] {
			if strings.HasPrefix(strings.TrimSpace(l), "```") {
				if in {
					break
				}
				in = true
				continue
			}
			if in {
				out = append(out, l)
			}
		}
		if len(out) == 0 {
			return fmt.Errorf("no grep -nF output follows %q", s.line)
		}
		var texts []string
		for _, l := range out {
			m := grepLine.FindStringSubmatch(l)
			if m == nil {
				return fmt.Errorf("under %q, %q is not <n>:<text>", s.line, l)
			}
			n, _ := strconv.Atoi(m[1])
			if n < 1 || n > len(ls) || ls[n-1] != m[2] {
				return fmt.Errorf("under %q, line %d's text %q is not record line %d", s.line, n, m[2], n)
			}
			texts = append(texts, m[2])
		}
		for _, f := range s.frags {
			if !slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(t, f) }) {
				return fmt.Errorf("the grep output under %q holds no line with %q", s.line, f)
			}
		}
	}
	return nil
}

func (st *dtsState) p148Blob() error {
	blob, err := st.s.git("rev-parse", st.k+":"+dts148Rec)
	if err != nil {
		return err
	}
	for _, want := range []string{"record blob: " + strings.TrimSpace(blob), "record commit: " + st.k} {
		if !dtsHasLine(st.ending, want) {
			return fmt.Errorf("the block has no line %q", want)
		}
	}
	return nil
}

func (st *dtsState) p148Outer() error {
	blob, err := st.s.show(st.k, dts148Outer)
	if err != nil {
		return err
	}
	ls := dtsLines(blob)
	if !slices.Contains(ls, "lanerun: build "+dts148Build) {
		return fmt.Errorf("the outer log has no line lanerun: build %s", dts148Build)
	}
	if len(ls) == 0 || !strings.HasPrefix(ls[len(ls)-1], "sha256:") {
		return fmt.Errorf("the outer log's last line does not begin sha256:")
	}
	for i := len(ls) - 2; i >= 0; i-- {
		if strings.HasPrefix(ls[i], "lanerun: release") {
			continue
		}
		if ls[i] != "lanerun: exit 1" {
			return fmt.Errorf("the outer log's outcome line is %q, want lanerun: exit 1", ls[i])
		}
		return nil
	}
	return fmt.Errorf("the outer log has no outcome line")
}

func (st *dtsState) p148Sentence() error {
	if !strings.Contains(st.ending, dts148Sentence) {
		return fmt.Errorf("the block does not hold %q", dts148Sentence)
	}
	if strings.Contains(st.ending, dts139Sentence) {
		return fmt.Errorf("the block holds P-139 (3)'s sentence")
	}
	return st.noAcceptedOfE()
}

func (st *dtsState) p148After() error {
	cs, err := st.s.lines("log", "--first-parent", "--no-merges", "--format=%H", st.k+".."+st.s.head)
	if err != nil {
		return err
	}
	for _, c := range cs {
		fs, err := st.s.lines("diff", "--name-only", c+"^1", c)
		if err != nil {
			return err
		}
		if len(fs) > 0 && !slices.Equal(fs, []string{dtsWorkflow}) {
			return fmt.Errorf("%s after K changes %q", c[:12], fs)
		}
	}
	fmt.Printf("    %d first-parent non-merge commits after K\n", len(cs))
	return nil
}

// ---- trace ----

var dtsKW map[string][]string

func dtsKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(dtsFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(dtsLF(string(b)), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

type dtsTraced struct {
	id, text string
	done     bool
}

// dtsTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type dtsTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []dtsTraced
	start   time.Time
	failed  bool
}

func (tr *dtsTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = dtsTrace{name: sc.Name, ids: map[string]int{}}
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
		if i, ok := tr.ids[st.Id]; ok && i < len(dtsKW[tr.name]) {
			kw = dtsKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, dtsTraced{id: st.Id, text: st.Text})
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
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			ls := strings.Split(strings.TrimRight(dtsLF(err.Error()), "\n"), "\n")
			for i, l := range ls[1:] {
				if i == 40 {
					fmt.Printf("    | (%d more lines)\n", len(ls)-41)
					break
				}
				fmt.Printf("    | %s\n", l)
			}
			fmt.Printf("  -> error: %s (%.3fs)\n", ls[0], d)
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil || tr.failed {
			return c, err
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := dtsKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_senders_uploads_importer_and_updater_dispatch_only_test_signing_workflow_on_main(ctx *godog.ScenarioContext) {
	st := &dtsState{s: dts}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*st = dtsState{s: dts}
		return c, nil
	})
	(&dtsTrace{}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("this stage's branch head", st.ready)
	step(".github/workflows/harness-testsign.yml is parsed as YAML", st.parseWorkflow)
	step("its on: map has exactly the key workflow_dispatch with the job choice input offering testsign and updater2-windows", st.onDispatchOnly)
	step("its permissions map is exactly contents: read", st.permissionsRead)
	step(`its text holds no "secrets." and no "environment:"`, st.noSecret)
	step("the testsign job's if: reads inputs.job == 'testsign'", st.testsignIf)

	step("this stage's branch head with a66f5f94 and origin/main fetched", st.readyStage36)
	step("the workflow's diff from a66f5f94 and the stage's diff from origin/main are listed", st.listDiffs)
	step("the workflow's changed lines are only the removed pull_request trigger and its paths, the testsign job's if:, its checkout ref and header comment lines", st.wfChangedLines)
	step("the stage's diff lists only that file, lane records with their lockbusy- and lockturn- logs, P-126's gatetest- and p125- logs, coverage.go as P-100 (2) admits it and the lanebase notes of P-106 (3) and P-108 (7)", st.stageFilesAllowed)
	step("no other file under .github/ is listed", st.noOtherGithub)

	step("Stage 3.10's PR head H with origin/main fetched and its PR description read through gh pr view", st.readyDesc)
	step("that commit is taken from the Lanes end (P-139) block when the PR holds one, else from the latest win- and wsl- records", st.pickThat)
	step("that commit holds Stage 3.12's squash commit, 805a750a and S9, Stage 3.9's squash commit", st.thatHolds)
	step("that commit is the one P-108 (5c) selects, never 805a750a, (m) 25fc9086 or a clean Forge merge", st.thatSelected)
	step("git grep of testkit/fakesoffice/cmd/soffice in that commit's coverage.go prints nothing", st.noSoffice)
	step("the Gate failures outside the diff (P-108) block names both red runs on 25fc9086 as not accepted", st.gateFailures)
	step("the Main repairs (P-100) block names (m) or MR", st.namesMorMR)
	step("each gatetest- and p125- log the Main repairs (P-100) block names for that commit is committed with its full hash, tree: clean and a passing end", st.gateLogs)
	step("the WSL and Windows records of that commit pass as P-45 and P-91 (4) read them, unless the Lanes end (P-139) block hands them to the P-139 or P-148 scenario", st.records)
	step("the PR description names the six 9364d1e files as superseded by P-61", st.superseded)
	step(`the Diagnostic baseline block quotes E:\work\lanes\dhs310m5-diag-0ae2470.log in P-83's condensed form with its pinned header and fence digest`, st.diagBaseline)
	step("no file of the stage's diff holds that log or a part of it", st.diagNotCommitted)
	step("every first-parent commit after that commit up to the records commit is a clean Forge merge of main or a refusal, record or gate-run log commit of that commit", st.chainAfterThat)

	step("E as the Main repairs (P-100) block names it and P0 as the first commit of H whose plan adds the Lane tries on E (P-139) block", st.eAndP0)
	step("every committed lockbusy-, lockturn- and outer lanerun- log of E", st.eLogs)
	step("each committed refusal log's adding commit is tested against P0 and the Lane tries on E (P-139), Lock refusals (P-64) and Lanes end (P-139) blocks are read", st.readTries)
	step("P0 exists and the Lane tries on E (P-139) block names it", st.p0Named)
	step("every committed refusal log and outer lanerun- log of E is named by exactly one entry, the entries' log name stamps never decreasing", st.entryPerLog)
	step("each captured entry holds one launcher started: line, one pid: line and one invocation: line running E's lanerun ticket with --wait 0s --hold 240m, their start times rising", st.capturedLines)
	step("each refusal entry whose log was added before P0 reads not captured (before P-139) with no pid: line, and no other entry says not captured", st.notCaptured)
	step("each refusal entry holds one result: exit line and each outer lanerun- entry holds the one result P-139 (5) reads from its committed log", st.results)
	step("each outer lanerun- log of E that acquired the lock is one attempt, numbered 1, 2, 3 per lane over both spans", st.attempts)
	step("every entry holds one span: line, span 1 up to T1 and span 2 after it, and every captured invocation names its lane's ticket of E", st.spans)
	step("T1, when it exists, is the one log marked span 1 bound reached (P-139 (1)), span 1's sixth held refusal or its first refusal stamped more than 1440 minutes after F1, and no refusal log stamped up to T1 lies after its entry", st.t1Rule)
	step("when T exists the Lanes end (P-139) block closes the lanes at T, else no log is marked bound reached (P-64 (4)) and a Lanes end (P-139) block is present only with T2: none (P-148)", st.tRule)

	step("E 0228ed97d41ee6806662d208c067cf5e77efcb5a, the five lane-file pathspecs of 0228ed9 and C1, the commit that adds T1's log", st.p148Given)
	step("the Lanes end (P-139) block holding T2: none (P-148), the Lane tries on E (P-139) and Lock refusals (P-64) blocks, the git log of H and the committed files of E are read", st.p148Read)
	step("the Lanes end (P-139) block names E's full hash, F1 and T1 with span 1's counts 4, 0 and 0, and F2: none; T2: none (P-148) with span 2's counts 0, 0 and 0", st.p148Spans)
	step("the Lock refusals (P-64) block marks only T1 span 1 bound reached (P-139 (1)) and no log bound reached (P-64 (4)), and H holds no refusal log of 0228ed9 stamped after 20261220T1115Z", st.p148Marks)
	step("the last Lane tries entry is lanerun-win-0228ed9-20261220T1428Z.txt at attempt 2 of 3 (win) in span 2 with ticket 0228ed9-win and result exit 1, and no entry is a third Windows or any WSL attempt", st.p148LastEntry)
	step("the git log of H from C1 adds lane files of 0228ed9 only in the one-parent records commit K, which adds exactly the two 20261220T1428Z files outside interrupted/", st.p148K)
	step("the Lanes end (P-139) block lists exactly the four lane files of E, each not accepted, two of attempt 1 committed earlier and the two K adds, and H holds all four", st.p148Files)
	step("K's Windows record names E, ends ran 14 of 14 gates, failed 3: coverage budget self as the block quotes it, fails exactly coverage, budget and self, and holds every raw fragment of P-148 (2)", st.p148Record)
	step("the block quotes P-148 (2)'s four summary lines each followed by grep -nF output that matches the record line by line and holds that line's fragments", st.p148Quotes)
	step("the block's record blob: and record commit: lines name K's record blob and K", st.p148Blob)
	step("K's outer lanerun- log names build a189da4ff2f99b8f23e215c588b1fdd9a0dd79f8 and is sealed after lanerun: exit 1", st.p148Outer)
	step("the block holds P-148's closing sentence and not P-139 (3)'s, and no Accepted failures block names a file of E", st.p148Sentence)
	step("every first-parent non-merge commit after K changes nothing or only .github/workflows/harness-testsign.yml", st.p148After)
}

func TestE2E_senders_uploads_importer_and_updater_dispatch_only_test_signing_workflow_on_main(t *testing.T) {
	var err error
	if dtsKW, err = dtsKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_dispatch_only_test_signing_workflow_on_main",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_dispatch_only_test_signing_workflow_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{dtsFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the dispatch-only test signing workflow scenarios failed")
	}
}

// The P-139 (5) reading of an outer lanerun- log: the outcome comes from the
// last line above the seal that is no release line, never from a release
// diagnostic, and an unsealed log reads as interrupted.
func TestDtsOuterResultReadsTheOutcomeNotTheRelease(t *testing.T) {
	for _, c := range []struct{ log, want string }{
		{"lanerun: hold 4h0m0s\nlanerun: exit 1\nsha256: ab\n", `exit 1, outcome "lanerun: exit 1", release none`},
		{"lanerun: killed at hold deadline 4h0m0s\nlanerun: release: lock gone\nsha256: ab\n",
			`exit 122, outcome "lanerun: killed at hold deadline 4h0m0s", release "lanerun: release: lock gone"`},
		{"lanerun: tree not emptied: 12 13\nlanerun: release unrecorded: x\nlanerun: release: y\nsha256: ab\n",
			`exit 123, outcome "lanerun: tree not emptied: 12 13", release "lanerun: release unrecorded: x"; "lanerun: release: y"`},
		{"lanerun: set-up error: no lock\nsha256: ab\n", `exit 120, outcome "lanerun: set-up error: no lock", release none`},
		{"lanerun: hold 4h0m0s\n", `unsealed, last line "lanerun: hold 4h0m0s", interrupted (P-62 (B3))`},
	} {
		got, err := dtsOuterResult(c.log)
		if err != nil || got != c.want {
			t.Errorf("dtsOuterResult(%q) = %q, %v; want %q", c.log, got, err, c.want)
		}
	}
	if _, err := dtsOuterResult("lanerun: hold 4h0m0s\nsha256: ab\n"); err == nil {
		t.Error("a sealed log whose outcome line is no P-139 (5) outcome was read")
	}
}

// Between the outcome and the seal only the two P-139 (5) release diagnostics
// may stand; another lanerun: release line is not silently dropped.
func TestDtsOuterResultRejectsAReleaseLineThatIsNoDiagnostic(t *testing.T) {
	for _, log := range []string{
		"lanerun: exit 0\nlanerun: released\nsha256: ab\n",
		"lanerun: exit 0\nlanerun: release: x\nlanerun: release done\nsha256: ab\n",
	} {
		if got, err := dtsOuterResult(log); err == nil {
			t.Errorf("dtsOuterResult(%q) = %q, want an error", log, got)
		}
	}
}

// P-139 (1)'s bound: the sixth held refusal, or the first stamped more than
// 1440 minutes after the span's first; an undeclared refusal does not count
// toward the six.
func TestDtsBoundIsTheSixthHeldOrTheFirstPastADay(t *testing.T) {
	at := func(min int, class string) *dtsLog {
		return &dtsLog{name: strconv.Itoa(min), stamp: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC).Add(time.Duration(min) * time.Minute), class: class}
	}
	day := []*dtsLog{at(0, "held"), at(60, "held"), at(1440, "held"), at(1441, "held")}
	if b := dtsBound(day); b == nil || b.name != "1441" {
		t.Errorf("bound = %v, want the refusal at 1441 minutes", dtsName(b))
	}
	six := []*dtsLog{at(0, "held"), at(1, "undeclared"), at(2, "held"), at(3, "held"), at(4, "held"), at(5, "held"), at(6, "held"), at(7, "held")}
	if b := dtsBound(six); b == nil || b.name != "6" {
		t.Errorf("bound = %v, want the sixth held refusal at 6 minutes", dtsName(b))
	}
	if b := dtsBound(six[:4]); b != nil {
		t.Errorf("bound = %v, want none", b.name)
	}
}

// A section ends at the next heading, but not at a '#' line inside a fence.
func TestDtsSectionSkipsHeadingsInFences(t *testing.T) {
	desc := "### A\nx\n````\n# not a heading\n````\ny\n### B\nz"
	got, ok := dtsSection(desc, "### A")
	if !ok || got != "### A\nx\n````\n# not a heading\n````\ny" {
		t.Errorf("dtsSection = %q, %v", got, ok)
	}
}

// A prose line mentioning Accepted failures starts no block; only a heading or
// a **Accepted failures marker outside a fence does.
func TestDtsAcceptedBlocksIgnoreProseMentions(t *testing.T) {
	desc := "**Lanes end (P-139).**\n- No *Accepted failures* block names a file of E.\n- win-0228ed9-1.txt\n" +
		"```\n**Accepted failures (fenced)**\n```\n" +
		"### Accepted failures (P-45)\n- wsl-1111111-1.txt\n### Next\n" +
		"**Accepted failures (P-45).**\n- win-2222222-1.txt"
	got := dtsAcceptedBlocks(desc)
	want := []string{
		"### Accepted failures (P-45)\n- wsl-1111111-1.txt",
		"**Accepted failures (P-45).**\n- win-2222222-1.txt",
	}
	if !slices.Equal(got, want) {
		t.Errorf("dtsAcceptedBlocks = %q, want %q", got, want)
	}
}

// Each lane file's line in the Lanes end block must carry the lane, attempt,
// span and commit mark the evidence gives that file, and name no other file.
func TestDtsCheckLaneFilesRejectsALineTheEvidenceContradicts(t *testing.T) {
	rec, out := dtsRuns+"win-abcdef1-20261220T1428Z.txt", dtsRuns+"lanerun-win-abcdef1-20261220T1428Z.txt"
	files := []dtsLaneFile{{path: rec, lane: "win", span: "2", attempt: 2, added: true}, {path: out, lane: "win", span: "2", attempt: 2, added: true}}
	line := func(p, s string) string { return "  - `" + p + "`: " + s }
	good := line(rec, "Windows, attempt 2 of 3, span 2, failed, not accepted, `added by the Lanes end record commit`.") + "\n" +
		line(out, "Windows, attempt 2 of 3, span 2, sealed, not accepted, `added by the Lanes end record commit`.")
	if err := dtsCheckLaneFiles(good, "abcdef1", files); err != nil {
		t.Fatalf("a block that matches the evidence was rejected: %v", err)
	}
	for name, block := range map[string]string{
		"wrong attempt": strings.Replace(good, "attempt 2 of 3, span 2, failed", "attempt 1 of 3, span 2, failed", 1),
		"wrong span":    strings.Replace(good, "span 2, sealed", "span 1, sealed", 1),
		"wrong lane":    strings.Replace(good, "Windows, attempt 2 of 3, span 2, sealed", "WSL, attempt 2 of 3, span 2, sealed", 1),
		"accepted":      strings.Replace(good, "failed, not accepted", "failed, accepted", 1),
		"wrong mark":    strings.Replace(good, "failed, not accepted, `added by the Lanes end record commit`", "failed, not accepted, `committed earlier`", 1),
		"missing file":  line(rec, "Windows, attempt 2 of 3, span 2, failed, not accepted, `added by the Lanes end record commit`."),
		"extra file":    good + "\n" + line(dtsRuns+"wsl-abcdef1-20261220T1500Z.txt", "WSL, attempt 1 of 3, span 2, not accepted, `committed earlier`."),
	} {
		if err := dtsCheckLaneFiles(block, "abcdef1", files); err == nil {
			t.Errorf("%s: the block was accepted", name)
		}
	}
}

// A span's counts are those of its refusals, from its first to its bound, by
// the class the Lock refusals block gives each; the block must give one line.
func TestDtsSpanCountsMatchTheBlockOnlyWhenTheLogsAgree(t *testing.T) {
	at := func(min int, class string) *dtsLog {
		return &dtsLog{refusal: true, stamp: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC).Add(time.Duration(min) * time.Minute), class: class}
	}
	logs := []*dtsLog{at(0, "held"), at(5, "undeclared"), at(9, "-busy"), at(20, "held"), at(30, "held")}
	if got := dtsSpanCounts(logs, logs[0], logs[3]); got != [3]int{2, 1, 1} {
		t.Errorf("span counts = %v, want [2 1 1]", got)
	}
	if got := dtsSpanCounts(logs, nil, logs[4]); got != [3]int{} {
		t.Errorf("span with no first refusal counts %v, want none", got)
	}
	if _, err := dtsBlockCounts("Span 1: 2 held, 1 undeclared, 1 `-busy`.\nSpan 1 again: 0 held, 0 undeclared, 0 `-busy`.", "Span 1"); err == nil {
		t.Error("two count lines for one span were read")
	}
	if got, err := dtsBlockCounts("- F2: none. Span 2: 0 held, 3 undeclared, 0 `-busy` refusals.", "Span 2"); err != nil || got != [3]int{0, 3, 0} {
		t.Errorf("dtsBlockCounts = %v, %v; want [0 3 0]", got, err)
	}
}
