// Package ralph is x.ralph (C218, DH-D-XHOOKS-6, DH-ADR-XHOOKS-6): the ralph tool
// works toward one objective with a sequence of fresh child agents. A round has no
// conversation to look back on, neither its parent's nor an earlier round's: the
// workspace and one bounded report are all that passes from round to round.
//
// It is a plain Go loop on the subagent seam, not a workflow and not a goal. A
// round's child declares completion itself and nothing checks it; the bounds on
// rounds, time and tokens, and the person reading the result, are the control.
package ralph

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// ToolName is the tool the model calls.
const ToolName = "ralph"

// The defaults of Config.
const (
	DefaultProvider        = "spawn"
	DefaultMaxRounds       = 64
	DefaultMaxHandoffBytes = 16384
	DefaultMaxResultBytes  = 16384
	DefaultRoundRetries    = 1
	DefaultMaxDuration     = 4 * time.Hour
)

// Config is UP-CFG-dsh-tool-ralph. A zero field takes its default.
type Config struct {
	// Provider starts the rounds' children: spawn, or the name of a published
	// subagent.Runner. One that inherits the caller's conversation is refused.
	Provider string `json:"provider,omitempty"`
	// MaxRounds is the most rounds a run may have; a call may ask for fewer.
	MaxRounds int `json:"maxRounds,omitempty"`
	// MaxHandoffBytes bounds a round's report, MaxResultBytes the report in the
	// tool's result.
	MaxHandoffBytes int `json:"maxHandoffBytes,omitempty"`
	MaxResultBytes  int `json:"maxResultBytes,omitempty"`
	// RoundRetries is how often a failed round is tried again; null is one.
	RoundRetries *int `json:"roundRetries,omitempty"`
	// MaxDuration bounds the whole run.
	MaxDuration time.Duration `json:"maxDuration,omitempty"`
	// MaxTokens, when positive, starts no round and no retry once the children
	// before it used that many input and output tokens.
	MaxTokens int64 `json:"maxTokens,omitempty"`
}

type configJSON Config

// MarshalJSON writes each duration as its text, such as "4h".
func (c Config) MarshalJSON() ([]byte, error) { return schema.Marshal(configJSON(c)) }

// UnmarshalJSON reads each duration from its text; a number there is refused.
func (c *Config) UnmarshalJSON(b []byte) error { return schema.Unmarshal(b, (*configJSON)(c)) }

func (c Config) withDefaults() (Config, error) {
	c.Provider = cmp.Or(c.Provider, DefaultProvider)
	c.MaxRounds = cmp.Or(c.MaxRounds, DefaultMaxRounds)
	c.MaxHandoffBytes = cmp.Or(c.MaxHandoffBytes, DefaultMaxHandoffBytes)
	c.MaxResultBytes = cmp.Or(c.MaxResultBytes, DefaultMaxResultBytes)
	c.MaxDuration = cmp.Or(c.MaxDuration, DefaultMaxDuration)
	if c.RoundRetries == nil {
		n := DefaultRoundRetries
		c.RoundRetries = &n
	}
	switch {
	case c.Provider == "fork":
		return c, errors.New("ralph: provider fork inherits the caller's conversation, and a round starts without one")
	case c.MaxRounds < 0 || *c.RoundRetries < 0 || c.MaxDuration < 0 || c.MaxTokens < 0:
		return c, errors.New("ralph: maxRounds, roundRetries, maxDuration and maxTokens must not be negative")
	case c.MaxHandoffBytes < 256 || c.MaxResultBytes < 256:
		return c, errors.New("ralph: maxHandoffBytes and maxResultBytes must be at least 256")
	}
	return c, nil
}

// Outcome is how a run ended.
type Outcome string

// The outcomes. The first two are the last round's own claim.
const (
	OutcomeComplete      Outcome = "complete"
	OutcomeBlocked       Outcome = "blocked"
	OutcomeBudgetLimited Outcome = "budget-limited"
)

// Bound is what ended a budget-limited run.
type Bound string

// The bounds.
const (
	BoundRounds Bound = "rounds"
	BoundTime   Bound = "time"
	BoundTokens Bound = "tokens"
)

const statusContinue = "continue"

// Report is what one round leaves for the next, and the last one for the caller.
type Report struct {
	Status    string   `json:"status"`
	Summary   string   `json:"summary"`
	Evidence  []string `json:"evidence"`
	NextSteps []string `json:"nextSteps"`
	Blocker   string   `json:"blocker"`
}

// reportSchema is the shape subagent.Spec.OutputSchema holds a round to; check
// has the rules between its fields.
const reportSchema = `{"type":"object","additionalProperties":false,"required":["status","summary","evidence","nextSteps","blocker"],"properties":{` +
	`"status":{"type":"string","enum":["continue","complete","blocked"]},"summary":{"type":"string"},` +
	`"evidence":{"type":"array","items":{"type":"string"}},"nextSteps":{"type":"array","items":{"type":"string"}},"blocker":{"type":"string"}}}`

// check is upstream's status rules (x/tool-ralph/README.md:69).
func (r Report) check() error {
	blank := func(s string) bool { return strings.TrimSpace(s) == "" }
	switch {
	case blank(r.Summary):
		return errors.New("the report has no summary")
	case slices.ContainsFunc(r.Evidence, blank) || slices.ContainsFunc(r.NextSteps, blank):
		return errors.New("the report has an empty evidence or nextSteps entry")
	case r.Status != string(OutcomeBlocked) && !blank(r.Blocker):
		return fmt.Errorf("a %s report names a blocker", r.Status)
	}
	switch r.Status {
	case statusContinue:
		if len(r.NextSteps) == 0 {
			return errors.New("a continue report has no nextSteps")
		}
	case string(OutcomeComplete):
		if len(r.Evidence) == 0 || len(r.NextSteps) != 0 {
			return errors.New("a complete report needs evidence and no nextSteps")
		}
	case string(OutcomeBlocked):
		if blank(r.Blocker) {
			return errors.New("a blocked report names no blocker")
		}
	default:
		return fmt.Errorf("the report has no known status (%q)", r.Status)
	}
	return nil
}

// In is the tool's input: the model names the work, never who does it.
type In struct {
	// Objective is what every round is told, unchanged.
	Objective string `json:"objective"`
	// MaxRounds is at most the configured number, which is used when it is 0.
	MaxRounds int `json:"maxRounds,omitempty"`
}

// Out is the tool's result.
type Out struct {
	Outcome Outcome `json:"outcome"`
	// Bound is set for a budget-limited run.
	Bound         Bound `json:"bound,omitempty"`
	RoundsStarted int   `json:"roundsStarted"`
	// LastReport is the last round's that gave one; nil when none did.
	LastReport *Report `json:"lastReport,omitempty"`
	// Truncated: LastReport was cut to the result's bound.
	Truncated bool `json:"truncated,omitempty"`
	// Confined is the weakest confinement of the run's external children, failed
	// tries included: by-product means that one ran outside the host's sandbox.
	// It is empty for local children.
	Confined subagent.Confined `json:"confined,omitempty"`
	Note     string            `json:"note"`
}

// Note goes with every result.
const Note = "The outcome and the report are the rounds' own claim. No other agent checked them: verify the workspace before you rely on them."

// ErrRound is a run ended by a round that failed on every try.
var ErrRound = errors.New("ralph/round-failed")

// CodeChildLeft is a run ended by a child that could not be stopped and may still
// be changing the workspace. It is a tools.Error because the pipeline answers a
// cancelled call with tools/aborted unless the body's error has a code.
const CodeChildLeft tools.Code = "ralph/child-left"

// ErrChildLeft matches an error of CodeChildLeft.
var ErrChildLeft = &tools.Error{Code: CodeChildLeft}

func childLeft(why string) error {
	return &tools.Error{Code: CodeChildLeft, Msg: "the round's child could not be stopped: " + why}
}

var errTime = errors.New("ralph: the run passed its time limit")

// Loop runs rounds.
type Loop struct {
	cfg   Config
	rt    subagent.Runtime
	owner *cordis.Context
	// route sets the spec's provider; it is asked once per run.
	route func(provider string, s *subagent.Spec) error
	// used is what the child spent, for a result that does not say.
	used func(ctx context.Context, child session.ID) (int64, error)
}

// Run is the tool's body. Cancelling ctx stops the open round's child and waits
// for it.
func (l *Loop) Run(ctx context.Context, in In, run tools.Run) (Out, error) {
	rounds := cmp.Or(in.MaxRounds, l.cfg.MaxRounds)
	switch {
	case strings.TrimSpace(in.Objective) == "":
		return Out{}, errors.New("ralph: an objective is required")
	case rounds < 1 || rounds > l.cfg.MaxRounds:
		return Out{}, fmt.Errorf("ralph: maxRounds must be from 1 to %d", l.cfg.MaxRounds)
	}
	spec := subagent.Spec{Creator: run.Agent, ToolCall: run.CallID, OutputSchema: json.RawMessage(reportSchema)}
	if err := l.route(l.cfg.Provider, &spec); err != nil {
		return Out{}, err
	}
	end := time.Now().Add(l.cfg.MaxDuration)
	ctx, cancel := context.WithDeadlineCause(ctx, end, errTime)
	defer cancel()

	var last *Report
	var tokens int64
	var confined subagent.Confined
	limited := func(b Bound, started int) (Out, error) {
		return l.out(OutcomeBudgetLimited, b, started, last, confined), nil
	}
	timeUp := func() bool {
		return errors.Is(context.Cause(ctx), errTime) || !time.Now().Before(end)
	}
	for n := 1; n <= rounds; n++ {
		// Round n has not started: the last one's disposal may have used the time.
		if timeUp() {
			return limited(BoundTime, n-1)
		}
		if l.spentAll(tokens) {
			return limited(BoundTokens, n-1)
		}
		spec.Prompt = task(in.Objective, n, rounds, last)
		var failed error
		for try := 0; ; try++ {
			spec.TimeLimit = max(time.Until(end), time.Millisecond)
			rep, spent, final, err := l.round(ctx, spec, &confined)
			tokens += spent
			if err == nil {
				last, failed = rep, nil
				break
			}
			// Neither a bound nor a cancellation hides a child that may still run.
			if errors.Is(err, ErrChildLeft) {
				failed = err
				break
			}
			// The child's own limit and ctx end together; either is the time bound.
			if timeUp() {
				return limited(BoundTime, n)
			}
			if ctx.Err() != nil {
				return Out{}, err
			}
			if failed = err; final || try >= *l.cfg.RoundRetries {
				break
			}
			if l.spentAll(tokens) {
				return limited(BoundTokens, n)
			}
		}
		if failed != nil {
			return Out{}, l.failure(n, last, confined, failed)
		}
		switch last.Status {
		case string(OutcomeComplete), string(OutcomeBlocked):
			return l.out(Outcome(last.Status), "", n, last, confined), nil
		}
	}
	return limited(BoundRounds, rounds)
}

func (l *Loop) spentAll(tokens int64) bool {
	return l.cfg.MaxTokens > 0 && tokens >= l.cfg.MaxTokens
}

// start starts the round's child under a fiber of its own, which the caller
// disposes. The manager bounds a start by its owner's life and nothing else, so
// a ctx that ends while the child is still opening has to end that fiber.
func (l *Loop) start(ctx context.Context, spec subagent.Spec) (subagent.Activation, *cordis.Fiber, error) {
	own, err := l.owner.Inject(nil, func(*cordis.Context) error { return nil })
	if err != nil {
		return nil, nil, err
	}
	if err := own.Wait(); err != nil {
		own.Dispose()
		return nil, nil, err
	}
	unlink := context.AfterFunc(ctx, own.Dispose)
	act, err := l.rt.Start(own.Ctx(), spec)
	unlink()
	if err != nil {
		// The start has returned, so nothing it opened is left but a process
		// tree that a CleanupError names.
		own.Dispose()
		return nil, nil, err
	}
	return act, own, nil
}

// round runs one fresh child to its end and is its report. final says a failure
// must not be tried again: an earlier child may still be changing the workspace,
// or what it spent is unknown. confined is lowered to the child's confinement
// however the round ends.
func (l *Loop) round(ctx context.Context, spec subagent.Spec, confined *subagent.Confined) (rep *Report, spent int64, final bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, true, context.Cause(ctx)
	}
	act, own, err := l.start(ctx, spec)
	if err != nil {
		var left *external.CleanupError
		if errors.As(err, &left) {
			return nil, 0, true, errors.Join(childLeft(left.Error()), context.Cause(ctx))
		}
		if ctx.Err() != nil {
			return nil, 0, true, errors.Join(context.Cause(ctx), err)
		}
		return nil, 0, false, err
	}
	defer own.Dispose()
	r, err := act.Result(ctx)
	defer func() { *confined = weakest(*confined, r.Confined) }()
	if derr := act.Dispose(context.WithoutCancel(ctx)); derr != nil {
		return nil, 0, true, errors.Join(childLeft(derr.Error()), err)
	}
	if err != nil {
		// ctx ended before the child settled. It has now, and only its result
		// says whether it was stopped: Dispose returns nil either way.
		r, _ = act.Result(context.WithoutCancel(ctx))
	}
	if r.Cleanup == subagent.CleanupFailed {
		return nil, 0, true, errors.Join(childLeft(r.Diagnostic), err)
	}
	if err != nil {
		return nil, 0, true, err
	}
	if l.cfg.MaxTokens > 0 {
		if r.Usage != nil {
			spent = int64(r.Usage.Input + r.Usage.Output)
		} else if spent, err = l.used(ctx, act.Child()); err != nil {
			return nil, 0, true, fmt.Errorf("maxTokens is set and the use of the round, which ended %s (%s), is unknown: %w", r.Stop, r.Diagnostic, err)
		}
	}
	if r.Stop != subagent.StopCompleted {
		return nil, spent, false, fmt.Errorf("the round's child ended %s: %s", r.Stop, r.Diagnostic)
	}
	if len(r.Output) > l.cfg.MaxHandoffBytes {
		return nil, spent, false, fmt.Errorf("the report is %d bytes, over %d", len(r.Output), l.cfg.MaxHandoffBytes)
	}
	rep = &Report{}
	if err := json.Unmarshal([]byte(r.Output), rep); err != nil {
		return nil, spent, false, fmt.Errorf("the report is not JSON: %w", err)
	}
	return rep, spent, false, rep.check()
}

// weakest is the one of a and b that confines less; "" says nothing.
func weakest(a, b subagent.Confined) subagent.Confined {
	for _, c := range []subagent.Confined{subagent.ConfinedByProduct, subagent.ConfinedPartial, subagent.ConfinedFull} {
		if a == c || b == c {
			return c
		}
	}
	return ""
}

func (l *Loop) out(o Outcome, b Bound, started int, last *Report, confined subagent.Confined) Out {
	rep, cut := fit(last, l.cfg.MaxResultBytes)
	return Out{Outcome: o, Bound: b, RoundsStarted: started, LastReport: rep, Truncated: cut, Confined: confined, Note: Note}
}

// failure names the round and carries the last good report and, for external
// children, how the run was confined.
func (l *Loop) failure(n int, last *Report, confined subagent.Confined, err error) error {
	good := "no round reported"
	if rep, _ := fit(last, l.cfg.MaxResultBytes); rep != nil {
		raw, _ := json.Marshal(rep)
		good = "the last good report: " + string(raw)
	}
	if confined != "" {
		good = "confined: " + string(confined) + "; " + good
	}
	return fmt.Errorf("%w: round %d failed: %w; workspace changes stay; %s", ErrRound, n, err, good)
}

// fit is r, or r without its lists and with its texts cut, so that its JSON is
// at most limit bytes.
func fit(r *Report, limit int) (*Report, bool) {
	size := func(r *Report) int { raw, _ := json.Marshal(r); return len(raw) }
	if r == nil || size(r) <= limit {
		return r, false
	}
	c := *r
	c.Evidence, c.NextSteps = []string{}, []string{}
	for n := limit / 2; size(&c) > limit; n /= 2 {
		c.Summary, c.Blocker = cut(c.Summary, n), cut(c.Blocker, n)
	}
	return &c, true
}

// cut is s cut to at most n bytes on a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// task is one round's whole prompt.
func task(objective string, n, rounds int, last *Report) string {
	handoff := "There is none: this is the first round."
	if last != nil {
		raw, _ := json.Marshal(last)
		handoff = string(raw)
	}
	return fmt.Sprintf(`You are one round of a loop that works toward an objective with a new agent each round. You see no earlier conversation. Do not try to start such a loop yourself.

Objective, the same in every round:
%s

This is round %d of at most %d.

Report of the previous round:
%s

The workspace is what the rounds share, and it is the truth: the report is only a hint, so check it against the files. Look first, keep what is already done, do the next useful piece of the work, and verify it.

End with one report. status is "continue" while useful work remains, with at least one entry in nextSteps for the round after you; "complete" only when the objective is met, with evidence of it and no nextSteps; "blocked" only when nothing more can be done without a person or an outside change, which blocker then names. Leave blocker empty otherwise. summary says what is done.`,
		objective, n, rounds, handoff)
}

// allowed is the rule of who may start a run: a person asked for it in this
// turn, and the agent is no child itself.
func allowed(human func(agent.Ref) bool, depth func(agent.Ref) (int, error), ref agent.Ref) error {
	if n, err := depth(ref); err != nil || n != 0 {
		return errors.New("a delegated agent may not start a ralph run")
	}
	if !human(ref) {
		return errors.New("a ralph run needs a person's request in this turn; a schedule, a goal or another agent cannot start one")
	}
	return nil
}
