package timeline

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Key is the task tree's service key, provided by x.timeline.tree.
var Key = cordis.NewServiceKey[*Service]("timeline")

// The refusals.
const (
	CodeDenied   herr.Reason = "timeline/denied"
	CodeNotFound herr.Reason = "timeline/not-found"
	CodeInvalid  herr.Reason = "timeline/invalid"
	CodeLimit    herr.Reason = "timeline/limit"
)

// fileFormat names the export file. maxTreeBytes bounds an accepted tree, below
// the largest event a session takes; maxFileBytes bounds the read of a file, so
// every accepted tree can be exported and imported.
const (
	fileFormat   = "dsh-timeline/1"
	maxTreeBytes = session.DefaultMaxEventBytes - 64<<10
	maxFileBytes = session.DefaultMaxEventBytes
)

// NoticeSource is the inbox source of a person's edit told to the agent.
const NoticeSource = "timeline"

// Service reads and writes the task trees of sessions. A write is one append of
// the session's log and is durable before it returns.
type Service struct {
	reg    *views.Registry
	fold   views.Handle[State]
	cfg    Config
	agents func() agent.Registry
	// mu holds one read of the fold and the write decided on it together, and
	// guards reminders.
	mu        sync.Mutex
	reminders map[session.ID]reminder
}

// reminder is a session's steps since its last tree write or reminder, and the
// inbox id of that reminder, "" for none.
type reminder struct {
	steps  int
	queued string
}

// New is the service over reg. agents, which may be nil, finds the agent an edit
// is told to.
func New(reg *views.Registry, cfg Config, agents func() agent.Registry) (*Service, error) {
	cfg, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}
	h, err := views.Ensure(reg, Fold())
	if err != nil {
		return nil, err
	}
	return &Service{reg: reg, fold: h, cfg: cfg, agents: agents, reminders: map[session.ID]reminder{}}, nil
}

// TreeView is one tree as shown: its share done, whole and by task.
type TreeView struct {
	Tree
	Origin   Origin             `json:"origin"`
	Progress float64            `json:"progress"`
	Shares   map[string]float64 `json:"shares"`
}

// View is a session's trees, the selected one and the discussions.
type View struct {
	Trees       []TreeView   `json:"trees"`
	Selected    TreeID       `json:"selected,omitempty"`
	Discussions []Discussion `json:"discussions,omitempty"`
}

// Tree is the tree id, or the selected one when id is "".
func (v View) Tree(id TreeID) (TreeView, bool) {
	if id == "" {
		id = v.Selected
	}
	for _, t := range v.Trees {
		if t.ID == id {
			return t, true
		}
	}
	return TreeView{}, false
}

func (s *Service) state(ctx context.Context, rs session.ReadSession) (State, event.Seq, error) {
	snap, err := s.reg.Read(ctx, rs, FoldKey)
	if err != nil {
		return State{}, 0, err
	}
	st, err := s.fold.Get(snap)
	return st, snap.AsOf, err
}

// View is rs's trees and the log position they reflect.
func (s *Service) View(ctx context.Context, rs session.ReadSession) (View, event.Seq, error) {
	st, at, err := s.state(ctx, rs)
	if err != nil {
		return View{}, 0, err
	}
	v := View{Trees: make([]TreeView, 0, len(st.Trees)), Selected: st.Selected, Discussions: st.Discussions}
	for _, e := range st.Trees {
		p, by := e.Tree.Progress()
		v.Trees = append(v.Trees, TreeView{Tree: e.Tree, Origin: e.Origin, Progress: p, Shares: by})
	}
	return v, at, nil
}

// EditKind is what a person's edit does.
type EditKind string

// The edits.
const (
	EditDiscuss  EditKind = "discuss"
	EditPriority EditKind = "priority"
	EditPause    EditKind = "pause"
	EditContinue EditKind = "continue"
	EditSelect   EditKind = "select"
	EditRemove   EditKind = "remove"
)

// Edit is one edit of a tree by a person. Tree "" is the selected one.
type Edit struct {
	Kind     EditKind `json:"kind"`
	Tree     TreeID   `json:"tree,omitempty"`
	Task     string   `json:"task,omitempty"`
	Text     string   `json:"text,omitempty"`
	Priority Priority `json:"priority,omitempty"`
}

// Edit applies e for by, who must be the owner. A pause, a continue and a change
// into or out of the top priority are told to the session's agent once, in the
// group of the event; the agent reads any other edit with timeline_pull.
func (s *Service) Edit(ctx context.Context, sess session.Session, by access.Principal, e Edit) error {
	if !by.IsOwner() {
		return herr.New(CodeDenied, "timeline: only the owner edits a task tree")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, _, err := s.state(ctx, sess)
	if err != nil {
		return err
	}
	if e.Tree == "" {
		e.Tree = st.Selected
	}
	i := st.tree(e.Tree)
	if i < 0 {
		return herr.Newf(CodeNotFound, "timeline: the session has no tree %q", e.Tree)
	}
	t := st.Trees[i].Tree
	k := t.task(e.Task)
	if k < 0 && (e.Task != "" || e.Kind == EditPriority) {
		return herr.Newf(CodeNotFound, "timeline: tree %q has no task %q", e.Tree, e.Task)
	}
	where := fmt.Sprintf("tree %q", t.Title)
	if k >= 0 {
		where = fmt.Sprintf("task %q (%s)", t.Tasks[k].ID, t.Tasks[k].Title)
	}
	var d event.Draft
	var notice string
	switch e.Kind {
	case EditSelect:
		d, err = SelectType.Draft(TreeRef{Tree: e.Tree})
	case EditRemove:
		d, err = RemoveType.Draft(TreeRef{Tree: e.Tree})
	case EditPriority:
		old := t.Tasks[k].Priority
		if old == e.Priority {
			return nil
		}
		if e.Priority == Top {
			notice = "The person gave top priority to " + where + ". Work on it next."
		} else if old == Top {
			notice = "The person took the top priority from " + where + "."
		}
		d, err = PriorityType.Draft(PriorityPayload{Tree: e.Tree, Task: e.Task, Priority: e.Priority, By: by.Kind})
	case EditDiscuss, EditPause, EditContinue:
		if len(st.Discussions) >= s.cfg.MaxDiscussions {
			return herr.Newf(CodeLimit, "timeline: the session holds %d comments, the most allowed", len(st.Discussions))
		}
		if e.Kind != EditDiscuss {
			notice = fmt.Sprintf("The person asks you to %s %s. Read the request with %s.", e.Kind, where, PullTool)
		}
		d, err = AnnotationType.Draft(AnnotationPayload{ID: "note-" + rand.Text(), Tree: e.Tree, Task: e.Task, Kind: NoteKind(e.Kind), Text: e.Text, By: by.Kind})
	default:
		return herr.Newf(CodeInvalid, "timeline: edit %q is unknown", e.Kind)
	}
	if err != nil {
		return herr.Wrap(CodeInvalid, err, "timeline: the edit is refused")
	}
	return s.append(ctx, sess, notice, d)
}

// append commits d, with notice to the session's agent when it has one.
func (s *Service) append(ctx context.Context, sess session.Session, notice string, d event.Draft) error {
	if notice != "" {
		if in := s.inbox(sess.ID()); in != nil {
			_, err := in.SendWith(ctx, agent.ListNextStep, agent.InboxMessage{Source: NoticeSource, Text: notice}, d)
			return err
		}
	}
	if _, err := sess.Append(ctx, d); err != nil {
		return err
	}
	_, err := sess.Flush(ctx)
	return err
}

func (s *Service) inbox(id session.ID) *agent.Inbox {
	if s.agents == nil {
		return nil
	}
	r := s.agents()
	if r == nil {
		return nil
	}
	a, ok := r.Get(id)
	if !ok {
		return nil
	}
	in, _ := agent.InboxOf(a)
	return in
}

// Write replaces or adds t as the model's. The weight of a task that gives none
// is 1, and the priorities stay the person's: t's are ignored.
func (s *Service) Write(ctx context.Context, sess session.Session, callID string, t Tree) (View, error) {
	return s.write(ctx, sess, callID, func(st State) (Tree, error) {
		t.Tasks = slices.Clone(t.Tasks)
		old := map[string]Priority{}
		if i := st.tree(t.ID); i >= 0 {
			for _, k := range st.Trees[i].Tree.Tasks {
				old[k.ID] = k.Priority
			}
		}
		for i := range t.Tasks {
			if t.Tasks[i].Weight == 0 {
				t.Tasks[i].Weight = 1
			}
			t.Tasks[i].Priority = old[t.Tasks[i].ID]
		}
		return t, nil
	})
}

// TaskChange changes the named fields of one task.
type TaskChange struct {
	ID     string  `json:"id"`
	Status Status  `json:"status,omitempty"`
	Weight int     `json:"weight,omitempty"`
	Note   *string `json:"note,omitempty"`
}

// Update changes tasks of tree id ("" is the selected one) as the model.
func (s *Service) Update(ctx context.Context, sess session.Session, callID string, id TreeID, changes []TaskChange) (View, error) {
	return s.write(ctx, sess, callID, func(st State) (Tree, error) {
		if id == "" {
			id = st.Selected
		}
		i := st.tree(id)
		if i < 0 {
			return Tree{}, herr.Newf(CodeNotFound, "timeline: the session has no tree %q", id)
		}
		t := st.Trees[i].Tree
		t.Tasks = slices.Clone(t.Tasks)
		for _, c := range changes {
			k := t.task(c.ID)
			if k < 0 {
				return Tree{}, herr.Newf(CodeNotFound, "timeline: tree %q has no task %q", id, c.ID)
			}
			if c.Status != "" {
				t.Tasks[k].Status = c.Status
			}
			if c.Weight != 0 {
				t.Tasks[k].Weight = c.Weight
			}
			if c.Note != nil {
				t.Tasks[k].Note = *c.Note
			}
		}
		return t, nil
	})
}

func (s *Service) write(ctx context.Context, sess session.Session, callID string, next func(State) (Tree, error)) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, _, err := s.state(ctx, sess)
	if err != nil {
		return View{}, err
	}
	t, err := next(st)
	if err == nil {
		err = s.fits(st, t)
	}
	if err != nil {
		return View{}, err
	}
	if err := s.put(ctx, sess, TreePayload{Tree: t, Origin: OriginModel, CallID: callID}); err != nil {
		return View{}, err
	}
	v, _, err := s.View(ctx, sess)
	return v, err
}

// fits refuses a tree that is malformed or beyond the configured limits.
func (s *Service) fits(st State, t Tree) error {
	if err := t.Validate(); err != nil {
		return herr.Wrap(CodeInvalid, err, "timeline: the tree is refused")
	}
	if len(t.Tasks) > s.cfg.MaxTasks {
		return herr.Newf(CodeLimit, "timeline: the tree has %d tasks, above %d", len(t.Tasks), s.cfg.MaxTasks)
	}
	if n, err := size(t); err != nil || n > maxTreeBytes {
		return errors.Join(err, herr.Newf(CodeLimit, "timeline: the tree is %d bytes, above %d", n, maxTreeBytes))
	}
	if st.tree(t.ID) < 0 && len(st.Trees) >= s.cfg.MaxTrees {
		return herr.Newf(CodeLimit, "timeline: the session holds %d trees, the most allowed", len(st.Trees))
	}
	return nil
}

// size is t's size in a log or a file, each task counted with the longest
// priority a person may still give it.
func size(t Tree) (int, error) {
	t.Tasks = slices.Clone(t.Tasks)
	for i := range t.Tasks {
		t.Tasks[i].Priority = High
	}
	b, err := json.Marshal(t)
	return len(b), err
}

// put commits a tree, starts the reminder's count again and takes back a
// reminder the model has not read. The caller holds s.mu. It does this here, not
// in a session.Committed listener: those run later than the next step may start.
func (s *Service) put(ctx context.Context, sess session.Session, p TreePayload) error {
	d, err := TreeType.Draft(p)
	if err != nil {
		return err
	}
	if _, err := sess.Append(ctx, d); err != nil {
		return err
	}
	if _, err := sess.Flush(ctx); err != nil {
		return err
	}
	queued := s.reminders[sess.ID()].queued
	delete(s.reminders, sess.ID())
	if in := s.inbox(sess.ID()); in != nil && queued != "" {
		if err := in.Withdraw(ctx, queued); !errors.Is(err, agent.ErrNotQueued) {
			return err
		}
	}
	return nil
}

// Pull gives the model the annotations it has not seen and records that it has.
func (s *Service) Pull(ctx context.Context, sess session.Session) ([]Discussion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, _, err := s.state(ctx, sess)
	if err != nil {
		return nil, err
	}
	out := st.Undelivered()
	if len(out) == 0 {
		return nil, nil
	}
	ids := make([]string, len(out))
	for i, d := range out {
		ids[i] = d.ID
	}
	d, err := DeliveryType.Draft(DeliveryPayload{Annotations: ids})
	if err != nil {
		return nil, err
	}
	_, err = sess.Append(ctx, d)
	return out, err
}

// Reply is the model's answer to annotation id.
func (s *Service) Reply(ctx context.Context, sess session.Session, callID, id, text string) error {
	st, _, err := s.state(ctx, sess)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(st.Discussions, func(d Discussion) bool { return d.ID == id }) {
		return herr.Newf(CodeNotFound, "timeline: there is no comment %q", id)
	}
	d, err := ReplyType.Draft(ReplyPayload{Annotation: id, Text: text, CallID: callID})
	if err != nil {
		return herr.Wrap(CodeInvalid, err, "timeline: the reply is refused")
	}
	_, err = sess.Append(ctx, d)
	return err
}

type file struct {
	Format string `json:"format"`
	Tree   Tree   `json:"tree"`
}

// Export writes tree id ("" is the selected one) to w as a file Import reads.
// It holds the tree alone: no discussion and nothing else of the session.
func (s *Service) Export(ctx context.Context, rs session.ReadSession, id TreeID, w io.Writer) error {
	v, _, err := s.View(ctx, rs)
	if err != nil {
		return err
	}
	t, ok := v.Tree(id)
	if !ok {
		return herr.Newf(CodeNotFound, "timeline: the session has no tree %q", id)
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(file{Format: fileFormat, Tree: t.Tree})
}

// ImportOptions say how an import meets a tree the session already has.
type ImportOptions struct {
	// Copy imports the tree under a new id. Without it, a file whose tree the
	// session has selects that tree and changes nothing in it.
	Copy bool
}

// Import adds the tree of the file r to sess and selects it.
func (s *Service) Import(ctx context.Context, sess session.Session, r io.Reader, o ImportOptions) (TreeID, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxFileBytes {
		return "", herr.Newf(CodeLimit, "timeline: the file is above %d bytes", maxFileBytes)
	}
	var f file
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return "", herr.Wrap(CodeInvalid, err, "timeline: the file is not a task tree")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", herr.New(CodeInvalid, "timeline: the file holds more than a task tree")
	}
	if f.Format != fileFormat {
		return "", herr.Newf(CodeInvalid, "timeline: the file's format is %q, want %q", f.Format, fileFormat)
	}
	origin := OriginImport
	if o.Copy {
		f.Tree.ID, origin = TreeID("tree-"+rand.Text()), OriginCopy
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, _, err := s.state(ctx, sess)
	if err != nil {
		return "", err
	}
	if st.tree(f.Tree.ID) >= 0 {
		if st.Selected == f.Tree.ID {
			return f.Tree.ID, nil
		}
		d, err := SelectType.Draft(TreeRef{Tree: f.Tree.ID})
		if err != nil {
			return "", err
		}
		return f.Tree.ID, s.append(ctx, sess, "", d)
	}
	if err := s.fits(st, f.Tree); err != nil {
		return "", err
	}
	return f.Tree.ID, s.put(ctx, sess, TreePayload{Tree: f.Tree, Origin: origin})
}
