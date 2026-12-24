// Package autoreview is x.autoreview (DH-D-XHOOKS-3, C215), the experimental
// review layer of the permission preset auto: a model reviews every tool call of
// an auto session before it runs. The call is logged as autoreview/requested, the
// review request is rebuilt from that event and sent once on the session's
// route, and autoreview/decided settles it. A denial becomes an approval request
// or, under the approval policy never, a refusal. A review that fails in any
// way refuses the call. The guard permission.guard, which every profile mounts,
// refuses the calls of an auto session this layer did not pass, so the session
// runs no tool once the layer is gone.
package autoreview

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name and its policy id in tool results.
const Name = "x.autoreview"

// The refusals of a reviewed call.
const (
	CodeDenied tools.Code = "autoreview/denied"
	CodeFailed tools.Code = "autoreview/failed"
)

// Config is x.autoreview's configuration.
type Config struct {
	// Timeout bounds one review; a review that takes longer refuses its call.
	Timeout time.Duration `json:"timeout,omitempty"`
}

// DefaultConfig is a review within 120 s.
func DefaultConfig() Config { return Config{Timeout: 120 * time.Second} }

// Validate implements cordis.Validator.
func (c Config) Validate() error {
	if c.Timeout <= 0 {
		return &cordis.ConfigError{Issues: []cordis.ConfigIssue{{Path: "timeout", Message: "the review timeout must be positive"}}}
	}
	return nil
}

// Item is the component's catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{permission.ReviewerKey.Name()}}
}

// Component is x.autoreview. While it is loaded the preset auto is offered. When
// it unloads, the reviews in flight are cancelled, each refusing its call, and
// every live auto session is switched to read-only. Once the launch's app is
// stopping, which boot announces before it unloads the tree, the sessions keep
// their preset; a tree without an app counts every unload as the layer's own.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	r := &reviewer{passed: map[passKey]bool{}}
	r.base, r.stop = context.WithCancel(context.Background())
	r.timeout.Store(int64(cfg.Timeout))
	var svc tools.Service
	for _, err := range []error{
		get(ctx, tools.Key, &svc), get(ctx, session.Key, &r.sessions), get(ctx, llm.RuntimeKey, &r.rt),
		get(ctx, permission.Key, &r.presets), get(ctx, permission.SelectionsKey, &r.selections),
		get(ctx, approval.Key, &r.approval), get(ctx, agent.Agents, &r.agents),
	} {
		if err != nil {
			return err
		}
	}
	if _, err := cordis.AcceptUpdate(ctx, func(c Config) { r.timeout.Store(int64(c.Timeout)) }); err != nil {
		return err
	}
	if _, err := r.presets.OfferAuto(ctx); err != nil {
		return err
	}
	if _, err := svc.Decide(ctx, Name, r.decide); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		r.forget(n.Ref)
		return nil
	}); err != nil {
		return err
	}
	// A call another policy or guard refused never reaches permission.guard, so
	// its pass ends with the call.
	if _, err := tools.Settled.On(ctx, func(_ *cordis.Context, s tools.Settlement) error {
		c := s.Call()
		r.Reviewed(c.Agent(), c.ID())
		return nil
	}); err != nil {
		return err
	}
	if _, err := permission.ReviewerKey.Provide(ctx, r); err != nil {
		return err
	}
	app, _ := launch.AppKey.Lookup(ctx)
	// Filed last, so it runs first: no review outlives the policy listener.
	_, err := ctx.Effect("autoreview.drain", func() (cordis.Disposer, error) {
		return func() error {
			r.drain()
			if stopping(app) {
				return nil
			}
			return r.tighten()
		}, nil
	})
	return err
}, cordis.WithInject(tools.Key.Name(), session.Key.Name(), llm.RuntimeKey.Name(), permission.Key.Name(),
	permission.SelectionsKey.Name(), approval.Key.Name(), agent.Agents.Name()),
	cordis.WithDefaults(DefaultConfig))

// stopping reports whether app, nil for none, was asked to stop.
func stopping(app launch.App) bool {
	if app == nil {
		return false
	}
	select {
	case <-app.Stopping():
		return true
	default:
		return false
	}
}

func get[T any](ctx *cordis.Context, k cordis.ServiceKey[T], to *T) (err error) {
	*to, err = k.Get(ctx)
	return err
}

type passKey struct {
	agent agent.Ref
	call  string
}

type reviewer struct {
	sessions   session.Service
	rt         *llm.Runtime
	presets    *permission.Service
	selections *permission.Selections
	approval   *approval.Service
	agents     agent.Registry
	timeout    atomic.Int64

	base context.Context // ends when the component unloads
	stop context.CancelFunc

	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup // added to under mu while not closed
	passed  map[passKey]bool
}

// Reviewed implements permission.Reviewer.
func (r *reviewer) Reviewed(ag agent.Ref, id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := passKey{ag, id}
	ok := r.passed[k] && !r.closed
	delete(r.passed, k)
	return ok
}

func (r *reviewer) forget(ag agent.Ref) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.passed {
		if k.agent == ag {
			delete(r.passed, k)
		}
	}
}

// begin admits a call to review; an earlier pass of the same call id is void.
func (r *reviewer) begin(k passKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.passed, k)
	if r.closed {
		return false
	}
	r.running.Add(1)
	return true
}

func (r *reviewer) pass(k passKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.passed[k] = true
}

func (r *reviewer) drain() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.stop()
	r.running.Wait()
}

// tighten switches every live auto session to read-only. A session whose switch
// is refused, also because the operator's read-only entry is not a read-only
// sandbox, stays auto, and permission.guard refuses its calls.
func (r *reviewer) tighten() error {
	ctx := context.Background()
	var errs []error
	for _, a := range r.agents.List() {
		h, ok := r.sessions.Get(a.Ref().Session)
		if !ok {
			continue
		}
		auto, err := r.selections.Auto(ctx, h)
		if err == nil && auto {
			err = r.presets.SetReadOnly(ctx, a.Ref(), approval.By{Principal: permission.PrincipalHarness})
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("autoreview: switch %s from auto to read-only: %w", a.Ref(), err))
		}
	}
	return errors.Join(errs...)
}

// decide is the policy listener: it answers for auto sessions only.
func (r *reviewer) decide(ctx context.Context, c tools.Call) tools.Decision {
	h, ok := r.sessions.Get(c.Agent().Session)
	if !ok {
		return failed("the session is not live")
	}
	auto, err := r.selections.Auto(ctx, h)
	if err != nil {
		return failed(err.Error())
	}
	if !auto {
		return tools.Allow()
	}
	k := passKey{c.Agent(), c.ID()}
	if !r.begin(k) {
		return failed("the review layer is unloading")
	}
	defer r.running.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(r.base, cancel)()
	d, err := r.review(ctx, h, c)
	switch {
	case err != nil:
		return failed(err.Error())
	case d.Failure != "":
		return failed(d.Reason)
	case d.Decision == VerdictAllow:
		r.pass(k)
		return tools.Allow()
	}
	reason := fmt.Sprintf("the automatic review denied the call (%s risk): %s", d.Risk, d.Reason)
	if r.approval.Policy(c.Agent().Session) == approval.PolicyNever {
		return tools.Deny(CodeDenied, reason)
	}
	r.pass(k)
	return tools.Ask(reason, "")
}

func failed(why string) tools.Decision {
	return tools.Deny(CodeFailed, "the automatic review failed, so the call was not run: "+why)
}

// review logs the call, sends its one review and logs how it ended. An error is
// a log that refused an event: nothing was settled.
func (r *reviewer) review(ctx context.Context, h session.Session, c tools.Call) (DecidedPayload, error) {
	p := RequestPayload{Call: c.ID(), Tool: c.Name(), Arguments: c.Arguments(), Origin: c.Origin(), Parent: c.Parent(), Policy: currentPolicy}
	if n := h.Len(); n > 0 {
		p.AsOf = n - 1
	}
	d, err := RequestedType.Draft(p)
	if err != nil {
		return DecidedPayload{}, err
	}
	rec, err := h.Append(ctx, d)
	if err != nil {
		return DecidedPayload{}, fmt.Errorf("append autoreview/requested: %w", err)
	}
	sctx, cancel := context.WithTimeout(ctx, time.Duration(r.timeout.Load()))
	defer cancel()
	out := DecidedPayload{Request: rec.Seq, Call: p.Call, Decision: VerdictDeny}
	text, model, err := r.send(sctx, h, rec.Seq, c.Agent().Session)
	out.Model = model
	switch {
	case ctx.Err() != nil:
		out.Failure, out.Reason = FailureCancelled, "the review was cancelled"
	case sctx.Err() != nil:
		out.Failure, out.Reason = FailureTimeout, "the review did not answer in time"
	case err != nil:
		out.Failure, out.Reason = FailureProvider, err.Error()
	default:
		a, err := parseAnswer(text)
		if err != nil {
			out.Failure, out.Reason = FailureMalformed, err.Error()
		} else {
			out.Risk, out.Decision, out.Reason = a.Risk, a.Decision, a.Reason
		}
	}
	// A cancelled review is settled too.
	dd, err := DecidedType.Draft(out)
	if err == nil {
		_, err = h.Append(context.WithoutCancel(ctx), dd)
	}
	if err != nil {
		return DecidedPayload{}, fmt.Errorf("append autoreview/decided: %w", err)
	}
	return out, nil
}

// errOnce ends a review after its first attempt: nothing is retried.
var errOnce = errors.New("autoreview: one attempt per review")

// send makes the one attempt of the request rebuilt from the event at seq, on
// the session's route and, while it is of that route, its selected model.
func (r *reviewer) send(ctx context.Context, h session.Session, seq event.Seq, id session.ID) (text, model string, err error) {
	header, ok := h.RequestHeader()
	if !ok || header.Route == "" {
		return "", "", errors.New("the session has no model route")
	}
	if _, err := h.Flush(ctx); err != nil {
		return "", "", fmt.Errorf("flush the review request: %w", err)
	}
	req, err := h.RequestFrom(seq)
	if err != nil {
		return "", "", err
	}
	if a, ok := r.agents.Get(id); ok {
		if sel, _, err := agent.CurrentModel(ctx, a); err == nil && sel.Route == header.Route {
			model = sel.Model
		}
	}
	var got *llm.Attempt
	_, err = r.rt.CompleteModel(ctx, model, req, llm.AttemptSinkFunc(func(a llm.Attempt) error {
		got = &a
		if !a.Succeeded() {
			return errOnce
		}
		return nil
	}))
	if got == nil {
		if err == nil {
			err = errors.New("the review made no attempt")
		}
		return "", model, err
	}
	model = got.Model
	switch f := got.Finish.Failure; {
	case f != nil:
		return "", model, f
	case got.Message == nil:
		return "", model, errors.New("the review produced no answer")
	case got.Finish.Reason != vocab.FinishStop:
		return "", model, fmt.Errorf("the review finished %q, not stop", got.Finish.Reason)
	}
	for _, b := range got.Message.Blocks() {
		if b.Text != nil {
			text += b.Text.Text
		}
	}
	return text, model, nil
}
