package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// laneHelperEnv makes the test binary act as TestLanerunHelperProcess's child.
const laneHelperEnv = "HARNESS_GATE_LANERUN_HELPER"

// laneLockPollEnv is laneLockPoll in a TestLanerunHelperProcess child whose
// environment names it, so a standing launch tries again every few
// milliseconds (P-172 (1)).
const laneLockPollEnv = "HARNESS_GATE_LANERUN_POLL"

// init sets laneLockPoll in a helper child whose environment names it; in any
// other process it does nothing.
func init() {
	if os.Getenv(laneHelperEnv) != "1" {
		return
	}
	if d, err := time.ParseDuration(os.Getenv(laneLockPollEnv)); err == nil {
		laneLockPoll = d
	}
}

// laneHelper is the command line that re-runs this test binary as the helper
// with args.
func laneHelper(args ...string) []string {
	return append([]string{os.Args[0], "-test.run=^TestLanerunHelperProcess$", "--"}, args...)
}

// TestLanerunHelperProcess is the child of the lanerun tests: "marker <file>"
// writes the file, "exit <n>" exits n, "say <line> <n>" prints the line and exits
// n, "grandchild <pid file>" starts a sleeping
// grandchild, writes its PID and blocks, "sleep" blocks for 10 minutes, and
// "lanerun <args...>" is harness-gate lanerun.
func TestLanerunHelperProcess(t *testing.T) {
	if os.Getenv(laneHelperEnv) != "1" {
		t.Skip("helper process of the lanerun tests")
	}
	args := os.Args[slices.Index(os.Args, "--")+1:]
	switch args[0] {
	case "marker":
		if err := os.WriteFile(args[1], []byte("ran\n"), 0o644); err != nil {
			os.Exit(3)
		}
		os.Exit(0)
	case "exit":
		n, _ := strconv.Atoi(args[1])
		os.Exit(n)
	case "say":
		fmt.Println(args[1])
		n, _ := strconv.Atoi(args[2])
		os.Exit(n)
	case "grandchild":
		h := laneHelper("sleep")
		sleeper := exec.Command(h[0], h[1:]...)
		if err := sleeper.Start(); err != nil {
			os.Exit(3)
		}
		tmp := args[1] + ".tmp"
		if os.WriteFile(tmp, []byte(strconv.Itoa(sleeper.Process.Pid)), 0o644) != nil || os.Rename(tmp, args[1]) != nil {
			os.Exit(3)
		}
		<-time.After(10 * time.Minute)
		os.Exit(0)
	case "sleep":
		<-time.After(10 * time.Minute)
		os.Exit(0)
	case "lanerun":
		laneBuildInfo = laneTestBuild(laneTestRevision, "false")
		os.Exit(run(context.Background(), args, os.Stdout, os.Stderr))
	}
	os.Exit(4)
}

// laneTestRevision is the clean vcs.revision of the lanerun tests' launcher.
const laneTestRevision = "0123456789abcdef0123456789abcdef01234567"

// laneTestBuild is build information with the vcs settings rev and modified,
// each left out when "".
func laneTestBuild(rev, modified string) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) {
		bi := &debug.BuildInfo{}
		if rev != "" {
			bi.Settings = append(bi.Settings, debug.BuildSetting{Key: "vcs.revision", Value: rev})
		}
		if modified != "" {
			bi.Settings = append(bi.Settings, debug.BuildSetting{Key: "vcs.modified", Value: modified})
		}
		return bi, true
	}
}

// useLaneBuild makes this process's lanerun a launcher built from rev.
func useLaneBuild(t *testing.T, rev, modified string) {
	t.Helper()
	old := laneBuildInfo
	laneBuildInfo = laneTestBuild(rev, modified)
	t.Cleanup(func() { laneBuildInfo = old })
}

// lanerunIn runs harness-gate lanerun with args in this process, as a launcher
// with a clean vcs.revision, and returns its exit and log.
func lanerunIn(t *testing.T, log string, args ...string) (int, string) {
	t.Helper()
	t.Setenv(laneHelperEnv, "1")
	useLaneBuild(t, laneTestRevision, "false")
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"lanerun", "--log", log}, args...), &out, &errb)
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("lanerun log: %v (stderr %s)", err, errb.String())
	}
	return code, string(b)
}

// lanerunProcess is lanerunIn in a helper process, for a test that runs in
// parallel: it sets no variable of this process.
func lanerunProcess(t *testing.T, log string, args ...string) (int, string) {
	t.Helper()
	h := laneHelper(append([]string{"lanerun", "--log", log}, args...)...)
	cmd := exec.Command(h[0], h[1:]...)
	cmd.Env = append(os.Environ(), laneHelperEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("lanerun log: %v (output %s)", err, out)
	}
	return cmd.ProcessState.ExitCode(), string(b)
}

// checkLaneLogSeal fails unless log's last line is the sha256: line of the bytes
// before it.
func checkLaneLogSeal(t *testing.T, log string) {
	t.Helper()
	i := strings.LastIndex(log, "\nsha256: ") + 1
	sum := sha256.Sum256([]byte(log[:i]))
	if i == 0 || log[i:] != "sha256: "+hex.EncodeToString(sum[:])+"\n" {
		t.Errorf("the log does not end with the sha256: line of its bytes:\n%s", log)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// TestLanerunSetsUpTheLockInAFreshDirectory (P-44 (2) (a), (d)).
func TestLanerunSetsUpTheLockInAFreshDirectory(t *testing.T) {
	dir := t.TempDir()
	lock, marker := filepath.Join(dir, "fresh", "sub", "lanes.lock"), filepath.Join(dir, "marker")
	code, log := lanerunIn(t, filepath.Join(dir, "log1"), append([]string{"--lock", lock, "--ticket", "aaaaaaa-win", "--wait", "5s", "--hold", "60s", "--"}, laneHelper("marker", marker)...)...)
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, log)
	}
	for _, p := range []string{filepath.Dir(filepath.Dir(lock)), filepath.Dir(lock), lock, marker} {
		if !exists(p) {
			t.Errorf("%s does not exist", p)
		}
	}
	for _, want := range []string{"lanerun: lock " + lock + "\n", "lanerun: acquired after ", "lanerun: hold 1m0s\n", "lanerun: exit 0\n"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
	checkLaneLogSeal(t, log)
	start := time.Now()
	if code, log := lanerunIn(t, filepath.Join(dir, "log2"), append([]string{"--lock", lock, "--ticket", "aaaaaaa-win", "--wait", "5s", "--hold", "60s", "--"}, laneHelper("exit", "7")...)...); code != 7 || !strings.Contains(log, "lanerun: acquired after 0.") {
		t.Errorf("second run: exit %d, want the command's 7 at the first try:\n%s", code, log)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("second run took %s", took)
	}
}

// TestLanerunLockSetUpFailureStartsNothing (P-44 (2) (a)).
func TestLanerunLockSetUpFailureStartsNothing(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "marker")
	for i, lock := range []string{filepath.Join(file, "lanes.lock"), filepath.Join(dir)} {
		start := time.Now()
		code, log := lanerunIn(t, filepath.Join(dir, fmt.Sprintf("log%d", i)), append([]string{"--lock", lock, "--ticket", "aaaaaaa-win", "--wait", "60s", "--hold", "60s", "--"}, laneHelper("marker", marker)...)...)
		if code != laneExitSetup || !strings.Contains(log, "lanerun: lock error: ") {
			t.Errorf("%s: exit %d, want 120 with a lock error:\n%s", lock, code, log)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: took %s", lock, took)
		}
		if exists(marker) {
			t.Fatalf("%s: the command ran without the lock", lock)
		}
		checkLaneLogSeal(t, log)
	}
}

// TestLanerunGivesUpABusyLockAtTheWait (P-44 (2) (b)).
func TestLanerunGivesUpABusyLockAtTheWait(t *testing.T) {
	dir := t.TempDir()
	lock, marker := filepath.Join(dir, "lanes.lock"), filepath.Join(dir, "marker")
	held, err := acquireLaneLock(lock, 0, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	start := time.Now()
	code, log := lanerunIn(t, filepath.Join(dir, "log"), append([]string{"--lock", lock, "--ticket", "aaaaaaa-win", "--wait", "2s", "--hold", "60s", "--"}, laneHelper("marker", marker)...)...)
	if code != laneExitNotAcquired || !strings.Contains(log, "lanerun: not acquired within 2s\n") {
		t.Errorf("exit %d, want 121:\n%s", code, log)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("took %s", took)
	}
	if exists(marker) {
		t.Error("the command ran without the lock")
	}
	if f, err := acquireLaneLock(lock, 0, time.Millisecond); err != errLaneLockWait {
		if f != nil {
			f.Close()
		}
		t.Errorf("the test's handle lost the lock: %v", err)
	}
}

// TestLanerunFailsWhenItsLogCannotBeWritten: a log whose lines or seal cannot be
// written makes lanerun fail even though the command passed, so a run never
// reports success with incomplete evidence.
func TestLanerunFailsWhenItsLogCannotBeWritten(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	defer func(open func(string) (*laneLog, error)) { openLaneLog = open }(openLaneLog)
	openLaneLog = func(path string) (*laneLog, error) {
		l, err := createLaneLog(path)
		if err != nil {
			return nil, err
		}
		l.f.Close()
		// A read-only handle: every write fails, as on a full or vanished disk.
		l.f, err = os.Open(path)
		return l, err
	}
	t.Setenv(laneHelperEnv, "1")
	useLaneBuild(t, laneTestRevision, "false")
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, lock, hold string
		command          []string
		want, was        int
	}{
		// The command's own exit 0 is not reported as a whole run.
		{"command exit", filepath.Join(dir, "lanes.lock"), "60s", laneHelper("marker", marker), laneExitLog, 0},
		// lanerun's own exits are kept: the caller must still stop.
		{"set-up error", filepath.Join(blocker, "lanes.lock"), "60s", laneHelper("marker", marker+"2"), laneExitSetup, laneExitSetup},
		{"hold deadline", filepath.Join(dir, "lanes.lock"), "2s", laneHelper("sleep"), laneExitKilled, laneExitKilled},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			args := append([]string{"lanerun", "--log", filepath.Join(t.TempDir(), "log"), "--lock", c.lock, "--ticket", "aaaaaaa-win", "--wait", "5s", "--hold", c.hold, "--"}, c.command...)
			code := run(context.Background(), args, &out, &errb)
			if code != c.want || !strings.Contains(errb.String(), "harness-gate lanerun: log: write: ") || !strings.Contains(errb.String(), "seal: ") || !strings.Contains(errb.String(), fmt.Sprintf("the run's exit was %d", c.was)) {
				t.Errorf("exit %d, want %d naming the write and seal errors and exit %d; stderr:\n%s", code, c.want, c.was, errb.String())
			}
		})
	}
	if !exists(marker) {
		t.Error("the command did not run")
	}
	if exists(marker + "2") {
		t.Error("the command ran although the lock was not set up")
	}
}

// readPID waits up to a minute for the PID file a "grandchild" helper writes.
func readPID(t *testing.T, path string) int {
	t.Helper()
	for end := time.Now().Add(time.Minute); time.Now().Before(end); <-time.After(100 * time.Millisecond) {
		if b, err := os.ReadFile(path); err == nil {
			pid, err := strconv.Atoi(string(b))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
	}
	t.Fatalf("no PID in %s", path)
	return 0
}

// waitGone fails unless pid is gone within 10 seconds.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); processAlive(pid); <-time.After(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the grandchild %d is still running", pid)
		}
	}
}

// TestLanerunKillsTheWholeTreeBeforeReleasingTheLock (P-44 (2) (c), (d)): at the
// hold deadline the grandchild dies with the child; on Windows, killing lanerun
// itself also kills the tree (kill-on-close) and frees the lock.
func TestLanerunKillsTheWholeTreeBeforeReleasingTheLock(t *testing.T) {
	dir := t.TempDir()
	lock, pidFile := filepath.Join(dir, "lanes.lock"), filepath.Join(dir, "pid")
	start := time.Now()
	code, log := lanerunIn(t, filepath.Join(dir, "log"), append([]string{"--lock", lock, "--ticket", "aaaaaaa-win", "--wait", "5s", "--hold", "3s", "--"}, laneHelper("grandchild", pidFile)...)...)
	if code != laneExitKilled || !strings.Contains(log, "lanerun: killed at hold deadline 3s\n") {
		t.Fatalf("exit %d, want 122:\n%s", code, log)
	}
	if took := time.Since(start); took > 70*time.Second {
		t.Errorf("took %s", took)
	}
	checkLaneLogSeal(t, log)
	waitGone(t, readPID(t, pidFile))
	f, err := acquireLaneLock(lock, 0, time.Millisecond)
	if err != nil {
		t.Fatalf("the lock was not released: %v", err)
	}
	f.Close()
	if runtime.GOOS != "windows" {
		return
	}
	pidFile = filepath.Join(dir, "pid2")
	h := laneHelper(append([]string{"lanerun", "--lock", lock, "--ticket", "aaaaaaa-win", "--wait", "5s", "--hold", "10m", "--log", filepath.Join(dir, "log2"), "--"}, laneHelper("grandchild", pidFile)...)...)
	outer := exec.Command(h[0], h[1:]...)
	if err := outer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outer.Process.Kill(); _ = outer.Wait() })
	pid := readPID(t, pidFile)
	if err := outer.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = outer.Wait()
	waitGone(t, pid)
	f, err = acquireLaneLock(lock, 0, time.Millisecond)
	if err != nil {
		t.Fatalf("the lock was not released when lanerun died: %v", err)
	}
	f.Close()
}

// TestLanerunNeedsATicketWithALock (P-90 (C)): --lock without --ticket, or with a
// malformed one, is exit 120 with its lock error line, and nothing is started or
// queued.
func TestLanerunNeedsATicketWithALock(t *testing.T) {
	dir := t.TempDir()
	lock, marker := filepath.Join(dir, "lanes.lock"), filepath.Join(dir, "marker")
	for i, ticket := range [][]string{nil, {"--ticket", "aaaaaa-win"}, {"--ticket", "aaaaaaa-mac"}, {"--ticket", "AAAAAAA-win"}, {"--ticket", "aaaaaaa-win.ticket"}} {
		args := append(append([]string{"--lock", lock}, ticket...), "--wait", "0s", "--hold", "60s", "--")
		code, log := lanerunIn(t, filepath.Join(dir, fmt.Sprintf("log%d", i)), append(args, laneHelper("marker", marker)...)...)
		if code != laneExitSetup || !strings.HasPrefix(log, "lanerun: lock error: --ticket required with --lock\n") {
			t.Errorf("%q: exit %d, want 120 with the ticket error:\n%s", ticket, code, log)
		}
		checkLaneLogSeal(t, log)
	}
	for _, p := range []string{marker, lock, filepath.Join(dir, "queue")} {
		if exists(p) {
			t.Errorf("%s exists: a run without a ticket started or queued", p)
		}
	}
}

// TestLanerunRefusesABuildWithoutACleanRevision (P-90 (C4)): a launcher with no
// vcs.revision, or one built from a modified tree, is exit 120 and starts nothing.
func TestLanerunRefusesABuildWithoutACleanRevision(t *testing.T) {
	t.Setenv(laneHelperEnv, "1")
	for _, c := range []struct{ name, rev, modified string }{
		{"no revision", "", ""},
		{"no revision, not modified", "", "false"},
		{"modified", laneTestRevision, "true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			lock, marker, logPath := filepath.Join(dir, "lanes.lock"), filepath.Join(dir, "marker"), filepath.Join(dir, "log")
			useLaneBuild(t, c.rev, c.modified)
			var out, errb bytes.Buffer
			code := run(context.Background(), append([]string{"lanerun", "--log", logPath, "--lock", lock, "--ticket", "aaaaaaa-win", "--wait", "0s", "--hold", "60s", "--"}, laneHelper("marker", marker)...), &out, &errb)
			b, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if code != laneExitSetup || !strings.HasPrefix(string(b), "lanerun: lock error: build: no clean vcs.revision\n") {
				t.Errorf("exit %d, want 120 with the build error:\n%s", code, b)
			}
			for _, p := range []string{marker, lock, filepath.Join(dir, "queue")} {
				if exists(p) {
					t.Errorf("%s exists: a launcher without a clean revision started or queued", p)
				}
			}
		})
	}
}

// TestLanerunWritesItsBuildLineFirst (P-90 (C2), (C4)): the first log line of a
// run, of a turn refusal (exit 124) and of a queue busy at the try (exit 125) is
// the build line; only a process that held the queue lock writes a queue line,
// and an exit 124 names the turn and every live ticket, oldest first.
func TestLanerunWritesItsBuildLineFirst(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lock, queue, marker := filepath.Join(dir, "lanes.lock"), filepath.Join(dir, "queue"), filepath.Join(dir, "marker")
	build, head := "lanerun: build "+laneTestRevision+"\n", "lanerun: queue "+queue+" head "
	try := func(name, ticket string) (int, string) {
		return lanerunProcess(t, filepath.Join(dir, name), append([]string{"--lock", lock, "--ticket", ticket, "--wait", "0s", "--hold", "60s", "--"}, laneHelper("marker", marker)...)...)
	}
	if code, log := try("run", "aaaaaaa-win"); code != 0 || !strings.HasPrefix(log, build) || !strings.Contains(log, head+"none\n") {
		t.Errorf("run: exit %d, want 0 with the build line first and the queue line:\n%s", code, log)
	}
	held, err := acquireLaneLock(lock, 0, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if code, log := try("busy", "bbbbbbb-win"); code != laneExitNotAcquired || !strings.HasPrefix(log, build) || !strings.Contains(log, head+"bbbbbbb-win\n") {
		t.Errorf("busy: exit %d, want 121 keeping its ticket:\n%s", code, log)
	}
	held.Close()
	code, log := try("turn", "ccccccc-wsl")
	if code != laneExitTurn || !strings.HasPrefix(log, build) || !strings.Contains(log, head+"bbbbbbb-win\n") {
		t.Errorf("turn: exit %d, want 124 with the build line first:\n%s", code, log)
	}
	stamp := func(name string) string {
		b, err := os.ReadFile(filepath.Join(queue, name+laneTicketSuffix))
		if err != nil {
			t.Fatal(err)
		}
		tk, err := parseLaneTicket(name, b)
		if err != nil {
			t.Fatal(err)
		}
		return tk.first.UTC().Format(laneQueueStamp)
	}
	if !regexp.MustCompile(`(?m)^lanerun: turn of bbbbbbb win until \d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`).MatchString(log) ||
		!strings.Contains(log, "\nlanerun: queue bbbbbbb-win "+stamp("bbbbbbb-win")+"; ccccccc-wsl "+stamp("ccccccc-wsl")+"\n") {
		t.Errorf("turn: the log does not name the head's turn and every ticket, oldest first:\n%s", log)
	}
	ql, err := acquireLaneLock(filepath.Join(queue, laneQueueLockName), 0, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer ql.Close()
	code, log = try("queue-busy", "ddddddd-win")
	if code != laneExitQueueBusy || !strings.HasPrefix(log, build) || !strings.Contains(log, "\nlanerun: queue busy after 10s\n") || strings.Contains(log, head) {
		t.Errorf("queue busy: exit %d, want 125 with the build line first and no queue line:\n%s", code, log)
	}
	if exists(filepath.Join(queue, "ddddddd-win"+laneTicketSuffix)) {
		t.Error("queue busy: a try that never held the queue lock wrote a ticket")
	}
	checkLaneLogSeal(t, log)
}

// TestLanerunStandsThroughABusyLock (P-172 (1)): a standing launch behind a
// holder keeps its ticket through many busy tries, acquires after the release
// inside its window, runs its command and removes its ticket.
func TestLanerunStandsThroughABusyLock(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	A, B := "aaaaaaa-win", "bbbbbbb-win"
	a := f.start(A, "release pause", nil)
	a.reached(t)
	marker := filepath.Join(f.dir, "marker")
	b := f.stand(B, time.Minute, "marker", marker)
	b.logged(t, "\nlanerun: standing: ticket "+B+" first ")
	time.Sleep(500 * time.Millisecond) // several more busy tries
	if exists(marker) {
		t.Fatal("the standing launch ran its command while the lock was held")
	}
	a.resume(t)
	code, log := a.wait(t)
	wantExit(t, "holder", code, 0, log)
	code, log = b.wait(t)
	wantExit(t, "standing launch", code, 0, log)
	if !strings.Contains(log, "\nlanerun: lock "+f.lock+"\nlanerun: stand 1m0s\n") {
		t.Errorf("the log lacks the stand line right after the lock line:\n%s", log)
	}
	if n := strings.Count(log, "lanerun: standing: ticket "); n != 1 {
		t.Errorf("the log holds %d standing: ticket lines, want 1:\n%s", n, log)
	}
	if !strings.Contains(log, "\nlanerun: acquired after ") || !strings.Contains(log, "\nlanerun: exit 0\n") || strings.Contains(log, "lanerun: stood ") || strings.Contains(log, "lanerun: last try at ") {
		t.Errorf("the standing launch did not acquire and run:\n%s", log)
	}
	if !exists(marker) {
		t.Error("the standing launch did not run its command")
	}
	if f.hasTicket(B) {
		t.Error("the standing launch kept its ticket after it acquired")
	}
	checkLaneLogSeal(t, log)
	f.laneLockFree("the standing launch")
}

// wantLastTry checks that a stand of d that ended without the lock logs, in
// this order, `lanerun: stood <d> without the lock`, `lanerun: last try at
// <stamp>` and then exit, the line it exits on (P-172 (1)); that the log holds
// one last try line; and that its stamp parses with laneQueueStamp and falls
// between start, taken before the launch, and end, taken after the launcher
// exited. It returns the stamp.
func wantLastTry(t *testing.T, log string, d time.Duration, exit string, start, end time.Time) time.Time {
	t.Helper()
	re := regexp.MustCompile(`\nlanerun: stood ` + regexp.QuoteMeta(d.String()) + ` without the lock\nlanerun: last try at ([^\n]*)\n` + regexp.QuoteMeta(exit))
	m := re.FindStringSubmatch(log)
	if m == nil {
		t.Errorf("the log does not end the stand with the stood line, the last try line and %q, in that order:\n%s", exit, log)
		return time.Time{}
	}
	if n := strings.Count(log, "lanerun: last try at "); n != 1 {
		t.Errorf("the log holds %d last try lines, want 1:\n%s", n, log)
	}
	at, err := time.Parse(laneQueueStamp, m[1])
	if err != nil {
		t.Errorf("the last try stamp %q does not parse with %q: %v", m[1], laneQueueStamp, err)
		return time.Time{}
	}
	// The stamp is cut to the millisecond, so the start is too.
	if lo := start.Truncate(time.Millisecond); at.Before(lo) || at.After(end) {
		t.Errorf("the last try at %s is not between the launch at %s and the launcher's exit at %s", m[1], stamp(lo), stamp(end))
	}
	return at
}

// TestLanerunStandEndsWithoutTheLock (P-172 (1)): a stand whose every try is
// refused ends at d as its last try was refused, logging the stood line, then
// the last try line with the time that try decided at, then exit 121 with the
// not acquired line behind a busy lock, keeping its ticket, or 124 with the
// turn and queue lines behind another ticket's turn.
func TestLanerunStandEndsWithoutTheLock(t *testing.T) {
	t.Parallel()
	A, B, C := "aaaaaaa-win", "bbbbbbb-win", "ccccccc-wsl"
	t.Run("lock busy", func(t *testing.T) {
		t.Parallel()
		f := newLaneQueueFixture(t, 0)
		a := f.start(A, "release pause", nil)
		a.reached(t)
		marker := filepath.Join(f.dir, "marker")
		start := time.Now()
		code, log := f.stand(B, time.Second, "marker", marker).wait(t)
		end := time.Now()
		wantExit(t, "stand behind a busy lock", code, laneExitNotAcquired, log)
		if took := end.Sub(start); took < time.Second {
			t.Errorf("the stand ended after %s, want 1s", took)
		}
		wantLastTry(t, log, time.Second, "lanerun: not acquired within 1s\n", start, end)
		if !f.hasTicket(B) || exists(marker) {
			t.Errorf("ticket kept %v, command ran %v: want the ticket kept and nothing run", f.hasTicket(B), exists(marker))
		}
		checkLaneLogSeal(t, log)
		a.resume(t)
		code, log = a.wait(t)
		wantExit(t, "holder", code, 0, log)
	})
	t.Run("turn", func(t *testing.T) {
		t.Parallel()
		f := newLaneQueueFixture(t, 0)
		h := f.start("0000000-wsl", "release pause", nil)
		h.reached(t)
		code, log := f.try(C)
		wantExit(t, "C while the lock is held", code, laneExitNotAcquired, log)
		h.resume(t)
		code, log = h.wait(t)
		wantExit(t, "holder", code, 0, log)
		start := time.Now()
		code, log = f.stand(B, time.Second).wait(t)
		end := time.Now()
		wantTurn(t, "stand behind C's turn", code, log, C)
		wantLastTry(t, log, time.Second, "lanerun: turn of ccccccc wsl until ", start, end)
		want := "\nlanerun: queue " + C + " " + stamp(f.readTicket(C).first) + "; " + B + " " + stamp(f.readTicket(B).first) + "\n"
		if !strings.Contains(log, want) || strings.Contains(log, "not acquired within") {
			t.Errorf("the log does not end the stand with the turn line and %q:\n%s", want, log)
		}
		checkLaneLogSeal(t, log)
	})
	// A lock freed after the stand's last try but before d is not taken: a
	// sleep that reaches d ends the stand, and no try is made at or after d.
	t.Run("no try at the deadline", func(t *testing.T) {
		t.Parallel()
		f := newLaneQueueFixture(t, 0)
		a := f.start(A, "release pause", nil)
		a.reached(t)
		marker := filepath.Join(f.dir, "marker")
		start := time.Now()
		b := f.standEvery(B, 2*time.Second, time.Minute, "marker", marker)
		b.logged(t, "\nlanerun: standing: ticket "+B+" first ")
		a.resume(t)
		code, log := a.wait(t)
		wantExit(t, "holder", code, 0, log)
		code, log = b.wait(t)
		end := time.Now()
		wantExit(t, "stand whose deadline falls before its next try", code, laneExitNotAcquired, log)
		if took := end.Sub(start); took < 2*time.Second || took > 30*time.Second {
			t.Errorf("the stand ended after %s, want at its 2s, not at its next try a minute on", took)
		}
		wantLastTry(t, log, 2*time.Second, "lanerun: not acquired within 2s\n", start, end)
		if strings.Contains(log, "lanerun: acquired after") || exists(marker) {
			t.Errorf("the stand tried again at or after its deadline:\n%s", log)
		}
		if tk := f.readTicket(B); !tk.latest.Equal(tk.first) {
			t.Errorf("the ticket's latest stamp %s is after its first %s: a second try was made", stamp(tk.latest), stamp(tk.first))
		}
		checkLaneLogSeal(t, log)
		f.laneLockFree("the ended stand")
	})
}

// TestLanerunStandEndsOnAnInterrupt (P-172 (1)): an interrupt (ctx ended, as
// main's signal.NotifyContext ends it on Ctrl+C) during a stand's pause ends the
// stand at once as its last try was refused, without waiting for the next try:
// exit 121 with the interrupted, last try and not acquired lines, the ticket
// kept, nothing acquired and the command never run. The launch runs in this
// process, whose laneLockPoll stays 30 s, so a stand that ignored the interrupt
// would not end before the test's bound.
func TestLanerunStandEndsOnAnInterrupt(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	A, B := "aaaaaaa-win", "bbbbbbb-win"
	a := f.start(A, "release pause", nil)
	a.reached(t)
	p := &laneQueueProc{log: f.name(B + ".log")}
	marker := filepath.Join(f.dir, "marker")
	l, err := createLaneLog(p.log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	start := time.Now()
	go func() {
		done <- lockedLane(ctx, l, f.lock, f.queue, B, "", 0, time.Hour, time.Minute, laneHelper("marker", marker), io.Discard, io.Discard)
	}()
	for end := time.Now().Add(2 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(p.log); err == nil && strings.Contains(string(b), "\nlanerun: standing: ticket "+B+" first ") {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the stand never logged its standing: ticket line")
		}
	}
	interrupted := time.Now()
	cancel()
	var code int
	select {
	case code = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the stand did not end within 10s of the interrupt (laneLockPoll %s)", laneLockPoll)
	}
	end := time.Now()
	if err := l.close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p.log)
	if err != nil {
		t.Fatal(err)
	}
	log := string(b)
	wantExit(t, "interrupted stand", code, laneExitNotAcquired, log)
	if took := end.Sub(interrupted); took > 5*time.Second {
		t.Errorf("the stand ended %s after the interrupt, want at once", took)
	}
	re := regexp.MustCompile(`\nlanerun: stand interrupted after [^\n]* without the lock\nlanerun: last try at ([^\n]*)\nlanerun: not acquired within [^\n]*\nsha256: `)
	m := re.FindStringSubmatch(log)
	if m == nil {
		t.Fatalf("the log does not end the stand with the interrupted, last try and not acquired lines, in that order:\n%s", log)
	}
	if at, err := time.Parse(laneQueueStamp, m[1]); err != nil || at.Before(start.Truncate(time.Millisecond)) || at.After(interrupted) {
		t.Errorf("the last try at %s is not a stamp between the launch and the interrupt (%v)", m[1], err)
	}
	if strings.Contains(log, "lanerun: acquired after") || strings.Contains(log, "lanerun: stood ") || strings.Contains(log, "lanerun: command ") || exists(marker) {
		t.Errorf("the interrupted stand acquired, ran or stood on:\n%s", log)
	}
	if !f.hasTicket(B) {
		t.Error("the interrupted stand removed its ticket, want it kept as a refusal keeps it")
	}
	checkLaneLogSeal(t, log)
	a.resume(t)
	code, log = a.wait(t)
	wantExit(t, "holder", code, 0, log)
	f.laneLockFree("the interrupted stand")
}

// TestLanerunStandQueueBusyExitsAtOnce (P-172 (1)): a standing launch whose try
// finds the queue lock busy exits 125 after the one 10 s wait, prints no stood
// or last try line and leaves state and every ticket byte-identical.
func TestLanerunStandQueueBusyExitsAtOnce(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	a := f.start("aaaaaaa-win", "release pause", nil)
	a.reached(t)
	code, log := f.try("bbbbbbb-win")
	wantExit(t, "B while A holds", code, laneExitNotAcquired, log)
	a.resume(t)
	code, log = a.wait(t)
	wantExit(t, "A", code, 0, log)
	before := f.snapshot()
	h := f.holdQueue()
	start := time.Now()
	code, log = f.stand("ccccccc-win", time.Minute).wait(t)
	wantExit(t, "stand at a busy queue", code, laneExitQueueBusy, log)
	if took := time.Since(start); took < laneQueueLockWait || took > 2*laneQueueLockWait {
		t.Errorf("the stand ended after %s, want one %s wait", took, laneQueueLockWait)
	}
	if !strings.Contains(log, "\nlanerun: stand 1m0s\nlanerun: queue busy after 10s\n") || strings.Contains(log, "lanerun: stood ") || strings.Contains(log, "lanerun: last try at ") || strings.Contains(log, "lanerun: standing: ") {
		t.Errorf("the log is not the stand line then the busy line, with no stood, last try or standing line:\n%s", log)
	}
	if after := f.snapshot(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("a stand at a busy queue changed the queue:\nbefore %q\nafter  %q", before, after)
	}
	checkLaneLogSeal(t, log)
	h.resume(t)
	h.wait(t)
}

// TestLanerunStandUsage (P-172 (1)): --stand at or below 0, above 1440 minutes,
// with a --wait above 0 or without --lock is a usage error: exit 2 with the
// usage line and no log.
func TestLanerunStandUsage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		args []string
	}{
		{"zero", []string{"--lock", "L", "--ticket", "aaaaaaa-win", "--stand", "0s"}},
		{"above 1440m", []string{"--lock", "L", "--ticket", "aaaaaaa-win", "--stand", "24h1m0s"}},
		{"with a wait", []string{"--lock", "L", "--ticket", "aaaaaaa-win", "--stand", "1m", "--wait", "1s"}},
		{"without a lock", []string{"--stand", "1m"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for i, a := range c.args {
				if a == "L" {
					c.args[i] = filepath.Join(dir, "lanes.lock")
				}
			}
			log, marker := filepath.Join(dir, "log"), filepath.Join(dir, "marker")
			args := append(append([]string{"lanerun", "--log", log, "--hold", "60s"}, c.args...), append([]string{"--"}, laneHelper("marker", marker)...)...)
			h := laneHelper(args...)
			cmd := exec.Command(h[0], h[1:]...)
			cmd.Env = append(os.Environ(), laneHelperEnv+"=1", laneLockPollEnv+"=50ms")
			var errb bytes.Buffer
			cmd.Stderr = &errb
			err := cmd.Run()
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if code != 2 || !strings.HasPrefix(errb.String(), "usage: harness-gate lanerun ") {
				t.Errorf("%q: exit %d, want 2 with the usage line; stderr:\n%s", c.args, code, errb.String())
			}
			for _, p := range []string{log, marker, filepath.Join(dir, "lanes.lock"), filepath.Join(dir, "queue")} {
				if exists(p) {
					t.Errorf("%q: %s exists after a usage error", c.args, p)
				}
			}
		})
	}
}
