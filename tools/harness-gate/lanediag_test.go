package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck"
)

const diagPkg = repoImportPrefix + "src/m/p"

// diagRepo makes a repository whose base commit holds the module src/m and whose
// head commit adds src/m/q; it returns worktrees of both and their SHAs. The
// commits' dates are fixed, so every repository it makes holds the same two
// commits: a subtest with a repository of its own can use a case table that names
// the SHAs of its parent's.
func diagRepo(t testing.TB) (head, base, headSHA, baseSHA string) {
	t.Helper()
	root := t.TempDir()
	head, base = filepath.Join(root, "head"), filepath.Join(root, "base")
	git := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE=2026-12-11T08:00:00Z", "GIT_COMMITTER_DATE=2026-12-11T08:00:00Z")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(file, text string) {
		p := filepath.Join(head, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/m/go.mod", "module "+repoImportPrefix+"src/m\n")
	write("src/harness/go.mod", "module "+repoImportPrefix+"src/harness\n\ngo "+modcheck.Floor+"\n")
	write("src/m/p/p.go", "package p\n")
	write("src/m/p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) {}\n")
	git(head, "init", "-q")
	git(head, "add", "-A")
	git(head, "commit", "-q", "-m", "base")
	baseSHA = git(head, "rev-parse", "HEAD")
	git(head, "worktree", "add", "-q", "--detach", base, baseSHA)
	git(head, "update-ref", "refs/remotes/origin/main", baseSHA)
	write("src/m/q/q.go", "package q\n")
	git(head, "add", "-A")
	git(head, "commit", "-q", "-m", "head")
	return head, base, git(head, "rev-parse", "HEAD"), baseSHA
}

// diagPool holds diagRepo repositories that no test holds: a -count=100 run of a
// test making a fresh one per subtest spends most of its time in git and file
// creation on a loaded Windows host and passes go test's 10m default timeout.
// TestMain removes diagPoolRoot.
var (
	diagPoolMu   sync.Mutex
	diagPoolRoot string
	diagPool     [][4]string
)

// keptTB is a test whose TempDir lies under diagPoolRoot and outlives the test.
type keptTB struct {
	testing.TB
	root string
}

func (k keptTB) TempDir() string {
	dir, err := os.MkdirTemp(k.root, "repo-")
	if err != nil {
		k.Fatal(err)
	}
	return dir
}

// leasedDiagRepo is diagRepo's repository held by t alone until t ends: one the
// pool holds, or else a new one. lanediag's git calls change no file or commit,
// but its git status can rewrite a worktree's index, and a git status beside it
// then fails on Windows (exit 128), so parallel subtests lease one each. Each
// attempt refuses a worktree that is not clean, so a repository returned to the
// pool is as diagRepo made it. A test that failed does not return it.
func leasedDiagRepo(t *testing.T) (head, base, headSHA, baseSHA string) {
	t.Helper()
	diagPoolMu.Lock()
	var r [4]string
	if n := len(diagPool); n > 0 {
		r, diagPool = diagPool[n-1], diagPool[:n-1]
	}
	if diagPoolRoot == "" {
		dir, err := os.MkdirTemp("", "harness-gate-diag-")
		if err != nil {
			diagPoolMu.Unlock()
			t.Fatal(err)
		}
		diagPoolRoot = dir
	}
	root := diagPoolRoot
	diagPoolMu.Unlock()
	if r[0] == "" {
		r[0], r[1], r[2], r[3] = diagRepo(keptTB{t, root})
	}
	t.Cleanup(func() {
		if !t.Failed() {
			diagPoolMu.Lock()
			diagPool = append(diagPool, r)
			diagPoolMu.Unlock()
		}
	})
	return r[0], r[1], r[2], r[3]
}

// diagRecord writes a sealed Windows gate record of commit with output.
func diagRecord(t *testing.T, dir, commit string, output ...string) string {
	t.Helper()
	file := filepath.Join(dir, fmt.Sprintf("win-%s-20261211T0811Z.txt", commit[:7]))
	body := "harness-gate evidence record\ncommit: " + commit + "\n--- output ---\n" + strings.Join(output, "\n") + "\n--- end of output ---\nended: x\nexit: 1\n"
	if err := writeSealed(file, []byte(body)); err != nil {
		t.Fatal(err)
	}
	return file
}

// timedOut is the output of a package timeout of pkg with seed ("" for none).
func timedOut(pkg, seed string) []string {
	var out []string
	if seed != "" {
		out = append(out, "-test.shuffle "+seed)
	}
	return append(out, "panic: test timed out after 30m0s", "FAIL\t"+pkg+"\t1800.2s", "FAIL")
}

// ran is a diagnosis run whose sealed lanerun log ends with outcome after
// elapsed, and whose lanerun exit is that outcome.
func ran(outcome, output string, elapsed time.Duration) diagResult {
	lines := []string{"lanerun: lock x", "lanerun: acquired after 0.0 s", outcome}
	if strings.HasPrefix(outcome, "lanerun: not acquired") {
		lines = []string{"lanerun: lock x", outcome}
	}
	code, _ := laneLogOutcome(lines)
	return diagResult{lanerun: lines, exit: code, sealed: true, output: []byte(output), elapsed: elapsed, started: time.Unix(0, 0)}
}

// with returns r changed by f.
func with(r diagResult, f func(*diagResult)) diagResult {
	r.lanerun = slices.Clone(r.lanerun)
	f(&r)
	return r
}

var (
	passed    = ran("lanerun: exit 0", "ok  \t"+diagPkg+"\t12.0s", 30*time.Second)
	failedRun = ran("lanerun: exit 1", "--- FAIL: TestX\nFAIL\t"+diagPkg+"\t1.0s", time.Second)
	reproduce = ran("lanerun: exit 1", "panic: test timed out after 30m0s\nFAIL\t"+diagPkg+"\t1800.1s", 1800*time.Second)
	waitOver  = ran("lanerun: not acquired within 480m0s", "", 0)
	notEmpty  = ran("lanerun: tree not emptied: [7]", "", 0)
)

// fakeDiag is a lanediag whose runs come from queues by worktree.
func fakeDiag(head string, headRuns, baseRuns []diagResult, calls *[]string) *lanediag {
	return &lanediag{timeout: diagTimeout, passWithin: diagPassWithin, hold: diagHold, git: gitOut,
		run: func(_ context.Context, moduleDir string, goArgs []string, _ time.Duration) (diagResult, error) {
			q, where := &baseRuns, "base"
			if strings.HasPrefix(moduleDir, head) {
				q, where = &headRuns, "head"
			}
			*calls = append(*calls, where+" "+strings.Join(goArgs, " "))
			if len(*q) == 0 {
				return diagResult{}, fmt.Errorf("unexpected %s run", where)
			}
			r := (*q)[0]
			*q = (*q)[1:]
			return r, nil
		}}
}

func readClass(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSeal(b); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	return lines[:len(lines)-1]
}

// TestParsePackageResultsTakesTheSeedAndTimeoutOfEachPackage (P-44 (4)): a seed
// and a timeout panic belong to the next package result only.
func TestParsePackageResultsTakesTheSeedAndTimeoutOfEachPackage(t *testing.T) {
	got := parsePackageResults([]string{
		"-test.shuffle 11", "ok  \ta/one\t1.0s",
		"-test.shuffle 22", "panic: test timed out after 30m0s", "FAIL\ta/two\t1800.0s",
		"?   \ta/three\t[no test files]",
		"panic: test timed out after 30m0s\r", "FAIL\ta/four\t1800.0s",
		"--- FAIL: TestFive", "FAIL\ta/five [build failed]",
	}, 30*time.Minute)
	want := []pkgResult{
		{status: "ok", path: "a/one", rest: "\t1.0s", seed: "11"},
		{status: "FAIL", path: "a/two", rest: "\t1800.0s", seed: "22", timeout: true},
		{status: "?", path: "a/three", rest: "\t[no test files]", seed: "none"},
		{status: "FAIL", path: "a/four", rest: "\t1800.0s", seed: "none", timeout: true},
		{status: "FAIL", path: "a/five", rest: " [build failed]", seed: "none"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("parsePackageResults =\n%+v\nwant\n%+v", got, want)
	}
}

// TestLanediagClassesEveryTimeout (P-44 (5), (6), (10)): each package timeout is
// classed by its own runs, and the verdict is the one rule over all classes.
func TestLanediagClassesEveryTimeout(t *testing.T) {
	t.Parallel()
	other := repoImportPrefix + "src/m/o"
	tail := []string{"harness-gate: FAIL test (31m)", testGateFailed}
	for _, c := range []struct {
		name               string
		output             []string
		headRuns, baseRuns []diagResult
		classes            []string // "<class> <number of files>" per timeout
		verdict            string
		calls              []string
	}{
		{"pass on the commit is load", timedOut(diagPkg, "42"), []diagResult{passed}, nil,
			[]string{"load 1"}, verdictLoad, []string{"head test -tags= -race -shuffle=42 -count=1 -timeout 30m0s ./p"}},
		{"a pass over the bar goes to the base, which reproduces it: main", timedOut(diagPkg, "42"),
			[]diagResult{ran("lanerun: exit 0", string(passed.output), 901*time.Second)}, []diagResult{reproduce},
			[]string{"main 2"}, verdictNot, []string{"head test -tags= -race -shuffle=42 -count=1 -timeout 30m0s ./p", "base test -tags= -race -shuffle=42 -count=1 -timeout 30m0s ./p"}},
		{"a failure on the commit that the base passes is own", timedOut(diagPkg, "42"), []diagResult{failedRun}, []diagResult{passed},
			[]string{"own 2"}, verdictNot, nil},
		{"a kill at the hold deadline on the base is own", timedOut(diagPkg, "42"), []diagResult{failedRun}, []diagResult{ran("lanerun: killed at hold deadline 45m0s", "", time.Hour)},
			[]string{"own 2"}, verdictNot, nil},
		{"a timeout on the base that is then killed at the hold is own", timedOut(diagPkg, "42"), []diagResult{failedRun},
			[]diagResult{ran("lanerun: killed at hold deadline 45m0s", string(reproduce.output), time.Hour)},
			[]string{"own 2"}, verdictNot, nil},
		{"a pass on the commit without the lock acquired is not load", timedOut(diagPkg, "42"),
			[]diagResult{with(passed, func(r *diagResult) { r.lanerun = slices.Delete(r.lanerun, 1, 2) })}, []diagResult{passed},
			[]string{"own 2"}, verdictNot, nil},
		{"no seed runs the commit with -shuffle=on and is never load", timedOut(diagPkg, ""), []diagResult{passed}, []diagResult{reproduce},
			[]string{"main 2"}, verdictNot, []string{"head test -tags= -race -shuffle=on -count=1 -timeout 30m0s ./p", "base test -tags= -race -shuffle=on -count=1 -timeout 30m0s ./p"}},
		{"no seed, a pass on the commit and a pass on the base is own", timedOut(diagPkg, ""), []diagResult{passed}, []diagResult{passed},
			[]string{"own 2"}, verdictNot, nil},
		{"a wait expiry leaves that package and every later one undiagnosed", append(timedOut(diagPkg, "1"), timedOut(diagPkg, "2")...), []diagResult{waitOver}, nil,
			[]string{"undiagnosed 1", "undiagnosed 0"}, verdictUndiag, nil},
		{"an own class before the expiry decides the verdict", append(timedOut(diagPkg, "1"), timedOut(diagPkg, "2")...), []diagResult{failedRun, waitOver}, []diagResult{passed},
			[]string{"own 2", "undiagnosed 1"}, verdictNot, nil},
		{"load with a failure outside the diff", append(timedOut(diagPkg, "1"), "--- FAIL: TestO", "FAIL\t"+other+"\t2.0s"), []diagResult{passed}, nil,
			[]string{"load 1"}, verdictLoad, nil},
		{"load with a failure inside the diff", append(timedOut(diagPkg, "1"), "--- FAIL: TestQ", "FAIL\t"+repoImportPrefix+"src/m/q\t2.0s"), []diagResult{passed}, nil,
			[]string{"load 1"}, verdictNot, nil},
		{"load and main", append(timedOut(diagPkg, "1"), timedOut(diagPkg, "2")...), []diagResult{passed, failedRun}, []diagResult{reproduce},
			[]string{"load 1", "main 2"}, verdictLoad, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			head, base, headSHA, baseSHA := leasedDiagRepo(t)
			out := t.TempDir()
			record := diagRecord(t, out, headSHA, append(slices.Clone(c.output), tail...)...)
			var calls []string
			d := fakeDiag(head, c.headRuns, c.baseRuns, &calls)
			var stdout, stderr bytes.Buffer
			if code := d.attempt(context.Background(), record, "win", head, base, out, &stdout, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			lines := readClass(t, filepath.Join(out, fmt.Sprintf("class-win-%s-20261211T0811Z-a1.txt", headSHA[:7])))
			var got []string
			for _, l := range lines[1 : len(lines)-1] {
				f := strings.Fields(l)
				got = append(got, fmt.Sprintf("%s %d", f[2], len(f)-3))
			}
			if lines[0] != "attempt: 1" || !slices.Equal(got, c.classes) || lines[len(lines)-1] != c.verdict {
				t.Errorf("class file:\n%s\nwant classes %v and %s", strings.Join(lines, "\n"), c.classes, c.verdict)
			}
			if c.calls != nil && !slices.Equal(calls, c.calls) {
				t.Errorf("runs %q, want %q", calls, c.calls)
			}
			stdout.Reset()
			if code := checkIn(d, out, head).check(context.Background(), out, &stdout, &stderr); code != 0 {
				t.Errorf("--check exit %d: %s", code, stderr.String())
			}
			first := fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", headSHA[:7])
			wantBase := "-"
			if len(c.headRuns) == 0 {
				first, wantBase = strings.Replace(first, ".txt", "-base.txt", 1), baseSHA
			}
			diag, err := os.ReadFile(filepath.Join(out, first))
			if err != nil || checkSeal(diag) != nil {
				t.Fatalf("diagnosis 1: %v", err)
			}
			for _, want := range []string{"commit: " + headSHA + "\n", "lane record: " + filepath.Base(record) + "\n", "attempt: 1\n", "package: " + diagPkg + "\n", "base: " + wantBase + "\n", "lanerun: lock x\n", "command: CGO_ENABLED=1 GOFLAGS= GOWORK=off go -C ", "--- end of output ---\nexit: "} {
				if !strings.Contains(string(diag), want) {
					t.Errorf("diagnosis 1 lacks %q:\n%s", want, diag)
				}
			}
			// A merge-base run records the SHA it ran (P-44 (5) (b)).
			if b, err := os.ReadFile(filepath.Join(out, strings.Replace(first, ".txt", "-base.txt", 1))); err == nil && !strings.HasPrefix(string(b), "commit: "+baseSHA+"\n") {
				t.Errorf("merge-base diagnosis does not name the base:\n%s", b)
			}
		})
	}
}

// TestLanediagStopsOnALockOrTreeError (P-44 (2), (5) (c)): lanerun exit 123, or a
// run whose lanerun log is unsealed or disagrees with lanerun's own exit (a log
// failure), ends the attempt with no class file, however the log reads.
func TestLanediagStopsOnALockOrTreeError(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]diagResult{
		"tree not emptied":                  notEmpty,
		"an unsealed log saying exit 0":     with(passed, func(r *diagResult) { r.sealed = false }),
		"exit 0 in the log, lanerun exit 2": with(passed, func(r *diagResult) { r.exit = laneExitLog }),
		"the supervisor's exit 0, then the Windows lanerun's tree not emptied": with(passed, func(r *diagResult) {
			r.lanerun = []string{"lanerun: hold 44m0s", "lanerun: exit 0", "lanerun: lock x", "lanerun: acquired after 0.0 s", "lanerun: tree not emptied: [7]", "lanerun: exit 123"}
			r.exit = laneExitNotEmptied
		}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			head, base, headSHA, _ := leasedDiagRepo(t)
			out := t.TempDir()
			record := diagRecord(t, out, headSHA, append(timedOut(diagPkg, "1"), testGateFailed)...)
			var calls []string
			var stdout, stderr bytes.Buffer
			code := fakeDiag(head, []diagResult{run}, nil, &calls).attempt(context.Background(), record, "win", head, base, out, &stdout, &stderr)
			if code != 1 || !strings.Contains(stderr.String(), "lanediag: stopped: ") {
				t.Errorf("exit %d, stderr %s", code, stderr.String())
			}
			if ms, _ := filepath.Glob(filepath.Join(out, "class-*")); len(ms) != 0 {
				t.Errorf("class files %v after a stop", ms)
			}
			// A tree not emptied ends the lane on the commit for good (P-44 (7)).
			stderr.Reset()
			code = fakeDiag(head, []diagResult{passed}, nil, &calls).attempt(context.Background(), record, "win", head, base, out, &stdout, &stderr)
			if stop := slices.ContainsFunc(run.lanerun, func(l string) bool { return strings.HasPrefix(l, "lanerun: tree not emptied") }); stop != (code == 3 && strings.Contains(stderr.String(), "lanediag: stopped for good: diag-win-")) {
				t.Errorf("attempt after the stop: exit %d, stderr %s", code, stderr.String())
			}
		})
	}
}

// TestLanediagChecksItsWorktrees (P-33 (4), P-44 (5) (b)): the base must be the
// merge base of origin/main and the commit, and both worktrees clean; otherwise
// nothing runs and no file is written.
func TestLanediagChecksItsWorktrees(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, head, base, headSHA string) (string, string)
	}{
		{"the base is the commit", func(t *testing.T, head, base, headSHA string) (string, string) { return head, head }},
		{"origin/main is not the base's", func(t *testing.T, head, base, headSHA string) (string, string) {
			if out, err := exec.Command("git", "-C", head, "update-ref", "refs/remotes/origin/main", headSHA).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			return head, base
		}},
		{"a changed file in the head", func(t *testing.T, head, base, headSHA string) (string, string) {
			if err := os.WriteFile(filepath.Join(head, "src", "m", "p", "p.go"), []byte("package p // changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return head, base
		}},
		{"an untracked file in the base", func(t *testing.T, head, base, headSHA string) (string, string) {
			if err := os.WriteFile(filepath.Join(base, "src", "m", "p", "x.go"), []byte("package p\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return head, base
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			head, base, headSHA, _ := diagRepo(t)
			out := t.TempDir()
			record := diagRecord(t, out, headSHA, append(timedOut(diagPkg, "1"), testGateFailed)...)
			h, b := c.setup(t, head, base, headSHA)
			var calls []string
			var stdout, stderr bytes.Buffer
			code := fakeDiag(head, []diagResult{passed}, nil, &calls).attempt(context.Background(), record, "win", h, b, out, &stdout, &stderr)
			if code != 2 || len(calls) != 0 {
				t.Errorf("exit %d, runs %q, stderr %s", code, calls, stderr.String())
			}
			// Only the names a rejected attempt could write; the record
			// win-<sha7>-<stamp>.txt matches neither, whatever its SHA (P-77 (1) (a)).
			for _, glob := range []string{"diag-*-a1-*", "class-*-a1.txt"} {
				if ms, _ := filepath.Glob(filepath.Join(out, glob)); len(ms) != 0 {
					t.Errorf("files %v after a rejected worktree", ms)
				}
			}
		})
	}
}

// TestLanediagNumbersAttemptsAndKeepsItsBound (P-44 (5), (7), (10)).
func TestLanediagNumbersAttemptsAndKeepsItsBound(t *testing.T) {
	t.Parallel()
	head, base, headSHA, _ := diagRepo(t)
	out := t.TempDir()
	record := diagRecord(t, out, headSHA, append(timedOut(diagPkg, "1"), testGateFailed)...)
	attempt := func(headRuns ...diagResult) (int, string) {
		var calls []string
		var stdout, stderr bytes.Buffer
		code := fakeDiag(head, headRuns, nil, &calls).attempt(context.Background(), record, "win", head, base, out, &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	sha7 := headSHA[:7]
	if code, msg := attempt(passed); code != 0 || !strings.Contains(msg, "-a1.txt: "+verdictLoad) {
		t.Fatalf("attempt 1: %d %s", code, msg)
	}
	if code, msg := attempt(passed); code != 2 || !strings.Contains(msg, "lanediag: verdict final: "+verdictLoad) {
		t.Errorf("after a final verdict: %d %s", code, msg)
	}
	out = t.TempDir()
	record = diagRecord(t, out, headSHA, append(timedOut(diagPkg, "1"), testGateFailed)...)
	if code, msg := attempt(waitOver); code != 0 || !strings.Contains(msg, "-a1.txt: "+verdictUndiag) {
		t.Fatalf("attempt 1: %d %s", code, msg)
	}
	// A leftover diagnosis file of the next attempt is never overwritten.
	stray := filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a2-1.txt", sha7))
	if err := os.WriteFile(stray, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, msg := attempt(passed); code != 2 || !strings.Contains(msg, "lanediag: exists: ") {
		t.Errorf("over an existing file: %d %s", code, msg)
	}
	os.Remove(stray)
	if code, msg := attempt(waitOver); code != 0 || !strings.Contains(msg, "-a2.txt: "+verdictUndiag) {
		t.Fatalf("attempt 2: %d %s", code, msg)
	}
	// A lanerun log killed at its hold is the third attempt of the lane on the commit.
	if err := os.WriteFile(filepath.Join(out, fmt.Sprintf("lanerun-win-%s-20261211T1200Z.txt", sha7)), []byte("lanerun: killed at hold deadline 240m0s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, msg := attempt(passed); code != 3 || !strings.Contains(msg, "lanediag: bound reached: ") || !strings.Contains(msg, "-a1.txt") || !strings.Contains(msg, "lanerun-win-") {
		t.Errorf("past the bound: %d %s", code, msg)
	}
	os.Remove(filepath.Join(out, fmt.Sprintf("lanerun-win-%s-20261211T1200Z.txt", sha7)))
	if code, msg := attempt(passed); code != 0 || !strings.Contains(msg, "-a3.txt: "+verdictLoad) {
		t.Fatalf("attempt 3: %d %s", code, msg)
	}
	// Two undiagnosed attempts and a load-interrupted current class are three.
	if code, msg := attempt(passed); code != 3 || !strings.Contains(msg, "-a3.txt") {
		t.Errorf("after the third attempt: %d %s", code, msg)
	}
}

// TestLanediagCountsAPropagatedExit122 (P-44 (7)): the Windows lanerun log of a
// WSL run whose Linux supervisor hit its deadline says `lanerun: exit 122`, not
// `killed at`; three such logs are three attempts.
func TestLanediagCountsAPropagatedExit122(t *testing.T) {
	t.Parallel()
	head, base, headSHA, _ := diagRepo(t)
	out := t.TempDir()
	record := diagRecord(t, out, headSHA, append(timedOut(diagPkg, "1"), testGateFailed)...)
	for _, at := range []string{"0100", "0200", "0300"} {
		if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-win-%s-20261211T%sZ.txt", headSHA[:7], at)), []byte("lanerun: lock x\nlanerun: acquired after 0.0 s\nlanerun: hold 240m0s\nlanerun: exit 122\n")); err != nil {
			t.Fatal(err)
		}
	}
	var calls []string
	var stdout, stderr bytes.Buffer
	if code := fakeDiag(head, []diagResult{passed}, nil, &calls).attempt(context.Background(), record, "win", head, base, out, &stdout, &stderr); code != 3 || len(calls) != 0 || !strings.Contains(stderr.String(), "lanediag: bound reached: ") {
		t.Errorf("exit %d, runs %q, stderr %s", code, calls, stderr.String())
	}
}

// TestLanediagCountsASupervisorExit122OncePerRun (P-44 (7)): a WSL lane run
// whose Linux supervisor hit its deadline is an attempt even when a wrapper
// between the two lanerun turned its 122 into the Windows lanerun's exit 0, and
// a run whose two logs both say 122 is still one attempt.
func TestLanediagCountsASupervisorExit122OncePerRun(t *testing.T) {
	out := t.TempDir()
	write := func(name, body string) {
		if err := writeSealed(filepath.Join(out, name), []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	outer := func(code int) string {
		return fmt.Sprintf("lanerun: lock x\nlanerun: acquired after 0.0 s\nlanerun: hold 240m0s\nlanerun: exit %d\n", code)
	}
	const inner = "lanerun: hold 235m0s\nlanerun: killed on interrupt\nlanerun: exit 122\n"
	for i, at := range []string{"0100", "0200", "0300"} {
		code := 0
		if i == 2 {
			code = laneExitKilled
		}
		write(fmt.Sprintf("lanerun-wsl-abcdef0-20261211T%sZ.txt", at), outer(code))
		write(fmt.Sprintf("lanerun-wsl-abcdef0-20261211T%sZ-inner.txt", at), inner)
	}
	attempts, _, err := laneAttempts(out, "wsl", "abcdef0")
	want := []string{"lanerun-wsl-abcdef0-20261211T0100Z.txt", "lanerun-wsl-abcdef0-20261211T0200Z.txt", "lanerun-wsl-abcdef0-20261211T0300Z.txt"}
	if err != nil || !slices.Equal(attempts, want) {
		t.Errorf("attempts %q, %v; want %q", attempts, err, want)
	}
}

// movedRunDiag is the lanediag that --check runs as in the interrupted/ tests.
func movedRunDiag() *lanediag {
	return &lanediag{timeout: diagTimeout, passWithin: diagPassWithin, hold: diagHold, git: gitOut}
}

// moveRun moves every named file from out to out/interrupted.
func moveRun(t *testing.T, out string, names ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(out, interruptedDir), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.Rename(filepath.Join(out, n), filepath.Join(out, interruptedDir, n)); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCheckAcceptsAnInterruptedRunMovedWhole (P-62 (B6)): a WSL run whose
// lock-acquired outer log has no sealed -inner log, moved whole to interrupted/,
// passes --check and is one attempt; left split, it fails.
func TestCheckAcceptsAnInterruptedRunMovedWhole(t *testing.T) {
	const sha7, stamp = "abcdef0", "20261214T0531Z"
	outer := "lanerun-wsl-" + sha7 + "-" + stamp + ".txt"
	inner := "lanerun-wsl-" + sha7 + "-" + stamp + "-inner.txt"
	record := "wsl-" + sha7 + "-" + stamp + ".txt"
	for _, c := range []struct {
		name       string
		inner      bool // an unsealed -inner log is part of the run
		outerStays bool // the outer log is left in --out
		code       int
	}{
		{"(i) outer log and unsealed record", false, false, 0},
		{"(ii) with an unsealed inner log", true, false, 0},
		{"(iii) the outer log left behind", false, true, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := t.TempDir()
			if err := writeSealed(filepath.Join(out, outer), []byte("lanerun: lock x\nlanerun: acquired after 0.0 s\nlanerun: hold 240m0s\nlanerun: exit 137\n")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, record), []byte("harness-gate evidence record\ncommit: "+sha7+"\n--- output ---\nharness-gate: gate 3/14 vet\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			files := []string{record}
			if c.inner {
				if err := os.WriteFile(filepath.Join(out, inner), []byte("lanerun: hold 235m0s\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				files = append(files, inner)
			}
			if !c.outerStays {
				files = append(files, outer)
			}
			moveRun(t, out, files...)
			var stdout, stderr bytes.Buffer
			code := movedRunDiag().check(context.Background(), out, &stdout, &stderr)
			if code != c.code {
				t.Fatalf("check exit %d, want %d: %s%s", code, c.code, stdout.String(), stderr.String())
			}
			if c.outerStays {
				if want := outer + ": interrupted run wsl-" + sha7 + "-" + stamp + " is split"; !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
				}
				return
			}
			if attempts, _, err := laneAttempts(out, "wsl", sha7); err != nil || len(attempts) != 1 {
				t.Errorf("attempts %q, %v; want one", attempts, err)
			}
		})
	}
}

// TestLaneAttemptsNeverDropWhenARunMovesWhole (P-62 (B6) (a)): the files a run
// counted stay counted in interrupted/, and a moved run that counted nothing is
// one more attempt.
func TestLaneAttemptsNeverDropWhenARunMovesWhole(t *testing.T) {
	const sha7, s1, s2 = "abcdef0", "20261214T0100Z", "20261214T0200Z"
	out := t.TempDir()
	count := func(when string, want int) {
		t.Helper()
		if attempts, _, err := laneAttempts(out, "win", sha7); err != nil || len(attempts) != want {
			t.Errorf("%s: attempts %q, %v; want %d", when, attempts, err, want)
		}
	}
	run1 := []string{"class-win-" + sha7 + "-" + s1 + "-a1.txt", "class-win-" + sha7 + "-" + s1 + "-a2.txt", "win-" + sha7 + "-" + s1 + ".txt", "diag-win-" + sha7 + "-" + s1 + "-a2-1.txt"}
	for _, n := range run1[:2] {
		if err := writeSealed(filepath.Join(out, n), []byte("class: undiagnosed\n"+verdictUndiag+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeSealed(filepath.Join(out, run1[2]), []byte("harness-gate evidence record\nexit: 1\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, run1[3]), []byte("diagnosis\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	count("every file in --out", 2)
	moveRun(t, out, run1...)
	count("the run moved whole", 2)
	run2 := "win-" + sha7 + "-" + s2 + ".txt"
	if err := os.WriteFile(filepath.Join(out, run2), []byte("harness-gate evidence record\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	count("a second run in --out", 2)
	moveRun(t, out, run2)
	count("the second run moved", 3)
}

// TestCheckRejectsACompleteRunInInterrupted (P-62 (B6) (b)): a run whose files
// are all sealed and paired is never hidden in interrupted/.
func TestCheckRejectsACompleteRunInInterrupted(t *testing.T) {
	const sha7, stamp = "abcdef0", "20261214T0531Z"
	out := t.TempDir()
	files := map[string]string{
		"wsl-" + sha7 + "-" + stamp + ".txt":               "harness-gate evidence record\nexit: 0\n",
		"lanerun-wsl-" + sha7 + "-" + stamp + ".txt":       "lanerun: lock x\nlanerun: acquired after 0.0 s\nlanerun: hold 240m0s\nlanerun: exit 0\n",
		"lanerun-wsl-" + sha7 + "-" + stamp + "-inner.txt": "lanerun: hold 235m0s\nlanerun: exit 0\n",
	}
	var names []string
	for n, body := range files {
		if err := writeSealed(filepath.Join(out, n), []byte(body)); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	moveRun(t, out, names...)
	var stdout, stderr bytes.Buffer
	code := movedRunDiag().check(context.Background(), out, &stdout, &stderr)
	if want := "interrupted/wsl-" + sha7 + "-" + stamp + ": every file is sealed and paired"; code != 1 || !strings.Contains(stderr.String(), want) {
		t.Errorf("check exit %d, want 1 with %q: %s%s", code, want, stdout.String(), stderr.String())
	}
}

// TestLaneAttemptsCountARunWithATruncatedClassFile (P-77 (1) (c)): in
// interrupted/ a class file whose verdict cannot be read counts nothing and ends
// no read, so its run still gets its attempt; in --out it is an error.
func TestLaneAttemptsCountARunWithATruncatedClassFile(t *testing.T) {
	const sha7, stamp = "abcdef0", "20261214T0531Z"
	a1 := "class-win-" + sha7 + "-" + stamp + "-a1.txt"
	a2 := "class-win-" + sha7 + "-" + stamp + "-a2.txt"
	record := "win-" + sha7 + "-" + stamp + ".txt"
	truncated := []byte("class: undiagnosed\n")
	for _, c := range []struct {
		name     string
		sealedA1 bool // a1 is a sealed run undiagnosed class file and a2 the unsealed one
		moved    bool
		want     []string
	}{
		{"(i) the only class file unsealed, moved", false, true, []string{interruptedDir + "/win-" + sha7 + "-" + stamp}},
		{"(ii) a sealed a1 and an unsealed a2, moved", true, true, []string{interruptedDir + "/" + a1}},
		{"(iii) the only class file unsealed, left in --out", false, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := t.TempDir()
			files := []string{record, a1}
			if err := os.WriteFile(filepath.Join(out, record), []byte("harness-gate evidence record\ncommit: "+sha7+"\n--- output ---\nharness-gate: gate 5/14 test\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			unsealed := a1
			if c.sealedA1 {
				if err := writeSealed(filepath.Join(out, a1), []byte("class: undiagnosed\n"+verdictUndiag+"\n")); err != nil {
					t.Fatal(err)
				}
				unsealed, files = a2, append(files, a2)
			}
			if err := os.WriteFile(filepath.Join(out, unsealed), truncated, 0o644); err != nil {
				t.Fatal(err)
			}
			if !c.moved {
				attempts, _, err := laneAttempts(out, "win", sha7)
				if err == nil || !strings.Contains(err.Error(), unsealed) {
					t.Errorf("attempts %q, err %v; want an error naming %s", attempts, err, unsealed)
				}
				return
			}
			moveRun(t, out, files...)
			var stdout, stderr bytes.Buffer
			if code := movedRunDiag().check(context.Background(), out, &stdout, &stderr); code != 0 {
				t.Errorf("check exit %d, want 0: %s%s", code, stdout.String(), stderr.String())
			}
			if attempts, _, err := laneAttempts(out, "win", sha7); err != nil || !slices.Equal(attempts, c.want) {
				t.Errorf("attempts %q, %v; want %q", attempts, err, c.want)
			}
		})
	}
}

// TestLanediagWSLDiagnosisNeedsBothLogs (P-44 (2) (e), (3)): a WSL diagnosis
// whose Windows lanerun acquired the lock is evidence only with the Linux
// supervisor's log too; one that never acquired it needs none.
func TestLanediagWSLDiagnosisNeedsBothLogs(t *testing.T) {
	outer := []string{"lanerun: lock x", "lanerun: acquired after 0.0 s", "lanerun: hold 45m0s", "lanerun: exit 0"}
	for _, c := range []struct {
		name    string
		lane    string
		lanerun []string
		exit    string
		ok      bool
	}{
		{"both logs", "wsl", append([]string{"lanerun: hold 44m0s", "lanerun: exit 0"}, outer...), "0", true},
		{"the outer log only", "wsl", outer, "0", false},
		{"an inner log with no outcome", "wsl", append([]string{"lanerun: hold 44m0s"}, outer...), "0", false},
		{"never acquired", "wsl", []string{"lanerun: lock x", "lanerun: not acquired within 480m0s"}, "121", true},
		{"the Windows lane", "win", outer, "0", true},
	} {
		err := checkDiagOutcome(c.lane, diagFile{lanerun: c.lanerun, field: map[string]string{"exit": c.exit}})
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestLanediagRunsEachDiagnosisUnderLanerun (P-44 (3), (5) (a), (10)): the
// diagnosis command runs under lanerun with the lane lock, and its log lines and
// output are the diagnosis file's.
func TestLanediagRunsEachDiagnosisUnderLanerun(t *testing.T) {
	head, base, headSHA, _ := diagRepo(t)
	out := t.TempDir()
	record := diagRecord(t, out, headSHA, append(timedOut(diagPkg, "7"), testGateFailed)...)
	t.Setenv(laneHelperEnv, "1")
	defer func(self func() ([]string, error), goCmd []string) { diagSelf, diagGo = self, goCmd }(diagSelf, diagGo)
	diagSelf = func() ([]string, error) { return laneHelper(), nil }
	diagGo = laneHelper("say", "ok  \t"+diagPkg+"\t0.1s", "0")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"lanediag", "--record", record, "--lane", "win", "--head", head, "--base", base, "--out", out, "--lock", filepath.Join(t.TempDir(), "lanes.lock")}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), verdictLoad) {
		t.Fatalf("exit %d: %s%s", code, stdout.String(), stderr.String())
	}
	diag, err := os.ReadFile(filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", headSHA[:7])))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"seed: 7\n", "lanerun: lock ", "lanerun: acquired after ", "lanerun: hold 45m0s\n", "lanerun: exit 0\n", "-shuffle=7 -count=1 -timeout 30m0s ./p\n", "--- output ---\nok  \t" + diagPkg + "\t0.1s\n--- end of output ---\nexit: 0\nelapsed: "} {
		if !strings.Contains(string(diag), want) {
			t.Errorf("diagnosis lacks %q:\n%s", want, diag)
		}
	}
}

// TestDiagnosisNeverWaitsForTheLaneLock (P-62 (B4)): a diagnosis's lanerun tries
// a busy lock once and gives up with exit 121 at once, starting nothing.
func TestDiagnosisNeverWaitsForTheLaneLock(t *testing.T) {
	dir := t.TempDir()
	lock, marker, log := filepath.Join(dir, "lanes.lock"), filepath.Join(dir, "marker"), filepath.Join(dir, "lanerun.log")
	held, err := acquireLaneLock(lock, 0, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	t.Setenv(laneHelperEnv, "1")
	useLaneBuild(t, laneTestRevision, "false")
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := runLanerun(context.Background(), diagLanerunArgs(lock, "aaaaaaa-win", diagHold, log, laneHelper("marker", marker)), &stdout, &stderr)
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("took %s, want one try with no wait", took)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("lanerun log: %v (stderr %s)", err, stderr.String())
	}
	if code != laneExitNotAcquired || !strings.Contains(string(b), "lanerun: not acquired within 0s\n") {
		t.Errorf("exit %d, want 121 with no wait:\n%s", code, b)
	}
	if exists(marker) {
		t.Error("the command ran without the lock")
	}
}

// diagEnvHelperEnv makes TestLanediagEnvHelperProcess the stand-in go of a
// diagnosis.
const diagEnvHelperEnv = "HARNESS_GATE_LANEDIAG_ENV_HELPER"

// TestLanediagEnvHelperProcess is the go of TestLanediagRunsOnTheGatesEnvironment:
// it prints the environment the diagnosis command got, then a pass of diagPkg.
func TestLanediagEnvHelperProcess(t *testing.T) {
	if os.Getenv(diagEnvHelperEnv) != "1" {
		t.Skip("helper process of the lanediag environment test")
	}
	for _, k := range []string{"GOTOOLCHAIN", "CGO_ENABLED", "GOFLAGS", "GOWORK", "GOROOT"} {
		fmt.Printf("env %s=%s\n", k, os.Getenv(k))
	}
	fmt.Printf("env PATH0=%s\n", filepath.SplitList(os.Getenv("PATH"))[0])
	for _, kv := range os.Environ() {
		if strings.HasPrefix(strings.ToUpper(kv), "DSH_") {
			fmt.Printf("env %s\n", kv)
		}
	}
	fmt.Printf("ok  \t%s\t0.1s\n", diagPkg)
	os.Exit(0)
}

// TestLanediagRunsOnTheGatesEnvironment: whatever the shell lanediag runs in
// sets (another toolchain, cgo off, go flags, DSH_* variables), a diagnosis
// command runs with the test gate's environment: GOTOOLCHAIN=go<floor> of
// src/harness/go.mod with the floor's GOROOT first on PATH (Toolchain.Environ),
// CGO_ENABLED=1, GOFLAGS empty, GOWORK=off and no DSH_* variable; and its file
// names the go version that ran and that environment in its command.
func TestLanediagRunsOnTheGatesEnvironment(t *testing.T) {
	head, base, headSHA, _ := diagRepo(t)
	out := t.TempDir()
	record := diagRecord(t, out, headSHA, append(timedOut(diagPkg, "7"), testGateFailed)...)
	t.Setenv(laneHelperEnv, "1")
	t.Setenv(diagEnvHelperEnv, "1")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("CGO_ENABLED", "0")
	t.Setenv("GOFLAGS", "-count=2")
	t.Setenv("GOWORK", filepath.Join(t.TempDir(), "go.work"))
	t.Setenv("DSH_STRAY", "1")
	defer func(self func() ([]string, error), goCmd []string) { diagSelf, diagGo = self, goCmd }(diagSelf, diagGo)
	diagSelf = func() ([]string, error) { return laneHelper(), nil }
	diagGo = []string{os.Args[0], "-test.run=^TestLanediagEnvHelperProcess$", "--"}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"lanediag", "--record", record, "--lane", "win", "--head", head, "--base", base, "--out", out, "--lock", filepath.Join(t.TempDir(), "lanes.lock")}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), verdictLoad) {
		t.Fatalf("exit %d: %s%s", code, stdout.String(), stderr.String())
	}
	b, err := os.ReadFile(filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", headSHA[:7])))
	if err != nil {
		t.Fatal(err)
	}
	diag := string(b)
	floor := "go" + modcheck.Floor
	goroot := ""
	for _, l := range strings.Split(diag, "\n") {
		if v, ok := strings.CutPrefix(l, "env GOROOT="); ok {
			goroot = v
		}
	}
	if goroot == "" {
		t.Fatalf("the diagnosis command got no GOROOT:\n%s", diag)
	}
	for _, want := range []string{
		"go version: go version " + floor + " ",
		"command: GOTOOLCHAIN=" + floor + " CGO_ENABLED=1 GOFLAGS= GOWORK=off go -C ",
		"env GOTOOLCHAIN=" + floor + "\n", "env CGO_ENABLED=1\n", "env GOFLAGS=\n", "env GOWORK=off\n",
		"env PATH0=" + filepath.Join(goroot, "bin") + "\n",
	} {
		if !strings.Contains(diag, want) {
			t.Errorf("diagnosis lacks %q:\n%s", want, diag)
		}
	}
	if strings.Contains(strings.ToUpper(diag), "ENV DSH_") {
		t.Errorf("a DSH_* variable reached the diagnosis command:\n%s", diag)
	}
	if got, err := exec.Command(filepath.Join(goroot, "bin", "go"), "version").Output(); err != nil || VersionOf(string(got)) != floor {
		t.Errorf("the diagnosis GOROOT %s holds %q (%v), not the floor %s", goroot, got, err, floor)
	}
}

// checkIn is d with the runs directory out read as the repository at head.
func checkIn(d *lanediag, out, head string) *lanediag {
	c := *d
	c.git = func(ctx context.Context, dir string, args ...string) (string, error) {
		if dir == out {
			dir = head
		}
		return gitOut(ctx, dir, args...)
	}
	return &c
}

// TestLanediagCheckRecomputesEveryClass (P-44 (5), (6), (10)): --check fails when
// a class, a verdict, a file list or a seal does not follow from the files.
func TestLanediagCheckRecomputesEveryClass(t *testing.T) {
	t.Parallel()
	_, _, headSHA, _ := leasedDiagRepo(t) // the case table's; each subtest leases its own
	sha7 := headSHA[:7]
	classFile := fmt.Sprintf("class-win-%s-20261211T0811Z-a1.txt", sha7)
	reseal := func(t *testing.T, file string, edit func(string) string) {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		body := string(b[:strings.LastIndex(strings.TrimSuffix(string(b), "\n"), "\n")+1])
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := writeSealed(file, []byte(edit(body))); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name   string
		tamper func(t *testing.T, out string)
		want   string
	}{
		{"untouched", func(*testing.T, string) {}, ""},
		{"a class the files do not give", func(t *testing.T, out string) {
			reseal(t, filepath.Join(out, classFile), func(s string) string { return strings.Replace(s, " main ", " own ", 1) })
		}, "is classed own, its diagnosis files say main"},
		{"a verdict the classes do not give", func(t *testing.T, out string) {
			reseal(t, filepath.Join(out, classFile), func(s string) string { return strings.Replace(s, verdictLoad, verdictNot, 1) })
		}, "verdict"},
		{"a diagnosis exit changed and resealed", func(t *testing.T, out string) {
			reseal(t, filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", sha7)), func(s string) string {
				return strings.Replace(strings.Replace(s, "\nexit: 0\n", "\nexit: 1\n", 1), "lanerun: exit 0\n", "lanerun: exit 1\n", 1)
			})
		}, "no merge-base diagnosis"},
		{"an exit: line lanerun's log does not give", func(t *testing.T, out string) {
			reseal(t, filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", sha7)), func(s string) string { return strings.Replace(s, "\nexit: 0\n", "\nexit: 1\n", 1) })
		}, `exit: "1", lanerun's log says "0"`},
		{"a classed diagnosis whose tree was not emptied", func(t *testing.T, out string) {
			reseal(t, filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", sha7)), func(s string) string {
				return strings.Replace(s, "lanerun: exit 0\n", "lanerun: tree not emptied: [7]\nlanerun: exit 0\n", 1)
			})
		}, "tree not emptied, which classes nothing"},
		{"a diagnosis after a wait expiry", func(t *testing.T, out string) {
			reseal(t, filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", sha7)), func(s string) string {
				return strings.Replace(strings.Replace(s, "lanerun: acquired after 0.0 s\nlanerun: exit 0\n", "lanerun: not acquired within 480m0s\n", 1), "\nexit: 0\n", "\nexit: 121\n", 1)
			})
			reseal(t, filepath.Join(out, classFile), func(s string) string { return strings.Replace(s, " load ", " undiagnosed ", 1) })
		}, "diagnosed after an earlier wait expiry"},
		{"a later gate record with timeouts and no class file", func(t *testing.T, out string) {
			body := "commit: " + headSHA + "\n--- output ---\n" + strings.Join(append(timedOut(diagPkg, "1"), testGateFailed), "\n") + "\n--- end of output ---\nexit: 1\n"
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("wsl-%s-20261211T0900Z.txt", sha7)), []byte(body)); err != nil {
				t.Fatal(err)
			}
		}, "1 package timeouts and no class file"},
		{"an unsealed lanerun log", func(t *testing.T, out string) {
			if err := os.WriteFile(filepath.Join(out, fmt.Sprintf("lanerun-win-%s-20261211T0700Z.txt", sha7)), []byte("lanerun: exit 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "no sha256: line"},
		{"a run after a tree not emptied", func(t *testing.T, out string) {
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-win-%s-20261211T0700Z.txt", sha7)), []byte("lanerun: tree not emptied: [7]\nlanerun: exit 123\n")); err != nil {
				t.Fatal(err)
			}
		}, fmt.Sprintf("win-%s-20261211T0811Z.txt: after lanerun-win-%s-20261211T0700Z.txt", sha7, sha7)},
		{"another lane's or commit's third attempt stops nothing", func(t *testing.T, out string) {
			for _, at := range []string{"0100", "0200", "0300"} {
				for _, n := range []string{"lanerun-wsl-" + sha7, "lanerun-win-1234567"} {
					if err := writeSealed(filepath.Join(out, fmt.Sprintf("%s-20261211T%sZ.txt", n, at)), []byte("lanerun: killed at hold deadline 240m0s\nlanerun: exit 122\n")); err != nil {
						t.Fatal(err)
					}
				}
			}
		}, ""},
		{"an unsealed inner log", func(t *testing.T, out string) {
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-wsl-%s-20261211T0700Z.txt", sha7)), []byte("lanerun: lock x\nlanerun: acquired after 0.0 s\nlanerun: exit 0\n")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, fmt.Sprintf("lanerun-wsl-%s-20261211T0700Z-inner.txt", sha7)), []byte("lanerun: exit 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "-inner.txt: no sha256: line"},
		{"an inner log with no outer log", func(t *testing.T, out string) {
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-wsl-%s-20261211T0700Z-inner.txt", sha7)), []byte("lanerun: exit 0\n")); err != nil {
				t.Fatal(err)
			}
		}, "no outer lanerun log"},
		{"a started WSL run with no inner log", func(t *testing.T, out string) {
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-wsl-%s-20261211T0700Z.txt", sha7)), []byte("lanerun: lock x\nlanerun: acquired after 0.0 s\nlanerun: exit 0\n")); err != nil {
				t.Fatal(err)
			}
		}, "there is no inner log"},
		{"a Windows lanerun exit 0 over the supervisor's 122", func(t *testing.T, out string) {
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-wsl-%s-20261211T0700Z.txt", sha7)), []byte("lanerun: lock x\nlanerun: acquired after 0.0 s\nlanerun: exit 0\n")); err != nil {
				t.Fatal(err)
			}
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-wsl-%s-20261211T0700Z-inner.txt", sha7)), []byte("lanerun: hold 235m0s\nlanerun: killed at hold deadline 235m0s\nlanerun: exit 122\n")); err != nil {
				t.Fatal(err)
			}
		}, "exit 0 hides the Linux supervisor's exit 122"},
		{"a run after an inner tree not emptied", func(t *testing.T, out string) {
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-wsl-%s-20261211T0700Z.txt", sha7)), []byte("lanerun: lock x\nlanerun: acquired after 0.0 s\nlanerun: exit 0\n")); err != nil {
				t.Fatal(err)
			}
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-wsl-%s-20261211T0700Z-inner.txt", sha7)), []byte("lanerun: hold 235m0s\nlanerun: tree not emptied: [9]\nlanerun: exit 123\n")); err != nil {
				t.Fatal(err)
			}
			body := "commit: " + headSHA + "\n--- output ---\nharness-gate: PASSED all 14 gates\n--- end of output ---\nexit: 0\n"
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("wsl-%s-20261211T0900Z.txt", sha7)), []byte(body)); err != nil {
				t.Fatal(err)
			}
		}, fmt.Sprintf("wsl-%s-20261211T0900Z.txt: after lanerun-wsl-%s-20261211T0700Z-inner.txt", sha7, sha7)},
		{"a run after the third attempt", func(t *testing.T, out string) {
			for _, at := range []string{"0100", "0200", "0300"} {
				if err := writeSealed(filepath.Join(out, fmt.Sprintf("lanerun-win-%s-20261211T%sZ.txt", sha7, at)), []byte("lanerun: killed at hold deadline 240m0s\nlanerun: exit 122\n")); err != nil {
					t.Fatal(err)
				}
			}
		}, fmt.Sprintf("win-%s-20261211T0811Z.txt: after lanerun-win-%s-20261211T0300Z.txt", sha7, sha7)},
		{"a diagnosis file removed", func(t *testing.T, out string) {
			if err := os.Remove(filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-2-base.txt", sha7))); err != nil {
				t.Fatal(err)
			}
		}, "-base.txt"},
		{"a diagnosis file not named by its class file", func(t *testing.T, out string) {
			if err := writeSealed(filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-3.txt", sha7)), []byte("x\n")); err != nil {
				t.Fatal(err)
			}
		}, "the attempt's diagnosis files are"},
		{"a broken seal", func(t *testing.T, out string) {
			file := filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-2.txt", sha7))
			b, _ := os.ReadFile(file)
			if err := os.WriteFile(file, bytes.Replace(b, []byte("seed: 2"), []byte("seed: 3"), 1), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "does not match"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			head, base, _, _ := leasedDiagRepo(t)
			out := t.TempDir()
			record := diagRecord(t, out, headSHA, append(append(timedOut(diagPkg, "1"), timedOut(diagPkg, "2")...), "harness-gate: FAIL test (31m)", testGateFailed)...)
			var calls []string
			d := fakeDiag(head, []diagResult{passed, failedRun}, []diagResult{reproduce}, &calls)
			var stdout, stderr bytes.Buffer
			if code := d.attempt(context.Background(), record, "win", head, base, out, &stdout, &stderr); code != 0 {
				t.Fatalf("attempt exit %d: %s", code, stderr.String())
			}
			c.tamper(t, out)
			stderr.Reset()
			code := checkIn(d, out, head).check(context.Background(), out, &stdout, &stderr)
			if c.want == "" && code != 0 || c.want != "" && (code != 1 || !strings.Contains(stderr.String(), c.want)) {
				t.Errorf("--check exit %d, want %q:\n%s", code, c.want, stderr.String())
			}
		})
	}
}

// sealedLog is a lanerun log of lines with its sha256: line.
func sealedLog(lines ...string) []byte {
	body := strings.Join(lines, "\n") + "\n"
	sum := sha256.Sum256([]byte(body))
	return []byte(body + "sha256: " + hex.EncodeToString(sum[:]) + "\n")
}

// TestLanediagWSLDiagnosisCommand (P-44 (2) (e), (3)): on the WSL lane the
// lane-locked lanerun starts wsl.exe, which runs the Linux supervisor around go
// test in the distribution's worktree; the Windows lane runs go directly.
func TestLanediagWSLDiagnosisCommand(t *testing.T) {
	goArgs := []string{"test", "-tags=", "-race", "-shuffle=7", "./p"}
	d := &lanediag{lane: "wsl", distro: "Ubuntu-24.04", wslGate: "/home/dsh/src/hg", floor: "1.27.5"}
	moduleDir := d.moduleDir("/home/dsh/src/c", "src/m")
	cmd, inner := d.diagCommand(moduleDir, goArgs, 45*time.Minute, `C:\T\lanediag-1`)
	want := []string{"wsl.exe", "-d", "Ubuntu-24.04", "-e", "bash", "-lc", diagWSLUnset + " && " + diagWSLEnv + ` && exec '/home/dsh/src/hg' lanerun --hold 44m0s --end-on-stdin-eof --log '/mnt/c/T/lanediag-1/inner.log' -- env 'GOTOOLCHAIN=go1.27.5' 'CGO_ENABLED=1' 'GOFLAGS=' 'GOWORK=off' go '-C' '/home/dsh/src/c/src/m' 'test' '-tags=' '-race' '-shuffle=7' './p'`}
	if !slices.Equal(cmd, want) || inner != filepath.Join(`C:\T\lanediag-1`, "inner.log") {
		t.Errorf("wsl command\n%q, %q\nwant\n%q", cmd, inner, want)
	}
	d.lane = "win"
	if cmd, inner := d.diagCommand(`E:\w\src\m`, goArgs, time.Hour, `C:\T`); !slices.Equal(cmd, append([]string{"go", "-C", `E:\w\src\m`}, goArgs...)) || inner != "" {
		t.Errorf("win command %q, %q", cmd, inner)
	}
}

// TestLanediagMergesBothLanerunLogs (P-44 (2), (5)): a WSL diagnosis is evidence
// only when both lanerun logs are sealed; the supervisor's kill or exit is the
// command's outcome, and the lock line comes from the lane-locked lanerun.
func TestLanediagMergesBothLanerunLogs(t *testing.T) {
	acquired := []string{"lanerun: lock x", "lanerun: acquired after 0.0 s"}
	missing := errors.New("no inner log")
	for _, c := range []struct {
		name         string
		outer, inner []byte
		innerErr     error
		code         int
		killed       bool
		sealed, lock bool
	}{
		{"both exit 0", sealedLog(append(acquired, "lanerun: exit 0")...), sealedLog("lanerun: hold 40m30s", "lanerun: exit 0"), nil, 0, false, true, true},
		{"the supervisor killed the tree", sealedLog(append(acquired, "lanerun: exit 122")...), sealedLog("lanerun: killed at hold deadline 40m30s"), nil, laneExitKilled, true, true, true},
		{"not acquired, so no inner log", sealedLog("lanerun: lock x", "lanerun: not acquired within 480m0s"), nil, missing, laneExitNotAcquired, false, true, false},
		{"started, but no inner log", sealedLog(append(acquired, "lanerun: exit 0")...), nil, missing, 0, false, false, true},
		{"an unsealed inner log", sealedLog(append(acquired, "lanerun: exit 0")...), []byte("lanerun: exit 0\n"), nil, 0, false, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines, sealed := mergeLaneLogs(c.outer, c.inner, c.innerErr)
			r := diagResult{lanerun: lines}
			code, killed := laneLogOutcome(lines)
			if code != c.code || killed != c.killed || sealed != c.sealed || r.acquired() != c.lock {
				t.Errorf("%q: code %d killed %v sealed %v acquired %v", lines, code, killed, sealed, r.acquired())
			}
		})
	}
}

// TestLanediagRunsAWSLDiagnosisUnderBothLanerun (P-44 (2) (e), (3), (5)): inside
// Linux, with wsl.exe standing in as `sh` and the test binary as harness-gate, a
// diagnosis runs go test under the Linux supervisor under the lane-locked lanerun,
// and its file holds both logs.
func TestLanediagRunsAWSLDiagnosisUnderBothLanerun(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the WSL host's Linux half runs on the WSL lane")
	}
	head, base, headSHA, _ := diagRepo(t)
	out := t.TempDir()
	winRecord := diagRecord(t, out, headSHA, append(timedOut(diagPkg, "7"), testGateFailed)...)
	record := filepath.Join(out, "wsl-"+strings.TrimPrefix(filepath.Base(winRecord), "win-"))
	if err := os.Rename(winRecord, record); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		got, err := exec.Command("go", "env", v).Output()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(v, strings.TrimSpace(string(got)))
	}
	t.Setenv("HOME", t.TempDir()) // the supervisor's default tree-state file
	t.Setenv(laneHelperEnv, "1")
	gate := filepath.Join(t.TempDir(), "harness-gate")
	if err := os.WriteFile(gate, []byte("#!/bin/sh\nexec "+shq(os.Args[0])+" '-test.run=^TestLanerunHelperProcess$' -- \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer func(self func() ([]string, error), wsl []string) { diagSelf, diagWSL = self, wsl }(diagSelf, diagWSL)
	diagSelf = func() ([]string, error) { return laneHelper(), nil }
	diagWSL = []string{"sh", "-c", `shift 3; exec "$@"`, "wsl.exe"}
	d := &lanediag{lane: "wsl", distro: "test", wslGate: gate, timeout: diagTimeout, passWithin: diagPassWithin, hold: diagHold,
		lock: filepath.Join(t.TempDir(), "lanes.lock"), git: gitOut}
	d.run = d.localDiagRun
	var stdout, stderr bytes.Buffer
	if code := d.attempt(context.Background(), record, "wsl", head, base, out, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), verdictLoad) {
		t.Fatalf("exit %d: %s%s", code, stdout.String(), stderr.String())
	}
	diag, err := os.ReadFile(filepath.Join(out, fmt.Sprintf("diag-wsl-%s-20261211T0811Z-a1-1.txt", headSHA[:7])))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lanerun: hold 44m0s\n", "lanerun: acquired after ", "lanerun: hold 45m0s\n", "ok  \t" + diagPkg + "\t", "--- end of output ---\nexit: 0\n"} {
		if !strings.Contains(string(diag), want) {
			t.Errorf("diagnosis lacks %q:\n%s", want, diag)
		}
	}
	if n := strings.Count(string(diag), "lanerun: exit 0\n"); n != 2 {
		t.Errorf("diagnosis holds %d lanerun exit lines, want the supervisor's and the locked lanerun's:\n%s", n, diag)
	}
}

// TestLanediagKeepsAnOrderDependentDeadlockOwn diagnoses the orderdep fixture,
// whose TestB blocks unless TestA ran first, with real go test runs: replaying
// the seed that ran TestB first times out again (own), and the seed that ran
// TestA first passes (load), so only the seed differs between the outcomes. Its
// lanediag starts this test binary as harness-gate (TestMain), so it replaces
// neither diagSelf nor the environment and can run in parallel.
func TestLanediagKeepsAnOrderDependentDeadlockOwn(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test with a 20 s timeout")
	}
	t.Parallel()
	fixture, err := filepath.Abs(filepath.Join("testdata", "lanediag", "orderdep"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	head, base := filepath.Join(root, "head"), filepath.Join(root, "base")
	git := func(dir string, args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	mod := filepath.Join(head, "src", "m")
	if err := os.MkdirAll(filepath.Join(mod, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "keep", "keep.go"), []byte("package keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(mod, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	floorMod := filepath.Join(head, "src", "harness", "go.mod")
	if err := os.MkdirAll(filepath.Dir(floorMod), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(floorMod, []byte("module "+repoImportPrefix+"src/harness\n\ngo "+modcheck.Floor+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(head, "init", "-q")
	git(head, "add", "src/m/go.mod", "src/m/keep", "src/harness/go.mod")
	git(head, "commit", "-q", "-m", "base without the package")
	baseSHA := git(head, "rev-parse", "HEAD")
	git(head, "worktree", "add", "-q", "--detach", base, baseSHA)
	git(head, "update-ref", "refs/remotes/origin/main", baseSHA)
	git(head, "add", "-A")
	git(head, "commit", "-q", "-m", "head adds the package")
	headSHA := git(head, "rev-parse", "HEAD")

	pkg := repoImportPrefix + "src/m/p"
	var sBA, sAB string
	for s := 1; s <= 20 && (sBA == "" || sAB == ""); s++ {
		probe := exec.Command("go", "-C", mod, "test", "-v", "-count=1", fmt.Sprintf("-shuffle=%d", s), "./p")
		probe.Env = append(os.Environ(), "GOWORK=off", "ORDERDEP_PROBE=1")
		out, err := probe.CombinedOutput()
		switch {
		case err != nil:
			t.Fatalf("probe -shuffle=%d: %v\n%s", s, err, out)
		case strings.Contains(string(out), "orderdep: TestA ran first: false") && sBA == "":
			sBA = fmt.Sprint(s)
		case strings.Contains(string(out), "orderdep: TestA ran first: true") && sAB == "":
			sAB = fmt.Sprint(s)
		}
	}
	if sBA == "" || sAB == "" {
		t.Fatalf("no seed for both orders in 1..20: s_ba %q s_ab %q", sBA, sAB)
	}

	for _, c := range []struct{ seed, class, verdict string }{{sBA, classOwn, verdictNot}, {sAB, classLoad, verdictLoad}} {
		out := t.TempDir()
		record := diagRecord(t, out, headSHA, "-test.shuffle "+c.seed, "panic: test timed out after 20s", "FAIL\t"+pkg+"\t20.1s", "FAIL", testGateFailed)
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"lanediag", "--record", record, "--lane", "win", "--head", head, "--base", base, "--out", out,
			"--lock", filepath.Join(t.TempDir(), "lanes.lock"), "--timeout", "20s"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("seed %s: exit %d: %s%s", c.seed, code, stdout.String(), stderr.String())
		}
		lines := readClass(t, filepath.Join(out, fmt.Sprintf("class-win-%s-20261211T0811Z-a1.txt", headSHA[:7])))
		if want := "class " + pkg + " " + c.class; len(lines) != 3 || !strings.HasPrefix(lines[1], want) || lines[2] != c.verdict {
			t.Errorf("seed %s: class file:\n%s\nwant %q and %s", c.seed, strings.Join(lines, "\n"), want, c.verdict)
		}
		same, err := os.ReadFile(filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", headSHA[:7])))
		if err != nil {
			t.Fatal(err)
		}
		if want := "-shuffle=" + c.seed + " -count=1 -timeout 20s ./p\n"; !strings.Contains(string(same), want) {
			t.Errorf("seed %s: same-commit diagnosis lacks %q:\n%s", c.seed, want, same)
		}
		if timedOutAgain := strings.Contains(string(same), "panic: test timed out after 20s"); timedOutAgain != (c.class == classOwn) {
			t.Errorf("seed %s: same-commit diagnosis timed out again: %t:\n%s", c.seed, timedOutAgain, same)
		}
	}
}

// fixtureOutput is the output section of the committed gate-record fixture name.
func fixtureOutput(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "lanediag", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n")
}

// TestLanediagClassesTheCommittedTwoTimeoutRecord (P-44 (4), (5), (6), (10))
// classifies the committed fixture whose test gate timed out in stdio (seed
// 1765432101) and then archtest (seed 1765432177), replaying each seed.
func TestLanediagClassesTheCommittedTwoTimeoutRecord(t *testing.T) {
	t.Parallel()
	const internal = repoImportPrefix + "src/harness/internal/"
	stdio, archtest := internal+"connect/lsp/stdio", internal+"archtest"
	fixture := fixtureOutput(t, "two-timeouts.txt")
	third := func(pkg string) []string {
		end := len(fixture) - 3
		return append(append(slices.Clone(fixture[:end]), "--- FAIL: TestO", "FAIL\t"+pkg+"\t2.0s"), fixture[end:]...)
	}
	stdioAgain := ran("lanerun: exit 1", "panic: test timed out after 30m0s\nFAIL\t"+stdio+"\t1800.1s", 1800*time.Second)
	stdioPasses := ran("lanerun: exit 0", "ok  \t"+stdio+"\t3.0s", 10*time.Second)
	archtestPasses := ran("lanerun: exit 0", "ok  \t"+archtest+"\t300.0s", 300*time.Second)
	stdioCmd := "test -tags= -race -shuffle=1765432101 -count=1 -timeout 30m0s ./internal/connect/lsp/stdio"
	archtestCmd := "test -tags= -race -shuffle=1765432177 -count=1 -timeout 30m0s ./internal/archtest"
	for _, c := range []struct {
		name               string
		output             []string
		headRuns, baseRuns []diagResult
		want               []string // class lines without their files, then the verdict
		calls              []string
	}{
		{"one own timeout makes the run not load-interrupted", fixture, []diagResult{stdioAgain, archtestPasses}, []diagResult{passed},
			[]string{"class " + stdio + " own", "class " + archtest + " load", verdictNot},
			[]string{"head " + stdioCmd, "base " + stdioCmd, "head " + archtestCmd}},
		{"a wait expiry on the first leaves the run undiagnosed", fixture, []diagResult{waitOver}, nil,
			[]string{"class " + stdio + " undiagnosed", "class " + archtest + " undiagnosed", verdictUndiag},
			[]string{"head " + stdioCmd}},
		{"both load with a third failure outside the diff", third(repoImportPrefix + "src/m/o"), []diagResult{stdioPasses, archtestPasses}, nil,
			[]string{"class " + stdio + " load", "class " + archtest + " load", verdictLoad}, nil},
		{"both load with a third failure inside the diff", third(repoImportPrefix + "src/m/q"), []diagResult{stdioPasses, archtestPasses}, nil,
			[]string{"class " + stdio + " load", "class " + archtest + " load", verdictNot}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			head, base, headSHA, _ := leasedDiagRepo(t)
			out := t.TempDir()
			record := diagRecord(t, out, headSHA, c.output...)
			var calls []string
			d := fakeDiag(head, c.headRuns, c.baseRuns, &calls)
			var stdout, stderr bytes.Buffer
			if code := d.attempt(context.Background(), record, "win", head, base, out, &stdout, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			var got []string
			for _, l := range readClass(t, filepath.Join(out, fmt.Sprintf("class-win-%s-20261211T0811Z-a1.txt", headSHA[:7])))[1:] {
				if f := strings.Fields(l); f[0] == "class" {
					l = strings.Join(f[:3], " ")
				}
				got = append(got, l)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("class file %q, want %q", got, c.want)
			}
			if c.calls != nil && !slices.Equal(calls, c.calls) {
				t.Errorf("runs %q, want %q", calls, c.calls)
			}
			if code := checkIn(d, out, head).check(context.Background(), out, &stdout, &stderr); code != 0 {
				t.Errorf("--check exit %d: %s", code, stderr.String())
			}
		})
	}

	// Committed-style files that claim more than their diagnoses give fail --check.
	for _, c := range []struct{ name, file, from, to string }{
		{"a same-commit command with another seed", "diag-win-%s-20261211T0811Z-a1-1.txt", "-shuffle=1765432101 ", "-shuffle=222 "},
		{"a same-commit command with -shuffle=on for a record seed", "diag-win-%s-20261211T0811Z-a1-1.txt", "-shuffle=1765432101 ", "-shuffle=on "},
		{"load-interrupted over an own class", "class-win-%s-20261211T0811Z-a1.txt", verdictNot, verdictLoad},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			head, base, headSHA, _ := leasedDiagRepo(t)
			out := t.TempDir()
			record := diagRecord(t, out, headSHA, fixture...)
			var calls []string
			d := fakeDiag(head, []diagResult{stdioAgain, archtestPasses}, []diagResult{passed}, &calls)
			var stdout, stderr bytes.Buffer
			if code := d.attempt(context.Background(), record, "win", head, base, out, &stdout, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			file := filepath.Join(out, fmt.Sprintf(c.file, headSHA[:7]))
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			body := string(b[:strings.LastIndex(strings.TrimSuffix(string(b), "\n"), "\n")+1])
			if !strings.Contains(body, c.from) {
				t.Fatalf("%s lacks %q:\n%s", c.file, c.from, body)
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if err := writeSealed(file, []byte(strings.Replace(body, c.from, c.to, 1))); err != nil {
				t.Fatal(err)
			}
			stderr.Reset()
			code := checkIn(d, out, head).check(context.Background(), out, &stdout, &stderr)
			if code != 1 || !strings.Contains(stderr.String(), filepath.Base(file)) || strings.Contains(stderr.String(), " load ") {
				t.Errorf("--check exit %d, want 1 naming %s:\n%s", code, filepath.Base(file), stderr.String())
			}
		})
	}
}

// refusedRun is a diagnosis run whose lanerun took no lane lock and ended with
// outcome.
func refusedRun(outcome string) diagResult {
	lines := []string{"lanerun: build " + laneTestRevision, "lanerun: lock x", outcome}
	code, _ := laneLogOutcome(lines)
	return diagResult{lanerun: lines, exit: code, sealed: true, started: time.Unix(0, 0)}
}

var (
	queueBusyRun = refusedRun("lanerun: queue busy after 10s")
	turnRun      = refusedRun("lanerun: turn of 1234567 win until 2026-12-16T12:05:00.000Z")
)

// diagAttempt runs one attempt of lanediag d on the gate record and returns its
// exit and messages.
func diagAttempt(d *lanediag, record, head, base, out string) (int, string) {
	var stdout, stderr bytes.Buffer
	code := d.attempt(context.Background(), record, "win", head, base, out, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

// diagCheck is lanediag --check of out read at head: its exit and messages.
func diagCheck(d *lanediag, out, head string) (int, string) {
	var stdout, stderr bytes.Buffer
	code := checkIn(d, out, head).check(context.Background(), out, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

// TestLanediagOrdersQueueBusyClasses (P-90 (C3) (a), (b), (e)): a run's exit 125
// is class queue-busy with no merge-base run after it, and the verdict over the
// classes is own, then undiagnosed, then queue-busy, then P-44 (6); --check
// recomputes each.
func TestLanediagOrdersQueueBusyClasses(t *testing.T) {
	t.Parallel()
	two := append(append(timedOut(diagPkg, "1"), timedOut(diagPkg, "2")...), testGateFailed)
	for _, c := range []struct {
		name               string
		output             []string
		headRuns, baseRuns []diagResult
		classes            []string
		verdict            string
		runs               int
	}{
		{"own and queue-busy", two, []diagResult{failedRun, queueBusyRun}, []diagResult{passed}, []string{classOwn, classQueueBusy}, verdictNot, 3},
		{"queue-busy and undiagnosed", two, []diagResult{queueBusyRun, waitOver}, nil, []string{classQueueBusy, classUndiag}, verdictUndiag, 2},
		{"load and queue-busy", two, []diagResult{passed, queueBusyRun}, nil, []string{classLoad, classQueueBusy}, verdictQueueBusy, 2},
		{"queue-busy alone", append(timedOut(diagPkg, "1"), testGateFailed), []diagResult{queueBusyRun}, nil, []string{classQueueBusy}, verdictQueueBusy, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			head, base, headSHA, _ := leasedDiagRepo(t)
			out := t.TempDir()
			record := diagRecord(t, out, headSHA, c.output...)
			var calls []string
			d := fakeDiag(head, c.headRuns, c.baseRuns, &calls)
			if code, msg := diagAttempt(d, record, head, base, out); code != 0 {
				t.Fatalf("exit %d: %s", code, msg)
			}
			lines := readClass(t, filepath.Join(out, fmt.Sprintf("class-win-%s-20261211T0811Z-a1.txt", headSHA[:7])))
			var got []string
			for _, l := range lines[1 : len(lines)-1] {
				got = append(got, strings.Fields(l)[2])
			}
			if !slices.Equal(got, c.classes) || lines[len(lines)-1] != c.verdict || len(calls) != c.runs {
				t.Errorf("classes %v, verdict %q, runs %q; want %v, %q and %d runs", got, lines[len(lines)-1], calls, c.classes, c.verdict, c.runs)
			}
			if code, msg := diagCheck(d, out, head); code != 0 {
				t.Errorf("--check exit %d: %s", code, msg)
			}
		})
	}
}

// TestLanediagRetriesAfterAQueueBusyDiagnosis (P-90 (C3) (c)): a run
// queue-busy class file is no attempt and not final: the next diagnosis is a2,
// --check passes, and the attempts are those of the same diagnosis alone as a1.
func TestLanediagRetriesAfterAQueueBusyDiagnosis(t *testing.T) {
	t.Parallel()
	head, base, headSHA, _ := diagRepo(t)
	output := append(timedOut(diagPkg, "1"), testGateFailed)
	var calls []string
	out := t.TempDir()
	record := diagRecord(t, out, headSHA, output...)
	if code, msg := diagAttempt(fakeDiag(head, []diagResult{queueBusyRun}, nil, &calls), record, head, base, out); code != 0 || !strings.Contains(msg, "-a1.txt: "+verdictQueueBusy) {
		t.Fatalf("a1: exit %d: %s", code, msg)
	}
	if attempts, _, err := laneAttempts(out, "win", headSHA[:7]); err != nil || len(attempts) != 0 {
		t.Errorf("after a1 queue-busy: attempts %q, %v; want none", attempts, err)
	}
	d := fakeDiag(head, []diagResult{passed}, nil, &calls)
	if code, msg := diagAttempt(d, record, head, base, out); code != 0 || !strings.Contains(msg, "-a2.txt: "+verdictLoad) {
		t.Fatalf("a2 after a queue-busy a1: exit %d: %s", code, msg)
	}
	if code, msg := diagCheck(d, out, head); code != 0 {
		t.Errorf("--check exit %d: %s", code, msg)
	}
	alone := t.TempDir()
	diagAttempt(fakeDiag(head, []diagResult{passed}, nil, &calls), diagRecord(t, alone, headSHA, output...), head, base, alone)
	got, _, err := laneAttempts(out, "win", headSHA[:7])
	want, _, err2 := laneAttempts(alone, "win", headSHA[:7])
	if err != nil || err2 != nil || len(got) != 1 || len(want) != 1 || !strings.HasSuffix(got[0], "-a2.txt") {
		t.Errorf("attempts %q (%v), the diagnosis alone %q (%v): want one each, the queue-busy a1 consuming none", got, err, want, err2)
	}
}

// TestLanediagKeepsAFinalVerdictFinal (P-90 (C3) (c)): after run
// not-load-interrupted a second lanediag still exits 2, and a committed a2
// still fails --check.
func TestLanediagKeepsAFinalVerdictFinal(t *testing.T) {
	t.Parallel()
	head, base, headSHA, _ := diagRepo(t)
	output := append(timedOut(diagPkg, "1"), testGateFailed)
	var calls []string
	out := t.TempDir()
	record := diagRecord(t, out, headSHA, output...)
	d := fakeDiag(head, []diagResult{failedRun}, []diagResult{passed}, &calls)
	if code, msg := diagAttempt(d, record, head, base, out); code != 0 || !strings.Contains(msg, "-a1.txt: "+verdictNot) {
		t.Fatalf("a1: exit %d: %s", code, msg)
	}
	if code, msg := diagAttempt(fakeDiag(head, []diagResult{passed}, nil, &calls), record, head, base, out); code != 2 || !strings.Contains(msg, "lanediag: verdict final: "+verdictNot) {
		t.Errorf("after a final verdict: exit %d: %s", code, msg)
	}
	// An a2 made after an undiagnosed a1 elsewhere, committed beside the final a1.
	other := t.TempDir()
	r2 := diagRecord(t, other, headSHA, output...)
	diagAttempt(fakeDiag(head, []diagResult{waitOver}, nil, &calls), r2, head, base, other)
	if code, msg := diagAttempt(fakeDiag(head, []diagResult{passed}, nil, &calls), r2, head, base, other); code != 0 {
		t.Fatalf("a2 elsewhere: exit %d: %s", code, msg)
	}
	ms, _ := filepath.Glob(filepath.Join(other, "*-a2*"))
	for _, m := range ms {
		b, err := os.ReadFile(m)
		if err != nil || os.WriteFile(filepath.Join(out, filepath.Base(m)), b, 0o644) != nil {
			t.Fatal(err)
		}
	}
	if code, msg := diagCheck(d, out, head); code != 1 || !strings.Contains(msg, "-a1.txt: an attempt after "+verdictNot) {
		t.Errorf("--check of an a2 after a final a1: exit %d: %s", code, msg)
	}
}

// TestLanediagCheckBoundsQueueBusy (P-90 (C3) (a), (d)): --check rejects a
// merge-base file after a queue-busy run, and names the second of two
// consecutive run queue-busy class files. Each subtest holds its own diagRepo
// repository (leasedDiagRepo), so the parallel subtests share no git worktree.
func TestLanediagCheckBoundsQueueBusy(t *testing.T) {
	t.Parallel()
	output := append(timedOut(diagPkg, "1"), testGateFailed)
	t.Run("a merge-base run after a queue busy", func(t *testing.T) {
		t.Parallel()
		head, base, headSHA, baseSHA := leasedDiagRepo(t)
		sha7 := headSHA[:7]
		var calls []string
		out := t.TempDir()
		record := diagRecord(t, out, headSHA, output...)
		d := fakeDiag(head, []diagResult{queueBusyRun}, nil, &calls)
		if code, msg := diagAttempt(d, record, head, base, out); code != 0 {
			t.Fatalf("diagAttempt: exit %d: %s", code, msg)
		}
		same := fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", sha7)
		b, err := os.ReadFile(filepath.Join(out, same))
		if err != nil {
			t.Fatal(err)
		}
		// The same run, as the merge-base run it would be.
		body := string(b[:bytes.LastIndex(bytes.TrimSuffix(b, []byte("\n")), []byte("\n"))+1])
		body = strings.Replace(strings.Replace(body, "commit: "+headSHA+"\n", "commit: "+baseSHA+"\n", 1), "\nbase: -\n", "\nbase: "+baseSHA+"\n", 1)
		if err := writeSealed(filepath.Join(out, strings.Replace(same, ".txt", "-base.txt", 1)), []byte(body)); err != nil {
			t.Fatal(err)
		}
		class := filepath.Join(out, fmt.Sprintf("class-win-%s-20261211T0811Z-a1.txt", sha7))
		lines := readClass(t, class)
		lines[1] += " " + strings.Replace(same, ".txt", "-base.txt", 1)
		os.Remove(class)
		if err := writeSealed(class, []byte(strings.Join(lines, "\n")+"\n")); err != nil {
			t.Fatal(err)
		}
		if code, msg := diagCheck(d, out, head); code != 1 || !strings.Contains(msg, "a merge-base run after a queue busy") {
			t.Errorf("--check exit %d: %s", code, msg)
		}
	})
	t.Run("two consecutive queue-busy files", func(t *testing.T) {
		t.Parallel()
		head, base, headSHA, _ := leasedDiagRepo(t)
		sha7 := headSHA[:7]
		var calls []string
		out := t.TempDir()
		record := diagRecord(t, out, headSHA, output...)
		d := fakeDiag(head, []diagResult{queueBusyRun, queueBusyRun}, nil, &calls)
		for _, a := range []string{"a1", "a2"} {
			if code, msg := diagAttempt(d, record, head, base, out); code != 0 || !strings.Contains(msg, "-"+a+".txt: "+verdictQueueBusy) {
				t.Fatalf("%s: exit %d: %s", a, code, msg)
			}
		}
		if code, msg := diagCheck(d, out, head); code != 1 || !strings.Contains(msg, fmt.Sprintf("class-win-%s-20261211T0811Z-a2.txt: a second consecutive %s", sha7, verdictQueueBusy)) {
			t.Errorf("--check exit %d: %s", code, msg)
		}
	})
}

// TestLanediagTreatsATurnRefusalAsBusy (P-90 (C3)): a run's exit 124 is class
// undiagnosed, as an exit 121 is, on the commit and on the merge base, and the
// attempt is a run undiagnosed attempt.
func TestLanediagTreatsATurnRefusalAsBusy(t *testing.T) {
	t.Parallel()
	slow := ran("lanerun: exit 0", string(passed.output), 901*time.Second)
	for name, runs := range map[string][2][]diagResult{
		"on the commit":     {{turnRun}, nil},
		"on the merge base": {{slow}, {turnRun}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			head, base, headSHA, _ := leasedDiagRepo(t)
			out := t.TempDir()
			record := diagRecord(t, out, headSHA, append(timedOut(diagPkg, "1"), testGateFailed)...)
			var calls []string
			d := fakeDiag(head, runs[0], runs[1], &calls)
			if code, msg := diagAttempt(d, record, head, base, out); code != 0 || !strings.Contains(msg, "-a1.txt: "+verdictUndiag) {
				t.Fatalf("exit %d: %s", code, msg)
			}
			if lines := readClass(t, filepath.Join(out, fmt.Sprintf("class-win-%s-20261211T0811Z-a1.txt", headSHA[:7]))); strings.Fields(lines[1])[2] != classUndiag {
				t.Errorf("class line %q, want %s", lines[1], classUndiag)
			}
			if code, msg := diagCheck(d, out, head); code != 0 {
				t.Errorf("--check exit %d: %s", code, msg)
			}
			if attempts, _, err := laneAttempts(out, "win", headSHA[:7]); err != nil || len(attempts) != 1 {
				t.Errorf("attempts %q, %v; want the one run undiagnosed", attempts, err)
			}
		})
	}
}

// TestLanediagPassesItsTicketAndYields (P-90 (C7), (C8)): every outer lanerun
// --lock argument list lanediag builds holds --ticket <sha7>-<lane>
// --turn-follows, never the WSL supervisor command inside it; lanediag's own
// next turn ends on every way out of a diagnosis, another ticket's is left
// byte-identical, and a queue lock busy at the yield leaves state as it is.
func TestLanediagPassesItsTicketAndYields(t *testing.T) {
	t.Parallel()
	d := &lanediag{lane: "wsl", distro: "Ubuntu-24.04", wslGate: "/home/dsh/src/hg", floor: "1.27.5"}
	command, _ := d.diagCommand(d.moduleDir("/home/dsh/src/c", "src/m"), []string{"test", "./p"}, 45*time.Minute, `C:\T\lanediag-1`)
	args := diagLanerunArgs(`C:\L\lanes.lock`, "abcdef0-wsl", diagHold, "log", command)
	sep := slices.Index(args, "--")
	if i := slices.Index(args, "--ticket"); i < 0 || i > sep || args[i+1] != "abcdef0-wsl" || !slices.Contains(args[:sep], "--turn-follows") {
		t.Errorf("the outer lanerun arguments %q lack --ticket abcdef0-wsl --turn-follows", args[:sep])
	}
	for _, flag := range []string{"--ticket", "--queue", "--turn-follows"} {
		if slices.ContainsFunc(args[sep:], func(a string) bool { return strings.Contains(a, flag) }) {
			t.Errorf("the WSL supervisor command holds %s: %q", flag, args[sep:])
		}
	}

	_, _, headSHA, _ := leasedDiagRepo(t) // the case table's; each subtest leases its own
	own, other := headSHA[:7]+"-win", "1234567-win"
	output := append(timedOut(diagPkg, "1"), testGateFailed)
	setState := func(t *testing.T, f *laneQueueFixture, s laneQueueState) string {
		t.Helper()
		if err := os.MkdirAll(f.queue, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.queue, laneQueueStateName), []byte(s.String()+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return f.state()
	}
	for _, c := range []struct {
		name     string
		runs     []diagResult
		atBase   bool // --head is the merge base's worktree, not the record's
		next     string
		wantCode int
	}{
		{"its diagnosis ends in success", []diagResult{passed}, false, own, 0},
		{"its diagnosis ends in an error before its first run", nil, true, own, 2},
		{"its diagnosis ends in a refused run", []diagResult{waitOver}, false, own, 0},
		{"another ticket owns the turn", []diagResult{turnRun}, false, other, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			head, base, _, _ := leasedDiagRepo(t)
			f := newLaneQueueFixture(t, 0)
			before := setState(t, f, laneQueueState{kind: "released", gen: 3, stamp: time.Now(), next: c.next})
			out := t.TempDir()
			var calls []string
			d := fakeDiag(head, c.runs, nil, &calls)
			d.lock = f.lock
			h := head
			if c.atBase {
				h = base
			}
			if code, msg := diagAttempt(d, diagRecord(t, out, headSHA, output...), h, base, out); code != c.wantCode {
				t.Fatalf("exit %d, want %d: %s", code, c.wantCode, msg)
			}
			s := f.parsedState()
			if c.next == own && (s.kind != "released" || s.next != "" || s.gen != 4) {
				t.Errorf("state after its diagnosis = %q, want its turn yielded at gen 4", f.state())
			}
			if c.next == other {
				if got := f.state(); got != before {
					t.Errorf("its yield changed another ticket's turn: %q, want %q", got, before)
				}
				code, log := f.try(other)
				wantExit(t, other+" inside its window", code, 0, log)
			}
		})
	}
	t.Run("the queue lock is busy at its yield", func(t *testing.T) {
		t.Parallel()
		head, base, _, _ := leasedDiagRepo(t)
		f := newLaneQueueFixture(t, 0)
		before := setState(t, f, laneQueueState{kind: "released", gen: 3, stamp: time.Now(), next: own})
		hold := f.holdQueue()
		out := t.TempDir()
		var calls []string
		d := fakeDiag(head, nil, nil, &calls)
		d.lock = f.lock
		if code, msg := diagAttempt(d, diagRecord(t, out, headSHA, output...), base, base, out); code != 2 || !strings.Contains(msg, "lanediag: yield "+own+": queue busy") {
			t.Errorf("exit %d, want 2 and the yield not made: %s", code, msg)
		}
		hold.resume(t)
		hold.wait(t)
		if got := f.state(); got != before {
			t.Fatalf("a yield at a busy queue changed state: %q, want %q", got, before)
		}
		code, log := f.try(other)
		wantTurn(t, other+" in the unyielded turn", code, log, own)
		f.pass(f.window + 500*time.Millisecond)
		code, log = f.try(other)
		wantExit(t, other+" after the turn's window", code, 0, log)
	})
}
