package scheduletools

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// SeenKey is the key of the schedule.seen fold.
const SeenKey = "schedule.seen"

// Seen is schedule/seen and the fold's state: the revision of each schedule
// of the session (created by it or targeting it) its model was last shown.
type Seen struct {
	Revisions map[string]int64 `json:"revisions,omitempty"`
}

// SeenType is the log-only event that records what the model was shown.
var SeenType = event.MustDefine(event.Default(), event.Spec[Seen]{Name: "schedule/seen", Version: 1})

// SeenView is the schedule.seen fold: the last schedule/seen wins, so it
// survives a restart with the session log.
func SeenView() views.Definition[Seen] {
	return views.Definition[Seen]{
		Key: SeenKey, Version: 1, Stored: true,
		Types: []string{SeenType.Name()},
		Init:  func(session.Header) Seen { return Seen{} },
		Apply: func(s Seen, ev event.Event) (Seen, bool) {
			p, err := SeenType.As(ev)
			if err != nil {
				return s, false
			}
			return p, true
		},
	}
}

// Sessions finds a live session; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Notices is the change notice of DH-D-JOBS-6: before a step it compares the
// session's schedules with schedule.seen and, when any was added, edited
// (by its owner, the model, or another process) or removed, records what it
// shows and adds one consolidated notice to the step's batch.
type Notices struct {
	store    *schedule.Store
	reg      *views.Registry
	h        views.Handle[Seen]
	sessions Sessions
}

// NewNotices registers the schedule.seen fold on reg.
func NewNotices(store *schedule.Store, reg *views.Registry, sessions Sessions) (*Notices, error) {
	h, err := views.Ensure(reg, SeenView())
	if err != nil {
		return nil, err
	}
	return &Notices{store: store, reg: reg, h: h, sessions: sessions}, nil
}

// Mount registers the PreStep listener as an effect of ctx.
func (n *Notices) Mount(ctx *cordis.Context) error {
	_, err := agent.PreStep.On(ctx, n.preStep)
	return err
}

func (n *Notices) preStep(_ *cordis.Context, req agent.PreStepRequest, next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	d, err := next(req)
	e, ok := d.(agent.Enter)
	if err != nil || !ok {
		return d, err
	}
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	text, err := n.Notice(ctx, req.Agent.Session)
	if err != nil {
		// Not shown, not recorded: the next step tries again.
		slog.Warn("schedule: change notice", "session", req.Agent.Session, "err", err)
		return e, nil
	}
	if text == "" {
		return e, nil
	}
	m, err := vocab.NewMessage(vocab.RoleUser, vocab.TextBlock(text))
	if err != nil {
		return e, nil
	}
	e.Messages = append(slices.Clone(e.Messages), m)
	return e, nil
}

// Notice is the change notice for live session id, "" when its schedules are
// as its model last saw them. A notice is recorded (schedule/seen) before it
// is returned, so it is given once.
func (n *Notices) Notice(ctx context.Context, id session.ID) (string, error) {
	sess, ok := n.sessions.Get(id)
	if !ok {
		return "", nil
	}
	list, err := n.store.List(ctx, schedule.Caller{Session: string(id)}, schedule.Query{Limit: 100})
	if err != nil {
		return "", err
	}
	snap, err := n.reg.Read(ctx, sess, SeenKey)
	if err != nil {
		return "", err
	}
	seen, err := n.h.Get(snap)
	if err != nil {
		return "", err
	}
	now := map[string]int64{}
	var lines []string
	for _, s := range list {
		now[string(s.ID)] = s.Revision
		rev, was := seen.Revisions[string(s.ID)]
		switch {
		case !was:
			lines = append(lines, fmt.Sprintf("- added %s %q (%s)", s.ID, s.Title, s.Status))
		case rev != s.Revision:
			lines = append(lines, fmt.Sprintf("- changed %s %q (now %s)", s.ID, s.Title, s.Status))
		}
	}
	for _, sid := range slices.Sorted(maps.Keys(seen.Revisions)) {
		if _, ok := now[sid]; !ok {
			lines = append(lines, "- removed "+sid)
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	d, err := SeenType.Draft(Seen{Revisions: now})
	if err == nil {
		_, err = sess.Append(ctx, d)
	}
	if err != nil {
		return "", err
	}
	return "<system-reminder>The schedules of this session changed since you last saw them:\n" +
		strings.Join(lines, "\n") + "\nUse schedule_list or schedule_view for details.</system-reminder>", nil
}
