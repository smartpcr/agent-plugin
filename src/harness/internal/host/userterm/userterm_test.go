package userterm

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm/usertermtest"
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
	echo := &usertermtest.Echo{}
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
	a, release, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Input("s1", "t1", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if got := readUntil(t, a, "hello"); got != "hello" {
		t.Fatalf("output %q", got)
	}
	release()
	if s.List("s1")[0].Holds != 0 {
		t.Fatal("the hold outlived its release")
	}
	b, release2, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release2()
	if !strings.Contains(string(b.Snapshot.Bytes), "hello") {
		t.Fatalf("snapshot %q lacks the earlier output", b.Snapshot.Bytes)
	}
	if err := s.Input("s1", "t1", []byte(" again")); err != nil {
		t.Fatal(err)
	}
	if got := readUntil(t, b, " again"); got != " again" {
		t.Fatalf("output after the snapshot %q", got)
	}
	if _, _, err := s.Attach("s2", "t1", 0); !herr.Has(err, ReasonNotFound) {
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

func TestReclaimRunsOnlyWhileUnheldAndQuiet(t *testing.T) {
	s, terms, echo, c := rig(t, Options{Reclaim: 2 * time.Hour})
	ctx := context.Background()
	create(t, s, "s1", "t1")
	_, release, err := s.Attach("s1", "t1", 0)
	if err != nil {
		t.Fatal(err)
	}
	c.Add(3 * time.Hour)
	if got, err := s.Reclaim(ctx); err != nil || len(got) != 0 {
		t.Fatalf("held: reclaimed %v, %v", got, err)
	}
	release() // the clock starts now
	c.Add(time.Hour)
	if err := s.Input("s1", "t1", []byte("busy")); err != nil {
		t.Fatal(err)
	}
	waitSeq(t, terms, "s1")
	c.Add(time.Hour + 59*time.Minute) // 2h59 after release, but output the clock had not seen
	if got, _ := s.Reclaim(ctx); len(got) != 0 {
		t.Fatalf("unknown activity: reclaimed %v", got)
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

// waitSeq waits until the session's terminal has numbered output.
func waitSeq(t *testing.T, terms *terminal.Service, session string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if l := terms.List(owner(session)); len(l) == 1 && l[0].Seq > 0 {
			return
		}
	}
	t.Fatal("no output was numbered")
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
