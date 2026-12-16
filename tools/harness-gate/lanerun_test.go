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
		setLaneHelperQueue()
		os.Exit(run(context.Background(), args, os.Stdout, os.Stderr))
	}
	os.Exit(4)
}

// laneTestRevision is the clean vcs.revision of the lanerun tests' launcher.
const laneTestRevision = "0123456789abcdef0123456789abcdef01234567"

// The helper lanerun's queue settings: its build ("<vcs.revision> <vcs.modified>",
// "-" for a missing setting; a clean laneTestRevision when unset), a hook
// ("<step> pause|close-pause <sync file>": at step, close the lane lock for
// close-pause, write <sync>.reached and wait for <sync>.go) and the handover
// window.
const (
	laneBuildEnv  = "HARNESS_GATE_LANERUN_BUILD"
	laneHookEnv   = "HARNESS_GATE_LANEQUEUE_HOOK"
	laneWindowEnv = "HARNESS_GATE_LANEQUEUE_WINDOW"
)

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

// setLaneHelperQueue applies the helper lanerun's queue settings.
func setLaneHelperQueue() {
	laneBuildInfo = laneTestBuild(laneTestRevision, "false")
	if f := strings.Fields(os.Getenv(laneBuildEnv)); len(f) == 2 {
		laneBuildInfo = laneTestBuild(strings.Trim(f[0], "-"), strings.Trim(f[1], "-"))
	}
	if w, err := time.ParseDuration(os.Getenv(laneWindowEnv)); err == nil {
		laneQueueWindow = w
	}
	if f := strings.Fields(os.Getenv(laneHookEnv)); len(f) == 3 {
		laneQueueHook = func(step string, laneLock io.Closer) {
			if step != f[0] {
				return
			}
			if f[1] == "close-pause" {
				laneLock.Close()
			}
			_ = os.WriteFile(f[2]+".reached", nil, 0o644)
			for end := time.Now().Add(2 * time.Minute); !exists(f[2]+".go") && time.Now().Before(end); {
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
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
	dir := t.TempDir()
	lock, queue, marker := filepath.Join(dir, "lanes.lock"), filepath.Join(dir, "queue"), filepath.Join(dir, "marker")
	build, head := "lanerun: build "+laneTestRevision+"\n", "lanerun: queue "+queue+" head "
	try := func(name, ticket string) (int, string) {
		return lanerunIn(t, filepath.Join(dir, name), append([]string{"--lock", lock, "--ticket", ticket, "--wait", "0s", "--hold", "60s", "--"}, laneHelper("marker", marker)...)...)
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
