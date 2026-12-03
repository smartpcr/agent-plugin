package plan

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func newController(t *testing.T) (*Controller, session.Session) {
	t.Helper()
	c, _, live := newControllerOn(t)
	return c, live
}

// newControllerOn is newController with its session service and root.
func newControllerOn(t *testing.T) (*Controller, *liveSessions, session.Session) {
	t.Helper()
	ctx := context.Background()
	h, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	scope.NewTable(root)
	ss := session.NewService(root, h, session.Config{})
	c, err := New(views.New(), ss)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ss.Create(ctx, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	live, _ := ss.Get(s.ID())
	return c, &liveSessions{root: root, ss: ss}, live
}

type liveSessions struct {
	root *cordis.Context
	ss   session.Service
}

// open is a new live session.
func (l *liveSessions) open(t *testing.T) session.Session {
	t.Helper()
	s, err := l.ss.Create(context.Background(), nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	live, _ := l.ss.Get(s.ID())
	return live
}

// modes is the plan/mode records of s, in order.
func modes(t *testing.T, s session.Session) []Mode {
	t.Helper()
	evs, err := s.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []Mode
	for _, e := range evs {
		if e.Type() == ModeType() {
			m, err := modeType.As(e)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
	}
	return out
}

// TestPlanModeIsAppendedAtOnce: a selection is appended when it is made,
// with no turn open and inside an open turn (before the turn ends); a
// selection that changes nothing appends nothing; the fold remembers that
// plan mode was ever on; a review only leaves and names its call.
//
//dsh:test DH-T-JOBS-26
func TestPlanModeIsAppendedAtOnce(t *testing.T) {
	ctx := context.Background()
	c, s := newController(t)
	st, err := c.Set(ctx, s.ID(), Mode{Active: true, By: ByCommand})
	if err != nil || !st.Active || !st.EverActive || st.By != ByCommand {
		t.Fatalf("on with no turn = %+v, %v", st, err)
	}
	if got := modes(t, s); len(got) != 1 || !got[0].Active {
		t.Fatalf("logged %+v, want one plan/mode{active}", got)
	}
	if _, err := c.Set(ctx, s.ID(), Mode{Active: true, By: ByUI}); err != nil {
		t.Fatal(err)
	}
	if got := modes(t, s); len(got) != 1 {
		t.Fatalf("a selection that changes nothing appended: %+v", got)
	}

	in, err := agent.OpenInbox(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "p1", Source: agent.SourceUser, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := in.ClaimTurn(ctx, 1); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	st, err = c.Set(ctx, s.ID(), Mode{By: ByReview, Call: "call_1"})
	if err != nil || st.Active || !st.EverActive || st.By != ByReview {
		t.Fatalf("off inside a turn = %+v, %v", st, err)
	}
	if got := modes(t, s); len(got) != 2 || got[1] != (Mode{By: ByReview, Call: "call_1"}) {
		t.Fatalf("logged %+v, want the review's exit appended in the open turn", got)
	}
	if st, err := c.State(ctx, s.ID()); err != nil || st.Active || !st.EverActive {
		t.Fatalf("fold = %+v, %v", st, err)
	}

	for _, bad := range []Mode{{Active: true, By: "model"}, {Active: true, By: ByReview, Call: "c"},
		{By: ByReview}, {Active: true, By: ByCommand, Call: "c"}} {
		if _, err := c.Set(ctx, s.ID(), bad); !herr.Has(err, CodeInvalid) {
			t.Fatalf("set %+v = %v, want %s", bad, err, CodeInvalid)
		}
	}
}

// TestPlanFoldIsStrict: a malformed plan/mode record corrupts the fold,
// which then refuses reads and selections.
//
//dsh:test DH-T-JOBS-26
func TestPlanFoldIsStrict(t *testing.T) {
	ctx := context.Background()
	c, s := newController(t)
	d, err := modeType.Draft(Mode{Active: true, By: "model"})
	if err == nil {
		_, err = s.Append(ctx, d)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.State(ctx, s.ID()); !herr.Has(err, CodeStateCorrupt) {
		t.Fatalf("state = %v, want %s", err, CodeStateCorrupt)
	}
	if _, err := c.Set(ctx, s.ID(), Mode{By: ByCommand}); !herr.Has(err, CodeStateCorrupt) {
		t.Fatalf("set = %v, want %s", err, CodeStateCorrupt)
	}
	if _, err := c.State(ctx, "missing"); !herr.Has(err, CodeNoSession) {
		t.Fatalf("state of a missing session = %v", err)
	}
}

// TestOnChangedFollowsEachChangeUntilStopped: a subscriber is told each
// appended change, after OnChange, and nothing once it stops.
//
//dsh:test DH-T-JOBS-24
func TestOnChangedFollowsEachChangeUntilStopped(t *testing.T) {
	ctx := context.Background()
	c, s := newController(t)
	var told []string
	c.OnChange = func(_ session.ID, st State) { told = append(told, "hook") }
	stop := c.OnChanged(func(id session.ID, st State) {
		if id != s.ID() {
			t.Errorf("told session %s, want %s", id, s.ID())
		}
		if st.Active {
			told = append(told, "on")
		} else {
			told = append(told, "off")
		}
	})
	if _, err := c.Set(ctx, s.ID(), Mode{Active: true, By: ByCommand}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Set(ctx, s.ID(), Mode{Active: true, By: ByUI}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Set(ctx, s.ID(), Mode{By: ByCommand}); err != nil {
		t.Fatal(err)
	}
	stop()
	if _, err := c.Set(ctx, s.ID(), Mode{Active: true, By: ByCommand}); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(told, ","), "hook,on,hook,off,hook"; got != want {
		t.Fatalf("told %s, want %s", got, want)
	}
}
