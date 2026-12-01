package surface

import (
	"context"
	"encoding/json"
	"iter"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// Row is one node of a projected history as a Table holds it: its structure,
// and Msg, the content a typed rewrite gave it; an empty Msg is the content of
// the node's own event, which is read back when needed.
type Row struct {
	// Ord orders the rows: a node appended takes its seq, a replacement the
	// Ord of the first node it replaces.
	Ord  event.Seq
	Seq  event.Seq
	Rev  int
	Type string
	Role vocab.Role
	Call string
	Msg  string
}

// Message is the row's content: its rewritten content, or that of rec, the
// row's own event.
func (r Row) Message(rec event.Record) (vocab.Message, error) {
	var m vocab.Message
	if r.Msg != "" {
		if err := json.Unmarshal([]byte(r.Msg), &m); err != nil {
			return vocab.Message{}, errorf(event.CodeInvalidSurface, "decoding the rewritten node %d: %v", r.Seq, err)
		}
		return m, nil
	}
	if rec.Seq != r.Seq || rec.Type != r.Type {
		return vocab.Message{}, errorf(CodeBrokenStore, "node %d of type %q read back seq %d of type %q", r.Seq, r.Type, rec.Seq, rec.Type)
	}
	m, _, err := surfaceMessage(rec)
	return m, err
}

// Table holds a projected history outside the heap.
type Table interface {
	// Get is the row from seq.
	Get(ctx context.Context, seq event.Seq) (Row, bool, error)
	// Rows is up to limit rows with Ord at least from, in Ord order.
	Rows(ctx context.Context, from event.Seq, limit int) ([]Row, error)
	// Put inserts r, or replaces the row with its Ord.
	Put(ctx context.Context, r Row) error
	// Delete removes the rows with Ord from from to to, inclusive.
	Delete(ctx context.Context, from, to event.Seq) error
	// Stage holds msg, a typed rewrite's new content for the row from seq,
	// apart from the rows until Commit or Discard; it reports false, holding
	// nothing, when content for seq is held already.
	Stage(ctx context.Context, seq event.Seq, msg string) (bool, error)
	// Commit gives each row with staged content that content and its next
	// revision, and empties the stage.
	Commit(ctx context.Context) error
	// Discard empties the stage.
	Discard(ctx context.Context) error
}

// projectPage is the rows a Projector reads, and the events it reads back, at
// a time.
const projectPage = 256

// Projector folds the model history of a committed log into a Table, so a
// reader holds one page of nodes and messages whatever the history's size
// (DH-T-VIEW-19). Its history is the State's: the same appends, replacements,
// revisions and typed rewrites. It folds history only: the brackets, headers
// and tool updates the session judged when it committed the log are not judged
// again. After an error it must not be used.
type Projector struct {
	ctx  context.Context
	reg  *event.Registry
	t    Table
	read ReadSeqsFunc
	len  event.Seq
	n    int
}

// NewProjector is a projector into t, empty, that reads nodes' events back
// through read. A nil reg is the default registry.
func NewProjector(ctx context.Context, reg *event.Registry, t Table, read ReadSeqsFunc) *Projector {
	if reg == nil {
		reg = event.Default()
	}
	return &Projector{ctx: ctx, reg: reg, t: t, read: read}
}

// Len is the number of current nodes.
func (p *Projector) Len() int { return p.n }

// Fold folds rec, the next record of the log.
func (p *Projector) Fold(rec event.Record) error {
	if rec.Seq != p.len {
		return errorf(event.CodeInvalidEvent, "type %q has seq %d, but the next position is %d", rec.Type, rec.Seq, p.len)
	}
	if err := p.reg.Validate(rec); err != nil {
		return err
	}
	if err := p.reg.Classify(rec); err != nil {
		return err
	}
	var err error
	switch info, ok := p.reg.Lookup(rec.Type); {
	case !ok || rec.Version > info.Version:
	case info.Surface:
		err = p.surface(rec)
	case p.reg.HasRewrite(rec):
		err = p.rewrite(rec)
	}
	if err != nil {
		return err
	}
	p.len++
	return nil
}

func (p *Projector) surface(rec event.Record) error {
	msg, call, err := surfaceMessage(rec)
	if err != nil {
		return err
	}
	var node *Row
	if rec.Type == event.ToolResult.Name() || rec.Type == event.UserMessage.Name() || !isEmpty(msg) {
		node = &Row{Ord: rec.Seq, Seq: rec.Seq, Type: rec.Type, Role: msg.Role(), Call: call}
	}
	if rec.Op != event.OpReplace {
		if node == nil {
			return nil
		}
		p.n++
		return p.t.Put(p.ctx, *node)
	}
	from, ok1, err := p.t.Get(p.ctx, rec.Start)
	if err != nil {
		return err
	}
	to, ok2, err := p.t.Get(p.ctx, rec.End)
	if err != nil {
		return err
	}
	if !ok1 || !ok2 || from.Ord > to.Ord {
		return errorf(event.CodeInvalidSurface, "type %q at seq %d replaces %d..%d, which is not an ordered range of current nodes", rec.Type, rec.Seq, rec.Start, rec.End)
	}
	cited := make(map[event.Seq]bool, len(rec.Sources))
	for _, s := range rec.Sources {
		cited[s] = true
	}
	removed := 0
	for r, err := range p.rows(from.Ord, to.Ord) {
		if err != nil {
			return err
		}
		if !cited[r.Seq] {
			return errorf(event.CodeInvalidSurface, "type %q at seq %d replaces node %d without citing it as a source", rec.Type, rec.Seq, r.Seq)
		}
		removed++
	}
	if err := p.t.Delete(p.ctx, from.Ord, to.Ord); err != nil {
		return err
	}
	p.n -= removed
	if node == nil {
		return nil
	}
	if from.Seq == to.Seq && from.Type == rec.Type {
		node.Rev = from.Rev + 1
	}
	node.Ord = from.Ord
	p.n++
	return p.t.Put(p.ctx, *node)
}

// rewrite runs rec's typed rewrite, staging its outputs in the table as they are
// emitted and checked, and applies them only once the rewrite succeeds: a
// rewrite of every node holds one node at a time.
func (p *Projector) rewrite(rec event.Record) error {
	err := p.reg.Rewrite(rec, projView{p}, stage{p, rec})
	if err == nil {
		return p.t.Commit(p.ctx)
	}
	if derr := p.t.Discard(p.ctx); derr != nil {
		return derr
	}
	return err
}

// stage is the event.Staging of a rewrite into the projector's table.
type stage struct {
	p   *Projector
	rec event.Record
}

func (s stage) Stage(rw event.NodeRewrite) (bool, error) {
	raw, err := vocab.Encode(rw.Message)
	if err != nil {
		return false, errorf(event.CodeInvalidSurface, "type %q at seq %d: encoding the rewrite of seq %d: %v", s.rec.Type, s.rec.Seq, rw.Seq, err)
	}
	return s.p.t.Stage(s.p.ctx, rw.Seq, string(raw))
}

// rows is the rows with Ord from from to to, a page at a time.
func (p *Projector) rows(from, to event.Seq) iter.Seq2[Row, error] {
	return func(yield func(Row, error) bool) {
		for {
			page, err := p.t.Rows(p.ctx, from, projectPage)
			if err != nil {
				yield(Row{}, err)
				return
			}
			for _, r := range page {
				if r.Ord > to || !yield(r, nil) {
					return
				}
			}
			if len(page) < projectPage {
				return
			}
			from = page[len(page)-1].Ord + 1
		}
	}
}

// Each calls fn with each current node and its message, in order, reading a
// page of rows and of their events at a time.
func (p *Projector) Each(fn func(r Row, m vocab.Message) error) error {
	var page []Row
	flush := func() error {
		var seqs []event.Seq
		for _, r := range page {
			if r.Msg == "" {
				seqs = append(seqs, r.Seq)
			}
		}
		var recs []event.Record
		if len(seqs) > 0 {
			var err error
			if recs, err = p.read(p.ctx, seqs); err != nil {
				return err
			}
			if len(recs) != len(seqs) {
				return errorf(CodeBrokenStore, "reading the nodes back read %d of %d records", len(recs), len(seqs))
			}
		}
		for _, r := range page {
			var rec event.Record
			if r.Msg == "" {
				rec, recs = recs[0], recs[1:]
			}
			m, err := r.Message(rec)
			if err != nil {
				return err
			}
			if err := fn(r, m); err != nil {
				return err
			}
		}
		page = page[:0]
		return nil
	}
	for r, err := range p.rows(0, ^event.Seq(0)) {
		if err != nil {
			return err
		}
		if page = append(page, r); len(page) == projectPage {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// projView is a projected history as a rewrite reads it.
type projView struct{ p *Projector }

func (v projView) Len() int { return v.p.n }

func (v projView) All() iter.Seq2[event.NodeView, error] {
	return func(yield func(event.NodeView, error) bool) {
		stop := errorf(event.CodeInvalidSurface, "stopped")
		err := v.p.Each(func(r Row, m vocab.Message) error {
			if !yield(event.NodeView{Seq: r.Seq, Type: r.Type, Message: m}, nil) {
				return stop
			}
			return nil
		})
		if err != nil && err != stop {
			yield(event.NodeView{}, err)
		}
	}
}

func (v projView) Find(seq event.Seq) (event.NodeView, bool, error) {
	r, ok, err := v.p.t.Get(v.p.ctx, seq)
	if err != nil || !ok {
		return event.NodeView{}, false, err
	}
	var rec event.Record
	if r.Msg == "" {
		recs, err := v.p.read(v.p.ctx, []event.Seq{seq})
		if err != nil {
			return event.NodeView{}, false, err
		}
		if len(recs) != 1 {
			return event.NodeView{}, false, errorf(CodeBrokenStore, "reading node %d back read %d records", seq, len(recs))
		}
		rec = recs[0]
	}
	m, err := r.Message(rec)
	return event.NodeView{Seq: r.Seq, Type: r.Type, Message: m}, true, err
}
