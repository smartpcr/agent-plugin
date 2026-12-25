package webhook

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/ident"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
)

// SourceWebhook is the source of the first message of a session a delivery started.
const SourceWebhook = "webhook"

// Runtime matches verified deliveries to rules.
type Runtime interface {
	// Dispatch records d and runs the rules it matches, in configuration order, up
	// to the first that starts the delivery's one session or fails; they run after it
	// returns. accepted is false, with no error, for a duplicate. The errors are ErrDelivery, ErrRate, ErrClosed and the store's.
	Dispatch(ctx context.Context, d Delivery) (accepted bool, err error)
	// Records are the deliveries kept, newest first.
	Records(page Page) ([]Record, error)
}

type runtime struct {
	cfg        Config
	owner      *cordis.Context
	agents     agent.Registry
	sessions   session.Service
	presets    *agentpreset.Registry
	titles     *title.Service
	workspaces func(context.Context) (*workspace.Registry, error)
	records    *records
	slots      chan struct{}

	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex // guards closed against a late work.Add
	closed bool
	work   sync.WaitGroup
	// settled, when set, is called after a delivery's rules have run (tests).
	settled func()
}

// close stops the rules still running, records them as interrupted and waits.
func (r *runtime) close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.cancel()
	r.work.Wait()
}

func (r *runtime) begin() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.work.Add(1)
	return true
}

func (r *runtime) Records(page Page) ([]Record, error) {
	return r.records.page(context.WithoutCancel(r.ctx), page)
}

func (r *runtime) Dispatch(ctx context.Context, d Delivery) (bool, error) {
	if !ValidName(d.Kind) || !ValidName(d.Source) || !idRule.MatchString(d.ID) || !eventRule.MatchString(d.Event) {
		return false, fmt.Errorf("%w: its kind, source, id or event", ErrDelivery)
	}
	payload, err := parsePayload(d.Payload)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrDelivery, err)
	}
	if !r.begin() {
		return false, ErrClosed
	}
	var rules []Rule
	for _, rule := range r.cfg.Rules {
		if rule.matches(d, payload) {
			rules = append(rules, rule)
		}
	}
	// The runtime that had the delivery may have died since this one started.
	if err := r.records.recoverKey(ctx, d, r.resolve); err != nil {
		r.work.Done()
		return false, err
	}
	accepted, reserved, err := r.records.admit(ctx, d, len(rules) > 0)
	if err != nil || !accepted || len(rules) == 0 {
		r.work.Done()
		return accepted, err
	}
	go func() {
		defer r.work.Done()
		r.run(d, payload, rules, reserved)
	}()
	return true, nil
}

// run runs the matched rules in configuration order. The first that starts a
// session or fails is the last, so one delivery starts at most one session
// (INV-M5-13); a command that asked for nothing passes to the next rule. reserved
// is the session an earlier attempt left unresolved: no rule runs until it is.
func (r *runtime) run(d Delivery, payload map[string]any, rules []Rule, reserved *Outcome) {
	var done []Outcome
	end := func(rule string, id session.ID, err error) {
		o := Outcome{Rule: rule, Session: id}
		if err != nil {
			o.Category = categoryOf(r.ctx, err)
			r.owner.Logger().Warnf("%s: rule %q for delivery %s/%s started no session (%s): %v", Name, rule, d.Source, d.ID, o.Category, err)
		}
		done = append(done, o)
	}
	if reserved != nil {
		if started, err := r.resolve(reserved.Session); started {
			end(reserved.Rule, reserved.Session, nil)
			rules, reserved = nil, nil
		} else if err != nil {
			end(reserved.Rule, "", fmt.Errorf("session %s of an earlier attempt: %w", reserved.Session, err))
			rules = nil
		} else {
			reserved = nil
		}
	}
	for _, rule := range rules {
		id, left, err := r.rule(d, payload, rule)
		end(rule.ID, id, err)
		if left != "" {
			reserved = &Outcome{Rule: rule.ID, Session: left}
		}
		if id != "" || err != nil {
			break
		}
	}
	// A record that cannot be written stays received with its reserved session: a
	// redelivery is a duplicate while this runtime runs, and is resolved after.
	if err := r.records.note(context.WithoutCancel(r.ctx), d, done, reserved); err != nil {
		r.owner.Logger().Errorf("%s: the record of delivery %s/%s: %v", Name, d.Source, d.ID, err)
	}
	r.mu.Lock()
	settled := r.settled
	r.mu.Unlock()
	if settled != nil {
		settled()
	}
}

// undoTimeout bounds the cleanup of a session that did not start.
const undoTimeout = 10 * time.Second

// resolve reports whether the reserved session id got a prompt. One that did not
// is detached and deleted, so that the next attempt's is the only one; an error
// means that it may still exist.
func (r *runtime) resolve(id session.ID) (started bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), undoTimeout)
	defer cancel()
	log, release, err := r.sessions.OpenRead(ctx, id)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	evs, err := log.Read(ctx, 0, 0)
	release()
	if err != nil {
		return false, err
	}
	// The send of a prompt is durable as its splice into the inbox, which precedes
	// its user/message. Creation can splice in other input, such as a workdir notice.
	for _, ev := range evs {
		if ev.Type() != agent.SplicedType.Name() {
			continue
		}
		s, err := agent.SplicedType.As(ev)
		if err != nil {
			return false, fmt.Errorf("the inbox of session %s at seq %d: %w", id, ev.Seq(), err)
		}
		if slices.ContainsFunc(s.Inserted, func(m agent.InboxMessage) bool { return m.Source == SourceWebhook }) {
			return true, nil
		}
	}
	reg, err := r.workspaces(ctx)
	if err != nil {
		return false, err
	}
	if err := reg.Detach(ctx, id); err != nil {
		return false, err
	}
	return false, r.sessions.Delete(ctx, id)
}

// failure is an error with the category it is recorded under.
type failure struct {
	category Category
	err      error
}

func (f *failure) Error() string { return f.err.Error() }
func (f *failure) Unwrap() error { return f.err }

func fail(c Category, err error) error { return &failure{c, err} }

func categoryOf(run context.Context, err error) Category {
	var f *failure
	switch {
	case run.Err() != nil:
		return Interrupted
	case errors.Is(err, context.DeadlineExceeded):
		return TimedOut
	case errors.As(err, &f):
		return f.category
	}
	return SessionUnavailable
}

// rule runs one rule. No session with no error is a command that asked for
// nothing; left is a session that did not start and could not be removed.
func (r *runtime) rule(d Delivery, payload map[string]any, rule Rule) (id, left session.ID, err error) {
	ctx, cancel := context.WithTimeout(r.ctx, r.cfg.RuleTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	s := rule.Session
	if s == nil {
		var err error
		if s, err = r.command(ctx, rule, d); err != nil || s == nil {
			return "", "", err
		}
	}
	text, err := compose(*s, d, payload)
	if err != nil {
		return "", "", fail(IncludeRefused, err)
	}
	select {
	case r.slots <- struct{}{}:
	default:
		return "", "", fail(Capacity, fmt.Errorf("%d webhook sessions are running", r.cfg.MaxActive))
	}
	id = newID()
	a, err := r.start(ctx, id, *s, text, "webhook:"+d.Source+"/"+rule.ID, func() error {
		return r.records.reserve(ctx, d, Outcome{Rule: rule.ID, Session: id})
	})
	if err != nil {
		<-r.slots
		// A send can fail after its prompt was kept; then the session is the delivery's.
		started, rerr := r.resolve(id)
		if started {
			// Its agent is gone and discarded the prompt, and a redelivery is a
			// duplicate: this line is all that says the session does nothing.
			r.owner.Logger().Errorf("%s: rule %q for delivery %s/%s kept its prompt in session %s but could not run it: %v", Name, rule.ID, d.Source, d.ID, id, err)
			return id, "", nil
		}
		if rerr != nil {
			left = id
		}
		return "", left, errors.Join(err, rerr)
	}
	r.work.Add(1) // run holds one, so the group is not at zero
	go func() {
		defer r.work.Done()
		defer func() { <-r.slots }()
		_ = agent.WaitIdle(r.ctx, a)
	}()
	return id, "", nil
}

// command runs rule's program and reads the session request it prints.
func (r *runtime) command(ctx context.Context, rule Rule, d Delivery) (*Session, error) {
	svc, ok := hooks.Key.Lookup(r.owner)
	if !ok || svc == nil {
		return nil, fail(RunnerUnavailable, errors.New("a command rule needs the x.hooks component"))
	}
	in, err := json.Marshal(d)
	if err != nil {
		return nil, fail(CommandFailed, err)
	}
	out, _ := svc.Run(ctx, hooks.Command{Argv: rule.Command, Unconfined: true}, in, hooks.RunOptions{Timeout: r.cfg.RuleTimeout, Raw: true})
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case out.Failure != "":
		return nil, fail(CommandFailed, fmt.Errorf("%s: %s", out.Failure, out.Detail))
	case out.Exit == nil || *out.Exit != 0:
		return nil, fail(CommandFailed, errors.New("the command did not exit 0"))
	}
	text := bytes.TrimSpace([]byte(out.Context))
	if len(text) == 0 {
		return nil, nil
	}
	var s *Session
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fail(CommandOutput, fmt.Errorf("the command did not print a session request: %w", err))
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) || s == nil {
		return nil, fail(CommandOutput, errors.New("the command did not print one session request"))
	}
	if err := s.check(r.cfg.AllowedPresets); errors.Is(err, errPermission) {
		return nil, fail(PermissionRefused, err)
	} else if err != nil {
		return nil, fail(CommandOutput, err)
	}
	return s, nil
}

// start creates session id as s asks and sends it text. reserve runs before the
// session exists, and its error creates none. An error leaves no agent behind; the
// stored session is the caller's to resolve.
func (r *runtime) start(ctx context.Context, id session.ID, s Session, text, by string, reserve func() error) (_ agent.Agent, err error) {
	preset := s.Preset
	if preset == "" {
		preset = r.presets.Default()
	}
	if info, err := r.presets.Resolve(preset); err != nil {
		return nil, fail(PresetUnavailable, err)
	} else if info.Broken != "" {
		return nil, fail(PresetUnavailable, fmt.Errorf("agent preset %q: %s", preset, info.Broken))
	}
	// The preset table is an operator's entry that no shipped profile mounts, so it is
	// looked up here: without it a rule is refused, never started unrestricted.
	perms, ok := permission.Key.Lookup(r.owner)
	if !ok || perms == nil {
		return nil, fail(PermissionRefused, errors.New("a webhook session needs the "+permission.Name+" component"))
	}
	if _, ok := perms.Lookup(s.permission()); !ok {
		return nil, fail(PermissionRefused, fmt.Errorf("there is no permission preset %q", s.permission()))
	}
	reg, err := r.workspaces(ctx)
	if err != nil {
		return nil, err
	}
	find := reg.Get
	if filepath.IsAbs(s.Workspace) {
		find = reg.ByPath
	}
	ws, err := find(ctx, s.Workspace)
	if err != nil {
		return nil, fail(WorkspaceUnknown, err)
	}
	if err := reserve(); err != nil {
		return nil, err
	}
	h, err := r.agents.Create(r.owner, agent.CreateOptions{Session: id, Preset: preset, Cwd: ws.Path, Model: s.Model, Setup: r.setup(ctx, preset)})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
			defer cancel()
			err = errors.Join(err, h.Dispose(undo))
		}
	}()
	a := h.Agent()
	if err := reg.Attach(ctx, ws.ID, id); err != nil {
		return nil, err
	}
	if s.Model.Route != "" {
		if _, err := agent.SelectModel(ctx, a, s.Model); err != nil {
			return nil, err
		}
	}
	if _, err := perms.Set(ctx, a.Ref(), s.permission(), approval.By{Principal: Name}); err != nil {
		return nil, fail(PermissionRefused, err)
	}
	if s.Title != "" {
		if _, err := r.titles.Rename(ctx, id, s.Title); err != nil {
			return nil, err
		}
	}
	m := agent.InboxMessage{ID: ident.New(), Source: SourceWebhook, By: by, Text: text}
	if _, err := agent.Send(ctx, a, agent.ListNextTurn, m); err != nil {
		if err := r.retryFlush(a, m.ID, err); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// retryFlush completes a send of prompt id that failed with sendErr after the
// prompt was queued: the agent runs it once it is durable. The rule's time may be
// what ran out, so the retry has its own. It has to come before the agent is
// disposed, which discards what is queued.
func (r *runtime) retryFlush(a agent.Agent, id string, sendErr error) error {
	in, ok := agent.InboxOf(a)
	if !ok {
		return sendErr
	}
	if _, queued := in.Seen(id); !queued {
		return sendErr
	}
	ctx, cancel := context.WithTimeout(r.ctx, undoTimeout)
	defer cancel()
	if err := in.Sync(ctx); err != nil {
		return errors.Join(sendErr, err)
	}
	return nil
}

// newID is a session id as the other session creators mint them.
func newID() session.ID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return session.ID("ses_" + hex.EncodeToString(b[:]))
}

// setup binds the agent preset and no answerer: the session is unattended, so an
// approval or a question in it ends unavailable.
func (r *runtime) setup(ctx context.Context, preset string) agent.SetupFunc {
	return func(sc *cordis.Context, a agent.Agent) (func() error, error) {
		s, live := r.sessions.Get(a.Ref().Session)
		own, ok := a.(interface{ OwnScope() *scope.Scope })
		if !live || !ok {
			return nil, errors.New("webhook: the agent's scope or session cannot be bound to a preset")
		}
		_, err := r.presets.Bind(ctx, agentpreset.Target{Session: s, Scope: own.OwnScope(), Owner: sc}, preset, agentpreset.CauseCreate)
		return nil, err
	}
}
