//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

// Stage 22.11 (P-254): the e2e suite of the OAR stub spawn and ralph guide repair on main.
// Scenarios 1 and 2 run the plan's commands in a clean worktree of the PR head. Scenario 3
// reads the PR's block live (P-87 (3)) and holds it to git. The same judges read a run made
// here and one the block quotes. The command runner, the gh reads and the step trace are
// Stage 22.1's (mcr), the checkout and the runner of a quoted go command Stage 22.4's (pts),
// the overlay writer tcr's.

const (
	osgName    = "evidence_record_repair_recovery_oar_stub_spawn_and_ralph_guide_repair_on_main"
	osgBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-oar-stub-spawn-and-ralph-guide-repair-on-main"
	osgE2E     = "src/harness/test/e2e/harness-DSH-M5/" + osgName
	osgHeading = "## Spawn and guide repair (P-254)"

	// The PR is merged, so its head is fixed. Scenario 3 holds it to what gh reports.
	osgPR   = 996
	osgHead = "003df0afbd8e5b874fe7a0147fb83164ccf8fe05"

	osgSametree = "src/harness/internal/world/subprocess/sametree"
	osgStub     = "src/harness/internal/testkit/oarstub/oarstub.go"
	osgGuide    = "src/harness/internal/x/featureguide/"
	osgMsg      = "src/harness/internal/ui/msg/"

	osgCmd1    = "GOWORK=off go -C src/harness test -count=1 -v -run '^(TestNoSpawnOutsideSubprocess|TestSpawns)$' ./internal/archtest"
	osgCmd2    = "GOWORK=off go -C src/harness test -count=3 -v -run '^TestNoProcessOutlivesARun$' ./internal/x/oar"
	osgCmd3    = "GOWORK=off go -C src/harness test -count=1 -v -run '^TestCatalogueAndBody$' ./internal/x/featureguide"
	osgCmd4    = "GOWORK=off go -C src/harness test -count=1 -cover ./internal/world/subprocess/sametree"
	osgCmd5    = "GOWORK=off go -C src/harness test -count=1 -timeout 30m ./internal/archtest ./internal/testkit/oarstub ./internal/x/oar ./internal/x/featureguide ./internal/ui/msg ./internal/ui/settings ./internal/world/subprocess/... ./tools/catalog"
	osgCmdNeg  = "GOWORK=off go -C src/harness test -count=1 -v -run '^TestNoProcessOutlivesARun$' ./internal/x/oar"
	osgCmdMsg  = "GOWORK=off go -C src/harness test -count=1 -v ./internal/ui/msg"
	osgRefuses = "GOWORK=off go -C src/harness test -overlay <file> -count=1 -v -run '^TestReexecRefuses$' ./internal/world/subprocess/sametree"
)

var (
	osg *mcrSuite

	osgCases = []string{"failed_open", "cancel_while_opening", "cancel_in_the_turn", "deadline", "approval_request"}
	osgPkgs5 = []string{"internal/archtest", "internal/testkit/oarstub", "internal/ui/msg", "internal/ui/settings",
		"internal/world/subprocess", "internal/world/subprocess/sametree", "internal/world/subprocess/subprocesstest",
		"internal/x/featureguide", "internal/x/oar", "tools/catalog"}
	osgAllowed = []string{osgStub, osgMsg + "msg.go", osgMsg + "optional.go", osgMsg + "catalogue/en.json", osgMsg + "catalogue/zh.json",
		osgGuide + "featureguide_test.go", osgGuide + "testdata/skill/optional-features.en.golden", osgGuide + "testdata/skill/optional-features.zh.golden"}
)

// ---- the judges of a run, made here or quoted ----

var (
	osgCover    = regexp.MustCompile(`(?m)^ok\s+\S+/internal/world/subprocess/sametree\s.*coverage: (\d+\.\d)% of statements$`)
	osgOK       = regexp.MustCompile(`(?m)^ok\s+github\.com/smartpcr/agent-plugin/src/harness/(\S+)\s`)
	osgBad      = regexp.MustCompile(`(?m)^\s*--- (?:FAIL|SKIP):.*$|^FAIL\b.*$|^panic:.*$`)
	osgCaseRun  = regexp.MustCompile(`^=== RUN   TestNoProcessOutlivesARun/(\S+)$`)
	osgSurvivor = regexp.MustCompile(`^ +oar_test\.go:\d+: the end was reported with the bridge (\d+) or the native agent (\d+) still there$`)
	osgError    = regexp.MustCompile(`\w+\.go:\d+:|^panic:|test timed out|--- SKIP:|\[(?:build|setup) failed\]`)
)

// osgCount counts the lines of out that start with prefix, their indentation included.
func osgCount(out, prefix string) int { return strings.Count("\n"+out, "\n"+prefix) }

// osgPasses: the run exits 0 without a failure or a skip, with n PASS lines of each test.
func osgPasses(r mcrRun, n int, tests ...string) error {
	if bad := osgBad.FindString(r.out); r.code != 0 || bad != "" {
		return fmt.Errorf("%s: exit code %d and the line %q, want 0 without a failure or a skip:\n%s", r.line, r.code, bad, r.out)
	}
	for _, t := range tests {
		prefix := "--- PASS: " + t + " ("
		if strings.Contains(t, "/") {
			prefix = "    " + prefix
		}
		if got := osgCount(r.out, prefix); got != n {
			return fmt.Errorf("%s prints %q %d times, want %d", r.line, prefix, got, n)
		}
	}
	return nil
}

func osgR1(r mcrRun) error { return osgPasses(r, 1, "TestNoSpawnOutsideSubprocess", "TestSpawns") }

func osgR2(r mcrRun) error {
	var tests []string
	for _, c := range osgCases {
		tests = append(tests, "TestNoProcessOutlivesARun/"+c)
	}
	return osgPasses(r, 3, tests...)
}

func osgR3(r mcrRun) error { return osgPasses(r, 1, "TestCatalogueAndBody") }

// osgR4 reads the figure too: go test -cover exits 0 below the floor.
func osgR4(r mcrRun) error {
	m := osgCover.FindAllStringSubmatch(r.out, -1)
	if len(m) != 1 {
		return fmt.Errorf("%s prints %d coverage figures, want one:\n%s", r.line, len(m), r.out)
	}
	figure, err := strconv.ParseFloat(m[0][1], 64)
	if err == nil && figure < 85 {
		err = fmt.Errorf("the coverage is %s%%, want at least 85.0%%", m[0][1])
	}
	return errors.Join(err, osgPasses(r, 0))
}

func osgR5(r mcrRun) error {
	var oks []string
	for _, m := range osgOK.FindAllStringSubmatch(r.out, -1) {
		oks = append(oks, m[1])
	}
	slices.Sort(oks)
	return errors.Join(osgPasses(r, 0), sabSame("the ok lines of (r5)", oks, osgPkgs5...))
}

// osgProofs are the commands of *Proof on C*, by their ids.
var osgProofs = []struct {
	id, cmd string
	judge   func(mcrRun) error
}{{"r1", osgCmd1, osgR1}, {"r2", osgCmd2, osgR2}, {"r3", osgCmd3, osgR3}, {"r4", osgCmd4, osgR4}, {"r5", osgCmd5, osgR5}}

// osgShowsSurvivor is P-254 (3) *Negative run* for the run itself. It returns the agents.
func osgShowsSurvivor(r mcrRun) (agents []string, err error) {
	if r.code != 1 {
		return nil, fmt.Errorf("the negative run has exit code %d, want 1", r.code)
	}
	said, in := map[string]int{}, ""
	for _, l := range strings.Split(r.out, "\n") {
		if m := osgCaseRun.FindStringSubmatch(l); m != nil {
			in = m[1]
		} else if m := osgSurvivor.FindStringSubmatch(l); m != nil {
			if m[2] == "0" {
				return nil, fmt.Errorf("case %s started no agent: %s", in, l)
			}
			said[in]++
			agents = append(agents, m[2])
		} else if osgError.MatchString(l) {
			return nil, fmt.Errorf("the negative run has another error line: %s", l)
		}
	}
	for _, c := range osgCases {
		if n := osgCount(r.out, "    --- FAIL: TestNoProcessOutlivesARun/"+c+" ("); n != 1 || said[c] != 1 {
			return nil, fmt.Errorf("case %s has %d FAIL lines and %d survivor messages, want one of each", c, n, said[c])
		}
	}
	if len(agents) != len(osgCases) {
		return nil, fmt.Errorf("the negative run has %d survivor messages, want %d", len(agents), len(osgCases))
	}
	return agents, nil
}

// osgOwnSessions: ps prints one line for each agent, which leads its own session, and no
// line for anything else, such as a bridge.
func osgOwnSessions(agents []string, ps string) error {
	var want, got []string
	for _, a := range agents {
		want = append(want, a+" "+a+" oar.test")
	}
	for _, l := range strings.Split(ps, "\n") {
		f := strings.Fields(l)
		if len(f) != 3 {
			return fmt.Errorf("the ps output has the line %q, want a pid, a session and the test binary", l)
		}
		got = append(got, f[0]+" "+f[1]+" "+f[2][strings.LastIndex(f[2], "/")+1:])
	}
	return sabSame("the ps lines", got, want...)
}

// ---- the guide ----

type osgRow struct {
	rows        int
	title, desc string
}

func osgReadGolden(golden string) (osgRow, error) {
	var ids []string
	var r osgRow
	at := -1
	for _, l := range strings.Split(golden, "\n") {
		if !strings.HasPrefix(l, "- x.") {
			continue
		}
		id, _, _ := strings.Cut(l[len("- "):], " ")
		if text, ok := strings.CutPrefix(l, "- x.ralph (off): "); ok {
			if at >= 0 {
				return r, errors.New("the golden has two x.ralph lines")
			}
			at = len(ids)
			r.title, r.desc, _ = strings.Cut(text, ". ")
		}
		ids = append(ids, id)
	}
	r.rows = len(ids)
	if at < 1 || at+1 >= len(ids) || ids[at-1] != "x.hooks" || ids[at+1] != "x.reasoning-translation" {
		return r, fmt.Errorf("the golden's rows are %q, want one x.ralph (off) between x.hooks and x.reasoning-translation", ids)
	}
	if r.title == "" || r.title == "x.ralph" || strings.TrimSpace(r.desc) == "" {
		return r, fmt.Errorf("x.ralph has the title %q and the description %q", r.title, r.desc)
	}
	return r, nil
}

var (
	osgWantList = regexp.MustCompile(`(?m)^\tfor _, want := range \[\]string\{(.*)\} \{$`)
	osgWantRows = regexp.MustCompile(`(?m)^\tif len\(rows\) != (\d+) \{$`)
)

func osgWants(src string, rows ...int) error {
	list, count := osgWantList.FindAllStringSubmatch(src, -1), osgWantRows.FindAllStringSubmatch(src, -1)
	if len(list) != 1 || len(count) != 1 {
		return fmt.Errorf("featureguide_test.go has %d lists of wanted texts and %d row counts, want one of each", len(list), len(count))
	}
	if !slices.Contains(strings.Split(list[0][1], ", "), `"x.ralph (off)"`) {
		return fmt.Errorf("the list does not hold x.ralph (off): %s", list[0][1])
	}
	for _, n := range rows {
		if count[0][1] != strconv.Itoa(n) {
			return fmt.Errorf("the test wants %s rows, a golden has %d", count[0][1], n)
		}
	}
	return nil
}

// ---- the block ----

const (
	osgPartDue      = "What was due"
	osgPartB        = "Baseline at B"
	osgPartFiles    = "Files changed"
	osgPartC        = "Proof at C"
	osgPartNeg      = "Negative run"
	osgPartReplaced = "Replaced commits"
)

type osgQuote struct {
	part, id, host, at string
	old                string // the replaced commit whose entry holds the quotation
	mcrRun
}

type osgBlock struct {
	b, c   string
	parts  map[string]string // the text of each ### part, "" for what stands before the first
	quotes []osgQuote
}

var (
	osgBLine    = regexp.MustCompile("(?m)^- B \\(baseline\\): `([0-9a-f]{40})`$")
	osgCLine    = regexp.MustCompile("(?m)^- C \\(proved commit\\): `([0-9a-f]{40})`$")
	osgCmdLine  = regexp.MustCompile("^(?:\\((r[1-5])\\) )?`((?:GOWORK=off go|git diff --numstat) [^`]+)`(?:: exit code (\\d+)(?:\\..*)?)?$")
	osgHostLine = regexp.MustCompile("^(Windows|WSL), `([0-9a-f]{7,40})`, exit code (\\d+):$")
	osgPsLine   = regexp.MustCompile("^Right after the run, before anything was stopped, `(ps -o pid=,sid=,args= -p <a>)` for each agent printed:$")
	osgHash     = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	osgReplaced = regexp.MustCompile("^- `([0-9a-f]{40})`: replaced by `([0-9a-f]{40})`(\\W.*)?$")
	osgNegRan   = regexp.MustCompile(`(?m)^\s*--- (?:PASS|FAIL|SKIP): TestNoProcessOutlivesARun\b|^panic:`)
	osgNoProof  = regexp.MustCompile(`(?i)\bno command failed\b[^.]*\bno proof (?:was run|ran) on it\b`)
	osgFinding  = regexp.MustCompile(`(?i)\breview\b[^.]*? found (?:that )?\S*[^\s.](?: \S*[^\s.]){3,}`)
	osgFile     = regexp.MustCompile("`([\\w./-]+\\.(?:go|json|golden))`")
	osgNonZero  = regexp.MustCompile(`exit code [1-9]`)
)

// osgParse reads the one block, which ends at the next heading of its own level, and each
// command it introduces with the fence that follows.
func osgParse(desc string) (osgBlock, error) {
	b := osgBlock{parts: map[string]string{}}
	var last osgQuote
	var intro *osgQuote
	part, old, in, fence, found := "", "", false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		if !fence && (strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "## ")) {
			if in = l == osgHeading; in {
				found++
				part = ""
			}
			continue
		}
		if !in {
			if strings.HasPrefix(l, "```") {
				fence = !fence
			}
			continue
		}
		if name, ok := strings.CutPrefix(l, "### "); ok && !fence {
			if _, twice := b.parts[name]; twice {
				return b, fmt.Errorf("the block has the part %q twice", name)
			}
			part, old, intro, last = name, "", nil, osgQuote{}
			b.parts[part] = ""
			continue
		}
		b.parts[part] += l + "\n"
		switch {
		case strings.HasPrefix(l, "```"):
			if fence = !fence; !fence && intro != nil {
				intro.out = strings.TrimSuffix(intro.out, "\n")
				b.quotes, intro = append(b.quotes, *intro), nil
			}
		case fence:
			if intro != nil {
				intro.out += l + "\n"
			}
		case strings.TrimSpace(l) == "":
		default:
			intro = nil
			if m := osgReplaced.FindStringSubmatch(l); m != nil {
				old, last = m[1], osgQuote{}
			} else if m := osgCmdLine.FindStringSubmatch(l); m != nil {
				last = osgQuote{part: part, old: old, id: m[1], mcrRun: mcrRun{line: m[2], code: -1}}
				if m[3] != "" || m[1] == "" {
					q := last
					if m[3] != "" {
						q.code, _ = strconv.Atoi(m[3])
					}
					intro = &q
				}
			} else if m := osgHostLine.FindStringSubmatch(l); m != nil {
				q := last
				q.host, q.at = m[1], m[2]
				q.code, _ = strconv.Atoi(m[3])
				intro = &q
			} else if m := osgPsLine.FindStringSubmatch(l); m != nil {
				intro = &osgQuote{part: part, mcrRun: mcrRun{line: m[1]}}
			}
		}
	}
	if found != 1 || fence {
		return b, fmt.Errorf("the PR description has %d %q blocks, want one, and an open fence: %t", found, osgHeading, fence)
	}
	bs, cs := osgBLine.FindAllStringSubmatch(b.parts[""], -1), osgCLine.FindAllStringSubmatch(b.parts[""], -1)
	if len(bs) != 1 || len(cs) != 1 {
		return b, fmt.Errorf("the block names B %d times and C %d times, want one full hash of each", len(bs), len(cs))
	}
	b.b, b.c = bs[0][1], cs[0][1]
	return b, nil
}

// quoted is the one quotation of a command in a part, on a host when the part has two.
func (b osgBlock) quoted(part, id, cmd, host string) (mcrRun, error) {
	var got []osgQuote
	for _, q := range b.quotes {
		if q.part == part && q.id == id && q.line == cmd && q.host == host {
			got = append(got, q)
		}
	}
	if len(got) != 1 {
		return mcrRun{}, fmt.Errorf("the part %q quotes %s%q on %q %d times, want once", part, id, cmd, host, len(got))
	}
	if host != "" && !strings.HasPrefix(b.c, got[0].at) {
		return mcrRun{}, fmt.Errorf("%s on %s ran at %s, C is %s", id, host, got[0].at, b.c)
	}
	return got[0].mcrRun, nil
}

// due holds the block to the case this PR is: both repairs due, neither on main.
func (b osgBlock) due() error {
	var bullets []string
	for _, l := range strings.Split(b.parts[osgPartDue], "\n") {
		if head, _, ok := strings.Cut(strings.TrimPrefix(l, "- **"), "**"); ok && strings.HasPrefix(l, "- **") {
			bullets = append(bullets, head)
		}
	}
	if !strings.Contains(b.parts[osgPartDue], "- **Already on `main`:** neither part.") {
		bullets = append(bullets, "main held a part")
	}
	return sabSame("the parts the block calls due", bullets, "The spawn repair.", "One guide row, `x.ralph`.", "Already on `main`:")
}

func (b osgBlock) baseline() error {
	if !strings.Contains(b.parts[osgPartB], "clean detached worktree of `"+b.b+"`") {
		return fmt.Errorf("the baseline does not say that it ran in a clean detached worktree of B")
	}
	r1, err1 := b.quoted(osgPartB, "r1", osgCmd1, "")
	r3, err3 := b.quoted(osgPartB, "r3", osgCmd3, "")
	if err := errors.Join(err1, err3); err != nil {
		return err
	}
	var findings, rows, untitled []string
	for _, l := range strings.Split(r1.out, "\n") {
		if _, f, ok := strings.Cut(l, "archtest_test.go:"); ok {
			_, f, _ = strings.Cut(f, ": ")
			path, rule, _ := strings.Cut(f, " ")
			file, _, _ := strings.Cut(path, ":")
			findings = append(findings, file+" "+rule)
		}
	}
	for _, l := range strings.Split(r3.out, "\n") {
		if id, ok := strings.CutPrefix(l, "+- "); ok {
			rows = append(rows, id)
		}
		if _, f, ok := strings.Cut(l, "featureguide_test.go:"); ok && strings.Contains(f, "has no catalogue title or description") {
			_, f, _ = strings.Cut(f, ": ")
			f, _, _ = strings.Cut(f, " has no")
			untitled = append(untitled, f)
		}
	}
	slices.Sort(untitled)
	var errs []error
	for _, r := range []struct {
		run  mcrRun
		test string
	}{{r1, "TestNoSpawnOutsideSubprocess"}, {r3, "TestCatalogueAndBody"}} {
		if r.run.code != 1 || osgCount(r.run.out, "--- FAIL: "+r.test+" (") != 1 {
			errs = append(errs, fmt.Errorf("%s at B has exit code %d, want 1 and one FAIL line of %s", r.run.line, r.run.code, r.test))
		}
	}
	return errors.Join(append(errs,
		sabSame("the findings of (r1) at B", findings, "internal/testkit/oarstub/oarstub.go os.StartProcess starts a program outside internal/world/subprocess"),
		sabSame("the rows (r3) shows as added at B", slices.Compact(rows), "x.ralph (off): x.ralph"),
		sabSame("the rows without a title at B", slices.Compact(untitled), "en: x.ralph", "zh: x.ralph"))...)
}

func osgMayChange(path string) bool {
	return strings.HasPrefix(path, osgSametree+"/") || slices.Contains(osgAllowed, path)
}

func (b osgBlock) numstat(ran string) error {
	q, err := b.quoted(osgPartFiles, "", "git diff --numstat origin/main..."+b.c, "")
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSuffix(ran, "\n"), "\n")
	if err := sabSame("the block's numstat lines", strings.Split(q.out, "\n"), lines...); err != nil {
		return err
	}
	sametree := 0
	for _, l := range lines {
		path := l[strings.LastIndex(l, "\t")+1:]
		if strings.HasPrefix(path, osgSametree+"/") {
			sametree++
		}
		if !osgMayChange(path) {
			return fmt.Errorf("the stage changed %q, which P-254 (2) does not allow", path)
		}
	}
	if sametree == 0 {
		return errors.New("the block calls the spawn repair due, and the stage changed no file of sametree")
	}
	return nil
}

func (b osgBlock) proof() error {
	var errs []error
	if bad := osgNonZero.FindString(b.parts[osgPartC]); bad != "" {
		errs = append(errs, fmt.Errorf("the proof at C holds %q", bad))
	}
	for _, host := range []string{"Windows", "WSL"} {
		for _, c := range osgProofs {
			r, err := b.quoted(osgPartC, c.id, c.cmd, host)
			if err == nil {
				err = c.judge(r)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("(%s) on %s: %w", c.id, host, err))
			}
		}
	}
	return errors.Join(errs...)
}

// negative: the run was C with one edit, the child's own session, and shows the survivor.
func (b osgBlock) negative() (agents []string, err error) {
	text := b.parts[osgPartNeg]
	if !strings.Contains(text, "It ran in WSL, on the checkout of C") {
		return nil, errors.New("the block does not say that the negative run was made in WSL on C")
	}
	var edit []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "+\t") || strings.HasPrefix(l, "-\t") {
			edit = append(edit, l)
		}
	}
	const start = "\tp, err := os.StartProcess(exe, []string{exe}, &os.ProcAttr{Env: env, Files: []*os.File{nil, nil, nil}"
	if err := sabSame("the lines the negative run's edit changes", edit,
		"+\t\"syscall\"", "-"+start+"})", "+"+start+", Sys: &syscall.SysProcAttr{Setsid: true}})"); err != nil {
		return nil, err
	}
	r, err := b.quoted(osgPartNeg, "", osgCmdNeg, "")
	if err != nil {
		return nil, err
	}
	return osgShowsSurvivor(r)
}

func (b osgBlock) sessions() error {
	agents, err := b.negative()
	if err != nil {
		return err
	}
	if !strings.Contains(b.parts[osgPartNeg], "`ps -o pid= -p <p>` printed nothing for each of the five bridges.") {
		return errors.New("the block does not say that ps printed nothing for each bridge")
	}
	ps, err := b.quoted(osgPartNeg, "", "ps -o pid=,sid=,args= -p <a>", "")
	if err != nil {
		return err
	}
	return osgOwnSessions(agents, ps.out)
}

// osgFailedAt is why P-254 (3) replaces a commit: a command that failed at it, with its host
// and error lines, an (r4) figure below the floor, or a negative run on it that printed
// something else than the survivor.
func osgFailedAt(q osgQuote) error {
	if q.id == "" && q.line == osgCmdNeg {
		// A build error is one of the copy: the run is then made again on the same C.
		if q.code < 0 || !osgNegRan.MatchString(q.out) {
			return errors.New("the negative run is quoted without its exit code or without what its test printed")
		}
		if _, err := osgShowsSurvivor(q.mcrRun); err == nil {
			return errors.New("the negative run shows the survivor, so it is no failure")
		}
		return nil
	}
	for _, p := range osgProofs {
		if q.id != p.id || q.line != p.cmd {
			continue
		}
		if q.host == "" || !strings.HasPrefix(q.old, q.at) {
			return fmt.Errorf("(%s) names the host %q and the commit %q, want a run at %s", q.id, q.host, q.at, q.old)
		}
		if q.code > 0 && (osgBad.MatchString(q.out) || osgError.MatchString(q.out)) {
			return nil
		}
		if m := osgCover.FindAllStringSubmatch(q.out, -1); q.id == "r4" && q.code == 0 && len(m) == 1 {
			if figure, err := strconv.ParseFloat(m[0][1], 64); err == nil && figure < 85 {
				return nil
			}
		}
		return fmt.Errorf("(%s) on %s has exit code %d and shows no failure:\n%s", q.id, q.host, q.code, q.out)
	}
	return fmt.Errorf("%q is no command of P-254 (3)", q.line)
}

type osgEntry struct{ old, new, says string }

// noProof: the entry is one by P-255, for a commit that a review had replaced before any
// proof ran on it.
func (e osgEntry) noProof() bool { return osgNoProof.MatchString(e.says) }

func (b osgBlock) entries() (es []osgEntry) {
	for _, l := range strings.Split(b.parts[osgPartReplaced], "\n") {
		if m := osgReplaced.FindStringSubmatch(l); m != nil {
			es = append(es, osgEntry{m[1], m[2], m[3]})
		}
	}
	return es
}

// replaced: every commit beside B and C is marked as replaced, by C in the end, with the
// failure that replaced it or as one by P-255, which reviewed judges.
func (b osgBlock) replaced() error {
	next := map[string]string{}
	for _, e := range b.entries() {
		if next[e.old] != "" {
			return fmt.Errorf("%s has two entries", e.old)
		}
		next[e.old] = e.new
	}
	for _, e := range b.entries() {
		last := e.new
		for range next {
			if last != b.c {
				last = next[last]
			}
		}
		if last != b.c {
			return fmt.Errorf("%s is replaced by %s, which leads to no C", e.old, e.new)
		}
		failed, why := e.noProof(), []error{fmt.Errorf("%s is marked as replaced without a reason: P-254 (3) wants its failed command, its low (r4) figure or what its negative run printed, and P-255 the statement that no proof was run on it", e.old)}
		for _, q := range b.quotes {
			if q.old != e.old {
				continue
			}
			if e.noProof() {
				return fmt.Errorf("the entry of %s says that no proof was run on it and quotes %s", e.old, q.line)
			}
			err := osgFailedAt(q)
			failed, why = failed || err == nil, append(why, err)
		}
		if !failed {
			return errors.Join(why...)
		}
	}
	for part, text := range b.parts {
		for _, h := range osgHash.FindAllString(text, -1) {
			if next[h] == "" && h != b.b && h != b.c {
				return fmt.Errorf("the part %q names %s, which is not marked as replaced", part, h)
			}
		}
	}
	return nil
}

// osgReplacedInGit is what git printed for one entry by P-255.
type osgReplacedInGit struct{ ancestor, files mcrRun }

// reviewed holds each entry by P-255 to its (2) and (3): the finding, the changed file, and
// what git shows of both commits.
func (b osgBlock) reviewed(git map[string]osgReplacedInGit) error {
	for _, e := range b.entries() {
		if !e.noProof() {
			continue
		}
		g, ok := git[e.old]
		if !ok {
			return fmt.Errorf("git was not asked about %s", e.old)
		}
		if err := ptsZero(g.ancestor, g.files); err != nil {
			return err
		}
		if !osgFinding.MatchString(e.says) {
			return fmt.Errorf("the entry of %s does not name what the review found", e.old)
		}
		changed := strings.Fields(g.files.out)
		for _, f := range changed {
			if !osgMayChange(f) {
				return fmt.Errorf("%s changes %q after %s, which P-254 (2) does not allow", e.new, f, e.old)
			}
		}
		named := osgFile.FindAllStringSubmatch(e.says, -1)
		if len(named) == 0 {
			return fmt.Errorf("the entry of %s names no changed file", e.old)
		}
		for _, m := range named {
			if !slices.ContainsFunc(changed, func(f string) bool { return f == m[1] || path.Base(f) == m[1] }) {
				return fmt.Errorf("the entry of %s names %q, git shows as changed %q", e.old, m[1], changed)
			}
		}
	}
	return nil
}

// ---- the steps ----

// osgOverlays is one change of Reexec each: the refusal it breaks, and how.
var osgOverlays = map[string][3]string{
	"outside a test binary, pid 1":         {"outside_a_test_binary", "\t\treturn 0, errors.New(", "\t\treturn 1, errors.New("},
	"outside a test binary, no error":      {"outside_a_test_binary", "\t\treturn 0, errors.New(\"sametree: only a test binary may start itself again\")\n", "\t\t_ = errors.New(\"\")\n\t\treturn 0, nil\n"},
	"a start the system refuses, pid 1":    {"a_start_the_system_refuses", "\t\treturn 0, err\n\t}\n\treturn p.Pid, nil", "\t\treturn 1, err\n\t}\n\treturn p.Pid, nil"},
	"a start the system refuses, no error": {"a_start_the_system_refuses", "\t\treturn 0, err\n\t}\n\treturn p.Pid, nil", "\t\treturn 0, nil\n\t}\n\treturn p.Pid, nil"},
}

// osgRefuted: the run failed for the changed refusal alone, with the test's own message.
func osgRefuted(r mcrRun, broken string) error {
	want := map[bool]string{true: "FAIL", false: "PASS"}
	for _, c := range []string{"outside_a_test_binary", "a_start_the_system_refuses"} {
		if osgCount(r.out, "    --- "+want[c == broken]+": TestReexecRefuses/"+c+" (") != 1 {
			return fmt.Errorf("the case %s does not %s:\n%s", c, want[c == broken], r.out)
		}
	}
	if r.code != 1 || strings.Count(r.out, "want pid 0 and an error") != 1 {
		return fmt.Errorf("exit code %d, want 1 and one message for the pid and the error:\n%s", r.code, r.out)
	}
	return nil
}

type osgWorld struct {
	s   *mcrSuite
	pts *ptsWorld
	dir string

	r1, r2, r3, r4, msg mcrRun
	overlaid            map[string]mcrRun

	en, zh osgRow
	test   string

	block          osgBlock
	ancestors      []mcrRun
	numstat, rules string
	replaced       map[string]osgReplacedInGit
}

// haveHead has the PR's head in this clone: the squash merge leaves it off main.
func (w *osgWorld) haveHead() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", osgHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", osgPR))
	}
	return err
}

func (w *osgWorld) checkout() (err error) {
	if err := w.haveHead(); err != nil {
		return err
	}
	w.dir, err = w.pts.checkout(osgHead)
	return err
}

func (w *osgWorld) read(path string) (string, error) {
	b, err := os.ReadFile(filepath.Join(w.dir, filepath.FromSlash(path)))
	return strings.ReplaceAll(string(b), "\r\n", "\n"), err
}

func (w *osgWorld) runAll(runs map[string]*mcrRun, order ...string) error {
	for _, cmd := range order {
		r, err := w.pts.run(w.dir, cmd, "")
		if err != nil {
			return err
		}
		*runs[cmd] = r
	}
	return nil
}

func (w *osgWorld) sametreeCommitted() error {
	out, err := w.s.must(w.dir, "git", "ls-tree", "-d", "--name-only", "HEAD", "--", osgSametree)
	if err != nil {
		return err
	}
	return sabSame("the directories", strings.Fields(out), osgSametree)
}

// runOverlays runs the tests of the refusals on each changed Reexec. tcrOverlay fails when
// go does not read the overlay.
func (w *osgWorld) runOverlays() error {
	src, err := w.read(osgSametree + "/sametree.go")
	if err != nil {
		return err
	}
	names := slices.Sorted(maps.Keys(osgOverlays))
	files := make([]string, len(names))
	for i, name := range names {
		o := osgOverlays[name]
		if n := strings.Count(src, o[1]); n != 1 {
			return fmt.Errorf("sametree.go holds %q %d times, want once", o[1], n)
		}
		tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
		if err != nil {
			return err
		}
		files[i], err = tcrOverlay(filepath.Join(w.dir, "src", "harness"), "./internal/world/subprocess/sametree",
			filepath.Join(w.dir, filepath.FromSlash(osgSametree), "sametree.go"), strings.Replace(src, o[1], o[2], 1), tmp)
		if err != nil {
			return err
		}
	}
	runs, errs := make([]mcrRun, len(names)), make([]error, len(names))
	var wg sync.WaitGroup
	for i := range names {
		wg.Go(func() { runs[i], errs[i] = w.pts.run(w.dir, osgRefuses, files[i]) })
	}
	wg.Wait()
	w.overlaid = map[string]mcrRun{}
	for i, name := range names {
		w.overlaid[name] = runs[i]
	}
	return errors.Join(errs...)
}

func (w *osgWorld) overlaysRefuted() error {
	var errs []error
	for name, o := range osgOverlays {
		if err := osgRefuted(w.overlaid[name], o[0]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (w *osgWorld) stubStartsNothing() error {
	src, err := w.read(osgStub)
	if err != nil {
		return err
	}
	for _, call := range []string{"os.StartProcess", "exec.Command"} {
		if strings.Contains(src, call) {
			return fmt.Errorf("%s holds %q", osgStub, call)
		}
	}
	return nil
}

func (w *osgWorld) readGuide() error {
	for lang, row := range map[string]*osgRow{"en": &w.en, "zh": &w.zh} {
		golden, err := w.read(osgGuide + "testdata/skill/optional-features." + lang + ".golden")
		if err != nil {
			return err
		}
		if *row, err = osgReadGolden(golden); err != nil {
			return fmt.Errorf("%s: %w", lang, err)
		}
	}
	src, err := w.read(osgGuide + "featureguide_test.go")
	w.test = src
	return err
}

// livePR finds the stage's one PR on GitHub and holds the pinned head to it.
func (w *osgWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", osgBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != osgPR || prs[0].HeadRefOid != osgHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s that the other scenarios check out", osgBranch, prs, osgPR, osgHead)
	}
	w.s.pr = osgPR
	return w.haveHead()
}

func (w *osgWorld) mainFetched() error {
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = osgHead
	return (&mcrRepair{s: w.s}).fetched()
}

func (w *osgWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	if w.block, err = osgParse(desc); err != nil {
		return err
	}
	fmt.Printf("    | B %s, C %s\n", w.block.b, w.block.c)
	return w.block.due()
}

func (w *osgWorld) runAncestors() error {
	for _, p := range [][2]string{{w.block.b, w.block.c}, {w.block.c, osgHead}} {
		r, err := w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", p[0], p[1])
		if err != nil {
			return err
		}
		w.ancestors = append(w.ancestors, r)
	}
	return nil
}

func (w *osgWorld) runNumstat() (err error) {
	w.numstat, err = w.s.git("diff", "--numstat", "origin/main..."+w.block.c, "--", ".", ":(exclude)"+osgE2E+"*")
	return err
}

func (w *osgWorld) runRules() (err error) {
	w.rules, err = w.s.git("diff", "--no-ext-diff", "--no-color", "origin/main..."+w.block.c, "--", "src/harness/internal/archtest", "src/harness/internal/x/oar")
	return err
}

// askReplaced runs P-255 (3)'s two commands for each entry by it.
func (w *osgWorld) askReplaced() (err error) {
	w.replaced = map[string]osgReplacedInGit{}
	for _, e := range w.block.entries() {
		if !e.noProof() {
			continue
		}
		var g osgReplacedInGit
		if g.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", e.old, e.new); err != nil {
			return err
		}
		if g.files, err = w.s.run(w.s.root, nil, "git", "diff", "--name-only", e.old, e.new); err != nil {
			return err
		}
		w.replaced[e.old] = g
	}
	fmt.Printf("    | %d by P-255\n", len(w.replaced))
	return nil
}

func (w *osgWorld) noRunFile() error {
	out, err := w.s.git("diff", "--name-status", "origin/main..."+osgHead, "--", ":(glob)**/runs/**")
	if err == nil && out != "" {
		err = fmt.Errorf("the PR changes files of runs/:\n%s", out)
	}
	return err
}

func InitializeScenario_evidence_record_repair_recovery_oar_stub_spawn_and_ralph_guide_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, osg.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &osgWorld{s: osg, pts: &ptsWorld{s: osg}}

	step("a clean checkout of this stage's PR head", w.checkout)

	step("its commit holds the directory "+osgSametree+", so (r4) is due", w.sametreeCommitted)
	step("(r1), (r2) and (r4) run there", func() error {
		return w.runAll(map[string]*mcrRun{osgCmd1: &w.r1, osgCmd2: &w.r2, osgCmd4: &w.r4}, osgCmd1, osgCmd2, osgCmd4)
	})
	step("the tests of Reexec's refusals run there on four overlays, each with one refusal that returns pid 1 or no error", w.runOverlays)
	step(`(r1) exits 0 with "--- PASS: TestNoSpawnOutsideSubprocess" and "--- PASS: TestSpawns"`, func() error { return osgR1(w.r1) })
	step(`(r2) exits 0 with three "--- PASS:" lines for each of the five cases and no "--- SKIP:"`, func() error { return osgR2(w.r2) })
	step("(r4) exits 0 with a coverage of at least 85.0%", func() error { return osgR4(w.r4) })
	step("each overlay fails the test of the refusal it changes, for its pid and error, and no other", w.overlaysRefuted)
	step(osgStub+` holds no "os.StartProcess" and no "exec.Command"`, w.stubStartsNothing)

	step(`(r3) and "`+osgCmdMsg+`" run there`, func() error {
		return w.runAll(map[string]*mcrRun{osgCmd3: &w.r3, osgCmdMsg: &w.msg}, osgCmd3, osgCmdMsg)
	})
	step("both optional-features goldens and featureguide_test.go are read there", w.readGuide)
	step(`(r3) exits 0 with "--- PASS: TestCatalogueAndBody"`, func() error { return osgR3(w.r3) })
	step(`the other command exits 0 with "--- PASS: TestEveryKeyHasBothLanguages"`, func() error { return osgPasses(w.msg, 1, "TestEveryKeyHasBothLanguages") })
	// readGuide has refused a golden whose row is not so.
	step(`each golden has one line that starts with "- x.ralph (off): ", between those of x.hooks and x.reasoning-translation, with a title that is not "x.ralph" and a description`, func() error {
		if w.en.title == "" || w.zh.title == "" {
			return errors.New("no golden was read")
		}
		fmt.Printf("    | en: %s. %s\n    | zh: %s. %s\n", w.en.title, w.en.desc, w.zh.title, w.zh.desc)
		return nil
	})
	step("the title and the description differ between the two languages", func() error {
		if w.en.title == w.zh.title || w.en.desc == w.zh.desc {
			return fmt.Errorf("both languages have the same text: %+v and %+v", w.en, w.zh)
		}
		return nil
	})
	step(`featureguide_test.go holds "x.ralph (off)" in its list and wants as many rows as each golden has`, func() error { return osgWants(w.test, w.en.rows, w.zh.rows) })

	step("this stage's PR, read live, whose head is the one the other scenarios check out", w.livePR)
	step("origin/main is fetched", w.mainFetched)
	step("its Spawn and guide repair (P-254) block, which names B and C and calls both repairs due", w.readBlock)
	step(`"git merge-base --is-ancestor" runs for B and C and for C and the PR head`, w.runAncestors)
	step(`"git diff --numstat origin/main...<C>" runs, leaving out this stage's e2e files`, w.runNumstat)
	step(`"git diff origin/main...<C> -- src/harness/internal/archtest src/harness/internal/x/oar" runs`, w.runRules)
	step(`for each C the block records by P-255, "git merge-base --is-ancestor <that C> <its new C>" and "git diff --name-only <that C> <its new C>" run`, w.askReplaced)
	step("the ancestry checks of B and C exit 0", func() error { return ptsZero(w.ancestors...) })
	step("the numstat equals the one the block quotes, and names only the files P-254 (2) allows, those of sametree among them", func() error { return w.block.numstat(w.numstat) })
	step("the last diff prints nothing", func() error {
		if w.rules != "" {
			return fmt.Errorf("the diff prints:\n%s", w.rules)
		}
		return nil
	})
	step("the block quotes (r1) and (r3) at B, each with exit code 1 and the message of the part it calls due", func() error { return w.block.baseline() })
	step("it quotes (r1) to (r5) at C on Windows and in WSL, each passing as P-254 (3) says, (r4) with at least 85.0% on each", func() error { return w.block.proof() })
	step(`its negative run in WSL shows the survivor: exit code 1, and for each of the five cases a "--- FAIL:" line and the survivor message with an agent that is not 0, and no other error line`, func() error {
		_, err := w.block.negative()
		return err
	})
	step("the ps output taken before the agents were stopped has each agent running in a session of its own, and no bridge", func() error { return w.block.sessions() })
	step(`every other C it names is marked "replaced by" its new C with one of four reasons: its failed command with host and error lines, an (r4) figure below 85.0%, what its negative run printed in place of the survivor, or, by P-255, that no command failed because no proof was run on it`, func() error { return w.block.replaced() })
	step("each C recorded by P-255 is an ancestor of its new C, and its entry names the review's finding and a file that git shows as changed between them, with only files the numstat may name", func() error { return w.block.reviewed(w.replaced) })
	step("no runs/ directory changes between origin/main and the PR head", w.noRunFile)
}

func TestE2E_evidence_record_repair_recovery_oar_stub_spawn_and_ralph_guide_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(osgName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	osg = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                osgName,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_oar_stub_spawn_and_ralph_guide_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_oar_stub_spawn_and_ralph_guide_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the OAR stub spawn and ralph guide repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

func TestOsgAGuideThatLacksTheRowIsRefused(t *testing.T) {
	const good = "- x.hooks (off): Hooks. A.\n- x.ralph (off): Loop. Rounds.\n- x.reasoning-translation (off): T. B.\n"
	const test = "\tfor _, want := range []string{\"x.hooks (off)\", \"x.ralph (off)\"} {\n\tif len(rows) != 3 {\n"
	judge := func(golden, src string) error {
		r, err := osgReadGolden(golden)
		return errors.Join(err, osgWants(src, r.rows))
	}
	if err := judge(good, test); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string][2]string{
		"no row":                 {sabSwap(good, "- x.ralph (off): Loop. Rounds.\n", ""), sabSwap(test, "!= 3", "!= 2")},
		"the row twice":          {sabSwap(good, "- x.ralph (off): Loop. Rounds.\n", "- x.ralph (off): Loop. Rounds.\n- x.ralph (off): Loop. Rounds.\n"), sabSwap(test, "!= 3", "!= 4")},
		"the row at the end":     {"- x.hooks (off): H. A.\n- x.reasoning-translation (off): T. B.\n- x.ralph (off): Loop. Rounds.\n", test},
		"the id as the title":    {sabSwap(good, "Loop. Rounds.", "x.ralph. Rounds."), test},
		"no description":         {sabSwap(good, "Loop. Rounds.", "Loop"), test},
		"one row fewer wanted":   {good, sabSwap(test, "!= 3", "!= 2")},
		"the list lacks the row": {good, sabSwap(test, `, "x.ralph (off)"`, "")},
	} {
		if judge(c[0], c[1]) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOsgAnOverlayThatBreaksNothingIsRefused(t *testing.T) {
	good := mcrRun{code: 1, out: "    sametree_test.go:135: Reexec = 1, x; want pid 0 and an error\n--- FAIL: TestReexecRefuses (0.00s)\n" +
		"    --- FAIL: TestReexecRefuses/outside_a_test_binary (0.00s)\n    --- PASS: TestReexecRefuses/a_start_the_system_refuses (0.00s)\n"}
	if err := osgRefuted(good, "outside_a_test_binary"); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]mcrRun{
		"both cases pass": {code: 0, out: strings.ReplaceAll(good.out, "FAIL", "PASS")},
		"both cases fail": {code: 1, out: strings.ReplaceAll(good.out, "PASS", "FAIL")},
		"a failed build":  {code: 1, out: "FAIL\tx [build failed]\n"},
		"another message": {code: 1, out: sabSwap(good.out, "want pid 0 and an error", "x")},
	} {
		if osgRefuted(r, "outside_a_test_binary") == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

const osgDraftNumstat = "3\t9\t" + osgStub + "\n33\t0\t" + osgSametree + "/sametree.go\n"

// osgDraftFailed is what the draft quotes for its replaced commit, dd...
const osgDraftFailed = "(r1) `" + osgCmd1 + "`\n\nWSL, `ddddddddd`, exit code 1:\n\n```text\n--- FAIL: TestSpawns (0.00s)\n```\n"

func osgDraft(b, c, old string) string {
	var s strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&s, format+"\n", a...) }
	fence := func(lines string) { p("\n```text\n%s\n```\n", strings.TrimSuffix(lines, "\n")) }
	p("## [impl] x\n\n%s\n\n- B (baseline): `%s`\n- C (proved commit): `%s`\n", osgHeading, b, c)
	p("### What was due\n\n- **The spawn repair.** x\n- **One guide row, `x.ralph`.** x\n- **Already on `main`:** neither part.\n")
	p("### Baseline at B\n\nWindows, clean detached worktree of `%s`.\n\n(r1) `%s`: exit code 1", b, osgCmd1)
	fence("    archtest_test.go:998: internal/testkit/oarstub/oarstub.go:125:12: os.StartProcess starts a program outside internal/world/subprocess\n--- FAIL: TestNoSpawnOutsideSubprocess (8.90s)\nFAIL")
	p("(r3) `%s`: exit code 1. Both differ.", osgCmd3)
	fence("+- x.ralph (off): x.ralph\n    featureguide_test.go:145: en: x.ralph has no catalogue title or description: {}\n    featureguide_test.go:145: zh: x.ralph has no catalogue title or description: {}\n--- FAIL: TestCatalogueAndBody (0.02s)")
	p("### Files changed\n\n`git diff --numstat origin/main...%s`", c)
	fence(osgDraftNumstat)
	p("### Proof at C\n")
	ok := func(pkg, more string) string {
		return "ok  \tgithub.com/smartpcr/agent-plugin/src/harness/" + pkg + "\t1.0s" + more + "\n"
	}
	var r2, r5 string
	for _, cs := range osgCases {
		r2 += strings.Repeat("    --- PASS: TestNoProcessOutlivesARun/"+cs+" (1.0s)\n", 3)
	}
	for _, pkg := range osgPkgs5 {
		r5 += ok(pkg, "")
	}
	for i, q := range [][2]string{
		{osgCmd1, "--- PASS: TestSpawns (0.00s)\n--- PASS: TestNoSpawnOutsideSubprocess (0.81s)\n"}, {osgCmd2, r2},
		{osgCmd3, "--- PASS: TestCatalogueAndBody (0.09s)\n"}, {osgCmd4, ok("internal/world/subprocess/sametree", "\tcoverage: 88.9% of statements")}, {osgCmd5, r5},
	} {
		p("(r%d) `%s`\n", i+1, q[0])
		for _, host := range []string{"Windows", "WSL"} {
			p("%s, `%s`, exit code 0:", host, c[:9])
			fence(q[1])
		}
	}
	const start = "\tp, err := os.StartProcess(exe, []string{exe}, &os.ProcAttr{Env: env, Files: []*os.File{nil, nil, nil}"
	p("### Negative run\n\nIt ran in WSL, on the checkout of C after (r5), with only this edit:\n\n```diff\n+\t\"syscall\"\n-%s})\n+%s, Sys: &syscall.SysProcAttr{Setsid: true}})\n```\n\n`%s`: exit code 1", start, start, osgCmdNeg)
	var run, fails, ps string
	for i, cs := range osgCases {
		run += fmt.Sprintf("=== RUN   TestNoProcessOutlivesARun/%s\n    oar_test.go:192: the end was reported with the bridge %d or the native agent %d still there\n", cs, 100+i, 200+i)
		fails += "    --- FAIL: TestNoProcessOutlivesARun/" + cs + " (0.2s)\n"
		ps += fmt.Sprintf("%d %d /tmp/b001/oar.test\n", 200+i, 200+i)
	}
	fence(run + fails)
	p("Right after the run, before anything was stopped, `ps -o pid=,sid=,args= -p <a>` for each agent printed:")
	fence(ps)
	p("Each agent runs in its own session. `ps -o pid= -p <p>` printed nothing for each of the five bridges.\n")
	p("### Replaced commits\n\n- `%s`: replaced by `%s`.\n\n%s", old, c, osgDraftFailed)
	return s.String()
}

func TestOsgABlockThatDoesNotProveTheRepairIsRefused(t *testing.T) {
	b, c, old := strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	good := osgDraft(b, c, old)
	git := map[string]osgReplacedInGit{old: {files: mcrRun{out: osgSametree + "/sametree_test.go\n"}}}
	low := "(r4) `" + osgCmd4 + "`\n\nWSL, `ddddddddd`, exit code 0:\n\n```text\nok  \tx/internal/world/subprocess/sametree\t1.0s\tcoverage: 84.9% of statements\n```\n"
	neg := "`" + osgCmdNeg + "`: exit code 0\n\n```text\n--- PASS: TestNoProcessOutlivesARun (1.0s)\n```\n"
	_, survivor, _ := strings.Cut(good, "`"+osgCmdNeg+"`: exit code 1")
	survivor, _, _ = strings.Cut(survivor, "Right after")
	judge := func(desc string) error {
		bl, err := osgParse(desc)
		if err != nil {
			return err
		}
		_, negative := bl.negative()
		return errors.Join(bl.due(), bl.baseline(), bl.numstat(osgDraftNumstat), bl.proof(), negative, bl.sessions(), bl.replaced(), bl.reviewed(git))
	}
	for name, desc := range map[string]string{
		"the block":                              good,
		"a later section":                        good + "\n## Filtered e2e command (P-195)\n\n```text\n" + strings.Repeat("e", 40) + "\nexit code 1\n```\n",
		"a replaced C with a low figure":         sabSwap(good, osgDraftFailed, low),
		"a replaced C whose negative run passed": sabSwap(good, osgDraftFailed, neg),
	} {
		if err := judge(desc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	first := "=== RUN   TestNoProcessOutlivesARun/failed_open\n"
	for name, swap := range map[string][]string{
		"no block":                         {osgHeading, "## Repair"},
		"the block twice":                  {"## [impl] x\n", good},
		"a part main held":                 {"neither part.", "the spawn repair."},
		"a repair not called due":          {"- **The spawn repair.** x\n", ""},
		"another bundle due":               {"- **Already on", "- **One guide row, `x.oar`.** x\n- **Already on"},
		"the baseline on another commit":   {"worktree of `" + b, "worktree of `" + c},
		"a green baseline":                 {osgCmd1 + "`: exit code 1", osgCmd1 + "`: exit code 0"},
		"another finding at B":             {"oarstub.go:125:12: os.StartProcess", "other.go:1:2: exec.Command"},
		"one language named at B":          {"145: zh: x.ralph", "145: en: x.ralph"},
		"another numstat":                  {"33\t0\t", "34\t0\t"},
		"no run in WSL":                    {"WSL, `ccccccccc`, exit code 0:", "x"},
		"a run at another commit":          {"Windows, `ccccccccc`", "Windows, `ddddddddd`"},
		"a failed command at C":            {"Windows, `ccccccccc`, exit code 0:", "Windows, `ccccccccc`, exit code 1:"},
		"a case that passed twice":         {"    --- PASS: TestNoProcessOutlivesARun/deadline (1.0s)\n", ""},
		"a skipped case":                   {"--- PASS: TestNoProcessOutlivesARun/deadline", "--- SKIP: TestNoProcessOutlivesARun/deadline"},
		"a low figure":                     {"coverage: 88.9%", "coverage: 84.9%"},
		"no figure":                        {"\tcoverage: 88.9% of statements", ""},
		"a package missing from r5":        {"src/harness/tools/catalog", "src/harness/tools/other"},
		"a negative run on Windows":        {"It ran in WSL", "It ran on Windows"},
		"a wider edit":                     {"+\t\"syscall\"\n", "+\t\"syscall\"\n+\t\"time\"\n"},
		"a negative run that passed":       {osgCmdNeg + "`: exit code 1", osgCmdNeg + "`: exit code 0"},
		"a case without an agent":          {"native agent 200 still", "native agent 0 still"},
		"a case that failed otherwise":     {first, first + "    oar_test.go:150: context deadline exceeded\n"},
		"a panic":                          {first, first + "panic: x\n"},
		"a case without its message":       {"    oar_test.go:192: the end was reported with the bridge 100 or the native agent 200 still there\n", ""},
		"a FAIL line gone":                 {"    --- FAIL: TestNoProcessOutlivesARun/deadline (0.2s)\n", ""},
		"an agent in its parent's session": {"200 200 /tmp", "200 100 /tmp"},
		"a bridge still running":           {"200 200 /tmp", "100 100 /tmp/b001/oar.test\n200 200 /tmp"},
		"an agent ps does not show":        {"204 204 /tmp/b001/oar.test\n", ""},
		"ps after the stop":                {"before anything was stopped", "after the agents were stopped"},
		"the bridges not looked at":        {"printed nothing for each", "was not run for each"},
		"a replaced C without a reason":    {osgDraftFailed, ""},
		"a failure only told":              {osgDraftFailed, "(r1) on WSL ended with exit code 1.\n"},
		"a figure only told":               {osgDraftFailed, "(r4) on WSL gave 71.2%.\n"},
		"a negative run only told":         {osgDraftFailed, "The negative run printed something else.\n"},
		"a replaced C that passed":         {osgDraftFailed, sabSwap(osgDraftFailed, "exit code 1", "exit code 0", "--- FAIL", "--- PASS")},
		"a failure without its lines":      {osgDraftFailed, sabSwap(osgDraftFailed, "--- FAIL: TestSpawns (0.00s)", "x")},
		"a failure without its host":       {osgDraftFailed, sabSwap(osgDraftFailed, "WSL, `ddddddddd`", "`ddddddddd`")},
		"a failure at another commit":      {osgDraftFailed, sabSwap(osgDraftFailed, "`ddddddddd`", "`ccccccccc`")},
		"a failure of another command":     {osgDraftFailed, sabSwap(osgDraftFailed, "./internal/archtest", "./internal/x/oar")},
		"a figure at the floor":            {osgDraftFailed, sabSwap(low, "84.9%", "85.0%")},
		"a figure of another command":      {osgDraftFailed, sabSwap(low, "(r4) `"+osgCmd4, "(r1) `"+osgCmd1)},
		"a negative run without output":    {osgDraftFailed, sabSwap(neg, "--- PASS: TestNoProcessOutlivesARun (1.0s)", "it printed something else")},
		"a negative run without its code":  {osgDraftFailed, sabSwap(neg, ": exit code 0", "")},
		"a copy that did not build":        {osgDraftFailed, sabSwap(neg, "exit code 0", "exit code 1", "--- PASS: TestNoProcessOutlivesARun (1.0s)", "FAIL\tx/internal/x/oar [build failed]")},
		"a negative run that did show it":  {osgDraftFailed, "`" + osgCmdNeg + "`: exit code 1" + survivor},
		"a replaced C that is not C":       {"replaced by `" + c, "replaced by `" + b},
		"a commit nobody explains":         {"### Replaced commits\n", "### Replaced commits\n\n`" + strings.Repeat("e", 40) + "` failed.\n"},
	} {
		if judge(sabSwap(good, swap...)) == nil {
			t.Errorf("%s: read as the proof", name)
		}
	}
	bl, err := osgParse(good)
	if err != nil {
		t.Fatal(err)
	}
	extra := osgDraftNumstat + "1\t1\tsrc/harness/internal/archtest/rules.go\n"
	bl.quotes = slices.Clone(bl.quotes)
	for i := range bl.quotes {
		if bl.quotes[i].part == osgPartFiles {
			bl.quotes[i].out = strings.TrimSuffix(extra, "\n")
		}
	}
	if bl.numstat(extra) == nil {
		t.Error("a change of archtest was read as one P-254 (2) allows")
	}
}

// TestOsgAReplacedCommitWithoutProof: P-255 lets an entry stand without a failure only when
// it says why, names the finding and the file, and git shows the same.
func TestOsgAReplacedCommitWithoutProof(t *testing.T) {
	b, c, old := strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	const (
		none    = "No command failed at it, because no proof was run on it."
		finding = " The evaluator's review found that `TestChildEndsWithItsParentsTree` could wait until the package timeout if its parent process exited before printing a pid."
		file    = " `ccccccccc` fixes that in `sametree_test.go`, and the whole proof above was run on it."
		changed = osgSametree + "/sametree_test.go"
	)
	judge := func(says string, git osgReplacedInGit) error {
		bl := osgBlock{b: b, c: c, parts: map[string]string{osgPartReplaced: "- `" + old + "`: replaced by `" + c + "`. " + says}}
		return errors.Join(bl.replaced(), bl.reviewed(map[string]osgReplacedInGit{old: git}))
	}
	shown := func(files ...string) osgReplacedInGit {
		return osgReplacedInGit{files: mcrRun{out: strings.Join(files, "\n") + "\n"}}
	}
	for name, says := range map[string]string{
		"by base name": none + finding + file,
		"by path":      none + finding + strings.ReplaceAll(file, "sametree_test.go", changed),
	} {
		if err := judge(says, shown(changed)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, tc := range map[string]struct {
		says string
		git  osgReplacedInGit
		want string
	}{
		"no reason":                {finding + file, shown(changed), "without a reason"},
		"no failure, no why":       {"No command failed at it." + finding + file, shown(changed), "without a reason"},
		"no finding":               {none + file, shown(changed), "what the review found"},
		"a review without finding": {none + " A review found it." + file, shown(changed), "what the review found"},
		"no file":                  {none + finding, shown(changed), "names no changed file"},
		"a file git does not show": {none + finding + strings.ReplaceAll(file, "sametree_test.go", "oarstub.go"), shown(changed), "git shows as changed"},
		"no change in git":         {none + finding + file, shown(), "git shows as changed"},
		"a file off the list":      {none + finding + file, shown(changed, "src/harness/go.mod"), "does not allow"},
		"no ancestor":              {none + finding + file, osgReplacedInGit{ancestor: mcrRun{code: 1}, files: shown(changed).files}, "exits 1"},
	} {
		if err := judge(tc.says, tc.git); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, tc.want)
		}
	}
	ran, err := osgParse(sabSwap(osgDraft(b, c, old), "`.\n\n"+osgDraftFailed, "`. "+none+finding+file+"\n\n"+osgDraftFailed))
	if err != nil {
		t.Fatal(err)
	}
	if err := ran.replaced(); err == nil {
		t.Error("an entry that says no proof was run and quotes one passes")
	}
}
