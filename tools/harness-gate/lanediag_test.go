package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const diagPkg = repoImportPrefix + "src/m/p"

// diagRepo makes a repository whose base commit holds the module src/m and whose
// head commit adds src/m/q; it returns worktrees of both and their SHAs.
func diagRepo(t *testing.T) (head, base, headSHA, baseSHA string) {
	t.Helper()
	root := t.TempDir()
	head, base = filepath.Join(root, "head"), filepath.Join(root, "base")
	git := func(dir string, args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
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
	write("src/m/p/p.go", "package p\n")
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
	head, base, headSHA, baseSHA := diagRepo(t)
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
			for _, want := range []string{"commit: " + headSHA + "\n", "lane record: " + filepath.Base(record) + "\n", "attempt: 1\n", "package: " + diagPkg + "\n", "base: " + wantBase + "\n", "lanerun: lock x\n", "command: GOWORK=off go -C ", "--- end of output ---\nexit: "} {
				if !strings.Contains(string(diag), want) {
					t.Errorf("diagnosis 1 lacks %q:\n%s", want, diag)
				}
			}
		})
	}
}

// TestLanediagStopsOnALockOrTreeError (P-44 (2), (5) (c)): lanerun exit 123, or a
// run whose lanerun log is unsealed or disagrees with lanerun's own exit (a log
// failure), ends the attempt with no class file, however the log reads.
func TestLanediagStopsOnALockOrTreeError(t *testing.T) {
	for name, run := range map[string]diagResult{
		"tree not emptied":                  notEmpty,
		"an unsealed log saying exit 0":     with(passed, func(r *diagResult) { r.sealed = false }),
		"exit 0 in the log, lanerun exit 2": with(passed, func(r *diagResult) { r.exit = laneExitLog }),
	} {
		t.Run(name, func(t *testing.T) {
			head, base, headSHA, _ := diagRepo(t)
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
		})
	}
}

// TestLanediagChecksItsWorktrees (P-33 (4), P-44 (5) (b)): the base must be the
// merge base of origin/main and the commit, and both worktrees clean; otherwise
// nothing runs and no file is written.
func TestLanediagChecksItsWorktrees(t *testing.T) {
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
			if ms, _ := filepath.Glob(filepath.Join(out, "*-a1*")); len(ms) != 0 {
				t.Errorf("files %v after a rejected worktree", ms)
			}
		})
	}
}

// TestLanediagNumbersAttemptsAndKeepsItsBound (P-44 (5), (7), (10)).
func TestLanediagNumbersAttemptsAndKeepsItsBound(t *testing.T) {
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
	head, base, headSHA, _ := diagRepo(t)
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
			reseal(t, filepath.Join(out, fmt.Sprintf("diag-win-%s-20261211T0811Z-a1-1.txt", sha7)), func(s string) string { return strings.Replace(s, "\nexit: 0\n", "\nexit: 1\n", 1) })
		}, "no merge-base diagnosis"},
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
