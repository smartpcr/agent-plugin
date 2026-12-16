package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// chgModule is the module path of the changed-coverage fixture.
const chgModule = "example.com/chg"

// chgSource is package name with n functions F0..F(n-1) of one statement each, so
// a test that calls k of them covers k of n statements.
func chgSource(name string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// Package %s is a changed-coverage fixture.\npackage %s\n", name, name)
	for i := range n {
		fmt.Fprintf(&b, "\nfunc F%d() int { return %d }\n", i, i)
	}
	return b.String()
}

// chgTest is a test file of package name that calls F<from>..F<to-1> of the
// package imp, or of its own package when imp is empty.
func chgTest(name, imp string, from, to int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\nimport (\n\t\"testing\"\n", name)
	qual := ""
	if imp != "" {
		fmt.Fprintf(&b, "\n\t%q\n", imp)
		qual = path.Base(imp) + "."
	}
	b.WriteString(")\n\nfunc TestCalls(t *testing.T) {\n")
	for i := from; i < to; i++ {
		fmt.Fprintf(&b, "\t_ = %sF%d()\n", qual, i)
	}
	b.WriteString("}\n")
	return b.String()
}

// chgGit runs git in root with a fixed identity and returns its output.
func chgGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	full := append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// newChgRepo writes the fixture module example.com/chg with files at the root of
// a git repository under t.TempDir() and commits it as the branch base.
func newChgRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"go.mod": "module " + chgModule + "\n\ngo 1.27.5\n"})
	writeFiles(t, root, files)
	chgGit(t, root, "init", "-q")
	chgGit(t, root, "add", "-A")
	chgGit(t, root, "commit", "-q", "-m", "base")
	chgGit(t, root, "branch", "base")
	return root
}

// chgBranch makes branch name from base, applies change and commits it, even when
// it changes nothing.
func chgBranch(t *testing.T, root, name string, change func()) {
	t.Helper()
	chgGit(t, root, "checkout", "-q", "-B", name, "base")
	if change != nil {
		change()
	}
	chgGit(t, root, "add", "-A")
	chgGit(t, root, "commit", "-q", "--allow-empty", "-m", name)
}

// chgTouch appends a comment to the file rel of root.
func chgTouch(t *testing.T, root, rel string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(data, "\n// changed on the branch\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
}

// countChangedRuns replaces changedCoverRun for the test with a wrapper that counts
// the test binaries built and run.
func countChangedRuns(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	orig := changedCoverRun
	changedCoverRun = func(c *Config, ctx context.Context, w io.Writer, mod string, pkg goPackage, bin, covdir string) error {
		n.Add(1)
		return orig(c, ctx, w, mod, pkg, bin, covdir)
	}
	t.Cleanup(func() { changedCoverRun = orig })
	return &n
}

// reuseChangedBinaries replaces changedCoverRun for the test with one that builds
// each package's test binary once and runs that build every later time, so a
// test whose branches change no Go file pays for each build once.
func reuseChangedBinaries(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	built := map[string]string{}
	orig := changedCoverRun
	changedCoverRun = func(c *Config, ctx context.Context, w io.Writer, mod string, pkg goPackage, bin, covdir string) error {
		cached, ok := built[pkg.ImportPath]
		if !ok {
			cached = filepath.Join(dir, strconv.Itoa(len(built))+"-"+filepath.Base(bin))
			if err := c.buildCoverBinary(ctx, w, mod, pkg, cached); err != nil {
				return err
			}
			built[pkg.ImportPath] = cached
		}
		return c.runCoverBinary(ctx, w, pkg, cached, covdir)
	}
	t.Cleanup(func() { changedCoverRun = orig })
}

// setCoverageDebt replaces CoverageDebt for the test.
func setCoverageDebt(t *testing.T, debt map[string]int) {
	t.Helper()
	orig := CoverageDebt
	CoverageDebt = debt
	t.Cleanup(func() { CoverageDebt = orig })
}

// runChangedCmd runs "harness-gate changed-coverage --root root --base base extra..."
// in the process and returns its standard output and exit code.
func runChangedCmd(t *testing.T, root string, extra ...string) (string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	args := append([]string{"changed-coverage", "--root", root, "--base", "base"}, extra...)
	code := run(context.Background(), args, &stdout, &stderr)
	if code == 2 {
		t.Fatalf("changed-coverage: usage or setup error\n%s%s", stdout.String(), stderr.String())
	}
	t.Logf("changed-coverage %s: exit %d\n%s", strings.Join(extra, " "), code, stdout.String())
	return stdout.String(), code
}

// chgLine is the result line of pkg (a package of the fixture) in out, or "".
func chgLine(out, pkg string) string {
	prefix := "changed-coverage: " + chgModule + "/" + pkg + " "
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

func TestChangedCoverageRunsNothingWithoutAChange(t *testing.T) {
	requireSelfGate(t)
	files := map[string]string{
		"a/a.go":          chgSource("a", 2),
		"a/a_test.go":     chgTest("a", "", 0, 1),
		"notes/readme.md": "Notes of the fixture; no Go package here.\n",
	}
	for _, tc := range []struct {
		name   string
		change func(root string)
	}{
		{"no changed path", nil},
		{"a file in a directory without a package", func(root string) {
			writeFiles(t, root, map[string]string{"notes/readme.md": "Changed notes.\n"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := countChangedRuns(t)
			root := newChgRepo(t, files)
			chgBranch(t, root, "branch", func() {
				if tc.change != nil {
					tc.change(root)
				}
			})
			out, code := runChangedCmd(t, root)
			if code != 0 || out != "changed-coverage: no changed package\n" {
				t.Errorf("exit %d, output %q; want 0 and only the no-changed-package line", code, out)
			}
			if n := runs.Load(); n != 0 {
				t.Errorf("%d test binaries built and run, want 0", n)
			}
		})
	}
}

func TestChangedCoverageMeasuresBothSidesOfAMove(t *testing.T) {
	requireSelfGate(t)
	root := newChgRepo(t, map[string]string{
		"a/a.go":    chgSource("a", 1),
		"a/util.go": "package a\n\n// Util is moved to b on the branch.\nfunc Util() int { return 1 }\n",
	})
	chgBranch(t, root, "branch", func() {
		if err := os.MkdirAll(filepath.Join(root, "b"), 0o755); err != nil {
			t.Fatal(err)
		}
		chgGit(t, root, "mv", "a/util.go", "b/util.go")
	})
	if got := strings.TrimSpace(chgGit(t, root, "diff", "--name-only", "-M", "base")); got != "b/util.go" {
		t.Fatalf("git diff --name-only with rename detection = %q, want only b/util.go", got)
	}
	out, _ := runChangedCmd(t, root)
	for _, pkg := range []string{"a", "b"} {
		if chgLine(out, pkg) == "" {
			t.Errorf("package %s of the move is not printed:\n%s", pkg, out)
		}
	}
}

// TestChangedCoverageTakesPathsRelativeToARootBelowTheTopLevel: with --root a
// module in a subdirectory of its git repository, the changed paths are taken
// relative to the root, and a path outside it (p/p.go at the top level, which
// reads as the root's package p) changes no package of the root.
func TestChangedCoverageTakesPathsRelativeToARootBelowTheTopLevel(t *testing.T) {
	requireSelfGate(t)
	top := t.TempDir()
	root := filepath.Join(top, "src", "mod")
	writeFiles(t, root, map[string]string{
		"go.mod":      "module " + chgModule + "\n\ngo 1.27.5\n",
		"p/p.go":      chgSource("p", 1),
		"p/p_test.go": chgTest("p", "", 0, 1),
	})
	writeFiles(t, top, map[string]string{"p/p.go": chgSource("p", 1)})
	chgGit(t, top, "init", "-q")
	chgGit(t, top, "add", "-A")
	chgGit(t, top, "commit", "-q", "-m", "base")
	chgGit(t, top, "branch", "base")

	runs := countChangedRuns(t)
	chgBranch(t, top, "outside", func() { chgTouch(t, top, "p/p.go") })
	out, code := runChangedCmd(t, root)
	if code != 0 || out != "changed-coverage: no changed package\n" {
		t.Errorf("a change outside the root: exit %d, output %q; want 0 and only the no-changed-package line", code, out)
	}
	if n := runs.Load(); n != 0 {
		t.Errorf("a change outside the root: %d test binaries built and run, want 0", n)
	}

	chgBranch(t, top, "inside", func() { chgTouch(t, root, "p/p.go") })
	out, code = runChangedCmd(t, root)
	if want := "changed-coverage: example.com/chg/p 100% floor 85 complete"; code != 0 || chgLine(out, "p") != want {
		t.Errorf("a change under the root: exit %d, p's line %q; want 0 and %q", code, chgLine(out, "p"), want)
	}
}

func TestChangedCoverageFailsAPackageUnderItsFloor(t *testing.T) {
	requireSelfGate(t)
	runs := countChangedRuns(t)
	root := newChgRepo(t, map[string]string{
		"p/p.go":      chgSource("p", 4),
		"p/p_test.go": chgTest("p", "", 0, 2),
		"y/y.go":      chgSource("y", 1),
		"y/y_test.go": chgTest("y", "", 0, 1),
	})
	chgBranch(t, root, "branch", func() { chgTouch(t, root, "p/p.go") })
	out, code := runChangedCmd(t, root)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if want := "changed-coverage: example.com/chg/p 50% floor 85 complete"; chgLine(out, "p") != want {
		t.Errorf("p's line = %q, want %q", chgLine(out, "p"), want)
	}
	if !strings.Contains(out, "\texample.com/chg/p: 50% < 85% of statements") {
		t.Errorf("the failure does not name p:\n%s", out)
	}
	if n := runs.Load(); n != 2 {
		t.Errorf("%d test binaries run, want every one of the module's 2", n)
	}
}

func TestChangedCoverageCountsOtherTestBinaries(t *testing.T) {
	requireSelfGate(t)
	root := newChgRepo(t, map[string]string{
		"q/q.go":      chgSource("q", 10),
		"y/y.go":      chgSource("y", 1),
		"y/y_test.go": chgTest("y", "", 0, 1),
		"z/z.go":      "// Package z tests q.\npackage z\n",
		"z/z_test.go": chgTest("z", chgModule+"/q", 0, 9),
	})
	chgBranch(t, root, "branch", func() { chgTouch(t, root, "q/q.go") })
	out, code := runChangedCmd(t, root)
	if code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
	// z, whose test binary depends on q, runs before y, which comes first in go list.
	if want := "changed-coverage: example.com/chg/q >= 90% floor 85 partial (1 of 2 test binaries)"; chgLine(out, "q") != want {
		t.Errorf("q's line = %q, want %q", chgLine(out, "q"), want)
	}
}

// partialFixture has p at 37 of 43 statements (86%) from its own tests and 40 of
// 43 (93%) with z's.
var partialFixture = map[string]string{
	"p/p.go":      chgSource("p", 43),
	"p/p_test.go": chgTest("p", "", 0, 37),
	"z/z.go":      "// Package z tests p.\npackage z\n",
	"z/z_test.go": chgTest("z", chgModule+"/p", 37, 40),
}

func TestChangedCoveragePartialAndCompleteFigures(t *testing.T) {
	requireSelfGate(t)
	reuseChangedBinaries(t)
	root := newChgRepo(t, partialFixture)
	chgBranch(t, root, "branch", func() { chgTouch(t, root, "p/p.go") })

	out, code := runChangedCmd(t, root)
	line := chgLine(out, "p")
	if code != 0 || !strings.HasSuffix(line, " floor 85 partial (1 of 2 test binaries)") {
		t.Errorf("exit %d, p's line %q; want 0 and a partial figure after 1 of 2 binaries", code, line)
	}
	var pct float64
	if _, err := fmt.Sscanf(line, "changed-coverage: example.com/chg/p >= %g%%", &pct); err != nil || pct < CoverageFloor || pct > 93 {
		t.Errorf("partial figure of %q = %v (%v), want between %d%% and 93%%", line, pct, err, CoverageFloor)
	}

	out, code = runChangedCmd(t, root, "--complete")
	if want := "changed-coverage: example.com/chg/p 93% floor 85 complete"; code != 0 || chgLine(out, "p") != want {
		t.Errorf("--complete: exit %d, p's line %q; want 0 and %q", code, chgLine(out, "p"), want)
	}
	cov, err := newTestConfig(t, root).moduleCoverage(context.Background(), io.Discard, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, pc := range cov {
		if pc.Package == chgModule+"/p" && formatPercent(pc.Percent()) != "93" {
			t.Errorf("moduleCoverage's figure of p = %s%%, want the 93%% changed-coverage printed", formatPercent(pc.Percent()))
		}
	}
}

func TestChangedCoverageHoldsADebtPin(t *testing.T) {
	requireSelfGate(t)
	setCoverageDebt(t, map[string]int{chgModule + "/pa": 50, chgModule + "/pb": 60, chgModule + "/pc": 50})
	root := newChgRepo(t, map[string]string{
		"pa/pa.go":      chgSource("pa", 4),
		"pa/pa_test.go": chgTest("pa", "", 0, 2),
		"pb/pb.go":      chgSource("pb", 4),
		"pb/pb_test.go": chgTest("pb", "", 0, 2),
		"pc/pc.go":      chgSource("pc", 10),
		"pc/pc_test.go": chgTest("pc", "", 0, 5),
		"y/y.go":        chgSource("y", 1),
		"y/y_test.go":   chgTest("y", "", 0, 1),
		"z/z.go":        "// Package z tests pc.\npackage z\n",
		"z/z_test.go":   chgTest("z", chgModule+"/pc", 5, 9),
	})
	chgBranch(t, root, "branch", func() {
		for _, f := range []string{"pa/pa.go", "pb/pb.go", "pc/pc.go"} {
			chgTouch(t, root, f)
		}
	})
	out, code := runChangedCmd(t, root)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	for pkg, want := range map[string]string{
		"pa": "changed-coverage: example.com/chg/pa 50% floor 50 complete",
		"pb": "changed-coverage: example.com/chg/pb 50% floor 60 complete",
		// pc's own tests reach its pin only; z's binary, the 4th of 5, lifts it to 90%.
		"pc": "changed-coverage: example.com/chg/pc >= 90% floor 50 partial (4 of 5 test binaries)",
	} {
		if got := chgLine(out, pkg); got != want {
			t.Errorf("%s's line = %q, want %q", pkg, got, want)
		}
	}
	removePC := "example.com/chg/pc: 90% reaches 85%; remove its CoverageDebt entry"
	for _, want := range []string{"\texample.com/chg/pb: 50% < 60% of statements", "\t" + removePC} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\texample.com/chg/pa:") {
		t.Errorf("pa, at its pin, failed:\n%s", out)
	}
}

func TestChangedCoverageLeavesAPackageUnjudgedAtTheLimit(t *testing.T) {
	runs := countChangedRuns(t)
	root := newChgRepo(t, map[string]string{
		"p/p.go":      chgSource("p", 4),
		"p/p_test.go": chgTest("p", "", 0, 2),
	})
	chgBranch(t, root, "branch", func() { chgTouch(t, root, "p/p.go") })
	cfg, mods, err := discoverChanged(context.Background(), root, "base")
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) != 1 || len(mods[0].Changed) != 1 || mods[0].Changed[0].ImportPath != chgModule+"/p" {
		t.Fatalf("discovery found %+v, want only %s/p", mods, chgModule)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	var out bytes.Buffer
	code := reportChanged(&out, cfg.runChanged(ctx, io.Discard, mods, false))
	if want := "changed-coverage: example.com/chg/p not judged (limit)\n"; code != 0 || out.String() != want {
		t.Errorf("exit %d, output %q; want 0 and %q", code, out.String(), want)
	}
	if n := runs.Load(); n != 0 {
		t.Errorf("%d test binaries built and run after the deadline, want 0", n)
	}
}

func TestChangedCoverageStopsDuringDiscovery(t *testing.T) {
	runs := countChangedRuns(t)
	root := newChgRepo(t, map[string]string{
		"p/p.go":      chgSource("p", 4),
		"p/p_test.go": chgTest("p", "", 0, 2),
	})
	chgBranch(t, root, "branch", func() { chgTouch(t, root, "p/p.go") })
	out, code := runChangedCmd(t, root, "--limit", "1ns")
	if want := "changed-coverage: not judged (limit during discovery)\n"; code != 0 || out != want {
		t.Errorf("exit %d, output %q; want 0 and %q", code, out, want)
	}
	if n := runs.Load(); n != 0 {
		t.Errorf("%d test binaries built and run, want 0", n)
	}
}

// TestChangedCoverageBoundsDiscoveryWithAHeldPipe: the go command the toolchain
// probe runs leaves a child holding its output pipe for about a minute, so ending
// the go process at the deadline does not close the pipe; the command still prints
// the discovery line and returns within 30 seconds of its --limit.
func TestChangedCoverageBoundsDiscoveryWithAHeldPipe(t *testing.T) {
	requireSelfGate(t)
	root := newChgRepo(t, map[string]string{"p/p.go": chgSource("p", 1)})
	fake := t.TempDir()
	name, script := "go", "#!/bin/sh\nsleep 60 &\nwait\n"
	if runtime.GOOS == "windows" {
		// The child leaves the fixture directory so it does not hold it open for
		// t.TempDir's cleanup.
		name, script = "go.bat", "@cd /d \"%SystemRoot%\"\r\n@ping -n 61 127.0.0.1\r\n"
	}
	if err := os.WriteFile(filepath.Join(fake, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	const limit = 3 * time.Second
	start := time.Now()
	out, code := runChangedCmd(t, root, "--limit", limit.String())
	if took := time.Since(start); took > limit+30*time.Second {
		t.Errorf("the command returned %s after it started, want at most its limit %s plus 30s", took, limit)
	}
	if want := "changed-coverage: not judged (limit during discovery)\n"; code != 0 || out != want {
		t.Errorf("exit %d, output %q; want 0 and %q", code, out, want)
	}
}

// chgMarkerEnv names the file the sleeping fixture test writes its process id to
// when it starts.
const chgMarkerEnv = "CHG_FIXTURE_MARKER"

func TestChangedCoverageEndsARunningBinaryAtTheLimit(t *testing.T) {
	requireSelfGate(t)
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv(chgMarkerEnv, marker)
	root := newChgRepo(t, map[string]string{
		"s/s.go": chgSource("s", 2),
		"s/s_test.go": `package s

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func TestSleeps(t *testing.T) {
	m := os.Getenv("` + chgMarkerEnv + `")
	if err := os.WriteFile(m+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(m+".tmp", m); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Minute)
}
`,
	})
	chgBranch(t, root, "branch", func() { chgTouch(t, root, "s/s.go") })
	cfg, mods, err := discoverChanged(context.Background(), root, "base")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan []changedResult, 1)
	go func() { done <- cfg.runChanged(ctx, io.Discard, mods, false) }()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	start := time.After(5 * time.Minute)
	pid := 0
	for pid == 0 {
		select {
		case <-tick.C:
			if data, err := os.ReadFile(marker); err == nil {
				if pid, err = strconv.Atoi(string(data)); err != nil {
					t.Fatalf("marker %q: %v", data, err)
				}
			}
		case res := <-done:
			t.Fatalf("the runs returned before the fixture test started: %+v", res)
		case <-start:
			t.Fatal("the fixture test did not start within 5 minutes")
		}
	}
	cancel()
	cancelled := time.Now()
	var res []changedResult
	select {
	case res = <-done:
	case <-time.After(2 * time.Minute):
		t.Fatal("the runs did not return within 2 minutes of the cancellation")
	}
	if took := time.Since(cancelled); took > 30*time.Second {
		t.Errorf("the runs returned %s after the cancellation, want at most 30s", took)
	}
	if processAlive(pid) {
		t.Errorf("the fixture's test process %d is still running", pid)
	}
	var out bytes.Buffer
	code := reportChanged(&out, res)
	if want := "changed-coverage: example.com/chg/s not judged (limit)\n"; code != 0 || out.String() != want {
		t.Errorf("exit %d, output %q; want 0 and %q", code, out.String(), want)
	}
}

func TestChangedCoverageAgreesWithTheCoverageGate(t *testing.T) {
	requireSelfGate(t)
	// q is pinned below 85% and measured above it, so the gate asks for its entry's
	// removal.
	setCoverageDebt(t, map[string]int{chgModule + "/n": 50, chgModule + "/q": 50})
	reuseChangedBinaries(t)
	var zTest strings.Builder
	zTest.WriteString("package z\n\nimport (\n\t\"testing\"\n\n\t\"example.com/chg/q\"\n\t\"example.com/chg/r\"\n)\n\nfunc TestCalls(t *testing.T) {\n")
	for i := range 9 {
		fmt.Fprintf(&zTest, "\t_ = q.F%d()\n", i)
	}
	for i := 37; i < 40; i++ {
		fmt.Fprintf(&zTest, "\t_ = r.F%d()\n", i)
	}
	zTest.WriteString("}\n")
	root := newChgRepo(t, map[string]string{
		"n/n.go":      chgSource("n", 4), // pinned at 50, at 50%
		"n/n_test.go": chgTest("n", "", 0, 2),
		"p/p.go":      chgSource("p", 4), // 50%
		"p/p_test.go": chgTest("p", "", 0, 2),
		"q/q.go":      chgSource("q", 10), // pinned at 50, no tests, 90% from z
		"r/r.go":      chgSource("r", 43), // 86% from its own tests, 93% with z
		"r/r_test.go": chgTest("r", "", 0, 37),
		"z/z.go":      chgSource("z", 1), // 0%
		"z/z_test.go": zTest.String(),
	})
	cov, err := newTestConfig(t, root).moduleCoverage(context.Background(), io.Discard, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cov) != 5 {
		t.Fatalf("moduleCoverage measured %d packages, want 5: %+v", len(cov), cov)
	}
	for _, gate := range cov {
		name := path.Base(gate.Package)
		t.Run(name, func(t *testing.T) {
			// A file of the package that is not Go source changes the package and leaves
			// the compiled tree as it was, so reuseChangedBinaries applies.
			chgBranch(t, root, "change-"+name, func() {
				writeFiles(t, root, map[string]string{name + "/CHANGES": "changed on the branch\n"})
			})
			cfg, mods, err := discoverChanged(context.Background(), root, "base")
			if err != nil {
				t.Fatal(err)
			}
			gateErr := CheckCoverageDebt([]PackageCoverage{gate}, CoverageDebt, runtime.GOOS)
			for _, complete := range []bool{false, true} {
				res := cfg.runChanged(context.Background(), io.Discard, mods, complete)
				if len(res) != 1 || res[0].Package != gate.Package || res[0].Reason != "" {
					t.Fatalf("complete=%v: results %+v, want one judged %s", complete, res, gate.Package)
				}
				if (res[0].Err == nil) != (gateErr == nil) {
					t.Errorf("complete=%v: %s; the coverage gate's verdict is %v", complete, res[0].line(), gateErr)
				}
				if !complete {
					continue
				}
				floor := CoverageFloor
				if pin, ok := DebtPin(CoverageDebt, gate.Package, runtime.GOOS); ok {
					floor = pin
				}
				if want := fmt.Sprintf("changed-coverage: %s %s%% floor %d complete", gate.Package, formatPercent(gate.Percent()), floor); res[0].line() != want {
					t.Errorf("--complete line = %q, want the coverage gate's figure: %q", res[0].line(), want)
				}
			}
		})
	}
}
