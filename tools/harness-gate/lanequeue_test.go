package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// laneQueueFixture is a lane lock and its queue folder under t.TempDir(), with
// the lanerun processes of one P-90 (C1) (e) case.
type laneQueueFixture struct {
	t                *testing.T
	dir, lock, queue string
	n                int
	window           time.Duration // the handover window, when not the default
	marker           string
}

func newLaneQueueFixture(t *testing.T) *laneQueueFixture {
	dir := t.TempDir()
	return &laneQueueFixture{t: t, dir: dir, lock: filepath.Join(dir, "lanes.lock"), queue: filepath.Join(dir, "q")}
}

// setWindow makes the handover window w in this process and in the lanerun
// processes started after it.
func (f *laneQueueFixture) setWindow(w time.Duration) {
	old := laneQueueWindow
	laneQueueWindow, f.window = w, w
	f.t.Cleanup(func() { laneQueueWindow = old })
}

func (f *laneQueueFixture) name(what string) string {
	f.n++
	return filepath.Join(f.dir, fmt.Sprintf("%02d-%s", f.n, what))
}

// args is the lanerun command line of a try for ticket running payload.
func (f *laneQueueFixture) args(ticket string, extra []string, payload ...string) []string {
	if payload == nil {
		payload = []string{"exit", "0"}
	}
	a := append([]string{"--lock", f.lock, "--queue", f.queue, "--ticket", ticket, "--wait", "0s", "--hold", "60s"}, extra...)
	return append(append(a, "--"), laneHelper(payload...)...)
}

// try is one lanerun try in this process; it returns the exit and the log.
func (f *laneQueueFixture) try(ticket string, extra ...string) (int, string) {
	f.t.Helper()
	return lanerunIn(f.t, f.name(ticket+".log"), f.args(ticket, extra)...)
}

// laneQueueProc is a lanerun process started through TestLanerunHelperProcess.
type laneQueueProc struct {
	cmd       *exec.Cmd
	log, sync string
	done      chan int
}

// start starts lanerun for ticket in its own process, pausing at hook ("<step>
// pause|close-pause", "" for none) until resume.
func (f *laneQueueFixture) start(ticket, hook string, extra []string, payload ...string) *laneQueueProc {
	f.t.Helper()
	p := &laneQueueProc{log: f.name(ticket + ".log"), sync: f.name(ticket + ".sync"), done: make(chan int, 1)}
	h := laneHelper(append([]string{"lanerun", "--log", p.log}, f.args(ticket, extra, payload...)...)...)
	p.cmd = exec.Command(h[0], h[1:]...)
	p.cmd.Env = append(os.Environ(), laneHelperEnv+"=1")
	if hook != "" {
		p.cmd.Env = append(p.cmd.Env, laneHookEnv+"="+hook+" "+p.sync)
	}
	if f.window != 0 {
		p.cmd.Env = append(p.cmd.Env, laneWindowEnv+"="+f.window.String())
	}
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

// reached waits until the process paused at its hook.
func (p *laneQueueProc) reached(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(2 * time.Minute); !exists(p.sync + ".reached"); time.Sleep(20 * time.Millisecond) {
		select {
		case code := <-p.done:
			p.done <- code
			b, _ := os.ReadFile(p.log)
			t.Fatalf("lanerun exited %d before its hook:\n%s", code, b)
		default:
		}
		if time.Now().After(end) {
			t.Fatal("lanerun never reached its hook")
		}
	}
}

func (p *laneQueueProc) resume(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(p.sync+".go", nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// wait returns the process's exit and log.
func (p *laneQueueProc) wait(t *testing.T) (int, string) {
	t.Helper()
	select {
	case code := <-p.done:
		p.done <- code
		b, err := os.ReadFile(p.log)
		if err != nil {
			t.Fatal(err)
		}
		return code, string(b)
	case <-time.After(2 * time.Minute):
		t.Fatal("lanerun did not exit")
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

// wantExit fails unless code is want, naming what and showing the log.
func wantExit(t *testing.T, what string, code, want int, log string) {
	t.Helper()
	if code != want {
		t.Fatalf("%s: exit %d, want %d:\n%s", what, code, want, log)
	}
}

// wantTurn fails unless log is a turn refusal naming ticket's turn.
func wantTurn(t *testing.T, what string, code int, log, ticket string) {
	t.Helper()
	wantExit(t, what, code, laneExitTurn, log)
	m := laneTicketName.FindStringSubmatch(ticket)
	if !strings.Contains(log, "\nlanerun: turn of "+m[1]+" "+m[2]+" until ") {
		t.Fatalf("%s: the turn refusal does not name %s:\n%s", what, ticket, log)
	}
}

// sleepUntil sleeps until at.
func sleepUntil(at time.Time) { time.Sleep(time.Until(at)) }

// TestLaneQueueSerializesTheHandover (P-90 (C1) (e) (1)): a try made while the
// holder is releasing gets no answer until the holder lets the queue lock go,
// and never sees the lane lock held with state released.
func TestLaneQueueSerializesTheHandover(t *testing.T) {
	f := newLaneQueueFixture(t)
	a := f.start("aaaaaaa-win", "released pause", nil)
	a.reached(t)
	if s := f.parsedState(); s.kind != "released" {
		t.Fatalf("state at the holder's pause = %q, want released", f.state())
	}
	b := f.start("bbbbbbb-win", "", nil)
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
	code, log = b.wait(t)
	wantExit(t, "try", code, 0, log)
	if !strings.Contains(log, "\nlanerun: queue state released ") || !strings.Contains(log, " lane lock free\n") || strings.Contains(log, "lane lock busy") {
		t.Errorf("the try saw the lane lock held with state released:\n%s", log)
	}
	if s := f.parsedState(); s.kind != "released" || f.hasTicket("bbbbbbb-win") {
		t.Errorf("after both runs state = %q (want released), ticket kept %v", f.state(), f.hasTicket("bbbbbbb-win"))
	}
}

// TestLaneQueueStaleReleaseWritesNothing (P-90 (C1) (e) (2)): a holder whose
// state was moved past while it released writes nothing, and state still names
// the newer holder.
func TestLaneQueueStaleReleaseWritesNothing(t *testing.T) {
	f := newLaneQueueFixture(t)
	a := f.start("aaaaaaa-win", "release close-pause", nil)
	a.reached(t)
	b := f.start("bbbbbbb-win", "release pause", nil)
	b.reached(t)
	held := f.state()
	if s := f.parsedState(); s.kind != "held" || s.sha7 != "bbbbbbb" || s.pid != b.cmd.Process.Pid {
		t.Fatalf("state = %q, want B held", held)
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
	if s := f.parsedState(); s.kind != "released" {
		t.Errorf("the newer holder's release left state %q", f.state())
	}
}

// TestLaneQueueRecoversAKilledHolder (P-90 (C1) (e) (3)): the release of a
// killed holder is written by the next try, and the head's window counts from
// that observation.
func TestLaneQueueRecoversAKilledHolder(t *testing.T) {
	f := newLaneQueueFixture(t)
	a := f.start("aaaaaaa-win", "release pause", nil)
	a.reached(t)
	code, log := f.try("bbbbbbb-win")
	wantExit(t, "B while A holds", code, laneExitNotAcquired, log)
	pid := a.cmd.Process.Pid
	if err := a.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	a.wait(t)
	waitGone(t, pid)
	if s := f.parsedState(); s.kind != "held" || s.pid != pid {
		t.Fatalf("state after the kill = %q, want A held", f.state())
	}
	before := time.Now()
	code, log = f.try("ccccccc-wsl")
	wantTurn(t, "C after the kill", code, log, "bbbbbbb-win")
	s := f.parsedState()
	if s.kind != "released" || s.stamp.Before(before.Add(-time.Millisecond)) {
		t.Fatalf("state after the recovery = %q, want released at the observation", f.state())
	}
	if !strings.Contains(log, " until "+s.stamp.Add(laneQueueWindow).UTC().Format(laneQueueStamp)+"\n") {
		t.Errorf("B's window does not count from the recovery's stamp %s:\n%s", s.stamp.UTC().Format(laneQueueStamp), log)
	}
	code, log = f.try("bbbbbbb-win")
	wantExit(t, "B in its window", code, 0, log)
}

// TestLaneQueueBusyAtATryStartsNothing (P-90 (C1) (e) (4)): a try that waits
// 10 s for the queue lock exits 125, starts nothing and leaves state and every
// ticket byte-identical.
func TestLaneQueueBusyAtATryStartsNothing(t *testing.T) {
	f := newLaneQueueFixture(t)
	a := f.start("aaaaaaa-win", "release pause", nil)
	a.reached(t)
	code, log := f.try("bbbbbbb-win")
	wantExit(t, "B while A holds", code, laneExitNotAcquired, log)
	a.resume(t)
	code, log = a.wait(t)
	wantExit(t, "A", code, 0, log)
	ql, err := acquireLaneLock(filepath.Join(f.queue, laneQueueLockName), 0, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer ql.Close()
	before := f.snapshot()
	marker := filepath.Join(f.dir, "marker")
	start := time.Now()
	code, log = lanerunIn(t, f.name("c.log"), append([]string{"--lock", f.lock, "--queue", f.queue, "--ticket", "ccccccc-win", "--wait", "0s", "--hold", "60s", "--"}, laneHelper("marker", marker)...)...)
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
	if l, err := acquireLaneLock(f.lock, 0, time.Millisecond); err != nil {
		t.Errorf("a try at a busy queue left the lane lock held: %v", err)
	} else {
		l.Close()
	}
}

// TestLaneQueueBusyAtAReleaseKeepsTheRunsExit (P-90 (C1) (e) (5)): a release
// that waits 10 s for the queue lock writes "release unrecorded", closes the
// lane lock and exits with its run's own code.
func TestLaneQueueBusyAtAReleaseKeepsTheRunsExit(t *testing.T) {
	for _, exit := range []int{0, 7} {
		t.Run(fmt.Sprintf("exit %d", exit), func(t *testing.T) {
			f := newLaneQueueFixture(t)
			a := f.start("aaaaaaa-win", "release pause", nil, "exit", fmt.Sprint(exit))
			a.reached(t)
			held := f.state()
			ql, err := acquireLaneLock(filepath.Join(f.queue, laneQueueLockName), 0, time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			a.resume(t)
			code, log := a.wait(t)
			wantExit(t, "holder", code, exit, log)
			i := strings.Index(log, "\nlanerun: release unrecorded: queue busy after 10s\n")
			if !strings.HasPrefix(log, "lanerun: build "+laneTestRevision+"\n") || i < 0 || !strings.Contains(log[:i], fmt.Sprintf("\nlanerun: exit %d", exit)) && !strings.Contains(log[i:], fmt.Sprintf("\nlanerun: exit %d", exit)) {
				t.Errorf("the holder's log does not keep its lines and record the unrecorded release:\n%s", log)
			}
			checkLaneLogSeal(t, log)
			if l, err := acquireLaneLock(f.lock, 0, time.Millisecond); err != nil {
				t.Errorf("the unrecorded release left the lane lock held: %v", err)
			} else {
				l.Close()
			}
			if got := f.state(); got != held {
				t.Errorf("the unrecorded release wrote state %q, want %q", got, held)
			}
			ql.Close()
			code, log = f.try("bbbbbbb-win")
			wantExit(t, "the next try", code, 0, log)
		})
	}
}

// TestLaneQueueKeepsFirstComeOrder (P-90 (C1) (e) (6)): tickets A, B and C,
// each claiming inside its own window, take the lane lock in that order.
func TestLaneQueueKeepsFirstComeOrder(t *testing.T) {
	f := newLaneQueueFixture(t)
	// Names against their order, so only the first stamps can order them.
	A, B, C := "ccccccc-win", "bbbbbbb-win", "aaaaaaa-win"
	h := f.start("0000000-wsl", "release pause", nil)
	h.reached(t)
	for _, tk := range []string{A, B, C} {
		code, log := f.try(tk)
		wantExit(t, tk+" while the lock is held", code, laneExitNotAcquired, log)
		time.Sleep(5 * time.Millisecond)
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
	f := newLaneQueueFixture(t)
	f.setWindow(3 * time.Second)
	A, B, C := "aaaaaaa-win", "bbbbbbb-win", "ccccccc-win"
	h := f.start("0000000-wsl", "release pause", nil)
	h.reached(t)
	for _, tk := range []string{A, B, C} {
		code, log := f.try(tk)
		wantExit(t, tk+" while the lock is held", code, laneExitNotAcquired, log)
		time.Sleep(5 * time.Millisecond)
	}
	h.resume(t)
	code, log := h.wait(t)
	wantExit(t, "holder", code, 0, log)
	released := f.parsedState().stamp
	sleepUntil(released.Add(laneQueueWindow + 300*time.Millisecond))
	code, log = f.try(C)
	wantTurn(t, "C after A's window", code, log, B)
	if !strings.Contains(log, " until "+released.Add(2*laneQueueWindow).UTC().Format(laneQueueStamp)+"\n") {
		t.Errorf("B's window does not start at A's window's end:\n%s", log)
	}
	if s := f.parsedState(); f.hasTicket(A) || !s.stamp.Equal(released.Add(laneQueueWindow)) {
		t.Errorf("A's lapse: ticket kept %v, state %q", f.hasTicket(A), f.state())
	}
	sleepUntil(released.Add(2*laneQueueWindow + 300*time.Millisecond))
	code, log = f.try(C)
	wantExit(t, "C after B's window", code, 0, log)
	if f.hasTicket(B) || f.hasTicket(C) {
		t.Errorf("tickets kept: B %v, C %v", f.hasTicket(B), f.hasTicket(C))
	}
}

// TestLaneQueueKeepsADiagnosisTurn (P-90 (C1) (e) (8), (C8)): after A's probe
// releases with --turn-follows only A's runs take the lane lock until A yields
// or its window ends, and the waiting B takes it then.
func TestLaneQueueKeepsADiagnosisTurn(t *testing.T) {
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
		wantTurn(t, "B in A's turn", code, log, A)
		return s.stamp
	}
	t.Run("A yields", func(t *testing.T) {
		f := newLaneQueueFixture(t)
		probe(t, f)
		code, log := f.try(A, follows...)
		wantExit(t, "A's diagnosis run", code, 0, log)
		if f.hasTicket(A) {
			t.Error("A's run in its kept turn wrote a ticket")
		}
		code, log = f.try(B)
		wantTurn(t, "B between A's runs", code, log, A)
		if err := yieldLaneTurn(f.queue, A); err != nil {
			t.Fatal(err)
		}
		if s := f.parsedState(); s.kind != "released" || s.next != "" {
			t.Fatalf("state after A's yield = %q", f.state())
		}
		code, log = f.try(B)
		wantExit(t, "B after A's yield", code, 0, log)
	})
	t.Run("A never claims", func(t *testing.T) {
		f := newLaneQueueFixture(t)
		f.setWindow(3 * time.Second)
		released := probe(t, f)
		sleepUntil(released.Add(laneQueueWindow + 300*time.Millisecond))
		code, log := f.try(B)
		wantExit(t, "B after A's window", code, 0, log)
	})
}
