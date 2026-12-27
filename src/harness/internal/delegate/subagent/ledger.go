package subagent

import (
	"context"
	"errors"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Started is subagent/started: a run began in the tree whose root's log
// holds it (A3). It is flushed before the child session exists.
type Started struct {
	Run      string     `json:"run"`
	Child    session.ID `json:"child"`
	Creator  session.ID `json:"creator,omitempty"`
	ToolCall string     `json:"toolCall,omitempty"`
	Name     string     `json:"name"`
	Provider string     `json:"provider"`
	Kind     string     `json:"kind"`
	Depth    int        `json:"depth"`
	Route    string     `json:"route,omitempty"`
	// Continues is the child's previous run, for a run that resumes it
	// (U-K1-4).
	Continues string `json:"continues,omitempty"`
	// Message is the id of the message a follow-up run of an external child
	// takes as its task (Send): a resend of it is that run's, never another.
	Message string `json:"message,omitempty"`
	// Isolation is IsolationWorktree for a run in a worktree of its own.
	Isolation string `json:"isolation,omitempty"`
}

// Settled is subagent/settled: the one end of a run (S5), flushed before the
// run frees its slot (S6) and delivers (S7).
type Settled struct {
	Run        string       `json:"run"`
	Child      session.ID   `json:"child"`
	Stop       StopReason   `json:"stop"`
	Diagnostic string       `json:"diagnostic,omitempty"`
	Output     string       `json:"output,omitempty"`
	Cleanup    CleanupState `json:"cleanup,omitempty"`
	// Usage is the tokens an external child's product reported for the run
	// (DH-D-SUBAGENT-8); absent when it reported none.
	Usage *vocab.Usage `json:"usage,omitempty"`
	// Confined is how the host confirmed an external run's start was confined;
	// absent for a local run.
	Confined Confined `json:"confined,omitempty"`
	// Worktree names the branch and the checkout of an isolated run; absent for
	// one in its creator's directory, or whose worktree could not be made.
	Worktree *Worktree `json:"worktree,omitempty"`
}

// The run kinds of subagent/started.
const (
	KindSpawn  = "spawn"
	KindFork   = "fork"
	KindResume = "resume"
)

// ProviderLocal is the in-process provider's name in the ledger.
const ProviderLocal = "local"

// The ledger events (DH-D-SUBAGENT-2, subagent-team.md §6.2): log-only,
// Detached records in the tree root's log. The names are literals for the
// inventory scan.
var (
	StartedType = event.MustDefine(event.Default(), event.Spec[Started]{Name: "subagent/started", Version: 1,
		Detached: true, NoSources: true,
		Validate: func(s Started) error {
			if s.Run == "" || s.Child == "" || s.Provider == "" || s.Kind == "" || s.Depth < 1 {
				return errors.New("subagent/started: run, child, provider, kind and a depth from 1 are required")
			}
			return nil
		}})
	SettledType = event.MustDefine(event.Default(), event.Spec[Settled]{Name: "subagent/settled", Version: 1,
		Detached: true, NoSources: true,
		Validate: func(s Settled) error {
			if s.Run == "" || s.Child == "" || s.Stop == "" {
				return errors.New("subagent/settled: run, child and stop are required")
			}
			return nil
		}})
)

// LedgerKey is the key of the delegation fold.
const LedgerKey = "delegation"

// Run is one run as the root's ledger records it.
type Run struct {
	Started
	// Settled is set once the run's subagent/settled is folded.
	Settled    bool         `json:"settled,omitempty"`
	Stop       StopReason   `json:"stop,omitempty"`
	Diagnostic string       `json:"diagnostic,omitempty"`
	Cleanup    CleanupState `json:"cleanup,omitempty"`
	Usage      *vocab.Usage `json:"usage,omitempty"`
	Confined   Confined     `json:"confined,omitempty"`
	Worktree   *Worktree    `json:"worktree,omitempty"`
}

// Ledger is the delegation fold of a root's log: every run in start order.
// Records a fork inherited (below the header's InheritedCount) are ignored.
type Ledger struct {
	Inherited event.Seq `json:"inherited,omitempty"`
	Runs      []Run     `json:"runs,omitempty"`
}

// Starts is how many runs the tree ever started: its start-budget count.
func (l Ledger) Starts() int { return len(l.Runs) }

// Running are the runs with no settlement, in start order.
func (l Ledger) Running() []Run {
	var out []Run
	for _, r := range l.Runs {
		if !r.Settled {
			out = append(out, r)
		}
	}
	return out
}

// Usage is the tokens the tree's external children reported, summed over
// its settled runs (DH-D-SUBAGENT-8): what the tree spent outside its own
// sessions.
func (l Ledger) Usage() vocab.Usage {
	var u vocab.Usage
	for _, r := range l.Runs {
		if r.Usage != nil {
			u.Input += r.Usage.Input
			u.CacheRead += r.Usage.CacheRead
			u.CacheWrite += r.Usage.CacheWrite
			u.Output += r.Usage.Output
			u.Total += r.Usage.Total
		}
	}
	return u
}

// Child is the latest subagent/started of child id in this tree (P-19).
func (l Ledger) Child(id session.ID) (Started, bool) {
	for i := len(l.Runs) - 1; i >= 0; i-- {
		if l.Runs[i].Child == id {
			return l.Runs[i].Started, true
		}
	}
	return Started{}, false
}

// Took is the latest run of child id that took the message of id message as
// its task (Started.Message); never one for "".
func (l Ledger) Took(id session.ID, message string) (Run, bool) {
	for i := len(l.Runs) - 1; i >= 0 && message != ""; i-- {
		if r := l.Runs[i]; r.Child == id && r.Message == message {
			return r, true
		}
	}
	return Run{}, false
}

func applyLedger(l Ledger, ev event.Event) (Ledger, bool) {
	if ev.Seq() < l.Inherited {
		return l, false
	}
	switch ev.Type() {
	case StartedType.Name():
		s, err := StartedType.As(ev)
		if err != nil {
			return l, false
		}
		l.Runs = append(slices.Clip(l.Runs), Run{Started: s})
		return l, true
	case SettledType.Name():
		s, err := SettledType.As(ev)
		if err != nil {
			return l, false
		}
		i := slices.IndexFunc(l.Runs, func(r Run) bool { return r.Run == s.Run && !r.Settled })
		if i < 0 {
			return l, false
		}
		l.Runs = slices.Clone(l.Runs)
		r := &l.Runs[i]
		r.Settled, r.Stop, r.Diagnostic, r.Cleanup, r.Usage, r.Confined = true, s.Stop, s.Diagnostic, s.Cleanup, s.Usage, s.Confined
		r.Worktree = s.Worktree
		return l, true
	}
	return l, false
}

// LedgerView is the delegation fold (session-views registration, DH-D-VIEW-1).
func LedgerView() views.Definition[Ledger] {
	return views.Definition[Ledger]{
		Key: LedgerKey, Version: 1, Stored: true, Types: []string{StartedType.Name(), SettledType.Name()},
		Init:  func(h session.Header) Ledger { return Ledger{Inherited: event.Seq(h.InheritedCount)} },
		Apply: applyLedger,
	}
}

// ReadLedger folds the whole log of s.
func ReadLedger(ctx context.Context, s session.ReadSession) (Ledger, error) {
	def := LedgerView()
	l := def.Init(s.Header())
	const page = 256
	for from, n := session.Offset(0), s.Len(); from < n; from += page {
		evs, err := s.Read(ctx, from, page)
		if err != nil {
			return l, err
		}
		for _, ev := range evs {
			l, _ = def.Apply(l, ev)
		}
	}
	return l, nil
}

// Interrupted is the settlement written for a run left open by a host that
// died: whether the child finished is unknown.
func Interrupted(r Run) Settled {
	return Settled{Run: r.Run, Child: r.Child, Stop: StopInterrupted, Cleanup: CleanupOK,
		Diagnostic: "the host exited before the run settled; verify the child's work"}
}
