//go:build linux

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// procEntry is one process as /proc/<pid>/stat shows it.
type procEntry struct {
	pid, ppid int
	start     uint64 // field 22, the start time in clock ticks after boot
	zombie    bool
}

// parseProcStat reads a /proc/<pid>/stat line. The command name (field 2) is in
// parentheses and may hold spaces and parentheses, so fields are counted after
// its last ")".
func parseProcStat(s string) (procEntry, error) {
	i, j := strings.IndexByte(s, ' '), strings.LastIndexByte(s, ')')
	if i < 0 || j < i {
		return procEntry{}, fmt.Errorf("stat %q: no command field", s)
	}
	f := strings.Fields(s[j+1:]) // f[0] is field 3 (state), f[19] field 22
	if len(f) < 20 {
		return procEntry{}, fmt.Errorf("stat %q: %d fields after the command", s, len(f))
	}
	pid, err1 := strconv.Atoi(s[:i])
	ppid, err2 := strconv.Atoi(f[1])
	start, err3 := strconv.ParseUint(f[19], 10, 64)
	if err := errors.Join(err1, err2, err3); err != nil {
		return procEntry{}, fmt.Errorf("stat %q: %w", s, err)
	}
	return procEntry{pid: pid, ppid: ppid, start: start, zombie: f[0] == "Z"}, nil
}

func readProcStat(pid int) (procEntry, error) {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return procEntry{}, err
	}
	return parseProcStat(string(b))
}

// procRoot and pidfdOpen are /proc and pidfd_open(2); the tests replace them.
var (
	procRoot  = "/proc"
	pidfdOpen = unix.PidfdOpen
)

// vanished reports whether err, from reading a process's /proc entry, says only
// that the process has ended. Any other error (permission, I/O, a stat line that
// does not parse) means the process could not be checked.
func vanished(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ESRCH)
}

// descendants lists the processes whose chain of parents reaches root. A setsid
// child keeps its parent and an orphan is re-parented to the subreaper root, so
// both stay in the list (P-44 (2) (e)). A process it cannot read, other than one
// that ended meanwhile, fails the list: an unread process might belong to the tree.
func descendants(root int) ([]procEntry, error) {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	all := map[int]procEntry{}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		p, err := readProcStat(pid)
		if vanished(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("process %d: %w", pid, err)
		}
		all[pid] = p
	}
	var out []procEntry
	for _, p := range all {
		for q, n := p, 0; n < len(all); n++ {
			if q.ppid == root {
				out = append(out, p)
				break
			}
			next, ok := all[q.ppid]
			if !ok {
				break
			}
			q = next
		}
	}
	slices.SortFunc(out, func(a, b procEntry) int { return a.pid - b.pid })
	return out, nil
}

// killIfSame sends SIGKILL to pid only while it is the process that started at
// start and has not exited. The pidfd pins the process, so the start time read
// after opening it is that process's, not a later one's with the same PID. Without
// a pidfd (ENOSYS on a kernel before 5.3, or any other open error) it fails closed:
// kill(2) by PID after a /proc check could hit a process that reused the PID.
// A PID that does not exist has nothing to kill: some kernels (WSL2 6.18) answer
// ENOENT rather than ESRCH for it, so both count as ended (vanished).
func killIfSame(pid int, start uint64) (bool, error) {
	fd, err := pidfdOpen(pid, 0)
	if vanished(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("pidfd_open %d: %w", pid, err)
	}
	defer unix.Close(fd)
	p, err := readProcStat(pid)
	if vanished(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if p.start != start || p.zombie {
		return false, nil
	}
	err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	if errors.Is(err, unix.ESRCH) {
		return false, nil
	}
	return err == nil, err
}

// readTreeState reads the "<pid> <start>" lines of the tree-state file; a missing
// file lists nothing.
func readTreeState(path string) ([]procEntry, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []procEntry
	s := bufio.NewScanner(f)
	for s.Scan() {
		var e procEntry
		if _, err := fmt.Sscanf(s.Text(), "%d %d", &e.pid, &e.start); err != nil {
			return nil, fmt.Errorf("%s: line %q: %w", path, s.Text(), err)
		}
		out = append(out, e)
	}
	return out, s.Err()
}

// writeTreeState replaces the tree-state file with the live processes of ents.
func writeTreeState(path string, ents []procEntry) error {
	var b strings.Builder
	for _, e := range ents {
		if !e.zombie {
			fmt.Fprintf(&b, "%d %d\n", e.pid, e.start)
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// killLeftovers kills every process the tree-state file lists that still runs
// with the same start time (a supervisor that was itself killed left them), waits
// for them to end, then empties the file.
func killLeftovers(l *laneLog, path string) error {
	ents, err := readTreeState(path)
	if err != nil {
		return err
	}
	var killed []procEntry
	for _, e := range ents {
		ok, err := killIfSame(e.pid, e.start)
		if err != nil {
			return fmt.Errorf("leftover %d: %w", e.pid, err)
		}
		if ok {
			l.printf("lanerun: killed leftover %d", e.pid)
			killed = append(killed, e)
		}
	}
	for end := time.Now().Add(laneKillWait); ; time.Sleep(100 * time.Millisecond) {
		var checkErr error
		killed = slices.DeleteFunc(killed, func(e procEntry) bool {
			p, err := readProcStat(e.pid)
			if vanished(err) {
				return true
			}
			if err != nil && checkErr == nil {
				checkErr = fmt.Errorf("leftover %d: %w", e.pid, err)
			}
			return err == nil && (p.start != e.start || p.zombie)
		})
		if checkErr != nil {
			return checkErr
		}
		if len(killed) == 0 {
			break
		}
		if time.Now().After(end) {
			return fmt.Errorf("leftover %d still running after %s", killed[0].pid, laneKillWait)
		}
	}
	return writeTreeState(path, nil)
}

// laneOutput is w as a file a child can write: w itself when it is one, else a
// pipe copied into w until done is called.
func laneOutput(w io.Writer) (f *os.File, done func(), err error) {
	if f, ok := w.(*os.File); ok {
		return f, func() {}, nil
	}
	r, pw, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	copied := make(chan struct{})
	go func() { _, _ = io.Copy(w, r); r.Close(); close(copied) }()
	return pw, func() {
		pw.Close()
		select {
		case <-copied:
		case <-time.After(laneKillWait):
		}
	}, nil
}

// superviseLane is lanerun without --lock, the Linux supervisor of P-44 (2) (e).
// As child subreaper it contains every Linux process command starts, tracks them
// with their start times in the tree-state file, and sweeps them when the command
// ends, at the hold deadline, on an interrupt or at end of standard input.
func superviseLane(ctx context.Context, l *laneLog, sup laneSupervisor, command []string, stdout, stderr io.Writer) int {
	l.printf("lanerun: command %s", quoteCommand(command))
	l.printf("lanerun: hold %s", sup.hold)
	setup := func(op string, err error) int {
		l.printf("lanerun: set-up error: %s: %v", op, err)
		return laneExitSetup
	}
	// Pdeathsig follows the thread that started the child, so that thread must
	// live until the sweep is over.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return setup("subreaper", err)
	}
	state := sup.treeState
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return setup("tree-state", err)
		}
		state = filepath.Join(home, ".cache", "dsh-lanes", "tree-state")
	}
	if err := os.MkdirAll(filepath.Dir(state), 0o755); err != nil {
		return setup("tree-state", err)
	}
	if err := killLeftovers(l, state); err != nil {
		return setup("tree-state", err)
	}
	path, err := exec.LookPath(command[0])
	if err != nil {
		return setup("start", err)
	}
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		return setup("start", err)
	}
	defer stdin.Close()
	out, outDone, err := laneOutput(stdout)
	if err != nil {
		return setup("start", err)
	}
	errf, errDone, err := laneOutput(stderr)
	if err != nil {
		outDone()
		return setup("start", err)
	}
	children := make(chan os.Signal, 1)
	signal.Notify(children, unix.SIGCHLD)
	defer signal.Stop(children)
	p, err := os.StartProcess(path, command, &os.ProcAttr{
		Files: []*os.File{stdin, out, errf},
		Sys:   &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL},
	})
	if err != nil {
		outDone()
		errDone()
		return setup("start", err)
	}
	defer p.Release()
	self := os.Getpid()
	var status unix.WaitStatus
	exited := false
	reap := func() {
		for {
			var ws unix.WaitStatus
			pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
			if err != nil || pid <= 0 {
				return
			}
			if pid == p.Pid {
				status, exited = ws, true
			}
		}
	}
	// A tree the state file no longer lists could outlive a killed supervisor, so
	// the first tracking error stops the command; the run then fails (120).
	var stateErr error
	const stateStop = "lanerun: killed on tree-state error"
	track := func() string {
		ds, err := descendants(self)
		if err == nil {
			err = writeTreeState(state, ds)
		}
		if err != nil {
			stateErr = err
			return stateStop
		}
		return ""
	}
	stopped := track()
	eof := make(chan struct{})
	if sup.endOnEOF {
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); close(eof) }()
	}
	deadline := time.NewTimer(sup.hold)
	defer deadline.Stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for stopped == "" {
		if reap(); exited {
			break
		}
		select {
		case <-children:
		case <-tick.C:
			stopped = track()
		case <-deadline.C:
			stopped = fmt.Sprintf("lanerun: killed at hold deadline %s", sup.hold)
		case <-eof:
			stopped = "lanerun: killed at end of input"
		case <-ctx.Done():
			stopped = "lanerun: killed on interrupt"
		}
	}
	swept, left, sweepErr := sweepTree(self, reap, laneKillWait)
	outDone()
	errDone()
	if err := writeTreeState(state, nil); err != nil && stateErr == nil {
		stateErr = err
	}
	l.printf("lanerun: swept %d processes", swept)
	if sweepErr != nil {
		l.printf("lanerun: sweep error: %v", sweepErr)
	}
	if len(left) > 0 {
		l.printf("lanerun: tree not emptied: %v", left)
	}
	if stateErr != nil {
		l.printf("lanerun: tree-state error: %v", stateErr)
	}
	if stopped != "" {
		l.printf("%s", stopped)
	}
	code := status.ExitStatus()
	if status.Signaled() {
		code = 128 + int(status.Signal())
	}
	if stopped == "" && len(left) == 0 && stateErr == nil {
		l.printf("lanerun: exit %d", code)
	}
	return supervisedExit(left, stateErr, stopped != "", code)
}

// supervisedExit is the supervisor's outcome, most serious first: a tree not
// emptied (123), a tree state it could not keep or clear (120), a stop at the
// hold deadline, end of input or an interrupt (122), else the command's exit.
func supervisedExit(left []int, stateErr error, stopped bool, code int) int {
	switch {
	case len(left) > 0:
		return laneExitNotEmptied
	case stateErr != nil:
		return laneExitSetup
	case stopped:
		return laneExitKilled
	}
	return code
}

// sweepTree sends SIGKILL to every live descendant of root and reaps them until
// none is left, for at most wait. It returns how many processes it killed, the
// PIDs still there at the end, and the first error. A tree it cannot list is
// reported at once as not emptied ([-1]): it cannot be shown gone.
func sweepTree(root int, reap func(), wait time.Duration) (int, []int, error) {
	killed := map[int]bool{}
	var killErr error
	for end := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		reap()
		ds, err := descendants(root)
		if err != nil {
			return len(killed), []int{-1}, err
		}
		if len(ds) == 0 {
			return len(killed), nil, nil
		}
		if time.Now().After(end) {
			left := make([]int, len(ds))
			for i, d := range ds {
				left[i] = d.pid
			}
			return len(killed), left, killErr
		}
		for _, d := range ds {
			ok, err := killIfSame(d.pid, d.start)
			if err != nil && killErr == nil {
				killErr = fmt.Errorf("kill %d: %w", d.pid, err)
			}
			if ok {
				killed[d.pid] = true
			}
		}
	}
}
