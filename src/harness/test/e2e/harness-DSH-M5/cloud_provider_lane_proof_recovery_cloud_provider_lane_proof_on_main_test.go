//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

// Stage 17.1 (P-163), mode R: PR #879's two-lane proof, judged on the live PRs and the
// files committed at its head. Nothing is cached between runs, and nothing is skipped.

const (
	clpFeature = "cloud_provider_lane_proof_recovery_cloud_provider_lane_proof_on_main.feature"
	clpCov     = "tools/harness-gate/coverage.go"
	clpS316    = "2722a51ff6c21975a892bf791e43c165dcef7cee"
	clpBlock   = "Cloud provider lane proof (P-163)"
	clpAsides  = "Other failures seen (P-194)"
	clpBrS18   = "ws/harness-DSH-M5/phase-windows-lane-main-repair-recovery-stage-windows-lane-test-repairs-on-main"
	clpBrS21   = "ws/harness-DSH-M5/phase-lane-proof-test-repair-recovery-stage-lane-proof-timeout-and-plugin-start-repairs-on-main"
)

// clpWorld is the evidence one run reads. Each part is read once, and a part that could
// not be read fails every scenario that needs it.
type clpWorld struct {
	once struct{ pre, desc, git, e, recs sync.Once }
	err  struct{ pre, desc, git, e, recs error }

	n        string
	pr, p766 *clpPR
	g        m5bvGit
	root     string
	h, b, e  string
	files    []string // committed under runs/ at h with E's sha7 in the name
	recs     map[string]*clpRec
	fails    map[string][]clpFailure
	asideBad map[string][]string
	alone    map[string]map[string][]string
}

var clpW = &clpWorld{}

type clpState struct {
	*clpWorld
	s42, s21, s18, s2 string
	s21PR             string
	commits           []clpCommit
	status            []string
	diffs             [][]string // the diffs whose packages a failure may not be in
	second            string
	tagged            map[string][2]string // lane -> transcript name, launcher log name
	outer             []string
	notes             []string // the persisted.notes lines notesHold checked
}

type clpCommit struct {
	hash    string
	parents []string
	status  []string
}

func (s *clpState) merged(pr string) (string, error) {
	o, err := m5bvGh("pr", "view", pr, "--repo", m5bvRepo, "--json", "mergeCommit", "--jq", ".mergeCommit.oid")
	return strings.TrimSpace(o), err
}

// one is the number and merge commit of the one PR of a branch.
func (s *clpState) one(branch, state string) (n, oid string, err error) {
	o, err := m5bvGh("pr", "list", "--repo", m5bvRepo, "--state", state, "--head", branch, "--json", "number,mergeCommit", "--jq", `.[] | "\(.number) \(.mergeCommit.oid)"`)
	if err != nil {
		return "", "", err
	}
	f := strings.Fields(o)
	if len(f) != 2 {
		return "", "", fmt.Errorf("gh pr list --head %s printed %q, want exactly one PR", branch, o)
	}
	return f[0], f[1], nil
}

func (s *clpState) show(name string) (string, error) {
	stdout, stderr, code, err := m5arRun(s.root, "git", "--no-pager", "show", s.h+":"+m5bvRuns+name)
	if err != nil || code != 0 {
		return "", fmt.Errorf("git show %s: exit %d: %s (%v)", name, code, stderr, err)
	}
	return stdout, nil
}

func (s *clpState) holds(c *m5bvChk, in string, hashes ...string) {
	for _, x := range hashes {
		code, err := s.g.ancestor(x, in)
		c.must(err == nil && code == 0, "git merge-base --is-ancestor %s %s: exit %d (%v)", x, in, code, err)
	}
}

// Background.

func (s *clpState) preflight(branch string) error {
	s.once.pre.Do(func() {
		_, err := m5bvGh("auth", "status")
		if err == nil {
			s.n, _, err = s.one(branch, "all")
		}
		for _, n := range []string{m5bvPR, s.n} {
			var o string
			if err == nil {
				o, err = m5bvGh("api", "repos/"+m5bvRepo+"/pulls/"+n, "--jq", ".number")
			}
			if err == nil && strings.TrimSpace(o) != n {
				err = fmt.Errorf("pulls/%s printed %q", n, o)
			}
		}
		if err != nil {
			s.err.pre = fmt.Errorf("fail (preflight: service:github-test-repo): %w", err)
		}
	})
	return s.err.pre
}

func (s *clpState) describe() error {
	s.once.desc.Do(func() {
		var e1, e2 error
		s.pr, e1 = clpDescribe(s.n)
		s.p766, e2 = clpDescribe(m5bvPR)
		s.err.desc = errors.Join(e1, e2)
	})
	return s.err.desc
}

func (s *clpState) fetch() error {
	s.once.git.Do(func() { s.err.git = s.doFetch() })
	return s.err.git
}

func (s *clpState) doFetch() error {
	var err error
	if s.root, err = m5clRepoRoot(); err != nil {
		return err
	}
	s.g = m5bvGit(s.root)
	if o, err := s.g.out("rev-parse", "--is-shallow-repository"); err != nil || o != "false" {
		return fmt.Errorf("this clone has no full history (--is-shallow-repository printed %q, %v)", o, err)
	}
	if _, err := s.g.out("fetch", "--quiet", "origin", "main"); err != nil {
		return err
	}
	for _, p := range []*clpPR{s.p766, s.pr} {
		if _, err := s.g.out("fetch", "--quiet", "origin", "refs/pull/"+p.n+"/head"); err != nil {
			return err
		}
		if got, err := s.g.out("rev-parse", "FETCH_HEAD"); err != nil || got != p.head {
			return fmt.Errorf("PR #%s: the fetched head is %s, its live headRefOid is %s (%v)", p.n, got, p.head, err)
		}
	}
	s.h = s.pr.head
	s.b, err = s.g.out("merge-base", s.h, "origin/main")
	return err
}

func (s *clpState) modeE(mode, end string) error {
	s.once.e.Do(func() { s.err.e = s.findE(mode, end) })
	return s.err.e
}

func (s *clpState) findE(mode, end string) error {
	blk, err := s.pr.block(clpBlock)
	if err != nil {
		return err
	}
	if m := regexp.MustCompile(`(?m)^- Mode: \*\*(\w)\*\*\.`).FindAllStringSubmatch(blk, -1); len(m) != 1 || m[0][1] != mode {
		return fmt.Errorf("the block's mode lines are %q, want one, mode %s", m, mode)
	}
	ls, err := s.g.lines("log", "--format=%H", "-S", end, s.h, "--", m5bvDHS51)
	if err != nil || len(ls) != 1 {
		return fmt.Errorf("git log -S %q printed %q, want exactly one commit (%v)", end, ls, err)
	}
	s.e = ls[0]
	all, err := s.g.lines("ls-tree", "-r", "--name-only", s.h, "--", m5bvRuns)
	for _, f := range all {
		if strings.Contains(path.Base(f), "-"+s.e[:7]+"-") {
			s.files = append(s.files, strings.TrimPrefix(f, m5bvRuns))
		}
	}
	return err
}

// records reads the records of E and judges each of their failures by P-194.
func (s *clpState) records() error {
	s.once.recs.Do(func() { s.err.recs = s.readRecords() })
	return s.err.recs
}

func (s *clpState) readRecords() error {
	s.recs, s.fails, s.asideBad = map[string]*clpRec{}, map[string][]clpFailure{}, map[string][]string{}
	s.alone = map[string]map[string][]string{}
	mb, err := s.g.out("merge-base", "origin/main", s.e)
	if err != nil {
		return err
	}
	diff, err := s.g.lines("diff", "--name-only", mb, s.e)
	if err != nil {
		return err
	}
	owned := map[string]bool{}
	for _, f := range diff {
		owned[f] = true
	}
	blk, err := s.pr.block(clpAsides)
	if err != nil {
		return err
	}
	for _, f := range s.files {
		m := regexp.MustCompile(`^(win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z\.txt$`).FindStringSubmatch(f)
		if m == nil {
			continue
		}
		if s.recs[m[1]] != nil {
			return fmt.Errorf("two %s records of E: %s and %s", m[1], s.recs[m[1]].name, f)
		}
		text, err := s.show(f)
		if err != nil {
			return err
		}
		r := clpParseRec(f, text)
		s.recs[m[1]] = r
		if slices.Contains(s.files, "alone-"+f) {
			a, err := s.show("alone-" + f)
			if err != nil {
				return err
			}
			s.alone[m[1]] = clpSections(plpLines(a))
		}
		s.fails[m[1]], s.asideBad[m[1]] = clpAside(r, s.alone[m[1]], s.e, owned, s.declares, blk)
	}
	if s.recs["win"] == nil || s.recs["wsl"] == nil {
		return fmt.Errorf("E %s has records %v, want one of each lane", s.e, s.files)
	}
	return nil
}

func (s *clpState) declares(f clpFailure) (string, error) {
	o, _, err := s.g.run("grep", "-l", "-E", `^func `+f.test+`\(`, s.e, "--", ":(glob)"+f.dir()+"/*_test.go")
	src := strings.TrimPrefix(o, s.e+":")
	if err != nil || src == "" || strings.Contains(src, "\n") {
		return "", fmt.Errorf("%s of %s is declared by %q at E, want one file (%v)", f.test, f.pkg, o, err)
	}
	return src, nil
}

func (s *clpState) each(f func(r *clpRec)) {
	for _, l := range []string{"win", "wsl"} {
		f(s.recs[l])
	}
}

// Scenario 1.

func (s *clpState) stageMerges() (err error) {
	if s.s42, err = s.merged(m5bvPR); err != nil {
		return err
	}
	s.s21PR, s.s21, err = s.one(clpBrS21, "merged")
	return err
}

func (s *clpState) readDiff() (err error) {
	if s.status, err = s.g.lines("diff", "--name-status", s.b, s.h); err != nil {
		return err
	}
	ls, err := s.g.lines("log", "--first-parent", "--no-merges", "--format=%H %P", s.b+".."+s.h)
	for _, l := range ls {
		f := strings.Fields(l)
		c := clpCommit{hash: f[0], parents: f[1:]}
		if c.status, err = s.g.lines("diff", "--name-status", c.hash+"~1", c.hash); err != nil {
			return err
		}
		s.commits = append(s.commits, c)
	}
	if err == nil && len(s.commits) == 0 {
		err = errors.New("the PR has no commit of its own")
	}
	return err
}

func (s *clpState) cleanMerges() error {
	ms, err := s.g.lines("log", "--first-parent", "--merges", "--format=%H", s.b+".."+s.h)
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	for _, m := range ms {
		ok, why, err := m5bvCleanMerge(s.g, m, "")
		c.must(ok && err == nil, "merge %s is not a clean Forge merge: %s (%v)", m, why, err)
	}
	return c.err("the PR's merges")
}

func (s *clpState) diffFiles(ev, runs string) error {
	c := &m5bvChk{}
	n := 0
	for _, l := range s.status {
		if l == "M\t"+ev {
			n++
			continue
		}
		c.must(strings.HasPrefix(l, "A\t"+runs) || l == "M\t"+clpCov, "the PR's diff holds %q", l)
	}
	c.must(n == 1, "%s is changed %d times", ev, n)
	return c.err("the PR's diff")
}

// covLines are the removed and added lines of a coverage.go diff.
func (s *clpState) covLines(a, b string) (del, add []string, err error) {
	ls, err := s.g.lines("diff", "-U0", a, b, "--", clpCov)
	for _, l := range ls {
		if strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "--- ") {
			del = append(del, strings.Join(strings.Fields(l[1:]), " "))
		} else if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++ ") {
			add = append(add, l[1:])
		}
	}
	return del, add, err
}

func (s *clpState) coverageGo(file string) error {
	entry := []string{`"` + clpMod + `src/harness/internal/context/skill/fsprovider": 84,`}
	c := &m5bvChk{}
	m17 := 0
	for _, x := range s.commits {
		if slices.Contains(x.status, "M\t"+file) {
			m17++
			del, add, err := s.covLines(x.hash+"^", x.hash)
			c.must(err == nil && slices.Equal(del, entry) && len(add) == 0, "%s removes %q and adds %q (%v)", x.hash, del, add, err)
		}
	}
	del, add, err := s.covLines(s.b, s.h)
	switch {
	case err != nil:
		return err
	case len(del)+len(add) > 0:
		c.must(slices.Equal(del, entry) && len(add) == 0, "the PR removes %q from %s and adds %q", del, file, add)
	default: // main's own removal U converged with (m17), or came by a clean merge
		us, err := s.g.lines("log", "--format=%H", "-S", "context/skill/fsprovider", s.b, "--", file)
		if err != nil || len(us) == 0 {
			return fmt.Errorf("the PR leaves %s as it was and main never removed the entry (%v)", file, err)
		}
		del, add, err := s.covLines(us[0]+"^", us[0])
		c.must(err == nil && slices.Contains(del, entry[0]) && !strings.Contains(strings.Join(add, "\n"), "context/skill/fsprovider"),
			"main's %s removes %q and adds %q (%v)", us[0], del, add, err)
	}
	c.must(m17 <= 1, "%d commits change %s", m17, file)
	return c.err(file)
}

func (s *clpState) evidenceLines(string) error {
	ls, err := s.g.lines("diff", "-U0", s.b, s.h, "--", m5bvDHS51)
	if err != nil {
		return err
	}
	var add []string
	hunks := 0
	c := &m5bvChk{}
	for _, l := range ls {
		switch {
		case strings.HasPrefix(l, "@@"):
			hunks++
		case strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++ "):
			add = append(add, l[1:])
		case strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "--- "):
			c.failf("it loses %q", l[1:])
		}
	}
	want := [][2]string{
		{"Lane evidence base (P-163): S42 " + s.s42 + " (#766);", "M5-TC-14 included (Stage 17.1 E 1)."},
		{"Lane evidence base (P-184): S42 " + s.s42 + " (#766);", "(Stage 17.1 E 2)."},
		{"Lane evidence base (P-189): S42 " + s.s42 + " (#766); S21 " + s.s21 + " (#" + s.s21PR + ");", "(Stage 17.1 E 3)."},
	}
	c.must(hunks == 1 && len(add) == 3, "%d lines in %d places, want 3 in one", len(add), hunks)
	for i := 0; i < min(len(add), 3); i++ {
		c.must(strings.HasPrefix(add[i], want[i][0]) && strings.HasSuffix(add[i], want[i][1]), "line %d is %q, want %q ... %q", i+1, add[i], want[i][0], want[i][1])
	}
	return c.err("DH-S-51.md")
}

func (s *clpState) commitKinds() error {
	c := &m5bvChk{}
	run := regexp.MustCompile(`^(A\t` + m5bvRuns + `\S+|R100\t` + m5bvRuns + `[^/\s]+\t` + m5bvRuns + `interrupted/\S+)$`)
	for i, x := range s.commits {
		c.must(len(x.parents) == 1, "%s has %d parents", x.hash, len(x.parents))
		if slices.Equal(x.status, []string{"M\t" + m5bvDHS51}) {
			continue
		}
		if slices.Equal(x.status, []string{"M\t" + clpCov}) {
			continue
		}
		most := 20
		if i == 0 {
			most = 12
		}
		c.must(len(x.status) > 0 && len(x.status) <= most, "%s lists %d files, want 1 to %d", x.hash, len(x.status), most)
		for _, l := range x.status {
			c.must(run.MatchString(l), "%s lists %q", x.hash, l)
			c.must(i == 0 || len(x.status) == 1 || !strings.Contains(l, "/alone-"), "%s adds an alone- file beside others", x.hash)
		}
	}
	return c.err("the PR's commits")
}

func (s *clpState) evidenceCommits(e2, e1 string) error {
	picks := map[string][]string{}
	for _, n := range []string{"3", "2", "1"} {
		ls, err := s.g.lines("log", "--format=%H", "-S", "(Stage 17.1 E "+n+").", s.h, "--", m5bvDHS51)
		if err != nil {
			return err
		}
		picks[n] = ls
	}
	return (&m5bvChk{bad: clpEvidence(s.commits, picks, s.e, e2, e1)}).err("the evidence commits")
}
func (s *clpState) recordsCommit() error {
	if err := s.records(); err != nil {
		return err
	}
	c := &m5bvChk{}
	lane := 0
	for _, l := range s.commits[0].status { // git log lists the newest first
		n := path.Base(l)
		if a, ok := strings.CutPrefix(n, "alone-"); ok {
			c.must(a == s.recs["win"].name || a == s.recs["wsl"].name, "%s is beside no record of E", n)
			continue
		}
		lane++
		c.must(strings.Contains(n, "-"+s.e[:7]+"-"), "%s is no file of E", n)
	}
	c.must(lane > 0 && lane <= 10, "%d lane and session files, want 1 to 10", lane)
	return c.err("the Records commit " + s.commits[0].hash)
}

func (s *clpState) addedNames() error {
	var added []string
	old := []string{
		"lanerun-win-88978ca-20261222T1405Z.txt", "win-88978ca-20261222T1405Z.txt",
		"interrupted/lanerun-win-974675e-20261222T1816Z.txt", "interrupted/win-974675e-20261222T1816Z.txt",
	}
	c := &m5bvChk{}
	for _, l := range s.status {
		f, ok := strings.CutPrefix(l, "A\t"+m5bvRuns)
		if ok {
			added = append(added, f)
		}
		if !ok || slices.Contains(s.files, f) {
			continue
		}
		i := slices.Index(old, f)
		c.must(i >= 0, "%s is no file of E, E 1 or E 2", f)
		if i >= 0 {
			old = slices.Delete(old, i, i+1)
		}
	}
	c.must(len(old) == 0, "not added: %v", old)
	_, bad := clpTaggedSet(added, s.e[:7])
	c.bad = append(c.bad, bad...)
	return c.err("the added files")
}

func (s *clpState) scans() error {
	cmd, err := clpScanCommand(s.root)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "clp-scan-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	in := map[string]string{"description.md": s.pr.body}
	add := func(name, a, b string) error {
		ls, err := s.g.lines("diff", a, b)
		var t strings.Builder
		for _, l := range ls {
			if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++ ") {
				t.WriteString(l[1:] + "\n")
			}
		}
		in[name] = t.String()
		return err
	}
	if err := add("pr.txt", s.b, s.h); err != nil {
		return err
	}
	for _, x := range s.commits {
		if err := add(x.hash[:8]+".txt", x.hash+"~1", x.hash); err != nil {
			return err
		}
	}
	c := &m5bvChk{}
	for name, text := range in {
		if err := clpScan(cmd, dir, name, text); err != nil {
			c.failf("%v", err)
		}
	}
	return c.err("P-200 (3) (b)'s scan")
}

// Scenario 2.

func (s *clpState) readEachRecord() error {
	c := &m5bvChk{}
	s.each(func(r *clpRec) { c.must(len(r.lines) > 0 && r.ran > 0, "%s starts no gate", r.name) })
	return c.err("the records of E")
}

func (s *clpState) pr766Ended() error {
	c := &m5bvChk{}
	c.must(regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(m5bvMarker)).MatchString(s.p766.body), "PR #766 has no line %q", m5bvMarker)
	blk, err := s.p766.block("Lanes end (P-163)")
	c.must(err == nil && strings.Contains(blk, "\nsoffice figure (P-96 (4)): moved to Stage 17.1 (P-163 (6) (d'))\n"), "its Lanes end block does not move the soffice figure (%v)", err)
	return c.err("PR #766's description")
}

func (s *clpState) ancestry(s16 string) (err error) {
	if err = s.stageMerges(); err != nil {
		return err
	}
	if _, s.s18, err = s.one(clpBrS18, "merged"); err != nil {
		return err
	}
	c := &m5bvChk{}
	s.holds(c, s.e, s.s42, s16, s.s18, s.s21)
	line, err := s.g.out("show", s.e+":"+m5bvDHS51)
	c.must(err == nil && strings.Contains(line, "S21 "+s.s21+" (#"+s.s21PR+");"), "E's own line does not name S21 %s (%v)", s.s21, err)
	return c.err("what E holds")
}

func (s *clpState) wholeRecords() error {
	c := &m5bvChk{}
	s.each(func(r *clpRec) {
		c.bad = append(c.bad, r.whole(s.e)...)
		log, err := s.show("lanerun-" + r.name)
		want := "0"
		for _, g := range r.gates {
			if !g.pass {
				want = "1"
			}
		}
		c.must(err == nil && r.exit == want && slices.Contains(plpLines(log), "lanerun: exit "+want), "%s: exit %s, want %s there and in its launcher log (%v)", r.name, r.exit, want, err)
	})
	return c.err("the records of E")
}

func (s *clpState) allAside() error {
	return (&m5bvChk{bad: append(slices.Clone(s.asideBad["win"]), s.asideBad["wsl"]...)}).err("failures P-194 does not set aside")
}

// gatesPass checks that both records pass each gate, by P-194 (11) when it failed, and
// that the block quotes each result line as (11) asks.
func (s *clpState) gatesPass(list, block string) error {
	blk, err := s.pr.block(block)
	if err != nil {
		return err
	}
	c := &m5bvChk{bad: append(slices.Clone(s.asideBad["win"]), s.asideBad["wsl"]...)}
	for _, n := range strings.Split(list, ", ") {
		s.each(func(r *clpRec) {
			g := r.gates[n]
			if g == nil {
				c.failf("%s: gate %s has no result", r.name, n)
				return
			}
			q := r.quote(g.to)
			if !g.pass {
				q += clpAsideText
			}
			c.must(strings.Contains(blk, q), "the %s block lacks %q", block, q)
		})
	}
	return c.err("gates " + list)
}

func (s *clpState) noOwned(c *m5bvChk, files []string) {
	dirs := clpPkgDirs(files)
	c.must(len(files) > 0, "an empty diff proves nothing")
	s.each(func(r *clpRec) {
		for _, f := range s.fails[r.lane] {
			c.must(!dirs[f.dir()], "%s: %s failed in %s, a package of the diff", r.name, f.test, f.dir())
		}
	})
}

func (s *clpState) okLine(c *m5bvChk, pkg, blk string) {
	s.each(func(r *clpRec) {
		i, _ := r.line("test", `^ok  \t`+regexp.QuoteMeta(clpMod+"src/harness/"+pkg)+`\t[0-9.]+s$`)
		c.must(i >= 0, "%s: the test gate has no one ok line for %s", r.name, pkg)
		c.must(i < 0 || blk == "" || strings.Contains(blk, r.quote(i)), "%s: its ok line for %s is not quoted", r.name, pkg)
	})
}

func (s *clpState) catalogue(pkg string) error {
	files, err := s.g.lines("diff", "--name-only", s.s42+"~1", s.s42)
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	src, err := s.declares(clpFailure{test: "TestCatalogueGolden", pkg: clpMod + "src/harness/" + pkg})
	c.must(err == nil, "%s: %v", src, err)
	s.okLine(c, pkg, "")
	s.noOwned(c, files)
	return c.err("M5-TC-14")
}

// figure checks a package's coverage figure in each record, or that only P-194 (4) takes it.
func (s *clpState) figure(c *m5bvChk, pkg, blk string, floor float64) {
	s.each(func(r *clpRec) {
		i, l := r.line("coverage", `^coverage: `+regexp.QuoteMeta(clpMod+"src/harness/"+pkg)+` [0-9.]+%$`)
		if i < 0 {
			g := r.gates["coverage"]
			c.must(g != nil && !g.pass && len(s.asideBad[r.lane]) == 0, "%s: no one figure for %s", r.name, pkg)
			q := pkg + ": no figure in " + r.name + " (P-194 (4))"
			c.must(strings.Contains(blk, q), "the block lacks %q", q)
			return
		}
		var v float64
		fmt.Sscanf(l[strings.LastIndex(l, " ")+1:], "%f%%", &v)
		c.must(v >= floor, "%s: %s, want at least %g%%", r.name, l, floor)
		c.must(strings.Contains(blk, r.quote(i)), "the block lacks %q", r.quote(i))
	})
}

func (s *clpState) soffice(pkg string, floor int) error {
	blk, err := s.pr.block(clpBlock)
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	s.figure(c, pkg, blk, float64(floor))
	return c.err("coverage of " + pkg)
}

func (s *clpState) noDebt(a, b string) error {
	c := &m5bvChk{}
	for _, p := range []string{a, b} {
		p = strings.TrimPrefix(p, "internal/")
		o, code, err := s.g.run("grep", "-F", p, s.e, "--", clpCov)
		c.must(err == nil && code == 1 && o == "", "coverage.go at E names %s: %q (exit %d, %v)", p, o, code, err)
		s.each(func(r *clpRec) {
			for i, l := range r.lines {
				c.must(!strings.Contains(l, p) || !(strings.HasPrefix(l, "coverage: DEBT") || strings.HasSuffix(l, "remove its CoverageDebt entry")), "%s:%d: %q", r.name, i+1, l)
			}
		})
	}
	return c.err("coverage debt")
}

func (s *clpState) misStarted(title, list string) error {
	from, to, err := s.pr.md.block(clpAsides)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(s.pr.md.lines[from:to], func(l string) bool { return strings.HasPrefix(l, "**"+title+".**") })
	if at < 0 {
		return fmt.Errorf("the P-194 block has no paragraph %q", title)
	}
	fs := s.pr.md.fencesIn(from+at, to)
	if len(fs) == 0 {
		return fmt.Errorf("%s: nothing quoted", title)
	}
	secs := clpSections(fs[0].body)
	c := &m5bvChk{}
	var got []string
	for _, f := range s.fails["win"] {
		if f.gate != "coverage" {
			continue
		}
		got = append(got, f.test)
		sec := secs["coverage "+f.test]
		c.must(slices.Contains(sec, "with multiple packages, -o must refer to a directory or NUL") && slices.Contains(sec, "exit: 1"), "%s: its build is not quoted as failed", f.test)
		c.must(!strings.Contains(strings.Join(sec, "\n"), "=== RUN"), "%s: its mis-started build ran a test", f.test)
		if err := clpAlone(f, s.alone["win"]["coverage "+f.test], s.e); err != nil {
			c.failf("%v", err)
		}
	}
	want := strings.Split(list, ", ")
	slices.Sort(want)
	slices.Sort(got)
	c.must(slices.Equal(got, want) && len(secs) == len(want), "%d quoted sections for the coverage failures %v, want one for each of %v", len(secs), got, want)
	return c.err(title)
}

func (s *clpState) repin(label, hash string) error {
	blk, err := s.pr.block(clpBlock)
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	m := regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(label)+`: (\S+)$`).FindAllStringSubmatch(blk, -1)
	c.must(len(m) == 1 && m[0][1] == s.e, "re-pin lines %q, want one naming E %s", m, s.e)
	s.holds(c, s.e, hash)
	return c.err(label)
}

// Scenario 3.

func (s *clpState) transcripts() error {
	s.tagged = map[string][2]string{}
	ts, bad := clpTaggedSet(s.files, s.e[:7])
	for lane, t := range ts {
		s.tagged[lane] = [2]string{t}
	}
	return (&m5bvChk{bad: bad}).err("tagged-provider files")
}

// goList is the go list output the P-163 block quotes.
func (s *clpState) goList() ([]string, error) {
	from, to, err := s.pr.md.block(clpBlock)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(s.pr.md.lines[from:to], func(l string) bool {
		return strings.HasPrefix(l, "`GOWORK=off go -C src/harness list '-tags=dsh_bedrock,dsh_vertex,dsh_azure'")
	})
	if at < 0 {
		return nil, errors.New("the P-163 block quotes no go list command")
	}
	fs := s.pr.md.fencesIn(from+at, to)
	if len(fs) == 0 {
		return nil, errors.New("the P-163 block quotes no go list output")
	}
	for _, p := range clpTested {
		if !slices.Contains(fs[0].body, clpMod+"src/harness/"+p) {
			return nil, fmt.Errorf("the quoted go list output lacks %s", p)
		}
	}
	return fs[0].body, nil
}

// tagEach runs f on each transcript and its launcher log's text.
func (s *clpState) tagEach(what string, f func(c *m5bvChk, lane, name, text, log, logText string, bad []string)) error {
	pkgs, err := s.goList()
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	for lane, t := range s.tagged {
		text, err := s.show(t[0])
		if err != nil {
			return err
		}
		log, bad := clpTagged(lane, t[0], text, s.e, pkgs)
		c.must(log == "lanerun-"+t[0], "%s names the launcher log %q", t[0], log)
		lt, err := s.show("lanerun-" + t[0])
		if err != nil {
			return err
		}
		f(c, lane, t[0], text, log, lt, bad)
	}
	c.must(len(s.tagged) == 2, "%d transcripts", len(s.tagged))
	return c.err(what)
}

func (s *clpState) split() error {
	return s.tagEach("the transcripts", func(c *m5bvChk, _, name, text, _, _ string, _ []string) {
		c.must(strings.HasPrefix(text, "script: "), "%s does not begin with its script", name)
	})
}

// tagResult is every clause of clpTagged, result conditions and passing package lines alike.
func (s *clpState) tagResult() error {
	return s.tagEach("tagged-provider results", func(c *m5bvChk, _, name, _, _, lt string, bad []string) {
		c.bad = append(c.bad, bad...)
		c.must(slices.Contains(plpLines(lt), "lanerun: exit 0"), "lanerun-%s has no exit 0", name)
	})
}

func (s *clpState) supervisor() error {
	return s.tagEach("the WSL supervisor", func(c *m5bvChk, lane, name, text, _, _ string, _ []string) {
		if lane == "wsl" {
			c.bad = append(c.bad, clpSupervisor(name, text)...)
		}
	})
}

func (s *clpState) tagInvocation(ticket, wait, hold string) error {
	return s.tagEach("invocations", func(c *m5bvChk, lane, name, text, _, _ string, bad []string) {
		c.bad = append(c.bad, bad...)
		inv := regexp.MustCompile(`(?m)^invocation: .*$`).FindString(text)
		t := strings.NewReplacer("<sha7>", s.e[:7], "<lane>", lane).Replace(ticket)
		for _, w := range []string{" --ticket " + t + " ", " " + wait + " ", " " + hold + " "} {
			c.must(strings.Contains(inv, w), "%s: the invocation line lacks %q", name, w)
		}
	})
}

func (s *clpState) tagLogs() error {
	return s.tagEach("launcher logs", func(c *m5bvChk, _, _, _, log, lt string, _ []string) {
		c.bad = append(c.bad, clpLaunch(log, lt, "30m0s", "0")...)
	})
}

func (s *clpState) launchNumbers() error {
	c := &m5bvChk{}
	for lane, t := range s.tagged {
		names, bad := clpNumbers(lane, s.e[:7], s.pr.body)
		c.bad = append(c.bad, bad...)
		c.must(slices.Equal(names, []string{t[0]}), "%s: the PR quotes launches %v, want only the committed %s", lane, names, t[0])
	}
	for _, f := range s.files {
		c.must(!strings.HasPrefix(path.Base(f), "pre-tagged-"), "%s is committed", f)
	}
	return c.err("tagged-provider launches")
}

func (s *clpState) captures() error {
	c := &m5bvChk{}
	for lane := range s.tagged {
		c.bad = append(c.bad, clpCaptures(lane, s.e[:7], s.pr.body)...)
	}
	return c.err("pre-launch captures")
}

func (s *clpState) p204(commit string, others int) error {
	c := &m5bvChk{}
	c.must(s.tagged["win"][0] == "tagged-win-71a7523-20261223T1409Z-l1.txt", "win transcript %s", s.tagged["win"][0])
	c.must(s.tagged["wsl"][0] == "tagged-wsl-71a7523-20261223T1416Z-l1.txt", "wsl transcript %s", s.tagged["wsl"][0])
	ls, err := s.g.lines("show", "--name-status", "--format=", commit)
	if err != nil {
		return err
	}
	c.must(len(ls) == others+2, "%s lists %d files, want %d", commit, len(ls), others+2)
	args := []string{"diff", "--quiet", commit, s.h, "--"}
	for _, l := range ls {
		f, ok := strings.CutPrefix(l, "A\t"+m5bvRuns)
		c.must(ok, "%s lists %q", commit, l)
		args = append(args, m5bvRuns+f)
	}
	for _, t := range s.tagged {
		for _, f := range []string{t[0], "lanerun-" + t[0]} {
			c.must(slices.Contains(ls, "A\t"+m5bvRuns+f), "%s does not add %s", commit, f)
		}
	}
	s.holds(c, s.h, commit)
	_, code, err := s.g.run(args...)
	c.must(err == nil && code == 0, "a file of %s is changed at h (exit %d, %v)", commit, code, err)
	blk, err := s.pr.block(clpBlock)
	c.must(err == nil && regexp.MustCompile(`(?m)^\*\*Launches per iteration \(a departure from the plan\), settled by P-204 \(#\d+\)\.\*\*`).MatchString(blk), "the P-163 block has no P-204 paragraph (%v)", err)
	return c.err("P-204")
}

// Scenario 4.

func (s *clpState) lockEvidence() error {
	c := &m5bvChk{}
	for _, b := range []string{"Lock refusals (P-64)", "Earlier records (P-163)"} {
		_, err := s.pr.block(b)
		c.must(err == nil, "%v", err)
	}
	c.must(len(s.files) > 0, "no file of E")
	return c.err("the evidence of E's launches")
}

func (s *clpState) outerLogs() error {
	for _, f := range s.files {
		if regexp.MustCompile(`^lanerun-(win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z\.txt$`).MatchString(path.Base(f)) {
			s.outer = append(s.outer, f)
		}
	}
	if len(s.outer) == 0 {
		return errors.New("no outer launcher log of E")
	}
	return s.records()
}

func (s *clpState) attempts() error {
	c := &m5bvChk{}
	for _, f := range s.files {
		c.must(regexp.MustCompile(`(^|-)(win|wsl)-`+s.e[:7]+`-`).MatchString(path.Base(f)), "%s names no lane", f)
	}
	for _, lane := range []string{"win", "wsl"} {
		_, bad := clpInventory(lane, s.e[:7], s.files, s.show)
		c.bad = append(c.bad, bad...)
	}
	return c.err("attempts")
}

func (s *clpState) outerEach(what string, lane func(string) bool) error {
	c := &m5bvChk{}
	n := 0
	for _, f := range s.outer {
		l := strings.Split(f, "-")[1]
		if !lane(l) {
			continue
		}
		n++
		text, err := s.show(f)
		if err != nil {
			return err
		}
		c.bad = append(c.bad, clpLaunch(f, text, map[string]string{"win": "6h40m0s", "wsl": "4h0m0s"}[l], s.recs[l].exit)...)
	}
	c.must(n > 0, "no such log")
	return c.err(what)
}

func (s *clpState) outerLock() error {
	return s.outerEach("the outer logs", func(string) bool { return true })
}

func (s *clpState) winHold(line string) error {
	if line != "lanerun: hold 6h40m0s" {
		return fmt.Errorf("the feature asks for %q", line)
	}
	return s.outerEach("the Windows hold", func(l string) bool { return l == "win" })
}

func (s *clpState) refusals() error {
	c := &m5bvChk{}
	for _, f := range s.files {
		c.must(!strings.HasPrefix(path.Base(f), "lockbusy-") && !strings.HasPrefix(path.Base(f), "lockturn-"), "%s", f)
	}
	logs := regexp.MustCompile(`--ticket `+s.e[:7]+`-(?:win|wsl) .*? --log \S*\\([^\\ ]+\.txt)`).FindAllStringSubmatch(s.pr.body, -1)
	c.must(len(logs) >= 4, "the PR quotes %d launches of E, want both lanes and both sessions", len(logs))
	for _, m := range logs {
		c.must(slices.Contains(s.files, m[1]), "the PR quotes a launch of E whose log %s is not committed", m[1])
	}
	blk, err := s.pr.block("Lock refusals (P-64)")
	if err != nil {
		return err
	}
	_, part, ok := strings.Cut(blk, "\n**E 3 (`"+s.e+"`")
	part, _, _ = strings.Cut(part, "\n**E 2 (")
	c.must(ok && strings.Contains(part, "count of held refusals is 0."), "the Lock refusals block does not count 0 for E")
	c.must(!regexp.MustCompile(`exit 12[145]|bound reached`).MatchString(part), "the Lock refusals block shows a refusal of E")
	return c.err("refusals of E")
}

func (s *clpState) wslLater() error {
	a, b := s.recs["win"].name[12:], s.recs["wsl"].name[12:]
	if len(s.asideBad["win"]) > 0 || b <= a {
		return fmt.Errorf("the WSL record is stamped %s, the Windows record %s (not set aside: %v)", b, a, s.asideBad["win"])
	}
	return nil
}

func (s *clpState) noneEarlier() error {
	c := &m5bvChk{}
	s.each(func(r *clpRec) {
		c.must(len(r.whole(s.e)) == 0 && len(s.asideBad[r.lane]) == 0, "%s does not qualify", r.name)
	})
	for _, f := range s.files {
		if regexp.MustCompile(`^interrupted/|^(win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z-(?:[^r]|r[^e])`).MatchString(f) {
			c.failf("%s is a further record of E", f)
		}
	}
	return c.err("records of E that do not qualify")
}

// Scenarios 5 to 7.

func (s *clpState) stages52(s2 string) (err error) {
	if s.s2, err = s.merged("759"); err != nil {
		return err
	}
	x, err := s.merged("778")
	if err != nil || s.s2 != s2 || x != clpS316 {
		return fmt.Errorf("GitHub gives S2 %s and S316 %s, want %s and %s (%v)", s.s2, x, s2, clpS316, err)
	}
	return nil
}

func (s *clpState) readDiffs(hashes ...string) error {
	if err := s.records(); err != nil {
		return err
	}
	for _, x := range hashes {
		d, err := s.g.lines("diff", "--name-only", x+"~1", x)
		if err != nil || len(d) == 0 {
			return fmt.Errorf("the diff of %s: %d files (%v)", x, len(d), err)
		}
		s.diffs = append(s.diffs, d)
	}
	return nil
}

func (s *clpState) mainAndE() error {
	c := &m5bvChk{}
	s.holds(c, "origin/main", s.s2, clpS316)
	s.holds(c, s.e, s.s2, clpS316)
	return c.err("S2 and S316")
}

func (s *clpState) s316Only(file string) error {
	c := &m5bvChk{}
	for _, f := range s.diffs[1] {
		c.must(f == file || !strings.HasPrefix(f, "src/") && !strings.HasPrefix(f, "tools/"), "S316 changes %s", f)
	}
	return c.err("S316")
}

func (s *clpState) absent(line string) error {
	o, code, err := s.g.run("grep", "-c", "-F", "-e", line, s.h, "--", m5bvRuns+"*"+s.e[:7]+"*", m5bvRuns+"interrupted/*"+s.e[:7]+"*")
	if err != nil || code != 1 || o != "" {
		return fmt.Errorf("git grep %q over E's files: exit %d, %q (%v)", line, code, o, err)
	}
	return nil
}

func (s *clpState) okQuoted(list string, blockName string) error {
	blk, err := s.pr.block(blockName)
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	for _, p := range strings.Split(list, ", ") {
		s.okLine(c, p, blk)
	}
	return c.err("ok lines")
}

func (s *clpState) fleetFigure(pkg string) error {
	blk, err := s.pr.block("Integrated proof of Stages 5.2 and 3.16 (P-180)")
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	s.figure(c, pkg, blk, 0)
	return c.err("the figure of " + pkg)
}

func (s *clpState) noneInDiffs() error {
	c := &m5bvChk{}
	for _, d := range s.diffs {
		s.noOwned(c, d)
	}
	return c.err("failures in the stage's packages")
}

// quoted checks that a block holds each text, and that closing is one of its own lines.
func (s *clpState) quoted(blockName, closing string, texts ...string) error {
	blk, err := s.pr.block(blockName)
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	for _, t := range texts {
		c.must(strings.Contains(blk, "\n"+clpFlat(t)), "it lacks the line %q", t)
	}
	c.must(closing == "" || strings.Contains(blk, "\n"+closing+"\n"), "it does not close with %q", closing)
	return c.err("the " + blockName + " block")
}

func clpAnc(a, b string) string {
	return "- `git merge-base --is-ancestor " + a + " " + b + "` -> exit 0"
}

func (s *clpState) close52(closing string) error {
	view := func(n, x string) string {
		return "- `gh pr view " + n + " --repo smartpcr/agent-plugin --json mergeCommit --jq .mergeCommit.oid` -> `" + x + "`"
	}
	only, err := s.g.out("diff", "--name-only", clpS316+"~1", clpS316, "--", "src", "tools")
	if err != nil {
		return err
	}
	if only == "" {
		only = "(empty)"
	}
	return s.quoted("Integrated proof of Stages 5.2 and 3.16 (P-180)", closing,
		view("759", s.s2), view("778", clpS316),
		clpAnc(s.s2, "origin/main"), clpAnc(clpS316, "origin/main"), clpAnc(s.s2, s.e), clpAnc(clpS316, s.e),
		"- `git diff --name-only "+clpS316+"~1 "+clpS316+" -- src tools` -> "+only,
		"$ git grep -c -F -e '--- FAIL: TestRemoteWatchPollResyncsAfterADropBetweenPolls' "+s.h+` -- "`+m5bvRuns+"*"+s.e[:7]+`*" "`+m5bvRuns+"interrupted/*"+s.e[:7]+"*\"\nexit 1 (no output)")
}

func (s *clpState) stage58(a, b string) error {
	s.s2, s.second = a, b
	_, e1 := s.g.out("rev-parse", "--verify", a+"^{commit}")
	_, e2 := s.g.out("rev-parse", "--verify", b+"^{commit}")
	return errors.Join(e1, e2)
}

func (s *clpState) holds58() error {
	c := &m5bvChk{}
	s.holds(c, s.e, s.s2, s.second)
	return c.err("Stage 5.8's commits")
}

// readNotes are the persisted.notes lines at E and at Stage 5.8's second commit.
func (s *clpState) readNotes() (at, then []string, err error) {
	const f = "src/harness/internal/session/store/allevents/testdata/persisted.notes"
	if at, err = s.g.lines("show", s.e+":"+f); err != nil {
		return nil, nil, err
	}
	then, err = s.g.lines("show", s.second+":"+f)
	return at, then, err
}

func (s *clpState) notesHold(first, middle, last string) error {
	at, then, err := s.readNotes()
	if err != nil {
		return err
	}
	ls, bad := clpNotes(at, then, first, strings.Split(middle, ", "), last)
	s.notes = ls
	return (&m5bvChk{bad: bad}).err("persisted.notes")
}
func (s *clpState) noInventory(line string) error {
	return errors.Join(s.absent(line), s.noneInDiffs())
}

func (s *clpState) close58(closing string) error {
	return s.quoted("Integrated proof of Stage 5.8 (P-185)", closing,
		clpAnc(s.s2, s.e), clpAnc(s.second, s.e), "```\n"+strings.Join(s.notes, "\n")+"\n```\n")
}

func (s *clpState) crewHashes(s42, head string) (err error) {
	if s.s42, err = s.merged(m5bvPR); err != nil || s.s42 != s42 || s.p766.head != head {
		return fmt.Errorf("GitHub gives S42 %s and head %s, want %s and %s (%v)", s.s42, s.p766.head, s42, head, err)
	}
	return nil
}

func (s *clpState) readSeven() error {
	c := &m5bvChk{}
	s.holds(c, s.p766.head, m5bvSeven...)
	return errors.Join(c.err("the seven review-crew commits"), s.records())
}

func (s *clpState) sameTree() error {
	c := &m5bvChk{}
	_, code, err := s.g.run("diff", "--quiet", s.p766.head, s.s42)
	c.must(err == nil && code == 0, "S42's tree differs from the head's (exit %d, %v)", code, err)
	s.holds(c, s.e, s.s42)
	return c.err("S42")
}

func (s *clpState) crewCommits(author string) error {
	c := &m5bvChk{}
	for _, x := range m5bvSeven {
		o, err := s.g.out("log", "-1", "--format=%P%n%ae%n%s", x)
		f := strings.Split(o, "\n")
		c.must(err == nil && len(f) == 3 && len(strings.Fields(f[0])) == 1 && f[1] == author && f[2] == m5bvReview, "%s: %q (%v)", x, o, err)
	}
	return c.err("the seven review-crew commits")
}

func (s *clpState) crewGo(a, b string) error {
	var got []string
	for _, x := range m5bvSeven {
		fs, err := s.g.lines("diff", "--name-only", x+"~1", x)
		if err != nil {
			return err
		}
		for _, f := range fs {
			if strings.HasSuffix(f, ".go") && !strings.HasSuffix(f, "_test.go") {
				got = append(got, f)
			}
		}
	}
	want := []string{a, b}
	slices.Sort(got)
	slices.Sort(want)
	if got = slices.Compact(got); !slices.Equal(got, want) {
		return fmt.Errorf("their .go files that are not tests are %q, want %q", got, want)
	}
	return nil
}

const clpCrewRE = `(--- FAIL:|FAIL\t).*internal/(testkit/vendorlog|testkit/fakessh/cmd/ssh|wire/plugin/host|boot/builtin)`

func (s *clpState) crewGrep() error {
	c := &m5bvChk{}
	s.each(func(r *clpRec) {
		for i, l := range r.lines {
			c.must(!regexp.MustCompile(clpCrewRE).MatchString(l), "%s:%d: %q", r.name, i+1, l)
		}
	})
	return c.err("failures of the seven's packages")
}

func (s *clpState) crewQuoted() error {
	var e5 []string
	for _, x := range m5bvSeven {
		for _, a := range [][]string{{"rev-list", "--parents", "-n", "1", x}, {"log", "-1", "--format=%ae%n%s", x}, {"diff", "--name-only", x + "~1", x}} {
			o, err := s.g.out(a...)
			if err != nil {
				return err
			}
			e5 = append(e5, "$ git "+strings.Replace(strings.Join(a, " "), "--format=%ae%n%s", "--format='%ae%n%s'", 1), o, "exit 0")
		}
	}
	e6 := func(l string) string {
		return "$ git show " + s.h + ":" + m5bvRuns + s.recs[l].name + " | grep -nP '" + clpCrewRE + "'\nexit 1 (no output)"
	}
	return s.quoted("Review-crew commits of PR #766 (P-182)", "",
		"- (e1) `gh pr view 766 --repo smartpcr/agent-plugin --json mergeCommit --jq .mergeCommit.oid` -> `"+s.s42+"`, exit 0",
		"- (e2) `git fetch origin refs/pull/766/head` -> `* branch refs/pull/766/head -> FETCH_HEAD`, exit 0; `git rev-parse FETCH_HEAD` -> `"+s.p766.head+"`",
		"- (e3) `git diff --quiet "+s.p766.head+" "+s.s42+"` -> no output, exit 0",
		"- (e4) "+clpAnc(s.s42, s.e)[2:],
		"```\n"+strings.Join(e5, "\n")+"\n```\n",
		e6("win"), e6("wsl"))
}

// Wiring.

func InitializeScenario_cloud_provider_lane_proof_recovery_cloud_provider_lane_proof_on_main(ctx *godog.ScenarioContext) {
	s := &clpState{}
	(&plpTrace{}).register(ctx)
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = clpState{clpWorld: clpW}
		return c, nil
	})
	const p180, p185 = "Integrated proof of Stages 5.2 and 3.16 (P-180)", "Integrated proof of Stage 5.8 (P-185)"

	ctx.Step(`^the GitHub preflight passes for PR #766 and for n, the one PR of branch "([^"]+)"$`, s.preflight)
	ctx.Step(`^both PR descriptions are read live, each "Evidence comment <id>:" line checked by P-87 \(3\) \(b\) and replaced by that comment$`, s.describe)
	ctx.Step(`^this clone has full history, and origin/main and both PR heads are fetched at their live hashes$`, s.fetch)
	ctx.Step(`^the "Cloud provider lane proof \(P-163\)" block records mode (\w), and E is the one commit that "([^"]+)" picks$`, s.modeE)

	ctx.Step(`^b is "git merge-base h origin/main" and S42 and S21 are the merge commits GitHub gives$`, s.stageMerges)
	ctx.Step(`^"git diff --name-status b h" and each first-parent commit of b\.\.h are read$`, s.readDiff)
	ctx.Step(`^every merge among those commits is a clean Forge merge of origin/main \(P-57\)$`, s.cleanMerges)
	ctx.Step(`^the PR changes only "([^"]+)" and adds files under "([^"]+)"$`, s.diffFiles)
	ctx.Step(`^"(tools/harness-gate/coverage\.go)" loses only the fsprovider entry, or nothing because main removed that entry too \(P-184 \(2\)\)$`, s.coverageGo)
	ctx.Step(`^"(DH-S-51\.md)" gains exactly the E 1, E 2 and E 3 lines, directly below each other, naming S42 and S21$`, s.evidenceLines)
	ctx.Step(`^each other commit has one parent and lists only what its kind may list$`, s.commitKinds)
	ctx.Step(`^the commits that change only "DH-S-51\.md" are E, E 2 "([0-9a-f]{40})" and E 1 "([0-9a-f]{40})", newest first, and each is the one commit that adds its own line$`, s.evidenceCommits)
	ctx.Step(`^the last of them is the Records commit, with at most ten lane files and one "alone-" file for each qualifying record$`, s.recordsCommit)
	ctx.Step(`^every added file carries E's sha7, except the two superseded E 1 files and the two ended E 2 files, and the only tagged-provider files are each host's one transcript and its launcher log$`, s.addedNames)
	ctx.Step(`^P-200 \(3\) \(b\)'s scan prints "count 0" for the PR's added lines, each commit's added lines and the PR description$`, s.scans)

	ctx.Step(`^the one complete gate record of E of each lane, committed at h$`, s.records)
	ctx.Step(`^each record is read gate by gate against the "Other failures seen \(P-194\)" block and its "alone-" file$`, s.readEachRecord)
	ctx.Step(`^PR #766's description says its own lane tries ended and its soffice figure moved to Stage 17\.1$`, s.pr766Ended)
	ctx.Step(`^E holds S42, S16 "([0-9a-f]+)", S18 and S21, with S18 and S21 the merges GitHub lists for their stages$`, s.ancestry)
	ctx.Step(`^each record shows E's full hash, a clean tree, 14 of 14 gates run, a valid seal and the exit its launcher log shows$`, s.wholeRecords)
	ctx.Step(`^every failure in a record is set aside by P-194, quoted with its line number in the P-194 block$`, s.allAside)
	ctx.Step(`^each record passes the gates "([^"]+)", quoted in the "([^"]+)" block$`, s.gatesPass)
	ctx.Step(`^each test gate has an ok line for "([^"]+)", home of TestCatalogueGolden, and no failure in either record is in a package of S42's diff$`, s.catalogue)
	ctx.Step(`^each record's coverage of "([^"]+)" is at least (\d+)%, or its figure is missing only by P-194 \(4\)$`, s.soffice)
	ctx.Step(`^CoverageDebt at E and the debt lines of both records name neither "([^"]+)" nor "([^"]+)"$`, s.noDebt)
	ctx.Step(`^the block "([^"]+)" shows one build that ran no test for each of "([^"]+)", and each then passed alone$`, s.misStarted)
	ctx.Step(`^the one "([^"]+)" line names E, and E holds the re-pin "([0-9a-f]{40})"$`, s.repin)

	ctx.Step(`^the tagged-provider transcripts of E and the launcher logs their invocation lines name$`, s.transcripts)
	ctx.Step(`^each transcript is split into its script, its run and its launcher lines$`, s.split)
	ctx.Step(`^each host has exactly one committed transcript, and it is a result by P-121 \(2\): exit 0 in both files and a step 5 line$`, s.tagResult)
	ctx.Step(`^the WSL transcript holds a sealed supervisor log that exited 0 with nothing left over, and its tree-state check prints 0$`, s.supervisor)
	ctx.Step(`^each ran on E with a clean tree through the lane lock, with ticket "([^"]+)", "([^"]+)" and "([^"]+)"$`, s.tagInvocation)
	ctx.Step(`^each prints an ok line with tests run for every package of the go list output the PR quotes, and no failure line$`, s.tagResult)
	ctx.Step(`^each launcher log took the lock exactly once$`, s.tagLogs)
	ctx.Step(`^the PR quotes no other tagged-provider launch of E, and no two launches or pre-launch captures of a host share a number$`, s.launchNumbers)
	ctx.Step(`^each WSL launch is quoted below its one pre-launch capture, which names that launch's number and has its stamp$`, s.captures)
	ctx.Step(`^the two transcripts are the ones P-204 names, in commit "([0-9a-f]{40})" with nine other files, all unchanged at h$`, func(x string) error { return s.p204(x, 9) })

	ctx.Step(`^every file at h whose name carries E's sha7, and the "Lock refusals \(P-64\)" and "Earlier records \(P-163\)" blocks$`, s.lockEvidence)
	ctx.Step(`^the outer launcher log of each lane run of E is read$`, s.outerLogs)
	ctx.Step(`^each lane has at most three attempts on E, counted from every file of E as P-88 \(3\) counts them, and each run is complete: launcher log and gate record, and on WSL the inner log and a rehearsal record with exit 0$`, s.attempts)
	ctx.Step(`^each outer log is sealed, names the lane lock and took it exactly once$`, s.outerLock)
	ctx.Step(`^each Windows outer log holds one hold line, exactly "([^"]+)"$`, s.winHold)
	ctx.Step(`^E has no refusal: no "lockbusy-" or "lockturn-" file, every launch the PR quotes for E has its committed log, and the block counts 0$`, s.refusals)
	ctx.Step(`^the WSL record of E is stamped later than the qualifying Windows record$`, s.wslLater)
	ctx.Step(`^no record of E is left to list in "Earlier records \(P-163\)"$`, s.noneEarlier)

	ctx.Step(`^S2 is the merge commit of PR #759, "([0-9a-f]{40})", and S316 is that of PR #778$`, s.stages52)
	ctx.Step(`^each lane's one qualifying record of E is read against the diffs of S2 and S316$`, func() error { return s.readDiffs(s.s2, clpS316) })
	ctx.Step(`^origin/main and E both hold S2 and S316$`, s.mainAndE)
	ctx.Step(`^S316 changes nothing under src and tools but "([^"]+)", if that$`, s.s316Only)
	ctx.Step(`^no lane file of E holds "([^"]+)"$`, s.absent)
	ctx.Step(`^each test gate has a quoted ok line for "(internal/world[^"]+)"$`, func(l string) error { return s.okQuoted(l, p180) })
	ctx.Step(`^each record has a quoted coverage figure for "([^"]+)", or its figure is missing only by P-194 \(4\)$`, s.fleetFigure)
	ctx.Step(`^no failure in either record is in a package of either diff$`, s.noneInDiffs)
	ctx.Step(`^the block quotes each of these commands with its result, and closes with "([^"]+)"$`, s.close52)

	ctx.Step(`^Stage 5\.8's commits "([0-9a-f]{40})" and "([0-9a-f]{40})"$`, s.stage58)
	ctx.Step(`^each lane's one qualifying record of E is read against the diff of the first$`, func() error { return s.readDiffs(s.s2) })
	ctx.Step(`^E holds both commits$`, s.holds58)
	ctx.Step(`^at E persisted\.notes holds, directly after "([^"]+)", the lines "([^"]+)" in that order, each as it was at the second commit, and then "([^"]+)"$`, s.notesHold)
	ctx.Step(`^each test gate has a quoted ok line for "(internal/session[^"]+)"$`, func(l string) error { return s.okQuoted(l, p185) })
	ctx.Step(`^no record holds "([^"]+)", and no failure in either record is in a package of that diff$`, s.noInventory)
	ctx.Step(`^the block quotes both ancestry checks and the seven notes lines, and closes with "([^"]+)"$`, s.close58)

	ctx.Step(`^S42 is "([0-9a-f]{40})" and PR #766's head is "([0-9a-f]{40})"$`, s.crewHashes)
	ctx.Step(`^the seven review-crew commits of P-182 are read with git$`, s.readSeven)
	ctx.Step(`^S42 has the tree of that head, and E holds S42$`, s.sameTree)
	ctx.Step(`^each of the seven has one parent, the author "([^"]+)" and the review-comment subject$`, s.crewCommits)
	ctx.Step(`^their only \.go files that are not tests are "([^"]+)" and "([^"]+)"$`, s.crewGo)
	ctx.Step(`^P-182 \(4\) \(c\)'s grep finds no failure of their packages in either record$`, s.crewGrep)
	ctx.Step(`^the block's items \(e1\) to \(e6\) hold each command with the output and exit code found here$`, s.crewQuoted)
}

func TestE2E_cloud_provider_lane_proof_recovery_cloud_provider_lane_proof_on_main(t *testing.T) {
	var err error
	if plpKW, err = plpKeywordsOf(clpFeature); err != nil {
		t.Fatal(err)
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_cloud_provider_lane_proof_recovery_cloud_provider_lane_proof_on_main,
		Options:             &godog.Options{Format: "pretty", Paths: []string{clpFeature}, TestingT: t, Strict: true, Output: io.Discard},
	}
	if suite.Run() != 0 {
		t.Fatal("a scenario failed")
	}
}
