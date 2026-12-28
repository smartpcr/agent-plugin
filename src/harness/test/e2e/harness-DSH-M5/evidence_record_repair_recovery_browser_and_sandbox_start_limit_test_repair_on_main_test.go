//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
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

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Stage 22.12 (P-257): the e2e suite of the browser and sandbox start limit test repair on
// main. Scenarios 1 to 3 run the plan's commands in a clean worktree of the PR head, two of
// them on overlays. Scenario 4 reads the PR's block live (P-87 (3)) and holds it to git. The
// same judges read a run made here and one the block quotes. The command runner, the gh reads
// and the step trace are Stage 22.1's (mcr), the checkout Stage 22.4's (pts), the overlay
// writer and the assertion reader tcr's.

const (
	bslName    = "evidence_record_repair_recovery_browser_and_sandbox_start_limit_test_repair_on_main"
	bslBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-browser-and-sandbox-start-limit-test-repair-on-main"
	bslE2E     = "src/harness/test/e2e/harness-DSH-M5/" + bslName
	bslHeading = "## Start limit repair (P-257)"

	// The PR is merged, so its head is fixed. Scenario 4 holds it to what gh reports.
	bslPR   = 1001
	bslHead = "e5a415a9c077e33ea5992f6cb9511f619e2f890f"

	bslDeaf    = "src/harness/internal/x/browsercdp/deaf_test.go"
	bslOpen    = "src/harness/internal/x/browsercdp/browsercdp.go"
	bslSandbox = "src/harness/internal/world/sandbox/local/component_windows_test.go"

	bslDeafTest    = "TestDeafBrowserIsStopped"
	bslSandboxTest = "TestComponentGrantsWithDatabaseProvidedAfterLoad"

	bslCmd1    = "GOWORK=off go -C src/harness test -count=3 -v -run '^TestDeafBrowserIsStopped$' ./internal/x/browsercdp"
	bslCmd2    = "GOWORK=off go -C src/harness test -count=3 -v -run '^TestComponentGrantsWithDatabaseProvidedAfterLoad$' ./internal/world/sandbox/local"
	bslCmd3    = "GOWORK=off go -C src/harness test -count=1 ./internal/x/browsercdp ./internal/world/sandbox/local"
	bslCmdLaid = "GOWORK=off go -C src/harness test -overlay <file> -count=1 -v -run '^TestDeafBrowserIsStopped$' ./internal/x/browsercdp"
	bslCmdBare = "GOWORK=off go -C src/harness test -count=1 -v -run '^TestDeafBrowserIsStopped$' ./internal/x/browsercdp"

	bslLimits = "range []time.Duration{5 * time.Second, time.Minute} > "
)

var bsl *mcrSuite

// ---- the judges of a run, made here or quoted ----

var (
	bslError    = regexp.MustCompile(`(?m)^ +\w+\.go:\d+: (.*)$`)
	bslStill    = regexp.MustCompile(`(?m)^ +deaf_test\.go:\d+: process (\d+) of the browser still runs \((\d+)\)$`)
	bslProfiles = regexp.MustCompile(`^profiles left: \[.+\], <nil>$`)
	bslOther    = regexp.MustCompile(`(?m)^\s*--- (?:PASS|SKIP):.*$|^panic:.*$|^.*\[(?:build|setup) failed\]$`)
	bslTook     = regexp.MustCompile(`(?m)^--- PASS: TestDeafBrowserIsStopped \((\d+\.\d+)s\)$`)
)

type bslProc struct {
	pid   int
	start string
}

// bslFails: the browser test ran and failed. It returns the test's error lines.
func bslFails(r mcrRun) (said []string, err error) {
	if other := bslOther.FindString(r.out); r.code != 1 || other != "" || osgCount(r.out, "--- FAIL: "+bslDeafTest+" (") != 1 {
		return nil, fmt.Errorf("%s: exit code %d and the line %q, want 1 and one FAIL line of %s:\n%s", r.line, r.code, other, bslDeafTest, r.out)
	}
	for _, m := range bslError.FindAllStringSubmatch(r.out, -1) {
		said = append(said, m[1])
	}
	return said, nil
}

func bslNeverStarted(r mcrRun) error {
	said, err := bslFails(r)
	if err == nil && (len(said) != 1 || !strings.HasPrefix(said[0], "the browser did not start: ")) {
		err = fmt.Errorf("the test's errors are %q, want one, that the browser did not start", said)
	}
	return err
}

// bslSecondRound: a browser 20 s late passes only in the round of one minute.
func bslSecondRound(r mcrRun) error {
	if err := osgPasses(r, 1, bslDeafTest); err != nil {
		return err
	}
	m := bslTook.FindStringSubmatch(r.out)
	if m == nil {
		return fmt.Errorf("%s prints no time for its pass:\n%s", r.line, r.out)
	}
	if took, err := strconv.ParseFloat(m[1], 64); err != nil || took <= 60 {
		return fmt.Errorf("the late browser passed after %s s, want more than 60: the delay was not there (%v)", m[1], err)
	}
	return nil
}

func bslProcs(out string) (ps []bslProc) {
	for _, m := range bslStill.FindAllStringSubmatch(out, -1) {
		if pid, err := strconv.Atoi(m[1]); err == nil {
			ps = append(ps, bslProc{pid, m[2]})
		}
	}
	return ps
}

// bslCaught: the test named both processes and the profile, and nothing else went wrong.
func bslCaught(r mcrRun) ([]bslProc, error) {
	said, err := bslFails(r)
	if err != nil {
		return nil, err
	}
	ps := bslProcs(r.out)
	profiles := slices.IndexFunc(said, bslProfiles.MatchString)
	if len(said) != 3 || len(ps) != 2 || ps[0].pid == ps[1].pid || profiles < 0 {
		return nil, fmt.Errorf("the test's errors are %q, want two processes that still run and one profile left", said)
	}
	return ps, nil
}

// bslAlive is those of ps that still run: a pid with another start is another process.
func bslAlive(ps []bslProc) (alive []bslProc) {
	for _, p := range ps {
		if subprocess.PidStart(p.pid) == p.start {
			alive = append(alive, p)
		}
	}
	return alive
}

func bslR3(r mcrRun) error {
	var oks []string
	for _, m := range osgOK.FindAllStringSubmatch(r.out, -1) {
		oks = append(oks, m[1])
	}
	return errors.Join(osgPasses(r, 0), sabSame("the ok lines of (r3)", oks, "internal/x/browsercdp", "internal/world/sandbox/local"))
}

// ---- the copies and the sources ----

func bslEdit(src, old, new string) (string, error) {
	if n := strings.Count(src, old); n != 1 {
		return "", fmt.Errorf("the file holds %q %d times, want once", old, n)
	}
	return strings.Replace(src, old, new, 1), nil
}

func bslLate(src string) (string, error) {
	const child = "\t\tchild := exec.Command(os.Args[0])\n"
	return bslEdit(src, child, "\t\ttime.Sleep(20 * time.Second)\n"+child)
}

func bslUnstopped(src string) (string, error) {
	return bslEdit(src, "return nil, errors.Join(browser.Unavailable(cause), p.stop(context.WithoutCancel(ctx), c))\n", "return nil, browser.Unavailable(cause)\n")
}

// bslLimited: the sandbox is mounted once, with both limits of one minute.
func bslLimited(src string) error {
	s, err := tcrParse(src)
	if err != nil {
		return err
	}
	fd, err := s.fn(bslSandboxTest)
	if err != nil {
		return err
	}
	return sabSame("the mounts of the sandbox test", s.calls(fd.Body, regexp.MustCompile(`^root\.Use$`)),
		"root.Use(local.Component, local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute})")
}

// bslAsserts is every assertion of a file with the conditions it runs under, but for the
// loop over the two limits.
func bslAsserts(src string) (all []string, err error) {
	s, err := tcrParse(src)
	if err != nil {
		return nil, err
	}
	for _, d := range s.file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			for _, a := range s.calls(fd.Body, tcrAssertRe) {
				all = append(all, fd.Name.Name+": "+strings.TrimPrefix(a, bslLimits))
			}
		}
	}
	return all, nil
}

func bslKeeps(base, head string) error {
	before, err := bslAsserts(base)
	if err != nil {
		return err
	}
	now, err := bslAsserts(head)
	if err != nil {
		return err
	}
	if lost := tcrLost(before, now); len(before) == 0 || len(lost) != 0 {
		return fmt.Errorf("of the %d assertions of the merge base these are gone or changed:\n%s", len(before), strings.Join(lost, "\n"))
	}
	fmt.Printf("    | %d assertions kept\n", len(before))
	return nil
}

func bslNoSkip(diff string) error {
	for _, l := range strings.Split(diff, "\n") {
		if strings.HasPrefix(l, "+") && strings.Contains(l, "t.Skip") {
			return fmt.Errorf("the stage adds a skip: %s", l)
		}
	}
	return nil
}

// ---- the block ----

const (
	bslPartFiles = "Files changed"
	bslPartProof = "Proof at C2"
	bslPartLate  = "Late browser (r4)"
	bslPartLeft  = "Browser left running (r5)"
)

// bslQuote is one fence of the block: the part it stands in, the last command quoted before
// it, as "(r1) `...`", and the line that introduces it.
type bslQuote struct{ part, cmd, intro, out string }

type bslBlock struct {
	c2, text string
	quotes   []bslQuote
}

var (
	bslC2Line = regexp.MustCompile("(?m)^- C2 \\(proved commit\\): `([0-9a-f]{40})`$")
	bslCmdAt  = regexp.MustCompile("^(?:\\(r[1-5]\\) )?`[^`]+`")
	bslRow    = regexp.MustCompile(`(?m)^\| \((r[1-5])\)([^|]*?) \| (Windows|WSL)[^|]* \| (\d+) \| (\d+) \|$`)
)

// bslParse reads the one block, which ends at the next heading of its own level.
func bslParse(desc string) (bslBlock, error) {
	var b bslBlock
	var at bslQuote
	in, fence, found := false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		switch {
		case strings.HasPrefix(l, "```"):
			if fence = !fence; fence && in {
				b.quotes = append(b.quotes, at)
			}
		case fence:
			if in {
				b.quotes[len(b.quotes)-1].out += l + "\n"
			}
		case strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "## "):
			if in = l == bslHeading; in {
				found++
				at = bslQuote{}
			}
		case !in:
		default:
			b.text += l + "\n"
			if part, ok := strings.CutPrefix(l, "### "); ok {
				// The command stays: (r5) is "the same command" as (r4).
				at.part, at.intro = part, ""
			} else if strings.TrimSpace(l) != "" {
				at.intro = l
				if cmd := bslCmdAt.FindString(l); cmd != "" {
					at.cmd = cmd
				}
			}
		}
	}
	if found != 1 || fence {
		return b, fmt.Errorf("the PR description has %d %q blocks, want one, and an open fence: %t", found, bslHeading, fence)
	}
	m := bslC2Line.FindAllStringSubmatch(b.text, -1)
	if len(m) != 1 {
		return b, fmt.Errorf("the block names C2 %d times, want one full hash", len(m))
	}
	b.c2 = m[0][1]
	return b, nil
}

// quoted is the one fence of a part under cmd whose introduction matches intro, and the exit
// code its group gives.
func (b bslBlock) quoted(part, cmd, intro string) (mcrRun, error) {
	re := regexp.MustCompile("^" + intro)
	r, n := mcrRun{line: cmd, code: -1}, 0
	for _, q := range b.quotes {
		m := re.FindStringSubmatch(q.intro)
		if q.part != part || q.cmd != cmd || m == nil {
			continue
		}
		n++
		r.out = strings.TrimSuffix(q.out, "\n")
		if len(m) > 1 {
			r.code, _ = strconv.Atoi(m[1])
		}
	}
	if n != 1 {
		return r, fmt.Errorf("the part %q quotes %s under %q %d times, want once", part, cmd, intro, n)
	}
	return r, nil
}

func (b bslBlock) numstat(ran string) error {
	cmd := "`git diff --numstat origin/main..." + b.c2 + "`"
	q, err := b.quoted(bslPartFiles, cmd, regexp.QuoteMeta(cmd)+"$")
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSuffix(ran, "\n"), "\n")
	var paths []string
	for _, l := range lines {
		paths = append(paths, l[strings.LastIndex(l, "\t")+1:])
	}
	return errors.Join(sabSame("the changed paths", paths, bslSandbox, bslDeaf),
		sabSame("the block's numstat lines", strings.Split(q.out, "\n"), lines...))
}

func (b bslBlock) proof() error {
	browser := func(r mcrRun) error { return osgPasses(r, 3, bslDeafTest) }
	sandbox := func(r mcrRun) error { return osgPasses(r, 3, bslSandboxTest) }
	var errs []error
	for _, p := range []struct {
		id, cmd, host string
		judge         func(mcrRun) error
	}{{"r1", bslCmd1, "Windows", browser}, {"r1", bslCmd1, "WSL", browser}, {"r2", bslCmd2, "Windows", sandbox},
		{"r3", bslCmd3, "Windows", bslR3}, {"r3", bslCmd3, "WSL", bslR3}} {
		r, err := b.quoted(bslPartProof, "("+p.id+") `"+p.cmd+"`", p.host+`, exit code (\d+):$`)
		if err == nil {
			err = p.judge(r)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("(%s) on %s: %w", p.id, p.host, err))
		}
	}
	return errors.Join(errs...)
}

func (b bslBlock) late(base string) error {
	if !strings.Contains(b.text, "`"+bslCmdLaid+"`, on Windows. Each overlay replaces `deaf_test.go` with a copy that has `time.Sleep(20 * time.Second)` directly before `child := exec.Command(os.Args[0])`.") {
		return errors.New("the block does not say that (r4) ran on Windows with the late browser")
	}
	before, err1 := b.quoted(bslPartLate, "`"+bslCmdLaid+"`", "Copy of the merge base's file \\(`"+base+"`\\), exit code (\\d+):$")
	now, err2 := b.quoted(bslPartLate, "`"+bslCmdLaid+"`", `Copy of C2's file, exit code (\d+)\b`)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	return errors.Join(bslNeverStarted(before), bslSecondRound(now))
}

func (b bslBlock) left() error {
	r, err1 := b.quoted(bslPartLeft, "`"+bslCmdLaid+"`", "The same command on Windows\\. The overlay replaces `browsercdp\\.go` with a copy in which `Open`'s error return is `browser\\.Unavailable\\(cause\\)` alone, without `p\\.stop`\\. Exit code (\\d+),")
	answers, err2 := b.quoted(bslPartLeft, "`"+bslCmdLaid+"`", `Cleanup, checked by pid and printed start after the command had returned\.`)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	ps, err := bslCaught(r)
	if err != nil {
		return err
	}
	said := strings.Split(answers.out, "\n")
	if len(said) != len(ps) {
		return fmt.Errorf("the block has the cleanup answers %q, want one for each of %v", said, ps)
	}
	for i, p := range ps {
		of := fmt.Sprintf("cleanup %d (%s): ", p.pid, p.start)
		if said[i] != of+"gone" && said[i] != of+"another process" {
			return fmt.Errorf("the cleanup answer is %q, want %q and gone or another process", said[i], of)
		}
	}
	return nil
}

// agrees: the table and the quotes give one result, and no run is told of another commit.
func (b bslBlock) agrees(base string) error {
	var rows []string
	for _, m := range bslRow.FindAllStringSubmatch(b.text, -1) {
		rows = append(rows, strings.Join(m[1:], "|"))
	}
	err := sabSame("the rows of the block's table", rows, "r1||Windows|0|0", "r1||WSL|0|0", "r2||Windows|0|0", "r3||Windows|0|0", "r3||WSL|0|0",
		"r4|, merge base's file|Windows|1|1", "r4|, C2's file|Windows|0|0", "r5||Windows|1|1")
	for _, h := range osgHash.FindAllString(b.text, -1) {
		if h != b.c2 && h != base {
			err = errors.Join(err, fmt.Errorf("the block names the commit %s, which is neither C2 nor the merge base", h))
		}
	}
	// The numstat, five runs of (r1) to (r3), two of (r4), and (r5) with its answers.
	if len(b.quotes) != 10 {
		err = errors.Join(err, fmt.Errorf("the block has %d quotes, want the 10 this suite reads", len(b.quotes)))
	}
	return err
}

// ---- the steps ----

type bslWorld struct {
	s         *mcrSuite
	pts       *ptsWorld
	dir, base string // the checkout of the head, and its merge base with origin/main

	overlays   [2]string // the merge base's copy and the head's, or browsercdp.go's alone
	runs       [2]mcrRun
	alive      []bslProc
	bare, r2   mcrRun
	sandboxSrc string

	block    bslBlock
	ancestor mcrRun
	numstat  string
}

// haveHead has the PR's head in this clone: the squash merge leaves it off main.
func (w *bslWorld) haveHead() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", bslHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", bslPR))
	}
	return err
}

func (w *bslWorld) checkout() (err error) {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("fail (preflight: service:windows-host): this scenario runs on the Windows lane host, this is %s", runtime.GOOS)
	}
	if err := w.haveHead(); err != nil {
		return err
	}
	if w.dir, err = w.pts.checkout(bslHead); err != nil {
		return err
	}
	v, err := w.s.must(filepath.Join(w.dir, "src", "harness"), "go", "version")
	fmt.Printf("    | %s\n", strings.TrimSpace(v))
	return err
}

// fetched fetches origin/main and takes the merge base from it.
func (w *bslWorld) fetched() error {
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = bslHead
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	out, err := w.s.git("merge-base", "origin/main", bslHead)
	w.base = strings.TrimSpace(out)
	return err
}

// overlay writes the overlay of path in the checkout: the file at rev with one edit.
// tcrOverlay fails when go does not read it.
func (w *bslWorld) overlay(rev, path string, edit func(string) (string, error)) (string, error) {
	src, err := w.s.git("show", rev+":"+path)
	if err != nil {
		return "", err
	}
	if src, err = edit(src); err != nil {
		return "", err
	}
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return "", err
	}
	return tcrOverlay(filepath.Join(w.dir, "src", "harness"), "./internal/x/browsercdp", filepath.Join(w.dir, filepath.FromSlash(path)), src, tmp)
}

func (w *bslWorld) lateCopies() error {
	if err := w.fetched(); err != nil {
		return err
	}
	for i, rev := range []string{w.base, bslHead} {
		var err error
		if w.overlays[i], err = w.overlay(rev, bslDeaf, bslLate); err != nil {
			return fmt.Errorf("the copy of %s: %w", rev, err)
		}
	}
	return nil
}

func (w *bslWorld) runLate() (err error) {
	for i := range w.overlays {
		if w.runs[i], err = w.pts.run(w.dir, bslCmdLaid, w.overlays[i]); err != nil {
			return err
		}
	}
	return nil
}

// runUnstopped looks at both processes as soon as go has returned, whatever the run printed,
// so that none outlives a run this suite refuses.
func (w *bslWorld) runUnstopped() error {
	r, err := w.pts.run(w.dir, bslCmdLaid, w.overlays[0])
	w.runs[0], w.alive = r, bslAlive(bslProcs(r.out))
	for _, p := range w.alive {
		w.s.t.Cleanup(func() {
			if _, err := subprocess.KillPid(p.pid, p.start); err != nil {
				w.s.t.Errorf("stop process %d (%s): %v", p.pid, p.start, err)
			}
		})
	}
	return err
}

func (w *bslWorld) noneAlive() error {
	ps, err := bslCaught(w.runs[0])
	if err != nil {
		return err
	}
	if len(w.alive) != 0 {
		return fmt.Errorf("the test's cleanup left %v running", w.alive)
	}
	fmt.Printf("    | not running: %v\n", ps)
	return nil
}

// livePR finds the stage's one PR on GitHub and holds the pinned head to it.
func (w *bslWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", bslBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != bslPR || prs[0].HeadRefOid != bslHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s that the other scenarios check out", bslBranch, prs, bslPR, bslHead)
	}
	w.s.pr = bslPR
	return errors.Join(w.haveHead(), w.fetched())
}

func (w *bslWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	w.block, err = bslParse(desc)
	fmt.Printf("    | C2 %s, merge base %s\n", w.block.c2, w.base)
	return err
}

func (w *bslWorld) runAncestor() (err error) {
	w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c2, bslHead)
	return err
}

func (w *bslWorld) runNumstat() (err error) {
	w.numstat, err = w.s.git("diff", "--numstat", "origin/main..."+bslHead, "--", ".", ":(exclude)"+bslE2E+"*")
	return err
}

func (w *bslWorld) noSkip() error {
	diff, err := w.s.git("diff", "--no-ext-diff", "--no-color", "-U0", "origin/main..."+bslHead, "--", ".", ":(exclude)"+bslE2E+"*")
	if err != nil {
		return err
	}
	return bslNoSkip(diff)
}

func (w *bslWorld) assertsKept() error {
	for _, path := range []string{bslDeaf, bslSandbox} {
		base, err1 := w.s.git("show", w.base+":"+path)
		head, err2 := w.s.git("show", bslHead+":"+path)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		if err := bslKeeps(base, head); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

func InitializeScenario_evidence_record_repair_recovery_browser_and_sandbox_start_limit_test_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, bsl.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &bslWorld{s: bsl, pts: &ptsWorld{s: bsl}}

	step("a clean checkout of this stage's PR head on the Windows lane host", w.checkout)

	step(`outside it a copy of deaf_test.go at the merge base with origin/main and one at the head, each with "time.Sleep(20 * time.Second)" directly before "child := exec.Command(os.Args[0])" and its own overlay file`, w.lateCopies)
	step("the browser test runs once with each copy", w.runLate)
	step(`the merge base's copy exits 1 with "the browser did not start" as its one error`, func() error { return bslNeverStarted(w.runs[0]) })
	step(`the head's copy exits 0 with "--- PASS: TestDeafBrowserIsStopped", after more than a minute and so in its second round`, func() error { return bslSecondRound(w.runs[1]) })

	step(`outside it a copy of browsercdp.go in which Open's error return is "browser.Unavailable(cause)" alone, without p.stop, and its overlay file`, func() (err error) {
		w.overlays[0], err = w.overlay(bslHead, bslOpen, bslUnstopped)
		return err
	})
	step("the browser test runs with that copy, and what still runs once it has returned is stopped by its pid and start when the suite ends", w.runUnstopped)
	step(`the same command runs without "-overlay"`, func() (err error) {
		w.bare, err = w.pts.run(w.dir, bslCmdBare, "")
		return err
	})
	step(`the run with the copy exits 1 with two lines "process <pid> of the browser still runs (<start>)", one "profiles left" line and no other error`, func() error {
		_, err := bslCaught(w.runs[0])
		return err
	})
	step("once it had returned, neither pid had its printed start", w.noneAlive)
	step(`the run without "-overlay" exits 0 with "--- PASS: TestDeafBrowserIsStopped"`, func() error { return osgPasses(w.bare, 1, bslDeafTest) })

	step("(r2) runs there", func() (err error) {
		w.r2, err = w.pts.run(w.dir, bslCmd2, "")
		return err
	})
	step("component_windows_test.go is read there", func() error {
		b, err := os.ReadFile(filepath.Join(w.dir, filepath.FromSlash(bslSandbox)))
		w.sandboxSrc = string(b)
		return err
	})
	step(`(r2) exits 0 with three "--- PASS: TestComponentGrantsWithDatabaseProvidedAfterLoad" lines and no "--- SKIP:"`, func() error { return osgPasses(w.r2, 3, bslSandboxTest) })
	step(`the test passes "local.Config" with "ProbeTimeout: time.Minute" and "LaunchTimeout: time.Minute"`, func() error { return bslLimited(w.sandboxSrc) })

	step("this stage's PR, read live, whose head X is the one the other scenarios check out, with origin/main fetched", w.livePR)
	step("its Start limit repair (P-257) block, which names C2", w.readBlock)
	step(`"git merge-base --is-ancestor <C2> <X>" runs`, w.runAncestor)
	step(`"git diff --numstat origin/main...<X>" runs, leaving out this stage's e2e files`, w.runNumstat)
	step("C2 is X or an ancestor of it", func() error { return ptsZero(w.ancestor) })
	step("the only paths are deaf_test.go of browsercdp and component_windows_test.go of the sandbox, and the numstat equals the one the block quotes for C2", func() error { return w.block.numstat(w.numstat) })
	step(`no added line holds "t.Skip"`, w.noSkip)
	step("every assertion of both files at the merge base is still there, under the same conditions", w.assertsKept)
	step("the block quotes (r1) and (r3) with exit code 0 on Windows and in WSL, and (r2) with exit code 0 on Windows", func() error { return w.block.proof() })
	step(`it quotes (r4): the merge base's copy with exit code 1 and "the browser did not start", C2's copy with exit code 0 and a pass`, func() error { return w.block.late(w.base) })
	step(`it quotes (r5) with exit code 1, two "still runs" lines and one "profiles left" line, and for each of the two processes a cleanup answer that is not "left"`, func() error { return w.block.left() })
	step("its table gives the same eight exit codes, and it names no commit but C2 and the merge base", func() error { return w.block.agrees(w.base) })
}

func TestE2E_evidence_record_repair_recovery_browser_and_sandbox_start_limit_test_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(bslName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	bsl = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                bslName,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_browser_and_sandbox_start_limit_test_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_browser_and_sandbox_start_limit_test_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the browser and sandbox start limit repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

const (
	bslDraftLate = "    deaf_test.go:80: the browser did not start: open pids: no file\n--- FAIL: TestDeafBrowserIsStopped (11.07s)\nFAIL\n"
	bslDraftLeft = "    deaf_test.go:93: process 130300 of the browser still runs (1798476341222812600)\n" +
		"    deaf_test.go:93: process 50664 of the browser still runs (1798476341288098100)\n" +
		"    deaf_test.go:97: profiles left: [d p-x/], <nil>\n--- FAIL: TestDeafBrowserIsStopped (11.04s)\nFAIL\n"
	bslDraftSlow = "--- PASS: TestDeafBrowserIsStopped (77.07s)\nPASS\n"
)

func TestBslARunThatDidNotShowItsCaseIsRefused(t *testing.T) {
	caught := func(r mcrRun) error { _, err := bslCaught(r); return err }
	for name, tc := range map[string]struct {
		judge func(mcrRun) error
		good  mcrRun
		bad   map[string]mcrRun
	}{
		"late at the merge base": {bslNeverStarted, mcrRun{code: 1, out: bslDraftLate}, map[string]mcrRun{
			"passed":        {out: bslDraftSlow},
			"did not build": {code: 1, out: "FAIL\tx [build failed]\nFAIL\n"},
			"another error": {code: 1, out: sabSwap(bslDraftLate, "the browser did not start", "open")},
			"a second one":  {code: 1, out: "    deaf_test.go:71: close\n" + bslDraftLate},
			"panicked":      {code: 1, out: bslDraftLate + "panic: x\n"},
		}},
		"late at the head": {bslSecondRound, mcrRun{out: bslDraftSlow}, map[string]mcrRun{
			"never late": {out: sabSwap(bslDraftSlow, "77.07s", "11.05s")},
			"skipped":    {out: sabSwap(bslDraftSlow, "PASS:", "SKIP:")},
			"failed":     {code: 1, out: bslDraftLate},
			"no test":    {out: "ok  \tx\t0.1s [no tests to run]\n"},
		}},
		"left running": {caught, mcrRun{code: 1, out: bslDraftLeft}, map[string]mcrRun{
			"exit code 0":        {out: bslDraftLeft},
			"one process":        {code: 1, out: sabSwap(bslDraftLeft, "    deaf_test.go:93: process 50664 of the browser still runs (1798476341288098100)\n", "")},
			"one process twice":  {code: 1, out: sabSwap(bslDraftLeft, "50664", "130300")},
			"no profile left":    {code: 1, out: sabSwap(bslDraftLeft, "[d p-x/], <nil>", "[], open: denied")},
			"a cleanup that err": {code: 1, out: sabSwap(bslDraftLeft, "--- FAIL", "    deaf_test.go:71: still running\n--- FAIL")},
		}},
	} {
		if err := tc.judge(tc.good); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for bad, r := range tc.bad {
			if tc.judge(r) == nil {
				t.Errorf("%s, %s: accepted", name, bad)
			}
		}
	}
}

func TestBslOnlyThePrintedProcessCountsAsLeft(t *testing.T) {
	self := bslProc{os.Getpid(), subprocess.PidStart(os.Getpid())}
	if self.start == "" {
		t.Fatal("this process has no start identity")
	}
	if got := bslAlive([]bslProc{self, {self.pid, self.start + "0"}}); !slices.Equal(got, []bslProc{self}) {
		t.Errorf("alive = %v, want %v alone", got, self)
	}
}

func TestBslAWeakenedTestIsRefused(t *testing.T) {
	const (
		check  = "if _, err := p.Open(); err == nil {\n\t\tt.Fatalf(\"open\")\n\t}\n"
		pids   = "\tif err != nil {\n\t\tt.Fatalf(\"the browser did not start: %v\", err)\n\t}\n"
		base   = "package x\n\nfunc TestX(t *testing.T) {\n\t" + check + pids + "}\n"
		looped = "package x\n\nfunc TestX(t *testing.T) {\n\tfor _, limit := range []time.Duration{5 * time.Second, time.Minute} {\n\t" + check + "\t}\n" + pids + "}\n"
	)
	if err := bslKeeps(base, looped); err != nil {
		t.Fatal(err)
	}
	for name, head := range map[string]string{
		"an assertion gone":           sabSwap(looped, pids, ""),
		"a weaker condition":          sabSwap(looped, "err == nil", "err == nil && slow"),
		"an assertion under a guard":  sabSwap(looped, pids, "\tif slow {\n"+pids+"\t}\n"),
		"an assertion that only logs": sabSwap(looped, "t.Fatalf(\"open\")", "t.Logf(\"open\")"),
	} {
		if bslKeeps(base, head) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if bslNoSkip("+++ b/x_test.go\n+\tt.Skipf(\"slow\")\n") == nil {
		t.Error("an added skip is accepted")
	}

	const mount = "package x\n\nfunc " + bslSandboxTest + "(t *testing.T) {\n\tf, err := root.Use(local.Component, local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute})\n}\n"
	if err := bslLimited(mount); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{
		"the default limits":      sabSwap(mount, "ProbeTimeout: time.Minute, LaunchTimeout: time.Minute", ""),
		"one limit":               sabSwap(mount, ", LaunchTimeout: time.Minute", ""),
		"the limits in a comment": sabSwap(mount, "local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute})", "local.Config{}) // ProbeTimeout: time.Minute, LaunchTimeout: time.Minute"),
	} {
		if bslLimited(src) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

const bslDraftNumstat = "4\t1\t" + bslSandbox + "\n13\t4\t" + bslDeaf + "\n"

func bslDraft(c2, base string) string {
	var s strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&s, format+"\n\n", a...) }
	fence := func(intro, lines string) { p("%s\n\n```text\n%s\n```", intro, strings.TrimSuffix(lines, "\n")) }
	p("## [impl] x\n\n%s\n\n- C2 (proved commit): `%s`", bslHeading, c2)
	fence("### Files changed\n\n`git diff --numstat origin/main..."+c2+"`", bslDraftNumstat)
	p("### Proof at C2\n\n| Run | Host | Exit code | Required |\n|---|---|---|---|\n| (r1) | Windows | 0 | 0 |\n| (r1) | WSL | 0 | 0 |\n" +
		"| (r2) | Windows (built only there) | 0 | 0 |\n| (r3) | Windows | 0 | 0 |\n| (r3) | WSL | 0 | 0 |\n" +
		"| (r4), merge base's file | Windows | 1 | 1 |\n| (r4), C2's file | Windows | 0 | 0 |\n| (r5) | Windows | 1 | 1 |")
	passes := func(test string) string { return strings.Repeat("--- PASS: "+test+" (1.50s)\n", 3) + "PASS\n" }
	const ok = "ok  \tgithub.com/smartpcr/agent-plugin/src/harness/"
	p("(r1) `%s`", bslCmd1)
	fence("Windows, exit code 0:", passes(bslDeafTest))
	fence("WSL, exit code 0:", passes(bslDeafTest))
	p("(r2) `%s`", bslCmd2)
	fence("Windows, exit code 0:", passes(bslSandboxTest))
	p("(r3) `%s`", bslCmd3)
	for _, host := range []string{"Windows", "WSL"} {
		fence(host+", exit code 0:", ok+"internal/x/browsercdp\t1.0s\n"+ok+"internal/world/sandbox/local\t1.0s\n")
	}
	p("### Late browser (r4)\n\n`%s`, on Windows. Each overlay replaces `deaf_test.go` with a copy that has `time.Sleep(20 * time.Second)` directly before `child := exec.Command(os.Args[0])`.", bslCmdLaid)
	fence("Copy of the merge base's file (`"+base+"`), exit code 1:", bslDraftLate)
	fence("Copy of C2's file, exit code 0; the second round found the pids:", bslDraftSlow)
	fence("### Browser left running (r5)\n\nThe same command on Windows. The overlay replaces `browsercdp.go` with a copy in which `Open`'s error return is `browser.Unavailable(cause)` alone, without `p.stop`. Exit code 1, so it is caught:", bslDraftLeft)
	fence("Cleanup, checked by pid and printed start after the command had returned. Both were gone:", "cleanup 130300 (1798476341222812600): gone\ncleanup 50664 (1798476341288098100): another process\n")
	return s.String()
}

func TestBslABlockThatDoesNotProveTheRepairIsRefused(t *testing.T) {
	c2, base := strings.Repeat("c", 40), strings.Repeat("b", 40)
	good := bslDraft(c2, base)
	judge := func(desc string) error {
		b, err := bslParse(desc)
		if err != nil {
			return err
		}
		return errors.Join(b.numstat(bslDraftNumstat), b.proof(), b.late(base), b.left(), b.agrees(base))
	}
	for name, desc := range map[string]string{
		"the block":       good,
		"a later section": good + "## Filtered e2e command (P-195)\n\n```text\n" + bslHeading + "\n" + strings.Repeat("e", 40) + "\nexit: 1\n```\n",
	} {
		if err := judge(desc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, swap := range map[string][]string{
		"no block":                      {bslHeading, "## Repair"},
		"the block twice":               {"## [impl] x\n", good},
		"no C2":                         {"- C2 (proved commit): `" + c2 + "`", ""},
		"another numstat":               {"13\t4\t", "14\t4\t"},
		"the numstat of another commit": {"origin/main..." + c2, "origin/main..." + base},
		"no run in WSL":                 {"WSL, exit code 0:", "On WSL:"},
		"a failed run":                  {"Windows, exit code 0:", "Windows, exit code 1:"},
		"a pass missing":                {"--- PASS: TestDeafBrowserIsStopped (1.50s)\n", ""},
		"a skipped sandbox test":        {"--- PASS: " + bslSandboxTest, "--- SKIP: " + bslSandboxTest},
		"a package missing from (r3)":   {"src/harness/internal/world/sandbox/local\t1.0s", "src/harness/internal/world/sandbox\t1.0s"},
		"another command":               {"(r1) `GOWORK=off go -C src/harness test -count=3", "(r1) `GOWORK=off go -C src/harness test -count=1"},
		"(r4) without the delay":        {"time.Sleep(20 * time.Second)", "time.Sleep(time.Second)"},
		"(r4) of another merge base":    {"merge base's file (`" + base, "merge base's file (`" + c2},
		"a merge base that passed":      {"(`" + base + "`), exit code 1:", "(`" + base + "`), exit code 0:"},
		"C2's copy never late":          {"(77.07s)", "(11.07s)"},
		"(r5) with the stop":            {"alone, without `p.stop`", "and `p.stop`"},
		"(r5) not caught":               {"Exit code 1, so", "Exit code 0, so"},
		"a process left":                {"(1798476341222812600): gone", "(1798476341222812600): left"},
		"an answer for another process": {"cleanup 50664 (1798476341288098100)", "cleanup 50664 (1798476341288098101)"},
		"one answer":                    {"cleanup 130300 (1798476341222812600): gone\n", ""},
		"a table that disagrees":        {"| (r5) | Windows | 1 | 1 |", "| (r5) | Windows | 0 | 1 |"},
		"a commit nobody explains":      {"### Proof at C2\n", "### Proof at C2\n\nAlso run at `" + strings.Repeat("e", 40) + "`.\n"},
		"a quote nobody reads":          {"### Late browser (r4)\n", "```text\n--- FAIL: TestX (1.0s)\n```\n\n### Late browser (r4)\n"},
	} {
		if judge(sabSwap(good, swap...)) == nil {
			t.Errorf("%s: read as the proof", name)
		}
	}
	b, err := bslParse(good)
	if err != nil {
		t.Fatal(err)
	}
	extra := bslDraftNumstat + "1\t1\t" + bslOpen + "\n"
	b.quotes[0].out = extra
	if b.numstat(extra) == nil {
		t.Error("a change of browsercdp.go is accepted")
	}
}
