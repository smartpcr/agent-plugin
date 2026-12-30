package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The queue tests' launcher settings, read by every TestLanerunHelperProcess
// child: a hook (laneHookEnv "<step> pause|close-pause": at step, close the
// lane lock for close-pause, write <laneSyncEnv>.reached and wait for
// <laneSyncEnv>.go) and the handover window. The sync path has a variable of
// its own, so a path with spaces reaches the hook whole.
const (
	laneHookEnv   = "HARNESS_GATE_LANEQUEUE_HOOK"
	laneSyncEnv   = "HARNESS_GATE_LANEQUEUE_SYNC"
	laneWindowEnv = "HARNESS_GATE_LANEQUEUE_WINDOW"
)

// init installs the queue tests' hook and window in a TestLanerunHelperProcess
// child whose environment names them, so the launchers run through that
// helper unchanged; in any other process it does nothing.
func init() {
	if os.Getenv(laneHelperEnv) != "1" {
		return
	}
	if w, err := time.ParseDuration(os.Getenv(laneWindowEnv)); err == nil {
		laneQueueWindow = w
	}
	step, mode, ok := strings.Cut(os.Getenv(laneHookEnv), " ")
	sync := os.Getenv(laneSyncEnv)
	if !ok || sync == "" {
		return
	}
	laneQueueHook = func(at string, laneLock io.Closer) {
		if at != step {
			return
		}
		if mode == "close-pause" {
			laneLock.Close()
		}
		_ = os.WriteFile(sync+".reached", nil, 0o644)
		for end := time.Now().Add(2 * time.Minute); !exists(sync+".go") && time.Now().Before(end); {
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// laneQueueHelper is the command line that re-runs this test binary as the
// queue tests' helper with args.
func laneQueueHelper(args ...string) []string {
	return append([]string{os.Args[0], "-test.run=^TestLaneQueueHelperProcess$", "--"}, args...)
}

// TestLaneQueueHelperProcess is the queue tests' hook process: "hold-queue
// <dir> <sync>" holds dir's queue.lock until <sync>.go exists, two minutes at
// most, writing <sync>.reached once it holds it. The launchers run through
// TestLanerunHelperProcess.
func TestLaneQueueHelperProcess(t *testing.T) {
	if os.Getenv(laneHelperEnv) != "1" {
		t.Skip("helper process of the lane queue tests")
	}
	args := os.Args[slices.Index(os.Args, "--")+1:]
	if args[0] == "hold-queue" {
		l, err := acquireLaneLock(filepath.Join(args[1], laneQueueLockName), 0, time.Millisecond)
		if err != nil {
			os.Exit(3)
		}
		_ = os.WriteFile(args[2]+".reached", nil, 0o644)
		for end := time.Now().Add(2 * time.Minute); !exists(args[2]+".go") && time.Now().Before(end); {
			time.Sleep(20 * time.Millisecond)
		}
		l.Close()
		os.Exit(0)
	}
	os.Exit(4)
}

// laneQueueFixture is a lane lock and its queue folder in a directory whose
// name has a space, with the lanerun processes of one P-90 (C1) (e) case.
// Every try is a process of its own, so the tests share no state and run in
// parallel.
type laneQueueFixture struct {
	t                *testing.T
	dir, lock, queue string
	n                int
	window           time.Duration // the handover window of every lanerun process
}

// newLaneQueueFixture is a fixture whose lanerun processes have the handover
// window w, laneQueueWindow when 0.
func newLaneQueueFixture(t *testing.T, w time.Duration) *laneQueueFixture {
	dir := filepath.Join(t.TempDir(), "lane queue")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, "lanes.lock")
	if w == 0 {
		w = laneQueueWindow
	}
	return &laneQueueFixture{t: t, dir: dir, lock: lock, queue: laneQueueDir(lock, ""), window: w}
}

func (f *laneQueueFixture) name(what string) string {
	f.n++
	return filepath.Join(f.dir, fmt.Sprintf("%02d-%s", f.n, what))
}

// laneQueueProc is a helper process of the queue tests.
type laneQueueProc struct {
	cmd       *exec.Cmd
	log, sync string
	done      chan int
}

// spawn starts the command line h with env added to this process's.
func (f *laneQueueFixture) spawn(p *laneQueueProc, env []string, h []string) *laneQueueProc {
	f.t.Helper()
	p.done = make(chan int, 1)
	p.cmd = exec.Command(h[0], h[1:]...)
	p.cmd.Env = append(append(os.Environ(), laneHelperEnv+"=1"), env...)
	if err := p.cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	go func() {
		err := p.cmd.Wait()
		var ee *exec.ExitError
		switch {
		case err == nil:
			p.done <- 0
		case errors.As(err, &ee):
			p.done <- ee.ExitCode()
		default:
			p.done <- -1
		}
	}()
	f.t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	})
	return p
}

// start starts lanerun for ticket with extra flags, running payload (exit 0
// when none) and pausing at hook ("<step> pause|close-pause", "" for none)
// until resume.
func (f *laneQueueFixture) start(ticket, hook string, extra []string, payload ...string) *laneQueueProc {
	f.t.Helper()
	if payload == nil {
		payload = []string{"exit", "0"}
	}
	p := &laneQueueProc{log: f.name(ticket + ".log"), sync: f.name(ticket + ".sync")}
	env := []string{laneWindowEnv + "=" + f.window.String()}
	if hook != "" {
		env = append(env, laneHookEnv+"="+hook, laneSyncEnv+"="+p.sync)
	}
	args := append([]string{"lanerun", "--log", p.log, "--lock", f.lock, "--queue", f.queue, "--ticket", ticket, "--wait", "0s", "--hold", "60s"}, extra...)
	return f.spawn(p, env, laneHelper(append(append(args, "--"), laneHelper(payload...)...)...))
}

// try is one lanerun try for ticket in its own process; it returns the exit and
// the log.
func (f *laneQueueFixture) try(ticket string, extra ...string) (int, string) {
	f.t.Helper()
	return f.start(ticket, "", extra).wait(f.t)
}

// stand starts a standing launch for ticket (--stand d, P-172 (1)) that tries
// again every 50 ms, running payload (exit 0 when none).
func (f *laneQueueFixture) stand(ticket string, d time.Duration, payload ...string) *laneQueueProc {
	f.t.Helper()
	return f.standEvery(ticket, d, 50*time.Millisecond, payload...)
}

// standEvery is stand with laneLockPoll poll.
func (f *laneQueueFixture) standEvery(ticket string, d, poll time.Duration, payload ...string) *laneQueueProc {
	f.t.Helper()
	if payload == nil {
		payload = []string{"exit", "0"}
	}
	p := &laneQueueProc{log: f.name(ticket + ".log")}
	env := []string{laneWindowEnv + "=" + f.window.String(), laneLockPollEnv + "=" + poll.String()}
	args := []string{"lanerun", "--log", p.log, "--lock", f.lock, "--queue", f.queue, "--ticket", ticket, "--stand", d.String(), "--hold", "60s", "--"}
	return f.spawn(p, env, laneHelper(append(args, laneHelper(payload...)...)...))
}

// readTicket is ticket name's file as parsed, failing the test when it is
// missing or malformed.
func (f *laneQueueFixture) readTicket(name string) laneTicket {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.queue, name+laneTicketSuffix))
	if err != nil {
		f.t.Fatal(err)
	}
	tk, err := parseLaneTicket(name, b)
	if err != nil {
		f.t.Fatal(err)
	}
	return tk
}

// logged waits until the process's log holds s.
func (p *laneQueueProc) logged(t *testing.T, s string) {
	t.Helper()
	for end := time.Now().Add(2 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(p.log); err == nil && strings.Contains(string(b), s) {
			return
		}
		select {
		case code := <-p.done:
			p.done <- code
			b, _ := os.ReadFile(p.log)
			t.Fatalf("process exited %d before its log held %q:\n%s", code, s, b)
		default:
		}
		if time.Now().After(end) {
			t.Fatalf("the log never held %q", s)
		}
	}
}

// holdQueue is P-90 (C1) (e)'s hook process, returned once it holds the queue
// lock; it holds it until resume.
func (f *laneQueueFixture) holdQueue() *laneQueueProc {
	f.t.Helper()
	if err := os.MkdirAll(f.queue, 0o755); err != nil {
		f.t.Fatal(err)
	}
	sync := f.name("hold.sync")
	p := f.spawn(&laneQueueProc{sync: sync}, nil, laneQueueHelper("hold-queue", f.queue, sync))
	p.reached(f.t)
	return p
}

// reached waits until the process paused at its hook.
func (p *laneQueueProc) reached(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(2 * time.Minute); !exists(p.sync + ".reached"); time.Sleep(20 * time.Millisecond) {
		select {
		case code := <-p.done:
			p.done <- code
			b, _ := os.ReadFile(p.log)
			t.Fatalf("process exited %d before its hook:\n%s", code, b)
		default:
		}
		if time.Now().After(end) {
			t.Fatal("process never reached its hook")
		}
	}
}

func (p *laneQueueProc) resume(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(p.sync+".go", nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// wait returns the process's exit and its lanerun log.
func (p *laneQueueProc) wait(t *testing.T) (int, string) {
	t.Helper()
	select {
	case code := <-p.done:
		p.done <- code
		if p.log == "" {
			return code, ""
		}
		b, err := os.ReadFile(p.log)
		if err != nil {
			t.Fatal(err)
		}
		return code, string(b)
	case <-time.After(2 * time.Minute):
		t.Fatal("process did not exit")
	}
	return 0, ""
}

func (f *laneQueueFixture) state() string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.queue, laneQueueStateName))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

// parsedState is state as parsed, failing the test when it is malformed.
func (f *laneQueueFixture) parsedState() laneQueueState {
	f.t.Helper()
	s, err := parseLaneQueueState([]byte(f.state()))
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// snapshot is every file of the queue folder but queue.lock, by name.
func (f *laneQueueFixture) snapshot() map[string]string {
	f.t.Helper()
	ents, err := os.ReadDir(f.queue)
	if err != nil {
		f.t.Fatal(err)
	}
	m := map[string]string{}
	for _, e := range ents {
		if e.Name() == laneQueueLockName {
			continue
		}
		b, err := os.ReadFile(filepath.Join(f.queue, e.Name()))
		if err != nil {
			f.t.Fatal(err)
		}
		m[e.Name()] = string(b)
	}
	return m
}

func (f *laneQueueFixture) hasTicket(name string) bool {
	return exists(filepath.Join(f.queue, name+laneTicketSuffix))
}

// laneLockFree fails unless the lane lock can be taken now.
func (f *laneQueueFixture) laneLockFree(what string) {
	f.t.Helper()
	l, err := acquireLaneLock(f.lock, 0, time.Millisecond)
	if err != nil {
		f.t.Errorf("%s left the lane lock held: %v", what, err)
		return
	}
	l.Close()
}

// wantExit fails unless code is want, naming what and showing the log.
func wantExit(t *testing.T, what string, code, want int, log string) {
	t.Helper()
	if code != want {
		t.Fatalf("%s: exit %d, want %d:\n%s", what, code, want, log)
	}
}

// wantTurn fails unless log is a turn refusal naming ticket's turn; it returns
// the window end the refusal names.
func wantTurn(t *testing.T, what string, code int, log, ticket string) time.Time {
	t.Helper()
	wantExit(t, what, code, laneExitTurn, log)
	m := laneTicketName.FindStringSubmatch(ticket)
	_, rest, ok := strings.Cut(log, "\nlanerun: turn of "+m[1]+" "+m[2]+" until ")
	end, err := time.Parse(laneQueueStamp, strings.SplitN(rest, "\n", 2)[0])
	if !ok || err != nil {
		t.Fatalf("%s: the turn refusal does not name %s and a window end:\n%s", what, ticket, log)
	}
	return end
}

func stamp(t time.Time) string { return t.UTC().Format(laneQueueStamp) }

// pass moves every stamp of the queue folder d back, as d passing would, so a
// window ends without a wait and without a race against this host's speed. No
// launcher runs meanwhile.
func (f *laneQueueFixture) pass(d time.Duration) {
	f.t.Helper()
	q, err := openLaneQueue(f.queue)
	if err != nil {
		f.t.Fatal(err)
	}
	defer q.close()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(f.queue, name), []byte(body), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	s := q.state
	s.stamp = s.stamp.Add(-d)
	write(laneQueueStateName, s.String()+"\n")
	for _, tk := range q.tickets {
		tk.first, tk.latest = tk.first.Add(-d), tk.latest.Add(-d)
		write(tk.name+laneTicketSuffix, tk.body())
	}
}

// TestLaneQueueSerializesTheHandover (P-90 (C1) (e) (1)): a try made while the
// holder is releasing gets no answer until the holder lets the queue lock go,
// then finds the lane lock free and state released at the holder's gen+1, and
// takes the lane lock at gen+2.
func TestLaneQueueSerializesTheHandover(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	a := f.start("aaaaaaa-win", "released pause", nil)
	a.reached(t)
	rel := f.parsedState()
	if rel.kind != "released" {
		t.Fatalf("state at the holder's pause = %q, want released", f.state())
	}
	b := f.start("bbbbbbb-win", "release pause", nil)
	select {
	case code := <-b.done:
		b.done <- code
		_, log := b.wait(t)
		t.Fatalf("a try answered while the holder held the queue lock:\n%s", log)
	case <-time.After(1500 * time.Millisecond):
	}
	a.resume(t)
	code, log := a.wait(t)
	wantExit(t, "holder", code, 0, log)
	b.reached(t)
	if s := f.parsedState(); s.kind != "held" || s.gen != rel.gen+1 || s.sha7 != "bbbbbbb" || s.pid != b.cmd.Process.Pid {
		t.Errorf("state while B holds = %q, want held by B at gen %d", f.state(), rel.gen+1)
	}
	b.resume(t)
	code, log = b.wait(t)
	wantExit(t, "try", code, 0, log)
	if !strings.Contains(log, "\nlanerun: queue state "+rel.String()+" lane lock free\n") || strings.Contains(log, "lane lock busy") {
		t.Errorf("the try did not see the lane lock free with state %q, or saw it held:\n%s", rel, log)
	}
	if s := f.parsedState(); s.kind != "released" || s.gen != rel.gen+2 || f.hasTicket("bbbbbbb-win") {
		t.Errorf("after both runs state = %q (want released at gen %d), ticket kept %v", f.state(), rel.gen+2, f.hasTicket("bbbbbbb-win"))
	}
}

// TestLaneQueueStaleReleaseWritesNothing (P-90 (C1) (e) (2)): a holder whose
// state was moved past while it released writes nothing, and state still names
// the newer holder.
func TestLaneQueueStaleReleaseWritesNothing(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	a := f.start("aaaaaaa-win", "release close-pause", nil)
	a.reached(t)
	ah := f.parsedState()
	b := f.start("bbbbbbb-win", "release pause", nil)
	b.reached(t)
	held := f.state()
	// B recovered A's release (gen+1) and wrote its own held line (gen+2).
	if s := f.parsedState(); s.kind != "held" || s.gen != ah.gen+2 || s.sha7 != "bbbbbbb" || s.pid != b.cmd.Process.Pid {
		t.Fatalf("state = %q, want B held at gen %d", held, ah.gen+2)
	}
	a.resume(t)
	code, log := a.wait(t)
	wantExit(t, "stale holder", code, 0, log)
	if got := f.state(); got != held {
		t.Errorf("the stale release wrote state %q, want %q unchanged", got, held)
	}
	b.resume(t)
	code, log = b.wait(t)
	wantExit(t, "newer holder", code, 0, log)
	if s := f.parsedState(); s.kind != "released" || s.gen != ah.gen+3 {
		t.Errorf("the newer holder's release left state %q", f.state())
	}
}

// TestLaneQueueRecoversAKilledHolder (P-90 (C1) (e) (3)): the release of a
// killed holder is written by the next try, and the head's window counts from
// that observation.
func TestLaneQueueRecoversAKilledHolder(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	a := f.start("aaaaaaa-win", "release pause", nil)
	a.reached(t)
	code, log := f.try("bbbbbbb-win")
	wantExit(t, "B while A holds", code, laneExitNotAcquired, log)
	ah := f.parsedState()
	pid := a.cmd.Process.Pid
	if err := a.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	a.wait(t)
	waitGone(t, pid)
	if ah.kind != "held" || ah.pid != pid || f.state() != ah.String()+"\n" {
		t.Fatalf("state after the kill = %q, want A held", f.state())
	}
	before := time.Now().Truncate(time.Millisecond)
	code, log = f.try("ccccccc-wsl")
	end := wantTurn(t, "C after the kill", code, log, "bbbbbbb-win")
	s := f.parsedState()
	if s.kind != "released" || s.gen != ah.gen+1 || s.stamp.Before(before) {
		t.Fatalf("state after the recovery = %q, want released at gen %d at the observation", f.state(), ah.gen+1)
	}
	if !end.Equal(s.stamp.Add(f.window)) {
		t.Errorf("B's window ends %s, want %s from the recovery's stamp", stamp(end), stamp(s.stamp.Add(f.window)))
	}
	code, log = f.try("bbbbbbb-win")
	wantExit(t, "B in its window", code, 0, log)
}

// TestLaneQueueBusyAtATryStartsNothing (P-90 (C1) (e) (4)): while a hook process
// holds the queue lock, a try waits 10 s for it, exits 125, starts nothing and
// leaves state and every ticket byte-identical.
func TestLaneQueueBusyAtATryStartsNothing(t *testing.T) {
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
	marker := filepath.Join(f.dir, "marker")
	start := time.Now()
	code, log = f.start("ccccccc-win", "", nil, "marker", marker).wait(t)
	wantExit(t, "C at a busy queue", code, laneExitQueueBusy, log)
	if waited := time.Since(start); waited < laneQueueLockWait {
		t.Errorf("C gave up after %s, want %s", waited, laneQueueLockWait)
	}
	if !strings.HasPrefix(log, "lanerun: build "+laneTestRevision+"\n") || !strings.Contains(log, "\nlanerun: queue busy after 10s\n") || strings.Contains(log, "lanerun: queue "+f.queue+" head ") {
		t.Errorf("C's log is not the build line, no queue line and the busy line:\n%s", log)
	}
	if exists(marker) {
		t.Error("a try at a busy queue started its command")
	}
	if after := f.snapshot(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("a try at a busy queue changed the queue:\nbefore %q\nafter  %q", before, after)
	}
	f.laneLockFree("a try at a busy queue")
	h.resume(t)
	h.wait(t)
}

// TestLaneQueueBusyAtAReleaseKeepsTheRunsExit (P-90 (C1) (e) (5)): a release
// that waits 10 s for the queue lock writes "release unrecorded", closes the
// lane lock and exits with its run's own code; the next try records the release
// at its own time (gen+1) and the head's window counts from it.
func TestLaneQueueBusyAtAReleaseKeepsTheRunsExit(t *testing.T) {
	t.Parallel()
	for _, exit := range []int{0, 7} {
		t.Run(fmt.Sprintf("exit %d", exit), func(t *testing.T) {
			t.Parallel()
			f := newLaneQueueFixture(t, 0)
			a := f.start("aaaaaaa-win", "release pause", nil, "exit", fmt.Sprint(exit))
			a.reached(t)
			code, log := f.try("ccccccc-win")
			wantExit(t, "C while A holds", code, laneExitNotAcquired, log)
			held, ah := f.state(), f.parsedState()
			h := f.holdQueue()
			a.resume(t)
			code, log = a.wait(t)
			wantExit(t, "holder", code, exit, log)
			i, j := strings.Index(log, "\nlanerun: release unrecorded: queue busy after 10s\n"), strings.Index(log, fmt.Sprintf("\nlanerun: exit %d\n", exit))
			if !strings.HasPrefix(log, "lanerun: build "+laneTestRevision+"\n") || j < 0 || i < j {
				t.Errorf("the holder's log does not keep its lines and record the unrecorded release after its exit:\n%s", log)
			}
			checkLaneLogSeal(t, log)
			f.laneLockFree("the unrecorded release")
			if got := f.state(); got != held {
				t.Errorf("the unrecorded release wrote state %q, want %q", got, held)
			}
			h.resume(t)
			h.wait(t)
			after := time.Now().Truncate(time.Millisecond)
			code, log = f.try("ddddddd-win")
			end := wantTurn(t, "D after the unrecorded release", code, log, "ccccccc-win")
			s := f.parsedState()
			if s.kind != "released" || s.gen != ah.gen+1 || s.stamp.Before(after) || !end.Equal(s.stamp.Add(f.window)) {
				t.Errorf("state %q, window end %s: want released at gen %d at the next try's time, the window counting from it", f.state(), stamp(end), ah.gen+1)
			}
			code, log = f.try("ccccccc-win")
			wantExit(t, "C in its window", code, 0, log)
		})
	}
}

// TestLaneQueueKeepsFirstComeOrder (P-90 (C1) (e) (6)): tickets A, B and C,
// each claiming inside its own window, take the lane lock in that order.
func TestLaneQueueKeepsFirstComeOrder(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	// Names against their order, so only the first stamps can order them.
	A, B, C := "ccccccc-win", "bbbbbbb-win", "aaaaaaa-win"
	h := f.start("0000000-wsl", "release pause", nil)
	h.reached(t)
	for _, tk := range []string{A, B, C} {
		code, log := f.try(tk)
		wantExit(t, tk+" while the lock is held", code, laneExitNotAcquired, log)
	}
	h.resume(t)
	code, log := h.wait(t)
	wantExit(t, "holder", code, 0, log)
	code, log = f.try(C)
	wantTurn(t, "C before A", code, log, A)
	code, log = f.try(B)
	wantTurn(t, "B before A", code, log, A)
	if !strings.Contains(log, "\nlanerun: queue "+A+" ") || strings.Index(log, A+" ") > strings.Index(log, B+" ") || strings.Index(log, B+" ") > strings.Index(log, C+" ") {
		t.Errorf("the turn refusal does not list A, B and C oldest first:\n%s", log)
	}
	code, log = f.try(A)
	wantExit(t, "A in its window", code, 0, log)
	code, log = f.try(C)
	wantTurn(t, "C before B", code, log, B)
	code, log = f.try(B)
	wantExit(t, "B in its window", code, 0, log)
	code, log = f.try(C)
	wantExit(t, "C in its window", code, 0, log)
	for _, tk := range []string{A, B, C} {
		if f.hasTicket(tk) {
			t.Errorf("%s's ticket was kept after its run took the lock", tk)
		}
	}
}

// TestLaneQueueLapsesUnclaimedWindows (P-90 (C1) (e) (7)): when A's and B's
// windows end unclaimed, each ticket is removed at its window's end and C takes
// the lane lock after B's window ends.
func TestLaneQueueLapsesUnclaimedWindows(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	A, B, C := "aaaaaaa-win", "bbbbbbb-win", "ccccccc-win"
	h := f.start("0000000-wsl", "release pause", nil)
	h.reached(t)
	for _, tk := range []string{A, B, C} {
		code, log := f.try(tk)
		wantExit(t, tk+" while the lock is held", code, laneExitNotAcquired, log)
	}
	h.resume(t)
	code, log := h.wait(t)
	wantExit(t, "holder", code, 0, log)
	f.pass(f.window + 500*time.Millisecond)
	released := f.parsedState().stamp
	code, log = f.try(C)
	if end := wantTurn(t, "C after A's window", code, log, B); !end.Equal(released.Add(2 * f.window)) {
		t.Errorf("B's window ends %s, want %s, a window from A's window end", stamp(end), stamp(released.Add(2*f.window)))
	}
	if s := f.parsedState(); f.hasTicket(A) || !s.stamp.Equal(released.Add(f.window)) {
		t.Errorf("A's lapse: ticket kept %v, state %q", f.hasTicket(A), f.state())
	}
	f.pass(f.window)
	code, log = f.try(C)
	wantExit(t, "C after B's window", code, 0, log)
	if f.hasTicket(B) || f.hasTicket(C) {
		t.Errorf("tickets kept: B %v, C %v", f.hasTicket(B), f.hasTicket(C))
	}
}

// TestLaneQueueKeepsADiagnosisTurn (P-90 (C1) (e) (8), (C8)): after A's probe
// releases with --turn-follows only A's runs take the lane lock, B meeting 124
// before and between A's two diagnosis runs, until A yields or its window ends,
// and the waiting B takes it then.
func TestLaneQueueKeepsADiagnosisTurn(t *testing.T) {
	t.Parallel()
	A, B := "aaaaaaa-win", "bbbbbbb-win"
	follows := []string{"--turn-follows"}
	probe := func(t *testing.T, f *laneQueueFixture) time.Time {
		a := f.start(A, "release pause", follows)
		a.reached(t)
		code, log := f.try(B)
		wantExit(t, "B while A's probe holds", code, laneExitNotAcquired, log)
		a.resume(t)
		code, log = a.wait(t)
		wantExit(t, "A's probe", code, 0, log)
		s := f.parsedState()
		if s.kind != "released" || s.next != A {
			t.Fatalf("state after A's probe = %q, want released next %s", f.state(), A)
		}
		code, log = f.try(B)
		if end := wantTurn(t, "B in A's turn", code, log, A); !end.Equal(s.stamp.Add(f.window)) {
			t.Errorf("A's turn ends %s, want %s", stamp(end), stamp(s.stamp.Add(f.window)))
		}
		return s.stamp
	}
	t.Run("A yields", func(t *testing.T) {
		t.Parallel()
		f := newLaneQueueFixture(t, 0)
		probe(t, f)
		for _, run := range []string{"first", "second"} {
			code, log := f.try(A, follows...)
			wantExit(t, "A's "+run+" diagnosis run", code, 0, log)
			if f.hasTicket(A) {
				t.Errorf("A's %s run in its kept turn wrote a ticket", run)
			}
			code, log = f.try(B)
			wantTurn(t, "B after A's "+run+" run", code, log, A)
		}
		if err := yieldLaneTurn(f.queue, A); err != nil {
			t.Fatal(err)
		}
		if s := f.parsedState(); s.kind != "released" || s.next != "" {
			t.Fatalf("state after A's yield = %q", f.state())
		}
		code, log := f.try(B)
		wantExit(t, "B after A's yield", code, 0, log)
	})
	t.Run("A never claims", func(t *testing.T) {
		t.Parallel()
		f := newLaneQueueFixture(t, 0)
		probe(t, f)
		f.pass(f.window + 500*time.Millisecond)
		code, log := f.try(B)
		wantExit(t, "B after A's window", code, 0, log)
	})
}

// TestLaneQueueRefusesAnotherTicketsTurnAtOnce (P-90 (C2)): a try that finds
// the lane lock free in another ticket's window ends with exit 124 at once,
// whatever its --wait.
func TestLaneQueueRefusesAnotherTicketsTurnAtOnce(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	h := f.start("0000000-wsl", "release pause", nil)
	h.reached(t)
	code, log := f.try("aaaaaaa-win")
	wantExit(t, "A while the lock is held", code, laneExitNotAcquired, log)
	h.resume(t)
	code, log = h.wait(t)
	wantExit(t, "holder", code, 0, log)
	start := time.Now()
	code, log = f.try("bbbbbbb-win", "--wait", "90s")
	wantTurn(t, "B with --wait 90s", code, log, "aaaaaaa-win")
	if took := time.Since(start); took > 45*time.Second {
		t.Errorf("the turn refusal took %s, want no wait", took)
	}
}

// writeLaneQueue makes a queue folder holding state and tickets whose first
// stamps are the given times.
func writeLaneQueue(t *testing.T, state laneQueueState, firsts map[string]time.Time) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, laneQueueStateName), []byte(state.String()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, first := range firsts {
		writeLaneTicket(t, dir, name, first)
	}
	return dir
}

// TestLaneQueueLapsesInTheOrderTheyFellDue (P-90 (C1)): a try long after a
// release replays the lapses in time order, so a ticket aging out behind the
// head lapses only when it is due and never moves an earlier window.
func TestLaneQueueLapsesInTheOrderTheyFellDue(t *testing.T) {
	t.Parallel()
	rel := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	minute := func(n int) time.Time { return rel.Add(time.Duration(n) * time.Minute) }
	aged := func(n int) time.Time { return minute(n).Add(-laneTicketLife) } // 1440 minutes old at minute(n)
	A, B, C := "aaaaaaa-win", "bbbbbbb-win", "ccccccc-win"
	for _, c := range []struct {
		name          string
		firsts        map[string]time.Time
		now           time.Time
		turn          string
		until, anchor time.Time
		left          []string
	}{
		{"the head ages out in its window", map[string]time.Time{A: aged(2), B: aged(4), C: minute(-1)}, minute(1), A, minute(2), rel, []string{A, B, C}},
		{"the next head ages out in its window", map[string]time.Time{A: aged(2), B: aged(4), C: minute(-1)}, minute(3), B, minute(4), minute(2), []string{B, C}},
		{"both age out before the try", map[string]time.Time{A: aged(2), B: aged(4), C: minute(-1)}, minute(8), C, minute(9), minute(4), []string{C}},
		{"windows end before the tickets age out", map[string]time.Time{A: aged(10), B: aged(12), C: minute(-1)}, minute(13), C, minute(15), minute(10), []string{C}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := writeLaneQueue(t, laneQueueState{kind: "released", gen: 4, stamp: rel}, c.firsts)
			q, err := openLaneQueue(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer q.close()
			turn, until, err := q.settle(c.now)
			if err != nil {
				t.Fatal(err)
			}
			if turn != c.turn || !until.Equal(c.until) || !q.state.stamp.Equal(c.anchor) {
				t.Errorf("turn %s until %s, anchor %s; want %s until %s, anchor %s", turn, stamp(until), stamp(q.state.stamp), c.turn, stamp(c.until), stamp(c.anchor))
			}
			var left []string
			for _, tk := range q.tickets {
				left = append(left, tk.name)
			}
			if !slices.Equal(left, c.left) {
				t.Errorf("live tickets %v, want %v", left, c.left)
			}
		})
	}
}

// TestLaneQueueKeepsOrderWithinAMillisecond (P-90 (C1)): two tickets first
// refused in the same millisecond keep first-come order after a reload, the
// later one's name sorting first notwithstanding, and a repeated try keeps its
// first stamp.
func TestLaneQueueKeepsOrderWithinAMillisecond(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 12, 16, 12, 0, 0, 400_000, time.UTC)
	q, err := openLaneQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bbbbbbb-win", "aaaaaaa-win", "bbbbbbb-win"} {
		if err := q.keepTicket(name, now); err != nil {
			t.Fatal(err)
		}
	}
	q.close()
	if q, err = openLaneQueue(dir); err != nil {
		t.Fatal(err)
	}
	defer q.close()
	if len(q.tickets) != 2 || q.head() != "bbbbbbb-win" || !q.tickets[1].first.Equal(q.tickets[0].first.Add(time.Millisecond)) || !q.tickets[0].first.Equal(now.Truncate(time.Millisecond)) {
		t.Errorf("tickets after a reload %+v, want bbbbbbb-win first at %s and aaaaaaa-win a millisecond later", q.tickets, stamp(now))
	}
	for _, tk := range q.tickets {
		if tk.latest.Before(tk.first) {
			t.Errorf("%s's latest refusal %s is earlier than its first %s", tk.name, stamp(tk.latest), stamp(tk.first))
		}
	}
}

// writeLaneTicket writes name's ticket into the queue folder dir, first
// refused at first.
func writeLaneTicket(t *testing.T, dir, name string, first time.Time) {
	t.Helper()
	m := laneTicketName.FindStringSubmatch(name)
	tk := laneTicket{name: name, sha7: m[1], lane: m[2], first: first, latest: first}
	if err := os.WriteFile(filepath.Join(dir, name+laneTicketSuffix), []byte(tk.body()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestLaneQueueLapsesAgedTicketsAtARelease (P-90 (C1), step 3): a ticket that
// ages out while the lane is held is removed by the holder's release, by a
// stale release that writes no state, and the live tickets are kept.
func TestLaneQueueLapsesAgedTicketsAtARelease(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	aged := func() time.Time { return time.Now().Add(-laneTicketLife - time.Second) }
	a := f.start("aaaaaaa-win", "release close-pause", nil)
	a.reached(t)
	ah := f.parsedState()
	b := f.start("bbbbbbb-win", "release pause", nil)
	b.reached(t)
	code, log := f.try("ccccccc-win")
	wantExit(t, "C while B holds", code, laneExitNotAcquired, log)
	writeLaneTicket(t, f.queue, "eeeeeee-wsl", aged())
	held := f.state()
	a.resume(t)
	code, log = a.wait(t)
	wantExit(t, "stale holder", code, 0, log)
	if got := f.state(); got != held || f.hasTicket("eeeeeee-wsl") || !f.hasTicket("ccccccc-win") {
		t.Errorf("after the stale release: state %q (want %q), aged ticket kept %v, live ticket kept %v", got, held, f.hasTicket("eeeeeee-wsl"), f.hasTicket("ccccccc-win"))
	}
	writeLaneTicket(t, f.queue, "fffffff-wsl", aged())
	b.resume(t)
	code, log = b.wait(t)
	wantExit(t, "holder", code, 0, log)
	if s := f.parsedState(); s.kind != "released" || s.gen != ah.gen+3 || f.hasTicket("fffffff-wsl") || !f.hasTicket("ccccccc-win") {
		t.Errorf("after the release: state %q (want released at gen %d), aged ticket kept %v, live ticket kept %v", f.state(), ah.gen+3, f.hasTicket("fffffff-wsl"), f.hasTicket("ccccccc-win"))
	}
}

// TestLaneQueueYieldLapsesOnlyWhatKeepsState (P-90 (C1), (C8)): a yield
// removes every ticket lapsed by its age, under its own kept turn, another
// ticket's running or ended kept turn and a held lane, leaving another's state
// byte-identical and the timeline the next try replays unchanged; a head whose
// window ended unclaimed is left to the next try, which re-anchors state.
func TestLaneQueueYieldLapsesOnlyWhatKeepsState(t *testing.T) {
	t.Parallel()
	now := time.Now()
	aged := now.Add(-laneTicketLife - time.Minute)
	A, B, C, X := "aaaaaaa-win", "bbbbbbb-win", "ccccccc-wsl", "eeeeeee-wsl"
	for _, c := range []struct {
		name        string
		state       laneQueueState
		firsts      map[string]time.Time
		wantWritten bool
		wantLeft    []string
	}{
		{"own kept turn", laneQueueState{kind: "released", gen: 4, stamp: now, next: A}, map[string]time.Time{X: aged, B: now}, true, []string{B}},
		{"another's kept turn", laneQueueState{kind: "released", gen: 4, stamp: now, next: B}, map[string]time.Time{X: aged, B: now}, false, []string{B}},
		{"held", laneQueueState{kind: "held", gen: 4, sha7: "bbbbbbb", lane: "win", pid: 1}, map[string]time.Time{X: aged, B: now}, false, []string{B}},
		{"a window that ended", laneQueueState{kind: "released", gen: 4, stamp: now.Add(-2 * laneQueueWindow)}, map[string]time.Time{X: aged.Add(-laneQueueWindow), B: now}, false, []string{B, X}},
		// B's kept turn ended two minutes ago; X was 1440 minutes old a minute
		// before that, and C's window has run since B's ended.
		{"another's kept turn that ended", laneQueueState{kind: "released", gen: 4, stamp: now.Add(-laneQueueWindow - 2*time.Minute), next: B}, map[string]time.Time{X: now.Add(-laneTicketLife - 3*time.Minute), C: now}, false, []string{C}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := writeLaneQueue(t, c.state, c.firsts)
			control := writeLaneQueue(t, c.state, c.firsts)
			before, err := os.ReadFile(filepath.Join(dir, laneQueueStateName))
			if err != nil {
				t.Fatal(err)
			}
			if err := yieldLaneTurn(dir, A); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(filepath.Join(dir, laneQueueStateName))
			if err != nil {
				t.Fatal(err)
			}
			if written := string(after) != string(before); written != c.wantWritten {
				t.Errorf("state %q -> %q: written %v, want %v", before, after, written, c.wantWritten)
			}
			var left []string
			for _, name := range slices.Sorted(maps.Keys(c.firsts)) {
				if exists(filepath.Join(dir, name+laneTicketSuffix)) {
					left = append(left, name)
				}
			}
			if !slices.Equal(left, c.wantLeft) {
				t.Errorf("tickets left %v, want %v", left, c.wantLeft)
			}
			if c.wantWritten {
				return
			}
			at := time.Now()
			replay := func(dir string) laneLapses {
				q, err := openLaneQueue(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer q.close()
				return q.lapses(at)
			}
			got, want := replay(dir), replay(control)
			if got.turn != want.turn || !got.until.Equal(want.until) || !got.anchor.Equal(want.anchor) || !slices.Equal(got.ended, want.ended) {
				t.Errorf("after the yield the next try replays %+v, want %+v as without it", got, want)
			}
		})
	}
}

// TestLanerunStandsThroughAnotherTicketsTurn (P-172 (1)): a standing launch
// behind head C stands through C's turn, naming it once, and acquires only after
// C claimed, ran and released, so the order is C then B.
func TestLanerunStandsThroughAnotherTicketsTurn(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	B, C := "bbbbbbb-win", "ccccccc-wsl"
	h := f.start("0000000-wsl", "release pause", nil)
	h.reached(t)
	code, log := f.try(C)
	wantExit(t, "C while the lock is held", code, laneExitNotAcquired, log)
	h.resume(t)
	code, log = h.wait(t)
	wantExit(t, "holder", code, 0, log)
	mb, mc := filepath.Join(f.dir, "marker-b"), filepath.Join(f.dir, "marker-c")
	b := f.stand(B, time.Minute, "marker", mb)
	b.logged(t, "\nlanerun: standing: turn of ccccccc wsl until ")
	time.Sleep(500 * time.Millisecond) // several more turn refusals
	if exists(mb) {
		t.Fatal("the standing launch ran in C's turn")
	}
	c := f.start(C, "release pause", nil, "marker", mc)
	c.reached(t)                       // C claimed its turn and ran, and still holds the lane lock
	time.Sleep(500 * time.Millisecond) // several tries refused while C holds
	if !exists(mc) || exists(mb) {
		t.Fatalf("at C's release C ran %v, B ran %v: want C only", exists(mc), exists(mb))
	}
	if got, err := os.ReadFile(b.log); err != nil || strings.Contains(string(got), "lanerun: acquired after") {
		t.Fatalf("the standing launch acquired before C released (%v):\n%s", err, got)
	}
	c.resume(t)
	code, log = c.wait(t)
	wantExit(t, "C in its turn", code, 0, log)
	code, log = b.wait(t)
	wantExit(t, "standing launch", code, 0, log)
	if !exists(mb) {
		t.Fatal("the standing launch did not run after C released")
	}
	turn := regexp.MustCompile(`(?m)^lanerun: standing: turn of ccccccc wsl until \d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)
	if n := len(turn.FindAllString(log, -1)); n != 1 || strings.Count(log, "lanerun: standing: ticket ") != 1 {
		t.Errorf("the log holds %d standing: turn of C lines, want 1, and one standing: ticket line:\n%s", n, log)
	}
	if i, j := strings.Index(log, "lanerun: standing: turn of "), strings.Index(log, "\nlanerun: acquired after "); i < 0 || j < i {
		t.Errorf("the standing launch did not acquire after C's turn:\n%s", log)
	}
	for _, tk := range []string{B, C} {
		if f.hasTicket(tk) {
			t.Errorf("%s's ticket was kept after its run took the lock", tk)
		}
	}
}

// TestLanerunStandLogsOnlyChanges (P-172 (1)): a stand of many tries against one
// unchanged holder writes one pair of queue lines.
func TestLanerunStandLogsOnlyChanges(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	B := "bbbbbbb-win"
	a := f.start("aaaaaaa-win", "release pause", nil)
	a.reached(t)
	b := f.stand(B, 5*time.Minute)
	b.logged(t, "\nlanerun: standing: ticket "+B+" first ")
	for end := time.Now().Add(2 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		q, err := openLaneQueue(f.queue)
		if err != nil {
			t.Fatal(err)
		}
		tk, ok := q.ticket(B)
		q.close()
		if ok && tk.latest.Sub(tk.first) >= time.Second {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the ticket's tries span %s, want many tries over the stand", tk.latest.Sub(tk.first))
		}
	}
	got, err := os.ReadFile(b.log)
	if err != nil {
		t.Fatal(err)
	}
	if log := string(got); strings.Count(log, "lanerun: queue "+f.queue+" head ") != 1 || strings.Count(log, "lanerun: queue state ") != 1 {
		t.Errorf("the log does not hold one pair of queue lines:\n%s", log)
	}
	a.resume(t)
	code, log := a.wait(t)
	wantExit(t, "holder", code, 0, log)
	code, log = b.wait(t)
	wantExit(t, "stand after the holder", code, 0, log)
}

// TestLanerunStandKeepsAnEarlierTicket (P-172 (1)): a ticket written at T by an
// earlier refused --wait 0s try keeps T, and the standing launch's standing:
// ticket line prints T.
func TestLanerunStandKeepsAnEarlierTicket(t *testing.T) {
	t.Parallel()
	f := newLaneQueueFixture(t, 0)
	B := "bbbbbbb-win"
	a := f.start("aaaaaaa-win", "release pause", nil)
	a.reached(t)
	code, log := f.try(B)
	wantExit(t, "B while A holds", code, laneExitNotAcquired, log)
	T := f.readTicket(B).first
	time.Sleep(100 * time.Millisecond)
	code, log = f.stand(B, 500*time.Millisecond).wait(t)
	wantExit(t, "stand behind a busy lock", code, laneExitNotAcquired, log)
	if want := "\nlanerun: standing: ticket " + B + " first " + stamp(T) + "\n"; !strings.Contains(log, want) || strings.Count(log, "lanerun: standing: ticket ") != 1 {
		t.Errorf("the log does not hold the one standing: ticket line %q:\n%s", want, log)
	}
	if first := f.readTicket(B).first; !first.Equal(T) {
		t.Errorf("the ticket's first stamp is %s, want %s", stamp(first), stamp(T))
	}
	a.resume(t)
	code, log = a.wait(t)
	wantExit(t, "holder", code, 0, log)
}
