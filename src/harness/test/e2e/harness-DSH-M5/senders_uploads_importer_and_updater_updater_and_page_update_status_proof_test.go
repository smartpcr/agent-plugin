//go:build e2e

package e2e

// The judges of #906's history, hosted runs, records and proof blocks. Each judge takes
// text, so that the TestUps* tests can hand it a wrong one; the upsState methods read it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	upsBranch   = "ws/harness-DSH-M5/phase-senders-uploads-importer-and-updater-stage-updater-and-page-update-status"
	upsBase     = "b3c9da69235b4aa0d7fa931fab53177f5d9e7082" // main's commit before upsSquash
	upsStart    = "a06ae2bc"
	upsM        = "c0125144be8fd684d2fcd1604182b028de755a08" // P-201's merge
	upsE        = "b9096dc62ac4a3762ef7657818b630567e41b952" // the commit of the Windows and hosted records
	upsJ3       = "effb26b5b34fd99e813b455f6d03d516468a3968" // the commit of the last two 50.7 rows
	upsJ3Run    = 51934227237
	upsMain     = "refs/remotes/origin/main"
	upsWorkflow = ".github/workflows/harness-testsign.yml"
	upsRows     = "docs/stories/harness-DSH-M5/evidence/DH-S-50.md"
	upsRunsM1   = "docs/stories/harness-DSH-M1/evidence/runs/"
	upsRunsM5   = "docs/stories/harness-DSH-M5/evidence/runs/"
	upsBuiltin  = "src/harness/internal/boot/builtin/builtin.go"
	upsGolden   = "src/harness/internal/x/sessionshare/testdata/viewer_access.golden"
	upsModule   = "github.com/smartpcr/agent-plugin/src/harness/internal/"
	upsCheckout = "Run actions/checkout@v4"
	upsSwap     = "Signed swap (win.ps1 -TestSign)"
	upsSigned   = "TestWindowsSignedSwapKeepsTheHostImage"
	upsWSLProof = "## WSL proof without a lane (P-249)"
)

// upsQualify are the two runs that #906 counts, with the commit D of each.
var upsQualify = map[int64]string{upsJ3Run: upsJ3, 51943110649: upsE}

var upsHash = regexp.MustCompile(`\b[0-9a-f]{40}\b`)

func upsLines(text string) []string {
	return strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
}

func upsCells(row string) []string {
	c := strings.Split(strings.Trim(strings.TrimSpace(row), "|"), "|")
	for i := range c {
		c[i] = strings.TrimSpace(c[i])
	}
	return c
}

// upsBlock is the text from a heading to the next one of its level or above.
func upsBlock(text, heading string) (string, error) {
	level := func(l string) int {
		n := len(l) - len(strings.TrimLeft(l, "#"))
		if n > 0 && strings.HasPrefix(l[n:], " ") {
			return n
		}
		return 99
	}
	var out []string
	for _, l := range upsLines(text) {
		if len(out) > 0 && level(l) <= level(heading) {
			break
		}
		if len(out) > 0 || strings.HasPrefix(l, heading) {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return "", fmt.Errorf("no block %q", heading)
	}
	return strings.Join(out, "\n") + "\n", nil
}

// ---- the testsign runs (P-201 (6) to (8)) ----

type upsDispatch struct {
	ID             int64
	Head           string `json:"head_sha"`
	Status, Event  string
	Attempt        int `json:"run_attempt"`
	checkout, swap string
}

// upsHistory reads the pages of `gh api --paginate`, one JSON object after another.
func upsHistory(out string) ([]upsDispatch, error) {
	var all []upsDispatch
	total, dec := -1, json.NewDecoder(strings.NewReader(out))
	for {
		var page struct {
			Total int           `json:"total_count"`
			Runs  []upsDispatch `json:"workflow_runs"`
		}
		if err := dec.Decode(&page); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if total >= 0 && page.Total != total {
			return nil, fmt.Errorf("the pages give total_count %d and %d", total, page.Total)
		}
		total, all = page.Total, append(all, page.Runs...)
	}
	seen := map[int64]bool{}
	for _, r := range all {
		if seen[r.ID] || r.Attempt != 1 || r.Status != "completed" || r.Event != "workflow_dispatch" {
			return nil, fmt.Errorf("run %+v is listed twice, or is not one completed attempt of a dispatch", r)
		}
		seen[r.ID] = true
	}
	if len(all) == 0 || len(all) != total {
		return nil, fmt.Errorf("%d runs were read, and total_count is %d", len(all), total)
	}
	return all, nil
}

// steps takes the two conclusions from `gh run view --json headSha,jobs`.
func (r *upsDispatch) steps(out string) error {
	var v struct {
		HeadSha string
		Jobs    []struct {
			Name  string
			Steps []struct{ Name, Conclusion string }
		}
	}
	if err := wctJSON(out, &v); err != nil {
		return err
	}
	got := map[string][]string{}
	for _, j := range v.Jobs {
		if j.Name != "signed swap (windows-latest)" {
			continue
		}
		for _, st := range j.Steps {
			got[st.Name] = append(got[st.Name], st.Conclusion)
		}
	}
	if v.HeadSha != r.Head || len(got[upsCheckout]) != 1 || len(got[upsSwap]) != 1 {
		return fmt.Errorf("run %d is on %s, and has the conclusions %q and %q", r.ID, v.HeadSha, got[upsCheckout], got[upsSwap])
	}
	r.checkout, r.swap = got[upsCheckout][0], got[upsSwap][0]
	return nil
}

// upsAttempts: the PR's block lists every run of the history, each with its own head and
// conclusions: the qualifying ones as passed, the others as table rows, a failure under
// "Failed attempts" only.
func upsAttempts(block string, runs []upsDispatch, qualify map[int64]string) error {
	passed, failed, ok := strings.Cut(block, "\n#### Failed attempts\n")
	if !ok {
		return errors.New(`no "Failed attempts"`)
	}
	rows := map[int64][]string{}
	for where, text := range map[string]string{"passed": passed, "failed": failed} {
		for _, l := range upsLines(text) {
			c := upsCells(l)
			id, err := strconv.ParseInt(c[0], 10, 64)
			if err != nil || len(c) < 4 {
				continue
			}
			if rows[id] != nil {
				return fmt.Errorf("run %d has two rows", id)
			}
			rows[id] = []string{upsHash.FindString(c[1]), strings.Trim(c[2], "`"), strings.Trim(c[3], "`"), where}
		}
	}
	found := 0
	for _, r := range runs {
		if d := qualify[r.ID]; d != "" {
			found++
			line := slices.IndexFunc(upsLines(passed), func(l string) bool {
				return strings.Contains(l, fmt.Sprintf("run %d, attempt 1, passed", r.ID)) && strings.Contains(l, d) &&
					strings.Contains(l, "`"+upsCheckout+"`: `success`") && strings.Contains(l, "`"+upsSwap+"`: `success`")
			})
			if r.Head != d || r.checkout != "success" || r.swap != "success" || line < 0 {
				return fmt.Errorf("the qualifying run %+v did not pass on %s, or is not quoted so", r, d)
			}
			continue
		}
		where := "passed"
		if r.checkout != "success" || r.swap != "success" {
			where = "failed"
		}
		if want := []string{r.Head, r.checkout, r.swap, where}; !slices.Equal(rows[r.ID], want) {
			return fmt.Errorf("run %d is listed as %q, and GitHub gives %q", r.ID, rows[r.ID], want)
		}
		delete(rows, r.ID)
	}
	if found != len(qualify) || len(rows) != 0 {
		return fmt.Errorf("%d qualifying runs, and rows of runs that the history has not: %v", found, rows)
	}
	return nil
}

// upsNotCited: no row and no record cites a run that is not a qualifying one, or its commit.
func upsNotCited(texts []string, runs []upsDispatch, qualify map[int64]string) error {
	for _, r := range runs {
		for _, t := range texts {
			if qualify[r.ID] == "" && (strings.Contains(t, strconv.FormatInt(r.ID, 10)) || strings.Contains(t, r.Head[:8])) {
				return fmt.Errorf("run %d on %s is cited: %.200s", r.ID, r.Head, t)
			}
		}
	}
	return nil
}

// upsAtDispatch is W and the workflow's blob, from the run's "Workflow file at dispatch" line.
func upsAtDispatch(text string, id int64, d string) (w, blob string, err error) {
	re := regexp.MustCompile(fmt.Sprintf(`(?m)^(?:- )?Workflow file at dispatch \(P-201 \(7\)\): run %d, head %s, main ([0-9a-f]{40}), blob ([0-9a-f]{40})\r?$`, id, d))
	m := re.FindAllStringSubmatch(text, -1)
	if len(m) != 1 {
		return "", "", fmt.Errorf(`%d "Workflow file at dispatch" lines of run %d on %s, want 1`, len(m), id, d)
	}
	return m[0][1], m[0][2], nil
}

// upsRecord: a testsign record of a clean tree at sha, where the signed swap passed.
func upsRecord(rec, sha string) error {
	n := map[string]int{}
	for _, l := range upsLines(rec) {
		k, v, _ := strings.Cut(l, ": ")
		switch {
		case (k == "commit" && v == sha) || l == "tree: clean" || l == "exit: 0":
			n[k]++
		case k == "commit" || k == "tree" || k == "exit" || strings.HasPrefix(strings.TrimSpace(l), "--- FAIL") || strings.HasPrefix(strings.TrimSpace(l), "--- SKIP"):
			return fmt.Errorf("the record of %s has %q", sha, l)
		}
	}
	if n["commit"] != 1 || n["tree"] != 1 || n["exit"] != 1 || wctCount(rec, "PASS", upsSigned) != 1 {
		return fmt.Errorf("the record names %s, a clean tree and exit 0 %v times, and has %d passes of %s", sha, n, wctCount(rec, "PASS", upsSigned), upsSigned)
	}
	return nil
}

// upsCite: one signed Windows row, with its run, and one WSL row cite d.
func upsCite(rows []string, d string, run int64) error {
	var win, wsl int
	for _, r := range rows {
		c := upsCells(r)
		if len(c) < 6 || c[len(c)-1] != "manual" || !strings.HasPrefix(d, c[len(c)-2]) || len(c[len(c)-2]) < 7 {
			continue
		}
		switch {
		case strings.HasPrefix(c[1], "Signed repeat on Windows") && strings.Contains(r, strconv.FormatInt(run, 10)):
			win++
		case strings.HasPrefix(c[1], "Repeat on Linux (WSL)"):
			wsl++
		}
	}
	if win != 1 || wsl != 1 {
		return fmt.Errorf("%d signed Windows rows with run %d and %d WSL rows cite %s, want one of each", win, run, wsl, d)
	}
	return nil
}

func ups507(doc string) (rows []string) {
	for _, l := range upsLines(doc) {
		if strings.HasPrefix(l, "| 50.7 |") {
			rows = append(rows, l)
		}
	}
	return rows
}

func (s *upsState) show(at, file string) string { return hrdMust(s.repo().git("show", at+":"+file)) }

func (s *upsState) rev(args ...string) string {
	return strings.TrimSpace(hrdMust(s.repo().git(append([]string{"rev-parse"}, args...)...)))
}

func (s *upsState) ancestor(a, b string) {
	if _, err := s.repo().git("merge-base", "--is-ancestor", a, b); err != nil {
		s.tb.Errorf("%s is no ancestor of %s: %v", a, b, err)
	}
}

func (s *upsState) dispatched(query string) []upsDispatch {
	g := s.repo()
	runs := hrdMust(upsHistory(hrdMust(g.gh("api", "--paginate", "repos/"+mcrSlug+"/actions/workflows/harness-testsign.yml/runs?per_page=100&"+query))))
	for i := range runs {
		s.must(runs[i].steps(hrdMust(g.gh("run", "view", strconv.FormatInt(runs[i].ID, 10), "--repo", mcrSlug, "--json", "headSha,jobs"))))
	}
	return runs
}

func (s *upsState) block(heading string) string {
	return hrdMust(upsBlock(hrdMust(s.repo().description()), heading))
}

func (s *upsState) qualifying() {
	g, block := s.repo(), s.block("### Hosted signed swap")
	for id, d := range upsQualify {
		if tree := hrdMust(g.git("ls-tree", "-r", d)); regexp.MustCompile(`(?m)^160000 `).MatchString(tree) {
			s.tb.Errorf("the tree of %s has a submodule", d)
		}
		w, blob, err := upsAtDispatch(block, id, d)
		s.must(err)
		s.ancestor(upsM, d)
		s.ancestor(w, upsMain)
		s.ancestor(strings.TrimSpace(hrdMust(g.git("merge-base", upsMain, d))), w)
		for _, at := range []string{w, d} {
			if got := s.rev(at + ":" + upsWorkflow); got != blob {
				s.tb.Errorf("the workflow at %s is blob %s, want %s", at, got, blob)
			}
		}
	}
}

// signedRecords: record (d) is committed; J3's is only in its run's artifact.
func (s *upsState) signedRecords() {
	g, dir := s.repo(), s.tb.TempDir()
	s.must(upsRecord(s.show(upsSquash, s.recordFile(upsSquash)), upsE))
	hrdMust(g.gh("run", "download", strconv.Itoa(upsJ3Run), "--repo", mcrSlug, "--name", "testsign-win", "--dir", dir))
	files := hrdMust(filepath.Glob(filepath.Join(dir, "testsign-win-*.txt")))
	if len(files) != 1 {
		s.tb.Fatalf("run %d uploaded the records %q, want one", upsJ3Run, files)
	}
	s.must(upsRecord(string(hrdMust(os.ReadFile(files[0]))), upsJ3))
}

func (s *upsState) recordFile(at string) string {
	files := slices.DeleteFunc(upsLines(hrdMust(s.repo().git("ls-tree", "--name-only", at, upsRunsM5))),
		func(f string) bool { return !strings.HasPrefix(path.Base(f), "testsign-win-") })
	if len(files) != 1 {
		s.tb.Fatalf("%s holds the testsign records %q, want one", at, files)
	}
	return files[0]
}

func (s *upsState) otherRuns() {
	s.must(upsAttempts(s.block("### Hosted signed swap"), s.dispatches, upsQualify))
	rows := ups507(s.show(upsSquash, upsRows))
	s.must(upsCite(rows, upsJ3, upsJ3Run))
	s.must(upsNotCited(append(rows, s.show(upsSquash, s.recordFile(upsSquash))), s.dispatches, upsQualify))
}

// ---- merges and later commits (P-201 (1) to (5), P-249 (5)) ----

type upsCommit struct {
	email   string
	parents []string
	tree    string
	remade  string   // the tree git makes of the parents with no conflict
	changes []string // of a commit with one parent, as `git diff --name-status`
}

func (s *upsState) commit(sha string, remake bool) upsCommit {
	g := s.repo()
	f := strings.Split(strings.TrimSpace(hrdMust(g.git("show", "-s", "--format=%ae|%P|%T", sha))), "|")
	c := upsCommit{email: f[0], parents: strings.Fields(f[1]), tree: f[2]}
	if len(c.parents) == 1 {
		c.changes = upsLines(hrdMust(g.git("diff", "--name-status", "--no-renames", c.parents[0], sha)))
	} else if remake {
		r := hrdMust(g.run(g.root, nil, "git", "merge-tree", "--write-tree", "--name-only", c.parents[0], c.parents[1]))
		if r.code == 0 {
			c.remade = upsLines(r.out)[0]
		}
	}
	return c
}

func (c upsCommit) forgeMerge() error {
	if c.email != "forge-merger@local" || len(c.parents) != 2 {
		return fmt.Errorf("a merge by %s of %d parents, want one of Forge's merger with two", c.email, len(c.parents))
	}
	return nil
}

func (c upsCommit) clean() error {
	if c.remade == "" || c.remade != c.tree {
		return fmt.Errorf("the merge has tree %s, and git makes %q of its parents", c.tree, c.remade)
	}
	return nil
}

// upsAllowed: a commit after h that voids no proof is a clean Forge merge or a lane-file
// commit. P-249 (5) allows a snapshot commit as well; #906 has none, so it is refused here.
func upsAllowed(c upsCommit, h string) error {
	if len(c.parents) != 1 {
		return errors.Join(c.forgeMerge(), c.clean())
	}
	sha := "(" + h[:7] + "|" + upsE[:7] + ")-[^/]+$"
	file := regexp.MustCompile("^A\t(" + upsRunsM1 + "(lockbusy-win|win|lanerun-win|alone-win)-" + sha + "|" + upsRunsM5 + "(testsign-win|gatefail)-" + sha + ")")
	for _, l := range c.changes {
		if !file.MatchString(l) {
			return fmt.Errorf("a commit after %s has the change %q, which is no added lane file", h, l)
		}
	}
	return nil
}

// upsSets: the branch's builtin.go lists main's sets and then its own, with no init.
func upsSets(main, c string) error {
	sets := regexp.MustCompile(`(?m)^\tsets := (.*)\}\r?$`)
	m, b := sets.FindAllStringSubmatch(main, -1), sets.FindAllStringSubmatch(c, -1)
	if len(m) != 1 || len(b) != 1 || b[0][1] != m[0][1]+", Update()" || strings.Contains(c, "func init()") {
		return errors.New("builtin.go is not main's one list of sets with Update() at its end and no init")
	}
	return nil
}

func upsManual(doc string) (rows []string) {
	in := false
	for _, l := range upsLines(doc) {
		if in = in && strings.HasPrefix(l, "|") || l == "| Step | Check | Seen | Operator | Commit | Label |"; in {
			rows = append(rows, l)
		}
	}
	return rows
}

// upsManualRows: the manual table is main's rows, each once and in order, and 50.7 rows.
func upsManualRows(main, c string) error {
	own := 0
	rest := slices.DeleteFunc(upsManual(c), func(l string) bool {
		is := strings.HasPrefix(l, "| 50.7 |")
		if is {
			own++
		}
		return is
	})
	if len(rest) < 3 || own == 0 || !slices.Equal(rest, upsManual(main)) {
		return fmt.Errorf("the manual table has %d rows of 50.7, and its others are not main's:\n%s", own, strings.Join(rest, "\n"))
	}
	return nil
}

func upsReportKeys(src string) error {
	n := map[string]int{}
	for _, k := range regexp.MustCompile(`(?m)^\s*"(report/[^"]+)":`).FindAllStringSubmatch(src, -1) {
		if n[k[1]]++; n[k[1]] > 1 {
			return fmt.Errorf("status.go holds %s twice", k[1])
		}
	}
	if len(n) == 0 {
		return errors.New("status.go holds no report key")
	}
	return nil
}

// upsLoosened compares a folder's tests, skips and assertions, as git grep prints them, at
// the fork, the stage's start, main and C. What main added since the fork is main's, so it
// neither counts against the stage nor hides an assertion that the stage lost.
func upsLoosened(fork, was, main, now string) error {
	count := func(text, re string) int { return len(regexp.MustCompile(re).FindAllString(text, -1)) }
	for _, t := range regexp.MustCompile(`(?m)^func (Test\w+)\(`).FindAllStringSubmatch(was, -1) {
		if !strings.Contains(now, t[0]) {
			return fmt.Errorf("%s is gone", t[1])
		}
	}
	const skip, check = `\.Skip(f|Now)?\(`, `\.(Error|Fatal)f?\(`
	want := func(re string) int { return count(was, re) + count(main, re) - count(fork, re) }
	if count(now, skip) > want(skip) || count(now, check) < want(check) {
		return fmt.Errorf("%d skips, want at most %d; %d assertions, want at least %d", count(now, skip), want(skip), count(now, check), want(check))
	}
	return nil
}

func (s *upsState) merges() {
	s.revs = upsLines(hrdMust(s.repo().git("rev-list", "--first-parent", "--merges", upsStart+".."+upsC)))
	if !slices.Contains(s.revs, upsM) || !strings.Contains(s.block("### Integration with main (P-201)"), upsM) {
		s.tb.Errorf("%s is not a merge that both the branch and #906 name", upsM)
	}
}

func (s *upsState) forgesMerges() {
	for _, sha := range s.revs {
		c := s.commit(sha, sha == upsM)
		if err := c.forgeMerge(); err != nil {
			s.tb.Fatalf("%s: %v", sha, err)
		}
		s.ancestor(c.parents[1], upsMain)
		if sha == upsM {
			s.must(c.clean())
		}
	}
}

func (s *upsState) takesMain() {
	g, main := s.repo(), s.commit(s.revs[0], false).parents[1]
	s.must(upsSets(s.show(main, upsBuiltin), s.show(upsC, upsBuiltin)))
	s.must(upsManualRows(s.show(main, upsRows), s.show(upsC, upsRows)))
	s.must(upsReportKeys(s.show(upsC, wctStatus)))
	fork := strings.TrimSpace(hrdMust(g.git("merge-base", upsMain, upsStart)))
	dirs := map[string]bool{}
	for _, f := range upsLines(hrdMust(g.git("diff", "--name-only", "--diff-filter=AM", fork, upsStart, "--", "*_test.go"))) {
		dirs[path.Dir(f)] = true
	}
	for dir := range dirs {
		var text [4]string
		for i, at := range []string{fork, upsStart, main, upsC} { // exit 1 where the folder is not there yet
			text[i] = hrdMust(g.run(g.root, nil, "git", "grep", "-h", "-E", `^func Test|\.(Skip|Error|Fatal)`, at, "--", ":(glob)"+dir+"/*_test.go")).out
		}
		if err := upsLoosened(text[0], text[1], text[2], text[3]); err != nil {
			s.tb.Errorf("%s: %v", dir, err)
		}
	}
	s.tb.Logf("%d merges, and the tests of %d folders", len(s.revs), len(dirs))
}

func (s *upsState) repairs() {
	const r, r223, merged = "42213cbd60dc6f983102ccc193863859bd6e7e79", "c6b506fdd50a46def4b40f59c2b20100c0cdfd2f", "73f0cfa447e708498806367fa141bf61a983b255"
	s.ancestor(r, upsC)
	s.ancestor(r223, upsC)
	c := s.commit(merged, true)
	s.must(errors.Join(c.forgeMerge(), c.clean()))
	s.ancestor(r, c.parents[1])
	if _, err := s.repo().git("merge-base", "--is-ancestor", r, c.parents[0]); err == nil {
		s.tb.Errorf("%s did not bring %s in", merged, r)
	}
}

// upsOneAdded: the diff adds this one line and removes none.
func upsOneAdded(diff, line string) error {
	var got []string
	for _, l := range upsLines(diff) {
		if (strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-")) && !strings.HasPrefix(l, "+++ ") && !strings.HasPrefix(l, "--- ") {
			got = append(got, l)
		}
	}
	if !slices.Equal(got, []string{"+" + line}) {
		return fmt.Errorf("the diff has the lines %q, want %q added only", got, line)
	}
	return nil
}

func (s *upsState) olderRows(at string) {
	now, was := ups507(s.show(at, upsRows)), ups507(s.show("5154a87b", upsRows))
	for _, sha := range []string{"fed0beb7", "0328a3d9"} {
		of := func(rows []string) (out []string) {
			for _, r := range rows {
				if strings.HasSuffix(r, "| "+sha+" | manual |") {
					out = append(out, r)
				}
			}
			return out
		}
		if a, b := of(was), of(now); len(a) != 1 || !slices.Equal(a, b) {
			s.tb.Errorf("the row of %s changed: %q, was %q", sha, b, a)
		}
	}
}

// ---- the gate record (P-194, P-249 (4)) ----

// upsFailures: every failing line of the gate record stands in the PR's section with its
// number, outside the changed packages; a self test also passed three times alone.
func upsFailures(rec, section, alone, sha string, changed map[string]upsPkg) error {
	if !slices.Contains(upsLines(rec), "commit: "+sha) {
		return fmt.Errorf("the gate record is not of %s", sha)
	}
	coverage := regexp.MustCompile(`^` + upsModule + `(\S+): ([\d.]+% < \d+% of statements .*)$`)
	failed := regexp.MustCompile(`^--- FAIL: (Test\w+)`)
	gates := map[string]bool{}
	summary := ""
	for i, l := range upsLines(rec) {
		if m := coverage.FindStringSubmatch(l); m != nil {
			gates["coverage"] = true
			if _, is := changed[m[1]]; is || !strings.Contains(section, fmt.Sprintf("- Line %d, `internal/%s: %s`", i+1, m[1], m[2])) {
				return fmt.Errorf("line %d is in a changed package or not listed: %s", i+1, l)
			}
		} else if m := failed.FindStringSubmatch(l); m != nil {
			at := slices.IndexFunc(upsLines(section), func(e string) bool {
				return strings.Contains(e, "`"+m[1]) && strings.Contains(e, fmt.Sprintf("`, lines %d ", i+1)) &&
					(!strings.HasPrefix(m[1], "TestBudget") || strings.Contains(e, "`pending (P-153 (2))`"))
			})
			if at < 0 {
				return fmt.Errorf("line %d is not listed: %s", i+1, l)
			}
			if strings.HasPrefix(m[1], "TestBudget") {
				gates["budget"] = true
				continue
			}
			gates["self"] = true
			if err := upsAlone(alone, m[1], sha); err != nil {
				return err
			}
		} else if strings.HasPrefix(l, "harness-gate: --keep-going: ran ") {
			_, summary, _ = strings.Cut(l, ": ran ")
		}
	}
	if len(gates) != 3 || summary != "14 of 14 gates, failed 3: coverage budget self" {
		return fmt.Errorf("the record has failures of %v, and says %q", gates, summary)
	}
	return nil
}

func upsAlone(alone, test, sha string) error {
	for _, part := range strings.Split("\n"+strings.ReplaceAll(alone, "\r\n", "\n"), "\nrun: ")[1:] {
		if !strings.HasPrefix(part, "self "+test+"\n") {
			continue
		}
		for _, want := range []string{"\ncommit: " + sha + "\n", "\ntree: clean\n", "\nexit: 0"} {
			if !strings.Contains(part, want) {
				return fmt.Errorf("the alone run of %s has no %q", test, strings.TrimSpace(want))
			}
		}
		if n := len(regexp.MustCompile(`(?m)^--- PASS: `+test+` \(`).FindAllString(part, -1)); n != 3 || strings.Contains(part, "--- FAIL") {
			return fmt.Errorf("%s passed %d times alone, want 3 and no failure", test, n)
		}
		return nil
	}
	return fmt.Errorf("no alone run of %s", test)
}

const upsStamp = "win-b9096dc-20261227T1132Z.txt"

func (s *upsState) recordBlobs() {
	g := s.repo()
	hosted := upsRunsM5 + "testsign-win-b9096dc-20261226T1158Z.txt"
	for file, blob := range map[string]string{
		upsRunsM1 + upsStamp:              "9c51129f2530a5bc065579990fa493816bd3b526",
		upsRunsM1 + "lanerun-" + upsStamp: "7027101c399f93d946cbae09d819ce0550ca5de7",
		hosted:                            "e25b70a790ed50ed896d60e238914869157e327e",
	} {
		if got := s.rev(upsH + ":" + file); got != blob {
			s.tb.Errorf("%s is blob %s at H, want %s", file, got, blob)
		}
	}
	added := upsLines(hrdMust(g.git("log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", "cf6c42bf6f1ee7eeb82fb642eb65da8be2b33ea2.."+upsH, "--", upsRunsM1+"*"+upsStamp, hosted)))
	want := []string{"A\t" + upsRunsM1 + "alone-" + upsStamp, "A\t" + upsRunsM1 + "lanerun-" + upsStamp, "A\t" + upsRunsM1 + upsStamp, "A\t" + hosted}
	if len(added) != 1 {
		s.tb.Fatalf("the commits %q filed records, want one", added)
	}
	if got := s.commit(added[0], false).changes; !slices.Equal(got, want) {
		s.tb.Errorf("%s changes %q, want %q", added[0], got, want)
	}
}

func (s *upsState) gateFailures() {
	files := upsLines(hrdMust(s.repo().git("diff", "--name-only", upsMain+"..."+upsE)))
	s.must(upsFailures(s.show(upsH, upsRunsM1+upsStamp), s.block("#### From `"+upsStamp+"`"), s.show(upsH, upsRunsM1+"alone-"+upsStamp), upsE, upsPackages(files)))
	for _, f := range upsLines(hrdMust(s.repo().git("ls-tree", "-r", "--name-only", upsH, upsRunsM1))) {
		if regexp.MustCompile(`^(lanerun-|lockbusy-|lockturn-)?wsl-b9096dc-`).MatchString(path.Base(f)) {
			s.tb.Errorf("a WSL lane record of b9096dc6 exists: %s", f)
		}
	}
}

// ---- the lanediag failure (P-250 (6), (9)) ----

func upsLanediag(block string) error {
	for _, want := range []string{"490a662de996bf0ebcb25708c219f365ab72958a",
		"One failing test, with its parent: `TestLanediagPassesItsTicketAndYields/the_queue_lock_is_busy_at_its_yield`",
		"lanediag_test.go:1652:", "lanediag_test.go:1656:", "Owner: **Stage 22.7**", "changed no code for it and did not run the test"} {
		if !strings.Contains(block, want) {
			return fmt.Errorf("the block has no %q", want)
		}
	}
	return nil
}

func (s *upsState) laneFiles() {
	args := []string{"diff", "--name-only", upsBase, upsH, "--"}
	for _, f := range []string{"lanediag", "lanediag_test", "lanequeue", "lanequeue_test", "lanerun_test"} {
		file := "tools/harness-gate/" + f + ".go"
		s.rev(upsH + ":" + file)
		args = append(args, file)
	}
	if out := hrdMust(s.repo().git(args...)); out != "" {
		s.tb.Errorf("#906 changed %s", out)
	}
	s.must(upsLanediag(s.block("### Gate failures outside the diff (P-250)")))
}

// ---- the proof block of P-249 ----

type upsPkg struct {
	pin         int // 0: none
	tests, code bool
}

type upsDiff struct {
	h, base string
	files   []string
	pkgs    map[string]map[string]upsPkg // by host
	file    func(pkg, test string) string
}

// upsPackages are the changed packages under src/harness/internal, without their facts.
func upsPackages(files []string) map[string]upsPkg {
	pkgs := map[string]upsPkg{}
	for _, f := range files {
		if p, ok := strings.CutPrefix(path.Dir(f), "src/harness/internal/"); ok {
			p, _, _ = strings.Cut(p, "/testdata")
			pkgs[strings.TrimSuffix(p, "/catalogue")] = upsPkg{}
		}
	}
	return pkgs
}

func upsPin(src, pkg, goos string) int {
	for _, key := range []string{pkg + "@" + goos, pkg} {
		if m := regexp.MustCompile(`"` + regexp.QuoteMeta(upsModule+key) + `":\s*(\d+),`).FindStringSubmatch(src); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	return 0
}

type upsProofRun struct{ exit, failing string }

type upsHost struct {
	runs   map[string][]upsProofRun // by "Tests", "Coverage", "Pins cli", "Pins cli on the merge base"
	counts map[string][]string      // covered / total on H, pin, covered / total on the merge base
	text   map[string]string        // by run, as "Tests 1", or "alone <test>"
}

type upsProof struct {
	h, base string
	listed  map[string]string
	hosts   map[string]*upsHost
}

func upsReadProof(text string) (*upsProof, error) {
	label := regexp.MustCompile("^\\*(Tests|Coverage|Pins)\\*(?:: `([^`]+)`( on the merge base)?)?, run (\\d+)$")
	alone := regexp.MustCompile(`^The alone run of that test on H, .*"\^(Test\w+)\$".* exit 0:$`)
	name := func(m []string) string { return strings.TrimSpace(m[1] + " " + m[2] + m[3]) }
	p := &upsProof{listed: map[string]string{}, hosts: map[string]*upsHost{}}
	var h *upsHost
	host, key := "", ""
	for _, l := range upsLines(text) {
		switch {
		case key != "" && l == "```":
			key = ""
		case key != "":
			h.text[key] += regexp.MustCompile(`^\d+: ?`).ReplaceAllString(l, "") + "\n"
		case strings.HasPrefix(l, "- H: "):
			p.h = upsHash.FindString(l)
		case strings.HasPrefix(l, "- Merge base with "):
			p.base = upsHash.FindString(l)
		case l == "### Windows" || l == "### WSL":
			host, h = l[4:], &upsHost{map[string][]upsProofRun{}, map[string][]string{}, map[string]string{}}
			p.hosts[host] = h
		case strings.HasPrefix(l, "| `") && h == nil:
			if c := upsCells(l); len(c) == 2 {
				p.listed[strings.Trim(c[0], "`")] = c[1]
			}
		case strings.HasPrefix(l, "| ") && h != nil:
			c := upsCells(l)
			if c[0] == host {
				c = c[1:]
			}
			if m := label.FindStringSubmatch(c[0]); m != nil && len(c) >= 5 {
				k := name(m)
				if m[4] != strconv.Itoa(len(h.runs[k])+1) {
					return nil, fmt.Errorf("%s: the runs of %s are not numbered from 1", host, k)
				}
				h.runs[k] = append(h.runs[k], upsProofRun{c[3], strings.TrimPrefix(strings.Trim(c[len(c)-1], "`"), "failing tests: ")})
			} else if len(c) == 4 && strings.HasPrefix(c[0], "`") {
				h.counts[strings.Trim(c[0], "`")] = c[1:]
			}
		case h != nil:
			if m := label.FindStringSubmatch(strings.TrimSuffix(l, ", "+host+":")); m != nil {
				key = name(m) + " " + m[4]
			} else if m := alone.FindStringSubmatch(l); m != nil {
				key = "alone " + m[1]
			}
		}
	}
	if len(p.hosts) != 2 || key != "" {
		return nil, errors.New("the block has not both hosts, or a text that does not end")
	}
	return p, nil
}

func upsFraction(v string) (n, of int) {
	if _, err := fmt.Sscanf(v, "%d / %d", &n, &of); err != nil {
		return 0, 0
	}
	return n, of
}

func (d upsDiff) judge(p *upsProof) error {
	if p.h != d.h || p.base != d.base {
		return fmt.Errorf("the block is of %q on %q, want %s on %s", p.h, p.base, d.h, d.base)
	}
	var errs []error
	for host, own := range map[string]string{"Windows": "TestWindowsRefusesTwoUnsignedBuilds", "WSL": "TestARunningHostKeepsItsImageUntilRestarted"} {
		if err := d.host(p.hosts[host], d.pkgs[host], own); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", host, err))
		}
	}
	return errors.Join(errs...)
}

// upsListedPackages: the block's table is the changed packages with their pins.
func upsListedPackages(p *upsProof, pkgs map[string]upsPkg) error {
	for name, k := range pkgs {
		want := "none"
		if !k.code {
			want = "no statements"
		} else if k.pin > 0 {
			want = strconv.Itoa(k.pin)
		}
		if p.listed[name] != want {
			return fmt.Errorf("%s is listed with the pin %q, want %q", name, p.listed[name], want)
		}
	}
	if len(p.listed) != len(pkgs) {
		return fmt.Errorf("the block lists %d packages, and the diff changes %d", len(p.listed), len(pkgs))
	}
	return nil
}

func (d upsDiff) host(h *upsHost, pkgs map[string]upsPkg, own string) error {
	last := func(key string) (upsProofRun, string) {
		n := len(h.runs[key])
		if n == 0 {
			return upsProofRun{exit: "no run"}, ""
		}
		return h.runs[key][n-1], h.text[fmt.Sprintf("%s %d", key, n)]
	}
	for key, runs := range h.runs {
		for i, r := range runs {
			if err := d.failing(h, pkgs, key, i, r, i == len(runs)-1); err != nil {
				return fmt.Errorf("%s, run %d: %w", key, i+1, err)
			}
		}
	}
	tests, text := last("Tests")
	if tests.exit != "0" || tests.failing != "none" {
		return fmt.Errorf("the last Tests run is %+v", tests)
	}
	for name, k := range pkgs {
		if k.tests && !strings.Contains("\n"+text, "\nok  \t"+upsModule+name+"\t") {
			return fmt.Errorf("the Tests run has no ok line of %s", name)
		}
	}
	for _, t := range []string{own, "TestTheBuiltProgramRefusesAnUnverifiedRelease", "TestInstallSwapsOneFile", "TestInstallReadsEachPlatformsArchive",
		"TestChangeTimeIsNotTheSettableTimestamp", "TestArchiveIsZipOnWindowsAndTarGzElsewhere"} {
		if wctCount(text, "PASS", t) != 1 {
			return fmt.Errorf("the Tests run has no PASS line of %s", t)
		}
	}
	coverage, text := last("Coverage")
	if coverage.exit != "0" || strings.Contains(text, "changed-coverage: FAILED:") || strings.Contains(text, "remove its CoverageDebt entry") {
		return fmt.Errorf("the last Coverage run failed: %+v", coverage)
	}
	for _, m := range regexp.MustCompile(`not judged \(test binary `+upsModule+`(\S+)\.test failed\)`).FindAllStringSubmatch(text, -1) {
		if _, is := pkgs[m[1]]; is {
			return fmt.Errorf("Coverage was not judged for a failure of the changed %s", m[1])
		}
	}
	for name, k := range pkgs {
		if !k.code {
			continue
		}
		if k.pin == 0 {
			m := regexp.MustCompile(`(?m)^changed-coverage: ` + upsModule + name + ` (?:>= )?([\d.]+)% floor 85 (?:partial|complete)`).FindStringSubmatch(text)
			if m == nil {
				return fmt.Errorf("%s has no coverage", name)
			}
			if v, err := strconv.ParseFloat(m[1], 64); err != nil || v < 85 {
				return fmt.Errorf("%s has %s%% coverage", name, m[1])
			}
			continue
		}
		c := h.counts[name]
		if r, _ := last("Pins " + name); r.exit != "0" || len(c) != 3 || c[1] != strconv.Itoa(k.pin) {
			return fmt.Errorf("the Pins run of %s is %+v with the counts %q, want the pin %d", name, r, c, k.pin)
		}
		n, of := upsFraction(c[0])
		wasN, wasOf := upsFraction(c[2])
		base, _ := last("Pins " + name + " on the merge base")
		if of == 0 || n*100 < k.pin*of && (wasOf == 0 || base.exit != "0" || n*wasOf < wasN*of) {
			return fmt.Errorf("%s covers %s, below its pin %d and the merge base's %s", name, c[0], k.pin, c[2])
		}
	}
	return nil
}

// failing: a failed test is accepted in an unchanged package under Coverage, or, where the
// diff touches neither its file nor any file its output names, when it passes three times
// alone and the same command passes later.
func (d upsDiff) failing(h *upsHost, pkgs map[string]upsPkg, key string, i int, r upsProofRun, last bool) error {
	if r.failing == "none" {
		if r.exit != "0" {
			return fmt.Errorf("exit %s with no failing test", r.exit)
		}
		return nil
	}
	text := h.text[fmt.Sprintf("%s %d", key, i+1)]
	for _, f := range strings.Split(r.failing, ", ") {
		pkg, test, _ := strings.Cut(f, ": ")
		if _, is := pkgs[pkg]; !is {
			if key != "Coverage" {
				return fmt.Errorf("%s failed outside Coverage", f)
			}
			continue
		}
		file := d.file(pkg, test)
		if file == "" || slices.Contains(d.files, file) || last || !strings.Contains(text, "--- FAIL: "+test+" (") {
			return fmt.Errorf("%s of %q failed and is not set aside", f, file)
		}
		for _, changed := range d.files {
			if strings.HasSuffix(changed, ".go") && regexp.MustCompile(`(^|[^\w])`+regexp.QuoteMeta(path.Base(changed))+`:\d`).MatchString(text) {
				return fmt.Errorf("the output of %s names the changed %s", f, changed)
			}
		}
		if alone := h.text["alone "+test]; wctCount(alone, "PASS", test) != 3 || strings.Contains(alone, "--- FAIL") {
			return fmt.Errorf("%s did not pass three times alone", f)
		}
	}
	return nil
}

// upsLastComment is the last comment that starts with the heading.
func upsLastComment(out, heading string) (body string, err error) {
	for dec := json.NewDecoder(strings.NewReader(out)); ; {
		var c struct{ Body string }
		if err := dec.Decode(&c); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return "", err
		}
		if strings.HasPrefix(c.Body, heading) {
			body = c.Body
		}
	}
	if body == "" {
		return "", fmt.Errorf("no comment starts with %q", heading)
	}
	return body, nil
}

func (s *upsState) readProof() {
	g := s.repo()
	text := hrdMust(upsLastComment(hrdMust(g.gh("api", "--paginate", "repos/"+mcrSlug+"/issues/906/comments?per_page=100", "--jq", ".[]")), upsWSLProof))
	s.proof = hrdMust(upsReadProof(text))
	if regexp.MustCompile(`\bwsl-[0-9a-f]{7}-`).MatchString(text) {
		s.tb.Error("the proof of WSL names a lane record")
	}
	head := strings.TrimSpace(hrdMust(g.gh("pr", "view", "906", "--repo", mcrSlug, "--json", "headRefOid", "-q", ".headRefOid")))
	s.ancestor(s.proof.h, head)
	s.revs = append(strings.Fields(hrdMust(g.git("rev-list", "--first-parent", s.proof.h+".."+head))), head)
}

func (s *upsState) laterCommits() {
	head := s.revs[len(s.revs)-1]
	for _, sha := range s.revs[:len(s.revs)-1] {
		if err := upsAllowed(s.commit(sha, true), s.proof.h); err != nil {
			s.tb.Errorf("%s: %v", sha, err)
		}
	}
	for _, at := range []string{head, upsSquash} {
		if !slices.Equal(ups507(s.show(s.proof.h, upsRows)), ups507(s.show(at, upsRows))) {
			s.tb.Errorf("the 50.7 rows changed between %s and %s", s.proof.h, at)
		}
	}
}

// readDiff works out what #906 changed: go list gives each package's files on each host.
func (s *upsState) readDiff() {
	g, h := s.repo(), s.proof.h
	s.diff = upsDiff{h: h, base: strings.TrimSpace(hrdMust(g.git("merge-base", upsMain, h))), pkgs: map[string]map[string]upsPkg{}}
	s.diff.files = upsLines(hrdMust(g.git("diff", "--name-only", s.diff.base, h)))
	s.diff.file = func(pkg, test string) string {
		r := hrdMust(g.run(g.root, nil, "git", "grep", "-l", "-E", "^func "+test+`\(`, h, "--", ":(glob)src/harness/internal/"+pkg+"/*_test.go"))
		return strings.TrimPrefix(strings.TrimSpace(r.out), h+":")
	}
	pinsH, pinsBase := s.show(h, "tools/harness-gate/coverage.go"), s.show(s.diff.base, "tools/harness-gate/coverage.go")
	dir := s.at(h)
	for host, goos := range map[string]string{"Windows": "windows", "WSL": "linux"} {
		pkgs := upsPackages(s.diff.files)
		args := []string{"list", "-e", "-find", "-tags=", "-f", `{{.ImportPath}}|{{join .GoFiles " "}} {{join .CgoFiles " "}}|{{len .TestGoFiles}}{{len .XTestGoFiles}}`}
		for name := range pkgs {
			args = append(args, "./internal/"+name)
		}
		r := hrdMust(g.run(filepath.Join(dir, "src", "harness"), []string{"GOWORK=off", "GOOS=" + goos}, "go", args...))
		s.must(ptsZero(r))
		listed := 0
		for _, l := range upsLines(r.out) {
			f := strings.Split(l, "|")
			name, ok := strings.CutPrefix(f[0], upsModule)
			if !ok || len(f) != 3 {
				continue
			}
			listed++
			k := upsPkg{pin: upsPin(pinsH, name, goos), tests: f[2] != "00"}
			for _, file := range strings.Fields(f[1]) {
				k.code = k.code || upsHasCode(hrdMust(parser.ParseFile(token.NewFileSet(), filepath.Join(dir, "src", "harness", "internal", filepath.FromSlash(name), file), nil, 0)))
			}
			if was := upsPin(pinsBase, name, goos); k.pin != 0 && (was == 0 || k.pin < was) {
				s.tb.Errorf("#906 lowers or adds the pin of %s: %d, was %d", name, k.pin, was)
			}
			pkgs[name] = k
		}
		if listed != len(pkgs) {
			s.tb.Fatalf("go list gives %d of %d packages:\n%s", listed, len(pkgs), r.out)
		}
		s.diff.pkgs[host] = pkgs
		s.must(upsListedPackages(s.proof, pkgs))
	}
}

func upsHasCode(f *ast.File) (has bool) {
	ast.Inspect(f, func(n ast.Node) bool {
		b, ok := n.(*ast.BlockStmt)
		has = has || ok && len(b.List) > 0
		return !has
	})
	return has
}

// ---- Stage 22.10's evidence (P-252) ----

// upsReview: the review on d passes the six items and holds one line for each path. A
// review on another commit is superseded and proves nothing.
func upsReview(out, d string, paths []string) error {
	var current []string
	for dec := json.NewDecoder(strings.NewReader(out)); ; {
		var r struct {
			Body, State string
			Commit      string `json:"commit_id"`
		}
		if err := dec.Decode(&r); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		if r.Commit == d && r.State == "COMMENTED" && upsLines(r.Body)[0] == "P-250 review of "+upsSquash {
			current = append(current, r.Body)
		}
	}
	if len(current) != 1 {
		return fmt.Errorf("%d reviews of %s on %s, want 1", len(current), upsSquash, d)
	}
	items, at := map[string]int{}, map[string]int{}
	for _, l := range upsLines(current[0]) {
		if m := regexp.MustCompile(`^P-250 item \((\d+)\): (pass|fail)\b`).FindStringSubmatch(l); m != nil {
			items[m[1]+" "+m[2]]++
		} else if rest, ok := strings.CutPrefix(l, "P-252 at D: "); ok {
			at[rest]++
		}
	}
	for k := 1; k <= 6; k++ {
		if items[fmt.Sprintf("%d pass", k)] != 1 {
			return fmt.Errorf("item (%d) has not one pass: %v", k, items)
		}
	}
	for _, p := range paths {
		if at[p+": holds"] != 1 {
			return fmt.Errorf("%s has not one line that it holds: %v", p, at)
		}
	}
	if len(items) != 6 || len(at) != len(paths) {
		return fmt.Errorf("the review has other lines: %v %v", items, at)
	}
	return nil
}

// upsReviewed are the files of P-250 (3) and P-252 (4).
var upsReviewed = []string{"src/harness/internal/update", ":(exclude)src/harness/internal/update/*_test.go",
	"src/harness/internal/cli/cli.go", "src/harness/internal/cli/update.go", "src/harness/internal/cli/tree.go", "src/harness/internal/cli/update_process_test.go",
	"src/harness/internal/cli/update_process_linux_test.go", "src/harness/internal/cli/update_process_terminal_test.go",
	"src/harness/internal/ui/product/component.go", "src/harness/internal/ui/product/page.go", "src/harness/internal/boot/profile/bundles/web.yml",
	"src/harness/internal/archtest/testdata/egress/census.golden", "src/harness/internal/testkit/authsign", "src/harness/internal/testkit/updatefeed",
	"src/harness/internal/testkit/scenarios/updater_check_scenario_test.go", "tools/harness-gate/lanes/win.ps1", upsWorkflow,
	"src/harness/internal/testkit/web/redact.go", "src/harness/internal/testkit/web/web.go", "src/harness/internal/testkit/web/web_test.go",
	"src/harness/internal/testkit/web/lane_test.go", "src/harness/internal/testkit/web/lane_update_status_test.go"}

// readD takes D from the one testsign record that Stage 22.10 adds, and reads D's runs.
func (s *upsState) readD() {
	files := strings.Fields(hrdMust(s.repo().git("diff", "--name-only", "--diff-filter=A", upsMain+"..."+s.after.HeadRefOid, "--", upsRunsM5+"testsign-win-*")))
	if len(files) != 1 {
		s.tb.Fatalf("#%d adds the testsign records %q, want one", s.after.Number, files)
	}
	s.record = s.show(s.after.HeadRefOid, files[0])
	m := regexp.MustCompile(`(?m)^commit: ([0-9a-f]{40})\r?$`).FindStringSubmatch(s.record)
	if m == nil {
		s.tb.Fatalf("%s names no commit", files[0])
	}
	s.d = m[1]
	s.dispatches = slices.DeleteFunc(s.dispatched("head_sha="+s.d), func(r upsDispatch) bool { return r.checkout != "success" || r.swap != "success" })
	if len(s.dispatches) != 1 {
		s.tb.Fatalf("%d testsign runs passed on D, want one: %+v", len(s.dispatches), s.dispatches)
	}
}

func (s *upsState) rowsOnD() {
	s.readD()
	doc := s.show(s.after.HeadRefOid, upsRows)
	s.must(upsCite(ups507(doc), s.d, s.dispatches[0].ID))
	if strings.Contains(doc, "| effb26b5 | manual |") {
		s.tb.Error("a row still cites effb26b5")
	}
	s.olderRows(s.after.HeadRefOid)
}

func (s *upsState) reviewOnD() {
	paths := strings.Fields(hrdMust(s.repo().git(append([]string{"diff", "--name-only", upsSquash, s.d, "--"}, upsReviewed...)...)))
	if !slices.Contains(paths, upsWorkflow) {
		s.tb.Errorf("the workflow is not among the files changed after the merge: %q", paths)
	}
	s.must(upsReview(s.reviews, s.d, paths))
}
