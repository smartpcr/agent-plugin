// Package goaltools is tool.goal (DH-D-JOBS-7): get_goal, create_goal and
// update_goal over the goal service, with the model's authority checked when
// the call runs. A delegated agent changes nothing; create, edit and pause
// need a human turn; complete needs a human turn or a round of the goal;
// blocked needs a human turn or a round after BlockedAfterConsecutiveRounds
// rounds; resume is the user's. A turn a schedule opened is not a human turn.
package goaltools

import (
	"context"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The model-facing names.
const (
	GetName    = "get_goal"
	CreateName = "create_goal"
	UpdateName = "update_goal"
)

// Config is goaltools.Config.
type Config struct {
	// BlockedAfterConsecutiveRounds is how many consecutive goal rounds must
	// have run before the model may report the goal blocked in a round.
	BlockedAfterConsecutiveRounds int `json:"blockedAfterConsecutiveRounds"`
}

// DefaultConfig is the shipped configuration: blocked after 3 rounds.
func DefaultConfig() Config { return Config{BlockedAfterConsecutiveRounds: 3} }

// ClosingInstruction is added to a terminal report made in a goal round.
const ClosingInstruction = "The goal is %s. End this round now with a short final answer; start no new work."

// Depth is a live agent's delegation depth.
type Depth func(agent.Ref) (int, error)

// Set is the three tools over one service.
type Set struct {
	cfg   Config
	svc   *goal.Service
	depth Depth
	turns *Turns
}

// New is the tool set over svc; depth finds a caller's delegation depth and
// turns what opened its turn.
func New(cfg Config, svc *goal.Service, depth Depth, turns *Turns) *Set {
	if cfg.BlockedAfterConsecutiveRounds <= 0 {
		cfg.BlockedAfterConsecutiveRounds = DefaultConfig().BlockedAfterConsecutiveRounds
	}
	return &Set{cfg: cfg, svc: svc, depth: depth, turns: turns}
}

// GetIn is get_goal's input.
type GetIn struct{}

// CreateIn is create_goal's input.
type CreateIn struct {
	Objective     string `json:"objective"`
	MaxGoalRounds int    `json:"max_goal_rounds,omitempty"`
}

// UpdateIn is update_goal's input. An empty objective, reason or summary is
// absent; a field the action does not use is ignored.
type UpdateIn struct {
	GoalID        string `json:"goal_id"`
	Revision      int64  `json:"revision"`
	Action        string `json:"action"`
	Objective     string `json:"objective,omitempty"`
	MaxGoalRounds int    `json:"max_goal_rounds,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Summary       string `json:"summary,omitempty"`
}

// Out is every goal tool's result: the goal, or null, and for a terminal
// report in a goal round the closing instruction.
type Out struct {
	Goal        *goal.View `json:"goal"`
	Instruction string     `json:"instruction,omitempty"`
}

func forbidden(format string, a ...any) error { return herr.Newf(goal.CodeForbidden, format, a...) }

// Get is get_goal's body.
func (s *Set) Get(ctx context.Context, _ GetIn, run tools.Run) (Out, error) {
	v, ok, err := s.svc.Get(ctx, run.Agent)
	if err != nil || !ok {
		return Out{}, err
	}
	return Out{Goal: &v}, nil
}

// undelegated refuses a delegated caller.
func (s *Set) undelegated(ref agent.Ref) error {
	d, err := s.depth(ref)
	if err != nil {
		return err
	}
	if d > 0 {
		return forbidden("a delegated agent cannot change the goal")
	}
	return nil
}

// Create is create_goal's body: a human turn only.
func (s *Set) Create(ctx context.Context, in CreateIn, run tools.Run) (Out, error) {
	if err := s.undelegated(run.Agent); err != nil {
		return Out{}, err
	}
	if !s.turns.Of(run.Agent).Human {
		return Out{}, forbidden("a goal is created only in a turn the user opened")
	}
	if in.MaxGoalRounds < 0 {
		return Out{}, herr.New(goal.CodeInvalid, "max_goal_rounds is negative")
	}
	v, err := s.svc.Create(ctx, run.Agent, goal.Model, goal.CreateRequest{Objective: in.Objective, MaxRounds: in.MaxGoalRounds})
	if err != nil {
		return Out{}, err
	}
	return Out{Goal: &v}, nil
}

// Update is update_goal's body.
func (s *Set) Update(ctx context.Context, in UpdateIn, run tools.Run) (Out, error) {
	if err := s.undelegated(run.Agent); err != nil {
		return Out{}, err
	}
	turn := s.turns.Of(run.Agent)
	round := turn.Round != nil && turn.Round.ID == in.GoalID
	op := goal.Operation{Op: goal.Op(in.Action)}
	switch op.Op {
	case goal.OpEdit:
		if !turn.Human {
			return Out{}, forbidden("the goal is edited only in a turn the user opened")
		}
		op.Objective = in.Objective
		if in.MaxGoalRounds < 0 {
			return Out{}, herr.New(goal.CodeInvalid, "max_goal_rounds is negative")
		}
		if in.MaxGoalRounds > 0 {
			n := in.MaxGoalRounds
			op.MaxRounds = &n
		}
	case goal.OpPause:
		if !turn.Human {
			return Out{}, forbidden("the goal is paused only in a turn the user opened")
		}
	case goal.OpResume:
		return Out{}, forbidden("resuming a goal is the user's: ask them to run /goal resume")
	case goal.OpComplete:
		if !turn.Human && !round {
			return Out{}, forbidden("the goal is completed only in a turn the user opened or in one of its rounds")
		}
		op.Evidence = in.Summary
	case goal.OpBlock:
		if !turn.Human {
			if !round {
				return Out{}, forbidden("the goal is reported blocked only in a turn the user opened or in one of its rounds")
			}
			v, ok, err := s.svc.Get(ctx, run.Agent)
			if err != nil {
				return Out{}, err
			}
			if ok && v.Streak < s.cfg.BlockedAfterConsecutiveRounds {
				return Out{}, forbidden("the goal can be reported blocked after %d consecutive rounds; %d have run",
					s.cfg.BlockedAfterConsecutiveRounds, v.Streak)
			}
		}
		op.Code, op.Reason = goal.BlockModelReported, strings.TrimSpace(in.Reason)
	default:
		return Out{}, herr.Newf(goal.CodeInvalid, "action %q is not edit, pause, resume, complete or blocked", in.Action)
	}
	v, err := s.svc.Update(ctx, run.Agent, goal.Model, goal.Ref{ID: in.GoalID, Revision: in.Revision}, op)
	if err != nil {
		return Out{}, err
	}
	out := Out{Goal: &v}
	if round && !turn.Human && (op.Op == goal.OpComplete || op.Op == goal.OpBlock) {
		out.Instruction = fmt.Sprintf(ClosingInstruction, v.Phase)
	}
	return out, nil
}

// Declarations are the three tools; the two that change the goal are the
// model's only (Reach direct).
func (s *Set) Declarations() []*tools.Declaration {
	free := tools.Free
	return []*tools.Declaration{
		tools.Define(tools.Spec[GetIn, Out]{Name: GetName,
			Description: "Show this session's goal, or null when there is none.",
			Run:         s.Get, Overlap: func(GetIn) tools.Overlap { return free },
			Effects: []tools.Effect{tools.EffectNone}}),
		tools.Define(tools.Spec[CreateIn, Out]{Name: CreateName,
			Description: "Create and arm a goal the session keeps working on round by round. Only when the user asked for it in this turn.",
			Run:         s.Create, Reach: tools.ReachDirect, Effects: []tools.Effect{tools.EffectSession}}),
		tools.Define(tools.Spec[UpdateIn, Out]{Name: UpdateName,
			Description: "Change the goal at exactly goal_id and revision: action edit (objective, max_goal_rounds), pause, " +
				"complete (summary: what shows it is done) or blocked (reason). Resuming is the user's.",
			Run: s.Update, Reach: tools.ReachDirect, Effects: []tools.Effect{tools.EffectSession}}),
	}
}
