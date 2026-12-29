package forgeui

import (
	"cmp"
	"context"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// making is a creation asked for on the panel that runs, or that failed and
// waits for the user to retry it or to go on in the project (DH-ADR-XFORGE-8).
type making struct {
	Request worktree.CreateRequest
	Running bool
	// Failed holds the agent: this creation failed, or runs again after it did.
	Failed bool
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
// while a creation runs, and when there is none to retry. failed is the failure
// it follows, nil without one: that goes on holding the agent.
func (m *makings) begin(id session.ID, r *worktree.CreateRequest) (req worktree.CreateRequest, failed *making, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	was, known := m.of[id]
	if was.Running || r == nil && !known {
		return req, nil, false
	}
	if req = was.Request; r != nil {
		req = *r
	}
	if known {
		failed = &was
	}
	if m.of == nil {
		m.of = map[session.ID]making{}
	}
	m.of[id] = making{Request: req, Running: true, Failed: known, Error: was.Error}
	return req, failed, true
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
// so a prompt that waited is blocked by it, and one it retries stands until it
// succeeds.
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
	req, was, ok := p.makings.begin(sid, r)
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
		err := started(ctx, was != nil)
		if err != nil {
			p.makings.settle(sid, was)
			return err
		}
		if _, err = ws.Create(ctx, sid, req); err == nil {
			p.makings.settle(sid, nil)
			return nil
		}
		f := making{Request: req, Failed: true}
		if why, known := herr.ReasonOf(err); known && statuses[why] != 0 {
			f.Error = err.Error()
		}
		p.makings.settle(sid, &f)
		return err
	})
	if !ran {
		p.makings.settle(sid, was)
	}
	return err
}

// preStep blocks the first step of a session whose worktree is not there: the
// agent would work in the project the user asked to leave alone.
func (p *panel) preStep(_ *cordis.Context, req agent.PreStepRequest, next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	m, ok := p.makings.get(req.Agent.Session)
	if !ok || !m.Failed {
		if gone, err := p.gone(req.Agent.Session); err != nil {
			return nil, err
		} else if gone != "" {
			return agent.Reject{By: Name, Reason: "the worktree of this session was removed: " + gone + "; restore it or leave it"}, nil
		}
		// A first creation that still waits for this turn's end finds the turn, and is refused.
		return next(req)
	}
	return agent.Reject{By: Name, Reason: "the worktree of this session could not be created; retry it or continue in the project" + prefixed(": ", m.Error)}, nil
}

// gone is the worktree id is in when somebody removed it and Restore can bring it
// back, else "". The next tool call would move the session to its project.
func (p *panel) gone(id session.ID) (string, error) {
	ws, ok := p.worktrees()
	if !ok {
		return "", nil
	}
	st, err := ws.Of(p.life, id)
	if err != nil || st.Current == nil {
		return "", err
	}
	removed, err := ws.Removed(p.life, id)
	if slices.ContainsFunc(removed, func(o worktree.Op) bool { return o.Path == st.Current.Path }) {
		return st.Current.Path, err
	}
	return "", err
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
	runs map[session.ID]*reading
	// failed is the last failure logged, so that one that stays is logged once.
	failed map[session.ID]string
	hosts  map[session.ID]*signIn
}

// reading is a read that runs: again asks for one more after it, and stale says
// that what it finds is of a directory or policy the session no longer has.
type reading struct{ again, stale bool }

// signIn is what the host of a checkout's remote needs before it answers.
type signIn struct{ host, command string }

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
	delete(i.failed, id)
	delete(i.hosts, id)
}

// invalidate drops what is known of id's checkout and of the host of its
// remote, and what a read that runs is about to find.
func (i *inspections) invalidate(id session.ID) {
	i.mu.Lock()
	defer i.mu.Unlock()
	delete(i.last, id)
	delete(i.hosts, id)
	if r := i.runs[id]; r != nil {
		r.again, r.stale = true, true
	}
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
	if r := i.runs[sid]; r != nil {
		r.again = true
		return
	}
	if i.runs == nil {
		i.runs, i.last = map[session.ID]*reading{}, map[session.ID]worktree.Checkout{}
		i.failed, i.hosts = map[session.ID]string{}, map[session.ID]*signIn{}
	}
	r := &reading{}
	i.runs[sid] = r
	go func() {
		for again := true; again; {
			c, err := ws.Inspect(p.life, sid, p.cfg.reads())
			i.mu.Lock()
			was, had := i.last[sid]
			changed := false
			if !r.stale {
				if changed = had != (err == nil) || was != c; err == nil {
					i.last[sid] = c
				} else {
					delete(i.last, sid)
				}
				p.logFailure(sid, err)
				if changed {
					// Under the same lock, so that no page draws the new checkout
					// beside what the old one's host asked for.
					p.probeLocked(sid, false)
				}
			}
			if again = r.again && p.life.Err() == nil; again {
				*r = reading{}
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

// nowhere reports whether err only says that there is no checkout to read: no
// repository, no live session or no directory.
func nowhere(err error) bool {
	why, _ := herr.ReasonOf(err)
	return why == worktree.CodeNotRepository || why == worktree.CodeNotFound || why == workdir.CodeUnavailable
}

// logFailure logs why sid's checkout could not be read; the caller holds
// checkouts.mu.
func (p *panel) logFailure(sid session.ID, err error) {
	failed := p.checkouts.failed
	if err == nil || nowhere(err) || p.life.Err() != nil {
		delete(failed, sid)
	} else if failed[sid] != err.Error() {
		failed[sid] = err.Error()
		p.log("%s: session %s: its checkout could not be read: %v", Name, sid, err)
	}
}

// probe asks in the background whether the user is signed in to the host of
// sid's remote: once a page shows that host, and again when the user asks.
func (p *panel) probe(sid session.ID, again bool) {
	p.checkouts.mu.Lock()
	defer p.checkouts.mu.Unlock()
	p.probeLocked(sid, again)
}

// probeLocked is probe for a caller that holds checkouts.mu.
func (p *panel) probeLocked(sid session.ID, again bool) {
	i := &p.checkouts
	repo, ok := p.forge.Repository(i.last[sid].Remote)
	if !ok {
		delete(i.hosts, sid)
		return
	}
	was := i.hosts[sid]
	if was != nil && was.host == repo.Host && !again {
		return
	}
	next := &signIn{host: repo.Host}
	if was != nil && was.host == repo.Host {
		next.command = was.command
	}
	i.hosts[sid] = next
	go func() {
		ctx, cancel := context.WithTimeout(p.life, p.cfg.ReadinessTimeout)
		defer cancel()
		r := p.forge.Readiness(ctx, repo)
		i.mu.Lock()
		changed := i.hosts[sid] == next && next.command != r.SignIn
		if changed {
			next.command = r.SignIn
		}
		i.mu.Unlock()
		if changed {
			p.wake.wake(sid)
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
	// SignIn is the command that signs the user in to the remote's host, "" when
	// none is needed.
	SignIn string
}

// Short is the commit of a detached checkout.
func (c Checkout) Short() string { return c.Commit[:min(len(c.Commit), 8)] }

func (p *panel) checkout(sid session.ID) Checkout {
	i := &p.checkouts
	i.mu.Lock()
	defer i.mu.Unlock()
	c, ok := i.last[sid]
	out := Checkout{Checkout: c, Known: ok}
	if h := i.hosts[sid]; ok && h != nil {
		out.SignIn = h.command
	}
	return out
}

// bases answers the options of the "start from" field. A session with no
// repository to search has none; a search Git failed is an error.
func (p *panel) bases(rq *web.Request, sid session.ID) web.Response {
	ws, ok := p.worktrees()
	if !ok {
		return &web.Problem{Status: http.StatusNotFound, Key: msg.ForgeWorktreeOff}
	}
	u := rq.URL()
	q := u.Query()
	found, err := ws.Bases(rq.Context(), sid, cmp.Or(q.Get("q"), q.Get("from")), p.cfg.MaxBranches, p.cfg.reads())
	if herr.Has(err, subprocess.ReasonDeadline) {
		return &web.Problem{Status: http.StatusServiceUnavailable, Reason: string(subprocess.ReasonDeadline), Detail: err.Error(), RetryAfter: 1}
	}
	if err != nil && !nowhere(err) {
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

// mark is the owner's mark on the session list. It is drawn for every row of
// every redraw, so it shows what is known: a session that is not live is read
// from its stored fold rows, never from its log, and no program is started
// (DH-ADR-XFORGE-3).
func (p *panel) mark() shell.Contribution {
	return shell.Contribution{Region: nav.RegionMark, ID: Name + "/mark", Order: SectionOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if !ownPage(rq, sc) {
				return ui.SafeHTML{}, nil
			}
			var m Mark
			sid := session.ID(sc.Session)
			var rows bind.Rows
			var err error
			_, live := p.sessions.Get(sid)
			if !live {
				if rows, err = p.bind.Rows(ctx, sid); err != nil {
					return ui.SafeHTML{}, err
				}
			}
			if ws, ok := p.worktrees(); ok {
				st := bind.StateOf(rows, worktree.FoldView())
				if live {
					if st, err = ws.Of(ctx, sid); err != nil {
						return ui.SafeHTML{}, err
					}
				}
				if st.Current != nil {
					m.Worktree = cmp.Or(st.Current.Branch, st.Current.Path)
				}
			}
			items, err := p.bind.Known(ctx, sid, rows)
			if err != nil {
				return ui.SafeHTML{}, err
			}
			best := len(urgent)
			for _, it := range items {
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
