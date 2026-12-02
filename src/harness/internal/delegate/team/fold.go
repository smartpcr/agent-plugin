package team

import (
	"context"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// BoardKey is the key of the board fold.
const BoardKey = "teamBoard"

// State is the teamBoard fold of a root's log: the mode and the latest
// revision of every task, in creation order. Records a fork inherited (below
// the header's InheritedCount) are ignored, so a fork starts an empty board.
type State struct {
	Inherited event.Seq `json:"inherited,omitempty"`
	On        bool      `json:"on,omitempty"`
	Tasks     []Task    `json:"tasks,omitempty"`
	// Requested is whether the root has recorded a model request; ReadBoard
	// sets it (SetMode's confirmation), the stored fold does not.
	Requested bool `json:"-"`
}

// Task is the latest revision of id.
func (s State) Task(id string) (Task, bool) {
	i := slices.IndexFunc(s.Tasks, func(t Task) bool { return t.ID == id })
	if i < 0 {
		return Task{}, false
	}
	return s.Tasks[i], true
}

// put replaces t's task with t, or appends a new one.
func (s *State) put(t Task) {
	s.Tasks = slices.Clone(s.Tasks)
	if i := slices.IndexFunc(s.Tasks, func(o Task) bool { return o.ID == t.ID }); i >= 0 {
		s.Tasks[i] = t
		return
	}
	s.Tasks = append(s.Tasks, t)
}

// live is the number of tasks not deleted.
func (s State) live() int {
	n := 0
	for _, t := range s.Tasks {
		if !t.Deleted {
			n++
		}
	}
	return n
}

// ready is whether every blocker of t is completed (a deleted blocker no
// longer blocks).
func (s State) ready(t Task) bool {
	for _, id := range t.BlockedBy {
		if b, ok := s.Task(id); ok && !b.Deleted && b.Status != StatusCompleted {
			return false
		}
	}
	return true
}

// checkDeps refuses blockers of id that are unknown, deleted, id itself, or
// that close a cycle through id.
func (s State) checkDeps(id string, blockers []string) error {
	for _, d := range blockers {
		t, ok := s.Task(d)
		switch {
		case d == id:
			return refuse(CodeCycle, id, 0, "task %q cannot block itself", id)
		case !ok || t.Deleted:
			return refuse(CodeInvalid, id, 0, "no blocker task %q", d)
		case s.reaches(d, id, map[string]bool{}):
			return refuse(CodeCycle, id, 0, "task %q is blocked by %q already; the dependency would close a cycle", d, id)
		}
	}
	return nil
}

// reaches is whether from is (transitively) blocked by to.
func (s State) reaches(from, to string, seen map[string]bool) bool {
	if seen[from] {
		return false
	}
	seen[from] = true
	t, _ := s.Task(from)
	for _, d := range t.BlockedBy {
		if d == to || s.reaches(d, to, seen) {
			return true
		}
	}
	return false
}

func (s State) view(t Task, ms []subagent.Member) View {
	v := View{Task: t, Ready: s.ready(t)}
	if t.Owner != "" {
		v.OwnerName = string(t.Owner)
		if i := slices.IndexFunc(ms, func(m subagent.Member) bool { return m.Session == t.Owner }); i >= 0 {
			v.OwnerName = ms[i].Name
		}
	}
	return v
}

func applyBoard(s State, ev event.Event) (State, bool) {
	if ev.Seq() < s.Inherited {
		return s, false
	}
	switch ev.Type() {
	case ModeType.Name():
		m, err := ModeType.As(ev)
		if err != nil {
			return s, false
		}
		s.On = m.On
		return s, true
	case TaskType.Name():
		t, err := TaskType.As(ev)
		if err != nil {
			return s, false
		}
		if old, ok := s.Task(t.ID); ok && old.Revision >= t.Revision {
			return s, false
		}
		s.put(t)
		return s, true
	}
	return s, false
}

// BoardView is the teamBoard fold (session-views registration, DH-D-VIEW-1).
func BoardView() views.Definition[State] {
	return views.Definition[State]{
		Key: BoardKey, Version: 1, Stored: true, Types: []string{ModeType.Name(), TaskType.Name()},
		Init:  func(h session.Header) State { return State{Inherited: event.Seq(h.InheritedCount)} },
		Apply: applyBoard,
	}
}

// ReadBoard folds the whole log of s and notes whether it holds a model
// request.
func ReadBoard(ctx context.Context, s session.ReadSession) (State, error) {
	def := BoardView()
	st := def.Init(s.Header())
	const page = 256
	for from, n := session.Offset(0), s.Len(); from < n; from += page {
		evs, err := s.Read(ctx, from, page)
		if err != nil {
			return st, err
		}
		for _, ev := range evs {
			if ev.Type() == event.RequestHeader.Name() {
				st.Requested = true
			}
			st, _ = def.Apply(st, ev)
		}
	}
	return st, nil
}
