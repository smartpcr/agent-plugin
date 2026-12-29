//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"flag"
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
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 22.14 (P-260): the e2e suite of the sandbox start limits in tests on main. Scenarios
// 1 and 4 run P-260 (2)'s (s3) and (s4) at the PR's head and at its merge base, with a launch
// stage that starts 8 s late. Scenario 2 reads the change in git, scenario 3 the PR's block,
// live (P-87 (3)). The same judges read a run made here and a quoted one. The gh reads and the
// step trace are Stage 22.1's (mcr), the Windows checkout Stage 22.4's (pts), the overlay
// writer and go runner tcr's.

const (
	sslName    = "evidence_record_repair_recovery_sandbox_start_limits_in_tests_on_main"
	sslE2E     = "src/harness/test/e2e/harness-DSH-M5/"
	sslHeading = "## Sandbox start limit repair (P-260)"

	// The PR is merged, so its commits are fixed. Scenario 3 holds the head to what gh reports.
	sslPR     = 1011
	sslHead   = "8583a81c573036330261aa0bd774dcb4e675793c"
	sslSquash = "8fc380e00a3ce12be8baf9279c696b29060e1c52"

	sslStage = "src/harness/internal/world/sandbox/launch/stage.go"
	sslLocal = "src/harness/internal/world/sandbox/local/local.go"
	sslPwsh  = "TestPwshExecutor"
	sslHides = "cannot confine here"
	sslLate  = 8 * time.Second

	sslCmd1 = "GOWORK=off go -C src/harness test -count=3 -v -timeout 30m -run '^(TestRestrictedTokenConfinesForReal|TestRestrictedTokenCannotReadTheHome|TestStartRunsThroughThePlan|TestEnvironmentDefaultsAndUnset|TestBashExecutor)$' ./internal/world/sandbox/local ./internal/world/shellexec ./internal/world/shellexec/bash"
	sslCmd2 = "GOWORK=off go -C src/harness test -count=1 -v -timeout 30m ./internal/world/sandbox/local ./internal/world/shellexec ./internal/world/shellexec/bash ./internal/world/shellexec/pwsh ./internal/world/shellexec/tools ./internal/context/tmux ./internal/x/hooks"
	sslCmd3 = "GOWORK=off go -C src/harness test -overlay <file> -count=1 -v -timeout 30m ./internal/world/sandbox/local ./internal/world/shellexec ./internal/world/shellexec/bash ./internal/world/shellexec/pwsh ./internal/context/tmux"
	sslCmd4 = "GOWORK=off go -C src/harness test -overlay <file> -count=1 -v -timeout 30m ./internal/world/sandbox/local ./internal/world/shellexec ./internal/world/shellexec/bash ./internal/world/shellexec/pwsh ./internal/world/shellexec/tools ./internal/context/tmux ./internal/x/hooks"
)

var (
	sslFive  = []string{"TestRestrictedTokenConfinesForReal", "TestRestrictedTokenCannotReadTheHome", "TestStartRunsThroughThePlan", "TestEnvironmentDefaultsAndUnset", "TestBashExecutor"}
	sslSix   = append(slices.Clone(sslFive), sslPwsh)
	sslLinux = []string{"TestPersistentRunsUnderWorkspaceWrite", "TestConfinedHookCannotWriteOutsideTheWorkspace"}
)

var (
	ssl    *mcrSuite
	sslLin *sslLinuxRun
)

// ---- the judges of a run: made here or quoted ----

var (
	sslBroken = regexp.MustCompile(`(?m)^panic:.*$|^.*\[(?:build|setup) failed\]$|^.*test timed out after.*$`)
	sslFailed = regexp.MustCompile(`(?m)^--- FAIL: \w+ \(.*$`)
	sslNotOK  = regexp.MustCompile(`(?m)^\s*--- FAIL:.*$|^FAIL\b.*$|^panic:.*$`)
)

// sslFails: tests failed, each of the named ones among them, and nothing else went wrong.
func sslFails(r mcrRun, tests ...string) error {
	if b := sslBroken.FindString(r.out); r.code != 1 || b != "" || !sslFailed.MatchString(r.out) {
		return fmt.Errorf("%s: exit code %d and the line %q, want 1 because of tests that failed:\n%s", r.line, r.code, b, fsdTail(r.out, 40))
	}
	for _, t := range tests {
		if n := osgCount(r.out, "--- FAIL: "+t+" ("); n != 1 {
			return fmt.Errorf("%s prints %d FAIL lines of %s, want one", r.line, n, t)
		}
	}
	return nil
}

// sslPasses: every package of the command passed, and each named test ran once and took at
// least as long as the delay of one start. A test that is not named may skip.
func sslPasses(r mcrRun, late time.Duration, tests ...string) error {
	if b := sslNotOK.FindString(r.out); r.code != 0 || b != "" {
		return fmt.Errorf("%s: exit code %d and the line %q, want 0 without a failure:\n%s", r.line, r.code, b, fsdTail(r.out, 40))
	}
	for _, t := range tests {
		m := regexp.MustCompile(`(?m)^--- PASS: `+t+` \((\d+\.\d+)s\)$`).FindAllStringSubmatch(r.out, -1)
		if len(m) != 1 {
			return fmt.Errorf("%s prints %d PASS lines of %s, want one", r.line, len(m), t)
		}
		if s, err := strconv.ParseFloat(m[0][1], 64); err != nil || s < late.Seconds() {
			return fmt.Errorf("%s: %s passed after %s s, want at least %s: the delay was not there (%v)", r.line, t, m[0][1], late, err)
		}
	}
	return sslPackages(r)
}

// sslPackages: the ok lines are the packages the command names.
func sslPackages(r mcrRun) error {
	var oks, want []string
	for _, m := range osgOK.FindAllStringSubmatch(r.out, -1) {
		oks = append(oks, m[1])
	}
	for _, f := range strings.Fields(r.line) {
		if p, ok := strings.CutPrefix(f, "./"); ok {
			want = append(want, p)
		}
	}
	return sabSame("the ok lines", oks, want...)
}

func sslNoneHidden(r mcrRun) error {
	if n := strings.Count(r.out, sslHides); n != 0 {
		return fmt.Errorf("%s prints %q %d times, want none", r.line, sslHides, n)
	}
	return nil
}

const sslGo = "go1.27.5"

// sslKept are the lines the trace shows of a run.
var sslKept = regexp.MustCompile(`^\s*--- (?:FAIL|SKIP): |^(?:ok|FAIL|panic:)|\[(?:build|setup) failed\]|test timed out|^--- PASS: (?:` +
	strings.Join(append(slices.Clone(sslSix), sslLinux...), "|") + `) \(`)

func sslShow(commit string, r mcrRun, took time.Duration) {
	fmt.Printf("    $ at %s: %s\n    | exit %d after %.0f s, %d lines with %q\n", commit[:8], r.line, r.code, took.Seconds(), strings.Count(r.out, sslHides), sslHides)
	for _, l := range strings.Split(r.out, "\n") {
		if sslKept.MatchString(l) {
			fmt.Printf("    |   %s\n", l)
		}
	}
}

// ---- the copies and the sources ----

// sslDelayed is stage.go with the delay of P-260 (2).
func sslDelayed(src string) (string, error) {
	const main = "func Main(args []string, stderr io.Writer) int {\n"
	src, err := bslEdit(src, "\t\"os\"\n", "\t\"os\"\n\t\"time\"\n")
	if err != nil {
		return "", err
	}
	return bslEdit(src, main, main+"\ttime.Sleep(8 * time.Second)\n")
}

// sslPlace is a function of P-260 (2)'s table: the other fields of each local.Config it
// passes, and whether its context has to be of two minutes.
type sslPlace struct {
	fn      string
	configs []string
	context bool
}

var sslTable = map[string][]sslPlace{
	"src/harness/internal/context/tmux/shell_test.go": {
		{"shells", []string{""}, false}, {"TestShellProbeRunsUnderTheSessionPolicy", nil, true}},
	"src/harness/internal/world/sandbox/local/local_test.go": {
		{"newService", []string{""}, false}, {"start", nil, true}},
	"src/harness/internal/world/sandbox/local/restricted_windows_test.go": {
		{"TestRestrictedTokenCannotReadTheHome", []string{"Home: h, "}, false},
		{"TestRestrictedTokenRefusesAMisplacedEndpoint", []string{"Home: h, "}, false},
		{"TestRestrictedTokenRunsGitBash", []string{"Home: harnessHome, "}, false}},
	"src/harness/internal/world/shellexec/bash/bash_test.go": {
		{"TestBashExecutor", []string{""}, false}, {"TestDescendantHoldingStdout", []string{""}, false}},
	"src/harness/internal/world/shellexec/pwsh/pwsh_test.go":        {{sslPwsh, []string{""}, false}},
	"src/harness/internal/world/shellexec/shellexec_test.go":        {{"newService", []string{""}, false}},
	"src/harness/internal/world/shellexec/tools/persistent_test.go": {{sslLinux[0], []string{""}, false}},
	"src/harness/internal/world/shellexec/tools/plan_linux_test.go": {
		{"TestPlanModeWriteFailsUnderBubblewrap", []string{""}, false}},
	"src/harness/internal/world/shellexec/tools/script_confined_linux_test.go": {
		{"TestConfinedShellCallsToolsWithTheNetworkDenied", []string{""}, false}},
	"src/harness/internal/x/hooks/confined_linux_test.go": {
		{sslLinux[1], []string{""}, false}, {"confinedIn", []string{""}, false}},
}

func sslLimited(src string, places []sslPlace) error {
	s, err := tcrParse(src)
	if err != nil {
		return err
	}
	for _, p := range places {
		fd, err := s.fn(p.fn)
		if err != nil {
			return err
		}
		var got, want []string
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CompositeLit); ok && c.Type != nil && s.text(c.Type) == "local.Config" {
				got = append(got, s.text(c))
			}
			return true
		})
		for _, other := range p.configs {
			want = append(want, "local.Config{"+other+"ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}")
		}
		if p.context {
			// A context derived from the test's own, which the table does not name, may be shorter.
			for _, c := range s.calls(fd.Body, regexp.MustCompile(`^context\.WithTimeout$`)) {
				if strings.Contains(c, "(context.Background(), ") {
					got = append(got, c)
				}
			}
			want = append(want, "context.WithTimeout(context.Background(), 2*time.Minute)")
		}
		if err := sabSame("the limits of "+p.fn, got, want...); err != nil {
			return err
		}
	}
	return nil
}

var sslAssert = regexp.MustCompile(`\bt\.(?:Errorf?|Fatalf?|Skip\w*)\(`)

// sslKeeps: every assertion line of base is in head as often. It reads the lines alone, as
// the scenario says: a review fix after C3 changed the condition above one of them, in
// TestDescendantHoldingStdout, so that the bound leaves out the stage's start-up.
func sslKeeps(base, head string) (int, error) {
	lines := func(src string) (ls []string) {
		for _, l := range strings.Split(src, "\n") {
			if sslAssert.MatchString(l) {
				ls = append(ls, strings.TrimSpace(l))
			}
		}
		return ls
	}
	before := lines(base)
	if lost := tcrLost(before, lines(head)); len(before) == 0 || len(lost) != 0 {
		return 0, fmt.Errorf("of the %d assertion lines of B these are gone:\n%s", len(before), strings.Join(lost, "\n"))
	}
	return len(before), nil
}

func sslDefaults(src string) error {
	for _, n := range []string{"DefaultProbeTimeout", "DefaultLaunchTimeout"} {
		if len(regexp.MustCompile(`(?m)^\s+`+n+`\s+= 5 \* time\.Second$`).FindAllString(src, -1)) != 1 {
			return fmt.Errorf("local.go does not set %s to 5 * time.Second", n)
		}
	}
	return nil
}

// ---- the block ----

type sslBlock struct {
	c3, b, text string
	parts       map[string]string
}

var (
	sslC3Line = regexp.MustCompile("(?m)^- C3 \\(proved commit\\): `([0-9a-f]{40})`$")
	sslBLine  = regexp.MustCompile("(?m)^- B \\(merge base of C3 with `origin/main`\\): `([0-9a-f]{40})`$")
	sslQuote  = regexp.MustCompile("(?ms)^(Windows|WSL), (C3|B), exit code (\\d+):\n\n```text\n(.*?)^```$")
	sslRow    = regexp.MustCompile(`(?m)^\| \((s[1-4])\) \| (Windows|WSL) \| (C3|B) \| (\d+) \| (\d+) \| \d+ s \| (\d+) \|$`)
)

// sslParse reads the one block, which ends at the next heading of its own level.
func sslParse(desc string) (sslBlock, error) {
	b := sslBlock{parts: map[string]string{}}
	found := strings.Split("\n"+desc, "\n"+sslHeading+"\n")
	if len(found) != 2 {
		return b, fmt.Errorf("the PR description has %d %q blocks, want one", len(found)-1, sslHeading)
	}
	b.text, _, _ = strings.Cut(found[1], "\n## ")
	c3, base := sslC3Line.FindAllStringSubmatch(b.text, -1), sslBLine.FindAllStringSubmatch(b.text, -1)
	if len(c3) != 1 || len(base) != 1 {
		return b, fmt.Errorf("the block names C3 %d times and B %d times, want one full hash each", len(c3), len(base))
	}
	b.c3, b.b = c3[0][1], base[0][1]
	for _, p := range strings.Split(b.text, "\n### ")[1:] {
		title, body, _ := strings.Cut(p, "\n")
		if _, twice := b.parts[title]; twice {
			return b, fmt.Errorf("the block has the part %q twice", title)
		}
		b.parts[title] = strings.TrimSpace(body) + "\n"
	}
	return b, nil
}

// quoted is the one quote of a run in the part of its command.
func (b sslBlock) quoted(id, cmd, host, commit string) (mcrRun, error) {
	r, n := mcrRun{line: cmd}, 0
	part := b.parts["("+id+")"]
	if !strings.HasPrefix(part, "`"+cmd+"`\n") {
		return r, fmt.Errorf("the part (%s) does not begin with its command %s", id, cmd)
	}
	for _, m := range sslQuote.FindAllStringSubmatch(part, -1) {
		if m[1] == host && m[2] == commit {
			n++
			r.code, _ = strconv.Atoi(m[3])
			r.out = m[4]
		}
	}
	if n != 1 {
		return r, fmt.Errorf("the block quotes (%s) on %s at %s %d times, want once", id, host, commit, n)
	}
	return r, nil
}

func (b sslBlock) numstat(ran string) error {
	return sabSame("the lines of Files changed", []string{b.parts["Files changed"]},
		"`git diff --numstat origin/main..."+b.c3+"`\n\n```text\n"+ran+"```\n")
}

// pair is the quotes of (s3) or (s4) at B and at C3.
func (b sslBlock) pair(id, cmd, host string) (base, head mcrRun, err error) {
	base, err1 := b.quoted(id, cmd, host, "B")
	head, err2 := b.quoted(id, cmd, host, "C3")
	return base, head, errors.Join(err1, err2)
}

func (b sslBlock) s1() error {
	r, err := b.quoted("s1", sslCmd1, "Windows", "C3")
	if err != nil {
		return err
	}
	return errors.Join(osgPasses(r, 3, sslFive...), sslPackages(r))
}

func (b sslBlock) s2() error {
	win, err1 := b.quoted("s2", sslCmd2, "Windows", "C3")
	lin, err2 := b.quoted("s2", sslCmd2, "WSL", "C3")
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	return errors.Join(sslPasses(win, 0, sslPwsh), sslPasses(lin, 0))
}

func (b sslBlock) s3() error {
	base, head, err := b.pair("s3", sslCmd3, "Windows")
	if err != nil {
		return err
	}
	return errors.Join(sslFails(base, sslFive...), sslPasses(head, sslLate, sslSix...))
}

func (b sslBlock) s4() error {
	base, head, err := b.pair("s4", sslCmd4, "WSL")
	if err != nil {
		return err
	}
	return errors.Join(sslFails(base), sslPasses(head, sslLate, sslLinux...), sslNoneHidden(head))
}

// agrees: the table and the quotes give one result, and no run is told of another commit.
func (b sslBlock) agrees() error {
	var rows []string
	for _, m := range sslRow.FindAllStringSubmatch(b.text, -1) {
		if m[1] == "s4" && m[3] == "C3" {
			m[5] += "|" + m[6]
		}
		rows = append(rows, strings.Join(m[1:6], "|"))
	}
	err := sabSame("the rows of the block's table", rows, "s1|Windows|C3|0|0", "s2|Windows|C3|0|0", "s2|WSL|C3|0|0",
		"s3|Windows|B|1|1", "s3|Windows|C3|0|0", "s4|WSL|B|1|1", "s4|WSL|C3|0|0|0")
	for _, h := range osgHash.FindAllString(b.text, -1) {
		if h != b.c3 && h != b.b {
			err = errors.Join(err, fmt.Errorf("the block names the commit %s, which is neither C3 nor B", h))
		}
	}
	return err
}

// ---- the steps ----

type sslPair struct{ b, x, numstat, diff string }

type sslWorld struct {
	s    *mcrSuite
	pts  *ptsWorld
	base string // the merge base of the PR's head with origin/main

	// Of the merge base and of the head, in this order.
	commits, dirs, overlays [2]string
	runs                    [2]mcrRun

	pairs           []sslPair
	files           map[string]string // by commit:path
	block           sslBlock
	ancestor        mcrRun
	blockB, numstat string
}

// headHere fetches the PR's head, which the squash merge leaves off main.
func (w *sslWorld) headHere() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", sslHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", sslPR))
	}
	return err
}

func (w *sslWorld) fetched() error {
	if err := w.headHere(); err != nil {
		return err
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = sslHead
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	out, err := w.s.git("merge-base", "origin/main", sslHead)
	w.base = strings.TrimSpace(out)
	w.commits = [2]string{w.base, sslHead}
	return err
}

// onWindows finds the two commits. With linux, the Linux run of each starts as soon as its
// commit is known, the head's first and alone: (s4) takes 555 s there.
func (w *sslWorld) onWindows(linux bool) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("fail (preflight: service:windows-host): this scenario runs on the Windows lane host, this is %s", runtime.GOOS)
	}
	if linux {
		if err := w.headHere(); err != nil {
			return err
		}
		sslLin.start(w, 1, sslHead)
		<-sslLin.lanes[1].laid.done // the checkouts here would slow the head's setup
	}
	if err := w.fetched(); err != nil || !linux {
		return err
	}
	sslLin.start(w, 0, w.base)
	return nil
}

func (w *sslWorld) winCheckouts() (err error) {
	// A -run that names a scenario leaves the Linux one alone.
	f := flag.Lookup("test.run")
	beside := f == nil || !strings.Contains(f.Value.String(), "/")
	if err := w.onWindows(beside); err != nil {
		return err
	}
	if beside {
		fmt.Println("    | the last scenario's checkouts, overlays and (s4) run in WSL from now on, beside the other scenarios")
	}
	for i, sha := range w.commits {
		if w.dirs[i], err = w.pts.checkout(sha); err != nil {
			return err
		}
		v, err := w.s.must(filepath.Join(w.dirs[i], "src", "harness"), "go", "version")
		if err != nil || !strings.Contains(v, " "+sslGo+" ") {
			return fmt.Errorf("fail (preflight: service:windows-host): the checkout uses %q, want %s: %v", v, sslGo, err)
		}
	}
	return nil
}

// delayed is stage.go of a commit with the delay.
func (w *sslWorld) delayed(sha string) (string, error) {
	src, err := w.s.git("show", sha+":"+sslStage)
	if err != nil {
		return "", err
	}
	return sslDelayed(src)
}

func (w *sslWorld) winRuns() error {
	var took [2]time.Duration
	err := sslAtOnce(2, func(i int) error {
		began := time.Now()
		w.runs[i].line = strings.ReplaceAll(sslCmd3, "<file>", w.overlays[i])
		f := strings.Fields(w.runs[i].line)
		code, out, eout, err := tcrGo(time.Hour, w.dirs[i], ldrGoEnv(f[0], "GOTOOLCHAIN=local"), f[2:]...)
		w.runs[i].code, w.runs[i].out, took[i] = code, out+eout, time.Since(began)
		return err
	})
	if err != nil {
		return err
	}
	for i, r := range w.runs {
		sslShow(w.commits[i], r, took[i])
		w.runs[i].line = sslCmd3
	}
	// Both are done with. pts would remove them after (s4), when go test's limit is near.
	for i, sha := range w.commits {
		if _, err := w.s.git("worktree", "remove", "--force", w.dirs[i]); err != nil {
			return err
		}
		delete(w.s.worktrees, sha)
	}
	return nil
}

func sslAtOnce(n int, f func(int) error) error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = f(i) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (w *sslWorld) winOverlays() error {
	for i, sha := range w.commits {
		src, err := w.delayed(sha)
		if err != nil {
			return err
		}
		tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
		if err != nil {
			return err
		}
		if w.overlays[i], err = tcrOverlay(filepath.Join(w.dirs[i], "src", "harness"), "./internal/world/sandbox/launch",
			filepath.Join(w.dirs[i], filepath.FromSlash(sslStage)), src, tmp); err != nil {
			return err
		}
		fmt.Printf("    | %s: go reads the overlay %s\n", sha[:8], w.overlays[i])
	}
	return nil
}

// The distribution's own go may be older than the lane's: go.mod then names the one it runs.
const sslPath = `export PATH="/usr/local/go/bin:$PATH" GOFLAGS=-p=16 GOMAXPROCS=16 GOTOOLCHAIN=auto GOWORK=off
`

// sslSetup makes a clean checkout of the commit $2 from its pack $1 and prints its directory
// first. The path is the same in each run, so go finds the packages of the last one built;
// a run that finds it there takes a new one, and leaves that one as it is, however old.
const sslSetup = `set -eu
` + sslPath + `d=/tmp/ssl.$2
mkdir "$d" 2>/dev/null || d=$(mktemp -d /tmp/ssl.XXXXXX)
echo "$d"
set -- "$d/tree" "$1" "$2"
git init -q "$1"
git -C "$1" index-pack --stdin < "$(wslpath -a "$2")" > /dev/null
echo "$3" > "$1/.git/shallow"
git -C "$1" -c advice.detachedHead=false checkout -q --detach "$3"
test "$(git -C "$1" rev-parse HEAD)" = "$3"
test -z "$(git -C "$1" status --porcelain)"
cd "$1/src/harness"; go version; command -v bwrap`

// sslOverlay puts the copy $2 beside the checkout $1 and writes its overlay of $3. go must
// first fail on a broken one, so it reads the entry.
const sslOverlay = `set -eu
` + sslPath + `lay() { printf '{"Replace": {"%s": "%s"}}\n' "$1" "$2" > "$2.json"; }
echo 'not a Go file' > "$1.broken"
lay "$1/$3" "$1.broken"
if said=$(GOWORK=off go -C "$1/src/harness" list -overlay "$1.broken.json" ./internal/world/sandbox/launch 2>&1); then exit 3; fi
case $said in *"expected 'package'"*) ;; *) echo "go does not read the overlay: $said"; exit 3;; esac
cp "$(wslpath -a "$2")" "$1.stage"
lay "$1/$3" "$1.stage"
diff "$1/$3" "$1.stage" || test $? = 1`

// sslRun runs the command line $3 in the checkout $1 for at most $2 seconds. timeout ends it
// inside the distribution, where killing wsl.exe would leave it running.
const sslRun = sslPath + `cd "$1" && exec timeout -k 10 "$2" bash -c "$3"`

// sslPhase is one step of the Linux run of a commit. The scenario's step waits for it and
// prints what it said, so that the lines stand in their own scenario.
type sslPhase struct {
	do   func() error
	said strings.Builder
	err  error
	done chan struct{}
}

func (p *sslPhase) say(commit, out string) {
	fmt.Fprintf(&p.said, "    | %s: %s\n", commit[:8], strings.ReplaceAll(strings.TrimSpace(out), "\n", "\n    |   "))
}

// sslLane is the Linux run of one commit.
type sslLane struct {
	commit, root    string
	pack, stage     string // on Windows: the commit's pack and the delayed copy
	tmp, dir        string // in the distribution: the lane's directory and the checkout in it
	began           time.Time
	run             mcrRun
	took            time.Duration
	made, laid, ran sslPhase
}

// sslLinuxRun is both of them, of the merge base and of the head.
type sslLinuxRun struct {
	lanes [2]sslLane
}

func (r *sslLinuxRun) start(w *sslWorld, i int, sha string) {
	l := &r.lanes[i]
	if !l.began.IsZero() {
		return
	}
	tmp := w.s.t.TempDir()
	l.pack, l.stage = filepath.Join(tmp, "commit.pack"), filepath.Join(tmp, "stage.txt")
	l.commit, l.root, l.began = sha, w.s.root, time.Now()
	l.made.do, l.laid.do, l.ran.do = l.checkout, l.overlay, l.s4
	phases := []*sslPhase{&l.made, &l.laid, &l.ran}
	for _, p := range phases {
		p.done = make(chan struct{})
	}
	w.s.t.Cleanup(func() {
		<-l.ran.done
		if l.tmp != "" {
			_ = exec.Command("wsl.exe", "-d", dbcDistro, "-e", "rm", "-rf", l.tmp).Run()
		}
	})
	go func() {
		var failed error
		for _, p := range phases {
			if p.err = failed; failed == nil {
				p.err = p.do()
				failed = p.err
			}
			close(p.done)
		}
	}()
}

// wait ends when the phase of both commits has.
func (r *sslLinuxRun) wait(phase func(*sslLane) *sslPhase) error {
	var errs []error
	for i := range r.lanes {
		p := phase(&r.lanes[i])
		<-p.done
		fmt.Print(p.said.String())
		errs = append(errs, p.err)
	}
	return errors.Join(errs...)
}

// sslInWSL runs script in the distribution. Its error is for a command that gave no exit code
// before limit; it prints nothing.
func sslInWSL(limit time.Duration, script string, args ...string) (int, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit+30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wsl.exe", append([]string{"-d", dbcDistro, "-e", "bash", "-c", script, "_"}, args...)...)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &b, &b, 10*time.Second
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, b.String(), nil
	case !errors.As(err, &ee):
		return -1, b.String(), err
	case ctx.Err() != nil || ee.ExitCode() == 124 || ee.ExitCode() == 137:
		return ee.ExitCode(), b.String(), fmt.Errorf("no result within %s\n%s", limit.Round(time.Second), fsdTail(b.String(), 20))
	}
	return ee.ExitCode(), b.String(), nil
}

func sslMust(script string, args ...string) (string, error) {
	code, out, err := sslInWSL(2*time.Minute, script, args...)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit code %d", code)
	}
	if err != nil {
		return out, fmt.Errorf("fail (preflight: service:linux-wsl): %w:\n%s\n%s", err, script, out)
	}
	return out, nil
}

// checkout packs the commit on Windows: git takes 3 s for it there, and 10 to 16 s to fetch
// it from inside the distribution, which (s4) cannot spare under go test's default limit.
// The steps print meanwhile, so it runs git without their trace.
func (l *sslLane) checkout() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	git := func(stdin string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Stdin = l.root, strings.NewReader(stdin)
		out, err := cmd.Output()
		if err != nil {
			err = fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return out, err
	}
	if err := sslAtOnce(2, func(i int) error {
		if i == 0 {
			pack, err := git("--shallow "+l.commit+"\n"+l.commit+"\n", "pack-objects", "--revs", "--shallow", "--stdout", "-q")
			return errors.Join(err, os.WriteFile(l.pack, pack, 0o644))
		}
		own, err := git("", "show", l.commit+":"+sslStage)
		if err != nil {
			return err
		}
		src, err := sslDelayed(string(own))
		return errors.Join(err, os.WriteFile(l.stage, []byte(src), 0o644))
	}); err != nil {
		return err
	}
	out, err := sslMust(sslSetup, l.pack, l.commit)
	if tmp := regexp.MustCompile(`^/tmp/ssl\.\w+\n`).FindString(out); tmp != "" {
		l.tmp = strings.TrimSpace(tmp)
		l.dir = l.tmp + "/tree"
	}
	if err == nil && !strings.Contains(out, " "+sslGo+" ") {
		err = fmt.Errorf("fail (preflight: service:linux-wsl): the checkout uses %q, want %s", out, sslGo)
	}
	l.made.say(l.commit, out)
	return err
}

func (l *sslLane) overlay() error {
	out, err := sslMust(sslOverlay, l.dir, l.stage, sslStage)
	l.laid.say(l.commit, "go reads the overlay "+l.dir+".stage.json\n"+out)
	return err
}

// s4 keeps a little of go test's time limit for the cleanup.
func (l *sslLane) s4() (err error) {
	limit := time.Hour
	if !tcrEnd.IsZero() {
		limit = time.Until(tcrEnd) - 10*time.Second
	}
	began := time.Now()
	l.run.line = strings.ReplaceAll(sslCmd4, "<file>", l.dir+".stage.json")
	if l.run.code, l.run.out, err = sslInWSL(limit, sslRun, l.dir, strconv.Itoa(int(limit.Seconds())), l.run.line); err != nil {
		return fmt.Errorf("at %s: %s: run the suite with -timeout 30m, as P-195 (2) says: %w", l.commit[:8], l.run.line, err)
	}
	l.took = time.Since(began)
	l.ran.say(l.commit, fmt.Sprintf("(s4) started %.0f s after its checkout did, with %.0f s to run in", began.Sub(l.began).Seconds(), limit.Seconds()))
	return nil
}

func (w *sslWorld) wslCheckouts() error {
	if err := w.onWindows(true); err != nil {
		return err
	}
	return sslLin.wait(func(l *sslLane) *sslPhase { return &l.made })
}

func (w *sslWorld) wslOverlays() error {
	return sslLin.wait(func(l *sslLane) *sslPhase { return &l.laid })
}

func (w *sslWorld) wslRuns() error {
	if err := sslLin.wait(func(l *sslLane) *sslPhase { return &l.ran }); err != nil {
		return err
	}
	for i := range sslLin.lanes {
		l := &sslLin.lanes[i]
		sslShow(l.commit, l.run, l.took)
		w.runs[i] = l.run
		w.runs[i].line = sslCmd4
	}
	return nil
}

func (w *sslWorld) wslGone() error {
	out, err := sslMust(`for d; do rm -rf "$d" && test ! -e "$d" && echo "$d is gone" || exit 1; done`, sslLin.lanes[0].tmp, sslLin.lanes[1].tmp)
	fmt.Printf("    | %s\n", strings.ReplaceAll(strings.TrimSpace(out), "\n", "\n    | "))
	if err == nil {
		sslLin.lanes[0].tmp, sslLin.lanes[1].tmp = "", "" // nothing is left for the cleanup
	}
	return err
}

func (w *sslWorld) readPairs() error {
	for i := range w.pairs {
		p := &w.pairs[i]
		args := []string{p.b, p.x, "--", ".", ":(exclude)" + sslE2E + sslName + "*"}
		var err1, err2 error
		p.numstat, err1 = w.s.git(append([]string{"diff", "--no-renames", "--numstat"}, args...)...)
		p.diff, err2 = w.s.git(append([]string{"diff", "--no-renames", "--unified=0"}, args...)...)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
	}
	return w.readFiles()
}

// readFiles reads the table's files and local.go at each commit with one git process: on a
// busy Windows host each start of git takes seconds.
func (w *sslWorld) readFiles() error {
	var names []string
	for _, p := range w.pairs {
		for _, rev := range []string{p.b, p.x} {
			names = append(names, rev+":"+sslLocal)
			for f := range sslTable {
				names = append(names, rev+":"+f)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "cat-file", "--batch")
	cmd.Dir, cmd.Stdin = w.s.root, strings.NewReader(strings.Join(names, "\n")+"\n")
	fmt.Printf("    $ git cat-file --batch, for %d files\n", len(names))
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("git cat-file --batch: %w", err)
	}
	w.files = map[string]string{}
	for _, n := range names {
		head, rest, _ := strings.Cut(string(out), "\n")
		var id string
		var size int
		if _, err := fmt.Sscanf(head, "%s blob %d", &id, &size); err != nil || len(rest) <= size {
			return fmt.Errorf("git cat-file --batch answers %q for %s", head, n)
		}
		w.files[n], out = rest[:size], []byte(rest[size+1:])
	}
	return nil
}

func sslPaths(numstat string) error {
	var got, want []string
	for _, l := range strings.Split(strings.TrimSuffix(numstat, "\n"), "\n") {
		got = append(got, l[strings.LastIndex(l, "\t")+1:])
	}
	for f := range sslTable {
		want = append(want, f)
	}
	slices.Sort(got)
	slices.Sort(want)
	return sabSame("the changed paths", got, want...)
}

func (w *sslWorld) limited(p sslPair) error {
	var errs []error
	for f, places := range sslTable {
		if err := sslLimited(w.files[p.x+":"+f], places); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f, err))
		}
	}
	return errors.Join(errs...)
}

func (w *sslWorld) defaults(p sslPair) error {
	for _, rev := range []string{p.b, p.x} {
		if err := sslDefaults(w.files[rev+":"+sslLocal]); err != nil {
			return fmt.Errorf("at %s: %w", rev[:8], err)
		}
	}
	return nil
}

func (w *sslWorld) kept(p sslPair) error {
	for f := range sslTable {
		n, err := sslKeeps(w.files[p.b+":"+f], w.files[p.x+":"+f])
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		fmt.Printf("    | %d assertion lines kept in %s\n", n, filepath.Base(f))
	}
	return nil
}

func (w *sslWorld) live() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	head, err := w.s.gh("pr", "view", strconv.Itoa(sslPR), "--repo", mcrSlug, "--json", "headRefOid", "-q", ".headRefOid")
	if err != nil {
		return err
	}
	if head = strings.TrimSpace(head); head != sslHead {
		return fmt.Errorf("PR #%d's head is %s, the other scenarios check out %s", sslPR, head, sslHead)
	}
	w.s.pr = sslPR
	return w.fetched()
}

func (w *sslWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	w.block, err = sslParse(desc)
	return err
}

func (w *sslWorld) askGit() (err error) {
	if w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c3, sslHead); err != nil {
		return err
	}
	if w.blockB, err = w.s.git("merge-base", "origin/main", w.block.c3); err != nil {
		return err
	}
	w.numstat, err = w.s.git("diff", "--numstat", "origin/main..."+w.block.c3)
	return err
}

func InitializeScenario_evidence_record_repair_recovery_sandbox_start_limits_in_tests_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, ssl.kw)
	w := &sslWorld{s: ssl, pts: &ptsWorld{s: ssl}}
	step := func(text string, fn any) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	pairs := func(judge func(sslPair) error) func() error {
		return func() error { return errors.Join(judge(w.pairs[0]), judge(w.pairs[1])) }
	}

	// Scenario 1.
	step("two clean checkouts on the Windows lane host with lane Go 1.27.5, one of this stage's PR head and one of its merge base with origin/main", w.winCheckouts)
	step("outside each its own overlay, which go reads and which delays the launch stage by 8 s", w.winOverlays)
	step("(s3) runs once in each", w.winRuns)
	step(`the merge base exits 1 with one "--- FAIL:" line for each of the five tests P-260 names`, func() error { return sslFails(w.runs[0], sslFive...) })
	step(`the head exits 0 with one "--- PASS:" line for each of the five and for TestPwshExecutor, each at least 8 s long, so the delay was there`, func() error { return sslPasses(w.runs[1], sslLate, sslSix...) })

	// Scenario 2.
	step("this stage's PR head and its merge base with origin/main as X and B, and the squash commit and its parent as a second pair, with origin/main fetched", func() error {
		if err := w.fetched(); err != nil {
			return err
		}
		parent, err := w.s.git("rev-parse", "--verify", sslSquash+"^")
		w.pairs = []sslPair{{b: w.base, x: sslHead}, {b: strings.TrimSpace(parent), x: sslSquash}}
		return err
	})
	step(`"git diff --numstat B X" runs for each pair, leaving out this stage's e2e files, and the changed files and local.go are read at both`, w.readPairs)
	step("the only paths are the ten of P-260 (2)'s table", pairs(func(p sslPair) error { return sslPaths(p.numstat) }))
	step(`each place of that table passes "ProbeTimeout: time.Minute" and "LaunchTimeout: time.Minute" at X, and its two contexts are "2*time.Minute"`, pairs(w.limited))
	step(`DefaultProbeTimeout and DefaultLaunchTimeout are "5 * time.Second" at both`, pairs(w.defaults))
	step(`no added line holds "t.Skip"`, pairs(func(p sslPair) error { return bslNoSkip(p.diff) }))
	step("every t.Error, t.Errorf, t.Fatal, t.Fatalf and t.Skip line of B is still there at X", pairs(w.kept))

	// Scenario 3.
	step("this stage's PR, read live, whose head X is the one the other scenarios check out, with origin/main fetched", w.live)
	step("its Sandbox start limit repair (P-260) block, which names C3 and B", w.readBlock)
	step(`"git merge-base --is-ancestor <C3> <X>" and "git diff --numstat origin/main...<C3>" run`, w.askGit)
	step("C3 is X or an ancestor of it, and B is its merge base with origin/main", func() error {
		return errors.Join(ptsZero(w.ancestor), sabSame("the block's B", []string{w.block.b}, strings.TrimSpace(w.blockB)))
	})
	step("the numstat equals the one the block quotes", func() error { return w.block.numstat(w.numstat) })
	step(`the block quotes (s1) with exit code 0 on Windows and three "--- PASS:" lines for each of the five tests, 15 in all`, func() error { return w.block.s1() })
	step(`it quotes (s2) with exit code 0 on Windows and in WSL, and a "--- PASS: TestPwshExecutor" line on Windows`, func() error { return w.block.s2() })
	step(`it quotes (s3) with exit code 1 at B and 0 at C3, there with a "--- PASS:" line for each of the five tests and TestPwshExecutor`, func() error { return w.block.s3() })
	step(`it quotes (s4) with exit code 1 at B and 0 at C3, there with 0 lines of "cannot confine here"`, func() error { return w.block.s4() })
	step("its table gives the same seven exit codes, and it names no commit but C3 and B", func() error { return w.block.agrees() })

	// Scenario 4.
	step("two clean checkouts under /tmp of the lane machine's WSL distribution with bubblewrap and lane Go 1.27.5, one of this stage's PR head and one of its merge base with origin/main", w.wslCheckouts)
	step("beside each its own overlay, which go reads and which delays the launch stage by 8 s", w.wslOverlays)
	step("(s4) runs once in each", w.wslRuns)
	step("the merge base exits 1 with tests that failed, not with a build that failed", func() error { return sslFails(w.runs[0]) })
	step(`the head exits 0 with one "--- PASS:" line for TestPersistentRunsUnderWorkspaceWrite and for TestConfinedHookCannotWriteOutsideTheWorkspace, each at least 8 s long`, func() error { return sslPasses(w.runs[1], sslLate, sslLinux...) })
	step(`the head prints no line with "cannot confine here"`, func() error { return sslNoneHidden(w.runs[1]) })
	step("the checkouts and overlays under /tmp are gone", w.wslGone)
}

func TestE2E_evidence_record_repair_recovery_sandbox_start_limits_in_tests_on_main(t *testing.T) {
	kw, err := mcrKeywords(sslName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	tcrEnd, _ = t.Deadline() // bounds tcrGo; the same for every test of the binary
	ssl = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	sslLin = &sslLinuxRun{}
	suite := godog.TestSuite{
		Name:                sslName,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_sandbox_start_limits_in_tests_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_sandbox_start_limits_in_tests_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the sandbox start limit scenarios failed")
	}
}

// ---- the judges refuse what they must ----

const sslDraftOK = "ok  \tgithub.com/smartpcr/agent-plugin/src/harness/"

func sslDraftRun(cmd, status, took string, tests ...string) string {
	var b strings.Builder
	for _, t := range tests {
		fmt.Fprintf(&b, "--- %s: %s (%ss)\n", status, t, took)
	}
	for _, f := range strings.Fields(cmd) {
		if p, ok := strings.CutPrefix(f, "./"); ok && status == "PASS" {
			b.WriteString(sslDraftOK + p + "\t9.000s\n")
		}
	}
	return b.String()
}

func TestSslARunThatDidNotShowItsCaseIsRefused(t *testing.T) {
	passed := sslDraftRun(sslCmd3, "PASS", "9.10", sslSix...)
	failed := sslDraftRun(sslCmd3, "FAIL", "5.10", sslFive...)
	base := func(code int, out string) error { return sslFails(mcrRun{sslCmd3, out, code}, sslFive...) }
	head := func(code int, out string) error { return sslPasses(mcrRun{sslCmd3, out, code}, sslLate, sslSix...) }
	if err := errors.Join(base(1, failed), head(0, "--- SKIP: TestOther (0.01s)\n"+passed)); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"a merge base that passed":        base(0, passed),
		"a merge base that did not build": base(1, "FAIL\tx [build failed]\nFAIL\n"),
		"a merge base that panicked":      base(1, failed+"panic: x\n"),
		"four of five failed":             base(1, sabSwap(failed, "FAIL: TestBashExecutor", "SKIP: TestBashExecutor")),
		"a head that failed":              head(1, failed),
		"a head without the delay":        head(0, sabSwap(passed, "TestPwshExecutor (9.10s)", "TestPwshExecutor (2.29s)")),
		"a skip of a named test":          head(0, sabSwap(passed, "PASS: TestPwshExecutor", "SKIP: TestPwshExecutor")),
		"a package that did not run":      head(0, sabSwap(passed, sslDraftOK+"internal/context/tmux\t9.000s\n", "")),
		"a hidden test":                   sslNoneHidden(mcrRun{out: "    x_test.go:5: bubblewrap cannot confine here\n"}),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSslAWeakenedFileIsRefused(t *testing.T) {
	const file = "package x\n\nfunc start(t *testing.T) {\n\ts, err := local.New(bg, local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, nil)\n" +
		"\tctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n"
	places := []sslPlace{{"start", []string{""}, true}}
	_, err := sslKeeps(file, file)
	if err := errors.Join(err, sslLimited(file, places)); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{
		"one limit":               sabSwap(file, ", LaunchTimeout: time.Minute", ""),
		"another limit":           sabSwap(file, "ProbeTimeout: time.Minute", "ProbeTimeout: 5 * time.Second"),
		"the limits in a comment": sabSwap(file, "{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, nil)", "{}, nil) // ProbeTimeout: time.Minute, LaunchTimeout: time.Minute"),
		"a short context":         sabSwap(file, "2*time.Minute", "30*time.Second"),
	} {
		if sslLimited(src, places) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := sslKeeps(file, sabSwap(file, "t.Fatal(err)", "t.Log(err)")); err == nil {
		t.Error("an assertion gone: accepted")
	}
	if sslDefaults("\tDefaultProbeTimeout  = time.Minute\n\tDefaultLaunchTimeout = 5 * time.Second\n") == nil {
		t.Error("another product default: accepted")
	}
}

func sslDraft(c3, base, numstat string) string {
	var s strings.Builder
	fmt.Fprintf(&s, "## [impl] x\n\n%s\n\n- C3 (proved commit): `%s`\n- B (merge base of C3 with `origin/main`): `%s`\n\n", sslHeading, c3, base)
	fmt.Fprintf(&s, "### Files changed\n\n`git diff --numstat origin/main...%s`\n\n```text\n%s```\n\n### Runs\n\n", c3, numstat)
	for _, r := range []string{"(s1) | Windows | C3 | 0 | 0 | 63 s | 0", "(s2) | Windows | C3 | 0 | 0 | 309 s | 0", "(s2) | WSL | C3 | 0 | 0 | 63 s | 0",
		"(s3) | Windows | B | 1 | 1 | 100 s | 0", "(s3) | Windows | C3 | 0 | 0 | 297 s | 0", "(s4) | WSL | B | 1 | 1 | 389 s | 9", "(s4) | WSL | C3 | 0 | 0 | 555 s | 0"} {
		s.WriteString("| " + r + " |\n")
	}
	part := func(id, cmd string) { fmt.Fprintf(&s, "\n### (%s)\n\n`%s`\n", id, cmd) }
	quote := func(intro, out string) { fmt.Fprintf(&s, "\n%s:\n\n```text\n%s```\n", intro, out) }
	part("s1", sslCmd1)
	quote("Windows, C3, exit code 0", sslDraftRun(sslCmd1, "PASS", "1.50", slices.Concat(sslFive, sslFive, sslFive)...))
	part("s2", sslCmd2)
	quote("Windows, C3, exit code 0", sslDraftRun(sslCmd2, "PASS", "1.50", sslPwsh))
	quote("WSL, C3, exit code 0", sslDraftRun(sslCmd2, "PASS", ""))
	part("s3", sslCmd3)
	quote("Windows, B, exit code 1", sslDraftRun(sslCmd3, "FAIL", "5.10", sslFive...))
	quote("Windows, C3, exit code 0", sslDraftRun(sslCmd3, "PASS", "9.10", sslSix...))
	part("s4", sslCmd4)
	quote("WSL, B, exit code 1", sslDraftRun(sslCmd4, "FAIL", "5.00", "TestX"))
	quote("WSL, C3, exit code 0", sslDraftRun(sslCmd4, "PASS", "9.20", sslLinux...))
	return s.String()
}

func TestSslABlockThatDoesNotProveTheRepairIsRefused(t *testing.T) {
	const numstat = "6\t2\ta_test.go\n5\t2\tb_test.go\n"
	c3, base := strings.Repeat("c", 40), strings.Repeat("b", 40)
	good := sslDraft(c3, base, numstat)
	judge := func(desc string) error {
		b, err := sslParse(desc)
		if err != nil {
			return err
		}
		return errors.Join(b.numstat(numstat), b.s1(), b.s2(), b.s3(), b.s4(), b.agrees())
	}
	for name, desc := range map[string]string{
		"the block":       good,
		"a later section": good + "\n## Filtered e2e command (P-195)\n\n```text\n" + strings.Repeat("e", 40) + "\nexit: 1\n```\n",
	} {
		if err := judge(desc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, swap := range map[string][]string{
		"no block":                      {sslHeading, "## Repair"},
		"the block twice":               {"## [impl] x\n", good},
		"no C3":                         {"- C3 (proved commit)", "- C3"},
		"another numstat":               {"5\t2\tb_test.go", "6\t2\tb_test.go"},
		"the numstat of another commit": {"origin/main..." + c3, "origin/main..." + base},
		"another command":               {"`" + sslCmd1, "`" + strings.Replace(sslCmd1, "-count=3", "-count=1", 1)},
		"14 passes":                     {"--- PASS: TestBashExecutor (1.50s)\n", ""},
		"no pass of TestPwshExecutor":   {"--- PASS: TestPwshExecutor (1.50s)\n", ""},
		"no (s2) in WSL":                {"WSL, C3, exit code 0:", "In WSL:"},
		"a merge base that passed":      {"Windows, B, exit code 1", "Windows, B, exit code 0"},
		"(s3) without the delay":        {"TestBashExecutor (9.10s)", "TestBashExecutor (1.10s)"},
		"(s4) with a hidden test":       {"--- PASS: " + sslLinux[0], "    x_test.go:5: cannot confine here\n--- PASS: " + sslLinux[0]},
		"a table that disagrees":        {"(s3) | Windows | C3 | 0", "(s3) | Windows | C3 | 1"},
		"a table with a hidden test":    {"555 s | 0", "555 s | 9"},
		"a commit nobody explains":      {"### Runs\n", "### Runs\n\nAlso run at `" + strings.Repeat("e", 40) + "`.\n"},
	} {
		if judge(sabSwap(good, swap...)) == nil {
			t.Errorf("%s: read as the proof", name)
		}
	}
}
