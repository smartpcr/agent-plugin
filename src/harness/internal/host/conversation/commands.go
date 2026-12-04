package conversation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Create starts a session in r.Workspace, or takes up the workspace's blank
// session again: only one Create made in this process whose writer lease is
// still the claim it made, whose re-checked fold still reads blank and which
// runs the requested preset.
func (c *commands) Create(ctx context.Context, r CreateRequest) (Created, error) {
	ws, err := workspaceOf(r.Workspace)
	if err != nil {
		return Created{}, err
	}
	sel, err := c.ResolveModel(r.Model)
	if err != nil {
		return Created{}, err
	}
	r.Model = sel
	preset := r.Preset
	if preset == "" {
		preset = c.o.Presets.Default()
	}
	c.made.mu.Lock()
	defer c.made.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	a, id, err := c.blank(ctx, ws, preset)
	if err != nil {
		return Created{}, err
	}
	if a != nil {
		if r.Model.Route != "" {
			if _, err := agent.SelectModel(ctx, a, r.Model); err != nil {
				return Created{}, err
			}
		}
		return Created{Session: id, Reused: true}, nil
	}
	id = c.o.NewID()
	h, err := c.o.Agents.Create(c.o.Owner, agent.CreateOptions{
		Session: id, Preset: preset, Cwd: ws, Model: r.Model, Setup: c.setup(ctx, preset, agentpreset.CauseCreate),
	})
	if err != nil {
		return Created{}, err
	}
	c.handles[id] = h
	// A failure past this point must not leave a live agent the caller never
	// learns of: a retry would start a second session beside it.
	abandon := func(err error) (Created, error) {
		delete(c.made.epochs, id)
		delete(c.handles, id)
		return Created{}, errors.Join(err, h.Dispose(ctx))
	}
	sum, err := c.o.Store.Stat(ctx, string(id))
	if err != nil {
		return abandon(err)
	}
	if sum.Holder != nil {
		c.made.epochs[id] = sum.LeaseEpoch
	}
	// The creation options' selection lives only in the agent's memory: record
	// it, so a session closed before its first turn resumes with it.
	if r.Model.Route != "" {
		if _, err := agent.SelectModel(ctx, h.Agent(), r.Model); err != nil {
			return abandon(err)
		}
	}
	return Created{Session: id}, nil
}

// blank is the workspace's blank session Create takes up again, nil when there
// is none: a stored session of ws that Create made in this process, whose
// writer lease is still the claim recorded then and held by a live agent here,
// and whose fold, re-read under the ledger's lock, is blank and names preset. A
// session resumed since (by this host or an earlier one) or written by another
// holder is never taken; a ledger entry that can no longer qualify is dropped.
func (c *commands) blank(ctx context.Context, ws, preset string) (agent.Agent, session.ID, error) {
	for q := (store.Query{Cwd: ws, Limit: store.MaxPage}); ; {
		page, err := c.o.Store.List(ctx, q)
		if err != nil {
			return nil, "", err
		}
		for _, s := range page.Summaries {
			id := session.ID(s.Header.ID)
			epoch, made := c.made.epochs[id]
			if !made {
				continue
			}
			a, live := c.o.Agents.Get(id)
			if s.Holder == nil || s.LeaseEpoch != epoch || !live {
				delete(c.made.epochs, id)
				continue
			}
			cont, err := c.Continuation(ctx, id)
			if err != nil {
				return nil, "", err
			}
			if !cont.Blank || !cont.Lease.Held {
				delete(c.made.epochs, id)
				continue
			}
			if cont.Preset == preset {
				return a, id, nil
			}
		}
		if page.Next == "" {
			return nil, "", nil
		}
		q.Cursor = page.Next
	}
}

// setup binds a new or resumed agent to its preset before it goes live, as the
// headless carrier does.
func (c *commands) setup(ctx context.Context, preset string, cause agentpreset.Cause) agent.SetupFunc {
	return func(sc *cordis.Context, a agent.Agent) (func() error, error) {
		s, live := c.o.Sessions.Get(a.Ref().Session)
		own, ok := scopeOf(a)
		if !ok || !live {
			return nil, errors.New("conversation: the agent's scope or session cannot be bound to a preset")
		}
		id := preset
		if cause == agentpreset.CauseResume {
			b, err := agentpreset.BindingOf(ctx, a.Session())
			if err != nil {
				return nil, err
			}
			if id = b.Preset; id == "" {
				id = a.Session().Header().Preset
			}
		}
		if _, err := c.o.Presets.Bind(ctx, agentpreset.Target{Session: s, Scope: own, Owner: sc}, id, cause); err != nil {
			return nil, fmt.Errorf("agent preset %q: %w", id, err)
		}
		// The browser answers the agent's approvals and questions, as the CLI
		// does the headless carrier's; without human.interactions nobody does.
		if reg, ok := human.Key.Lookup(c.o.Owner); ok && reg != nil {
			if _, err := reg.Bind(a.Scope(), a.Ref(), human.Binding{Channel: channelUI}); err != nil {
				return nil, fmt.Errorf("conversation: bind %s to the browser: %w", a.Ref(), err)
			}
		}
		return nil, nil
	}
}

// channelUI is the browser's answering channel (workspaces.ChannelUI, C81).
const channelUI human.Channel = "ui"

// live is id's live agent, resuming the session once however many callers ask
// together (MayResume). A writer another process holds is store.ErrOwned. A
// subagent's session, live or stored, is ErrSubagent: input goes to its root.
func (c *commands) live(ctx context.Context, id session.ID) (agent.Agent, error) {
	if a, ok := c.o.Agents.Get(id); ok {
		return rootOnly(id, a.Session().Header(), a)
	}
	c.resume.Lock()
	defer c.resume.Unlock()
	return c.resumeLocked(ctx, id)
}

// resumeLocked is live's resume, with c.resume held.
func (c *commands) resumeLocked(ctx context.Context, id session.ID) (agent.Agent, error) {
	if a, ok := c.o.Agents.Get(id); ok {
		return rootOnly(id, a.Session().Header(), a)
	}
	rs, release, err := c.o.Sessions.OpenRead(ctx, id)
	if err != nil {
		return nil, err
	}
	hdr := rs.Header()
	release()
	if _, err := rootOnly(id, hdr, nil); err != nil {
		return nil, err
	}
	h, err := c.o.Agents.Resume(c.o.Owner, agent.CreateOptions{Session: id, Setup: c.setup(ctx, "", agentpreset.CauseResume)})
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.handles[id] = h
	c.mu.Unlock()
	return h.Agent(), nil
}

// Resume is live without its agent.
func (c *commands) Resume(ctx context.Context, id session.ID) error {
	_, err := c.live(ctx, id)
	return err
}

// rootOnly is a, or ErrSubagent when hdr is a subagent session's.
func rootOnly(id session.ID, hdr session.Header, a agent.Agent) (agent.Agent, error) {
	if hdr.Origin == "subagent" {
		return nil, errorf(CodeSubagent, "session %q is a subagent's; prompt its root %q", id, hdr.Creator)
	}
	return a, nil
}

// Prompt admits r.Text and r.Images with the request id as the message id. A repeat, racing
// the first send, after its claim or after a store reopen, appends nothing and
// answers the first receipt with Duplicate set.
func (c *commands) Prompt(ctx context.Context, r PromptRequest) (Receipt, error) {
	if r.RequestID == "" {
		return Receipt{}, errorf(CodeInvalid, "a prompt carries a request id")
	}
	if strings.TrimSpace(r.Text) == "" && len(r.Images) == 0 {
		return Receipt{}, errorf(CodeInvalid, "a prompt has content")
	}
	a, err := c.live(ctx, r.Session)
	if err != nil {
		return Receipt{}, err
	}
	list := agent.ListNextTurn
	if r.Steer {
		list = agent.ListNextStep
	}
	m := agent.InboxMessage{ID: r.RequestID, Source: agent.SourceUser, By: r.By, Text: r.Text, Images: r.Images}
	rec, err := send(ctx, a, list, m)
	if !errors.Is(err, agent.ErrClosing) {
		return rec, err
	}
	// The agent was let go (Release) as the prompt arrived: once the release
	// ends, resume the session and send again, so the prompt is never lost.
	c.resume.Lock()
	a, err = c.resumeLocked(ctx, r.Session)
	c.resume.Unlock()
	if err != nil {
		return Receipt{}, err
	}
	return send(ctx, a, list, m)
}

// Continue admits an empty message with source retry: only when the last turn
// failed with a continuable code, the agent is idle and nothing is pending. A
// repeat of the last Continue answers its first receipt. The decision is read
// from the fold first, so a refused or repeated Continue on a closed session
// never resumes it.
func (c *commands) Continue(ctx context.Context, r ContinueRequest) (Receipt, error) {
	if r.RequestID == "" {
		return Receipt{}, errorf(CodeInvalid, "a continue carries a request id")
	}
	c.contMu.Lock()
	defer c.contMu.Unlock()
	if err := c.rootSession(ctx, r.Session); err != nil {
		return Receipt{}, err
	}
	if rc, done, err := c.decideContinue(ctx, r); done || err != nil {
		return rc, err
	}
	a, err := c.live(ctx, r.Session)
	if err != nil {
		return Receipt{}, err
	}
	// Resuming may have changed the fold: decide again on the live agent.
	if rc, done, err := c.decideContinue(ctx, r); done || err != nil {
		return rc, err
	}
	if a.Status() != agent.StatusIdle {
		return Receipt{}, errorf(CodeNotContinuable, "session %q is running a turn", r.Session)
	}
	return send(ctx, a, agent.ListNextTurn, agent.InboxMessage{ID: r.RequestID, Source: SourceRetry, By: r.By})
}

// decideContinue reads r.Session's continuation: done with the first receipt
// for a repeat, with ErrNotContinuable when none is offered, else not done.
func (c *commands) decideContinue(ctx context.Context, r ContinueRequest) (Receipt, bool, error) {
	cont, err := c.Continuation(ctx, r.Session)
	if err != nil {
		return Receipt{}, true, err
	}
	switch {
	case cont.LastRetry == r.RequestID:
		return Receipt{Session: r.Session, Message: r.RequestID, Seq: cont.RetrySeq, Duplicate: true}, true, nil
	case !cont.Offered():
		return Receipt{}, true, errorf(CodeNotContinuable, "session %q: the last turn did not fail with a continuable code, or input is pending", r.Session)
	}
	return Receipt{}, false, nil
}

// rootSession is ErrSubagent when id, live or stored, is a subagent's session;
// it never resumes id.
func (c *commands) rootSession(ctx context.Context, id session.ID) error {
	if a, ok := c.o.Agents.Get(id); ok {
		_, err := rootOnly(id, a.Session().Header(), a)
		return err
	}
	rs, release, err := c.o.Sessions.OpenRead(ctx, id)
	if err != nil {
		return err
	}
	hdr := rs.Header()
	release()
	_, err = rootOnly(id, hdr, nil)
	return err
}

func send(ctx context.Context, a agent.Agent, list agent.List, m agent.InboxMessage) (Receipt, error) {
	id := a.Ref().Session
	rec, err := agent.Send(ctx, a, list, m)
	if dup, ok := errors.AsType[*agent.DuplicateError](err); ok {
		return Receipt{Session: id, Message: dup.First.MessageID, Seq: dup.First.Seq, Duplicate: true}, nil
	}
	if err != nil {
		return Receipt{}, err
	}
	return Receipt{Session: id, Message: rec.MessageID, Seq: rec.Seq}, nil
}

// Continuation is id's continuation fold, read through the fold registry: a
// live session's from memory, a closed one's from its stored checkpoint row and
// the log after it; with no registry, folded from the log. The lease is the
// store's.
func (c *commands) Continuation(ctx context.Context, id session.ID) (Continuation, error) {
	sum, err := c.o.Store.Stat(ctx, string(id))
	if err != nil {
		return Continuation{}, err
	}
	if c.o.Views == nil {
		hdr, evs, err := c.read(ctx, id)
		if err != nil {
			return Continuation{}, err
		}
		cont := views.Refold(ContinuationView(), hdr, evs)
		cont.Lease = Lease{Epoch: sum.LeaseEpoch, Held: sum.Holder != nil}
		return cont, nil
	}
	var rs session.ReadSession
	if s, ok := c.o.Sessions.Get(id); ok {
		rs = s
	} else {
		h, release, err := c.o.Sessions.OpenRead(ctx, id)
		if err != nil {
			return Continuation{}, err
		}
		defer release()
		rs = h
	}
	snap, err := c.o.Views.Read(ctx, rs, FoldKey)
	if err != nil {
		return Continuation{}, err
	}
	cont, err := c.fold.Get(snap)
	if err != nil {
		return Continuation{}, err
	}
	cont.Lease = Lease{Epoch: sum.LeaseEpoch, Held: sum.Holder != nil}
	return cont, nil
}

// read is id's header and whole log: the live session's, else a read handle's.
func (c *commands) read(ctx context.Context, id session.ID) (session.Header, []event.Event, error) {
	if s, ok := c.o.Sessions.Get(id); ok {
		evs, err := s.Read(ctx, 0, 0)
		return s.Header(), evs, err
	}
	rs, release, err := c.o.Sessions.OpenRead(ctx, id)
	if err != nil {
		return session.Header{}, nil, err
	}
	defer release()
	evs, err := rs.Read(ctx, 0, 0)
	return rs.Header(), evs, err
}

// Fork copies r.Session's log through r.At into a new session under a
// host-assigned title, "<title> (fork N)": forks of one source are serialized,
// so concurrent forks get distinct titles. The child names the parent's preset
// and inherits its model selection with the log.
func (c *commands) Fork(ctx context.Context, r ForkRequest) (Forked, error) {
	seat := c.seat(r.Session)
	seat.mu.Lock()
	defer seat.mu.Unlock()
	if s, ok := c.o.Sessions.Get(r.Session); ok {
		if _, err := s.Flush(ctx); err != nil {
			return Forked{}, err
		}
	}
	hdr, evs, err := c.read(ctx, r.Session)
	if err != nil {
		return Forked{}, err
	}
	at := r.At
	if at <= 0 {
		var ok bool
		if at, ok = lastCompleted(hdr, evs); !ok {
			return Forked{}, errorf(CodeInvalid, "session %q has no completed turn to fork at", r.Session)
		}
	}
	if int(at) >= len(evs) {
		return Forked{}, errorf(CodeInvalid, "session %q has no seq %d to fork at: its log ends at %d", r.Session, at, len(evs))
	}
	upto := evs[:at+1]
	if t, open := views.Refold(views.TurnIndexView(), hdr, upto).Open(); open {
		return Forked{}, errorf(CodeInvalid, "session %q: seq %d is inside turn %d, which ends later", r.Session, at, t.Turn)
	}
	cont := views.Refold(ContinuationView(), hdr, upto)
	if !seat.counted {
		n, err := c.countForks(ctx, r.Session, hdr.Cwd)
		if err != nil {
			return Forked{}, err
		}
		seat.n, seat.counted = n, true
	}
	name := forkTitle(views.Refold(title.TitleFold(title.Config{}), hdr, upto).Text, seat.n+1)
	id := c.o.NewID()
	w, err := c.o.Store.Create(ctx, store.Header{ID: string(id), CreatedAt: time.Now().UTC(), Cwd: hdr.Cwd, Preset: cont.Preset},
		store.CreateOptions{ForkOf: &store.ForkOf{ID: string(r.Session), Through: at}})
	if err != nil {
		return Forked{}, err
	}
	err = writeTitle(ctx, w, at+1, name)
	if err = errors.Join(err, w.Close(ctx)); err != nil {
		return Forked{}, err
	}
	seat.n++
	return Forked{Session: id, Through: at, Title: name}, nil
}

func (c *commands) seat(id session.ID) *forkSeat {
	c.forkMu.Lock()
	defer c.forkMu.Unlock()
	s, ok := c.forks[id]
	if !ok {
		s = &forkSeat{}
		c.forks[id] = s
	}
	return s
}

// countForks is the number of stored forks of src, listed in its workspace.
func (c *commands) countForks(ctx context.Context, src session.ID, cwd string) (int, error) {
	n := 0
	for q := (store.Query{Cwd: cwd, Limit: store.MaxPage}); ; {
		page, err := c.o.Store.List(ctx, q)
		if err != nil {
			return 0, err
		}
		for _, s := range page.Summaries {
			if s.Header.ForkSource == string(src) {
				n++
			}
		}
		if page.Next == "" {
			return n, nil
		}
		q.Cursor = page.Next
	}
}

// lastCompleted is the end seq of the last turn that completed.
func lastCompleted(hdr session.Header, evs []event.Event) (event.Seq, bool) {
	idx := views.Refold(views.TurnIndexView(), hdr, evs)
	for i := len(idx.Turns) - 1; i >= 0; i-- {
		if t := idx.Turns[i]; t.Settled && t.Reason == event.ReasonCompleted {
			return t.End, true
		}
	}
	return 0, false
}

func forkTitle(parent string, n int) string {
	if parent = title.Normalize(parent, 0); parent == "" {
		parent = "Untitled"
	}
	return title.Normalize(fmt.Sprintf("%s (fork %d)", parent, n), 0)
}

// writeTitle appends the fork's session/title at seq, the child's first own event.
func writeTitle(ctx context.Context, w store.Writer, seq event.Seq, name string) error {
	d, err := title.TitleType.Draft(title.TitlePayload{Title: name, Source: title.SourceUser})
	if err != nil {
		return err
	}
	rec, err := d.Stamp(seq, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	if err := w.Append(ctx, store.Batch{First: seq, Records: []store.Record{rec}}); err != nil {
		return err
	}
	return w.Flush(ctx)
}
