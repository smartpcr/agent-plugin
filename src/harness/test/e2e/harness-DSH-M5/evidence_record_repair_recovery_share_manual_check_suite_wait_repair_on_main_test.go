//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// Stage 22.2 (P-219): the e2e suite of the share manual check suite wait repair on
// main. It reads the stage's PR live (P-87 (3)), runs the build gate in a clean
// worktree of the edit's commit C, and checks C against git and against the PR's
// Wait repair (P-219) block. It never runs Stage 22.1's suite, it checks the
// record of that suite's run. The command runner, the gh reads and the step trace
// are Stage 22.1's (mcr).

const (
	smwFeature = "evidence_record_repair_recovery_share_manual_check_suite_wait_repair_on_main.feature"
	smwBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-share-manual-check-suite-wait-repair-on-main"
	smwDir     = "src/harness/test/e2e/harness-DSH-M5/"
	smwFile    = smwDir + "evidence_record_repair_recovery_share_manual_check_row_repair_on_main_test.go"
	smwE2E     = smwDir + "evidence_record_repair_recovery_share_manual_check_suite_wait_repair_on_main"
	smwBlob    = "5acb36530cf8190697ec234fa8819d2337d5faa9"
	smwHeading = "### Wait repair (P-219)"
	smwGate    = "go -C tools/harness-gate run . --root ../.. --through staticcheck"
	smwTest    = "TestE2E_evidence_record_repair_recovery_share_manual_check_row_repair_on_main"
	smwRun     = "GOWORK=off go -C src/harness test -tags=e2e -count=1 -v -timeout 30m -run '^(" + smwTest + "|TestMcr.*)$' ./test/e2e/harness-DSH-M5"
	smwPkg     = "github.com/smartpcr/agent-plugin/src/harness/test/e2e/harness-DSH-M5"
	smwSleep   = "time.Sleep(time.Second)"
	smwOption  = "core.filesRefLockTimeout=5000"
	smwAnchor  = "// in a constructed repository."

	// smwSquash is the PR's commit on main. Scenario 3 builds on it.
	smwSquash = "fdd467717e8b94f702a624eb2e51fa1cfc7d07ed"
)

var smw *mcrSuite

// ---- the block ----

type smwQuote struct {
	exit int
	out  []string
}

type smwSection struct {
	text  string
	fence []string
}

type smwBlock struct {
	c, parent string
	quotes    map[string]smwQuote   // by command
	sections  map[string]smwSection // by "#### " heading
}

var (
	smwFence = regexp.MustCompile("^(`{3,})[^`]*$")
	smwIntro = regexp.MustCompile("^`([^`]+)`, exit code (\\d+):$")
)

// smwParse reads the one Wait repair (P-219) block of a PR description: the
// hashes it names, each command it introduces with the fence that follows, and
// the prose and fence of each section.
func smwParse(desc string) (smwBlock, error) {
	b := smwBlock{quotes: map[string]smwQuote{}, sections: map[string]smwSection{}}
	in, open, found, section, cmd := false, "", 0, "", ""
	name := func(dst *string, hash string) error {
		if *dst != "" {
			return fmt.Errorf("the block names %s and %s for one commit", *dst, hash)
		}
		*dst = hash
		return nil
	}
	for _, l := range strings.Split(desc, "\n") {
		m := smwFence.FindStringSubmatch(l)
		switch {
		case open == "" && m != nil:
			open = m[1]
			continue
		case open != "" && m != nil && l == m[1] && len(l) >= len(open):
			open, cmd = "", ""
			continue
		case open == "" && mcrHeadRe.MatchString(l):
			if in = l == smwHeading; in {
				found++
			}
			section, cmd = "", ""
			continue
		case !in:
			continue
		case open != "":
			if cmd != "" {
				q := b.quotes[cmd]
				q.out = append(q.out, l)
				b.quotes[cmd] = q
			}
			s := b.sections[section]
			s.fence = append(s.fence, l)
			b.sections[section] = s
			continue
		case strings.HasPrefix(l, "#### "):
			section, cmd = l, ""
			if _, ok := b.sections[section]; ok {
				return b, fmt.Errorf("the block has %q twice", section)
			}
			b.sections[section] = smwSection{}
			continue
		case strings.TrimSpace(l) == "":
			continue
		}
		cmd = ""
		var err error
		if m := mcrCLine.FindStringSubmatch(l); m != nil {
			err = name(&b.c, m[1])
		} else if m := mcrPLine.FindStringSubmatch(l); m != nil {
			err = name(&b.parent, m[1])
		} else if m := smwIntro.FindStringSubmatch(l); m != nil {
			cmd = m[1]
			if _, ok := b.quotes[cmd]; ok {
				err = fmt.Errorf("the block quotes %q twice", cmd)
			}
			code, _ := strconv.Atoi(m[2])
			b.quotes[cmd] = smwQuote{exit: code}
		}
		if err != nil {
			return b, err
		}
		s := b.sections[section]
		s.text += l + "\n"
		b.sections[section] = s
	}
	switch {
	case found != 1:
		return b, fmt.Errorf("the PR description has %d %q blocks, want one", found, smwHeading)
	case open != "":
		return b, fmt.Errorf("the PR description has an unclosed fence")
	case b.c == "" || b.parent == "":
		return b, fmt.Errorf("the block names C %q and C^ %q, want two full hashes", b.c, b.parent)
	}
	return b, nil
}

// smwOut is one of the block's four Git outputs as it is here.
type smwOut struct {
	cmd  string
	args []string
	run  mcrRun
}

const (
	smwBlobOut = iota
	smwNumstat
	smwDiff
	smwGrep
)

// smwOutputs are the four commands for c, as the block writes them and as they
// are run: the diffs leave out this stage's e2e files and give full hashes in the
// index line.
func smwOutputs(c string) []smwOut {
	rng := "origin/main..." + c
	rest := []string{"--no-ext-diff", "--no-color", rng, "--", ".", ":(exclude)" + smwE2E + "*"}
	return []smwOut{
		smwBlobOut: {cmd: "git rev-parse " + c + ":" + smwFile, args: []string{"rev-parse", c + ":" + smwFile}},
		smwNumstat: {cmd: "git diff --numstat " + rng, args: append([]string{"diff", "--numstat"}, rest...)},
		smwDiff:    {cmd: "git diff " + rng, args: append([]string{"diff", "--full-index"}, rest...)},
		smwGrep:    {cmd: `git grep -n 'time\.Sleep' ` + c + "^ -- " + smwFile, args: smwGrepArgs(c + "^")},
	}
}

func smwGrepArgs(rev string) []string {
	return []string{"grep", "-n", `time\.Sleep`, rev, "--", smwFile}
}

func smwLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

var smwIndex = regexp.MustCompile(`^index ([0-9a-f]{7,40})\.\.([0-9a-f]{7,40})( \d+)?$`)

// smwSameLine: quoted is got, or the index line got with its hashes abbreviated,
// to a length that git takes from the size of the clone.
func smwSameLine(quoted, got string) bool {
	q, g := smwIndex.FindStringSubmatch(quoted), smwIndex.FindStringSubmatch(got)
	if q == nil || g == nil {
		return quoted == got
	}
	return strings.HasPrefix(g[1], q[1]) && strings.HasPrefix(g[2], q[2]) && q[3] == g[3]
}

// smwQuotesAll: the block quotes each output with its exit code, line by line.
func smwQuotesAll(b smwBlock, outs []smwOut) error {
	var errs []error
	for _, o := range outs {
		q, ok := b.quotes[o.cmd]
		if !ok || q.exit != o.run.code || !slices.EqualFunc(q.out, smwLines(o.run.out), smwSameLine) {
			errs = append(errs, fmt.Errorf("the block quotes for %q (found: %t) exit code %d and:\n%s\nhere it exits %d and prints:\n%s",
				o.cmd, ok, q.exit, strings.Join(q.out, "\n"), o.run.code, o.run.out))
		}
	}
	return errors.Join(errs...)
}

func smwCount(lines []string, prefix string) (n int) {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// smwGatePasses: out is a run of the gate through staticcheck that passed.
func smwGatePasses(out []string) error {
	for _, want := range []string{"harness-gate: PASS vet (", "harness-gate: PASS staticcheck ("} {
		if n := smwCount(out, want); n != 1 {
			return fmt.Errorf("%d lines start with %q, want one:\n%s", n, want, strings.Join(out, "\n"))
		}
	}
	if smwCount(out, "harness-gate: FAIL") != 0 {
		return fmt.Errorf("a gate failed:\n%s", strings.Join(out, "\n"))
	}
	return nil
}

// smwProofs: the block quotes the gate and the suite with exit code 0, and
// Forge's build result.
func smwProofs(b smwBlock) error {
	gate, ok := b.quotes["GOWORK=off "+smwGate]
	if !ok || gate.exit != 0 {
		return fmt.Errorf("the block does not quote the gate command with exit code 0")
	}
	if err := smwGatePasses(gate.out); err != nil {
		return fmt.Errorf("the gate run in the block: %w", err)
	}
	forge := b.sections["#### Forge's build result on C"]
	if !strings.HasPrefix(forge.text, "Passed") {
		return fmt.Errorf("the block does not say that Forge's build on C passed: %q", forge.text)
	}
	if err := smwGatePasses(forge.fence); err != nil {
		return fmt.Errorf("the build result of Forge in the block: %w", err)
	}
	r := smwReadRecord(b)
	return errors.Join(r.ran(), r.ended())
}

// ---- the Suite run record ----

type smwRecord []string

func smwReadRecord(b smwBlock) smwRecord { return b.sections["#### Suite run"].fence }

// is: the record has one line with that key, and it gives want.
func (r smwRecord) is(key, want string) error {
	var got []string
	for _, l := range r {
		if v, ok := strings.CutPrefix(l, key+": "); ok {
			got = append(got, v)
		}
	}
	if !slices.Equal(got, []string{want}) {
		return fmt.Errorf("the record gives %q for %q, want %q once", got, key, want)
	}
	return nil
}

func (r smwRecord) ran() error { return r.is("command", smwRun) }

func (r smwRecord) at(c, blob string) error {
	return errors.Join(r.is("git rev-parse HEAD", c), r.is("git hash-object "+smwFile, blob))
}

func (r smwRecord) packageOK() error {
	var oks [][]string
	for _, l := range r {
		if f := strings.Fields(l); strings.HasPrefix(l, "ok") && f[0] == "ok" {
			oks = append(oks, f)
		}
	}
	if len(oks) != 1 || len(oks[0]) < 2 || oks[0][1] != smwPkg || strings.Contains(strings.Join(oks[0], " "), "[no tests to run]") {
		return fmt.Errorf("the record's ok lines are %q, want one of %s that ran tests", oks, smwPkg)
	}
	return nil
}

func (r smwRecord) passed(tests []string) error {
	for _, name := range tests {
		if n := smwCount(r, "--- PASS: "+name+" ("); n != 1 {
			return fmt.Errorf("the record has %d column-0 PASS lines of %s, want one", n, name)
		}
	}
	return nil
}

func (r smwRecord) clean() error {
	for _, l := range r {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "--- FAIL") || strings.HasPrefix(t, "--- SKIP") || strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "panic:") {
			return fmt.Errorf("the record holds %q", l)
		}
	}
	return nil
}

func (r smwRecord) ended() error {
	if len(r) == 0 || r[len(r)-1] != "exit: 0" {
		return fmt.Errorf("the record does not end with \"exit: 0\"")
	}
	return nil
}

var smwFunc = regexp.MustCompile(`:func (TestMcr\w*)\(`)

// smwMcrTests are the four tests the git grep prints.
func smwMcrTests(grep string) ([]string, error) {
	var names []string
	for _, m := range smwFunc.FindAllStringSubmatch(grep, -1) {
		names = append(names, m[1])
	}
	if len(names) != 4 || len(smwLines(grep)) != 4 {
		return nil, fmt.Errorf("the git grep names the tests %q, want four:\n%s", names, grep)
	}
	return names, nil
}

// ---- the edit ----

func smwOnePath(numstat string, added, deleted int) error {
	if want := fmt.Sprintf("%d\t%d\t%s\n", added, deleted, smwFile); numstat != want {
		return fmt.Errorf("the numstat output is %q, want %q", numstat, want)
	}
	return nil
}

// smwWaitSwapped: the diff takes the sleep out and gives git the timeout.
func smwWaitSwapped(diff string) error {
	del, add := mcrDiffLines(diff)
	slept := slices.DeleteFunc(slices.Clone(del), func(l string) bool { return strings.TrimSpace(l) != smwSleep })
	if len(slept) != 1 || !slices.ContainsFunc(add, func(l string) bool { return strings.Contains(l, smwOption) }) {
		return fmt.Errorf("the diff deletes %q %d times, want once, and has to add %s:\n%s", smwSleep, len(slept), smwOption, diff)
	}
	return nil
}

// smwNothingElse: beside the sleep and whole comment lines, the diff only puts
// the option into one line. So no assertion, func Test or try count is in it.
func smwNothingElse(diff string) error {
	code := func(lines []string) (kept []string) {
		for _, l := range lines {
			if t := strings.TrimSpace(l); !strings.HasPrefix(t, "//") && t != smwSleep {
				kept = append(kept, strings.Replace(l, `"-c", "`+smwOption+`", `, "", 1))
			}
		}
		return kept
	}
	del, add := mcrDiffLines(diff)
	if d, a := code(del), code(add); len(d) != 1 || !slices.Equal(d, a) {
		return fmt.Errorf("the diff changes more than the wait: %q became %q", d, a)
	}
	return nil
}

func smwNaming(r string) string { return "// The wait in fetched was repaired by " + r + " (P-219)." }

// smwOnlyNames: the edit adds the line that names r directly after smwAnchor.
func smwOnlyNames(diff, before, after, r string) error {
	line := smwNaming(r)
	if del, add := mcrDiffLines(diff); len(del) != 0 || !slices.Equal(add, []string{line}) {
		return fmt.Errorf("the diff removes %q and adds %q, want only %q", del, add, line)
	}
	at := "\n" + smwAnchor + "\n"
	if strings.Count(before, at) != 1 || after != strings.Replace(before, at, at+line+"\n", 1) {
		return fmt.Errorf("%q is not directly after %q", line, smwAnchor)
	}
	return nil
}

// ---- the steps ----

type smwWorld struct {
	s        *mcrSuite
	block    smwBlock
	dir      string
	gate     mcrRun
	blobs    [2]string // at C and at the PR head
	tests    []string
	record   smwRecord
	ancestor mcrRun
	outs     []smwOut
	r        string // scenario 3's R, abbreviated as the comment line has it
}

// fetched finds the stage's one PR, has its head in this clone and fetches
// origin/main.
func (w *smwWorld) fetched() error {
	s := w.s
	if s.head == "" {
		if _, err := s.gh("auth", "status"); err != nil {
			return err
		}
		out, err := s.gh("pr", "list", "--repo", mcrSlug, "--head", smwBranch, "--state", "all", "--json", "number,headRefOid")
		if err != nil {
			return err
		}
		var prs []struct {
			Number     int    `json:"number"`
			HeadRefOid string `json:"headRefOid"`
		}
		if err := json.Unmarshal([]byte(out), &prs); err != nil {
			return fmt.Errorf("gh pr list: %w", err)
		}
		if len(prs) != 1 {
			return fmt.Errorf("%s has %d PRs, want one", smwBranch, len(prs))
		}
		has, err := s.run(s.root, nil, "git", "cat-file", "-e", prs[0].HeadRefOid+"^{commit}")
		if err != nil {
			return err
		}
		if has.code != 0 {
			if _, err := s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", prs[0].Number)); err != nil {
				return err
			}
		}
		s.pr, s.head = prs[0].Number, prs[0].HeadRefOid
		fmt.Printf("    | PR #%d, head %s\n", s.pr, s.head)
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	return (&mcrRepair{s: s}).fetched()
}

func (w *smwWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	if w.block, err = smwParse(desc); err != nil {
		return err
	}
	p, err := w.s.git("rev-parse", "--verify", w.block.c+"^")
	if err != nil {
		return err
	}
	if strings.TrimSpace(p) != w.block.parent {
		return fmt.Errorf("the block names C^ %s, git %s", w.block.parent, strings.TrimSpace(p))
	}
	fmt.Printf("    | C %s, C^ %s\n", w.block.c, w.block.parent)
	return nil
}

func (w *smwWorld) prWithRecord() error {
	if err := w.fetched(); err != nil {
		return err
	}
	if err := w.readBlock(); err != nil {
		return err
	}
	if len(smwReadRecord(w.block)) == 0 {
		return fmt.Errorf("the block holds no Suite run record")
	}
	return nil
}

// checkout is a clean detached worktree of C outside the repository. Its path is
// the same in every run unless another run holds it, so that the go cache of an
// earlier run serves the gate, which takes about ten minutes without it.
func (w *smwWorld) checkout() error {
	if err := w.fetched(); err != nil {
		return err
	}
	base := filepath.Join(os.TempDir(), "smw-"+w.block.c[:12])
	if err := os.Mkdir(base, 0o700); err != nil {
		if base, err = os.MkdirTemp("", "smw-"); err != nil {
			return err
		}
	}
	w.dir = filepath.Join(base, "wt")
	w.s.t.Cleanup(func() {
		_ = exec.Command("git", "-C", w.s.root, "worktree", "remove", "--force", w.dir).Run()
		_ = os.RemoveAll(base)
		_ = exec.Command("git", "-C", w.s.root, "worktree", "prune").Run()
	})
	// --force: an interrupted run can leave the path registered.
	if _, err := w.s.git("worktree", "add", "--quiet", "--force", "--detach", w.dir, w.block.c); err != nil {
		return err
	}
	if h, err := w.s.must(w.dir, "git", "rev-parse", "HEAD"); err != nil || strings.TrimSpace(h) != w.block.c {
		return fmt.Errorf("the worktree is at %q, not C: %v", strings.TrimSpace(h), err)
	}
	if st, err := w.s.must(w.dir, "git", "status", "--porcelain"); err != nil || st != "" {
		return fmt.Errorf("the worktree of C is not clean: %v\n%s", err, st)
	}
	return nil
}

func (w *smwWorld) runGate() (err error) {
	w.gate, err = w.s.goRun(w.dir, smwGate)
	for _, l := range smwLines(w.gate.out) {
		if strings.HasPrefix(l, "harness-gate: ") {
			fmt.Printf("    | %s\n", l)
		}
	}
	return err
}

func (w *smwWorld) runBlobs() error {
	for i, rev := range []string{w.block.c, w.s.head} {
		out, err := w.s.git("rev-parse", rev+":"+smwFile)
		if err != nil {
			return err
		}
		w.blobs[i] = strings.TrimSpace(out)
	}
	out, err := w.s.git("grep", "-n", "^func TestMcr", w.block.c, "--", smwFile)
	if err == nil {
		w.tests, err = smwMcrTests(out)
	}
	return err
}

func (w *smwWorld) readRecord() error {
	w.record = smwReadRecord(w.block)
	return nil
}

func (w *smwWorld) gateOK() error {
	if w.gate.code != 0 {
		return fmt.Errorf("%s exits %d:\n%s", w.gate.line, w.gate.code, w.gate.out)
	}
	return smwGatePasses(smwLines(w.gate.out))
}

func (w *smwWorld) blobsEqual() error {
	if w.blobs[0] != w.blobs[1] {
		return fmt.Errorf("the file is %q at C and %q at the PR head", w.blobs[0], w.blobs[1])
	}
	return nil
}

func (w *smwWorld) runAncestor() (err error) {
	w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, w.s.head)
	return err
}

func (w *smwWorld) runOutputs() (err error) {
	w.outs = smwOutputs(w.block.c)
	for i := range w.outs {
		if w.outs[i].run, err = w.s.run(w.s.root, nil, "git", w.outs[i].args...); err != nil {
			return err
		}
	}
	return nil
}

func (w *smwWorld) ancestorOK() error {
	if w.ancestor.code != 0 {
		return fmt.Errorf("%s exits %d: the PR head does not hold C", w.ancestor.line, w.ancestor.code)
	}
	return nil
}

// sleepAtParent: the git grep on C^ prints one line and exits 0, or prints none
// and exits 1.
func (w *smwWorld) sleepAtParent(want int) func() error {
	return func() error {
		g := w.outs[smwGrep].run
		if n := len(smwLines(g.out)); n != want || g.code != 1-want {
			return fmt.Errorf("%s exits %d and prints %d lines, want %d:\n%s", g.line, g.code, n, want, g.out)
		}
		return nil
	}
}

func (w *smwWorld) blobIs() error {
	if got := strings.TrimSpace(w.outs[smwBlobOut].run.out); got != smwBlob {
		return fmt.Errorf("the blob at C is %s, want %s", got, smwBlob)
	}
	return nil
}

// ---- scenario 3 ----

// repairedMain points the steps at a new repository that borrows this clone's
// objects. Its origin/main is one commit past the PR's squash commit, so R is
// not C^.
func (w *smwWorld) repairedMain() error {
	objects, err := w.s.git("rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	base, err := os.MkdirTemp("", "smw-")
	if err != nil {
		return err
	}
	w.s.t.Cleanup(func() { _ = os.RemoveAll(base) })
	s := &mcrSuite{t: w.s.t, root: filepath.Join(base, "repo")}
	if _, err := w.s.must(base, "git", "init", "--quiet", s.root); err != nil {
		return err
	}
	alt := filepath.Join(s.root, ".git", "objects", "info", "alternates")
	if err := os.WriteFile(alt, []byte(strings.TrimSpace(objects)+"\n"), 0o600); err != nil {
		return err
	}
	w.s = s
	main, err := s.commit(smwSquash, smwSquash+"^{tree}", "main goes on")
	if err != nil {
		return err
	}
	if _, err := s.git("update-ref", "refs/remotes/origin/main", main); err != nil {
		return err
	}
	r, err := s.git("log", "-1", "--format=%h", "origin/main", "--", smwFile)
	w.r = strings.TrimSpace(r)
	if err == nil && (w.r == "" || !strings.HasPrefix(smwSquash, w.r)) {
		err = fmt.Errorf("the newest commit of the suite file on origin/main is %q, not %s", w.r, smwSquash)
	}
	return err
}

// nameR makes C as P-219 (2) tells the stage to.
func (w *smwWorld) nameR() error {
	before, err := w.s.git("show", "origin/main:"+smwFile)
	if err != nil {
		return err
	}
	file := filepath.Join(filepath.Dir(w.s.root), "suite.txt")
	edited := strings.Replace(before, smwAnchor+"\n", smwAnchor+"\n"+smwNaming(w.r)+"\n", 1)
	if err := os.WriteFile(file, []byte(edited), 0o600); err != nil {
		return err
	}
	blob, err := w.s.git("hash-object", "-w", "--no-filters", file)
	if err != nil {
		return err
	}
	var out string
	for _, args := range [][]string{
		{"read-tree", "origin/main"},
		{"update-index", "--cacheinfo", "100644," + strings.TrimSpace(blob) + "," + smwFile},
		{"write-tree"},
	} {
		if out, err = w.s.git(args...); err != nil {
			return err
		}
	}
	w.block.c, err = w.s.commit("origin/main", strings.TrimSpace(out), "name the repair of the wait")
	w.s.head = w.block.c
	return err
}

func (w *smwWorld) oneLineAdded() error {
	own, err := w.s.git("diff", "--numstat", "--no-ext-diff", w.block.c+"^", w.block.c)
	if err != nil {
		return err
	}
	return errors.Join(smwOnePath(own, 1, 0), smwOnePath(w.outs[smwNumstat].run.out, 1, 0))
}

func (w *smwWorld) namesOnly() error {
	before, err := w.s.git("show", w.block.c+"^:"+smwFile)
	if err != nil {
		return err
	}
	after, err := w.s.git("show", w.block.c+":"+smwFile)
	if err != nil {
		return err
	}
	return smwOnlyNames(w.outs[smwDiff].run.out, before, after, w.r)
}

func (w *smwWorld) rOnMain() error {
	_, err := w.s.git("merge-base", "--is-ancestor", w.r, "origin/main")
	return err
}

func (w *smwWorld) noSleep() error {
	for _, rev := range []string{w.r, w.block.c} {
		g, err := w.s.run(w.s.root, nil, "git", smwGrepArgs(rev)...)
		if err != nil {
			return err
		}
		if g.code != 1 || g.out != "" {
			return fmt.Errorf("%s exits %d, want 1 and no output:\n%s", g.line, g.code, g.out)
		}
	}
	return nil
}

func InitializeScenario_evidence_record_repair_recovery_share_manual_check_suite_wait_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, smw.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &smwWorld{s: smw}

	step("this stage's PR with its Wait repair (P-219) block, which names C and holds the Suite run record its implementation agent made", w.prWithRecord)
	step("a clean checkout of C with origin/main fetched", w.checkout)
	step(`"GOWORK=off `+smwGate+`" runs on that checkout`, w.runGate)
	step(`"git rev-parse <C>:<suite file>", "git rev-parse <PR head>:<suite file>" and "git grep -n '^func TestMcr' <C> -- <suite file>" are run`, w.runBlobs)
	step("the Suite run record is read, the suite itself not being run here", w.readRecord)
	step(`the gate exits 0 with "PASS vet" and "PASS staticcheck"`, w.gateOK)
	step("the two blobs are equal", w.blobsEqual)
	step(`the record's command is "`+smwRun+`"`, func() error { return w.record.ran() })
	step(`its "git rev-parse HEAD" is C and its "git hash-object" equals those blobs`, func() error { return w.record.at(w.block.c, w.blobs[0]) })
	step(`its output has an "ok" line for the package test/e2e/harness-DSH-M5 without "[no tests to run]"`, func() error { return w.record.packageOK() })
	step(`exactly one column-0 "--- PASS: <test> (" line for `+smwTest+` and for each of the four TestMcr tests the git grep prints`, func() error { return w.record.passed(append([]string{smwTest}, w.tests...)) })
	step(`no "--- FAIL" or "--- SKIP" line at any indentation and no line that starts with "FAIL" or "panic:"`, func() error { return w.record.clean() })
	step(`"exit: 0" as its last line`, func() error { return w.record.ended() })

	step("this stage's PR head with origin/main fetched", w.fetched)
	step("the PR's Wait repair (P-219) block, which names C", w.readBlock)
	step(`"git merge-base --is-ancestor <C> <PR head>" is run`, w.runAncestor)
	step(`"git rev-parse <C>:<suite file>", "git diff --numstat origin/main...<C>", "git diff origin/main...<C>" and "git grep -n 'time\.Sleep' <C>^ -- <suite file>" are run, leaving out this stage's own e2e files`, w.runOutputs)
	step("the first exits 0", w.ancestorOK)
	step("each of the last four prints what the block's Git outputs quote for it", func() error { return smwQuotesAll(w.block, w.outs) })
	step("the block also quotes both proof commands with exit code 0 and Forge's build result on C", func() error { return smwProofs(w.block) })
	step("the git grep on C^ prints one line, so this is the direct repair", w.sleepAtParent(1))
	step(`the blob at C is "`+smwBlob+`"`, w.blobIs)
	step("the only path is <suite file> with 3 added and 3 deleted lines", func() error { return smwOnePath(w.outs[smwNumstat].run.out, 3, 3) })
	step(`one deleted line is the "`+smwSleep+`" call and an added line holds "`+smwOption+`"`, func() error { return smwWaitSwapped(w.outs[smwDiff].run.out) })
	step(`no assertion, "func Test" or try count changes`, func() error { return smwNothingElse(w.outs[smwDiff].run.out) })

	step("a constructed repository whose origin/main already holds the repair, commit R", w.repairedMain)
	step("a commit C there that names R as P-219 (2) says", w.nameR)
	step("the git grep on C^ prints nothing, so the parent is already repaired", w.sleepAtParent(0))
	step(`"git diff --numstat origin/main...<C>" and "git diff --numstat <C>^ <C>" each name <suite file> alone with 1 added and 0 deleted lines`, w.oneLineAdded)
	step(`the added line is "`+smwNaming("<R>")+`", directly after "`+smwAnchor+`"`, w.namesOnly)
	step(`"git merge-base --is-ancestor <R> origin/main" exits 0`, w.rOnMain)
	step("the git grep for time.Sleep prints nothing on R and on C", w.noSleep)
}

func TestE2E_evidence_record_repair_recovery_share_manual_check_suite_wait_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(smwFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	smw = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw}
	suite := godog.TestSuite{
		Name:                "evidence_record_repair_recovery_share_manual_check_suite_wait_repair_on_main",
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_share_manual_check_suite_wait_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{smwFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the share manual check suite wait repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

var smwNames = []string{smwTest, "TestMcrA", "TestMcrB"}

// smwDraft is a PR description laid out as the stage's PR has it, and the Git
// outputs it quotes. Its git grep found nothing, as in the comment-line case.
func smwDraft() (string, []smwOut) {
	c, old := strings.Repeat("c", 40), strings.Repeat("a", 40)
	outs := smwOutputs(c)
	outs[smwBlobOut].run.out = smwBlob + "\n"
	outs[smwNumstat].run.out = "3\t3\t" + smwFile + "\n"
	outs[smwDiff].run.out = "index " + old + ".." + smwBlob + " 100644\n-old\n \n+new\n"
	outs[smwGrep].run.code = 1
	d := "## [impl] x\n\n" + smwHeading + "\n\n- **C** (the edit): `" + c + "`\n- **C^**: `" + strings.Repeat("b", 40) + "`\n\n#### Git outputs\n\n"
	quote := func(cmd string, code int, out string) string {
		return "`" + cmd + "`, exit code " + strconv.Itoa(code) + ":\n\n````\n" + out + "````\n\n"
	}
	for _, o := range outs {
		d += quote(o.cmd, o.run.code, strings.Replace(o.run.out, old+".."+smwBlob, old[:8]+".."+smwBlob[:8], 1))
	}
	gate := "harness-gate: PASS vet (1s)\nharness-gate: PASS staticcheck (1s)\n"
	d += "#### Build gate on C\n\n" + quote("GOWORK=off "+smwGate, 0, gate) +
		"#### Forge's build result on C\n\nPassed. Its log:\n\n````\n" + gate + "````\n\n" +
		"#### Suite run\n\n````\ncommand: " + smwRun + "\ngit rev-parse HEAD: " + c + "\ngit hash-object " + smwFile + ": " + smwBlob + "\n"
	for _, n := range smwNames {
		d += "=== RUN   " + n + "\n--- PASS: " + n + " (1.00s)\n"
	}
	return d + "    --- PASS: " + smwTest + "/a (1.00s)\nPASS\nok  \t" + smwPkg + "\t1.0s\nexit: 0\n````\n", outs
}

func TestSmwABlockThatDoesNotProveCIsRefused(t *testing.T) {
	good, outs := smwDraft()
	judge := func(desc string) error {
		b, err := smwParse(desc)
		if err != nil {
			return err
		}
		r := smwReadRecord(b)
		return errors.Join(smwQuotesAll(b, outs), smwProofs(b), r.at(b.c, smwBlob), r.packageOK(), r.passed(smwNames), r.clean())
	}
	// A later section, such as this suite's own quoted run, is not part of the block.
	if err := judge(good + "\n### Filtered e2e command (P-195)\n\n````\n--- FAIL: x\n````\n"); err != nil {
		t.Fatalf("the block: %v", err)
	}
	pass := "--- PASS: TestMcrB (1.00s)\n"
	for name, swap := range map[string][2]string{
		"no block":                  {smwHeading, "### Wait repair"},
		"C abbreviated":             {strings.Repeat("c", 40) + "`\n", "ccccccc`\n"},
		"another blob":              {"\n" + smwBlob + "\n", "\n" + strings.Repeat("0", 40) + "\n"},
		"another blob in the diff":  {".." + smwBlob[:8], "..00000000"},
		"another diff line":         {"+new", "+newer"},
		"a diff line left out":      {"-old\n", ""},
		"another numstat":           {"3\t3\t", "4\t3\t"},
		"the grep found something":  {"exit code 1", "exit code 0"},
		"the gate exits 1":          {smwGate + "`, exit code 0", smwGate + "`, exit code 1"},
		"the gate without vet":      {"harness-gate: PASS vet (1s)\n", ""},
		"Forge's build failed":      {"Passed. Its", "Failed. Its"},
		"no Forge build result":     {"#### Forge's build result on C", "#### Build"},
		"no suite record":           {"#### Suite run", "#### Suite"},
		"another suite command":     {"-count=1", "-count=2"},
		"the record of another C":   {"HEAD: c", "HEAD: d"},
		"the record of other bytes": {"_test.go: " + smwBlob, "_test.go: " + strings.Repeat("0", 40)},
		"no tests to run":           {"\t1.0s\n", "\t1.0s [no tests to run]\n"},
		"another package":           {smwPkg + "\t", smwPkg + "2\t"},
		"a test missing":            {pass, ""},
		"a test passing twice":      {pass, pass + pass},
		"a test only in a subtest":  {pass, "    " + pass},
		"a skipped subtest":         {pass, pass + "    --- SKIP: TestMcrB/x (0.00s)\n"},
		"a failed subtest":          {pass, pass + "    --- FAIL: TestMcrB/x (0.00s)\n"},
		"a failed package":          {"PASS\nok", "FAIL\nok"},
		"a panic":                   {"PASS\nok", "panic: x\nok"},
		"the suite exits 1":         {"\nexit: 0\n", "\nexit: 1\n"},
		"output after the exit":     {"\nexit: 0\n", "\nexit: 0\nmore\n"},
		"fence never closed":        {"exit: 0\n````\n", "exit: 0\n```\n"},
	} {
		if !strings.Contains(good, swap[0]) {
			t.Fatalf("%s: the case changes nothing", name)
		}
		if judge(strings.Replace(good, swap[0], swap[1], 1)) == nil {
			t.Errorf("%s: read as proof", name)
		}
	}
	if judge(good+"\n"+good) == nil {
		t.Error("the block twice: read as proof")
	}
}

func TestSmwADiffThatChangesMoreThanTheWaitIsRefused(t *testing.T) {
	call := "\t\tf, err := run(\"git\", \"fetch\")\n"
	good := "@@ -1,3 +1,3 @@\n-// tried again.\n+// so git waits, and\n+// it is tried again.\n-" + call +
		"+" + strings.Replace(call, `"fetch"`, `"-c", "`+smwOption+`", "fetch"`, 1) + "-\t\t" + smwSleep + "\n"
	judge := func(d string) error { return errors.Join(smwWaitSwapped(d), smwNothingElse(d)) }
	if err := judge(good); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	for name, d := range map[string]string{
		"the sleep stays":         strings.Replace(good, "-\t\t"+smwSleep, " \t\t"+smwSleep, 1),
		"another sleep":           strings.Replace(good, smwSleep, "time.Sleep(time.Minute)", 1),
		"no option":               strings.Replace(good, `"-c", "`+smwOption+`", `, "", 1),
		"another timeout":         strings.Replace(good, "=5000", "=5", 1),
		"the try count":           good + "-\t\tif try == 3 {\n+\t\tif try == 4 {\n",
		"an assertion deleted":    good + "-\t\tt.Fatal(err)\n",
		"an assertion in comment": good + "-\t\tt.Fatal(err)\n+\t\t// t.Fatal(err)\n",
		"a test added":            good + "+func TestMcrX(t *testing.T) {}\n",
		"the call changed too":    strings.Replace(good, `", "fetch"`, `", "pull"`, 1),
	} {
		if judge(d) == nil {
			t.Errorf("%s: read as the repair", name)
		}
	}
}

func TestSmwAnEditThatDoesNotOnlyNameTheRepairIsRefused(t *testing.T) {
	const r = "abcdef12"
	before := "// Scenario 3\n" + smwAnchor + "\n\nconst x = 1\n"
	line := smwNaming(r)
	after := strings.Replace(before, smwAnchor+"\n", smwAnchor+"\n"+line+"\n", 1)
	diff := func(lines string) string { return "@@ -1,2 +1,3 @@\n" + lines }
	if err := smwOnlyNames(diff("+"+line+"\n"), before, after, r); err != nil {
		t.Fatalf("P-219 (2)'s edit: %v", err)
	}
	for name, c := range map[string][2]string{
		"another commit":   {"+" + smwNaming("0000000") + "\n", strings.Replace(after, r, "0000000", 1)},
		"above the anchor": {"+" + line + "\n", line + "\n" + before},
		"a second line":    {"+" + line + "\n+\n", strings.Replace(after, line+"\n", line+"\n\n", 1)},
		"a line deleted":   {"+" + line + "\n-const x = 1\n", strings.Replace(after, "const x = 1\n", "", 1)},
		"CRLF":             {"+" + line + "\r\n", strings.Replace(after, line, line+"\r", 1)},
	} {
		if smwOnlyNames(diff(c[0]), before, c[1], r) == nil {
			t.Errorf("%s: read as P-219 (2)'s edit", name)
		}
	}
}
