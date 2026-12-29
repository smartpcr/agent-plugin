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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// Stage 22.15 (P-261): the e2e suite of the concurrent ssh child coverage repair on main.
// Scenarios 1 and 2 make P-261 (3)'s runs (c2) and (c3) at the PR head. Scenario 3 reads the
// merged change in git. Scenario 4 reads the PR's block live (P-87 (3)) and holds it to git.
// The command runner, the gh reads and the step trace are Stage 22.1's (mcr), the Windows
// checkout Stage 22.4's (pts), the WSL checkout Stage 22.5's (sab), the run judge osg's.

const (
	ctcName    = "evidence_record_repair_recovery_concurrent_ssh_child_coverage_repair_on_main"
	ctcBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-concurrent-ssh-child-coverage-repair-on-main"
	ctcE2E     = "src/harness/test/e2e/harness-DSH-M5/" + ctcName
	ctcHeading = "## Concurrent child coverage repair (P-261)"

	// The PR is merged, so these are fixed. Scenario 4 holds the head to what gh reports,
	// scenario 3 the squash commit to the head.
	ctcPR     = 1010
	ctcHead   = "bcaa99bd9b4c9a6956508f9ba940fa853fb9775a"
	ctcSquash = "f2c159e612e34ab9e4a2fcf786c05f5df78fb03d"

	ctcFile = "src/harness/internal/world/ssh/conn_test.go"
	ctcTest = "TestThreeConcurrentStreams"
	ctcEmit = "coverage meta-data emit failed"

	ctcRuns     = 100
	ctcCounters = 3*ctcRuns + 1

	// The commands as the plan writes them; the block quotes them in the same words. On
	// Windows the binary is alone.test.exe.
	ctcBuild = "GOWORK=off go -C src/harness test -c -tags= -cover -covermode=set '-coverpkg=./...' -o <out>/alone.test github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	ctcCover = "GOWORK=off GOCOVERDIR=<out>/covdata <out>/alone.test '-test.v' '-test.count=100' '-test.timeout=30m0s' '-test.skip=^TestBudget' '-test.run=^TestThreeConcurrentStreams$' '-test.gocoverdir=<out>/covdata'"
	ctcTests = "GOWORK=off go -C src/harness test -count=1 -timeout 30m ./internal/world/ssh/..."
)

var ctc *mcrSuite

// ---- the judges of a run ----

type ctcCovered struct {
	build, run     mcrRun
	counters, temp int // covcounters.* and tmp.covmeta* files in the run's GOCOVERDIR
}

func (c ctcCovered) passes() error {
	if err := osgPasses(c.run, ctcRuns, ctcTest); err != nil {
		return err
	}
	for _, bad := range []string{"--- FAIL:", ctcEmit} {
		if strings.Contains(c.run.out, bad) {
			return fmt.Errorf("%s prints %q:\n%s", c.run.line, bad, c.run.out)
		}
	}
	return nil
}

func (c ctcCovered) files() error {
	if c.counters != ctcCounters || c.temp != 0 {
		return fmt.Errorf("GOCOVERDIR holds %d covcounters.* and %d tmp.covmeta* files, want %d and 0", c.counters, c.temp, ctcCounters)
	}
	return nil
}

// count reads the names in the run's GOCOVERDIR and prints the figures the block quotes.
func (c *ctcCovered) count(names []string) {
	c.counters, c.temp = ptsCount(names, "covcounters."), ptsCount(names, "tmp.covmeta")
	fmt.Printf("    | run exit %d: %d passes, %d failures, %d %q lines, %d covcounters.*, %d tmp.covmeta*\n", c.run.code,
		osgCount(c.run.out, "--- PASS: "+ctcTest+" ("), strings.Count(c.run.out, "--- FAIL:"), strings.Count(c.run.out, ctcEmit), ctcEmit, c.counters, c.temp)
}

func ctcPackages(r mcrRun) error {
	var oks []string
	for _, m := range osgOK.FindAllStringSubmatch(r.out, -1) {
		oks = append(oks, m[1])
	}
	const ssh = "internal/world/ssh"
	return errors.Join(osgPasses(r, 0), sabSame("the ok lines of the package tests", oks, ssh, ssh+"/helper", ssh+"/install", ssh+"/remoteexec", ssh+"/remotefs"))
}

// ctcSplit is a command line of the plan as its variables and its arguments.
func ctcSplit(line, out, binary string) (env, argv []string) {
	for _, f := range strings.Fields(strings.ReplaceAll(line, "'", "")) {
		f = strings.ReplaceAll(strings.ReplaceAll(f, "<out>/alone.test", binary), "<out>", out)
		if len(argv) == 0 && strings.Contains(f, "=") {
			env = append(env, f)
		} else {
			argv = append(argv, f)
		}
	}
	return env, argv
}

// ---- the change ----

const (
	ctcSends    = "errs <- terminal(ctx, c, w.fake)"
	ctcSendsNow = "errs <- terminal(ctx, c, w.fake, termEnv)"
	ctcOutput   = `out.String() != "echo: ok\r\nbye\r\n"`
)

var ctcCheckRe = regexp.MustCompile(`\bt\.(?:Error|Fatal)f?\(|errs <-`)

func ctcBody(src string) (string, error) {
	s, err := tcrParse(src)
	if err != nil {
		return "", err
	}
	fd, err := s.fn(ctcTest)
	if err != nil {
		return "", err
	}
	return src[s.off(fd.Body.Pos()):s.off(fd.Body.End())], nil
}

func ctcKeeps(base, head string) error {
	var checks [2][]string
	for i, src := range []string{base, head} {
		body, err := ctcBody(src)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(body, "\n") {
			if l = strings.TrimSpace(l); ctcCheckRe.MatchString(l) {
				checks[i] = append(checks[i], l)
			}
		}
	}
	i := slices.Index(checks[0], ctcSends)
	if i < 0 {
		return fmt.Errorf("the test at B has no line %q", ctcSends)
	}
	checks[0][i] = ctcSendsNow
	if lost := tcrLost(checks[0], checks[1]); len(lost) != 0 {
		return fmt.Errorf("of the %d checks at B these are gone or changed:\n%s", len(checks[0]), strings.Join(lost, "\n"))
	}
	fmt.Printf("    | %d checks kept\n", len(checks[0]))
	return nil
}

func ctcWants(src string) error {
	body, err := ctcBody(src)
	if n := strings.Count(body, ctcOutput); err == nil && n != 1 {
		err = fmt.Errorf("the test compares the output with %s %d times, want once", ctcOutput, n)
	}
	return err
}

// ctcOwnDirs takes the repair out of head: what is left must be the file at base, so nothing
// else changed and each check still runs under its conditions.
func ctcOwnDirs(base, head string) error {
	before, rest, found := strings.Cut(head, "// ownCoverDir returns ")
	helper, after, closed := strings.Cut(rest, "\n}\n\n")
	if !found || !closed {
		return errors.New("the file has no helper ownCoverDir")
	}
	for _, part := range []string{"\tdir := t.TempDir()\n", "\n\treturn []string{launcher.CoverDirEnv + \"=\" + dir}"} {
		if strings.Count(helper, part) != 1 {
			return fmt.Errorf("ownCoverDir does not hold %q once:\n%s", part, helper)
		}
	}
	src := before + after
	for _, edit := range [][2]string{
		{"\t\"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher\"\n", ""},
		{"\trunEnv, termEnv := ownCoverDir(t), ownCoverDir(t)\n", ""},
		{`"fake-echo"}, Env: runEnv, `, `"fake-echo"}, `},
		{ctcSendsNow, ctcSends},
		{"fake string, env []string) error {", "fake string) error {"},
		{`"fake-echo"}, Env: env, `, `"fake-echo"}, `},
	} {
		var err error
		if src, err = bslEdit(src, edit[0], edit[1]); err != nil {
			return err
		}
	}
	if src != base {
		return errors.New("without the helper and its uses the file is not the one at B")
	}
	return nil
}

// ---- the block ----

type ctcBlock struct{ c4, base, text string }

var (
	ctcC4Line = regexp.MustCompile("(?m)^- C4 \\(the repair\\): `([0-9a-f]{40})`$")
	ctcBLine  = regexp.MustCompile("(?m)^- B \\(merge base of C4 and `origin/main`\\): `([0-9a-f]{40})`$")
	ctcC3     = regexp.MustCompile("(?ms)^(Windows|WSL), C4 `([0-9a-f]{8})`, exit code (\\d+):\n\n```text\n(.*?)^```$")
	ctcNumber = regexp.MustCompile(`^\d+$`)
)

// ctcParse reads the one block, which ends at the next heading of its own level.
func ctcParse(desc string) (ctcBlock, error) {
	var b ctcBlock
	in, fence, found := false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		if strings.HasPrefix(l, "```") {
			fence = !fence
		} else if !fence && (strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "## ")) {
			if in = l == ctcHeading; in {
				found++
			}
		}
		if in {
			b.text += l + "\n"
		}
	}
	c4, base := ctcC4Line.FindAllStringSubmatch(b.text, -1), ctcBLine.FindAllStringSubmatch(b.text, -1)
	if found != 1 || fence || len(c4) != 1 || len(base) != 1 {
		return b, fmt.Errorf("the PR description has %d %q blocks with %d C4 and %d B lines, want one of each, and an open fence: %t", found, ctcHeading, len(c4), len(base), fence)
	}
	b.c4, b.base = c4[0][1], base[0][1]
	return b, nil
}

func (b ctcBlock) holds(what, part string) error {
	if n := strings.Count(b.text, part); n != 1 {
		return fmt.Errorf("the block holds %s %d times, want once:\n%s", what, n, part)
	}
	return nil
}

func (b ctcBlock) numstat(ran string) error {
	return b.holds("the numstat", "\n`git diff --numstat origin/main..."+b.c4+"`\n\n```text\n"+ran+"```\n")
}

// column is one column of the block's table of coverage runs, by row name.
func (b ctcBlock) column(i int) (map[string]string, error) {
	col := map[string]string{}
	for _, l := range strings.Split(b.text, "\n") {
		if !strings.HasPrefix(l, "|") || strings.HasPrefix(l, "|--") {
			continue
		}
		cells := strings.Split(strings.Trim(l, "|"), "|")
		name := strings.Trim(strings.TrimSpace(cells[0]), "`")
		if _, twice := col[name]; twice || len(cells) != 4 {
			return nil, fmt.Errorf("the table's row %q is there twice or has not four cells", l)
		}
		col[name] = strings.TrimSpace(cells[i])
	}
	return col, nil
}

func (b ctcBlock) before() error {
	err := b.holds("the two coverage commands", "```text\n"+ctcBuild+"\n"+ctcCover+"\n```\n")
	col, err2 := b.column(1)
	if err = errors.Join(err, err2); err != nil {
		return err
	}
	if !strings.HasPrefix(col[""], "(c1)") || col["Host"] != "Windows" || col["Commit"] != "B `"+b.base[:8]+"`" {
		return fmt.Errorf("the first run is %q on %q at %q, want (c1) on Windows at B %s", col[""], col["Host"], col["Commit"], b.base[:8])
	}
	for _, name := range []string{"Build exit code", "Run exit code", "--- PASS:` lines", "--- FAIL:` lines", ctcEmit + "` lines", "covcounters.*` files", "tmp.covmeta*` files"} {
		if !ctcNumber.MatchString(col[name]) {
			return fmt.Errorf("(c1) has %q for %q, want a number", col[name], name)
		}
	}
	return nil
}

func (b ctcBlock) repaired() error {
	for i, host := range []string{"Windows", "WSL"} {
		col, err := b.column(i + 2)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(col[""], "(c2)") {
			return fmt.Errorf("the run on %s is %q, want (c2)", host, col[""])
		}
		for name, want := range map[string]string{
			"Host": host, "Commit": "C4 `" + b.c4[:8] + "`", "Build exit code": "0", "Run exit code": "0",
			"--- PASS:` lines": strconv.Itoa(ctcRuns), "--- FAIL:` lines": "0", ctcEmit + "` lines": "0",
			"covcounters.*` files": strconv.Itoa(ctcCounters), "tmp.covmeta*` files": "0",
		} {
			if col[name] != want {
				return fmt.Errorf("(c2) on %s has %q for %q, want %q", host, col[name], name, want)
			}
		}
	}
	return nil
}

func (b ctcBlock) packages() error {
	err := b.holds("the command of (c3)", "\n### Package tests: (c3)\n\n`"+ctcTests+"`\n")
	var hosts []string
	for _, m := range ctcC3.FindAllStringSubmatch(b.text, -1) {
		hosts = append(hosts, m[1]+" "+m[2])
		code, _ := strconv.Atoi(m[3])
		err = errors.Join(err, ctcPackages(mcrRun{line: "(c3) on " + m[1], code: code, out: m[4]}))
	}
	return errors.Join(err, sabSame("the runs of (c3)", hosts, "Windows "+b.c4[:8], "WSL "+b.c4[:8]))
}

// ---- the steps ----

type ctcWorld struct {
	s *mcrSuite

	dir                string // the Windows checkout
	win, lin           ctcCovered
	wslDir, wslGo, out string // the WSL checkout, its go and its output directory
	tests              mcrRun

	numstat, diff string
	base, head    string // conn_test.go at B and at X

	block    ctcBlock
	ancestor mcrRun
}

// haveHead has the PR's head in this clone: the squash merge leaves it off main.
func (w *ctcWorld) haveHead() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", ctcHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", ctcPR))
	}
	return err
}

func (w *ctcWorld) fetched() error {
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = ctcHead
	return errors.Join(w.haveHead(), (&mcrRepair{s: w.s}).fetched())
}

func (w *ctcWorld) winCheckout() (err error) {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("fail (preflight: service:windows-host): this scenario runs on the Windows lane host, this is %s", runtime.GOOS)
	}
	if err := w.haveHead(); err != nil {
		return err
	}
	if w.dir, err = (&ptsWorld{s: w.s}).checkout(ctcHead); err != nil {
		return err
	}
	v, err := w.s.must(filepath.Join(w.dir, "src", "harness"), "go", "version")
	fmt.Printf("    | %s\n", strings.TrimSpace(v))
	return err
}

func (w *ctcWorld) winCover() error {
	out := w.s.t.TempDir()
	data := filepath.Join(out, "covdata")
	if err := os.Mkdir(data, 0o700); err != nil {
		return err
	}
	run := func(dir, line string) (mcrRun, error) {
		env, argv := ctcSplit(line, out, filepath.Join(out, "alone.test.exe"))
		r, err := w.s.run(dir, env, argv[0], argv[1:]...)
		r.out = strings.ReplaceAll(r.out, "\r\n", "\n")
		return r, err
	}
	var err error
	if w.win.build, err = run(w.dir, ctcBuild); err != nil {
		return err
	}
	if err := ptsZero(w.win.build); err != nil {
		return err
	}
	if w.win.run, err = run(filepath.Join(w.dir, "src", "harness", "internal", "world", "ssh"), ctcCover); err != nil {
		return err
	}
	files, err := os.ReadDir(data)
	if err != nil {
		return err
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name())
	}
	w.win.count(names)
	return nil
}

func (w *ctcWorld) wsl(script string, args ...string) (mcrRun, error) {
	return (&sabWorld{s: w.s}).wsl(script, args...)
}

// wslCheckout is a clean checkout and an output directory, both removed when the suite ends.
func (w *ctcWorld) wslCheckout() error {
	const missing = "fail (preflight: service:linux-wsl): %w"
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		return fmt.Errorf(missing, err)
	}
	if err := w.haveHead(); err != nil {
		return err
	}
	common, err := w.s.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	r, err := w.wsl(sabSetup+"\nout=$(mktemp -d /tmp/ctc.XXXXXX)\nmkdir \"$out/covdata\"\nprintf 'out=%s\\n' \"$out\"\n\"$goroot/bin/go\" version", strings.TrimSpace(common), ctcHead)
	if err != nil {
		return err
	}
	if err := ptsZero(r); err != nil {
		return fmt.Errorf(missing, err)
	}
	for _, l := range ptsLines(r) {
		for prefix, to := range map[string]*string{"dir=": &w.wslDir, "go=": &w.wslGo, "out=": &w.out} {
			if v, ok := strings.CutPrefix(l, prefix); ok {
				*to = v
			}
		}
	}
	if !strings.Contains(w.wslDir, "/.cache/dsh-e2e/sab.") || !strings.HasPrefix(w.out, "/tmp/ctc.") || w.wslGo == "" {
		return fmt.Errorf("the checkout in %s printed no directory:\n%s", dbcDistro, r.out)
	}
	dir, out := w.wslDir, w.out
	w.s.t.Cleanup(func() { _ = exec.Command("wsl.exe", "-d", dbcDistro, "-e", "rm", "-rf", dir, out).Run() })
	fmt.Printf("    | %s\n", strings.Join(ptsLines(r), "\n    | "))
	return nil
}

// there runs a command line of the plan in a directory of the WSL checkout, with no go or
// dsh variable but the ones the line sets.
func (w *ctcWorld) there(dir, line string) (mcrRun, error) {
	return w.wsl(sabBudgetEnv+strings.ReplaceAll(line, "<out>", w.out), w.wslDir+"/r"+dir, "", w.wslGo)
}

func (w *ctcWorld) wslCover() (err error) {
	if w.lin.build, err = w.there("", ctcBuild); err != nil {
		return err
	}
	if err := ptsZero(w.lin.build); err != nil {
		return err
	}
	if w.lin.run, err = w.there("/src/harness/internal/world/ssh", ctcCover); err != nil {
		return err
	}
	ls, err := w.there("", "ls -A <out>/covdata")
	if err != nil {
		return err
	}
	w.lin.count(ptsLines(ls))
	return ptsZero(ls)
}

func (w *ctcWorld) wslTests() (err error) {
	w.tests, err = w.there("", ctcTests)
	fmt.Printf("    | %s\n    | exit %d\n", strings.Join(ptsLines(w.tests), "\n    | "), w.tests.code)
	return err
}

func (w *ctcWorld) merged() error {
	if err := w.fetched(); err != nil {
		return err
	}
	if _, err := w.s.git("merge-base", "--is-ancestor", ctcSquash, "origin/main"); err != nil {
		return err
	}
	_, err := w.s.git("diff", "--quiet", ctcSquash, ctcHead)
	return err
}

func (w *ctcWorld) runDiff() (err error) {
	changed := func(args ...string) (string, error) {
		return w.s.git(append(append([]string{"diff", "--no-ext-diff", "--no-color"}, args...), ctcSquash+"^", ctcSquash, "--", ".", ":(exclude)"+ctcE2E+"*")...)
	}
	if w.numstat, err = changed("--numstat"); err == nil {
		w.diff, err = changed("-U0")
	}
	return err
}

func (w *ctcWorld) readFile() (err error) {
	if w.base, err = w.s.git("show", ctcSquash+"^:"+ctcFile); err == nil {
		w.head, err = w.s.git("show", ctcSquash+":"+ctcFile)
	}
	return err
}

func (w *ctcWorld) onePath() error {
	var paths []string
	for _, l := range strings.Split(strings.TrimSuffix(w.numstat, "\n"), "\n") {
		paths = append(paths, l[strings.LastIndex(l, "\t")+1:])
	}
	return sabSame("the changed paths", paths, ctcFile)
}

// livePR finds the stage's one PR on GitHub and holds the pinned head to it.
func (w *ctcWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", ctcBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != ctcPR || prs[0].HeadRefOid != ctcHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s that the other scenarios check out", ctcBranch, prs, ctcPR, ctcHead)
	}
	w.s.pr = ctcPR
	return w.fetched()
}

func (w *ctcWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	if w.block, err = ctcParse(desc); err != nil {
		return err
	}
	base, err := w.s.git("merge-base", w.block.c4, "origin/main")
	if base = strings.TrimSpace(base); err == nil && base != w.block.base {
		err = fmt.Errorf("the block's B is %s, the merge base of C4 and origin/main %s", w.block.base, base)
	}
	return err
}

func InitializeScenario_evidence_record_repair_recovery_concurrent_ssh_child_coverage_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, ctc.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &ctcWorld{s: ctc}

	step("a clean checkout of this stage's PR head on the Windows lane host", w.winCheckout)
	step("the two coverage commands run on Windows", w.winCover)
	step("a clean checkout of this stage's PR head inside the lane machine's WSL distribution", w.wslCheckout)
	step("the two coverage commands run in WSL", w.wslCover)
	step(`"`+ctcTests+`" runs in WSL`, w.wslTests)
	for _, h := range []struct {
		in, name string
		c        *ctcCovered
	}{{"on Windows", "Windows", &w.win}, {"in WSL", "WSL", &w.lin}} {
		step(h.in+" the build and the run exit 0", func() error { return ptsZero(h.c.build, h.c.run) })
		step("the "+h.name+` output has 100 "--- PASS: TestThreeConcurrentStreams" lines, no "--- FAIL:" line and no "coverage meta-data emit failed"`, func() error { return h.c.passes() })
		step("the "+h.name+` run's GOCOVERDIR holds 301 "covcounters.*" files, three for each run and one of the test program itself, and no "tmp.covmeta*" file`, func() error { return h.c.files() })
	}
	step(`the package tests exit 0 with an "ok" line for each of the five packages`, func() error { return ctcPackages(w.tests) })

	step("this stage's squash commit X, which is on the fetched origin/main and has the tree of the PR head, and its parent B", w.merged)
	step(`"git diff --numstat B X" runs, leaving out this stage's e2e files`, w.runDiff)
	step("conn_test.go is read at B and at X", w.readFile)
	step(`the only path is "`+ctcFile+`"`, w.onePath)
	step(`no added line holds "t.Skip"`, func() error { return bslNoSkip(w.diff) })
	step(`every "t.Error", "t.Errorf", "t.Fatal", "t.Fatalf" and "errs <-" line of TestThreeConcurrentStreams at B is still there at X, save that the one that calls terminal passes one more argument`, func() error { return ctcKeeps(w.base, w.head) })
	step(`the output that the run must give is still exactly "echo: ok\r\nbye\r\n"`, func() error { return errors.Join(ctcWants(w.base), ctcWants(w.head)) })
	step("the run and the terminal each get their own directory, and but for that the file is the one at B", func() error { return ctcOwnDirs(w.base, w.head) })

	step("this stage's PR, read live, whose head X is the one the other scenarios check out, with origin/main fetched", w.livePR)
	step("its Concurrent child coverage repair (P-261) block, which names C4 and its merge base", w.readBlock)
	step(`"git merge-base --is-ancestor <C4> <X>" runs`, func() (err error) {
		w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c4, ctcHead)
		return err
	})
	step(`"git diff --numstat origin/main...<C4>" runs`, func() (err error) {
		w.numstat, err = w.s.git("diff", "--numstat", "origin/main..."+w.block.c4)
		return err
	})
	step("C4 is X or an ancestor of it", func() error { return ptsZero(w.ancestor) })
	step("the numstat equals the one the block quotes", func() error { return w.block.numstat(w.numstat) })
	step("the block quotes the two coverage commands, and (c1) on Windows at the merge base with its exit code and counts, whatever they are", func() error { return w.block.before() })
	step(`it quotes (c2) at C4 with exit code 0, 100 passes, 0 failures, 0 "coverage meta-data emit failed" lines, 301 counter files and no "tmp.covmeta*" file on Windows and in WSL`, func() error { return w.block.repaired() })
	step(`it quotes (c3) at C4 with exit code 0 and an "ok" line for each of the five packages on both`, func() error { return w.block.packages() })
}

func TestE2E_evidence_record_repair_recovery_concurrent_ssh_child_coverage_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(ctcName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	ctc = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                ctcName,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_concurrent_ssh_child_coverage_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_concurrent_ssh_child_coverage_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the concurrent ssh child coverage repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

func TestCtcARunThatShowsTheRaceIsRefused(t *testing.T) {
	const pass = "--- PASS: TestThreeConcurrentStreams (0.95s)\n"
	good := ctcCovered{run: mcrRun{out: strings.Repeat(pass, ctcRuns) + "PASS\n"}, counters: ctcCounters}
	if err := errors.Join(good.passes(), good.files()); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func(*ctcCovered){
		"a run that failed":     func(c *ctcCovered) { c.run.code = 1 },
		"a FAIL line":           func(c *ctcCovered) { c.run.out = sabSwap(c.run.out, "PASS:", "FAIL:") },
		"a pass missing":        func(c *ctcCovered) { c.run.out = sabSwap(c.run.out, pass, "") },
		"an emit line":          func(c *ctcCovered) { c.run.out += "error: " + ctcEmit + ": rename\n" },
		"counters lost":         func(c *ctcCovered) { c.counters -= 2 * ctcRuns },
		"a covmeta left behind": func(c *ctcCovered) { c.temp = 1 },
	} {
		c := good
		if spoil(&c); errors.Join(c.passes(), c.files()) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCtcAWeakenedTestIsRefused(t *testing.T) {
	show := func(rev string) string {
		out, err := exec.Command("git", "show", rev+":./../../../internal/world/ssh/conn_test.go").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	base, head := show(ctcSquash+"^"), show(ctcSquash)
	judge := func(head string) error {
		return errors.Join(ctcKeeps(base, head), ctcWants(head), ctcOwnDirs(base, head))
	}
	if err := judge(head); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		judge func(string) error
		swap  []string
	}{
		"a check gone":           {func(s string) error { return ctcKeeps(base, s) }, []string{"\t\t\tt.Error(err)\n\t\t}\n\t}\n\tif err := c.Close", "\t\t}\n\t}\n\tif err := c.Close"}},
		"a failure not sent":     {func(s string) error { return ctcKeeps(base, s) }, []string{"errs <- herr.Newf(\"test/run\"", "_ = herr.Newf(\"test/run\""}},
		"the output filtered":    {ctcWants, []string{"out.String() != ", "tidy(out.String()) != "}},
		"one directory for both": {func(s string) error { return ctcOwnDirs(base, s) }, []string{"w.fake, termEnv)", "w.fake, runEnv)"}},
		"the gate's directory":   {func(s string) error { return ctcOwnDirs(base, s) }, []string{"dir := t.TempDir()", "dir := gate"}},
		"a check under a guard":  {func(s string) error { return ctcOwnDirs(base, s) }, []string{"if err != nil {\n\t\t\tt.Error(err)\n\t\t}\n\t}\n\tif err := c.Close", "if err != nil && !slow {\n\t\t\tt.Error(err)\n\t\t}\n\t}\n\tif err := c.Close"}},
	} {
		if tc.judge(sabSwap(head, tc.swap...)) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func ctcDraft(c4, base, numstat string) string {
	ok := func(pkg string) string {
		return "ok  \tgithub.com/smartpcr/agent-plugin/src/harness/internal/world/ssh" + pkg + "\t1.0s\n"
	}
	oks := ok("") + ok("/helper") + ok("/install") + ok("/remoteexec") + ok("/remotefs")
	return "## [impl] x\n\n" + ctcHeading + "\n\n- C4 (the repair): `" + c4 + "`\n- B (merge base of C4 and `origin/main`): `" + base + "`\n\n" +
		"`git diff --numstat origin/main..." + c4 + "`\n\n```text\n" + numstat + "```\n\n" +
		"| | (c1) before the repair | (c2) repaired | (c2) repaired |\n|---|---|---|---|\n| Host | Windows | Windows | WSL |\n" +
		"| Commit | B `" + base[:8] + "` | C4 `" + c4[:8] + "` | C4 `" + c4[:8] + "` |\n" +
		"| Build exit code | 0 | 0 | 0 |\n| Run exit code | 1 | 0 | 0 |\n| `--- PASS:` lines | 88 | 100 | 100 |\n" +
		"| `--- FAIL:` lines | 12 | 0 | 0 |\n| `" + ctcEmit + "` lines | 12 | 0 | 0 |\n" +
		"| `covcounters.*` files | 301 | 301 | 301 |\n| `tmp.covmeta*` files | 19 | 0 | 0 |\n\n" +
		"```text\n" + ctcBuild + "\n" + ctcCover + "\n```\n\n### Package tests: (c3)\n\n`" + ctcTests + "`\n\n" +
		"Windows, C4 `" + c4[:8] + "`, exit code 0:\n\n```text\n" + oks + "```\n\nWSL, C4 `" + c4[:8] + "`, exit code 0:\n\n```text\n" + oks + "```\n"
}

func TestCtcABlockThatDoesNotProveTheRepairIsRefused(t *testing.T) {
	const numstat = "43\t4\t" + ctcFile + "\n"
	c4, base := strings.Repeat("c", 40), strings.Repeat("b", 40)
	good := ctcDraft(c4, base, numstat)
	judge := func(desc string) error {
		b, err := ctcParse(desc)
		if err != nil {
			return err
		}
		return errors.Join(b.numstat(numstat), b.before(), b.repaired(), b.packages())
	}
	for name, desc := range map[string]string{
		"the block":           good,
		"a later section":     good + "\n## Filtered e2e command (P-195)\n\n```text\n" + ctcHeading + "\n| x |\n```\n",
		"(c1) without a race": sabSwap(good, "| Run exit code | 1 |", "| Run exit code | 0 |", "| 88 |", "| 100 |"),
	} {
		if err := judge(desc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, swap := range map[string][]string{
		"no block":                      {ctcHeading, "## Repair"},
		"the block twice":               {"## [impl] x\n", good},
		"no C4":                         {"- C4 (the repair): `" + c4 + "`", ""},
		"another numstat":               {"43\t4\t", "44\t4\t"},
		"another count":                 {"'-test.count=100'", "'-test.count=3'"},
		"(c1) without a count":          {"| 88 |", "| |"},
		"(c1) at C4":                    {"| B `" + base[:8], "| C4 `" + c4[:8]},
		"(c2) failed in WSL":            {"| Run exit code | 1 | 0 | 0 |", "| Run exit code | 1 | 0 | 1 |"},
		"(c2) with a pass missing":      {"| 88 | 100 |", "| 88 | 99 |"},
		"(c2) with an emit line":        {ctcEmit + "` lines | 12 | 0 |", ctcEmit + "` lines | 12 | 1 |"},
		"(c2) with a covmeta left":      {"| 19 | 0 | 0 |", "| 19 | 0 | 1 |"},
		"(c2) with counters lost":       {"| 301 | 301 | 301 |", "| 301 | 101 | 301 |"},
		"(c2) at another commit":        {"| C4 `" + c4[:8] + "` |", "| C4 `" + base[:8] + "` |"},
		"(c2) on one host":              {"| Windows | Windows | WSL |", "| Windows | Windows | Windows |"},
		"(c3) failed":                   {"`, exit code 0:", "`, exit code 1:"},
		"(c3) on one host":              {"\nWSL, C4", "\nLinux, C4"},
		"(c3) with a package not there": {"world/ssh/install\t", "world/sshd/install\t"},
	} {
		if judge(sabSwap(good, swap...)) == nil {
			t.Errorf("%s: read as the proof", name)
		}
	}
}
