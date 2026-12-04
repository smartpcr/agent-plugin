package goal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Config is goal.Config (UP-CFG-dsh-goal).
type Config struct {
	DefaultMaxRounds   int           `json:"defaultMaxRounds,omitempty"`
	DefaultMaxTokens   int64         `json:"defaultMaxTokens,omitempty"`
	DefaultMaxDuration time.Duration `json:"defaultMaxDuration,omitempty"`
	MaxObjectiveBytes  int           `json:"maxObjectiveBytes,omitempty"`
}

// DefaultConfig is the shipped configuration: 256 rounds, no token or time
// budget, objectives of at most 8 KiB.
func DefaultConfig() Config {
	return Config{DefaultMaxRounds: 256, MaxObjectiveBytes: 8192}
}

// WithDefaults is c with each zero round or size limit set to DefaultConfig's;
// the token and time budgets default to none.
func (c Config) WithDefaults() Config {
	d := DefaultConfig()
	if c.DefaultMaxRounds == 0 {
		c.DefaultMaxRounds = d.DefaultMaxRounds
	}
	if c.MaxObjectiveBytes == 0 {
		c.MaxObjectiveBytes = d.MaxObjectiveBytes
	}
	return c
}

// Authority is who asks for a change: a person (an owner principal, through
// /goal, the panel, the SDK or the command line) or the model through the goal
// tools, whose turn the tools have already checked.
type Authority struct {
	Person    bool
	Principal string
}

// Model is the model's authority.
var Model = Authority{}

// Ref names the exact goal revision a mutation changes.
type Ref struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

// CreateRequest is a new goal. A zero budget takes the configured default.
type CreateRequest struct {
	Objective   string
	MaxRounds   int
	MaxTokens   int64
	MaxDuration time.Duration
}

// Op is an update operation.
type Op string

// The operations.
const (
	OpCreate   Op = "create"
	OpEdit     Op = "edit"
	OpPause    Op = "pause"
	OpResume   Op = "resume"
	OpComplete Op = "complete"
	OpBlock    Op = "blocked"
	OpClear    Op = "clear"
)

// Operation is one update. Edit changes the fields that are set; Block
// records Code (model-reported when empty) and Reason.
type Operation struct {
	Op          Op
	Objective   string
	MaxRounds   *int
	MaxTokens   *int64
	MaxDuration *time.Duration
	Code        string
	Reason      string
	// Evidence is what a completion reports as done; a Completing listener
	// reads it.
	Evidence string
}

// CompletingRequest is goal.Completing's request: the agent, its goal before
// the completion and the evidence the caller gave.
type CompletingRequest struct {
	Agent    agent.Ref
	View     View
	Evidence string
	By       Authority
}

// CompletingDecision is Accept or Reject.
type CompletingDecision interface{ completing() }

// Accept lets the completion be recorded.
type Accept struct{}

// Reject refuses the completion with Reason; the goal is unchanged.
type Reject struct{ Reason string }

func (Accept) completing() {}
func (Reject) completing() {}

// Completing is the goal.Completing interception (DH-ADR-JOBS-10): an around
// point asked before a completion is appended, so a deployment can veto it.
// With no listener a completion is accepted.
var Completing = cordis.NewAround[CompletingRequest, CompletingDecision]("goal/completing")

// View is the current goal as callers see it.
type View struct {
	ID            string   `json:"id"`
	Revision      int64    `json:"revision"`
	Objective     string   `json:"objective"`
	Phase         Phase    `json:"phase"`
	Blocked       *Blocker `json:"blockedReason,omitempty"`
	MaxRounds     int      `json:"maxRounds"`
	MaxTokens     int64    `json:"maxTokens,omitempty"`
	MaxDurationMs int64    `json:"maxDurationMs,omitempty"`
	// Rounds is how many rounds have entered the log.
	Rounds int `json:"rounds"`
	// Streak is the consecutive rounds since the last human message.
	Streak int  `json:"consecutiveRounds"`
	Armed  bool `json:"armed"`
	// Tokens is what the goal's rounds have spent.
	Tokens int64 `json:"tokensUsed,omitempty"`
	// BudgetRun is the consecutive rounds that ended on the turn budget.
	BudgetRun int `json:"budgetRounds,omitempty"`
	// End is how round EndedRound, the latest to end, ended; nil before one
	// has.
	End        *event.Reason `json:"lastRoundEnd,omitempty"`
	EndedRound int           `json:"lastRound,omitempty"`
	// InRound is set while a round's turn is open.
	InRound bool `json:"inRound,omitempty"`
}

// Ref is v's {id, revision}.
func (v View) Ref() Ref { return Ref{ID: v.ID, Revision: v.Revision} }

// ChangedNotice is goal.Changed: the operation, the agent and the goal after
// the append; Cleared when the goal was cleared. An arming change alone
// (resuming an active goal) is a notice too.
type ChangedNotice struct {
	Operation Op
	Ref       agent.Ref
	View      View
	Cleared   bool
}

// Sessions finds a live session; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Service is goal.Key: the goal of each live session, its compare-and-set
// mutations and the in-memory arming.
type Service struct {
	cfg      Config
	reg      *views.Registry
	h        views.Handle[State]
	sessions Sessions
	// NewID makes a goal id; tests replace it.
	NewID func() string
	// around is the context Completing is asked through; nil asks no one.
	around *cordis.Context

	mu    sync.Mutex
	armed map[agent.Ref]bool
	subs  map[int]func(ChangedNotice)
	next  int
}

// New is the service over the live sessions, registering the goal fold on
// reg.
func New(cfg Config, reg *views.Registry, sessions Sessions) (*Service, error) {
	h, err := views.Ensure(reg, Fold())
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg.WithDefaults(), reg: reg, h: h, sessions: sessions, NewID: newID,
		armed: map[agent.Ref]bool{}, subs: map[int]func(ChangedNotice){}}, nil
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "goal_" + hex.EncodeToString(b[:])
}

// Bind has the service ask goal.Completing through ctx.
func (s *Service) Bind(ctx *cordis.Context) { s.around = ctx }

// completing asks goal.Completing about completing ref's goal at at.
func (s *Service) completing(ctx context.Context, ref agent.Ref, by Authority, at Ref, evidence string) error {
	if s.around == nil {
		return nil
	}
	v, ok, err := s.Get(ctx, ref)
	if err != nil || !ok || v.Ref() != at || v.Phase == PhaseComplete {
		// Not this goal: the compare-and-set reports it.
		return err
	}
	d, err := Completing.Around(s.around, CompletingRequest{Agent: ref, View: v, Evidence: evidence, By: by},
		func(CompletingRequest) (CompletingDecision, error) { return Accept{}, nil })
	if err != nil {
		return herr.Wrap(CodeRejected, err, "a goal.Completing listener failed")
	}
	if r, ok := d.(Reject); ok {
		return herr.Newf(CodeRejected, "the completion was rejected: %s", r.Reason)
	}
	return nil
}

// Config is the service's configuration.
func (s *Service) Config() Config { return s.cfg }

// OnChanged calls fn after each change, outside the service's lock; the
// returned function stops it.
func (s *Service) OnChanged(fn func(ChangedNotice)) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.next
	s.next++
	s.subs[id] = fn
	return func() {
		s.mu.Lock()
		delete(s.subs, id)
		s.mu.Unlock()
	}
}

func (s *Service) notify(n ChangedNotice) {
	s.mu.Lock()
	fns := make([]func(ChangedNotice), 0, len(s.subs))
	for _, fn := range s.subs {
		fns = append(fns, fn)
	}
	s.mu.Unlock()
	for _, fn := range fns {
		fn(n)
	}
}

// Armed reports whether ref's goal may open its next round by itself.
func (s *Service) Armed(ref agent.Ref) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.armed[ref]
}

// Disarm stops ref's goal from opening rounds by itself; its phase is
// unchanged.
func (s *Service) Disarm(ref agent.Ref) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.armed, ref)
}

// State is the goal fold of ref's session; a corrupt fold is
// goal/state-corrupt.
func (s *Service) State(ctx context.Context, ref agent.Ref) (State, error) {
	_, st, err := s.state(ctx, ref)
	return st, err
}

func (s *Service) state(ctx context.Context, ref agent.Ref) (session.Session, State, error) {
	sess, ok := s.sessions.Get(ref.Session)
	if !ok || sess == nil {
		return nil, State{}, herr.Newf(CodeNoSession, "session %s is not live here", ref.Session)
	}
	st, err := s.read(ctx, sess)
	return sess, st, err
}

func (s *Service) read(ctx context.Context, sess session.ReadSession) (State, error) {
	snap, err := s.reg.Read(ctx, sess, FoldKey)
	if err != nil {
		return State{}, err
	}
	st, err := s.h.Get(snap)
	if err != nil {
		return State{}, err
	}
	if st.Corrupt != "" {
		return State{}, herr.Newf(CodeStateCorrupt, "%s", st.Corrupt)
	}
	return st, nil
}

// Stored is the goal of stored session sess, live here or not, as its log
// holds it: what a page shows before the session is resumed. A session that
// is not live has no armed agent.
func (s *Service) Stored(ctx context.Context, sess session.ReadSession, ref agent.Ref) (View, bool, error) {
	st, err := s.read(ctx, sess)
	if err != nil || st.Goal == nil {
		return View{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.view(ref, st), true, nil
}

func (s *Service) view(ref agent.Ref, st State) View {
	g := st.Goal
	return View{ID: g.ID, Revision: g.Revision, Objective: g.Objective, Phase: g.Phase, Blocked: g.Blocked,
		MaxRounds: g.MaxRounds, MaxTokens: g.MaxTokens, MaxDurationMs: g.MaxDurationMs,
		Rounds: st.Rounds, Streak: st.Streak, Armed: s.armed[ref], Tokens: st.Tokens, BudgetRun: st.BudgetRun,
		End: st.End, EndedRound: st.EndedRound, InRound: st.InRound}
}

// Get is ref's current goal; ok is false when there is none.
func (s *Service) Get(ctx context.Context, ref agent.Ref) (View, bool, error) {
	_, st, err := s.state(ctx, ref)
	if err != nil || st.Goal == nil {
		return View{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.view(ref, st), true, nil
}

func (s *Service) objective(o string) (string, error) {
	o = strings.TrimSpace(o)
	if o == "" {
		return "", herr.New(CodeInvalid, "the objective is empty")
	}
	if len(o) > s.cfg.MaxObjectiveBytes {
		return "", herr.Newf(CodeInvalid, "the objective is %d bytes, more than %d", len(o), s.cfg.MaxObjectiveBytes)
	}
	return o, nil
}

// Create makes and arms ref's goal. A goal that is current and not complete
// is goal/exists.
func (s *Service) Create(ctx context.Context, ref agent.Ref, by Authority, r CreateRequest) (View, error) {
	obj, err := s.objective(r.Objective)
	if err != nil {
		return View{}, err
	}
	if r.MaxRounds < 0 || r.MaxTokens < 0 || r.MaxDuration < 0 {
		return View{}, herr.New(CodeInvalid, "a budget is negative")
	}
	c := Change{Revision: 1, Objective: obj, Phase: PhaseActive, MaxRounds: r.MaxRounds, MaxTokens: r.MaxTokens,
		MaxDurationMs: r.MaxDuration.Milliseconds()}
	if c.MaxRounds == 0 {
		c.MaxRounds = s.cfg.DefaultMaxRounds
	}
	if c.MaxTokens == 0 {
		c.MaxTokens = s.cfg.DefaultMaxTokens
	}
	if c.MaxDurationMs == 0 {
		c.MaxDurationMs = s.cfg.DefaultMaxDuration.Milliseconds()
	}
	return s.mutate(ctx, ref, OpCreate, func(st State) (Change, bool, error) {
		if st.Goal != nil && st.Goal.Phase != PhaseComplete {
			return Change{}, false, herr.Newf(CodeExists, "goal %s is %s", st.Goal.ID, st.Goal.Phase)
		}
		c.ID = s.NewID()
		return c, true, nil
	})
}

// Update applies op to ref's goal at exactly at; any other revision is
// goal/stale. Resuming is a person's (goal/forbidden for the model); a person
// resuming an active, disarmed goal arms it without a change.
func (s *Service) Update(ctx context.Context, ref agent.Ref, by Authority, at Ref, op Operation) (View, error) {
	if op.Op == OpResume && !by.Person {
		return View{}, herr.New(CodeForbidden, "resuming a goal is the user's")
	}
	if op.Op == OpComplete {
		if err := s.completing(ctx, ref, by, at, strings.TrimSpace(op.Evidence)); err != nil {
			return View{}, err
		}
	}
	var obj string
	if op.Op == OpEdit && strings.TrimSpace(op.Objective) != "" {
		var err error
		if obj, err = s.objective(op.Objective); err != nil {
			return View{}, err
		}
	}
	return s.mutate(ctx, ref, op.Op, func(st State) (Change, bool, error) {
		g := st.Goal
		if g == nil {
			if st.Last != nil && st.Last.ID == at.ID {
				return Change{}, false, herr.Newf(CodeStale, "goal %s was cleared", at.ID)
			}
			return Change{}, false, herr.New(CodeNone, "the session has no goal")
		}
		if at.ID != g.ID || at.Revision != g.Revision {
			return Change{}, false, herr.Newf(CodeStale, "goal %s is at revision %d, not %s@%d", g.ID, g.Revision,
				at.ID, at.Revision)
		}
		c := *g
		c.Revision++
		bad := func() (Change, bool, error) {
			return Change{}, false, herr.Newf(CodeTransition, "%s does not apply to a %s goal", op.Op, g.Phase)
		}
		switch op.Op {
		case OpEdit:
			if g.Phase == PhaseComplete {
				return bad()
			}
			if obj != "" {
				c.Objective = obj
			}
			if op.MaxRounds != nil {
				c.MaxRounds = *op.MaxRounds
			}
			if op.MaxTokens != nil {
				c.MaxTokens = *op.MaxTokens
			}
			if op.MaxDuration != nil {
				c.MaxDurationMs = op.MaxDuration.Milliseconds()
			}
			if c.MaxRounds < 0 || c.MaxTokens < 0 || c.MaxDurationMs < 0 {
				return Change{}, false, herr.New(CodeInvalid, "a budget is negative")
			}
		case OpPause:
			if g.Phase != PhaseActive && g.Phase != PhaseBlocked {
				return bad()
			}
			c.Phase, c.Blocked = PhasePaused, nil
		case OpResume:
			switch g.Phase {
			case PhaseActive:
				return Change{}, false, nil
			case PhasePaused, PhaseBlocked:
				c.Phase, c.Blocked = PhaseActive, nil
			default:
				return bad()
			}
		case OpComplete:
			if g.Phase == PhaseComplete {
				return bad()
			}
			c.Phase, c.Blocked = PhaseComplete, nil
		case OpBlock:
			if g.Phase != PhaseActive {
				return bad()
			}
			code := op.Code
			if code == "" {
				code = BlockModelReported
			}
			c.Phase, c.Blocked = PhaseBlocked, &Blocker{Code: code, Text: strings.TrimSpace(op.Reason)}
		case OpClear:
			c = Change{ID: g.ID, Revision: g.Revision + 1, Cleared: true}
		default:
			return Change{}, false, herr.Newf(CodeInvalid, "unknown operation %q", op.Op)
		}
		return c, true, nil
	})
}

// mutate reads ref's goal, asks decide for the change and appends it, all
// under the service lock so two callers of this process cannot both pass the
// revision check. It arms on create and resume and disarms on every other
// phase than active.
func (s *Service) mutate(ctx context.Context, ref agent.Ref, op Op, decide func(State) (Change, bool, error)) (View, error) {
	s.mu.Lock()
	sess, st, err := s.state(ctx, ref)
	if err != nil {
		s.mu.Unlock()
		return View{}, err
	}
	c, write, err := decide(st)
	if err != nil {
		s.mu.Unlock()
		return View{}, err
	}
	if write {
		if err := c.validate(); err != nil {
			s.mu.Unlock()
			return View{}, herr.Wrap(CodeInvalid, err, "the goal change is malformed")
		}
		d, err := changeType.Draft(c)
		if err == nil {
			_, err = sess.Append(ctx, d)
		}
		if err != nil {
			s.mu.Unlock()
			return View{}, err
		}
		st = st.apply(c)
	}
	switch {
	case op == OpCreate || op == OpResume:
		s.armed[ref] = true
	case c.Cleared || st.Goal == nil || st.Goal.Phase != PhaseActive:
		delete(s.armed, ref)
	}
	n := ChangedNotice{Operation: op, Ref: ref, Cleared: c.Cleared}
	if st.Goal != nil {
		n.View = s.view(ref, st)
	}
	s.mu.Unlock()
	s.notify(n)
	return n.View, nil
}
