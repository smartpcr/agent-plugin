package scheduletools_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	scheduletools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// process is one process on a home: its sessions, fold registry, schedule
// store and change notices.
type process struct {
	root     *cordis.Context
	home     *sqlite.Store
	sessions session.Service
	store    *schedule.Store
	notices  *scheduletools.Notices
}

func newProcess(t *testing.T, path string) *process {
	t.Helper()
	ctx := context.Background()
	h, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	scope.NewTable(root)
	p := &process{root: root, home: h, sessions: session.NewService(root, h, session.Config{})}
	if p.store, err = schedule.Open(ctx, h, schedule.DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	if p.notices, err = scheduletools.NewNotices(p.store, views.New(), p.sessions); err != nil {
		t.Fatal(err)
	}
	if err := p.notices.Mount(root); err != nil {
		t.Fatal(err)
	}
	return p
}

// step asks PreStep for a step of session id and returns the text of the
// messages listeners added.
func (p *process) step(t *testing.T, id session.ID) string {
	t.Helper()
	d, err := agent.AskPreStep(p.root, scope.Key{}, agent.PreStepRequest{Ctx: context.Background(),
		Agent: agent.Ref{Session: id, Incarnation: 1}, Turn: 1, Step: 1})
	e, ok := d.(agent.Enter)
	if err != nil || !ok {
		t.Fatalf("PreStep = %#v, %v", d, err)
	}
	if len(e.Messages) > 1 {
		t.Fatalf("%d notices in one step, want one consolidated", len(e.Messages))
	}
	var b strings.Builder
	for _, m := range e.Messages {
		for _, blk := range m.Blocks() {
			if blk.Text != nil {
				b.WriteString(blk.Text.Text)
			}
		}
	}
	return b.String()
}

// TestScheduleChangeNotice: the first step after the session's schedules
// change gets one notice naming every change, from the owner or another
// process; the next step none; and a restart, which rebuilds schedule.seen
// from the log, does not repeat it.
//
//dsh:test DH-T-JOBS-19
func TestScheduleChangeNotice(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "dsh.db")
	a := newProcess(t, path)
	h, err := a.sessions.Create(ctx, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := h.ID()
	owner := schedule.Caller{Owner: "op"}
	create := func(st *schedule.Store, title string) schedule.Schedule {
		s, err := st.Create(ctx, owner, schedule.CreateRequest{Title: title, Prompt: "p",
			Timing: schedule.Timing{Kind: schedule.KindRRule, Expr: rrule},
			Target: schedule.Target{Kind: schedule.TargetSession, Session: string(id)}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := a.step(t, id); got != "" {
		t.Fatalf("no schedules, notice %q", got)
	}
	s1, s2 := create(a.store, "first"), create(a.store, "second")
	got := a.step(t, id)
	if !strings.Contains(got, "added "+string(s1.ID)) || !strings.Contains(got, "added "+string(s2.ID)) {
		t.Fatalf("notice %q, want both additions", got)
	}
	if got := a.step(t, id); got != "" {
		t.Fatalf("a second step repeated %q", got)
	}

	b := newProcess(t, path) // another process edits the same home
	if _, err := b.store.Edit(ctx, owner, schedule.EditRequest{ID: s1.ID, Action: schedule.ActionPause}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.Edit(ctx, owner, schedule.EditRequest{ID: s2.ID, Action: schedule.ActionDelete}); err != nil {
		t.Fatal(err)
	}
	got = a.step(t, id)
	if !strings.Contains(got, "changed "+string(s1.ID)) || !strings.Contains(got, "removed "+string(s2.ID)) {
		t.Fatalf("notice %q, want the pause and the delete", got)
	}
	if err := h.Close(ctx); err != nil {
		t.Fatal(err)
	}

	c := newProcess(t, path) // the restart: a fresh fold registry over the log
	h, _, err = c.sessions.Open(ctx, nil, id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(ctx)
	if got := c.step(t, id); got != "" {
		t.Fatalf("after the restart the notice repeats: %q", got)
	}
	if _, err := c.store.Edit(ctx, owner, schedule.EditRequest{ID: s1.ID, Action: schedule.ActionResume}); err != nil {
		t.Fatal(err)
	}
	if got := c.step(t, id); !strings.Contains(got, "changed "+string(s1.ID)) {
		t.Fatalf("after the restart, an edit: %q", got)
	}
}

// TestNoticeSeesPastLongHistory: a session with more ended schedules than one
// List page still gets the notice of a schedule added after them, and of its
// edit: the fold compares every schedule, not the oldest page.
//
//dsh:test DH-T-JOBS-19
func TestNoticeSeesPastLongHistory(t *testing.T) {
	ctx := context.Background()
	p := newProcess(t, filepath.Join(t.TempDir(), "dsh.db"))
	h, err := p.sessions.Create(ctx, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(ctx)
	id := h.ID()
	owner := schedule.Caller{Owner: "op"}
	create := func(title string) schedule.Schedule {
		s, err := p.store.Create(ctx, owner, schedule.CreateRequest{Title: title, Prompt: "p",
			Timing: schedule.Timing{Kind: schedule.KindRRule, Expr: rrule},
			Target: schedule.Target{Kind: schedule.TargetSession, Session: string(id)}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for i := range 105 {
		s := create(fmt.Sprintf("old %d", i))
		if err := p.home.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE schedules SET status = 'ended', status_reason = 'completed' WHERE id = ?`, s.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	_ = p.step(t, id)
	live := create("live")
	if got := p.step(t, id); !strings.Contains(got, "added "+string(live.ID)) {
		t.Fatalf("notice %q, want the addition past 105 ended schedules", got)
	}
	if _, err := p.store.Edit(ctx, owner, schedule.EditRequest{ID: live.ID, Action: schedule.ActionPause}); err != nil {
		t.Fatal(err)
	}
	if got := p.step(t, id); !strings.Contains(got, "changed "+string(live.ID)) {
		t.Fatalf("notice %q, want the pause", got)
	}
}
