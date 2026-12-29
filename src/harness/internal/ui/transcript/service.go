package transcript

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/remoteimage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript/live"
)

// Options are a Service's sources, looked up on each call so that a service
// loaded or replaced later is the one read.
type Options struct {
	// Query reads the session logs the projection folds; required.
	Query func() (*query.Service, bool)
	// DB is storage.db, where the projection rows persist; without it (nil, or
	// a lookup that finds nothing) they are kept in memory.
	DB func() (kv.DB, bool)
	// Page bounds the first page: at least PageMinMessages across PageMinTurns
	// turns, at most PageMaxMessages; unset fields take their defaults.
	Page conversation.Config
	// Warn reports what the projection could not fold or draw (a failed fold
	// with its cause, an update before its start); nil drops the reports.
	Warn func(format string, args ...any)
	// Known masks the credential values the secret store has released
	// (secret.Store.MaskString) in sent user text and in the names of the files
	// a node carries, beside the format table of internal/ui/mask; nil masks the format table's matches only.
	Known func(string) string
	// CanLoadImage reports whether env's principal may load a remote image of
	// sid (remoteimage.RouteLoad); one who may not is drawn the image's address
	// with no load control. nil draws the control for everyone.
	CanLoadImage func(env ui.Req, sid string) bool
	// Footer is called once per session a render draws, and what it returns
	// draws what follows each assistant message at seq in sid for env: the
	// answer-feedback control (DH-D-UICHAT-8), whose state is so read once per
	// render, not once per message. nil, or an error, draws nothing there.
	Footer func(env ui.Req, sid string) func(seq int64) (ui.SafeHTML, error)
	// Redraw draws the out-of-band fragments a committed record of sid
	// changes outside the transcript's nodes (a footer whose state it
	// records) for env's connection; nil, or an error, draws nothing more.
	Redraw func(env ui.Req, sid string, ev event.Event) (ui.SafeHTML, error)
	// Shell is where conversation.reasoning-body is drawn; nil, or a shell
	// where nothing contributes to it, draws no settled reasoning, so the
	// transcript is then exactly as without the region.
	Shell shell.Shell
}

// ErrUnavailable is a call made while the session query is not loaded.
var ErrUnavailable = errors.New("transcript: the session query is not loaded")

// Service is the transcript of every session: the registry, the projection and
// its renderings. It is safe for concurrent use.
type Service struct {
	reg  *registry
	o    Options
	page conversation.Config
	mem  *memBackend
	// mask masks credentials in sent text and in the gallery's file names.
	mask mask.Masker
	// locks serializes the fold of one session in this process; commit's mark
	// check covers another process folding the same session.
	locksMu sync.Mutex
	locks   map[string]*sync.Mutex // session id -> its fold lock
	// beforeRead, when set (tests only), runs between a fold and its read.
	beforeRead func(sid string)
	// tails is each tab's live tail of the in-flight attempt.
	tails *live.Tails
	// redraws are the components' Redraw funcs (AddRedraw), after o.Redraw.
	redrawMu sync.Mutex
	redraws  []*RedrawFunc
	// region is conversation.reasoning-body on o.Shell.
	region *region
}

// RedrawFunc draws the out-of-band fragments a committed record of sid changes
// outside the transcript for env's connection; empty draws nothing.
type RedrawFunc func(env ui.Req, sid string, ev event.Event) (ui.SafeHTML, error)

// AddRedraw adds fn as an effect of owner, drawn after each streamed record
// beside Options.Redraw: unloading owner removes it.
func (s *Service) AddRedraw(owner *cordis.Context, name string, fn RedrawFunc) error {
	_, err := owner.Effect("transcript redraw "+name, func() (cordis.Disposer, error) {
		p := &fn
		s.redrawMu.Lock()
		s.redraws = append(s.redraws, p)
		s.redrawMu.Unlock()
		return func() error {
			s.redrawMu.Lock()
			s.redraws = slices.DeleteFunc(s.redraws, func(q *RedrawFunc) bool { return q == p })
			s.redrawMu.Unlock()
			return nil
		}, nil
	})
	return err
}

// redrawers are o.Redraw and the added funcs, in the order they were added.
func (s *Service) redrawers() []RedrawFunc {
	s.redrawMu.Lock()
	defer s.redrawMu.Unlock()
	out := make([]RedrawFunc, 0, len(s.redraws)+1)
	if s.o.Redraw != nil {
		out = append(out, s.o.Redraw)
	}
	for _, p := range s.redraws {
		out = append(out, *p)
	}
	return out
}

var _ stream.Renderer = (*Service)(nil)

// New is a Service over o with the built-in node kinds registered.
func New(o Options) *Service {
	s := &Service{reg: newRegistry(), o: o, page: o.Page.WithDefaults(), mem: newMemBackend(), mask: mask.New(o.Known), tails: &live.Tails{}, locks: map[string]*sync.Mutex{},
		region: &region{sh: o.Shell}}
	for _, d := range builtins(s.mask) {
		if _, err := s.reg.define(d); err != nil {
			panic(err)
		}
	}
	return s
}

func (s *Service) backend() backend {
	if s.o.DB != nil {
		if db, ok := s.o.DB(); ok && db != nil {
			return dbBackend{db}
		}
	}
	return s.mem
}

func (s *Service) query() (*query.Service, error) {
	if s.o.Query != nil {
		if q, ok := s.o.Query(); ok && q != nil {
			return q, nil
		}
	}
	return nil, ErrUnavailable
}

// AssistantText is the text of the assistant message committed at seq in sid,
// as its node holds it. No event at seq, or one that is not an assistant
// message, is remoteimage.ErrNoMessage; a failed read is its own error.
func (s *Service) AssistantText(ctx context.Context, sid session.ID, seq event.Seq) (string, error) {
	q, err := s.query()
	if err != nil {
		return "", err
	}
	o, err := q.Observe(ctx, sid, query.Window{From: seq, Limit: 1})
	if err != nil {
		return "", err
	}
	if len(o.Events) != 1 || o.Events[0].Seq != seq {
		return "", fmt.Errorf("transcript: no event at %d in %s: %w", seq, sid, remoteimage.ErrNoMessage)
	}
	p, err := event.AssistantMessage.As(event.Of(o.Events[0]))
	if err != nil {
		return "", fmt.Errorf("transcript: event %d in %s: %v: %w", seq, sid, err, remoteimage.ErrNoMessage)
	}
	return text(p.Message), nil
}

func (s *Service) lock(sid string) *sync.Mutex {
	s.locksMu.Lock()
	defer s.locksMu.Unlock()
	mu, ok := s.locks[sid]
	if !ok {
		mu = &sync.Mutex{}
		s.locks[sid] = mu
	}
	return mu
}

func (s *Service) warn(err error) {
	if s.o.Warn != nil && err != nil {
		s.o.Warn("%v", err)
	}
}

// maxMoves is how often a fold retries after another writer moved the mark.
const maxMoves = 8

// settled folds sid up to target (exclusive), then calls read with one cut of
// the projection and its mark. The session's lock is held from the fold to
// the end of read, so no fold or rebuild of this Service lands in between;
// a rebuild by another writer of the same storage.db (another process) is
// seen in the cut, which then names other definitions or an earlier fold
// position, and the fold and read are done again.
func (s *Service) settled(ctx context.Context, q *query.Service, b backend, sid string, target event.Seq, read func(c cut, at mark) error) error {
	mu := s.lock(sid)
	mu.Lock()
	defer mu.Unlock()
	for tries := 0; ; tries++ {
		defs, reached, err := s.catchUp(ctx, q, b, sid, target)
		if err != nil {
			return err
		}
		if s.beforeRead != nil {
			s.beforeRead(sid)
		}
		stale := false
		if err := b.view(ctx, sid, func(c cut) error {
			at, err := c.mark()
			if err != nil {
				return err
			}
			if at.Defs != defs || at.Next < reached {
				stale = true
				return nil
			}
			return read(c, at)
		}); err != nil || !stale {
			return err
		}
		if tries >= maxMoves {
			return errMoved
		}
	}
}

// catchUp folds sid's log into the projection up to target (exclusive), with
// the session's lock held, and reports the definitions folded with and the
// fold position reached. A projection folded with other node definitions (a
// kind registered, removed or given a new Version since) is dropped and
// folded again from the start.
func (s *Service) catchUp(ctx context.Context, q *query.Service, b backend, sid string, target event.Seq) (string, event.Seq, error) {
	defs := s.reg.signature()
	for moves := 0; ; {
		var at mark
		if err := b.view(ctx, sid, func(c cut) (err error) { at, err = c.mark(); return err }); err != nil {
			return "", 0, err
		}
		if at.Defs != defs {
			if err := b.reset(ctx, sid, at, defs); errors.Is(err, errMoved) {
				if moves++; moves > maxMoves {
					return "", 0, err
				}
			} else if err != nil {
				return "", 0, err
			}
			continue
		}
		if at.Next >= target {
			return defs, at.Next, nil
		}
		o, err := q.Observe(ctx, session.ID(sid), query.Window{From: at.Next, Limit: int(min(target-at.Next, query.MaxWindow))})
		if err != nil {
			return "", 0, err
		}
		if len(o.Events) == 0 || o.Next <= at.Next {
			return defs, at.Next, nil
		}
		rows, to, err := s.foldBatch(ctx, b, sid, at, o.Events)
		if err != nil {
			return "", 0, err
		}
		to.Next = o.Next
		if err := b.commit(ctx, sid, at, to, rows); errors.Is(err, errMoved) {
			if moves++; moves > maxMoves {
				return "", 0, err
			}
		} else if err != nil {
			return "", 0, err
		}
	}
}

// failedKind is the kind of the row an event no definition could take gets.
const failedKind = "failed"

// foldBatch folds recs, which follow at, into the rows they change.
func (s *Service) foldBatch(ctx context.Context, b backend, sid string, at mark, recs []event.Record) ([]Row, mark, error) {
	type step struct {
		ev  event.Event
		ms  []match
		err error
	}
	steps := make([]step, len(recs))
	var keys []NodeKey
	for i, rec := range recs {
		ev := event.Of(rec)
		ms, err := s.reg.matches(ev)
		steps[i] = step{ev, ms, err}
		for _, m := range ms {
			keys = append(keys, m.key)
		}
	}
	pending := map[NodeKey]Row{}
	if err := b.view(ctx, sid, func(c cut) error {
		for _, k := range keys {
			if _, seen := pending[k]; seen {
				continue
			}
			r, ok, err := c.get(k)
			if err != nil {
				return err
			}
			if ok {
				pending[k] = r
			}
		}
		return nil
	}); err != nil {
		return nil, at, err
	}
	var order []NodeKey
	changed := map[NodeKey]bool{}
	put := func(r Row) {
		if !changed[r.NodeKey] {
			changed[r.NodeKey] = true
			order = append(order, r.NodeKey)
		}
		pending[r.NodeKey] = r
	}
	turn := at.Turn
	for _, st := range steps {
		ev := st.ev
		if ev.Type() == event.TurnStartType.Name() {
			if t, err := event.TurnStartType.As(ev); err == nil {
				turn = t.Turn
			}
		}
		if st.err != nil {
			s.warn(fmt.Errorf("%w (seq %d of %s)", st.err, ev.Seq(), sid))
			put(Row{Session: sid, NodeKey: failedKey(ev.Seq()), Kind: failedKind, Seq: ev.Seq(), Last: ev.Seq(), Turn: turn, Body: failedState(ev, st.err)})
			continue
		}
		for _, m := range st.ms {
			r, ok := pending[m.key]
			if err := lifecycle(m, ok); err != nil {
				s.warn(fmt.Errorf("%w (seq %d of %s)", err, ev.Seq(), sid))
				continue
			}
			if !ok {
				r = Row{Session: sid, NodeKey: m.key, Kind: m.def.Kind, Seq: ev.Seq(), Turn: turn}
			}
			var cause error
			r.Body, cause = fold(m.def, r.Body, ev)
			r.Last = ev.Seq()
			if cause != nil {
				s.warn(fmt.Errorf("%w (session %s)", cause, sid))
			}
			put(r)
		}
	}
	rows := make([]Row, 0, len(order))
	for _, k := range order {
		rows = append(rows, pending[k])
	}
	return rows, mark{Turn: turn, Defs: at.Defs}, nil
}

func failedKey(seq event.Seq) NodeKey { return NodeKey(fmt.Sprintf("%s:%d", failedKind, seq)) }

// stateAt is r's state with evidence up to n only: the stored state when its
// newest evidence is not after n, else the fold again from its start.
func (s *Service) stateAt(ctx context.Context, q *query.Service, r Row, n event.Seq) (State, error) {
	if r.Last <= n {
		return r.Body, nil
	}
	d, ok := s.reg.def(r.Kind)
	if !ok {
		return r.Body, nil
	}
	var st State
	started := false
	for from := r.Seq; from <= n; {
		o, err := q.Observe(ctx, session.ID(r.Session), query.Window{From: from, Limit: int(min(n+1-from, query.MaxWindow))})
		if err != nil {
			return nil, err
		}
		for _, rec := range o.Events {
			if rec.Seq > n {
				break
			}
			ev := event.Of(rec)
			ms, _ := s.reg.matches(ev)
			i := slices.IndexFunc(ms, func(m match) bool { return m.key == r.NodeKey })
			if i < 0 || lifecycle(ms[i], started) != nil {
				continue
			}
			st, _ = fold(d, st, ev)
			started = true
		}
		if len(o.Events) == 0 || o.Next <= from {
			break
		}
		from = o.Next
	}
	return st, nil
}

// Page is a session's transcript at one cut, for the session page.
type Page struct {
	// Main is the transcript and the #stream-cursor element naming the cut.
	Main ui.SafeHTML
	// Cursor is the cut: the seq after the last folded event.
	Cursor event.Seq
}

// isMessage reports the kinds the page bounds count.
func isMessage(kind string) bool { return kind == KindUser || kind == KindAssistant }

// Page folds sid up to its head and draws its newest nodes: at least
// PageMinMessages messages across PageMinTurns turns, at most PageMaxMessages,
// read with the fold position at one cut, which #stream-cursor names.
func (s *Service) Page(ctx context.Context, env ui.Req, sid session.ID) (Page, error) {
	q, err := s.query()
	if err != nil {
		return Page{}, err
	}
	head, err := q.Head(ctx, sid)
	if err != nil {
		return Page{}, err
	}
	b := s.backend()
	var at mark
	var rows []Row
	var more bool
	err = s.settled(ctx, q, b, string(sid), head, func(c cut, m mark) error {
		at = m
		msgs, turns := 0, map[int]bool{}
		if err := c.desc(at.Next, whole(func(r Row) bool {
			rows = append(rows, r)
			turns[r.Turn] = true
			if isMessage(r.Kind) {
				msgs++
			}
			return msgs < s.page.PageMaxMessages && (msgs < s.page.PageMinMessages || len(turns) < s.page.PageMinTurns)
		})); err != nil || len(rows) == 0 {
			return err
		}
		return c.desc(rows[len(rows)-1].Seq, func(Row) bool { more = true; return false })
	})
	if err != nil {
		return Page{}, err
	}
	slices.Reverse(rows)
	data := pageData{Session: string(sid), Nodes: s.nodes(ctx, env, rows), Cursor: cursorData{After: int64(at.Next) - 1}}
	if more {
		data.Earlier.E = &earlierData{Session: string(sid), Before: int64(rows[0].Seq)}
	}
	main, err := pageView.HTML(env, data)
	return Page{Main: main, Cursor: at.Next}, err
}

// Rows folds sid up to before (exclusive) and returns the nodes of the
// projection that start before it, in (seq, node key) order: the input of
// the chat row planner (C78), lined up with a live stream resuming at
// before. A fold only moves forward, so a projection an earlier call folded
// further keeps its later nodes out of the result; a node it returns may
// still carry the Last and Body of an update at or past before.
func (s *Service) Rows(ctx context.Context, sid session.ID, before event.Seq) ([]Row, error) {
	q, err := s.query()
	if err != nil {
		return nil, err
	}
	var rows []Row
	err = s.settled(ctx, q, s.backend(), string(sid), before, func(c cut, _ mark) error {
		return c.asc(0, func(r Row) bool {
			if r.Seq >= before {
				return false
			}
			rows = append(rows, r)
			return true
		})
	})
	return rows, err
}

// whole is each until it stops, then every further row at the seq where it
// stopped: a window never splits the nodes sharing a start seq, so the next
// window's strict cursor skips none of them.
func whole(each func(Row) bool) func(Row) bool {
	stopped, at := false, event.Seq(0)
	return func(r Row) bool {
		if stopped {
			if r.Seq != at {
				return false
			}
			each(r)
			return true
		}
		if !each(r) {
			stopped, at = true, r.Seq
		}
		return true
	}
}

// WindowMode is how a History window is chosen.
type WindowMode int

const (
	// At is the nodes starting at Seq or later.
	At WindowMode = iota
	// Before is the nodes starting before Seq.
	Before
	// Around is the nodes on both sides of Seq, half before it.
	Around
)

// Window selects up to Limit nodes by their start seq (flow F2).
type Window struct {
	Mode  WindowMode
	Seq   event.Seq
	Limit int
}

// History draws a window of sid's older (or any) nodes, for session.history.
// A Before window also replaces the page's "load earlier" control.
func (s *Service) History(ctx context.Context, env ui.Req, sid session.ID, w Window) (ui.SafeHTML, error) {
	q, err := s.query()
	if err != nil {
		return ui.SafeHTML{}, err
	}
	head, err := q.Head(ctx, sid)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	b := s.backend()
	limit := max(w.Limit, 1)
	var rows []Row
	var more bool
	err = s.settled(ctx, q, b, string(sid), head, func(c cut, _ mark) error {
		take := func(dst *[]Row, n int) func(Row) bool {
			return whole(func(r Row) bool { *dst = append(*dst, r); return len(*dst) < n })
		}
		var older, newer []Row
		switch w.Mode {
		case Before:
			if w.Seq == 0 {
				return nil
			}
			if err := c.desc(w.Seq, take(&older, limit)); err != nil {
				return err
			}
		case Around:
			if n := limit / 2; n > 0 {
				if err := c.desc(w.Seq, take(&older, n)); err != nil {
					return err
				}
			}
			if n := limit - len(older); n > 0 {
				if err := c.asc(w.Seq, take(&newer, n)); err != nil {
					return err
				}
			}
		default:
			if err := c.asc(w.Seq, take(&newer, limit)); err != nil {
				return err
			}
		}
		slices.Reverse(older)
		rows = append(older, newer...)
		if len(rows) > 0 {
			return c.desc(rows[0].Seq, func(Row) bool { more = true; return false })
		}
		return nil
	})
	if err != nil {
		return ui.SafeHTML{}, err
	}
	data := historyData{Session: string(sid), Nodes: s.nodes(ctx, env, rows), More: more}
	if w.Mode == Before {
		data.Replace, data.Earlier.OOB = true, true
		if more {
			data.Earlier.E = &earlierData{Session: string(sid), Before: int64(rows[0].Seq)}
		}
	}
	return historyView.HTML(env, data)
}

// Events is the stream.Renderer's session fragments: for each journal record,
// the nodes it starts appended to #transcript and the nodes it changes
// replaced by id, drawn as of that record, then #stream-cursor moved to the
// last one. A record no definition takes draws nothing but the cursor. A record
// that settles the tab's in-flight attempt (its assistant message or failure)
// also empties the live tail in the same output, so the settled text never
// shows twice.
func (s *Service) Events(env ui.Req, evs []stream.Event) ui.SafeHTML {
	if len(evs) == 0 {
		return ui.SafeHTML{}
	}
	ctx := context.Background()
	var parts []ui.SafeHTML
	redraws := s.redrawers()
	for _, e := range evs {
		sid := sessionOf(e)
		ev := event.Of(e.Record)
		parts = append(parts, s.fragment(ctx, env, sid, ev)...)
		for _, redraw := range redraws {
			if f, err := redraw(env, sid, ev); err != nil {
				s.warn(fmt.Errorf("transcript: seq %d of %s redraws nothing: %w", ev.Seq(), sid, err))
			} else if f.String() != "" {
				parts = append(parts, f)
			}
		}
		if s.settle(ctx, env, session.ID(sid), e.Record) {
			parts = append(parts, must(liveView.HTML(env, liveData{})))
		}
	}
	parts = append(parts, must(cursorView.HTML(env, cursorData{After: int64(evs[len(evs)-1].Record.Seq), OOB: true})))
	return ui.Join(parts...)
}

// sessionOf is the session of a stream event, from its id "<sid>:<seq>".
func sessionOf(e stream.Event) string {
	if i := strings.LastIndexByte(e.ID, ':'); i >= 0 {
		return e.ID[:i]
	}
	return e.ID
}

// fragment is the fragments of one record of sid.
func (s *Service) fragment(ctx context.Context, env ui.Req, sid string, ev event.Event) []ui.SafeHTML {
	n := ev.Seq()
	broken := func(err error) []ui.SafeHTML {
		s.warn(fmt.Errorf("transcript: seq %d of %s not drawn: %w", n, sid, err))
		r := Row{Session: sid, NodeKey: failedKey(n), Kind: failedKind, Seq: n, Last: n, Body: failedState(ev, err)}
		return []ui.SafeHTML{must(appendView.HTML(env, s.node(ctx, env, r, false, nil)))}
	}
	q, err := s.query()
	if err != nil {
		return broken(err)
	}
	b := s.backend()
	ms, merr := s.reg.matches(ev)
	slices.SortFunc(ms, func(a, b match) int { return cmp.Compare(a.key, b.key) })
	if merr != nil {
		ms = []match{{key: failedKey(n), role: Start}}
	}
	type found struct {
		r  Row
		ok bool
	}
	got := make([]found, len(ms))
	if err := s.settled(ctx, q, b, sid, n+1, func(c cut, _ mark) error {
		for i, m := range ms {
			r, ok, err := c.get(m.key)
			if err != nil {
				return err
			}
			got[i] = found{r, ok}
		}
		return nil
	}); err != nil {
		return broken(err)
	}
	var out []ui.SafeHTML
	foot := s.footer(env, sid)
	for i, m := range ms {
		r, ok := got[i].r, got[i].ok
		// A start draws its node's first element; an update replaces it. A
		// match the fold did not take (an update before its start, a second
		// start) draws nothing.
		if !ok || r.Seq > n || (m.role == Start) != (r.Seq == n) {
			continue
		}
		if r.Body, err = s.stateAt(ctx, q, r, n); err != nil {
			return broken(err)
		}
		r.Last = min(r.Last, n)
		if r.Seq == n {
			out = append(out, must(appendView.HTML(env, s.node(ctx, env, r, false, foot))))
		} else {
			out = append(out, must(nodeView.HTML(env, s.node(ctx, env, r, true, foot))))
		}
	}
	return out
}

// settles reports whether a record of type typ ends an attempt.
func settles(typ string) bool {
	return typ == event.AssistantMessage.Name() || typ == event.AssistantAttempt.Name()
}

// settle reports whether rec settles the attempt env's tab draws in its tail of
// sid, which then empties in the same output. The record names its attempt
// from the journal, so the match does not depend on when the tail or the record
// was drawn; a record whose attempt cannot be named is reported and trusted
// only as far as live.Tails.Unnamed does.
func (s *Service) settle(ctx context.Context, env ui.Req, sid session.ID, rec event.Record) bool {
	if env.Tab == "" || !settles(rec.Type) {
		return false
	}
	at, ok, err := s.attemptOf(ctx, sid, rec.Seq)
	if err != nil {
		s.warn(fmt.Errorf("transcript: the attempt seq %d of %s settles is unknown: %w", rec.Seq, sid, err))
	}
	if !ok {
		return s.tails.Unnamed(env.Tab, sid)
	}
	return s.tails.Settle(env.Tab, sid, at)
}

// attemptScan bounds how far before a settling record attemptOf looks for its
// step/start.
const attemptScan = 4 * query.MaxWindow

// attemptOf names the attempt the settling record at seq n of sid settles: the
// driver settles each attempt with exactly one record, so it is the k-th
// attempt of the step whose step/start is the nearest before n, k-1 being the
// settling records between them. false (with a nil error) when no step/start
// is within attemptScan.
func (s *Service) attemptOf(ctx context.Context, sid session.ID, n event.Seq) (live.Attempt, bool, error) {
	q, err := s.query()
	if err != nil {
		return live.Attempt{}, false, err
	}
	k := 1
	for to := n; to > 0 && n-to < attemptScan; {
		from := to - min(to, query.MaxWindow)
		o, err := q.Observe(ctx, sid, query.Window{From: from, Limit: int(to - from)})
		if err != nil {
			return live.Attempt{}, false, err
		}
		for i := len(o.Events) - 1; i >= 0; i-- {
			rec := o.Events[i]
			if rec.Seq >= to {
				continue
			}
			ev := event.Of(rec)
			switch {
			case settles(rec.Type):
				k++
			case rec.Type == event.StepStartType.Name():
				st, err := event.StepStartType.As(ev)
				if err != nil {
					return live.Attempt{}, false, err
				}
				return live.Attempt{Turn: st.Turn, Step: st.Step, N: k}, true, nil
			}
		}
		to = from
	}
	return live.Attempt{}, false, nil
}

// Live is the stream.Renderer's tail region: the tab's in-flight attempt so
// far, replacing #transcript-live. A flush that changes nothing (a stale or
// repeated frame, an attempt already settled) draws nothing, so no event is
// sent; a baseline always draws, rebuilt from the attempt's state.
func (s *Service) Live(env ui.Req, sid session.ID, tail stream.LiveTail) ui.SafeHTML {
	shown, draw := s.tails.Apply(env.Tab, tail)
	if !draw {
		return ui.SafeHTML{}
	}
	d := liveData{Reasoning: kit.Data{Value: shown.Reasoning}}
	if shown.Text != "" {
		d.Text, d.Shown = render.Markdown(env, shown.Text), true
	}
	if draw := s.reg.preparing(); draw != nil {
		for _, c := range shown.Calls {
			h, err := draw(c, env)
			if err != nil {
				s.warn(fmt.Errorf("transcript: preparing call %s (%s) of %s not drawn: %w", c.ID, c.Name, sid, err))
				continue
			}
			d.Calls = append(d.Calls, h)
		}
	}
	return must(liveView.HTML(env, d))
}

// Body is one lazy part of node k of sid as of at, the cut its address names,
// continuing from from: evidence at or after at is ignored, and the projection
// is folded up to at first, so a body needs no page drawn before it. A node,
// part or cut that has no such body is ErrNoBody.
func (s *Service) Body(ctx context.Context, env ui.Req, sid session.ID, k NodeKey, part string, from int, at event.Seq) (ui.SafeHTML, error) {
	q, err := s.query()
	if err != nil {
		return ui.SafeHTML{}, err
	}
	b := s.backend()
	var r Row
	var ok bool
	if err := s.settled(ctx, q, b, string(sid), at, func(c cut, _ mark) (err error) { r, ok, err = c.get(k); return err }); err != nil {
		return ui.SafeHTML{}, err
	}
	d, found := s.reg.def(r.Kind)
	if !ok || r.Seq >= at || !found || d.Body == nil || from < 0 {
		return ui.SafeHTML{}, fmt.Errorf("%w: node %q of %s has no part %q at %d", ErrNoBody, k, sid, part, at)
	}
	st, err := s.stateAt(ctx, q, r, at-1)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	if f, bad := isFailed(st); bad {
		return ui.SafeHTML{}, fmt.Errorf("transcript: node %q of %s failed at %s seq %d", k, sid, f.Failed, f.Seq)
	}
	return d.Body(st, BodyQuery{Part: part, From: from, Ref: BodyRef{Session: string(sid), Key: k, At: at}}, env)
}

// must is h, or the error drawn as nothing: the views' data is the package's
// own and cannot fail to execute.
func must(h ui.SafeHTML, err error) ui.SafeHTML {
	if err != nil {
		return ui.SafeHTML{}
	}
	return h
}
