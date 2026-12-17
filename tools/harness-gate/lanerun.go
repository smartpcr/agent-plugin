package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// The exits of lanerun beside the command's own (P-44 (2)).
const (
	laneExitSetup       = 120 // the lock (or the supervisor) could not be set up; the command never started
	laneExitNotAcquired = 121 // the lock stayed busy for the whole wait; the command never started
	laneExitKilled      = 122 // the tree was killed at the hold deadline or on an interrupt
	laneExitNotEmptied  = 123 // a process of the tree was still alive after the kill wait
	laneExitTurn        = 124 // the lock was free but another ticket's turn (P-90 (C2)); the command never started
	laneExitQueueBusy   = 125 // the queue lock stayed busy at the try (P-90 (C1) (c)); nothing was read or started
)

// laneBuildInfo is the launcher's own build information; the tests replace it.
var laneBuildInfo = debug.ReadBuildInfo

// laneBuild is the commit the launcher was built from: its vcs.revision when the
// build stamped one and vcs.modified is not true (P-90 (C4)).
func laneBuild() (string, bool) {
	bi, ok := laneBuildInfo()
	if !ok || bi == nil {
		return "", false
	}
	rev, modified := "", ""
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	return rev, rev != "" && modified != "true"
}

// laneLockPoll is how often a busy lane lock is tried again (P-44 (2) (b)).
const laneLockPoll = 30 * time.Second

// laneKillWait bounds the wait for a killed tree to be gone (P-44 (2) (c)).
const laneKillWait = 60 * time.Second

// laneTree is a started command with every process it starts: a job object on
// Windows, a process group elsewhere.
type laneTree interface {
	kill() error           // kills every process of the tree
	alive() ([]int, error) // the processes of the tree still alive
	close() error          // releases the tree's handle once it is no longer needed
}

// laneSupervisor holds the flags of lanerun's Linux supervisor mode (P-44 (2) (e)).
type laneSupervisor struct {
	hold      time.Duration
	treeState string
	endOnEOF  bool
}

// laneExitLog is lanerun's exit when its own log could not be created, written or
// sealed: the log is the evidence of the run, so a run without a whole log fails
// whatever the command's own exit was. lanerun's own exits 120 to 123 are kept
// (logFailedExit).
const laneExitLog = 2

// laneLog is lanerun's log: every line is also hashed, so close can end it with
// the sha256: line of the preceding bytes, as a gate record ends. The first write
// error is kept and returned by close.
type laneLog struct {
	f   *os.File
	h   hash.Hash
	err error
}

// openLaneLog creates lanerun's log; the tests replace it to make writes fail.
var openLaneLog = createLaneLog

func createLaneLog(path string) (*laneLog, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	return &laneLog{f: f, h: sha256.New()}, nil
}

func (l *laneLog) printf(format string, args ...any) {
	line := fmt.Sprintf(format, args...) + "\n"
	l.h.Write([]byte(line))
	if _, err := l.f.WriteString(line); err != nil && l.err == nil {
		l.err = fmt.Errorf("write: %w", err)
	}
}

// close seals and closes the log. It fails if any line, the seal or the close
// failed, so a log with a missing line is never reported whole.
func (l *laneLog) close() error {
	_, err := l.f.WriteString("sha256: " + hex.EncodeToString(l.h.Sum(nil)) + "\n")
	if err != nil {
		err = fmt.Errorf("seal: %w", err)
	}
	return errors.Join(l.err, err, l.f.Close())
}

// runLanerun is `harness-gate lanerun`: with --lock, it takes the lane lock (at
// most --wait) in the turn order of the ticket queue (--ticket, P-90 (C)), runs
// the command after "--" with its whole process tree held (at most --hold), and
// releases the lock only once that tree is gone (P-44 (2) (a) to (d)). Its first
// log line then names the commit the launcher was built from (P-90 (C4)). Without
// --lock it is the Linux supervisor of (2) (e). Its log holds its own lines; the
// command's output goes to stdout and stderr.
func runLanerun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("harness-gate lanerun", flag.ContinueOnError)
	flags.SetOutput(stderr)
	lock := flags.String("lock", "", "the lane lock file; without it lanerun is the Linux supervisor and takes no lock")
	wait := flags.Duration("wait", 0, "how long to try for a busy lock before giving up (exit 121)")
	hold := flags.Duration("hold", 0, "how long the command may run before its whole tree is killed (exit 122)")
	logPath := flags.String("log", "", "lanerun's own log, created new")
	treeState := flags.String("tree-state", "", "supervisor only: the file of the tree's PIDs and start times")
	endOnEOF := flags.Bool("end-on-stdin-eof", false, "supervisor only: kill the tree when standard input reaches end of file")
	ticket := flags.String("ticket", "", "with --lock: the run's turn, <sha7>-<lane> (P-90 (C))")
	queue := flags.String("queue", "", "with --lock: the queue folder; default \"queue\" beside the lock")
	turnFollows := flags.Bool("turn-follows", false, "with --lock: keep the turn for --ticket for one handover window after the release (P-90 (C8))")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	command := flags.Args()
	if len(command) == 0 || *hold <= 0 || *logPath == "" || *wait < 0 {
		fmt.Fprintln(stderr, "usage: harness-gate lanerun [--lock <file> --ticket <sha7>-<lane> [--queue <dir>] [--turn-follows] --wait <d>] --hold <d> --log <file> -- <command...>")
		return 2
	}
	if *lock != "" && (*treeState != "" || *endOnEOF) {
		fmt.Fprintln(stderr, "harness-gate lanerun: --tree-state and --end-on-stdin-eof belong to the supervisor, which takes no --lock")
		return 2
	}
	if *lock == "" && (*ticket != "" || *queue != "" || *turnFollows) {
		fmt.Fprintln(stderr, "harness-gate lanerun: --ticket, --queue and --turn-follows belong to --lock")
		return 2
	}
	l, err := openLaneLog(*logPath)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate lanerun: log: %v\n", err)
		return laneExitLog
	}
	var code int
	switch {
	case *lock == "":
		code = superviseLane(ctx, l, laneSupervisor{hold: *hold, treeState: *treeState, endOnEOF: *endOnEOF}, command, stdout, stderr)
	case !laneTicketName.MatchString(*ticket):
		l.printf("lanerun: lock error: --ticket required with --lock")
		code = laneExitSetup
	default:
		rev, clean := laneBuild()
		if !clean {
			l.printf("lanerun: lock error: build: no clean vcs.revision")
			code = laneExitSetup
			break
		}
		l.printf("lanerun: build %s", rev)
		next := ""
		if *turnFollows {
			next = *ticket
		}
		code = lockedLane(ctx, l, *lock, laneQueueDir(*lock, *queue), *ticket, next, *wait, *hold, command, stdout, stderr)
	}
	if err := l.close(); err != nil {
		fmt.Fprintf(stderr, "harness-gate lanerun: log: %v (the run's exit was %d)\n", err, code)
		return logFailedExit(code)
	}
	return code
}

// logFailedExit is lanerun's exit when its log failed after the run gave code.
// lanerun's own exits 120 to 125 each already stop the caller, and 120 and 123
// say the tree may not be gone, so they are kept; any other exit (the command's
// own, 0 included) becomes laneExitLog.
func logFailedExit(code int) int {
	if code >= laneExitSetup && code <= laneExitQueueBusy {
		return code
	}
	return laneExitLog
}

// lockedLane takes the lock at path through the ticket queue in queueDir (P-90
// (C1)) and runs command under it. Each try holds the queue lock for its one
// read-modify-write only; a try refused because the lane lock is busy is tried
// again every laneLockPoll until wait has passed, and one refused because
// another ticket has the turn ends at once with exit 124 (P-90 (C2)), whatever
// wait is. next, when set, is the
// ticket the release keeps the turn for (--turn-follows, P-90 (C8)).
func lockedLane(ctx context.Context, l *laneLog, path, queueDir, ticket, next string, wait, hold time.Duration, command []string, stdout, stderr io.Writer) int {
	l.printf("lanerun: lock %s", path)
	start := time.Now()
	var t laneTry
	for {
		var err error
		t, err = tryLaneQueue(l, queueDir, path, ticket)
		switch {
		case errors.Is(err, errLaneQueueBusy):
			l.printf("lanerun: queue busy after %s", laneQueueLockWait)
			return laneExitQueueBusy
		case err != nil:
			l.printf("lanerun: lock error: %v", err)
			return laneExitSetup
		}
		if t.lane != nil {
			break
		}
		if left := wait - time.Since(start); t.busy && left > 0 {
			time.Sleep(min(laneLockPoll, left))
			continue
		}
		if t.busy {
			l.printf("lanerun: not acquired within %s", wait)
			return laneExitNotAcquired
		}
		m := laneTicketName.FindStringSubmatch(t.turn)
		l.printf("lanerun: turn of %s %s until %s", m[1], m[2], t.until.UTC().Format(laneQueueStamp))
		q := make([]string, len(t.queue))
		for i, tk := range t.queue {
			q[i] = tk.name + " " + tk.first.UTC().Format(laneQueueStamp)
		}
		l.printf("lanerun: queue %s", strings.Join(q, "; "))
		return laneExitTurn
	}
	l.printf("lanerun: acquired after %s s", strconv.FormatFloat(time.Since(start).Seconds(), 'f', 1, 64))
	code := holdLane(ctx, l, hold, command, stdout, stderr)
	releaseLaneQueue(l, queueDir, t, next)
	return code
}

// holdLane runs command with its whole tree held, kills the tree at hold or when
// ctx ends, and in every case kills what is left of the tree and waits at most
// laneKillWait for it to be gone before it returns.
func holdLane(ctx context.Context, l *laneLog, hold time.Duration, command []string, stdout, stderr io.Writer) int {
	l.printf("lanerun: command %s", quoteCommand(command))
	l.printf("lanerun: hold %s", hold)
	// The command's standard input stays open until lanerun ends, so a supervisor
	// behind wsl.exe sees end of file only when this side or its tree is gone.
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		l.printf("lanerun: set-up error: stdin: %v", err)
		return laneExitSetup
	}
	defer stdinW.Close()
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinR, stdout, stderr
	cmd.WaitDelay = laneKillWait
	ownTree(cmd)
	err = cmd.Start()
	stdinR.Close()
	if err != nil {
		l.printf("lanerun: set-up error: start: %v", err)
		return laneExitSetup
	}
	tree, err := holdLaneTree(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		l.printf("lanerun: set-up error: tree: %v", err)
		return laneExitSetup
	}
	defer tree.close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.NewTimer(hold)
	defer deadline.Stop()
	var werr error
	stopped := ""
	select {
	case werr = <-done:
	case <-deadline.C:
		stopped = fmt.Sprintf("lanerun: killed at hold deadline %s", hold)
	case <-ctx.Done():
		stopped = "lanerun: killed on interrupt"
	}
	killed := time.Now()
	if err := tree.kill(); err != nil {
		l.printf("lanerun: kill: %v", err)
	}
	if stopped != "" {
		select {
		case werr = <-done:
		case <-time.After(laneKillWait):
		}
	}
	if left := treeLeft(tree, killed.Add(laneKillWait)); len(left) > 0 {
		l.printf("lanerun: tree not emptied: %v", left)
		return laneExitNotEmptied
	}
	if stopped != "" {
		l.printf("%s", stopped)
		return laneExitKilled
	}
	code := exitCode(cmd, werr)
	l.printf("lanerun: exit %d", code)
	return code
}

// treeLeft waits until tree has no live process or until, and returns what is
// still alive then.
func treeLeft(tree laneTree, until time.Time) []int {
	for {
		pids, err := tree.alive()
		if err == nil && len(pids) == 0 {
			return nil
		}
		if !time.Now().Before(until) {
			if err != nil {
				return []int{-1}
			}
			return pids
		}
		_ = tree.kill()
		time.Sleep(200 * time.Millisecond)
	}
}

// exitCode is the exit status of the finished cmd given its Wait error.
func exitCode(cmd *exec.Cmd, werr error) int {
	if cmd.ProcessState != nil && (werr == nil || errors.Is(werr, exec.ErrWaitDelay)) {
		return cmd.ProcessState.ExitCode()
	}
	var exit *exec.ExitError
	if errors.As(werr, &exit) {
		return exit.ExitCode()
	}
	return 1
}

// quoteCommand renders command for the log, quoting arguments that hold spaces.
func quoteCommand(command []string) string {
	q := make([]string, len(command))
	for i, a := range command {
		if a == "" || strings.ContainsAny(a, " \t\"") {
			a = strconv.Quote(a)
		}
		q[i] = a
	}
	return strings.Join(q, " ")
}
