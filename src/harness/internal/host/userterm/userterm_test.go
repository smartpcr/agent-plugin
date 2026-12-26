package userterm

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm/usertermtest"
	hsession "github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

var size = proc.Size{Cols: 40, Rows: 10}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func rig(t *testing.T, opts Options) (*Service, *terminal.Service, *usertermtest.Echo, *clock) {
	t.Helper()
	return rigWith(t, &usertermtest.Echo{}, opts)
}

func rigWith(t *testing.T, echo *usertermtest.Echo, opts Options) (*Service, *terminal.Service, *usertermtest.Echo, *clock) {
	t.Helper()
	terms := terminal.New(map[string]terminal.Backend{"echo": echo}, terminal.Options{})
	t.Cleanup(func() {
		if err := terms.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	c := &clock{now: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	opts.Type, opts.Now = "echo", c.Now
	return New(terms, opts), terms, echo, c
}

func create(t *testing.T, s *Service, session, id string) Info {
	t.Helper()
	in, err := s.Create(context.Background(), session, id, size)
	if err != nil {
		t.Fatalf("Create %s/%s: %v", session, id, err)
	}
	return in
}

func TestCreateIsIdempotentAndAClosedIDIsRefused(t *testing.T) {
	s, _, echo, _ := rig(t, Options{})
	a := create(t, s, "s1", "t1")
	b := create(t, s, "s1", "t1")
	if a.ID != "t1" || b != a || echo.Started() != 1 {
		t.Fatalf("second create = %+v, first %+v, started %d; want the same terminal once", b, a, echo.Started())
	}
	if err := s.Close(context.Background(), "s1", "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(context.Background(), "s1", "t1", size); !herr.Has(err, ReasonClosed) {
		t.Fatalf("create of a closed id: %v, want %s", err, ReasonClosed)
	}
	if _, err := s.Create(context.Background(), "s1", "../x", size); !herr.Has(err, ReasonBadID) {
		t.Fatalf("create of a bad id: %v, want %s", err, ReasonBadID)
	}
	if echo.Running() != 0 || len(s.List("s1")) != 0 {
		t.Fatalf("running %d, roster %v after close; want none", echo.Running(), s.List("s1"))
	}
}

func TestASessionHasAtMostItsCap(t *testing.T) {
	s, _, _, _ := rig(t, Options{PerSession: 2})
	create(t, s, "s1", "a")
	create(t, s, "s1", "b")
	if _, err := s.Create(context.Background(), "s1", "c", size); !herr.Has(err, ReasonCap) {
		t.Fatalf("third terminal: %v, want %s", err, ReasonCap)
	}
	create(t, s, "s1", "a") // an open id is no new terminal
	create(t, s, "s2", "a") // another session has its own cap
	if got := s.List("s1"); len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("roster %+v", got)
	}
}

func TestAttachRestoresTheScreenThenOrderedOutput(t *testing.T) {
	s, _, _, _ := rig(t, Options{})
	create(t, s, "s1", "t1")
	a, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Input([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if got := readUntil(t, a.Attachment, "hello"); got != "hello" {
		t.Fatalf("output %q", got)
	}
	a.Release()
	if s.List("s1")[0].Holds != 0 {
		t.Fatal("the hold outlived its release")
	}
	b, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Release()
	if !strings.Contains(string(b.Snapshot.Bytes), "hello") {
		t.Fatalf("snapshot %q lacks the earlier output", b.Snapshot.Bytes)
	}
	if err := b.Input([]byte(" again")); err != nil {
		t.Fatal(err)
	}
	if got := readUntil(t, b.Attachment, " again"); got != " again" {
		t.Fatalf("output after the snapshot %q", got)
	}
	if _, err := s.Attach("s2", "t1", 0); !herr.Has(err, ReasonNotFound) {
		t.Fatalf("another session's attach: %v", err)
	}
}

func readUntil(t *testing.T, a *terminal.Attachment, want string) string {
	t.Helper()
	var got strings.Builder
	deadline := time.After(5 * time.Second)
	for got.Len() < len(want) {
		select {
		case ev, ok := <-a.C:
			if !ok || ev.Exit {
				t.Fatalf("attachment ended after %q", got.String())
			}
			got.Write(ev.Bytes)
			a.Ack(len(ev.Bytes))
		case <-deadline:
			t.Fatalf("waited for %q, have %q", want, got.String())
		}
	}
	return got.String()
}

// The latest live attachment owns input and resize; an earlier one is refused
// until the latest goes, then the latest remaining one takes over.
func TestTheLatestAttachmentOwnsInputAndResize(t *testing.T) {
	s, _, _, _ := rig(t, Options{})
	create(t, s, "s1", "t1")
	old, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Release()
	latest, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Input([]byte("x")); !herr.Has(err, ReasonSuperseded) {
		t.Fatalf("superseded input: %v, want %s", err, ReasonSuperseded)
	}
	if err := old.Resize(proc.Size{Cols: 100, Rows: 30}); !herr.Has(err, ReasonSuperseded) {
		t.Fatalf("superseded resize: %v, want %s", err, ReasonSuperseded)
	}
	if got := s.List("s1")[0]; got.Cols != size.Cols || got.Holds != 2 {
		t.Fatalf("after a superseded resize: %+v", got)
	}
	if err := latest.Input([]byte("y")); err != nil {
		t.Fatal(err)
	}
	if got := readUntil(t, old.Attachment, "y"); got != "y" {
		t.Fatalf("the earlier viewer saw %q, want only the latest's input", got)
	}
	latest.Release()
	if err := latest.Input([]byte("z")); !herr.Has(err, ReasonSuperseded) {
		t.Fatalf("released input: %v, want %s", err, ReasonSuperseded)
	}
	if err := old.Resize(proc.Size{Cols: 100, Rows: 30}); err != nil {
		t.Fatalf("the remaining attachment's resize: %v", err)
	}
}

// A program with no observable prompt is never reclaimed: unknown activity.
// A held terminal is never reclaimed; an exited one nobody holds is.
func TestReclaimNeverTakesAnUnobservableShell(t *testing.T) {
	s, _, echo, c := rig(t, Options{Reclaim: 2 * time.Hour})
	ctx := context.Background()
	create(t, s, "s1", "t1")
	a, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	c.Add(3 * time.Hour)
	if got, err := s.Reclaim(ctx); err != nil || len(got) != 0 {
		t.Fatalf("held: reclaimed %v, %v", got, err)
	}
	a.Release()
	for range 3 {
		c.Add(10 * time.Hour)
		if got, _ := s.Reclaim(ctx); len(got) != 0 {
			t.Fatalf("unknown activity, silent: reclaimed %v", got)
		}
	}
	if echo.Running() != 1 {
		t.Fatal("the unobservable shell was ended")
	}
}

// A shell at its prompt is idle; a command running silently is busy, and busy
// restarts the clock however long its output stands still. Back at the prompt
// and unheld for Reclaim, it is reclaimed.
func TestReclaimWaitsForConfirmedIdleness(t *testing.T) {
	s, terms, echo, c := rigWith(t, &usertermtest.Echo{PromptText: "$ "}, Options{Reclaim: 2 * time.Hour})
	ctx := context.Background()
	create(t, s, "s1", "t1")
	a, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Input([]byte("sleep 99999\r\n")); err != nil {
		t.Fatal(err)
	}
	waitActivity(t, terms, "s1", terminal.Busy)
	a.Release()
	for range 3 {
		c.Add(10 * time.Hour)
		if got, _ := s.Reclaim(ctx); len(got) != 0 {
			t.Fatalf("busy and silent: reclaimed %v", got)
		}
	}
	a, err = s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Input([]byte(usertermtest.PromptMarker + "$ ")); err != nil {
		t.Fatal(err)
	}
	waitActivity(t, terms, "s1", terminal.Idle)
	a.Release()
	if got, _ := s.Reclaim(ctx); len(got) != 0 { // the clock sees the prompt's output now
		t.Fatalf("just idle: reclaimed %v", got)
	}
	c.Add(time.Hour + 59*time.Minute)
	if got, _ := s.Reclaim(ctx); len(got) != 0 {
		t.Fatalf("1h59 idle: reclaimed %v", got)
	}
	c.Add(time.Minute)
	if got, err := s.Reclaim(ctx); err != nil || len(got) != 1 || got[0] != "s1/t1" {
		t.Fatalf("2h idle: reclaimed %v, %v", got, err)
	}
	if echo.Running() != 0 {
		t.Fatal("the reclaimed program still runs")
	}
	if _, err := s.Create(ctx, "s1", "t1", size); !herr.Has(err, ReasonClosed) {
		t.Fatalf("a reclaimed id: %v, want %s", err, ReasonClosed)
	}
}

// A hold taken after Reclaim chose a terminal but before it claimed it keeps
// the terminal: attaching and reclaiming are mutually exclusive.
func TestAnAttachBetweenChoosingAndClaimingKeepsTheTerminal(t *testing.T) {
	s, terms, echo, c := rigWith(t, &usertermtest.Echo{PromptText: "$ "}, Options{Reclaim: 2 * time.Hour})
	ctx := context.Background()
	create(t, s, "s1", "t1")
	waitActivity(t, terms, "s1", terminal.Idle)
	if got, _ := s.Reclaim(ctx); len(got) != 0 { // the clock sees the prompt now
		t.Fatalf("just idle: reclaimed %v", got)
	}
	c.Add(3 * time.Hour)
	var a *Attached
	s.claiming = func() {
		var err error
		if a, err = s.Attach("s1", "t1", 0); err != nil {
			t.Errorf("attach while reclaiming: %v", err)
		}
	}
	if got, err := s.Reclaim(ctx); err != nil || len(got) != 0 {
		t.Fatalf("reclaimed a held terminal: %v, %v", got, err)
	}
	s.claiming = nil
	if a == nil {
		t.FailNow()
	}
	defer a.Release()
	if echo.Running() != 1 {
		t.Fatal("the held terminal's program was ended")
	}
	if err := a.Input([]byte("still here")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, a.Attachment, "still here")
}

// A Reclaim that claimed a terminal first makes a later attach fail instead of
// handing out a hold on a program being killed.
func TestAnAttachAfterTheClaimIsRefused(t *testing.T) {
	s, terms, _, c := rigWith(t, &usertermtest.Echo{PromptText: "$ "}, Options{Reclaim: 2 * time.Hour})
	ctx := context.Background()
	create(t, s, "s1", "t1")
	waitActivity(t, terms, "s1", terminal.Idle)
	_, _ = s.Reclaim(ctx)
	c.Add(3 * time.Hour)
	if got, err := s.Reclaim(ctx); err != nil || len(got) != 1 {
		t.Fatalf("reclaim = %v, %v", got, err)
	}
	if _, err := s.Attach("s1", "t1", 0); !herr.Has(err, ReasonClosed) {
		t.Fatalf("attach after the claim: %v, want %s", err, ReasonClosed)
	}
}

// A reclamation whose close fails keeps the record: the roster shows it
// failed, no attach takes a hold on it, and the next sweep closes it.
func TestAFailedReclaimIsKeptAndRetried(t *testing.T) {
	echo := &usertermtest.Echo{PromptText: "$ "}
	s, terms, _, c := rigWith(t, echo, Options{Reclaim: 2 * time.Hour})
	ctx := context.Background()
	create(t, s, "s1", "t1")
	waitActivity(t, terms, "s1", terminal.Idle)
	_, _ = s.Reclaim(ctx)
	c.Add(3 * time.Hour)
	echo.FailCloses.Store(1)
	if got, err := s.Reclaim(ctx); err == nil || len(got) != 0 {
		t.Fatalf("a failed close reported %v, %v", got, err)
	}
	if l := s.List("s1"); len(l) != 1 || !l[0].Failed {
		t.Fatalf("roster after the failed close = %+v, want t1 marked failed", l)
	}
	if echo.Running() != 1 {
		t.Fatal("the program was counted closed although its close failed")
	}
	if _, err := s.Attach("s1", "t1", 0); !herr.Has(err, ReasonClosed) {
		t.Fatalf("attach to a terminal being closed: %v, want %s", err, ReasonClosed)
	}
	if _, err := s.Create(ctx, "s1", "t1", size); !herr.Has(err, ReasonClosed) {
		t.Fatalf("create of a terminal being closed: %v, want %s", err, ReasonClosed)
	}
	if got, err := s.Reclaim(ctx); err != nil || len(got) != 1 {
		t.Fatalf("the retry = %v, %v", got, err)
	}
	if l := s.List("s1"); len(l) != 0 || echo.Running() != 0 {
		t.Fatalf("after the retry: roster %+v, %d running", l, echo.Running())
	}
}

// An explicit Close that fails keeps the terminal listed; closing again ends it.
func TestAFailedCloseCanBeRetried(t *testing.T) {
	s, _, echo, _ := rig(t, Options{})
	ctx := context.Background()
	create(t, s, "s1", "t1")
	echo.FailCloses.Store(1)
	if err := s.Close(ctx, "s1", "t1"); err == nil {
		t.Fatal("Close succeeded although the program's close failed")
	}
	if l := s.List("s1"); len(l) != 1 || !l[0].Failed {
		t.Fatalf("roster = %+v, want t1 marked failed", l)
	}
	if err := s.Close(ctx, "s1", "t1"); err != nil {
		t.Fatal(err)
	}
	if echo.Running() != 0 || len(s.List("s1")) != 0 {
		t.Fatal("the retried close left the terminal")
	}
}

// An attachment's input and resize while its terminal closes, and after, are
// ReasonClosed: nothing is typed into a terminal being closed, and a message
// racing the close is not the backend's error about a missing program.
func TestInputToAClosingTerminalIsClosed(t *testing.T) {
	s, _, echo, _ := rig(t, Options{})
	ctx := context.Background()
	create(t, s, "s1", "t1")
	a, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	echo.FailCloses.Store(1)
	if err := s.Close(ctx, "s1", "t1"); err == nil {
		t.Fatal("Close succeeded although the program's close failed")
	}
	for _, step := range []struct {
		when string
		do   func()
	}{{"closing", func() {}}, {"closed", func() {
		if err := s.Close(ctx, "s1", "t1"); err != nil {
			t.Fatal(err)
		}
	}}} {
		step.do()
		when := step.when
		if err := a.Input([]byte("late")); !herr.Has(err, ReasonClosed) {
			t.Errorf("input while %s: %v, want %s", when, err, ReasonClosed)
		}
		if err := a.Resize(proc.Size{Cols: 100, Rows: 30}); !herr.Has(err, ReasonClosed) {
			t.Errorf("resize while %s: %v, want %s", when, err, ReasonClosed)
		}
	}
}

func waitActivity(t *testing.T, terms *terminal.Service, session string, want terminal.Activity) {
	t.Helper()
	var got terminal.Activity
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); <-tick.C {
		if l := terms.List(owner(session)); len(l) == 1 {
			if got = l[0].Activity; got == want {
				return
			}
		}
	}
	t.Fatalf("activity %q, want %q", got, want)
}

func TestCloseAllEndsEveryProgram(t *testing.T) {
	s, _, echo, _ := rig(t, Options{})
	create(t, s, "s1", "a")
	create(t, s, "s2", "a")
	if err := s.CloseAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if echo.Running() != 0 || len(s.List("s1"))+len(s.List("s2")) != 0 {
		t.Fatalf("running %d after CloseAll", echo.Running())
	}
}

// gate is a backend whose Start blocks until open is closed, honouring its
// context only when cancellable is set.
type gate struct {
	usertermtest.Echo
	started     chan struct{}
	open        chan struct{}
	cancellable bool
}

func (g *gate) Start(ctx context.Context, req terminal.StartRequest) (terminal.Conn, error) {
	close(g.started)
	if g.cancellable {
		select {
		case <-g.open:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	} else {
		<-g.open
	}
	return g.Echo.Start(ctx, req)
}

// CloseAll cancels a start still running, or awaits one that will not cancel
// and closes what it opened: no program outlives it, and creates after it are
// refused.
func TestCloseAllCancelsOrAwaitsAStartInFlight(t *testing.T) {
	var running sync.WaitGroup
	t.Cleanup(running.Wait)
	for _, cancellable := range []bool{true, false} {
		g := &gate{started: make(chan struct{}), open: make(chan struct{}), cancellable: cancellable}
		terms := terminal.New(map[string]terminal.Backend{"gate": g}, terminal.Options{})
		s := New(terms, Options{Type: "gate"})
		created := make(chan error, 1)
		running.Add(2)
		go func() {
			defer running.Done()
			_, err := s.Create(context.Background(), "s1", "t1", size)
			created <- err
		}()
		<-g.started
		closed := make(chan error, 1)
		go func() {
			defer running.Done()
			closed <- s.CloseAll(context.Background())
		}()
		if !cancellable {
			select {
			case err := <-closed:
				close(g.open)
				t.Fatalf("CloseAll returned %v while a start was in flight", err)
			case <-time.After(50 * time.Millisecond):
			}
			close(g.open)
		}
		if err := <-closed; err != nil {
			t.Fatalf("cancellable %v: CloseAll: %v", cancellable, err)
		}
		if err := <-created; !herr.Has(err, ReasonShutdown) {
			t.Fatalf("cancellable %v: the overtaken create: %v, want %s", cancellable, err, ReasonShutdown)
		}
		if g.Running() != 0 || len(s.List("s1")) != 0 {
			t.Fatalf("cancellable %v: running %d, roster %v after CloseAll", cancellable, g.Running(), s.List("s1"))
		}
		if _, err := s.Create(context.Background(), "s1", "t2", size); !herr.Has(err, ReasonShutdown) {
			t.Fatalf("create after CloseAll: %v, want %s", err, ReasonShutdown)
		}
		if err := terms.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func agentOpens(t *testing.T, terms *terminal.Service, session string, shared bool) terminal.Info {
	t.Helper()
	ti, err := terms.Open(context.Background(), "echo", terminal.StartRequest{Owner: "agent", Session: hsession.ID(session), Size: size, Title: "build", Dir: "d", Shared: shared})
	if err != nil {
		t.Fatal(err)
	}
	return ti
}

func attach(t *testing.T, s *Service, session, id string) *Attached {
	t.Helper()
	a, err := s.Attach(session, id, 0)
	if err != nil {
		t.Fatalf("Attach %s/%s: %v", session, id, err)
	}
	t.Cleanup(a.Release)
	return a
}

// Watching an agent's terminal, resizing the pane and what the page reports
// unasked leave it the agent's, and the last watcher leaves no record; the
// first typed byte makes it the person's, listed and closed as their own.
func TestTypingIntoAnAgentTerminalTakesItOver(t *testing.T) {
	ctx := context.Background()
	s, terms, echo, _ := rig(t, Options{PerSession: 1})
	create(t, s, "s1", "own")
	ti := agentOpens(t, terms, "s1", true)
	id := AgentID(ti.ID)

	w := attach(t, s, "s1", id)
	if err := errors.Join(w.Report([]byte("\x1b[I")), w.Resize(proc.Size{Cols: 99, Rows: 9}), w.Input(nil)); err != nil {
		t.Fatal(err)
	}
	if owns, sz := w.View(); !owns || sz != size || w.Control() != ControlAgent {
		t.Fatalf("watching: owns %v, size %v, control %q; want the agent's own size and control", owns, sz, w.Control())
	}
	if l := s.List("s1"); len(l) != 1 || l[0].ID != "own" {
		t.Fatalf("a watched terminal is listed: %+v", l)
	}
	if err := s.Close(ctx, "s1", id); !herr.Has(err, ReasonNotFound) {
		t.Fatalf("closing the agent's terminal: %v, want %s", err, ReasonNotFound)
	}
	w.Release()
	if len(s.recs) != 1 {
		t.Fatalf("%d records after the last watcher left, want the person's own", len(s.recs))
	}

	a := attach(t, s, "s1", id)
	changed := a.Changed()
	if err := a.Input([]byte("mine")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("the attachment was not told that control changed")
	}
	if got := readUntil(t, a.Attachment, "mine"); got != "mine" || a.Control() != ControlPerson {
		t.Fatalf("read %q, control %q", got, a.Control())
	}
	if _, err := terms.Send(ctx, "agent", ti.ID, terminal.SendRequest{Input: []byte("x")}); !herr.Has(err, terminal.ReasonPersonControl) {
		t.Fatalf("the agent's send: %v, want %s", err, terminal.ReasonPersonControl)
	}
	if err := errors.Join(a.Report([]byte("r")), a.Resize(proc.Size{Cols: 99, Rows: 9})); err != nil {
		t.Fatal(err)
	}
	a.Release()
	if released, err := terms.End(ctx, "agent", ti.ID); err != nil || !released {
		t.Fatalf("the agent's close = %v, %v; want released", released, err)
	}
	l := s.List("s1")
	if len(l) != 2 || l[0].ID != id || l[0].Control != ControlPerson || l[0].Title != "build" || l[0].Dir != "d" || l[0].Cols != 99 {
		t.Fatalf("the person's terminals: %+v", l)
	}
	if g := s.Agents("s1"); len(g) != 1 || g[0].Control != ControlPerson {
		t.Fatalf("the roster's agent terminals: %+v", g)
	}
	if text, err := s.Screen("s1", id); err != nil || !strings.Contains(text, "miner") {
		t.Fatalf("Screen = %q, %v", text, err)
	}
	if err := s.Close(ctx, "s1", id); err != nil || echo.Running() != 1 {
		t.Fatalf("close: %v; %d programs run, want the person's own", err, echo.Running())
	}
	if _, err := s.Attach("s1", id, 0); !herr.Has(err, ReasonClosed) {
		t.Fatalf("attach after the close: %v, want %s", err, ReasonClosed)
	}
}

// Only a terminal the session's agent shares can be attached to, and one its
// agent ended is closed, also for a key already on its way.
func TestAgentTerminalsThatCannotBeWatched(t *testing.T) {
	s, terms, _, _ := rig(t, Options{})
	view := agentOpens(t, terms, "s1", false)
	shared := agentOpens(t, terms, "s1", true)
	for _, c := range [][2]string{{"s1", view.ID}, {"s2", shared.ID}, {"s1", "term-99"}} {
		if _, err := s.Attach(c[0], AgentID(c[1]), 0); !herr.Has(err, ReasonClosed) {
			t.Errorf("attach to %v: %v, want %s", c, err, ReasonClosed)
		}
	}
	if g := s.Agents("s1"); len(g) != 2 || g[0].Control != "" || g[1].Control != ControlAgent {
		t.Fatalf("the roster's agent terminals: %+v", g)
	}
	a := attach(t, s, "s1", AgentID(shared.ID))
	if err := terms.Close(context.Background(), "agent", shared.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Input([]byte("late")); !herr.Has(err, ReasonClosed) {
		t.Fatalf("a key after the agent closed it: %v, want %s", err, ReasonClosed)
	}
}

// After CloseAll nobody becomes the controller of an agent's terminal: a
// watcher that types is refused, and so is a new watcher.
func TestAWatcherCannotTakeOverAfterCloseAll(t *testing.T) {
	ctx := context.Background()
	s, terms, echo, _ := rig(t, Options{})
	ti := agentOpens(t, terms, "s1", true)
	a := attach(t, s, "s1", AgentID(ti.ID))
	if err := s.CloseAll(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Input([]byte("mine")); !herr.Has(err, ReasonShutdown) {
		t.Fatalf("typing after CloseAll: %v, want %s", err, ReasonShutdown)
	}
	if _, err := s.Attach("s1", AgentID(ti.ID), 0); !herr.Has(err, ReasonShutdown) {
		t.Fatalf("attach after CloseAll: %v, want %s", err, ReasonShutdown)
	}
	if err := terms.Commands("agent", ti.ID); err != nil || a.Control() != ControlAgent {
		t.Fatalf("the agent lost its terminal: %v, control %q", err, a.Control())
	}
	if err := terms.CloseOwner(ctx, "agent"); err != nil || echo.Running() != 0 {
		t.Fatalf("the agent's end: %v, %d programs run; want none", err, echo.Running())
	}
}

// A takeover that races CloseAll, or the watcher's own leaving, is never half
// done: the terminal is the person's and closed by CloseAll, or it is still the
// agent's and ends with the agent.
func TestATakeoverRacingCloseAllLeavesNoProgram(t *testing.T) {
	ctx := context.Background()
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	for _, leaves := range []bool{false, true} {
		for range 200 {
			s, terms, echo, _ := rig(t, Options{})
			ti := agentOpens(t, terms, "s1", true)
			a := attach(t, s, "s1", AgentID(ti.ID))
			start, typed, left := make(chan struct{}), make(chan error, 1), make(chan struct{})
			wg.Go(func() {
				<-start
				typed <- a.Input([]byte("mine"))
			})
			wg.Go(func() {
				defer close(left)
				<-start
				if leaves {
					a.Release()
				}
			})
			close(start)
			if leaves {
				<-left
			}
			err := s.CloseAll(ctx)
			if terr := <-typed; err != nil || terr != nil && !herr.Has(terr, ReasonShutdown) && !herr.Has(terr, ReasonClosed) && !herr.Has(terr, ReasonSuperseded) {
				t.Fatalf("leaves %v: CloseAll: %v; typing: %v", leaves, err, terr)
			}
			<-left
			if err := terms.CloseOwner(ctx, "agent"); err != nil || echo.Running() != 0 {
				t.Fatalf("leaves %v: the agent's end: %v, %d programs run; want none", leaves, err, echo.Running())
			}
		}
	}
}
