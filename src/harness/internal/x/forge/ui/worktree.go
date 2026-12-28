package forgeui

import (
	"cmp"
	"context"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// making is a creation asked for on the panel that runs, or that failed and
// waits for the user to retry it or to go on in the project (DH-ADR-XFORGE-8).
type making struct {
	Request worktree.CreateRequest
	Running bool
	// Error is the failure's text for the owner; "" is one only the log tells.
	Error string
}

// makings are the creations of this process. One that failed leaves no journal
// row, so a restarted host knows none and blocks nothing.
type makings struct {
	mu sync.Mutex
	of map[session.ID]making
}

func (m *makings) get(id session.ID) (making, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.of[id]
	return v, ok
}

// begin starts r for id, or the request that failed when r is nil. It is false
// while a creation runs, and when there is none to retry.
func (m *makings) begin(id session.ID, r *worktree.CreateRequest) (req worktree.CreateRequest, retried, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	was, retried := m.of[id]
	if was.Running || r == nil && !retried {
		return req, retried, false
	}
	req = was.Request
	if r != nil {
		req = *r
	}
	if m.of == nil {
		m.of = map[session.ID]making{}
	}
	m.of[id] = making{Request: req, Running: true}
	return req, retried, true
}

// settle records how id's creation ended; a nil failed forgets it.
func (m *makings) settle(id session.ID, failed *making) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if failed == nil {
		delete(m.of, id)
		return
	}
	m.of[id] = *failed
}

// dismiss forgets a creation that failed; it is false when there is none.
func (m *makings) dismiss(id session.ID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	was, ok := m.of[id]
	if !ok || was.Running {
		return false
	}
	delete(m.of, id)
	return true
}

func conflict(key msg.Key) error {
	return refusal{&web.Problem{Status: http.StatusConflict, Key: key}}
}

// create makes the worktree of r, or of the creation that failed when r is nil,
// while the agent opens no turn. It outlives the request: a page that is closed
// leaves no half-made checkout. A failure is settled before the agent may go on,
// so a prompt that waited is blocked by it.
func (p *panel) create(rq *web.Request, ws worktree.Service, a agent.Agent, sid session.ID, r *worktree.CreateRequest) error {
	started := func(ctx context.Context, retried bool) error {
		// Every turn since a failed creation was blocked before its first step.
		if was, _, err := p.turns(ctx, sid); err != nil {
			return err
		} else if was && !retried {
			return conflict(msg.ForgeWorktreeStarted)
		}
		return nil
	}
	_, failed := p.makings.get(sid)
	if err := started(rq.Context(), failed); err != nil {
		return err
	}
	req, retried, ok := p.makings.begin(sid, r)
	if !ok {
		return conflict(msg.ForgeWorktreeNone)
	}
	p.wake.wake(sid)
	defer p.wake.wake(sid)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rq.Context()), controlTimeout)
	defer cancel()
	defer context.AfterFunc(p.life, cancel)()
	ran := false
	err := agent.Maintain(ctx, a, func(ctx context.Context) error {
		ran = true
		err := started(ctx, retried)
		if err != nil {
			p.makings.settle(sid, nil)
			return err
		}
		if _, err = ws.Create(ctx, sid, req); err == nil {
			p.makings.settle(sid, nil)
			return nil
		}
		f := making{Request: req}
		if why, known := herr.ReasonOf(err); known && statuses[why] != 0 {
			f.Error = err.Error()
		}
		p.makings.settle(sid, &f)
		return err
	})
	if !ran {
		p.makings.settle(sid, nil)
	}
	return err
}

// preStep blocks the first step of a session whose worktree is not there: the
// agent would work in the project the user asked to leave alone.
func (p *panel) preStep(_ *cordis.Context, req agent.PreStepRequest, next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	m, ok := p.makings.get(req.Agent.Session)
	if !ok || m.Running {
		// A creation that still waits for this turn's end finds the turn, and is refused.
		return next(req)
	}
	return agent.Reject{By: Name, Reason: "the worktree of this session could not be created; retry it or continue in the project" + prefixed(": ", m.Error)}, nil
}

func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// Operation is the card above the conversation of a creation that runs or failed.
type Operation struct {
	Session session.ID
	Token   string
	Making  *making
	OOB     bool
}

// Retry and Dismiss are the paths of the card's controls.
func (o Operation) Retry() string   { return worktreePath(o.Session, "/retry") }
func (o Operation) Dismiss() string { return worktreePath(o.Session, "/dismiss") }

func (p *panel) operation(sid session.ID, token string) Operation {
	o := Operation{Session: sid, Token: token}
	if m, ok := p.makings.get(sid); ok {
		o.Making = &m
	}
	return o
}

// renderOperation is the card's place, which the stream draws in.
func (p *panel) renderOperation(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
	if _, ok := p.worktrees(); !ok || !ownPage(rq, sc) {
		return ui.SafeHTML{}, nil
	}
	return operationView.HTML(rq, p.operation(session.ID(sc.Session), rq.FormToken))
}

// inspections are the last known checkouts of the sessions someone looks at.
type inspections struct {
	mu   sync.Mutex
	last map[session.ID]worktree.Checkout
	// runs holds the sessions being read; true asks for one more read after it.
	runs map[session.ID]bool
}

func (i *inspections) get(id session.ID) (worktree.Checkout, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	c, ok := i.last[id]
	return c, ok
}

func (i *inspections) forget(id session.ID) {
	i.mu.Lock()
	defer i.mu.Unlock()
	delete(i.last, id)
}

// inspect reads sid's checkout in the background, one read at a time. The reads
// asked for meanwhile are one more after it (DH-ADR-XFORGE-9).
func (p *panel) inspect(sid session.ID) {
	ws, ok := p.worktrees()
	if !ok {
		return
	}
	i := &p.checkouts
	i.mu.Lock()
	defer i.mu.Unlock()
	if _, running := i.runs[sid]; running {
		i.runs[sid] = true
		return
	}
	if i.runs == nil {
		i.runs, i.last = map[session.ID]bool{}, map[session.ID]worktree.Checkout{}
	}
	i.runs[sid] = false
	go func() {
		for again := true; again; {
			c, err := ws.Inspect(p.life, sid)
			i.mu.Lock()
			was, had := i.last[sid]
			if err != nil {
				// No repository, or no live session: there is nothing to show.
				delete(i.last, sid)
			} else {
				i.last[sid] = c
			}
			changed := had != (err == nil) || was != c
			if again = i.runs[sid] && p.life.Err() == nil; again {
				i.runs[sid] = false
			} else {
				delete(i.runs, sid)
			}
			i.mu.Unlock()
			if changed {
				p.wake.wake(sid)
			}
		}
	}()
}

// headEvery is how often an open page looks at the file that names the branch.
const headEvery = 5 * time.Second

// headOf is when the checkout's HEAD was last written; it runs no process.
func (p *panel) headOf(sid session.ID) time.Time {
	c, _ := p.checkouts.get(sid)
	if fi, err := os.Stat(c.Head); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

// Checkout is the row of the session's checkout, with the count its local
// changes row shows.
type Checkout struct {
	worktree.Checkout
	Known, OOB bool
}

// Short is the commit of a detached checkout.
func (c Checkout) Short() string { return c.Commit[:min(len(c.Commit), 8)] }

func (p *panel) checkout(sid session.ID) Checkout {
	c, ok := p.checkouts.get(sid)
	return Checkout{Checkout: c, Known: ok}
}

// basesLimit is the most branches one search answers.
const basesLimit = 20

// bases answers the options of the "start from" field. A session with no
// repository to search has none.
func (p *panel) bases(rq *web.Request, sid session.ID) web.Response {
	ws, ok := p.worktrees()
	if !ok {
		return &web.Problem{Status: http.StatusNotFound, Key: msg.ForgeWorktreeOff}
	}
	u := rq.URL()
	q := u.Query()
	found, err := ws.Bases(rq.Context(), sid, cmp.Or(q.Get("q"), q.Get("from")), basesLimit)
	if why, known := herr.ReasonOf(err); err != nil && (!known || statuses[why] == 0) {
		return p.refuse(rq, err)
	}
	return web.View(basesView, found)
}

// urgent are the statuses the session list marks, the most urgent first.
var urgent = []struct {
	name string
	key  msg.Key
	is   func(*forge.Snapshot) bool
}{
	{"failing", msg.ForgeChecksFailing, func(s *forge.Snapshot) bool { return s.Checks == forge.ChecksFailing }},
	{"conflicting", msg.ForgeMergeConflicting, func(s *forge.Snapshot) bool { return s.Mergeability == forge.MergeConflicting }},
	{"changes-requested", msg.ForgeReviewChanges, func(s *forge.Snapshot) bool { return s.Review == forge.ReviewChangesRequested }},
	{"pending", msg.ForgeChecksPending, func(s *forge.Snapshot) bool { return s.Checks == forge.ChecksPending }},
	{"passing", msg.ForgeChecksPassing, func(s *forge.Snapshot) bool { return s.Checks == forge.ChecksPassing }},
	{"open", msg.ForgeStateOpen, func(*forge.Snapshot) bool { return true }},
}

// Mark is the glyph of a session row: a worktree, and the most urgent status of
// the change requests that are still open.
type Mark struct {
	Worktree string
	Status   string
	Text     msg.Key
}

// mark is the owner's mark on the session list. It reads what is known and
// starts no program.
func (p *panel) mark() shell.Contribution {
	return shell.Contribution{Region: nav.RegionMark, ID: Name + "/mark", Order: SectionOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if !ownPage(rq, sc) {
				return ui.SafeHTML{}, nil
			}
			var m Mark
			sid := session.ID(sc.Session)
			if ws, ok := p.worktrees(); ok {
				st, err := ws.Of(ctx, sid)
				if err != nil {
					return ui.SafeHTML{}, err
				}
				if st.Current != nil {
					m.Worktree = cmp.Or(st.Current.Branch, st.Current.Path)
				}
			}
			l, err := p.bind.ChangeRequests(ctx, sid)
			if err != nil {
				return ui.SafeHTML{}, err
			}
			best := len(urgent)
			for _, it := range l.Items {
				s := it.Update.Snapshot
				if s == nil || s.State == forge.StateClosed || s.State == forge.StateMerged {
					continue
				}
				for n, u := range urgent[:best] {
					if u.is(s) {
						best, m.Status, m.Text = n, u.name, u.key
						break
					}
				}
			}
			if m == (Mark{}) {
				return ui.SafeHTML{}, nil
			}
			return markView.HTML(rq, m)
		}}
}
