// Package basic is the built-in compaction engine of DH-D-CONTEXT-5 (C103):
// when a step's estimated request crosses its route's threshold it summarises
// the oldest span of the surface once, through one auxiliary model call, and
// commits the summary as one append-only group (context-compaction-skill.md
// §6.2). It implements request.Considerer.
package basic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/meter"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Producer is the producer the checkpoint's source names.
const Producer = "compact.basic"

// Instruction is the one message appended to the replayed prefix.
const Instruction = "Summarise the conversation above so that work can continue from the summary alone. " +
	"Keep goals, decisions, file paths, identifiers, open tasks and unresolved errors; drop pleasantries. " +
	"Do not call tools. Answer with the summary only."

// Reply is the settled summariser call.
type Reply struct {
	Text   string
	Digest string
	Usage  *vocab.Usage
}

// Model makes the one summariser call of a compaction.
type Model interface {
	Summarize(ctx context.Context, req session.Request) (Reply, error)
}

// Options are the engine's dependencies.
type Options struct {
	Config compact.Config
	// Sessions is the live session of an agent.
	Sessions func(agent.Ref) (session.Session, error)
	// Window is the context window of the selected model (its route and model
	// name) and its reserved output tokens; a window of 0 is unknown and the
	// step is not measured.
	Window func(agent.ModelSelection) (window, output int, err error)
	Model  Model
	// Count estimates one message; nil is meter.EstimateMessage.
	Count func(vocab.Message) int
	// CountHeader estimates the request header; nil is meter.EstimateHeader.
	CountHeader func(surface.RequestHeader) int
}

// Engine is the basic compaction engine.
// Its failure count is not kept in memory: it is the session's own run of
// failed compaction/end events on the route, so one session's failures never
// stop another's compaction and a restarted host keeps the backoff.
type Engine struct {
	o Options
}

var _ request.Considerer = (*Engine)(nil)

// New is the engine over o.
func New(o Options) (*Engine, error) {
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	if o.Sessions == nil || o.Window == nil || o.Model == nil {
		return nil, errors.New("compact/basic: sessions, window and model are required")
	}
	if o.Count == nil {
		o.Count = meter.EstimateMessage
	}
	if o.CountHeader == nil {
		o.CountHeader = meter.EstimateHeader
	}
	return &Engine{o: o}, nil
}

// Consider measures the agent's surface against the threshold of the trigger's
// route and, when it is crossed, summarises the planned span once. It returns
// nil with nothing logged when the surface is under the threshold, nothing can
// be summarised, auto compaction is off, or the route failed too often.
func (e *Engine) Consider(ctx context.Context, a agent.Ref, t request.Trigger) (*request.Result, error) {
	route := t.Selection.Route
	if t.Kind == request.TriggerPressure && !e.o.Config.Auto {
		return nil, nil
	}
	sess, err := e.o.Sessions(a)
	if err != nil {
		return nil, err
	}
	w, o, err := e.o.Window(t.Selection)
	if err != nil {
		return nil, err
	}
	if w <= 0 {
		// A route without a known window (one the catalogue does not list)
		// is never measured.
		return nil, nil
	}
	nodes, pressure, err := e.measure(sess)
	if err != nil {
		return nil, err
	}
	threshold := e.o.Config.Threshold(w, o)
	if pressure < threshold {
		return nil, nil
	}
	if t.Kind == request.TriggerPressure {
		// Read only once the threshold is crossed, so a step under it reads
		// no log.
		if stop, err := e.stopped(ctx, sess, route); err != nil || stop {
			return nil, err
		}
	}
	plan := compact.PlanSpan(nodes, e.o.Config.Retain(w, o))
	if plan.Empty() {
		return nil, nil
	}
	span := nodes[plan.Start:plan.End]
	id := fmt.Sprintf("compaction-%d", sess.Len())
	if _, err := sess.Append(ctx, must(compact.StartType.Draft(compact.Start{
		ID: id, Trigger: string(t.Kind), Turn: t.Turn, Step: t.Step, Route: route, Pressure: pressure, Threshold: threshold,
	}))); err != nil {
		return nil, err
	}
	res, err := e.run(ctx, sess, id, route, span)
	if err != nil {
		outcome := compact.OutcomeFailed
		switch {
		case ctx.Err() != nil:
			outcome = compact.OutcomeCancelled
		case herr.Has(err, compact.CodeChanged):
			outcome = compact.OutcomeChanged
		}
		// The end is appended detached from ctx so that a cancelled turn still
		// closes the compaction it opened.
		_, _ = sess.Append(context.WithoutCancel(ctx), must(compact.EndType.Draft(compact.End{ID: id, Outcome: outcome, Failure: err.Error()})))
		return nil, err
	}
	return res, nil
}

func (e *Engine) measure(sess session.Session) ([]compact.Node, int, error) {
	h := sess.History()
	nodes := make([]compact.Node, h.Len())
	total := 0
	if hdr, ok := sess.RequestHeader(); ok {
		total += e.o.CountHeader(hdr)
	}
	for i := range h.Len() {
		n := h.At(i)
		m, err := n.Message()
		if err != nil {
			return nil, 0, err
		}
		nodes[i] = compact.Node{Seq: n.Seq(), Message: m, Tokens: e.o.Count(m)}
		total += nodes[i].Tokens
	}
	return nodes, total, nil
}

// run is the transaction after compaction/start: the logged and flushed
// request, the one model call, its attempt record, the validation and the
// committed group.
func (e *Engine) run(ctx context.Context, sess session.Session, id string, route vocab.RouteID, span []compact.Node) (*request.Result, error) {
	seqs := make([]event.Seq, len(span))
	freed := 0
	for i, n := range span {
		seqs[i] = n.Seq
		freed += n.Tokens
	}
	rc, err := sess.Append(ctx, must(compact.RequestType.Draft(compact.Request{
		ID: id, Route: route, Instruction: Instruction, Span: seqs, Effort: e.o.Config.SummaryEffort, MaxOutputTokens: e.o.Config.SummaryMaxTokens,
	})))
	if err != nil {
		return nil, err
	}
	if _, err := sess.Flush(ctx); err != nil {
		return nil, err
	}
	req, err := sess.RequestFrom(rc.Seq)
	if err != nil {
		return nil, err
	}
	reply, callErr := e.o.Model.Summarize(ctx, req)
	text := strings.TrimSpace(reply.Text)
	att := compact.Attempt{ID: id, RequestSeq: rc.Seq, Outcome: compact.OutcomeSucceeded, RequestDigest: reply.Digest, Usage: reply.Usage}
	if callErr == nil && text == "" {
		callErr = herr.New(compact.CodeSummaryFailed, "compact: the summariser returned no text")
	}
	if callErr != nil {
		att.Outcome, att.Failure = compact.OutcomeFailed, callErr.Error()
	}
	if _, err := sess.Append(context.WithoutCancel(ctx), must(compact.AttemptType.Draft(att))); err != nil {
		return nil, errors.Join(callErr, err)
	}
	if callErr != nil {
		return nil, callErr
	}
	if err := unchanged(sess.History(), span); err != nil {
		return nil, err
	}
	body := text + compact.Footer(id, len(span))
	cp, err := vocab.RestoreMessage(id+"-checkpoint", vocab.RoleUser, &vocab.Source{Kind: compact.CheckpointKind, Producers: []string{Producer}, Data: []byte(fmt.Sprintf(`{"id":%q}`, id))}, vocab.TextBlock(body))
	if err != nil {
		return nil, err
	}
	tokens := e.o.Count(cp)
	if tokens >= freed {
		return nil, herr.Newf(compact.CodeSummaryFailed, "compact: the summary (%d tokens) is not smaller than its span (%d)", tokens, freed)
	}
	sum, err := compact.SummaryType.Draft(compact.Summary{ID: id, Text: text, Shadowed: seqs, Tokens: tokens, Freed: freed - tokens, Route: route})
	if err != nil {
		return nil, err
	}
	msg, err := event.UserMessage.Draft(event.Replace(seqs[0], seqs[len(seqs)-1]), event.UserMessagePayload{Message: cp}, seqs...)
	if err != nil {
		return nil, err
	}
	end := must(compact.EndType.Draft(compact.End{ID: id, Outcome: compact.OutcomeSummarized}))
	rcs, err := sess.AppendGroup(ctx, []event.Draft{sum, msg, end})
	if err != nil {
		return nil, err
	}
	return &request.Result{ID: id, Summary: rcs[0].Seq, Checkpoint: rcs[1].Seq, Shadowed: seqs, Freed: freed - tokens, Outcome: compact.OutcomeSummarized}, nil
}

// unchanged checks that the span's nodes are still the surface's, in order,
// at the revisions summarised.
func unchanged(h surface.History, span []compact.Node) error {
	cur := h.Seqs()
	i := slices.Index(cur, span[0].Seq)
	if i < 0 || i+len(span) > len(cur) {
		return herr.New(compact.CodeChanged, "compact: the summarised span left the surface")
	}
	for j, n := range span {
		if cur[i+j] != n.Seq {
			return herr.New(compact.CodeChanged, "compact: the summarised span changed")
		}
	}
	return nil
}

// stopped reports whether the session's latest compactions on route failed
// MaxConsecutiveFailures times in a row; a summarised one resets the run.
func (e *Engine) stopped(ctx context.Context, sess session.Session, route vocab.RouteID) (bool, error) {
	limit := e.o.Config.MaxConsecutiveFailures
	if limit <= 0 {
		return false, nil
	}
	evs, err := sess.Read(ctx, 0, 0)
	if err != nil {
		return false, err
	}
	return Failures(evs, route) >= limit, nil
}

// Failures is the run of failed compactions on route that ends the log evs: the
// failed or changed compaction/end events after the route's last summarised
// one. Compactions on other routes do not count either way, and a cancelled one
// is the turn's, not the route's.
func Failures(evs []event.Event, route vocab.RouteID) int {
	routes := map[string]vocab.RouteID{}
	n := 0
	for _, ev := range evs {
		switch ev.Type() {
		case compact.StartType.Name():
			var st compact.Start
			if json.Unmarshal([]byte(ev.Raw()), &st) == nil {
				routes[st.ID] = st.Route
			}
		case compact.EndType.Name():
			var end compact.End
			if json.Unmarshal([]byte(ev.Raw()), &end) != nil || routes[end.ID] != route {
				continue
			}
			switch end.Outcome {
			case compact.OutcomeSummarized:
				n = 0
			case compact.OutcomeFailed, compact.OutcomeChanged:
				n++
			}
		}
	}
	return n
}

// must panics on a draft error of a payload this package built: those
// validators cannot fail on what it passes.
func must(d event.Draft, err error) event.Draft {
	if err != nil {
		panic(err)
	}
	return d
}

// errOnce ends Complete after its first attempt: a summary has one attempt.
var errOnce = errors.New("compact/basic: one attempt per summary")

type runtimeModel struct{ rt *llm.Runtime }

// RuntimeModel is the Model over the llm runtime.
func RuntimeModel(rt *llm.Runtime) Model { return runtimeModel{rt: rt} }

func (m runtimeModel) Summarize(ctx context.Context, req session.Request) (Reply, error) {
	var rec *llm.Attempt
	_, err := m.rt.Complete(ctx, req, llm.AttemptSinkFunc(func(a llm.Attempt) error {
		rec = &a
		if !a.Succeeded() {
			return errOnce
		}
		return nil
	}))
	if rec == nil {
		if err == nil {
			err = errors.New("compact/basic: the summariser made no attempt")
		}
		return Reply{}, err
	}
	r := Reply{Digest: rec.RequestDigest, Usage: rec.Usage}
	if !rec.Succeeded() {
		msg := string(rec.Finish.Reason)
		if rec.Finish.Failure != nil {
			msg = fmt.Sprint(rec.Finish.Failure)
		}
		return r, herr.Newf(compact.CodeSummaryFailed, "compact: the summariser failed: %s", msg)
	}
	for _, b := range rec.Message.Blocks() {
		if b.Text != nil {
			r.Text += b.Text.Text
		}
	}
	return r, nil
}
