package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The ticket queue of the lane lock (P-90 (C1), (C8)): the folder beside the
// lock holds queue.lock, state and one <sha7>-<lane>.ticket per refused try.
const (
	laneQueueLockName  = "queue.lock"
	laneQueueStateName = "state"
	laneTicketSuffix   = ".ticket"
	laneQueueStamp     = "2006-01-02T15:04:05.000Z"
)

var (
	laneQueueWindow   = 5 * time.Minute    // a head's (or a kept turn's) handover window
	laneTicketLife    = 1440 * time.Minute // a ticket lapses this long after its first stamp
	laneQueueLockWait = 10 * time.Second   // the longest wait for queue.lock (P-90 (C1) (a))
	laneQueueLockPoll = 50 * time.Millisecond
	// laneQueueHook, when set (tests only), is called at the named steps of a
	// holder's release: "release" before it takes the queue lock and "released"
	// after it wrote state, before it closes the lane lock.
	laneQueueHook func(step string, laneLock io.Closer)
)

var laneTicketName = regexp.MustCompile(`^([0-9a-f]{7})-(win|wsl)$`)

// errLaneQueueBusy is queue.lock still held by another process after
// laneQueueLockWait.
var errLaneQueueBusy = errors.New("queue busy")

// laneQueueState is the one line of state: "gen <n>", "held <n> <sha7> <lane>
// <pid>", or "released <n> <stamp>" with an optional " next <ticket>".
type laneQueueState struct {
	kind       string
	gen        int
	sha7, lane string
	pid        int
	stamp      time.Time
	next       string
}

func (s laneQueueState) String() string {
	switch s.kind {
	case "held":
		return fmt.Sprintf("held %d %s %s %d", s.gen, s.sha7, s.lane, s.pid)
	case "released":
		line := fmt.Sprintf("released %d %s", s.gen, s.stamp.UTC().Format(laneQueueStamp))
		if s.next != "" {
			line += " next " + s.next
		}
		return line
	}
	return fmt.Sprintf("gen %d", s.gen)
}

func parseLaneQueueState(b []byte) (laneQueueState, error) {
	f := strings.Fields(strings.TrimSuffix(string(b), "\n"))
	bad := fmt.Errorf("state: malformed %q", b)
	if len(f) < 2 || strings.Count(string(b), "\n") != 1 {
		return laneQueueState{}, bad
	}
	s := laneQueueState{kind: f[0]}
	var err error
	if s.gen, err = strconv.Atoi(f[1]); err != nil || s.gen < 0 {
		return s, bad
	}
	switch {
	case s.kind == "gen" && len(f) == 2:
	case s.kind == "held" && len(f) == 5 && laneTicketName.MatchString(f[2]+"-"+f[3]):
		s.sha7, s.lane = f[2], f[3]
		if s.pid, err = strconv.Atoi(f[4]); err != nil {
			return s, bad
		}
	case s.kind == "released" && (len(f) == 3 || len(f) == 5 && f[3] == "next" && laneTicketName.MatchString(f[4])):
		if s.stamp, err = time.Parse(laneQueueStamp, f[2]); err != nil {
			return s, bad
		}
		if len(f) == 5 {
			s.next = f[4]
		}
	default:
		return s, bad
	}
	return s, nil
}

// laneTicket is one <sha7>-<lane>.ticket: its commit, lane and the stamps of
// its first and latest refusal.
type laneTicket struct {
	name, sha7, lane string
	first, latest    time.Time
}

func (t laneTicket) body() string {
	return fmt.Sprintf("commit %s\nlane %s\nfirst %s\nlatest %s\n", t.sha7, t.lane, t.first.UTC().Format(laneQueueStamp), t.latest.UTC().Format(laneQueueStamp))
}

func parseLaneTicket(name string, b []byte) (laneTicket, error) {
	t := laneTicket{name: name}
	m := laneTicketName.FindStringSubmatch(name)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if m == nil || len(lines) != 4 {
		return t, fmt.Errorf("ticket %s: malformed", name)
	}
	t.sha7, t.lane = m[1], m[2]
	var err1, err2 error
	t.first, err1 = time.Parse(laneQueueStamp, strings.TrimPrefix(lines[2], "first "))
	t.latest, err2 = time.Parse(laneQueueStamp, strings.TrimPrefix(lines[3], "latest "))
	if lines[0] != "commit "+t.sha7 || lines[1] != "lane "+t.lane || err1 != nil || err2 != nil || t.body() != string(b) {
		return t, fmt.Errorf("ticket %s: malformed", name)
	}
	return t, nil
}

// laneQueue is the queue folder while this process holds queue.lock.
type laneQueue struct {
	dir     string
	lock    *os.File
	state   laneQueueState
	tickets []laneTicket // live tickets, oldest first stamp first
}

// laneQueueDir is the queue folder: --queue, or "queue" beside the lane lock.
func laneQueueDir(lock, queue string) string {
	if queue != "" {
		return queue
	}
	return filepath.Join(filepath.Dir(lock), "queue")
}

// openLaneQueue takes queue.lock in dir (making dir if missing) with the lane
// lock's exclusive non-blocking primitive, tried every laneQueueLockPoll for at
// most laneQueueLockWait, and reads state and the tickets. A lock still busy is
// errLaneQueueBusy; nothing in the queue is read then.
func openLaneQueue(dir string) (*laneQueue, error) {
	f, err := acquireLaneLock(filepath.Join(dir, laneQueueLockName), laneQueueLockWait, laneQueueLockPoll)
	if errors.Is(err, errLaneLockWait) {
		return nil, errLaneQueueBusy
	} else if err != nil {
		return nil, fmt.Errorf("queue: %w", err)
	}
	q := &laneQueue{dir: dir, lock: f}
	if err := q.read(); err != nil {
		f.Close()
		return nil, err
	}
	return q, nil
}

func (q *laneQueue) close() error { return q.lock.Close() }

func (q *laneQueue) read() error {
	b, err := os.ReadFile(filepath.Join(q.dir, laneQueueStateName))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		q.state = laneQueueState{kind: "gen"}
	case err != nil:
		return fmt.Errorf("queue: %w", err)
	default:
		if q.state, err = parseLaneQueueState(b); err != nil {
			return fmt.Errorf("queue: %w", err)
		}
	}
	ents, err := os.ReadDir(q.dir)
	if err != nil {
		return fmt.Errorf("queue: %w", err)
	}
	q.tickets = nil
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), laneTicketSuffix)
		if !ok || e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(q.dir, e.Name()))
		if err != nil {
			return fmt.Errorf("queue: %w", err)
		}
		t, err := parseLaneTicket(name, b)
		if err != nil {
			return fmt.Errorf("queue: %w", err)
		}
		q.tickets = append(q.tickets, t)
	}
	slices.SortFunc(q.tickets, func(a, b laneTicket) int {
		if c := a.first.Compare(b.first); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	return nil
}

// writeAtomic writes body to a temporary file in the queue folder and renames
// it over name, so no reader sees half a write.
func (q *laneQueue) writeAtomic(name, body string) error {
	tmp := filepath.Join(q.dir, name+".tmp")
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		return fmt.Errorf("queue: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(q.dir, name)); err != nil {
		return fmt.Errorf("queue: %w", err)
	}
	return nil
}

// setState writes s as the next generation of state.
func (q *laneQueue) setState(s laneQueueState) error {
	s.gen = q.state.gen + 1
	if err := q.writeAtomic(laneQueueStateName, s.String()+"\n"); err != nil {
		return err
	}
	q.state = s
	return nil
}

func (q *laneQueue) ticket(name string) (laneTicket, bool) {
	i := slices.IndexFunc(q.tickets, func(t laneTicket) bool { return t.name == name })
	if i < 0 {
		return laneTicket{}, false
	}
	return q.tickets[i], true
}

func (q *laneQueue) removeTicket(name string) error {
	if err := os.Remove(filepath.Join(q.dir, name+laneTicketSuffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("queue: %w", err)
	}
	q.tickets = slices.DeleteFunc(q.tickets, func(t laneTicket) bool { return t.name == name })
	return nil
}

// keepTicket writes name's ticket at a refusal at now, keeping its first stamp.
// A new ticket's first stamp is later than every live ticket's, a millisecond
// after the newest when the clock gives the same millisecond, so first-come
// order survives the stamps' millisecond precision. The latest stamp is never
// earlier than the first.
func (q *laneQueue) keepTicket(name string, now time.Time) error {
	t, ok := q.ticket(name)
	if !ok {
		m := laneTicketName.FindStringSubmatch(name)
		t = laneTicket{name: name, sha7: m[1], lane: m[2], first: now.Truncate(time.Millisecond)}
		if n := len(q.tickets); n > 0 && !t.first.After(q.tickets[n-1].first) {
			t.first = q.tickets[n-1].first.Add(time.Millisecond)
		}
	}
	t.latest = now
	if t.latest.Before(t.first) {
		t.latest = t.first
	}
	if err := q.writeAtomic(name+laneTicketSuffix, t.body()); err != nil {
		return err
	}
	if !ok {
		q.tickets = append(q.tickets, t)
	} else {
		q.tickets[slices.IndexFunc(q.tickets, func(u laneTicket) bool { return u.name == name })] = t
	}
	return nil
}

// head is the oldest live ticket, or "none".
func (q *laneQueue) head() string {
	if len(q.tickets) == 0 {
		return "none"
	}
	return q.tickets[0].name
}

// laneLapses is the replay of a queue's timeline up to a moment: the tickets
// that lapsed by their age, the heads whose windows ended unclaimed (each
// starting the next window, so state is re-anchored at the last), the anchor
// state would hold, and whose turn it is and until when.
type laneLapses struct {
	aged, ended []string
	anchor      time.Time
	turn        string
	until       time.Time
}

// lapses replays the lapses due at now (P-90 (C1), (C8)) in the order they fell
// due, reading the queue only. Outside a released state no window runs, and
// only the tickets 1440 minutes old by now lapse. In a released state the
// timeline is replayed from its stamp: a kept turn ("next") whose window ended
// lapses at that end; then, window by window, the tickets aged by the window's
// start lapse first, and the head lapses at its window's end, or at its own age
// if that comes sooner, the next head's window starting at that moment.
func (q *laneQueue) lapses(now time.Time) laneLapses {
	live := slices.Clone(q.tickets)
	l := laneLapses{anchor: q.state.stamp}
	age := func(at time.Time) {
		live = slices.DeleteFunc(live, func(t laneTicket) bool {
			if at.Before(t.first.Add(laneTicketLife)) {
				return false
			}
			l.aged = append(l.aged, t.name)
			return true
		})
	}
	if q.state.kind != "released" {
		age(now)
		return l
	}
	if next := q.state.next; next != "" {
		end := l.anchor.Add(laneQueueWindow)
		if now.Before(end) {
			l.turn, l.until = next, end
			age(now)
			return l
		}
		l.anchor = end
	}
	for {
		age(l.anchor)
		if len(live) == 0 {
			return l
		}
		h := live[0]
		end := l.anchor.Add(laneQueueWindow)
		if exp := h.first.Add(laneTicketLife); exp.Before(end) {
			end = exp
		}
		if now.Before(end) {
			l.turn, l.until = h.name, end
			// The tickets behind the head that aged by now lapse without moving
			// its window.
			age(now)
			return l
		}
		l.ended = append(l.ended, h.name)
		live = live[1:]
		l.anchor = end
	}
}

// settle applies the lapses due at now: it removes every lapsed ticket and
// re-anchors a released state at the start of the window running now. It
// returns whose turn it is and until when; "" when the lock is free for any try.
func (q *laneQueue) settle(now time.Time) (turn string, until time.Time, err error) {
	l := q.lapses(now)
	for _, name := range append(l.aged, l.ended...) {
		if err := q.removeTicket(name); err != nil {
			return "", time.Time{}, err
		}
	}
	if q.state.kind == "released" && !l.anchor.Equal(q.state.stamp) {
		if err := q.setState(laneQueueState{kind: "released", stamp: l.anchor}); err != nil {
			return "", time.Time{}, err
		}
	}
	return l.turn, l.until, nil
}

// lapseKeepingState applies the lapses due at now that leave state as it is,
// for a release or a yield that must not write state (P-90 (C1), step 3: the
// next process holding the queue lock removes the lapsed tickets). These are
// the tickets lapsed by their age, wherever they fall in the replayed timeline:
// no window's start depends on them. A head whose window ended unclaimed is
// kept, since its lapse moves state's anchor; the next try removes it.
func (q *laneQueue) lapseKeepingState(now time.Time) error {
	for _, name := range q.lapses(now).aged {
		if err := q.removeTicket(name); err != nil {
			return err
		}
	}
	return nil
}

// laneTry is the result of one try at the lane lock through the queue.
type laneTry struct {
	lane  *os.File // the lane lock, when taken
	gen   int      // the generation of the held line this try wrote
	busy  bool     // refused: the lane lock was busy (exit 121)
	turn  string   // refused: another ticket's turn (exit 124) ...
	until time.Time
	queue []laneTicket // ... and the live tickets then, oldest first
	lines []string     // the try's two queue lines, for the log
	first time.Time    // refused: the first stamp of the ticket the try kept
	now   time.Time    // the time the try decided at, under the queue lock
}

// tryLaneQueue is one try at the lane lock at lock under the queue lock in dir
// (P-90 (C1) (b)): it takes the lane lock non-blocking, recovers a killed
// holder's release, applies the lapses and the head rule, and on success writes
// held and removes ticket; a refusal writes or keeps ticket. It returns the
// queue lines of what it read while it held the queue lock, and for a refusal
// the kept ticket's first stamp (P-172 (1)), for lockedLane to log.
func tryLaneQueue(dir, lock, ticket string) (laneTry, error) {
	q, err := openLaneQueue(dir)
	if err != nil {
		return laneTry{}, err
	}
	defer q.close()
	seen := q.state.String()
	now := time.Now()
	f, err := acquireLaneLock(lock, 0, laneLockPoll)
	if err != nil && !errors.Is(err, errLaneLockWait) {
		return laneTry{}, err
	}
	t, err := q.decide(f, ticket, now)
	if err != nil {
		if f != nil {
			f.Close()
		}
		return laneTry{}, err
	}
	t.now = now
	t.lines = []string{
		fmt.Sprintf("lanerun: queue %s head %s", dir, q.head()),
		fmt.Sprintf("lanerun: queue state %s lane lock %s", seen, map[bool]string{true: "busy", false: "free"}[f == nil]),
	}
	if tk, ok := q.ticket(ticket); ok && t.lane == nil {
		t.first = tk.first
	}
	return t, nil
}

func (q *laneQueue) decide(f *os.File, ticket string, now time.Time) (laneTry, error) {
	if f == nil { // busy: held by a queue holder, or by one outside the queue
		if q.state.kind == "released" { // no release will be recorded: wait for one to be seen
			if err := q.setState(laneQueueState{kind: "gen"}); err != nil {
				return laneTry{}, err
			}
		}
		if _, _, err := q.settle(now); err != nil {
			return laneTry{}, err
		}
		return laneTry{busy: true}, q.keepTicket(ticket, now)
	}
	// The lane lock is free: a holder that wrote no release (killed, or its
	// release found the queue busy), or a free lock no release was seen for,
	// is released as of now, so the window counts from this observation.
	if q.state.kind == "held" || q.state.kind == "gen" && len(q.tickets) > 0 {
		if err := q.setState(laneQueueState{kind: "released", stamp: now}); err != nil {
			return laneTry{}, err
		}
	}
	turn, until, err := q.settle(now)
	if err != nil {
		return laneTry{}, err
	}
	if turn != "" && turn != ticket {
		f.Close()
		if err := q.keepTicket(ticket, now); err != nil {
			return laneTry{}, err
		}
		return laneTry{turn: turn, until: until, queue: slices.Clone(q.tickets)}, nil
	}
	m := laneTicketName.FindStringSubmatch(ticket)
	if err := q.setState(laneQueueState{kind: "held", sha7: m[1], lane: m[2], pid: os.Getpid()}); err != nil {
		return laneTry{}, err
	}
	if err := q.removeTicket(ticket); err != nil {
		return laneTry{}, err
	}
	return laneTry{lane: f, gen: q.state.gen}, nil
}

// releaseLaneQueue ends a holder's turn (P-90 (C1) (b), (d), (C8)): under the
// queue lock it writes "released <n+1> <now>" (with " next <ticket>" for
// --turn-follows) only while state still says held at gen, then closes the lane
// lock, then lets the queue lock go. A queue lock busy for laneQueueLockWait
// records nothing; the lane lock is closed in every case.
func releaseLaneQueue(l *laneLog, dir string, t laneTry, next string) {
	closeLane := func() {
		if err := t.lane.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			l.printf("lanerun: release: %v", err)
		}
	}
	if laneQueueHook != nil {
		laneQueueHook("release", t.lane)
	}
	q, err := openLaneQueue(dir)
	switch {
	case errors.Is(err, errLaneQueueBusy):
		l.printf("lanerun: release unrecorded: queue busy after %s", laneQueueLockWait)
		closeLane()
		return
	case err != nil:
		l.printf("lanerun: release unrecorded: %v", err)
		closeLane()
		return
	}
	defer q.close()
	now := time.Now()
	if q.state.kind == "held" && q.state.gen == t.gen {
		if err := q.setState(laneQueueState{kind: "released", stamp: now, next: next}); err != nil {
			l.printf("lanerun: release unrecorded: %v", err)
		}
	}
	if err := q.lapseKeepingState(now); err != nil {
		l.printf("lanerun: release: %v", err)
	}
	if laneQueueHook != nil {
		laneQueueHook("released", t.lane)
	}
	closeLane()
}

// yieldLaneTurn gives back a diagnosis's kept turn (P-90 (C8)): under the queue
// lock in dir, "released <g> <stamp> next <ticket>" becomes "released <g+1>
// <now>", so the head's window starts at once; any other state is left as it
// is. Either way the lapses that leave state as it is are applied.
func yieldLaneTurn(dir, ticket string) error {
	q, err := openLaneQueue(dir)
	if err != nil {
		return err
	}
	defer q.close()
	now := time.Now()
	if q.state.kind == "released" && q.state.next == ticket {
		if err := q.setState(laneQueueState{kind: "released", stamp: now}); err != nil {
			return err
		}
	}
	return q.lapseKeepingState(now)
}
