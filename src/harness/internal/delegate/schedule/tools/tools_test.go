package scheduletools_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/authority"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	scheduletools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

type memLog struct {
	mu  sync.Mutex
	evs []event.Event
}

func (l *memLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := event.Seq(len(l.evs) + 1)
	rec, err := d.Stamp(seq, int64(seq))
	if err != nil {
		return event.Receipt{}, err
	}
	l.evs = append(l.evs, event.Of(rec))
	return event.Receipt{Seq: seq}, nil
}

func (l *memLog) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.evs)), nil
}

var (
	sesA      = agent.Ref{Session: session.ID("ses_a"), Incarnation: 1}
	sesB      = agent.Ref{Session: session.ID("ses_b"), Incarnation: 1}
	delegated = agent.Ref{Session: session.ID("ses_child"), Incarnation: 1}
)

const rrule = "DTSTART:20260302T090000Z\nRRULE:FREQ=HOURLY"

// rig is the real tool service (scope, core) with the schedule tools and
// their policy over a schedule store on a temp home.
type rig struct {
	ts    tools.Service
	turns *scheduletools.Turns
	store *schedule.Store
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	h, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	st, err := schedule.Open(ctx, h, schedule.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	depth := func(r agent.Ref) (int, error) {
		if r == delegated {
			return 1, nil
		}
		return 0, nil
	}
	turns := scheduletools.NewTurns()
	set := scheduletools.New(schedule.NewService(st, nil), depth, turns)

	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	var tab scope.Table
	if err == nil {
		var g *cordis.Fiber
		g, err = root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
			tab, err = scope.TableKey.Get(c)
			return err
		})
		if err == nil {
			err = g.Wait()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	ts := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
	if _, err := ts.RegisterSet(root, set.Declarations()); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Decide(root, scheduletools.PolicyName, set.Policy); err != nil {
		t.Fatal(err)
	}
	return &rig{ts: ts, turns: turns, store: st}
}

// call runs one call of name as who; offered is false when who's step does
// not offer the tool.
func (r *rig) call(t *testing.T, who agent.Ref, name string, args any) (offered bool, res tools.Result) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.ts.Resolve(context.Background(), tools.Target{Agent: who})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	if !slices.ContainsFunc(tools.Declared(v), func(d *tools.Declaration) bool { return d.Name() == name }) {
		return false, tools.Result{}
	}
	out, err := r.ts.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: &memLog{},
		Calls: []tools.CallRequest{{ID: "c1", Name: name, Arguments: string(raw)}}})
	if err != nil {
		t.Fatal(err)
	}
	return true, out.Results[0]
}

func (r *rig) human(who agent.Ref) {
	scheduletools.Claimed(r.turns, who, agent.InboxMessage{ID: "u1", Source: agent.SourceUser})
}

func (r *rig) woken(who agent.Ref, id string) {
	scheduletools.Claimed(r.turns, who, agent.InboxMessage{ID: "w-" + id, Source: schedule.SourceSchedule, By: "schedule:" + id})
}

func (r *rig) create(t *testing.T, who agent.Ref, target string) scheduletools.CreateOut {
	t.Helper()
	_, res := r.call(t, who, scheduletools.CreateName, map[string]any{"title": "check", "prompt": "check the build",
		"rrule": rrule, "target": target})
	if res.IsError {
		t.Fatalf("create as %s: %s %s", who.Session, res.Code, res.Text)
	}
	return res.Value.(scheduletools.CreateOut)
}

// TestToolsManageOwnSession: in a human turn a session creates, lists, views
// and edits its own schedules; it cannot target, see or edit another
// session's; a delegated agent is not offered the tools.
//
//dsh:test DH-T-JOBS-19
func TestToolsManageOwnSession(t *testing.T) {
	r := newRig(t)
	r.human(sesA)
	r.human(sesB)
	mine := r.create(t, sesA, scheduletools.TargetThisSession)
	if mine.Schedule.Target != string(sesA.Session) || mine.Firing {
		t.Fatalf("create = %+v", mine)
	}

	_, res := r.call(t, sesA, scheduletools.CreateName, map[string]any{"title": "x", "prompt": "y", "rrule": rrule,
		"target": string(sesB.Session)})
	if !res.IsError || !strings.Contains(res.Text, string(authority.CodeOtherSession)) {
		t.Fatalf("A targeting B = %+v, want %s", res, authority.CodeOtherSession)
	}

	theirs := r.create(t, sesB, scheduletools.TargetThisSession)
	_, res = r.call(t, sesA, scheduletools.ListName, map[string]any{})
	list := res.Value.(scheduletools.ListOut)
	if res.IsError || len(list.Schedules) != 1 || list.Schedules[0].ID != mine.Schedule.ID {
		t.Fatalf("A's list = %+v %s", list, res.Text)
	}
	if _, res = r.call(t, sesA, scheduletools.ViewName, map[string]any{"id": theirs.Schedule.ID}); !res.IsError {
		t.Fatalf("A viewed B's schedule: %+v", res.Value)
	}
	if _, res = r.call(t, sesA, scheduletools.EditName, map[string]any{"id": theirs.Schedule.ID, "action": "pause"}); !res.IsError {
		t.Fatalf("A paused B's schedule: %+v", res.Value)
	}

	_, res = r.call(t, sesA, scheduletools.ViewName, map[string]any{"id": mine.Schedule.ID})
	view := res.Value.(scheduletools.ViewOut)
	if res.IsError || view.HostTime == "" || view.Schedule.NextAt == "" {
		t.Fatalf("view = %+v %s", view, res.Text)
	}
	_, res = r.call(t, sesA, scheduletools.EditName, map[string]any{"id": mine.Schedule.ID, "action": "pause",
		"expectedRevision": mine.Schedule.Revision})
	if res.IsError || res.Value.(scheduletools.EditOut).Schedule.Status != string(schedule.StatusPaused) {
		t.Fatalf("pause = %+v %s", res.Value, res.Text)
	}
	_, res = r.call(t, sesA, scheduletools.EditName, map[string]any{"id": mine.Schedule.ID, "action": "delete"})
	if res.IsError || !res.Value.(scheduletools.EditOut).Deleted {
		t.Fatalf("delete = %+v %s", res.Value, res.Text)
	}

	for _, name := range []string{scheduletools.CreateName, scheduletools.ListName, scheduletools.ViewName, scheduletools.EditName} {
		if offered, _ := r.call(t, delegated, name, map[string]any{}); offered {
			t.Fatalf("a delegated agent is offered %s", name)
		}
	}
}

// TestChangesOutsideHumanTurnNeedApproval: with no answerer, a change in a
// turn no person opened is refused at approval; a turn a schedule's delivery
// opened may change that schedule only; a user message makes a turn human.
//
//dsh:test DH-T-JOBS-20
func TestChangesOutsideHumanTurnNeedApproval(t *testing.T) {
	r := newRig(t)
	r.human(sesA)
	s1 := r.create(t, sesA, scheduletools.TargetThisSession).Schedule
	s2 := r.create(t, sesA, scheduletools.TargetThisSession).Schedule

	asked := func(res tools.Result) bool { return res.IsError && res.Stage == tools.StageApproval }

	r.woken(sesA, s1.ID)
	if _, res := r.call(t, sesA, scheduletools.CreateName, map[string]any{"title": "x", "prompt": "y", "rrule": rrule, "target": "this_session"}); !asked(res) {
		t.Fatalf("create in a woken turn = %+v", res)
	}
	if _, res := r.call(t, sesA, scheduletools.EditName, map[string]any{"id": s2.ID, "action": "delete"}); !asked(res) {
		t.Fatalf("deleting another schedule in s1's turn = %+v", res)
	}
	if _, res := r.call(t, sesA, scheduletools.EditName, map[string]any{"id": s1.ID, "action": "pause"}); res.IsError {
		t.Fatalf("pausing the waking schedule = %s %s", res.Code, res.Text)
	}
	if _, res := r.call(t, sesA, scheduletools.ListName, map[string]any{}); res.IsError {
		t.Fatalf("list in a woken turn = %s", res.Text)
	}

	// A user message claimed into the woken turn makes it human.
	scheduletools.Claimed(r.turns, sesA, agent.InboxMessage{ID: "w-" + s1.ID}) // unknown list: a new turn
	if _, res := r.call(t, sesA, scheduletools.EditName, map[string]any{"id": s1.ID, "action": "resume"}); !asked(res) {
		t.Fatalf("a turn opened by an unknown, non-user message = %+v", res)
	}
	r.human(sesA)
	if _, res := r.call(t, sesA, scheduletools.EditName, map[string]any{"id": s2.ID, "action": "delete"}); res.IsError {
		t.Fatalf("delete in a human turn = %s %s", res.Code, res.Text)
	}

	// An agent the tracker never saw a turn of is not human.
	if _, res := r.call(t, sesB, scheduletools.CreateName, map[string]any{"title": "x", "prompt": "y", "rrule": rrule, "target": "this_session"}); !asked(res) {
		t.Fatalf("create in an unseen turn = %+v", res)
	}
}
