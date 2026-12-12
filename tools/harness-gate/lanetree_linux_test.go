//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// supervisorHelperEnv makes the test binary act as TestSupervisorHelperProcess.
const supervisorHelperEnv = "HARNESS_GATE_SUPERVISOR_HELPER"

func supervisorHelper(args ...string) []string {
	return append([]string{os.Args[0], "-test.run=^TestSupervisorHelperProcess$", "--"}, args...)
}

// TestSupervisorHelperProcess is the supervised command: "detach <pid file>
// exit|block" starts a sleeper in a session of its own (setsid, as
// subprocesstest/detach_unix.go does), writes its PID, then exits 0 at once or
// blocks; "lockdir <dir> exit|block" makes dir read-only, then exits 0 or blocks.
func TestSupervisorHelperProcess(t *testing.T) {
	if os.Getenv(supervisorHelperEnv) != "1" {
		t.Skip("helper process of the supervisor tests")
	}
	args := os.Args[slices.Index(os.Args, "--")+1:]
	if args[0] == "lockdir" {
		if os.Chmod(args[1], 0o555) != nil {
			os.Exit(3)
		}
		if args[2] == "exit" {
			os.Exit(0)
		}
		<-time.After(10 * time.Minute)
		os.Exit(0)
	}
	if args[0] != "detach" {
		os.Exit(4)
	}
	h := laneHelper("sleep")
	sleeper := exec.Command(h[0], h[1:]...)
	sleeper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := sleeper.Start(); err != nil {
		os.Exit(3)
	}
	tmp := args[1] + ".tmp"
	if os.WriteFile(tmp, []byte(strconv.Itoa(sleeper.Process.Pid)), 0o644) != nil || os.Rename(tmp, args[1]) != nil {
		os.Exit(3)
	}
	if args[2] == "exit" {
		os.Exit(0)
	}
	<-time.After(10 * time.Minute)
	os.Exit(0)
}

// startSupervisor starts lanerun without --lock in a process of its own: a child
// subreaper reaps every orphan below it, which must not be the test binary.
func startSupervisor(t *testing.T, log string, stdin *os.File, args ...string) *exec.Cmd {
	t.Helper()
	t.Setenv(laneHelperEnv, "1")
	t.Setenv(supervisorHelperEnv, "1")
	h := laneHelper(append([]string{"lanerun", "--log", log}, args...)...)
	cmd := exec.Command(h[0], h[1:]...)
	cmd.Stdin = stdin
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// supervisorResult waits at most 70 seconds for the supervisor and returns its
// exit and log.
func supervisorResult(t *testing.T, cmd *exec.Cmd, log string) (int, string) {
	t.Helper()
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(70 * time.Second):
		t.Fatal("the supervisor did not end within 70 seconds")
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	checkLaneLogSeal(t, string(b))
	return cmd.ProcessState.ExitCode(), string(b)
}

// startSleeper starts a sleeper outside any supervisor, in a session of its own
// when setsid.
func startSleeper(t *testing.T, setsid bool) (*exec.Cmd, procEntry) {
	t.Helper()
	t.Setenv(laneHelperEnv, "1")
	h := laneHelper("sleep")
	cmd := exec.Command(h[0], h[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: setsid}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	p, err := readProcStat(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return cmd, p
}

// running fails unless p still runs with its start time.
func running(t *testing.T, what string, p procEntry) {
	t.Helper()
	if q, err := readProcStat(p.pid); err != nil || q.start != p.start || q.zombie {
		t.Errorf("the %s %d is not running: %+v %v", what, p.pid, q, err)
	}
}

func goneFromProc(t *testing.T, pid int) {
	t.Helper()
	if _, err := os.Stat("/proc/" + strconv.Itoa(pid)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("/proc/%d still exists (%v)", pid, err)
	}
}

func emptyState(t *testing.T, path string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || len(b) != 0 {
		t.Errorf("the tree-state file is not empty: %q %v", b, err)
	}
}

// TestSupervisorSweepsADetachedGrandchild (P-44 (2) (e)): the command's own exit
// does not leave its setsid grandchild alive, and a process the supervisor did
// not start lives.
func TestSupervisorSweepsADetachedGrandchild(t *testing.T) {
	dir := t.TempDir()
	_, bystander := startSleeper(t, false)
	log, state, pidFile := filepath.Join(dir, "log"), filepath.Join(dir, "state"), filepath.Join(dir, "pid")
	cmd := startSupervisor(t, log, nil, append([]string{"--hold", "3s", "--tree-state", state, "--"}, supervisorHelper("detach", pidFile, "exit")...)...)
	code, out := supervisorResult(t, cmd, log)
	if code != 0 || !strings.Contains(out, "lanerun: swept 1 processes\n") || !strings.Contains(out, "lanerun: exit 0\n") {
		t.Errorf("exit %d, want the command's 0 after sweeping 1 process:\n%s", code, out)
	}
	goneFromProc(t, readPID(t, pidFile))
	emptyState(t, state)
	running(t, "unrelated sleeper", bystander)
}

// TestSupervisorEndsAtEndOfInput (P-44 (2) (e), (3)): closing the supervisor's
// standard input sweeps the tree, setsid grandchild included, and ends with 122.
func TestSupervisorEndsAtEndOfInput(t *testing.T) {
	dir := t.TempDir()
	log, state, pidFile := filepath.Join(dir, "log"), filepath.Join(dir, "state"), filepath.Join(dir, "pid")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	cmd := startSupervisor(t, log, r, append([]string{"--hold", "10m", "--tree-state", state, "--end-on-stdin-eof", "--"}, supervisorHelper("detach", pidFile, "block")...)...)
	r.Close()
	grandchild := readPID(t, pidFile)
	<-time.After(2 * time.Second)
	w.Close()
	code, out := supervisorResult(t, cmd, log)
	if code != laneExitKilled || !strings.Contains(out, "lanerun: killed at end of input\n") || !strings.Contains(out, "lanerun: swept 2 processes\n") {
		t.Errorf("exit %d, want 122 at end of input after sweeping the child and grandchild:\n%s", code, out)
	}
	goneFromProc(t, grandchild)
	emptyState(t, state)
}

// TestSupervisorKillsOnlyMatchingLeftovers (P-44 (2) (e)): at set-up the
// supervisor kills a listed process whose start time matches and leaves one whose
// start time does not; a tree-state it cannot read is a set-up error.
func TestSupervisorKillsOnlyMatchingLeftovers(t *testing.T) {
	dir := t.TempDir()
	leftover, lp := startSleeper(t, true)
	_, bystander := startSleeper(t, false)
	state, log := filepath.Join(dir, "state"), filepath.Join(dir, "log")
	listed := fmt.Sprintf("%d %d\n%d %d\n", lp.pid, lp.start, bystander.pid, bystander.start+1)
	if err := os.WriteFile(state, []byte(listed), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := startSupervisor(t, log, nil, append([]string{"--hold", "60s", "--tree-state", state, "--"}, laneHelper("exit", "0")...)...)
	code, out := supervisorResult(t, cmd, log)
	if code != 0 || !strings.Contains(out, fmt.Sprintf("lanerun: killed leftover %d\n", lp.pid)) || strings.Contains(out, fmt.Sprintf("leftover %d\n", bystander.pid)) {
		t.Errorf("exit %d, want 0 after killing only leftover %d:\n%s", code, lp.pid, out)
	}
	_ = leftover.Wait()
	if ws, ok := leftover.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGKILL {
		t.Errorf("the leftover ended with %v, want SIGKILL", leftover.ProcessState)
	}
	running(t, "unrelated sleeper", bystander)
	emptyState(t, state)

	marker := filepath.Join(dir, "marker")
	cmd = startSupervisor(t, filepath.Join(dir, "log2"), nil, append([]string{"--hold", "60s", "--tree-state", dir, "--"}, laneHelper("marker", marker)...)...)
	if code, out := supervisorResult(t, cmd, filepath.Join(dir, "log2")); code != laneExitSetup || !strings.Contains(out, "lanerun: set-up error: tree-state: ") {
		t.Errorf("unreadable tree-state: exit %d, want 120:\n%s", code, out)
	}
	if exists(marker) {
		t.Error("the command ran after a set-up error")
	}
}

// stateDir is a directory for the tree-state file that the helper may make
// read-only; it is made writable again before t.TempDir is removed.
func stateDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	d := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(d, 0o755) })
	return d
}

// TestSupervisorStopsWhenItCannotTrackTheTree (P-44 (2) (e)): once the
// tree-state file cannot be rewritten, the supervisor stops the command at once
// (not at the hold deadline), sweeps it and fails with 120, not 122.
func TestSupervisorStopsWhenItCannotTrackTheTree(t *testing.T) {
	sd := stateDir(t)
	log := filepath.Join(filepath.Dir(sd), "log")
	start := time.Now()
	cmd := startSupervisor(t, log, nil, append([]string{"--hold", "10m", "--tree-state", filepath.Join(sd, "state"), "--"}, supervisorHelper("lockdir", sd, "block")...)...)
	code, out := supervisorResult(t, cmd, log)
	if code != laneExitSetup || !strings.Contains(out, "lanerun: killed on tree-state error\n") || !strings.Contains(out, "lanerun: tree-state error: ") || !strings.Contains(out, "lanerun: swept 1 processes\n") {
		t.Errorf("exit %d, want 120 after sweeping the command on a tree-state error:\n%s", code, out)
	}
	if strings.Contains(out, "lanerun: exit ") {
		t.Errorf("the log reports the command's exit as the outcome:\n%s", out)
	}
	if d := time.Since(start); d > time.Minute {
		t.Errorf("the supervisor ended after %s, want a stop well before the hold deadline", d)
	}
}

// TestSupervisorFailsWhenItCannotClearTheState (P-44 (2) (e)): a command that
// exits 0 does not make the run pass when the tree-state file cannot be
// rewritten or emptied afterwards.
func TestSupervisorFailsWhenItCannotClearTheState(t *testing.T) {
	sd := stateDir(t)
	log := filepath.Join(filepath.Dir(sd), "log")
	cmd := startSupervisor(t, log, nil, append([]string{"--hold", "60s", "--tree-state", filepath.Join(sd, "state"), "--"}, supervisorHelper("lockdir", sd, "exit")...)...)
	code, out := supervisorResult(t, cmd, log)
	if code != laneExitSetup || !strings.Contains(out, "lanerun: tree-state error: ") || strings.Contains(out, "lanerun: exit 0\n") {
		t.Errorf("exit %d, want 120 when the tree state cannot be cleared:\n%s", code, out)
	}
}

// TestSupervisedExitOrder: a tree not emptied outranks a tree-state error, which
// outranks a stop, which outranks the command's own exit.
func TestSupervisedExitOrder(t *testing.T) {
	bad := errors.New("read-only")
	for _, c := range []struct {
		left     []int
		stateErr error
		stopped  bool
		code     int
		want     int
	}{
		{[]int{7}, bad, true, 0, laneExitNotEmptied},
		{[]int{-1}, nil, false, 0, laneExitNotEmptied},
		{nil, bad, true, 0, laneExitSetup},
		{nil, bad, false, 0, laneExitSetup},
		{nil, bad, false, 1, laneExitSetup},
		{nil, nil, true, 0, laneExitKilled},
		{nil, nil, false, 0, 0},
		{nil, nil, false, 137, 137},
	} {
		if got := supervisedExit(c.left, c.stateErr, c.stopped, c.code); got != c.want {
			t.Errorf("supervisedExit(%v, %v, %v, %d) = %d, want %d", c.left, c.stateErr, c.stopped, c.code, got, c.want)
		}
	}
}

// TestParseProcStatCountsFieldsAfterTheCommand: a command name with spaces and
// parentheses does not shift the parent and start-time fields.
func TestParseProcStatCountsFieldsAfterTheCommand(t *testing.T) {
	line := "42 (a) b (c) S 7 42 42 0 -1 4194304 1 0 0 0 0 0 0 0 20 0 1 0 98765 1 1 1\n"
	p, err := parseProcStat(line)
	if err != nil || p != (procEntry{pid: 42, ppid: 7, start: 98765}) {
		t.Errorf("parseProcStat = %+v, %v", p, err)
	}
	if p, err := parseProcStat(strings.Replace(line, " S ", " Z ", 1)); err != nil || !p.zombie {
		t.Errorf("zombie: %+v, %v", p, err)
	}
}

// TestKillIfSameFailsClosedWithoutPidfd (P-44 (2) (e)): without pidfd_open (a
// kernel before 5.3) nothing is killed by PID, the error is returned, and a
// leftover in the tree-state file fails set-up instead of being skipped.
func TestKillIfSameFailsClosedWithoutPidfd(t *testing.T) {
	_, p := startSleeper(t, false)
	defer func(open func(int, int) (int, error)) { pidfdOpen = open }(pidfdOpen)
	pidfdOpen = func(int, int) (int, error) { return -1, unix.ENOSYS }
	if ok, err := killIfSame(p.pid, p.start); ok || !errors.Is(err, unix.ENOSYS) {
		t.Errorf("killIfSame = %v, %v; want false and ENOSYS", ok, err)
	}
	dir := t.TempDir()
	state := filepath.Join(dir, "tree-state")
	if err := writeTreeState(state, []procEntry{p}); err != nil {
		t.Fatal(err)
	}
	l, err := createLaneLog(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if err := killLeftovers(l, state); !errors.Is(err, unix.ENOSYS) {
		t.Errorf("killLeftovers = %v, want ENOSYS", err)
	}
	time.Sleep(200 * time.Millisecond)
	running(t, "sleeper", p)
}

// TestKillLeftoversSkipsAPidThatNoLongerExists: a tree-state file left by a stopped
// run outlives a WSL VM restart, and on that kernel pidfd_open answers ENOENT, not
// ESRCH, for a PID that does not exist. Such a leftover has nothing to kill, so
// set-up succeeds and empties the file instead of failing closed with exit 120.
func TestKillLeftoversSkipsAPidThatNoLongerExists(t *testing.T) {
	defer func(open func(int, int) (int, error)) { pidfdOpen = open }(pidfdOpen)
	pidfdOpen = func(int, int) (int, error) { return -1, unix.ENOENT }
	gone := procEntry{pid: 871, start: 12345}
	if ok, err := killIfSame(gone.pid, gone.start); ok || err != nil {
		t.Errorf("killIfSame = %v, %v; want false, nil", ok, err)
	}
	dir := t.TempDir()
	state := filepath.Join(dir, "tree-state")
	if err := writeTreeState(state, []procEntry{gone, {pid: 1904, start: 678}}); err != nil {
		t.Fatal(err)
	}
	l, err := createLaneLog(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if err := killLeftovers(l, state); err != nil {
		t.Fatalf("killLeftovers = %v, want nil", err)
	}
	if ents, err := readTreeState(state); err != nil || len(ents) != 0 {
		t.Errorf("tree-state after set-up = %v, %v; want empty", ents, err)
	}
}

// fakeProc points procRoot at a directory of stat files for the test.
func fakeProc(t *testing.T, stats map[int]string) string {
	t.Helper()
	dir := t.TempDir()
	for pid, stat := range stats {
		d := filepath.Join(dir, strconv.Itoa(pid))
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if stat != "" {
			if err := os.WriteFile(filepath.Join(d, "stat"), []byte(stat), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	old := procRoot
	procRoot = dir
	t.Cleanup(func() { procRoot = old })
	return dir
}

func statLine(pid, ppid int, start uint64) string {
	return fmt.Sprintf("%d (a b) S %d %s%d\n", pid, ppid, strings.Repeat("0 ", 17), start)
}

// TestProcErrorsAreNotTakenForVanished (P-44 (2) (e)): only a process whose
// /proc entry is gone counts as ended; a stat that cannot be read or parsed
// fails the listing, the kill and the sweep, which then reports the tree not
// emptied.
func TestProcErrorsAreNotTakenForVanished(t *testing.T) {
	_, p := startSleeper(t, false)
	fakeProc(t, map[int]string{10: statLine(10, 1, 5), 11: "", 12: statLine(12, 10, 6)})
	ds, err := descendants(1)
	if err != nil || len(ds) != 2 || ds[0].pid != 10 || ds[1].pid != 12 {
		t.Errorf("descendants = %+v, %v; want 10 and 12 (11 ended)", ds, err)
	}
	if ok, err := killIfSame(p.pid, p.start); ok || err != nil {
		t.Errorf("killIfSame of a process without a /proc entry = %v, %v; want false, nil", ok, err)
	}
	fakeProc(t, map[int]string{10: statLine(10, 1, 5), p.pid: "garbage"})
	if _, err := descendants(1); err == nil || !strings.Contains(err.Error(), "process "+strconv.Itoa(p.pid)) {
		t.Errorf("descendants with an unparsable stat = %v, want its error", err)
	}
	if ok, err := killIfSame(p.pid, p.start); ok || err == nil {
		t.Errorf("killIfSame with an unparsable stat = %v, %v; want an error", ok, err)
	}
	if _, left, err := sweepTree(1, func() {}, time.Minute); err == nil || !slices.Equal(left, []int{-1}) {
		t.Errorf("sweepTree = %v, %v; want [-1] and the error", left, err)
	}
	procRoot = "/proc"
	running(t, "sleeper", p)
}
