//go:build e2e

package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cucumber/godog"
)

// service:repo-files rows of Stage 5.2: PR 759's description read with gh,
// git on this full-history checkout and the records committed under runs/.

const (
	cccPR      = "759"
	cccGH      = "smartpcr/agent-plugin"
	cccRuns    = "docs/stories/harness-DSH-M1/evidence/runs/"
	cccSup     = "f1498b86580d1bae4cf7b86e3aa8accdd3ad4e84" // P-99 (3)'s first E, superseded
	cccMm      = "a7219175c5ab5e8d1d0a59e65d7c536f283dcca6" // (m), P-99's deletion
	cccFfix    = "c41ad80e04f6312a5d5ab27e648968ecd186453f"
	cccUngated = "9ed10c7aaf67a0cf47c5fe1aaa3bfd7defc4aad3"
	cccNLog    = "d0f83191d4d90061ed7398639e7b3b615c2452c4"
	cccSoffice = "testkit/fakesoffice/cmd/soffice"
	cccCovGo   = "tools/harness-gate/coverage.go"
	cccFleetT  = "src/harness/internal/connect/mcp/fleet/fleet_branches_test.go"
	cccWS      = "ws-harness-dsh-m5-phase-external-children-client-tools-connectors-and-authored-plugins-stage-claude-code-and-codex-children"
)

var (
	cccLanesEndSubj = regexp.MustCompile(`^forge\[[A-Z0-9]+\] iter [0-9]+: ` + regexp.QuoteMeta(cccWS) + `$`)
	cccCrewSubj     = regexp.MustCompile(`^fix\(` + regexp.QuoteMeta(cccWS) + `\): address review comment$`)
	cccStampRE      = regexp.MustCompile(`-(\d{8}T\d{4})Z`)
)

// cccRepo is the checkout and PR 759 as gh reads it, loaded once per run.
type cccRepo struct {
	root, head, squash, body string
}

var cccRepoOnce struct {
	sync.Once
	r   *cccRepo
	err error
}

type cccRes struct {
	out, errOut string
	code        int
}

func cccGitAt(dir string, args ...string) (cccRes, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.quotepath=off"}, args...)...)
	cmd.Dir = dir
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return cccRes{o.String(), e.String(), ee.ExitCode()}, nil
	}
	if err != nil {
		return cccRes{}, fmt.Errorf("git %s: %v", strings.Join(args, " "), err)
	}
	return cccRes{o.String(), e.String(), 0}, nil
}

func (r *cccRepo) gitx(args ...string) (cccRes, error) { return cccGitAt(r.root, args...) }

// git runs git and requires exit 0; its output loses only trailing newlines.
func (r *cccRepo) git(args ...string) (string, error) {
	res, err := r.gitx(args...)
	if err == nil && res.code != 0 {
		err = fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), res.code, strings.TrimSpace(res.errOut))
	}
	return strings.TrimRight(res.out, "\n"), err
}

func (r *cccRepo) lines(args ...string) ([]string, error) {
	out, err := r.git(args...)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// anc is git merge-base --is-ancestor a b: exit 0 true, exit 1 false.
func (r *cccRepo) anc(a, b string) (bool, error) {
	res, err := r.gitx("merge-base", "--is-ancestor", a, b)
	if err != nil {
		return false, err
	}
	if res.code > 1 {
		return false, fmt.Errorf("git merge-base --is-ancestor %s %s: exit %d: %s", a, b, res.code, res.errOut)
	}
	return res.code == 0, nil
}

func (r *cccRepo) needAnc(a, b string, want bool) error {
	ok, err := r.anc(a, b)
	if err == nil && ok != want {
		err = fmt.Errorf("git merge-base --is-ancestor %.8s %.8s: ancestor %v, want %v", a, b, ok, want)
	}
	return err
}

func (r *cccRepo) parents(c string) ([]string, error) {
	out, err := r.git("rev-list", "--parents", "-n1", c)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out)[1:], nil
}

// nameStatus is git diff --name-status c~1 c, each line split at its tabs.
func (r *cccRepo) nameStatus(c string) ([][]string, error) {
	ls, err := r.lines("diff", "--name-status", c+"~1", c)
	var out [][]string
	for _, l := range ls {
		out = append(out, strings.Split(l, "\t"))
	}
	return out, err
}

// cccMerges caches cleanMerge's verdict per commit for the run: several
// rows classify the same first-parent chain.
var cccMerges sync.Map

// cleanMerge is P-57's clean Forge merge of main: two parents, the second on
// origin/main, and merge-tree exits 0 printing the commit's own tree.
func (r *cccRepo) cleanMerge(c string) error {
	if v, ok := cccMerges.Load(c); ok {
		err, _ := v.(error)
		return err
	}
	err := r.cleanMergeOnce(c)
	cccMerges.Store(c, err)
	return err
}

func (r *cccRepo) cleanMergeOnce(c string) error {
	ps, err := r.parents(c)
	if err != nil {
		return err
	}
	if len(ps) != 2 {
		return fmt.Errorf("%.8s has %d parents, not a merge", c, len(ps))
	}
	res, err := r.gitx("merge-tree", "--write-tree", ps[0], ps[1])
	if err != nil {
		return err
	}
	tree, err := r.git("rev-parse", c+"^{tree}")
	if err != nil {
		return err
	}
	if got, _, _ := strings.Cut(res.out, "\n"); res.code != 0 || got != tree {
		return fmt.Errorf("%.8s: merge-tree --write-tree exits %d printing %q, want exit 0 and its tree %s", c, res.code, got, tree)
	}
	return r.needAnc(ps[1], "origin/main", true)
}

// shape checks P-140 (1a)'s and P-134 (5d)'s commit shape: one parent, the
// author, the subject, and only M or A lines under src/harness/ or docs/
// outside runs/, none naming tools/harness-gate or fleet_branches_test.go.
func (r *cccRepo) shape(c, author string, subj *regexp.Regexp) error {
	out, err := r.git("log", "-1", "--format=%P|%ae|%s", c)
	if err != nil {
		return err
	}
	f := strings.SplitN(out, "|", 3)
	if len(f) != 3 || len(strings.Fields(f[0])) != 1 || f[1] != author || !subj.MatchString(f[2]) {
		return fmt.Errorf("%.8s: %q is not one parent, %s and a subject matching %s", c, out, author, subj)
	}
	ns, err := r.nameStatus(c)
	if err != nil {
		return err
	}
	for _, l := range ns {
		p := l[len(l)-1]
		if (l[0] != "M" && l[0] != "A") || !(strings.HasPrefix(p, "src/harness/") || strings.HasPrefix(p, "docs/")) ||
			strings.HasPrefix(p, cccRuns) || strings.Contains(p, "tools/harness-gate") || strings.HasSuffix(p, "fleet_branches_test.go") {
			return fmt.Errorf("%.8s: name-status line %q is outside P-140 (1a)'s and P-134 (5d)'s shape", c, strings.Join(l, "\t"))
		}
	}
	return nil
}

func cccRepoLoad() (*cccRepo, error) {
	o := &cccRepoOnce
	o.Do(func() {
		r := &cccRepo{root: filepath.Join(cccSuite.mod, "..", "..")}
		if out, err := r.git("rev-parse", "--is-shallow-repository"); err != nil || out != "false" {
			o.err = fmt.Errorf("fail (preflight: full-history checkout): rev-parse --is-shallow-repository prints %q (%v)", out, err)
			return
		}
		if _, err := r.git("rev-parse", "--verify", "origin/main^{commit}"); err != nil {
			o.err = fmt.Errorf("fail (preflight: full-history checkout): origin/main is not fetched: %v", err)
			return
		}
		cmd := exec.Command("gh", "pr", "view", cccPR, "--repo", cccGH, "--json", "headRefOid,mergeCommit,body")
		out, err := cmd.Output()
		if err != nil {
			o.err = fmt.Errorf("fail (preflight: gh): gh pr view %s: %v", cccPR, err)
			return
		}
		var pr struct {
			HeadRefOid  string `json:"headRefOid"`
			MergeCommit struct {
				Oid string `json:"oid"`
			} `json:"mergeCommit"`
			Body string `json:"body"`
		}
		if err := json.Unmarshal(out, &pr); err != nil {
			o.err = fmt.Errorf("gh pr view %s: %v", cccPR, err)
			return
		}
		r.head, r.squash, r.body = pr.HeadRefOid, pr.MergeCommit.Oid, strings.ReplaceAll(pr.Body, "\r\n", "\n")
		if res, _ := r.gitx("cat-file", "-e", r.head+"^{commit}"); res.code != 0 {
			if _, err := r.git("fetch", "--quiet", "origin", "refs/pull/"+cccPR+"/head"); err != nil {
				o.err = fmt.Errorf("fail (preflight: full-history checkout): PR head %s: %v", r.head, err)
				return
			}
		}
		if r.squash == "" {
			o.err = fmt.Errorf("PR %s has no squash commit: it is not merged", cccPR)
			return
		}
		o.r = r
	})
	return o.r, o.err
}

// cccBlock is the part of the PR description that starts at the line with
// prefix start and ends before the next "### " heading or bold paragraph
// title line ("**...**"); for a "- **" bullet, also before the next such
// top-level bullet.
func cccBlock(body, start string) (string, error) {
	ls := strings.Split(body, "\n")
	for i, l := range ls {
		if !strings.HasPrefix(l, start) {
			continue
		}
		j := i + 1
		for ; j < len(ls); j++ {
			x := strings.TrimSpace(ls[j])
			if strings.HasPrefix(ls[j], "### ") || (strings.HasPrefix(ls[j], "**") && strings.HasSuffix(x, "**")) ||
				(strings.HasPrefix(start, "- ") && strings.HasPrefix(ls[j], "- **")) {
				break
			}
		}
		return strings.Join(ls[i:j], "\n"), nil
	}
	return "", fmt.Errorf("PR %s's description has no block starting %q", cccPR, start)
}

func cccFind(block, what, re string) (string, error) {
	m := regexp.MustCompile(re).FindStringSubmatch(block)
	if m == nil {
		return "", fmt.Errorf("the PR description names no %s (/%s/)", what, re)
	}
	return m[1], nil
}

// cccRS is one repo-files scenario's state.
type cccRS struct {
	r                                          *cccRepo
	S, S9, M, E, N, R, FR, Rf, RfAtN, B, e7    string
	lanes, repairs, reviews, gateFails, agent  string
	refusals, lanesEnd, lanesEndFixes, earlier string
	supersededBy                               map[string]string // sha7 of a candidate -> the review fix that superseded it
	reviewFixes                                []string
	ranges                                     []string
	record                                     []string
	passing                                    string
	passEnded                                  time.Time
	quiet                                      bool // a background check's state: ready prints nothing
	cleanup                                    []func()
}

func (rs *cccRS) dispose() {
	for i := len(rs.cleanup) - 1; i >= 0; i-- {
		rs.cleanup[i]()
	}
}

func (rs *cccRS) one(args ...string) (string, error) {
	ls, err := rs.r.lines(args...)
	if err == nil && len(ls) != 1 {
		err = fmt.Errorf("git %s prints %d lines, want 1", strings.Join(args, " "), len(ls))
	}
	if err != nil {
		return "", err
	}
	return ls[0], nil
}

// ready loads the checkout and the PR, cuts its blocks and reads the commits
// they name.
func (rs *cccRS) ready() (err error) {
	if rs.r, err = cccRepoLoad(); err != nil {
		return err
	}
	b := rs.r.body
	for _, x := range []struct {
		dst   *string
		start string
	}{
		{&rs.lanes, "### Stage 5.2 lanes (P-71)"}, {&rs.repairs, "### Main repairs (P-99)"},
		{&rs.reviews, "### Review fixes (P-134)"}, {&rs.gateFails, "### Gate failures outside the diff (P-113)"},
		{&rs.agent, "### Agent merge (P-66 (3))"}, {&rs.refusals, "### Lock refusals (P-64)"},
		{&rs.lanesEnd, "**Lanes end (P-140).**"}, {&rs.lanesEndFixes, "**Lanes-end fixes (P-140).**"},
		{&rs.earlier, "- **Earlier records (P-111)"},
	} {
		if *x.dst, err = cccBlock(b, x.start); err != nil {
			return err
		}
	}
	h := "`([0-9a-f]{40})`"
	for _, f := range []struct {
		dst       *string
		block, re string
		what      string
	}{
		{&rs.M, rs.lanes, `\*\*M\*\* \(the integration merge\): ` + h, "M"},
		{&rs.E, rs.lanes, `(?m)^- \*\*E: ` + h, "E"},
		{&rs.N, rs.repairs, `(?m)^- \*\*N ` + h, "N"},
		{&rs.R, rs.lanesEnd, h + ` \(` + "`<R>`" + `\)`, "records commit <R>"},
		{&rs.FR, rs.repairs, `\*\*FR\*\* = ` + h, "FR"},
		{&rs.B, rs.repairs, `\*\*B\*\* = ` + "`FR\\^`" + ` = ` + h, "B"},
		{&rs.RfAtN, rs.repairs, `\*\*Rf at N:\*\* ` + h, "Rf at N"},
	} {
		if *f.dst, err = cccFind(f.block, f.what, f.re); err != nil {
			return err
		}
	}
	// Rf is the latest corrective commit the block names, otherwise FR.
	rs.Rf = rs.FR
	for _, m := range regexp.MustCompile(`FRb = `+h).FindAllStringSubmatch(rs.repairs, -1) {
		rs.Rf = m[1]
	}
	rs.e7 = rs.E[:7]
	rs.supersededBy = map[string]string{}
	for _, m := range regexp.MustCompile("(?m)^- \\*\\*`([0-9a-f]{40})`\\*\\*[^\\n]*?supersedes [^`\\n]*`([0-9a-f]{7,40})`").FindAllStringSubmatch(rs.reviews, -1) {
		rs.reviewFixes = append(rs.reviewFixes, m[1])
		rs.supersededBy[m[2][:7]] = m[1]
	}
	if len(rs.reviewFixes) == 0 {
		return errors.New("the Review fixes (P-134) block names no review fix")
	}
	if rs.S, err = rs.one("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Operator Test Gate Commit on Main"); err != nil {
		return err
	}
	rs.S9, err = rs.one("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Harness Gate Tests Within the Per Iteration Limit")
	if !rs.quiet {
		fmt.Printf("    PR %s: head %s, squash %s; E %s, N %s, <R> %s\n", cccPR, rs.r.head, rs.r.squash, rs.E, rs.N, rs.R)
	}
	return err
}

func (rs *cccRS) entry(block, start string) (string, error) { return cccBlock(block, start) }

// ---- P-71 ----

func (rs *cccRS) p71Read() error {
	for _, c := range []struct{ name, h string }{{"S", rs.S}, {"S9", rs.S9}, {"M", rs.M}, {"E", rs.E}} {
		if !strings.Contains(rs.lanes+rs.repairs, c.h) {
			return fmt.Errorf("the PR's blocks never name %s %s", c.name, c.h)
		}
		fmt.Printf("    %s = %s\n", c.name, c.h)
	}
	return nil
}

func (rs *cccRS) p71ER(e, r string) error {
	if !strings.HasPrefix(rs.E, e) || !strings.HasPrefix(rs.R, r) {
		return fmt.Errorf("E %s and <R> %s, want %s and %s under the Lanes end (P-140) block", rs.E, rs.R, e, r)
	}
	if !strings.Contains(rs.lanesEnd, rs.E) || !strings.Contains(rs.lanesEnd, rs.R) {
		return errors.New("the Lanes end (P-140) block does not name E and <R> in full")
	}
	return rs.r.needAnc(rs.E, rs.R, true)
}

func (rs *cccRS) p71M() error {
	r := rs.r
	if rs.M == rs.S {
		return errors.New("M is S")
	}
	if err := r.needAnc(rs.S, rs.M, true); err != nil {
		return err
	}
	if err := r.needAnc(rs.S, rs.M+"^1", false); err != nil {
		return err
	}
	res, err := r.gitx("merge-tree", "--write-tree", rs.M+"^1", rs.M+"^2")
	if err != nil {
		return err
	}
	first, _, _ := strings.Cut(res.out, "\n")
	switch res.code {
	case 0:
		tree, err := r.git("rev-parse", rs.M+"^{tree}")
		if err == nil && first != tree {
			err = fmt.Errorf("M is a clean merge whose merge-tree prints %s, not its tree %s", first, tree)
		}
		fmt.Println("    M: case (a), a clean Forge merge")
		return err
	case 1:
		got, err := r.lines("diff", "--name-only", first, rs.M)
		if err != nil {
			return err
		}
		var want []string
		for _, m := range regexp.MustCompile("(?m)Files resolved by the agent:\\*\\*(.*)$").FindAllStringSubmatch(rs.agent, -1) {
			for _, t := range regexp.MustCompile("`([^`]+/[^`]+)`").FindAllStringSubmatch(m[1], -1) {
				want = append(want, t[1])
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if len(want) == 0 || !slices.Equal(got, want) {
			return fmt.Errorf("M is an agent merge: git diff --name-only %s M lists %v, the Agent merge (P-66 (3)) block %v", first, got, want)
		}
		fmt.Printf("    M: case (b), an agent merge of %v\n", got)
		return nil
	}
	return fmt.Errorf("git merge-tree --write-tree M^1 M^2 exits %d", res.code)
}

func (rs *cccRS) p71E() error {
	r := rs.r
	for _, bad := range []string{rs.M, cccSup, rs.FR, rs.Rf} {
		if rs.E == bad {
			return fmt.Errorf("E is %s, which is never E", bad)
		}
	}
	ps, err := r.parents(rs.E)
	if err != nil {
		return err
	}
	if len(ps) != 1 {
		return fmt.Errorf("E has %d parents", len(ps))
	}
	if ae, err := r.git("log", "-1", "--format=%ae", rs.E); err != nil || ae != "forge-engineer@local" {
		return fmt.Errorf("E's author is %q (%v), want forge-engineer@local", ae, err)
	}
	if res, err := r.gitx("diff", "--quiet", rs.E+"^1", rs.E); err != nil || res.code != 1 {
		return fmt.Errorf("git diff --quiet E^1 E exits %d (%v), want 1", res.code, err)
	}
	for _, c := range []string{rs.S9, rs.N, rs.M, cccFfix, cccMm, cccSup, rs.FR, rs.Rf} {
		if err := r.needAnc(c, rs.E, true); err != nil {
			return err
		}
	}
	return nil
}

func (rs *cccRS) p71N() error {
	r := rs.r
	ps, err := r.parents(rs.N)
	if err != nil || len(ps) != 1 {
		return fmt.Errorf("N has parents %v (%v), want one", ps, err)
	}
	ns, err := r.nameStatus(rs.N)
	if err != nil {
		return err
	}
	if len(ns) != 1 || ns[0][0] != "A" || !regexp.MustCompile(`^`+regexp.QuoteMeta(cccRuns)+`lanebase-[0-9a-f]{7}\.txt$`).MatchString(ns[0][1]) {
		return fmt.Errorf("git diff --name-status N^1 N prints %v, want one A line of a lanebase note", ns)
	}
	note, err := r.git("show", rs.N+":"+ns[0][1])
	if err != nil {
		return err
	}
	if want := fmt.Sprintf("lane base (P-113): S9 %s, FR %s, Rf %s", rs.S9, rs.FR, rs.RfAtN); note != want {
		return fmt.Errorf("%s reads %q, want %q", ns[0][1], note, want)
	}
	if res, err := r.gitx("diff", "--exit-code", rs.N, rs.E, "--", ns[0][1]); err != nil || res.code != 0 {
		return fmt.Errorf("git diff --exit-code N E -- %s exits %d (%v)", ns[0][1], res.code, err)
	}
	return nil
}

func (rs *cccRS) eEntry() (string, error) { return rs.entry(rs.lanes, "- **E: `"+rs.E+"`") }

func (rs *cccRS) p71EEntry(cause string) error {
	e, err := rs.eEntry()
	if err != nil {
		return err
	}
	for _, want := range []string{"(m) `a7219175`", "`" + cause + "`", "build gate passed, test gate passed"} {
		if !strings.Contains(e, want) {
			return fmt.Errorf("the E entry lacks %q", want)
		}
	}
	if n, neg := strings.Count(e, "P-101 (5) only (P-106 (4))"), strings.Count(e, "(no `P-101 (5) only (P-106 (4))` label)"); n != neg {
		return errors.New("the E entry gives E a P-101 (5) only (P-106 (4)) label")
	}
	return nil
}

func (rs *cccRS) p71Coverage(numstat string) error {
	r := rs.r
	if res, err := r.gitx("grep", "-F", cccSoffice, rs.E, "--", cccCovGo); err != nil || res.code != 1 {
		return fmt.Errorf("git grep -F %s E -- coverage.go exits %d (%v), want 1 with nothing printed", cccSoffice, res.code, err)
	}
	got, err := r.git("diff", "--numstat", cccMm+"^", cccMm)
	if err != nil {
		return err
	}
	if strings.Join(strings.Fields(got), " ") != numstat || !strings.Contains(rs.repairs, "0\t1\ttools/harness-gate/coverage.go") {
		return fmt.Errorf("(m)'s numstat is %q, want %q, and the Main repairs block must quote it", got, numstat)
	}
	six, err := rs.entry(rs.repairs, "- **P-93 (1)'s six-test check**")
	if err != nil {
		return err
	}
	if n := strings.Count(six, "--- PASS: Test"); n != 6 || !strings.Contains(six, "**Exit code: 0.**") {
		return fmt.Errorf("the six-test check shows %d top-level PASS lines and no exit code 0", n)
	}
	return r.needAnc(cccFfix, rs.E, true)
}

func (rs *cccRS) p71NotE() error {
	r := rs.r
	for _, c := range []string{rs.FR, rs.Rf} {
		if err := r.needAnc(rs.S9, c, false); err != nil {
			return err
		}
		if !regexp.MustCompile(regexp.QuoteMeta(c) + "`\\*\\*[^\\n]*`not E \\(lacks S9, P-113\\)`").MatchString(rs.gateFails) {
			return fmt.Errorf("the Gate failures outside the diff (P-113) block does not list %.8s as not E (lacks S9, P-113)", c)
		}
	}
	names, err := r.lines("grep", "-l", "-E", "^commit: ("+cccFfix+"|"+cccUngated+")", rs.r.head, "--", cccRuns)
	if err != nil && !strings.Contains(err.Error(), "exit 1") {
		return err
	}
	for _, n := range names {
		if b := path.Base(n); strings.HasPrefix(b, "win-") || strings.HasPrefix(b, "wsl-") {
			return fmt.Errorf("lane record %s names c41ad80e or 9ed10c7a on its commit line", b)
		}
	}
	return nil
}

// logCommit says whether c only adds runs/ files of E, or a superseded
// candidate's gatetest- log started before its superseding candidate's
// committer time, or moves E's files to runs/interrupted/ (P-71 (5)).
func (rs *cccRS) logCommit(c string) (bool, error) {
	ns, err := rs.r.nameStatus(c)
	if err != nil || len(ns) == 0 {
		return false, err
	}
	for _, l := range ns {
		switch {
		case l[0] == "A" && path.Dir(l[1])+"/" == cccRuns:
			b := path.Base(l[1])
			if strings.Contains(b, "-"+rs.e7+"-") {
				continue
			}
			x7, _, _ := strings.Cut(strings.TrimPrefix(b, "gatetest-"), "-")
			by := rs.supersededBy[x7]
			if !strings.HasPrefix(b, "gatetest-") || by == "" {
				return false, nil
			}
			started, err := rs.logField(c, l[1], "started: ")
			if err != nil {
				return false, err
			}
			ct, err := rs.r.git("log", "-1", "--format=%cI", by)
			if err != nil {
				return false, err
			}
			st, err1 := time.Parse(time.RFC3339, started)
			cti, err2 := time.Parse(time.RFC3339, ct)
			if err := errors.Join(err1, err2); err != nil || !st.Before(cti) {
				return false, fmt.Errorf("%s started %s, not before %.8s's committer time %s (%v)", b, started, by, ct, err)
			}
		case strings.HasPrefix(l[0], "R100") && len(l) == 3 && l[2] == cccRuns+"interrupted/"+path.Base(l[1]) && strings.Contains(l[1], "-"+rs.e7+"-"):
		default:
			return false, nil
		}
	}
	return true, nil
}

func (rs *cccRS) logField(rev, p, prefix string) (string, error) {
	body, err := rs.r.git("show", rev+":"+p)
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(body, "\n") {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("%s has no %q line", p, prefix)
}

func (rs *cccRS) classify(c string) (string, error) {
	r := rs.r
	if err := r.cleanMerge(c); err == nil {
		return "clean Forge merge of main", nil
	}
	if ps, err := r.parents(c); err != nil || len(ps) != 1 {
		return "", fmt.Errorf("%.8s: not a clean Forge merge and not single-parent (%v)", c, err)
	}
	if ok, err := rs.logCommit(c); err != nil || ok {
		return "runs/ log commit", err
	}
	if after, err := r.anc(rs.R, c+"^1"); err != nil || !after {
		return "", fmt.Errorf("%.8s before <R> is neither a clean merge nor a runs/ log commit of E (%v)", c, err)
	}
	if r.shape(c, "forge-engineer@local", cccLanesEndSubj) == nil {
		if !strings.Contains(rs.lanesEndFixes, c) {
			return "", fmt.Errorf("lanes-end fix %s is not named in the Lanes-end fixes (P-140) block", c)
		}
		return "lanes-end fix (P-140)", nil
	}
	if err := r.shape(c, "forge-architect@local", cccCrewSubj); err != nil {
		return "", fmt.Errorf("%.8s after <R> is no clean merge, lanes-end fix or crew fix: %v", c, err)
	}
	return "crew fix (P-134 (5d))", nil
}

func (rs *cccRS) p71Chain() error {
	cs, err := rs.r.lines("rev-list", "--reverse", "--first-parent", rs.E+".."+rs.r.head)
	if err != nil {
		return err
	}
	for _, c := range cs {
		k, err := rs.classify(c)
		if err != nil {
			return err
		}
		fmt.Printf("    %.8s %s\n", c, k)
	}
	return nil
}

var (
	cccIterRE   = regexp.MustCompile(`^forge\[[A-Z0-9]+\] iter ([0-9]+): `)
	cccResultRE = regexp.MustCompile(`\*\*Forge result \(iteration ([0-9]+)\)`)
	cccNSItemRE = regexp.MustCompile("`([AMD]) ([^`\\s]+)`")
	cccUngateRE = regexp.MustCompile("each clean Forge merge[^;]*? is `ungated \\(P-57\\)`")
	cccCount    = map[string]int{"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10}
)

// p71Table checks the lanes block's commit tables row by row against git
// rev-list --first-parent M..<R>, as P-104 (5) and P-109 classify them; a
// row's case is read with its table's lead paragraph, which states some
// cases once for the whole table.
func (rs *cccRS) p71Table() error {
	r := rs.r
	want, err := r.lines("rev-list", "--reverse", "--first-parent", rs.M+".."+rs.R)
	if err != nil {
		return err
	}
	var got []string
	lead := ""
	for _, l := range strings.Split(rs.lanes, "\n") {
		if strings.HasPrefix(l, "- **Every commit of `git rev-list --first-parent ") {
			lead = l
			continue
		}
		if strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "**") {
			lead = ""
		}
		if !strings.HasPrefix(l, "  | `") || lead == "" {
			continue
		}
		cells := strings.Split(strings.TrimSpace(l), "|")
		if len(cells) != 8 {
			return fmt.Errorf("commit row %.60q has %d cells, want 6", l, len(cells)-2)
		}
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
			if i != 2 {
				cells[i] = strings.Trim(cells[i], "`")
			}
		}
		c, _, _ := strings.Cut(cells[1], "`")
		got = append(got, c)
		if err := rs.p71Row(c, cells[2], cells[3:7], lead); err != nil {
			return err
		}
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("the commit tables list %d rows, git rev-list --first-parent M..<R> %d commits:\nrows %v\ngit  %v", len(got), len(want), got, want)
	}
	fmt.Printf("    %d rows from M to <R>, each as git classifies it\n", len(got))
	return nil
}

func (rs *cccRS) p71Row(c, kase string, cols []string, lead string) error {
	r := rs.r
	ps, err := r.parents(c)
	if err != nil {
		return err
	}
	meta, err := r.git("log", "-1", "--format=%ae|%s", c)
	if err != nil {
		return err
	}
	author, subj, _ := strings.Cut(meta, "|")
	res := cccResultRE.FindStringSubmatch(kase)
	if strings.Contains(kase, "log unavailable") || strings.Contains(kase, "stand-in result") {
		return fmt.Errorf("%.8s is given a stand-in result: %s", c, kase)
	}
	// clauses of the lead paragraph that name c by its short hash
	var named string
	for _, cl := range strings.Split(lead, ";") {
		if strings.Contains(cl, "`"+c[:8]+"`") {
			named += cl
		}
	}
	if len(ps) == 2 {
		tree, err := r.git("rev-parse", c+"^{tree}")
		if err != nil {
			return err
		}
		switch {
		case r.cleanMerge(c) != nil:
			return fmt.Errorf("%.8s: %v", c, r.cleanMerge(c))
		case !strings.HasPrefix(strings.TrimPrefix(kase, "after E: "), "clean Forge merge of `main` (P-57)") || author != "forge-merger@local" || !strings.Contains(kase, "author `forge-merger@local`"):
			return fmt.Errorf("merge %.8s by %s is listed %q", c, author, kase)
		case !strings.Contains(kase, "`ungated (P-57)`") && !cccUngateRE.MatchString(lead):
			return fmt.Errorf("clean merge %.8s is not listed ungated (P-57)", c)
		case res != nil:
			return fmt.Errorf("clean merge %.8s is given a Forge result", c)
		case !slices.Equal(cols, []string{ps[0], ps[1], tree, tree}):
			return fmt.Errorf("merge %.8s's row reads parents and trees %v, git %v", c, cols, []string{ps[0], ps[1], tree, tree})
		}
		return nil
	}
	if len(ps) != 1 || strings.Join(cols, "") != "" {
		return fmt.Errorf("%.8s has %d parents; its row's merge columns read %v", c, len(ps), cols)
	}
	if m := regexp.MustCompile("single parent `([0-9a-f]{7,40})`").FindStringSubmatch(kase); m == nil || !strings.HasPrefix(ps[0], m[1]) {
		return fmt.Errorf("%.8s's row does not name its single parent %.8s", c, ps[0])
	}
	it := cccIterRE.FindStringSubmatch(subj)
	if author != "forge-engineer@local" || it == nil {
		return fmt.Errorf("%.8s is no Forge iteration commit: %s, %q", c, author, subj)
	}
	if m := regexp.MustCompile(`Forge's iteration ([0-9]+) commit`).FindStringSubmatch(kase); m != nil && m[1] != it[1] {
		return fmt.Errorf("%.8s's row names iteration %s, its subject %s", c, m[1], it[1])
	}
	ns, err := r.nameStatus(c)
	if err != nil {
		return err
	}
	var gitNS, rowNS []string
	logsOnly := true
	for _, l := range ns {
		gitNS = append(gitNS, l[0]+" "+l[len(l)-1])
		logsOnly = logsOnly && ((l[0] == "A" && path.Dir(l[1])+"/" == cccRuns && !strings.HasPrefix(path.Base(l[1]), "lanebase-")) || (strings.HasPrefix(l[0], "R100") && strings.Contains(l[len(l)-1], "/runs/interrupted/")))
	}
	for _, m := range cccNSItemRE.FindAllStringSubmatch(kase, -1) {
		if strings.Contains(m[2], "/") {
			rowNS = append(rowNS, m[1]+" "+m[2])
		}
	}
	slices.Sort(gitNS)
	slices.Sort(rowNS)
	if rowNS == nil {
		m := regexp.MustCompile("(\\w+) `M` lines under").FindStringSubmatch(kase)
		if m == nil || cccCount[m[1]] != len(gitNS) || slices.ContainsFunc(gitNS, func(s string) bool { return !strings.HasPrefix(s, "M ") }) {
			return fmt.Errorf("%.8s's row quotes no --name-status lines matching git's %v", c, gitNS)
		}
	} else if !slices.Equal(rowNS, gitNS) {
		return fmt.Errorf("%.8s's row quotes --name-status %v, git prints %v", c, rowNS, gitNS)
	}
	beenE := c == cccSup || strings.Contains(kase, "has been E")
	if logsOnly && !beenE {
		ok := strings.Contains(kase, "refusal") || strings.Contains(kase, "record") || strings.Contains(kase, "gate-run log commit")
		none := strings.Contains(kase, "no Forge result") || strings.Contains(named, "no Forge result")
		if !ok || !none || res != nil {
			return fmt.Errorf("refusal, record or gate-run log commit %.8s is listed %q", c, kase)
		}
		return nil
	}
	if res == nil || res[1] != it[1] {
		return fmt.Errorf("iteration commit %.8s (iter %s) has no Forge result of its own iteration: %q", c, it[1], kase)
	}
	if c == rs.E && !strings.Contains(kase, "build gate passed, test gate passed") {
		return fmt.Errorf("E's row does not read its gates passed: %q", kase)
	}
	return nil
}

// refusalsOfE checks the Lock refusals block's entry for E against the
// committed lockbusy- logs and its span.
func (rs *cccRS) refusalsOfE() (int, error) {
	ent, err := rs.entry(rs.refusals, "**E `"+rs.E+"`")
	if err != nil {
		return 0, err
	}
	m := regexp.MustCompile("(\\d+) held refusals of 6\\. The span is `(\\d{8}T\\d{4})Z` to `(\\d{8}T\\d{4})Z`: (\\d+) minutes of 1440").FindStringSubmatch(ent)
	if m == nil {
		return 0, errors.New("E's Lock refusals entry states no count and span")
	}
	var n, mins int
	fmt.Sscan(m[1], &n)
	fmt.Sscan(m[4], &mins)
	a, _ := time.Parse("20060102T1504", m[2])
	b, _ := time.Parse("20060102T1504", m[3])
	if n > 6 || int(b.Sub(a).Minutes()) != mins || mins > 1440 {
		return 0, fmt.Errorf("E's refusals: %d of 6 over %s..%s stated %d minutes, computed %v", n, m[2], m[3], mins, b.Sub(a))
	}
	var rows, stamps []string
	for _, l := range strings.Split(ent, "\n") {
		if strings.HasPrefix(l, "| `lockbusy-") || strings.HasPrefix(l, "| `lanerun-") {
			if !strings.Contains(l, "held (2)") {
				return 0, fmt.Errorf("refusal row %q is not held", l)
			}
			rows = append(rows, l)
			stamps = append(stamps, cccStampRE.FindStringSubmatch(l)[1])
			if err := rs.refusalRow(ent, l); err != nil {
				return 0, err
			}
		}
	}
	committed, err := rs.r.lines("ls-tree", "--name-only", rs.r.head, "--", cccRuns)
	if err != nil {
		return 0, err
	}
	nb := 0
	for _, p := range committed {
		if b := path.Base(p); strings.HasPrefix(b, "lockbusy-") && strings.Contains(b, "-"+rs.e7+"-") {
			nb++
			if !strings.Contains(ent, "`"+b+"`") {
				return 0, fmt.Errorf("committed refusal %s is not in E's Lock refusals entry", b)
			}
		}
	}
	slices.Sort(stamps)
	if len(rows) != n || nb > n || stamps[0] != m[2] || stamps[len(stamps)-1] != m[3] {
		return 0, fmt.Errorf("E's entry lists %d rows (%d committed lockbusy logs) stamped %v, stating %d over %s..%s", len(rows), nb, stamps, n, m[2], m[3])
	}
	return n, nil
}

func (rs *cccRS) p71Refusals() error {
	n, err := rs.refusalsOfE()
	fmt.Printf("    held refusals of E: %d of 6\n", n)
	return err
}

var (
	cccRefusedRE = regexp.MustCompile(`^\*\*(?:[A-Z] )?` + "`" + `([0-9a-f]{40})` + "`")
	cccLockLogRE = regexp.MustCompile(`^(lockbusy|lockturn)-(?:win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4})Z\.txt$`)
	cccOuterRE   = regexp.MustCompile(`^lanerun-(?:win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4})Z\.txt$`)
	cccBuildRE   = regexp.MustCompile(`(?m)^lanerun: build ([0-9a-f]{40})$`)
)

// p71History checks every lockbusy-, lockturn- and outer lanerun log the PR
// adds under runs/ against the Lock refusals (P-64) block (P-90 (C4), (C5),
// P-105 (3)): each refusal sits in the entry of the commit it refused with
// its holder, held at its stamp; a log stamped before Q's commit has no build
// line, is named "build: none (pre-rollout)" and is at the head the blob its
// commit added; a later one names its launcher build, which lies between Q
// and origin/main.
func (rs *cccRS) p71History() error {
	r := rs.r
	added, err := r.lines("diff", "--name-only", "--diff-filter=A", r.squash+"^1", r.squash, "--", cccRuns)
	if err != nil {
		return err
	}
	qs, err := r.git("log", "-1", "--format=%cI", cccQ)
	if err != nil {
		return err
	}
	q, err := time.Parse(time.RFC3339, qs)
	if err != nil {
		return err
	}
	ents, cur := map[string]string{}, ""
	for _, l := range strings.Split(rs.refusals, "\n") {
		if strings.HasPrefix(l, "**") {
			cur = ""
			if m := cccRefusedRE.FindStringSubmatch(l); m != nil {
				cur = m[1]
			}
		}
		if cur != "" {
			ents[cur] += l + "\n"
		}
	}
	entryOf := func(sha7 string) (string, string) {
		for c, e := range ents {
			if strings.HasPrefix(c, sha7) {
				return c, e
			}
		}
		return "", ""
	}
	nLock, nOuter, turns := 0, 0, false
	for _, p := range added {
		b := path.Base(p)
		m, o := cccLockLogRE.FindStringSubmatch(b), cccOuterRE.FindStringSubmatch(b)
		if m == nil && o == nil {
			continue
		}
		body, err := r.git("show", r.head+":"+p)
		if err != nil {
			return err
		}
		if err := rs.r.sameAsAdded(p); err != nil {
			return err
		}
		stamp := cccStampRE.FindStringSubmatch(b)[1]
		at, _ := time.Parse("20060102T1504", stamp)
		build := cccBuildRE.FindStringSubmatch(body)
		pre := at.Before(q)
		if pre != (build == nil) {
			return fmt.Errorf("%s stamped %s (Q committed %s) holds build line %v", b, stamp, qs, build)
		}
		if build != nil {
			if err := errors.Join(r.needAnc(cccQ, build[1], true), r.needAnc(build[1], "origin/main", true)); err != nil {
				return fmt.Errorf("%s's launcher build (P-90 (C4)): %v", b, err)
			}
		}
		if o != nil {
			nOuter++
			named := ""
			if c, e := entryOf(o[1]); pre && strings.Contains(e, "| `"+b+"`") && strings.Contains(e, "`build: none (pre-rollout)`") {
				named = "named build: none (pre-rollout) under " + c[:8]
			} else if !pre && strings.Contains(rs.refusals, "`"+build[1]+"`") {
				named = "its build named in the block"
			} else if !pre && o[1] != rs.e7 && strings.Contains(r.body, "vcs.revision="+build[1]) {
				named = "a superseded target's run, its build named by the description's launcher line"
			}
			if named == "" {
				return fmt.Errorf("outer log %s (build %v) is not named as P-90 (C4) asks", b, build)
			}
			fmt.Printf("    %s: %s\n", b, named)
			continue
		}
		nLock++
		turns = turns || m[1] == "lockturn"
		c, e := entryOf(m[2])
		var row string
		for _, l := range strings.Split(e, "\n") {
			if strings.HasPrefix(l, "| `"+b+"`") {
				row = l
			}
		}
		if row == "" {
			return fmt.Errorf("%s is not listed under the commit it refused (%s) in the Lock refusals block", b, m[2])
		}
		cells := strings.Split(strings.Trim(row, " |"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if len(cells) != 9 {
			return fmt.Errorf("%s's row has %d cells, want 9", b, len(cells))
		}
		created, err1 := time.Parse(time.RFC3339, cells[3])
		end, err2 := time.Parse(time.RFC3339, cells[6])
		if err := errors.Join(err1, err2); err != nil || !regexp.MustCompile(`^\d+$`).MatchString(cells[1]) ||
			!regexp.MustCompile(`^`+"`"+`E:\\work\\lanes\\[^`+"`"+`]+\.txt`+"`").MatchString(cells[2]) ||
			at.Add(time.Minute).Before(created) || !at.Before(end) || !strings.HasPrefix(cells[7], "held (2)") {
			return fmt.Errorf("%s's holder (pid %s, log %s, %s to %s, case %s) was not holding at %s (%v)", b, cells[1], cells[2], cells[3], cells[6], cells[7], stamp, err)
		}
		if h := regexp.MustCompile(`(?m)^lanerun: queue state held \d+ ([0-9a-f]{7}) \w+ (\d+) lane lock busy$`).FindStringSubmatch(body); h != nil &&
			(h[2] != cells[1] || !strings.Contains(cells[2], "-"+h[1]+"-")) {
			return fmt.Errorf("%s's log names holder %s of %s, the row %s of %s", b, h[2], h[1], cells[1], cells[2])
		}
		want := "`build: none (pre-rollout)`"
		if !pre {
			want = "`" + build[1] + "`"
		}
		if cells[8] != want {
			return fmt.Errorf("%s's build cell is %s, want %s", b, cells[8], want)
		}
		if head, _, _ := strings.Cut(e, "\n"); c != rs.E && !strings.Contains(head, "superseded") {
			return fmt.Errorf("%s refused %.8s, which is not E, and its entry %q is not marked superseded", b, c, head)
		}
		fmt.Printf("    %s: under %.8s, holder %s, %s\n", b, c, cells[1], strings.Trim(cells[8], "`"))
	}
	if !turns && !strings.Contains(rs.refusals, "There are no `lockturn-` logs.") {
		return errors.New("the PR adds no lockturn- log, but the block does not say so")
	}
	if _, e := entryOf("9ed10c7"); !strings.Contains(e, "| `lockbusy-win-9ed10c7-20261216T2217Z.txt` |") || !strings.Contains(e, "not counted on E (P-105 (3))") {
		return errors.New("lockbusy-win-9ed10c7-20261216T2217Z.txt is not listed under 9ed10c7a as not counted on E")
	}
	if _, e := entryOf("c41ad80"); strings.Count(e, "| `lockbusy-win-c41ad80-") != 2 {
		return errors.New("the two lockbusy-win-c41ad80- logs are not listed under c41ad80e")
	}
	if _, e := entryOf(rs.e7); strings.Contains(e, "`20261216T2217Z` to") {
		return errors.New("E's span starts at 20261216T2217Z")
	}
	fmt.Printf("    %d refusal logs and %d outer lanerun logs the PR adds, each listed as P-90 (C4) asks\n", nLock, nOuter)
	return nil
}

const cccLockLine = `lanerun: lock C:\ProgramData\dsh-lanes\lanes.lock`

var cccAcquiredRE = regexp.MustCompile(`^lanerun: acquired after (\d+(?:\.\d+)?) s$`)

// p71Lock checks P-44 (2) (e) and P-90 (C4) for every run of E in runs/ (an
// interrupted run's files are under runs/interrupted/ and judged by P-62):
// each record has its outer lanerun log, which holds the lock line and one
// acquisition below 1 s; a WSL inner log has its outer log and takes no lock.
func (rs *cccRS) p71Lock() error {
	r := rs.r
	files, err := r.lines("ls-tree", "-r", "--name-only", r.head, "--", cccRuns)
	if err != nil {
		return err
	}
	in := map[string]bool{}
	for _, p := range files {
		if path.Dir(p)+"/" == cccRuns {
			in[path.Base(p)] = true
		}
	}
	recRE := regexp.MustCompile(`^(win|wsl)-` + rs.e7 + `-(\d{8}T\d{4}Z)\.txt$`)
	outRE := regexp.MustCompile(`^lanerun-(win|wsl)-` + rs.e7 + `-(\d{8}T\d{4}Z)(-inner)?\.txt$`)
	var outers []string
	for b := range in {
		if m := recRE.FindStringSubmatch(b); m != nil && !in["lanerun-"+m[1]+"-"+rs.e7+"-"+m[2]+".txt"] {
			return fmt.Errorf("record %s of E has no outer lanerun log", b)
		}
		m := outRE.FindStringSubmatch(b)
		if m == nil {
			continue
		}
		body, err := r.git("show", r.head+":"+cccRuns+b)
		if err != nil {
			return err
		}
		var lock, acq []string
		for _, l := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
			if strings.HasPrefix(l, "lanerun: lock") {
				lock = append(lock, l)
			}
			if strings.HasPrefix(l, "lanerun: acquired after") {
				acq = append(acq, l)
			}
		}
		if m[3] != "" {
			if m[1] != "wsl" || !in["lanerun-wsl-"+rs.e7+"-"+m[2]+".txt"] || len(lock)+len(acq) > 0 {
				return fmt.Errorf("inner log %s needs a WSL outer log of its stamp and no lock lines (has %q %q)", b, lock, acq)
			}
			continue
		}
		if len(lock) != 1 || lock[0] != cccLockLine || len(acq) != 1 {
			return fmt.Errorf("outer log %s holds lock lines %q and acquisitions %q, want one %q and one acquisition", b, lock, acq, cccLockLine)
		}
		a := cccAcquiredRE.FindStringSubmatch(acq[0])
		if a == nil {
			return fmt.Errorf("outer log %s: %q is not an acquisition line", b, acq[0])
		}
		if s, err := strconv.ParseFloat(a[1], 64); err != nil || s >= 1 {
			return fmt.Errorf("outer log %s: %q is not an acquisition below 1 s", b, acq[0])
		}
		outers = append(outers, fmt.Sprintf("%s (acquired after %s s)", b, a[1]))
	}
	if len(outers) == 0 {
		return fmt.Errorf("runs/ holds no outer lanerun log of E %s", rs.e7)
	}
	slices.Sort(outers)
	fmt.Printf("    %s; lock %s\n", strings.Join(outers, ", "), `C:\ProgramData\dsh-lanes\lanes.lock`)
	return nil
}

// sameAsAdded checks that p is at the head the blob its adding commit added.
func (r *cccRepo) sameAsAdded(p string) error {
	add, err := r.lines("log", "--diff-filter=A", "--format=%H", r.head, "--", p)
	if err != nil || len(add) == 0 {
		return fmt.Errorf("no commit adds %s (%v)", p, err)
	}
	head, err1 := r.git("rev-parse", r.head+":"+p)
	then, err2 := r.git("rev-parse", add[len(add)-1]+":"+p)
	if err := errors.Join(err1, err2); err != nil || head != then {
		return fmt.Errorf("%s at the head is %s, as added by %.8s %s (%v)", path.Base(p), head, add[len(add)-1], then, err)
	}
	return nil
}

// cccQ is Stage 3.15's squash commit, P-90 (C3)'s rollout of the launcher.
const cccQ = "975f3c46ab398502bab7bc90e3af33480b6ef680"

var cccHeldRE = regexp.MustCompile(`^lanerun: queue state held \d+ ([0-9a-f]{7}) win (\d+) lane lock busy$`)

// refusalRow checks one refusal row of E: its launcher build lies between Q
// and origin/main (P-90 (C4)); its log, committed and sealed or quoted whole
// in the entry for a session try, holds that build and names the row's
// holder pid and holder run; and the holder was alive at the refusal.
func (rs *cccRS) refusalRow(ent, row string) error {
	r := rs.r
	cells := strings.Split(strings.Trim(row, " |"), "|")
	if len(cells) != 9 {
		return fmt.Errorf("refusal row %q has %d cells, want 9", row, len(cells))
	}
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(cells[0], "`"), "`")
	pid, holderLog, build := cells[1], cells[2], strings.Trim(cells[8], "`")
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(build) {
		return fmt.Errorf("%s: build %q is no launcher commit", name, build)
	}
	if !strings.Contains(rs.refusals, "`"+cccQ[:8]+"`") {
		return errors.New("the Lock refusals block does not name Q 975f3c46")
	}
	if err := errors.Join(r.needAnc(cccQ, build, true), r.needAnc(build, "origin/main", true)); err != nil {
		return fmt.Errorf("%s's launcher build (P-90 (C4)): %v", name, err)
	}
	created, err1 := time.Parse(time.RFC3339, cells[3])
	end, err2 := time.Parse(time.RFC3339, cells[6])
	at, err3 := time.Parse("20060102T1504", cccStampRE.FindStringSubmatch(name)[1])
	if err := errors.Join(err1, err2, err3); err != nil || at.Add(time.Minute).Before(created) || !at.Before(end) {
		return fmt.Errorf("%s at %s: holder created %s, hold end %s: the holder was not holding (%v)", name, at, cells[3], cells[6], err)
	}
	var lines []string
	if res, _ := r.gitx("cat-file", "-e", r.head+":"+cccRuns+name); res.code == 0 {
		body, err := r.git("show", r.head+":"+cccRuns+name)
		if err != nil {
			return err
		}
		lines = strings.Split(body, "\n")
		sum := sha256.Sum256([]byte(strings.Join(lines[:len(lines)-1], "\n") + "\n"))
		if lines[len(lines)-1] != "sha256: "+hex.EncodeToString(sum[:]) {
			return fmt.Errorf("%s's seal %q does not recompute", name, lines[len(lines)-1])
		}
	} else {
		i := strings.Index(ent, "The `session` log")
		if i < 0 || !strings.Contains(cells[0], "not committed under `runs/`") {
			return fmt.Errorf("refusal log %s is not committed under runs/, nor marked so and quoted whole", name)
		}
		for _, m := range regexp.MustCompile("`(lanerun: [^`]+)`").FindAllStringSubmatch(ent[i:], -1) {
			lines = append(lines, m[1])
		}
	}
	held := ""
	for _, l := range lines {
		if m := cccHeldRE.FindStringSubmatch(l); m != nil && m[2] == pid && strings.Contains(holderLog, "-"+m[1]+"-") {
			held = l
		}
	}
	if !slices.Contains(lines, "lanerun: build "+build) || !slices.Contains(lines, "lanerun: not acquired within 0s") || held == "" {
		return fmt.Errorf("%s's log %q does not hold build %s, a refusal and holder pid %s of %s", name, lines, build, pid, holderLog)
	}
	fmt.Printf("    %s: build %.8s between Q and origin/main; %s\n", name, build, held)
	return nil
}

// ---- P-99 ----

func (rs *cccRS) p99List() error {
	base, err := rs.r.git("merge-base", rs.r.squash+"^1", rs.r.head)
	if err != nil {
		return err
	}
	rs.ranges, err = rs.r.lines("diff", "--name-only", base, rs.r.head, "--", "tools/harness-gate")
	fmt.Printf("    base %s: %v\n", base, rs.ranges)
	if err != nil {
		return err
	}
	own, err := rs.r.lines("log", "--first-parent", "--no-merges", "--format=%H", base+".."+rs.r.head, "--", "tools/harness-gate")
	rs.record = own
	return err
}

func (rs *cccRS) p99Names(file, numstat string) error {
	switch {
	case len(rs.ranges) == 0:
		return nil
	case len(rs.ranges) == 1 && rs.ranges[0] == file:
		base, _ := rs.r.git("merge-base", rs.r.squash+"^1", rs.r.head)
		got, err := rs.r.git("diff", "--numstat", base, rs.r.head, "--", file)
		if err == nil && strings.Join(strings.Fields(got), " ") != numstat+" "+file {
			err = fmt.Errorf("numstat %q, want %q", got, numstat+" "+file)
		}
		return err
	}
	return fmt.Errorf("the stage's tools/harness-gate diff names %v", rs.ranges)
}

func (rs *cccRS) p99Only(line string) error {
	if len(rs.record) != 1 || rs.record[0] != cccMm {
		return fmt.Errorf("the stage's own commits touching tools/harness-gate are %v, want only (m) %s", rs.record, cccMm)
	}
	u, err := rs.r.git("diff", "-U0", cccMm+"^", cccMm)
	if err != nil {
		return err
	}
	var minus, plus []string
	for _, l := range strings.Split(u, "\n") {
		switch {
		case strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "+++ "):
		case strings.HasPrefix(l, "-"):
			minus = append(minus, l)
		case strings.HasPrefix(l, "+"):
			plus = append(plus, l)
		}
	}
	if len(minus) != 1 || !strings.Contains(minus[0], line) || len(plus) != 0 {
		return fmt.Errorf("(m)'s -U0 diff deletes %q and adds %q", minus, plus)
	}
	return nil
}

// ---- P-130 ----

type cccGateLog struct {
	name, commit, started, ended, exit, root string
	elapsed                                  int
	passing                                  bool
}

func (rs *cccRS) readGateLog(rev, p string) (cccGateLog, error) {
	g := cccGateLog{name: path.Base(p)}
	body, err := rs.r.git("show", rev+":"+p)
	if err != nil {
		return g, err
	}
	ls := strings.Split(body, "\n")
	field := func(i int, k string) string { v, _ := strings.CutPrefix(ls[i], k); return v }
	if len(ls) < 6 {
		return g, fmt.Errorf("%s has %d lines", g.name, len(ls))
	}
	g.commit, g.started = field(1, "commit: "), field(3, "started: ")
	bad := false
	for _, l := range ls {
		if v, ok := strings.CutPrefix(l, "ended: "); ok {
			g.ended = v
		}
		if strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "panic:") {
			bad = true
		}
		if f := strings.Fields(l); len(f) == 3 && (f[0] == "ok" || f[0] == "FAIL") && f[1] == "github.com/smartpcr/agent-plugin/tools/harness-gate" {
			g.root = strings.Join(f, " ")
		}
	}
	g.exit = field(len(ls)-1, "exit: ")
	a, err1 := time.Parse(time.RFC3339, g.started)
	b, err2 := time.Parse(time.RFC3339, g.ended)
	if err := errors.Join(err1, err2); err != nil {
		return g, fmt.Errorf("%s: %v", g.name, err)
	}
	if b.Before(a) {
		return g, fmt.Errorf("%s ends %s before it starts %s", g.name, g.ended, g.started)
	}
	g.elapsed = int(b.Sub(a).Seconds())
	if err := rs.p52Pinned(); err != nil {
		return g, err
	}
	g.passing = ls[0] == "command: "+cccP52 && ls[2] == "tree: clean" &&
		strings.HasPrefix(ls[3], "started: ") && strings.HasPrefix(ls[len(ls)-2], "ended: ") && g.exit == "0" &&
		strings.HasPrefix(g.root, "ok ") && !bad && g.elapsed >= 0 && g.elapsed <= 1800
	return g, nil
}

// cccP52 is P-52's per-iteration command for the tools/harness-gate module.
const cccP52 = `GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./...`

// p52Pinned checks that the head's implementation plan defines P-52's
// command as cccP52, word for word.
func (rs *cccRS) p52Pinned() error {
	res, err := rs.r.gitx("grep", "-q", "-F", "(P-52: `"+cccP52+"`)", rs.r.head, "--", "docs/stories/harness-DSH-M5/implementation-plan.md")
	if err == nil && res.code != 0 {
		err = fmt.Errorf("the implementation plan at %.8s does not define P-52's command as %s", rs.r.head, cccP52)
	}
	return err
}

func (rs *cccRS) p130Read() error {
	e, err := rs.eEntry()
	if err != nil {
		return err
	}
	if !strings.Contains(e, "no `==== module tools/harness-gate` section") {
		return errors.New("the E entry neither quotes Forge's tools/harness-gate root ok line nor says E's test log has no such section")
	}
	rs.record, err = rs.r.lines("log", "--first-parent", "--diff-filter=A", "--format=%H", rs.E+".."+rs.r.head, "--", cccRuns+"gatetest-"+rs.e7+"-*.txt")
	fmt.Printf("    gate-run log commits of E: %v\n", rs.record)
	return err
}

func (rs *cccRS) gateLogsOf(sha7 string) ([]cccGateLog, error) {
	ps, err := rs.r.lines("ls-tree", "--name-only", rs.r.head, cccRuns)
	var out []cccGateLog
	for _, p := range ps {
		if strings.HasPrefix(path.Base(p), "gatetest-"+sha7+"-") {
			g, err := rs.readGateLog(rs.r.head, p)
			if err != nil {
				return nil, err
			}
			out = append(out, g)
		}
	}
	return out, err
}

func (rs *cccRS) p130Passing() error {
	logs, err := rs.gateLogsOf(rs.e7)
	if err != nil {
		return err
	}
	var pass []cccGateLog
	for _, g := range logs {
		if g.passing && g.commit == rs.E {
			pass = append(pass, g)
		}
	}
	if len(logs) == 0 || len(logs) > 2 || len(pass) != 1 || pass[0].name != logs[len(logs)-1].name {
		return fmt.Errorf("gatetest-%s- logs %v: %d passing, want exactly one, the later", rs.e7, logs, len(pass))
	}
	rs.passing = pass[0].name
	rs.passEnded, _ = time.Parse(time.RFC3339, pass[0].ended)
	fmt.Printf("    %s passes: %s, %d s\n", rs.passing, pass[0].root, pass[0].elapsed)
	return nil
}

func (rs *cccRS) p130Alone() error {
	if len(rs.record) == 0 {
		return errors.New("no commit from E to the head adds E's gatetest- log")
	}
	for _, c := range rs.record {
		ps, err := rs.r.parents(c)
		ns, err2 := rs.r.nameStatus(c)
		if err := errors.Join(err, err2); err != nil {
			return err
		}
		if len(ps) != 1 || len(ns) != 1 || ns[0][0] != "A" {
			return fmt.Errorf("%.8s has %d parents and name-status %v, want one A line", c, len(ps), ns)
		}
	}
	return nil
}

// candidateEntry is the Main repairs block's entry of a candidate by sha7.
func (rs *cccRS) candidateEntry(sha7 string) (string, error) {
	for _, l := range strings.Split(rs.repairs, "\n") {
		if strings.HasPrefix(l, "- **") && regexp.MustCompile("^- \\*\\*(N )?`"+sha7+"[0-9a-f]{33}`").MatchString(l) {
			return cccBlock(rs.repairs, l)
		}
	}
	return "", fmt.Errorf("the Main repairs (P-99) block has no entry for candidate %s", sha7)
}

func (rs *cccRS) p130Listed() error {
	added, err := rs.r.lines("log", "--first-parent", "--no-merges", "--diff-filter=A", "--name-only", "--format=", rs.N+".."+rs.r.head, "--", cccRuns+"gatetest-*.txt")
	if err != nil {
		return err
	}
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	for _, p := range added {
		g, err := rs.readGateLog(rs.r.head, p)
		if err != nil {
			return err
		}
		x7, _, _ := strings.Cut(strings.TrimPrefix(g.name, "gatetest-"), "-")
		ent, err := rs.candidateEntry(x7)
		if err != nil {
			return err
		}
		i := strings.Index(ent, "`"+g.name+"`: run")
		if i < 0 {
			return fmt.Errorf("%s is not listed under its candidate %s", g.name, x7)
		}
		item := norm(ent[i:])
		if j := strings.Index(item[1:], "- `gatetest-"); j >= 0 {
			item = item[:j+1]
		}
		verdict := "non-passing"
		if g.passing {
			verdict = "passing"
		}
		for _, want := range []string{"pid ", "commit: " + g.commit, "tree: clean", "ended: " + g.ended, "exit: " + g.exit, norm(g.root), "started: " + g.started, fmt.Sprintf("%d s", g.elapsed), verdict} {
			if !strings.Contains(item, want) {
				return fmt.Errorf("%s's entry lacks %q", g.name, want)
			}
		}
		if verdict == "passing" && strings.Contains(item, "non-passing") {
			return fmt.Errorf("%s passes but is listed non-passing", g.name)
		}
		if x7 != rs.e7 && g.commit == rs.E {
			return fmt.Errorf("%s of candidate %s names E on its commit line", g.name, x7)
		}
		fmt.Printf("    %s under %s: %s, %d s\n", g.name, x7, verdict, g.elapsed)
	}
	return nil
}

func (rs *cccRS) p130Stamps() error {
	ps, err := rs.r.lines("ls-tree", "--name-only", rs.r.head, cccRuns)
	if err != nil {
		return err
	}
	floor := rs.passEnded.Truncate(time.Minute)
	for _, p := range ps {
		b := path.Base(p)
		if !strings.Contains(b, "-"+rs.e7+"-") || strings.HasPrefix(b, "gatetest-") {
			continue
		}
		m := cccStampRE.FindStringSubmatch(b)
		st, err := time.Parse("20060102T1504", m[1])
		if err != nil || st.Before(floor) {
			return fmt.Errorf("%s is stamped before %s ended %s (%v)", b, rs.passing, rs.passEnded, err)
		}
	}
	return nil
}

func (rs *cccRS) p130Superseded(name, verdict string) error {
	if err := rs.r.needAnc(rs.reviewFixes[0], rs.r.head, true); err != nil {
		return err
	}
	if err := rs.r.needAnc(rs.reviewFixes[0], rs.E, true); err != nil || rs.E == rs.N {
		return fmt.Errorf("E must hold %.8s and not be N (%v)", rs.reviewFixes[0], err)
	}
	logs, err := rs.gateLogsOf(rs.N[:7])
	if err != nil {
		return err
	}
	if len(logs) != 1 || logs[0].name != name {
		return fmt.Errorf("N's gatetest- logs are %v, want only %s", logs, name)
	}
	if res, err := rs.r.gitx("diff", "--exit-code", cccNLog, rs.r.head, "--", cccRuns+name); err != nil || res.code != 0 {
		return fmt.Errorf("%s differs from its blob in d0f83191 (%v)", name, err)
	}
	ent, err := rs.candidateEntry(rs.N[:7])
	if err != nil || !strings.Contains(ent, "**"+verdict+"**") {
		return fmt.Errorf("N's entry does not list %s as %q (%v)", name, verdict, err)
	}
	return nil
}

func (rs *cccRS) p130NoEmpty() error {
	cs, err := rs.r.lines("rev-list", "--first-parent", "--no-merges", rs.N+".."+rs.r.head)
	for _, c := range cs {
		if res, err := rs.r.gitx("diff", "--quiet", c+"~1", c); err != nil || res.code != 1 {
			return fmt.Errorf("%.8s has an empty diff (%v)", c, err)
		}
	}
	return err
}

// ---- P-134 ----

func (rs *cccRS) p134Read() error {
	for _, c := range rs.reviewFixes {
		fmt.Printf("    review fix %s\n", c)
	}
	return nil
}

func (rs *cccRS) p134First(c, n string) error {
	if rs.reviewFixes[0] != c || rs.supersededBy[n[:7]] != c {
		return fmt.Errorf("the first review fix is %s superseding %v, want %s superseding %s", rs.reviewFixes[0], rs.supersededBy, c, n)
	}
	return nil
}

func (rs *cccRS) p134Shape() error {
	r := rs.r
	for _, c := range rs.reviewFixes {
		out, err := r.git("log", "-1", "--format=%P %ae", c)
		if err != nil {
			return err
		}
		if f := strings.Fields(out); len(f) != 2 || f[1] != "forge-engineer@local" {
			return fmt.Errorf("%.8s: %q, want one parent and forge-engineer@local", c, out)
		}
		if err := r.needAnc(rs.N, c, true); err != nil {
			return err
		}
		rfBefore := rs.Rf
		if ch, err := r.lines("log", "--first-parent", "--format=%H", rs.N+".."+c+"^1", "--", cccFleetT); err != nil {
			return err
		} else if len(ch) > 0 {
			rfBefore = ch[0]
		}
		note, err := r.lines("diff", "--name-only", rs.N+"~1", rs.N)
		if err != nil {
			return err
		}
		for _, d := range [][2]string{{rs.N, note[0]}, {rfBefore, cccFleetT}} {
			if res, err := r.gitx("diff", "--exit-code", d[0], c, "--", d[1]); err != nil || res.code != 0 {
				return fmt.Errorf("git diff --exit-code %.8s %.8s -- %s exits %d (%v)", d[0], c, d[1], res.code, err)
			}
		}
	}
	return nil
}

func (rs *cccRS) p134Files(six int) error {
	for i, c := range rs.reviewFixes {
		ns, err := rs.r.nameStatus(c)
		if err != nil {
			return err
		}
		ent, err := rs.entry(rs.reviews, "- **`"+c+"`**")
		if err != nil {
			return err
		}
		var listed []string
		for _, l := range ns {
			p := l[len(l)-1]
			if (l[0] != "M" && l[0] != "A") || !(strings.HasPrefix(p, "src/harness/") || strings.HasPrefix(p, "docs/")) ||
				strings.HasPrefix(p, cccRuns) || strings.Contains(p, "tools/harness-gate") || strings.HasSuffix(p, "fleet_branches_test.go") {
				return fmt.Errorf("%.8s: name-status line %q breaks P-134 (1a), (1b)", c, strings.Join(l, "\t"))
			}
			listed = append(listed, strings.Join(l, "\t"))
			found := false
			for _, fl := range strings.Split(ent, "\n") {
				head, _, ok := strings.Cut(strings.TrimSpace(fl), ": ")
				if !ok || !strings.HasPrefix(head, "- `") || !regexp.MustCompile(`F\d`).MatchString(fl) {
					continue
				}
				for _, t := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(head, -1) {
					found = found || strings.HasSuffix(p, "/"+t[1])
				}
			}
			if !found {
				return fmt.Errorf("%.8s: %s is not listed with the finding it fixes", c, p)
			}
		}
		if !strings.Contains(ent, strings.Join(listed, "\n    ")) {
			return fmt.Errorf("%.8s: the block does not quote its name-status lines %v", c, listed)
		}
		if i == 0 && (len(ns) != six || slices.ContainsFunc(ns, func(l []string) bool { return l[0] != "M" })) {
			return fmt.Errorf("%.8s changes %v, want exactly %d M lines", c, ns, six)
		}
	}
	return nil
}

func (rs *cccRS) p134Between() error {
	cands := map[string]bool{}
	for _, c := range rs.reviewFixes {
		cs, err := rs.r.lines("rev-list", "--reverse", "--first-parent", rs.N+".."+c+"^1")
		if err != nil {
			return err
		}
		for _, x := range cs {
			if cands[x] || rs.r.cleanMerge(x) == nil {
				continue
			}
			ns, err := rs.r.nameStatus(x)
			if err != nil {
				return err
			}
			ok := len(ns) > 0
			for _, l := range ns {
				b := path.Base(l[len(l)-1])
				ok = ok && l[0] == "A" && path.Dir(l[1])+"/" == cccRuns && regexp.MustCompile(`^(gatetest|lockbusy|lockturn|lanerun-win|lanerun-wsl|win|wsl)-`).MatchString(b)
			}
			if !ok {
				return fmt.Errorf("%.8s between N and %.8s is no clean merge, gate-run log, earlier candidate or refusal or record commit", x, c)
			}
		}
		cands[c] = true
	}
	return nil
}

func (rs *cccRS) p134Cause() error {
	for x7, c := range rs.supersededBy {
		if c == rs.E {
			e, err := rs.eEntry()
			if err != nil || !strings.Contains(e, "`Review fix of "+x7+" (P-134)`") {
				return fmt.Errorf("the E entry does not name its cause Review fix of %s (P-134) (%v)", x7, err)
			}
		}
	}
	after, err := rs.r.lines("rev-list", rs.R+".."+rs.r.head)
	for _, c := range after {
		if c == rs.E || strings.Contains(rs.reviews, c[:8]) {
			return fmt.Errorf("%.8s after <R> is E or named in the Review fixes (P-134) block", c)
		}
	}
	return err
}

// ---- P-137, P-140 ----

func (rs *cccRS) p140Read(name string) error {
	body, err := rs.r.git("show", rs.r.head+":"+cccRuns+name)
	if err != nil {
		return err
	}
	rs.record = strings.Split(body, "\n")
	fmt.Printf("    %s: %d lines\n", name, len(rs.record))
	return nil
}

func (rs *cccRS) p140Seal(trailer string) error {
	ls := rs.record
	if ls[len(ls)-1] != trailer {
		return fmt.Errorf("the record's trailer is %q", ls[len(ls)-1])
	}
	sum := sha256.Sum256([]byte(strings.Join(ls[:len(ls)-1], "\n") + "\n"))
	if got := "sha256: " + hex.EncodeToString(sum[:]); got != trailer {
		return fmt.Errorf("the record recomputes to %q", got)
	}
	var failed []string
	for _, l := range ls {
		if g, ok := strings.CutPrefix(l, "harness-gate: FAIL "); ok {
			failed = append(failed, strings.Fields(g)[0])
		}
	}
	if !slices.Equal(failed, []string{"coverage", "budget"}) {
		return fmt.Errorf("failed gates %v, want coverage and budget", failed)
	}
	return nil
}

// gate is the record's section of one gate, from its "gate k/14 <name>"
// line to the next gate's.
func (rs *cccRS) gate(name string) []string {
	var out []string
	in := false
	for _, l := range rs.record {
		if strings.HasPrefix(l, "harness-gate: gate ") {
			f := strings.Fields(l)
			in = len(f) > 3 && f[3] == name
		}
		if in {
			out = append(out, l)
		}
	}
	return out
}

func (rs *cccRS) p140Gates(covTest, budTest string) error {
	cov := rs.gate("coverage")
	var fails []string
	for _, l := range cov {
		if strings.HasPrefix(l, "FAIL ") || strings.HasPrefix(l, "--- FAIL: ") {
			fails = append(fails, l)
		}
		for _, bad := range []string{"remove its CoverageDebt entry", "panic:", "[build failed]", "[setup failed]"} {
			if strings.Contains(l, bad) {
				return fmt.Errorf("coverage gate line %q", l)
			}
		}
		if regexp.MustCompile(`< \d+(\.\d+)?%`).MatchString(l) {
			return fmt.Errorf("coverage gate floor line %q", l)
		}
	}
	if len(fails) != 2 || !strings.HasPrefix(fails[0], "FAIL src/harness/internal/world/ssh:") || !strings.HasPrefix(fails[1], "--- FAIL: "+covTest+" ") {
		return fmt.Errorf("coverage gate failures %q", fails)
	}
	var top []string
	for _, l := range rs.gate("budget") {
		if strings.HasPrefix(l, "--- FAIL: ") {
			top = append(top, strings.Fields(l)[2])
		}
	}
	if !slices.Equal(top, []string{budTest}) {
		return fmt.Errorf("budget gate top-level failures %v", top)
	}
	return nil
}

func (rs *cccRS) p140Sessions() error {
	e := rs.earlier
	t1, err1 := rs.entry(e, "  - **(a) `BudgetEnv` session of `TestBudgetDirSourceFirstMatches`, try 1")
	t2, err2 := rs.entry(e, "  - **(a) `BudgetEnv` session of `TestBudgetDirSourceFirstMatches`, try 2")
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	t1 = t1[:strings.Index(t1, "try 2")]
	for _, want := range []string{"lanerun-win-388d5f9-TestBudgetDirSourceFirstMatches-20261219T2301Z-session.txt", "launcher exit: 121"} {
		if !strings.Contains(t1, want) {
			return fmt.Errorf("session (a)'s try 1 lacks %q", want)
		}
	}
	var code []string
	for _, l := range strings.Split(t2, "\n") {
		if s, ok := strings.CutPrefix(l, "    "); ok {
			code = append(code, s)
		}
	}
	fails, okLine, step5 := 0, false, false
	for _, l := range code {
		fails += cccBool(strings.HasPrefix(l, "--- FAIL: TestBudgetDirSourceFirstMatches "))
		okLine = okLine || regexp.MustCompile(`^ok\s+github.com/smartpcr/agent-plugin/src/harness/internal/util/search`).MatchString(l)
		step5 = step5 || strings.HasPrefix(l, "step 5: ")
	}
	for _, want := range []string{"launcher started: 2026-12-20T00:52:25Z", "FAIL\tgithub.com/smartpcr/agent-plugin/src/harness/internal/util/search\t508.090s", "launcher returned: 2026-12-20T01:01:00Z", "launcher exit: 1"} {
		if !slices.Contains(code, want) {
			return fmt.Errorf("session (a)'s try 2 lacks the line %q", want)
		}
	}
	inv := slices.IndexFunc(code, func(l string) bool { return strings.HasPrefix(l, "invocation: ") })
	if fails != 3 || okLine || !step5 || inv < 0 || !strings.Contains(code[inv], "--ticket 388d5f9-win --wait 0s --hold 30m") ||
		!strings.Contains(code[inv], "lanerun-win-388d5f9-TestBudgetDirSourceFirstMatches-20261220T0052Z-session.txt") {
		return fmt.Errorf("session (a)'s try 2: %d top-level FAIL lines, ok line %v, step 5 %v", fails, okLine, step5)
	}
	if !strings.Contains(e, "not run (P-137 (3) (d))") {
		return errors.New("session (b) is not listed not run (P-137 (3) (d))")
	}
	return nil
}

func cccBool(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (rs *cccRS) p140Attempt(label, never string) error {
	if !strings.Contains(rs.earlier, label) || !strings.Contains(rs.lanesEnd, label) {
		return fmt.Errorf("attempt 1 is not listed %q", label)
	}
	if strings.Contains(rs.r.body, never) {
		return fmt.Errorf("the PR lists %q", never)
	}
	return nil
}

func (rs *cccRS) p140Refusals(log string) error {
	ent, err := rs.entry(rs.refusals, "**E `"+rs.E+"`")
	if err != nil {
		return err
	}
	if !strings.Contains(ent, "| `"+log+"`") || !strings.Contains(ent, "-20261219T2301Z-session.txt` (**`session`**") {
		return errors.New("E's refusal rows lack the lockbusy log or the session try marked session")
	}
	n, err := rs.refusalsOfE()
	if err == nil && n != 2 {
		err = fmt.Errorf("E has %d held refusals, want 2", n)
	}
	return err
}

func (rs *cccRS) p140Files(sha7 string) error {
	ps, err := rs.r.lines("ls-tree", "-r", "--name-only", rs.r.head, "--", cccRuns)
	if err != nil {
		return err
	}
	var got []string
	for _, p := range ps {
		if strings.Contains(path.Base(p), sha7) {
			got = append(got, path.Base(p))
		}
	}
	want := []string{"gatetest-388d5f9-20261219T1800Z.txt", "lanerun-win-388d5f9-20261219T1954Z.txt", "lockbusy-win-388d5f9-20261219T1814Z.txt", "win-388d5f9-20261219T1954Z.txt"}
	if !slices.Equal(got, want) {
		return fmt.Errorf("runs/ files holding %s: %v, want %v", sha7, got, want)
	}
	added, err := rs.r.lines("log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", rs.R+".."+rs.r.head, "--", cccRuns)
	if err == nil && len(added) > 0 {
		err = fmt.Errorf("commits after <R> add runs/ files: %v", added)
	}
	return err
}

func (rs *cccRS) p140End() error {
	for _, want := range []string{rs.E, "`win-388d5f9-20261219T1954Z.txt`", rs.R, "-20261219T2301Z-session.txt", "-20261220T0052Z-session.txt",
		"**(b) coverage session of `TestRemoteWatchPollResyncsAfterADropBetweenPolls`:** `not run`", "**Counts on E:** Windows 1 of 3, WSL 0 of 3, held refusals 2 of 6.",
		"Stage 5.2's lanes end on E under P-140 (1); no lane record of E qualifies; the two-lane proof of Stage 5.2's integrated code is Stage 3.16's records."} {
		if !strings.Contains(rs.lanesEnd, want) {
			return fmt.Errorf("the Lanes end (P-140) block lacks %q", want)
		}
	}
	return nil
}

func (rs *cccRS) p140Fixes() error {
	fixes, err := rs.r.lines("log", "--reverse", "--first-parent", "--no-merges", "--author=forge-engineer@local", "--format=%H", rs.R+".."+rs.r.head)
	if err != nil {
		return err
	}
	if len(fixes) == 0 {
		if !strings.Contains(rs.lanesEndFixes, "none") {
			return errors.New("no lanes-end fix exists but the block does not read none")
		}
		return nil
	}
	named := regexp.MustCompile("(?m)^\\d+\\. \\*\\*`([0-9a-f]{40})`\\*\\*").FindAllStringSubmatch(rs.lanesEndFixes, -1)
	var got []string
	for _, m := range named {
		got = append(got, m[1])
	}
	if !slices.Equal(got, fixes) {
		return fmt.Errorf("the Lanes-end fixes block lists %v, git prints %v", got, fixes)
	}
	for _, c := range fixes {
		if err := rs.r.shape(c, "forge-engineer@local", cccLanesEndSubj); err != nil {
			return err
		}
	}
	if last := fixes[len(fixes)-1]; !strings.Contains(rs.lanesEndFixes, "**Forge's result on `"+last[:8]+"`: passed.**") {
		return fmt.Errorf("the newest lanes-end fix %.8s has no passed Forge result", last)
	}
	return nil
}

func (rs *cccRS) p140Lanes() error {
	if e, err := rs.eEntry(); err != nil || !strings.Contains(rs.lanes, rs.R) || e == "" {
		return fmt.Errorf("the Stage 5.2 lanes (P-71) block no longer names E and <R> (%v)", err)
	}
	fixes, err := rs.r.lines("log", "--first-parent", "--no-merges", "--author=forge-engineer@local", "--format=%H", rs.R+".."+rs.r.head)
	for _, c := range fixes {
		lanes := strings.Replace(rs.lanes, rs.lanesEnd, "", 1)
		lanes = strings.Replace(lanes, rs.lanesEndFixes, "", 1)
		if strings.Contains(lanes, c[:8]) || strings.Contains(rs.reviews, c[:8]) {
			return fmt.Errorf("lanes-end fix %.8s is named in the lanes or review-fix block", c)
		}
	}
	for _, l := range strings.Split(rs.r.body, "\n") {
		if (strings.HasPrefix(l, "### ") || strings.HasPrefix(l, "**")) && strings.Contains(l, "Accepted failures") {
			blk, _ := cccBlock(rs.r.body, l)
			if strings.Contains(blk, rs.e7) {
				return fmt.Errorf("an Accepted failures block names a record of %s", rs.e7)
			}
		}
	}
	return err
}

func cccRepoSteps(ctx *godog.ScenarioContext, rs *cccRS) {
	ctx.Step(`^a full-history checkout with origin/main fetched and PR 759's head, squash commit and description read with gh$`, rs.ready)

	ctx.Step(`^S, S9, M, E, N and the records commit are read from origin/main's log and the PR's blocks$`, rs.p71Read)
	ctx.Step(`^E is "([^"]*)" and the records commit is "([^"]*)", as the "Lanes end \(P-140\)" block sets them$`, rs.p71ER)
	ctx.Step(`^M holds S, its first parent lacks S, and it is a clean Forge merge or an agent merge of exactly the "Agent merge \(P-66 \(3\)\)" block's files$`, rs.p71M)
	ctx.Step(`^E is a single-parent forge-engineer@local commit with a change, never M, f1498b86, FR or FRb, holding S9, N, M, c41ad80e, a7219175, f1498b86, FR and Rf$`, rs.p71E)
	ctx.Step(`^N adds only its lanebase note naming S9, FR and Rf, and E holds that note unchanged$`, rs.p71N)
	ctx.Step(`^the E entry names a7219175 and its cause "([^"]*)", Forge's gates on E passed and no "P-101 \(5\) only \(P-106 \(4\)\)" label is given to E$`, rs.p71EEntry)
	ctx.Step(`^E's coverage\.go holds no soffice entry, a7219175's numstat is "([^"]*)" and the "Main repairs \(P-99\)" block's six-test check exits 0$`, rs.p71Coverage)
	ctx.Step(`^FR and FRb lack S9 and are listed "not E \(lacks S9, P-113\)", and no lane record names c41ad80e or 9ed10c7a on its commit line$`, rs.p71NotE)
	ctx.Step(`^every first-parent commit from E to the head is a clean Forge merge, a runs/ log commit of E or of a candidate E superseded, or after the records commit a lanes-end fix or a crew fix$`, rs.p71Chain)
	ctx.Step(`^every first-parent commit from M to 729f1497 has one row in the "Stage 5\.2 lanes \(P-71\)" block's commit tables, oldest first, with git's parents, trees and name-status lines, each clean merge ungated, each refusal, record or gate-run log commit with no Forge result and each other iteration commit, E included, with the Forge result of its own iteration$`, rs.p71Table)
	ctx.Step(`^the "Lock refusals \(P-64\)" block holds at most 6 held refusals of E within 1440 minutes, matching the committed refusal logs, each launcher build lying between Q 975f3c46 and origin/main and each holder named by the refusal's sealed log and holding at its stamp$`, rs.p71Refusals)
	ctx.Step(`^every lockbusy, lockturn and outer lanerun log the PR adds is listed under the commit it refused with its holder and its build, "build: none \(pre-rollout\)" before Q at the blob its commit added, the c41ad80e and 9ed10c7a refusals not counted on E$`, rs.p71History)
	ctx.Step(`^each run of E in runs/ has an outer lanerun log holding "lanerun: lock C:\\ProgramData\\dsh-lanes\\lanes\.lock" and one "lanerun: acquired after <s> s" with <s> below 1, and a WSL inner log of E has its outer log and takes no lock$`, rs.p71Lock)

	ctx.Step(`^the stage's tools/harness-gate diff is listed from origin/main's last merged commit to the head, with Forge's clean merges of main excluded$`, rs.p99List)
	ctx.Step(`^it names nothing, or only "([^"]*)" with numstat "([^"]*)"$`, rs.p99Names)
	ctx.Step(`^the stage's only own commit touching tools/harness-gate is a7219175, whose -U0 diff deletes the "([^"]*)" line and adds none$`, rs.p99Only)

	ctx.Step(`^E's Forge result is read from the "Stage 5\.2 lanes \(P-71\)" block and E's gate-run log commits are listed from E to the head$`, rs.p130Read)
	ctx.Step(`^E's test log quotes no tools/harness-gate section, at most two "gatetest-388d5f9-" logs exist and exactly one, the later, passes under P-124 \(3\) within 1800 seconds$`, rs.p130Passing)
	ctx.Step(`^each of E's gate-run logs is added alone by a single-parent commit$`, rs.p130Alone)
	ctx.Step(`^the "Main repairs \(P-99\)" block lists every Stage 5\.2 gatetest log under its candidate with its pid, verdict, commit, tree, ended, exit, root line, started and elapsed seconds matching the file$`, rs.p130Listed)
	ctx.Step(`^every lane record and lockbusy or lockturn log of E is stamped no earlier than the passing log's ended line$`, rs.p130Stamps)
	ctx.Step(`^no superseded candidate's log qualifies E, and "([^"]*)" is the only log of N, byte-identical to d0f83191's and listed "([^"]*)"$`, rs.p130Superseded)
	ctx.Step(`^no first-parent commit from N to the head other than a clean Forge merge has an empty diff$`, rs.p130NoEmpty)

	ctx.Step(`^the "Review fixes \(P-134\)" block is read and each review fix it names is checked against git$`, rs.p134Read)
	ctx.Step(`^the block names "([^"]*)" as the review fix that supersedes N "([^"]*)"$`, rs.p134First)
	ctx.Step(`^each review fix has one parent and the author forge-engineer@local, descends from N and keeps N's lanebase note and Rf's fleet_branches_test\.go unchanged$`, rs.p134Shape)
	ctx.Step(`^each review fix changes only M or A lines under src/harness/ or docs/, outside runs/ and tools/harness-gate, each file listed with the finding it fixes, and 943d5396 exactly its six M lines$`, func() error { return rs.p134Files(6) })
	ctx.Step(`^every first-parent commit from N to each review fix's parent is a clean Forge merge, a gate-run log commit, an earlier candidate or a refusal or record commit$`, rs.p134Between)
	ctx.Step(`^the "Stage 5\.2 lanes \(P-71\)" block names E's cause as the review fix of the candidate E superseded, and no commit after 729f1497 is named in the "Review fixes \(P-134\)" block or is E$`, rs.p134Cause)

	ctx.Step(`^"([^"]*)" is read at the head, the runs/ tree is listed and the "Earlier records \(P-111\)", "Lock refusals \(P-64\)", "Lanes end \(P-140\)" and "Lanes-end fixes \(P-140\)" blocks are read$`, rs.p140Read)
	ctx.Step(`^the record's trailer is "([^"]*)" and seals the record, whose only failed gates are coverage and budget$`, rs.p140Seal)
	ctx.Step(`^the coverage gate's only failure is the world/ssh binary failing "([^"]*)", and the budget gate's only top-level failure is "([^"]*)"$`, rs.p140Gates)
	ctx.Step(`^the "Earlier records \(P-111\)" block holds session \(a\)'s try 1 refused with "launcher exit: 121" and its try 2 failing 3 runs with "launcher exit: 1", and session \(b\) "not run \(P-137 \(3\) \(d\)\)"$`, rs.p140Sessions)
	ctx.Step(`^attempt 1 is listed "([^"]*)" and nowhere as "([^"]*)"$`, rs.p140Attempt)
	ctx.Step(`^the "Lock refusals \(P-64\)" block lists "([^"]*)" and session \(a\)'s try 1 marked session, with held refusals 2 of 6$`, rs.p140Refusals)
	ctx.Step(`^the runs/ files whose names hold "([^"]*)" are exactly E's gatetest, lanerun, lockbusy and win files, and no commit adds a runs/ file after 729f1497$`, rs.p140Files)
	ctx.Step(`^the "Lanes end \(P-140\)" block names E, the record, 729f1497, both tries of \(a\), \(b\) not run, the counts and its closing sentence$`, rs.p140End)
	ctx.Step(`^the "Lanes-end fixes \(P-140\)" block lists exactly the forge-engineer@local commits after 729f1497, oldest first, each of P-140 \(1a\)'s shape, the newest one's Forge result passed$`, rs.p140Fixes)
	ctx.Step(`^the "Stage 5\.2 lanes \(P-71\)" block still names E and 729f1497, no lanes-end fix is named there or in the "Review fixes \(P-134\)" block, and no "Accepted failures" block names a record of 388d5f91$`, rs.p140Lanes)

	cccCrewSteps(ctx, rs)
}
