package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
		os.Exit(run(context.Background(), args, os.Stdout, os.Stderr))
	}
	os.Exit(4)
}

// lanerunIn runs harness-gate lanerun with args in this process and returns its
// exit and log.
func lanerunIn(t *testing.T, log string, args ...string) (int, string) {
	t.Helper()
	t.Setenv(laneHelperEnv, "1")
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
	code, log := lanerunIn(t, filepath.Join(dir, "log1"), append([]string{"--lock", lock, "--wait", "5s", "--hold", "60s", "--"}, laneHelper("marker", marker)...)...)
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
	if code, log := lanerunIn(t, filepath.Join(dir, "log2"), append([]string{"--lock", lock, "--wait", "5s", "--hold", "60s", "--"}, laneHelper("exit", "7")...)...); code != 7 || !strings.Contains(log, "lanerun: acquired after 0.") {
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
		code, log := lanerunIn(t, filepath.Join(dir, fmt.Sprintf("log%d", i)), append([]string{"--lock", lock, "--wait", "60s", "--hold", "60s", "--"}, laneHelper("marker", marker)...)...)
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
	code, log := lanerunIn(t, filepath.Join(dir, "log"), append([]string{"--lock", lock, "--wait", "2s", "--hold", "60s", "--"}, laneHelper("marker", marker)...)...)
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
			args := append([]string{"lanerun", "--log", filepath.Join(t.TempDir(), "log"), "--lock", c.lock, "--wait", "5s", "--hold", c.hold, "--"}, c.command...)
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
	code, log := lanerunIn(t, filepath.Join(dir, "log"), append([]string{"--lock", lock, "--wait", "5s", "--hold", "3s", "--"}, laneHelper("grandchild", pidFile)...)...)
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
	h := laneHelper(append([]string{"lanerun", "--lock", lock, "--wait", "5s", "--hold", "10m", "--log", filepath.Join(dir, "log2"), "--"}, laneHelper("grandchild", pidFile)...)...)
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
