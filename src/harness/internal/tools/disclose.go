package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// On-demand disclosure (DH-D-TOOLS-6): a Deferred tool is reachable but absent
// from the request's declarations until the model discloses it, by searching
// with the disclosure tool (tools/discover). The disclosure is the event
// tool/disclosed; the fold tools.disclosed is the session's disclosed names, and
// the next step's Target.Disclosed carries them. Reach, not disclosure, decides
// whether a call is accepted: a direct call to an undisclosed reachable tool
// runs.

// Disclosed is tool/disclosed: the tools whose full schema the model has now
// been given. From the next step on they are declared in full for the session.
type Disclosed struct {
	Names []string `json:"names"`
}

// DisclosedType is the tool/disclosed event type.
var DisclosedType = event.MustDefine(event.Default(), event.Spec[Disclosed]{Name: "tool/disclosed", Version: 1,
	Validate: func(d Disclosed) error {
		if len(d.Names) == 0 || slices.Contains(d.Names, "") {
			return errors.New("tool/disclosed: names are required and none may be empty")
		}
		return nil
	}})

// DisclosedKey is the key of the tools.disclosed fold.
const DisclosedKey = "tools.disclosed"

// DisclosedView is the tools.disclosed fold: the sorted names every
// tool/disclosed of the session named. Replaying the log rebuilds it.
func DisclosedView() views.Definition[[]string] {
	return views.Definition[[]string]{
		Key: DisclosedKey, Version: 1, Stored: true,
		Types: []string{DisclosedType.Name()},
		Init:  func(session.Header) []string { return nil },
		Apply: func(s []string, ev event.Event) ([]string, bool) {
			p, err := DisclosedType.As(ev)
			if err != nil {
				return s, false
			}
			next := normKeys(append(slices.Clone(s), p.Names...))
			if slices.Equal(next, s) {
				return s, false
			}
			return next, true
		},
	}
}

// IsFull reports whether d's schema is in the request of a step resolved for t:
// it is declared Full, or it is Deferred and t names it disclosed.
func (t Target) IsFull(d *Declaration) bool {
	if d.Disclosure() != Deferred {
		return true
	}
	_, ok := slices.BinarySearch(t.Disclosed, d.Name())
	return ok
}

// Declared is the tools of v whose schema the model is shown: Full ones and
// disclosed Deferred ones, in v's order.
func Declared(v StepView) []*Declaration {
	t := v.Target()
	var out []*Declaration
	for _, d := range v.Tools() {
		if t.IsFull(d) {
			out = append(out, d)
		}
	}
	return out
}

// Undisclosed is the tools of v the model may call directly whose schema it has
// not been shown: what the disclosure tool searches.
func Undisclosed(v StepView) []*Declaration {
	t := v.Target()
	var out []*Declaration
	for _, d := range v.Tools() {
		if d.Reach() != ReachScript && !t.IsFull(d) {
			out = append(out, d)
		}
	}
	return out
}

// DisclosureLog is the session a Disclosures folds.
type DisclosureLog interface {
	Len() event.Offset
	Read(ctx context.Context, from event.Offset, limit int, opts ...session.ReadOption) ([]event.Event, error)
}

// Disclosures is the tools.disclosed fold of one session, brought up to date on
// every read: the driver reads it when it resolves a step, so a tool_search of
// step n declares its tools from step n+1, also after a resume.
type Disclosures struct {
	log    DisclosureLog
	mu     sync.Mutex
	folded event.Offset
	names  []string
}

// OpenDisclosures returns the fold of log; nothing is read until Names.
func OpenDisclosures(log DisclosureLog) *Disclosures {
	return &Disclosures{log: log, names: DisclosedView().Init(session.Header{})}
}

// Names folds the events appended since the last read and returns the sorted
// disclosed names; a fresh slice.
func (d *Disclosures) Names(ctx context.Context) ([]string, error) {
	const page = 256
	def := DisclosedView()
	d.mu.Lock()
	defer d.mu.Unlock()
	for n := d.log.Len(); d.folded < n; {
		evs, err := d.log.Read(ctx, d.folded, page)
		if err != nil {
			return nil, fmt.Errorf("tools: fold %s: %w", DisclosedKey, err)
		}
		if len(evs) == 0 {
			break
		}
		for _, ev := range evs {
			if ev.Type() == DisclosedType.Name() {
				d.names, _ = def.Apply(d.names, ev)
			}
		}
		d.folded = evs[len(evs)-1].Seq() + 1
	}
	return slices.Clone(d.names), nil
}

type discloseSeat struct {
	view StepView
	log  Log
}

var errNoDisclosure = errors.New("tools: the call has no disclosure seat")

// WithDisclosure seats the step's view and log in r, so a disclosure body can
// search the step's undisclosed tools and append tool/disclosed. The pipeline
// seats every call it runs.
func (r Run) WithDisclosure(v StepView, l Log) Run {
	if v != nil && l != nil {
		r.disclose = &discloseSeat{view: v, log: l}
	}
	return r
}

// Target is the target of the call's step view -- the agent, scope and model
// selection a When condition saw -- so a body decides as its disclosure did;
// false without a seat.
func (r Run) Target() (Target, bool) {
	if r.disclose == nil {
		return Target{}, false
	}
	return r.disclose.view.Target(), true
}

// Step is the call's step view and log, the batch a nested call made while
// serving this call joins (a plugin's host/callTool); false without a seat.
func (r Run) Step() (StepView, Log, bool) {
	if r.disclose == nil {
		return nil, nil, false
	}
	return r.disclose.view, r.disclose.log, true
}

// Undisclosed is Undisclosed of the call's step view; nil without a seat.
func (r Run) Undisclosed() []*Declaration {
	if r.disclose == nil {
		return nil
	}
	return Undisclosed(r.disclose.view)
}

// Disclose appends tool/disclosed naming the tools, sorted and deduplicated.
// Names the step view does not hold as undisclosed are dropped; none left is a
// no-op.
func (r Run) Disclose(ctx context.Context, names []string) error {
	if r.disclose == nil {
		return errNoDisclosure
	}
	open := map[string]bool{}
	for _, d := range Undisclosed(r.disclose.view) {
		open[d.Name()] = true
	}
	var keep []string
	for _, n := range names {
		if open[n] {
			keep = append(keep, n)
		}
	}
	if len(keep) == 0 {
		return nil
	}
	dr, err := DisclosedType.Draft(Disclosed{Names: normKeys(keep)})
	if err != nil {
		return err
	}
	_, err = r.disclose.log.Append(ctx, dr)
	return err
}
