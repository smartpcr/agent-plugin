package model_test

import (
	"context"
	"encoding/json"
	"iter"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	tkmodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/model"
	"golang.org/x/text/language"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

const route vocab.RouteID = "translate-test"

// probe is the scripted model with a handler that, when the runtime dispatches
// an attempt, reads the store for the committed translation/request first.
type probe struct {
	inner *tkmodel.Scripted
	check func()
}

func (p probe) Prepare(ctx context.Context, r vocab.RouteID, m string, cfg vocab.CallConfig) (llm.Call, error) {
	c, err := p.inner.Prepare(ctx, r, m, cfg)
	return probeCall{c, p.check}, err
}

type probeCall struct {
	llm.Call
	check func()
}

func (c probeCall) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	c.check()
	return c.Call.Attempt(ctx, req)
}

// process is one process over the sqlite home at path: the translate service
// with the model provider over a runtime serving route with adapter.
type process struct {
	svc  session.Service
	tr   *translate.Service
	st   *sqlite.Store
	stop func()
}

func boot(t *testing.T, path string, adapter llm.Adapter) process {
	t.Helper()
	root := cordis.New()
	rt := llm.New(llm.WithInterception(root))
	if adapter != nil {
		tkmodel.RegisterRoute(t, rt, llm.Route{ID: route, Adapter: adapter,
			Models: []llm.Model{{Name: "m1", Efforts: []string{"low", "medium", "high"}}}, Defaults: vocab.Controls{Effort: "high"}})
	}
	reg := views.New()
	tr := must(translate.New(reg, translate.Config{}))
	must(tr.Registry().Register(model.New(rt, model.Config{})))
	st := must(sqlite.Open(bg, path))
	return process{svc: session.NewService(root, st, session.Config{Folder: reg}), tr: tr, st: st, stop: func() {
		tr.Close()
		root.Dispose()
		if err := st.Close(bg); err != nil {
			t.Error(err)
		}
	}}
}

// Scenario: Request committed before dispatch, outcome persisted. A paragraph is
// translated by the model provider whose handler reads the store when called;
// translation/request is already committed then, translation/outcome follows it,
// and the translations fold rebuilt from the reopened store holds the result.
//
//dsh:test DH-T-XMISC-1, DH-T-XMISC-2
func TestRequestCommittedBeforeDispatchOutcomePersisted(t *testing.T) {
	path := temphome.New(t).DB()
	scripted := tkmodel.NewScripted(t, tkmodel.Answer("第二段。"))
	var id session.ID
	var h session.Handle
	var sawRequest *translate.Request
	check := func() {
		if d, n := h.Durable(), h.Len(); d != n {
			t.Errorf("at dispatch the log is durable to %d of %d: the request was not flushed", d, n)
		}
		r, err := sqliteReader(t, path, id)
		if err != nil {
			t.Errorf("read the store at dispatch: %v", err)
			return
		}
		for _, rec := range r {
			if rec.Type == translate.RequestType.Name() {
				var rq translate.Request
				if err := json.Unmarshal([]byte(rec.Payload), &rq); err != nil {
					t.Error(err)
				}
				sawRequest = &rq
			}
		}
	}
	p := boot(t, path, probe{inner: scripted, check: check})
	h = must(p.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	id = h.ID()
	user := must(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("think")))
	asst := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil,
		vocab.ReasoningBlock("First paragraph.\n\nSecond paragraph.\n\n```\ncode()\n```", "", false), vocab.TextBlock("done")))
	rs := must(h.AppendGroup(bg, []event.Draft{
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: route})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asst})),
	}))
	must(h.Flush(bg))
	f := translate.Fragment{Seq: rs[2].Seq, Block: 0, Para: 1}
	sp := must(translate.ParseSpec(model.ID, "en", "zh"))

	if _, err := p.tr.Translate(bg, h, translate.Fragment{Seq: f.Seq, Para: 2}, sp); err == nil {
		t.Fatal("a code block was translated")
	}
	if got, err := p.tr.Translate(bg, h, f, sp); err != nil || got != "第二段。" {
		t.Fatalf("Translate = %q, %v", got, err)
	}
	if sawRequest == nil || sawRequest.Text != "Second paragraph." || sawRequest.Route != route ||
		sawRequest.System != model.System(language.English, language.Chinese) || sawRequest.Effort != "low" {
		t.Fatalf("at dispatch the store held request %+v", sawRequest)
	}
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	p.stop()

	// Reopen: the log holds the request then its outcome, and the fold rebuilt
	// from the store answers Lookup without sending.
	p = boot(t, path, nil)
	defer p.stop()
	h2, _, err := p.svc.Open(bg, nil, id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close(bg)
	var reqSeq event.Seq
	var outcomes []translate.OutcomePayload
	for _, ev := range must(h2.Read(bg, 0, 0)) {
		switch ev.Type() {
		case translate.RequestType.Name():
			reqSeq = ev.Seq()
		case translate.OutcomeType.Name():
			o := must(translate.OutcomeType.As(ev))
			if ev.Seq() <= reqSeq {
				t.Errorf("outcome at %d does not follow its request at %d", ev.Seq(), reqSeq)
			}
			outcomes = append(outcomes, o)
		}
	}
	if len(outcomes) != 1 || outcomes[0].RequestSeq != reqSeq || outcomes[0].Outcome != translate.OutcomeOK {
		t.Fatalf("outcomes = %+v, want one ok for request %d", outcomes, reqSeq)
	}
	fold := must(p.tr.Fold(bg, h2))
	if len(fold.Done) != 1 || len(fold.Pending) != 0 {
		t.Fatalf("translations fold = %+v", fold)
	}
	if got, ok, err := p.tr.Lookup(bg, h2, f, sp); err != nil || !ok || got != "第二段。" {
		t.Fatalf("Lookup after reopen = %q, %v, %v", got, ok, err)
	}
	at := scripted.Attempts()
	if n := len(at); n != 1 {
		t.Fatalf("%d attempts, want 1", n)
	}
	// The model is told the target language, and is asked at the lowest effort
	// though the route's default is higher.
	if e := at[0].Config.Controls.Effort; e != "low" {
		t.Errorf("dispatched effort %q, want the lowest, low", e)
	}
	msgs := must(at[0].Request.Messages())
	if len(msgs) != 2 || msgs[0].Role() != vocab.RoleSystem || msgs[1].Role() != vocab.RoleUser {
		t.Fatalf("dispatched %d messages, want system then user", len(msgs))
	}
	if sys := msgs[0].Blocks()[0].Text.Text; !strings.Contains(sys, "Target language: zh.") || !strings.Contains(sys, "Source language: en.") {
		t.Errorf("the system text does not name the languages: %q", sys)
	}
	if u := msgs[1].Blocks()[0].Text.Text; u != "Second paragraph." {
		t.Errorf("dispatched user text %q", u)
	}
}

// A session nobody holds is translated by the model provider: the request is
// committed by a maintenance append before dispatch, the model request is
// rebuilt from it, its outcome follows, and no session is made live (U-K2-13).
//
//dsh:test DH-T-XMISC-2
func TestAFreeSessionIsTranslatedFromItsCommittedRequest(t *testing.T) {
	path := temphome.New(t).DB()
	scripted := tkmodel.NewScripted(t, tkmodel.Answer("段落。"))
	var id session.ID
	committed := false
	p := boot(t, path, probe{inner: scripted, check: func() {
		for _, rec := range must(sqliteReader(t, path, id)) {
			committed = committed || rec.Type == translate.RequestType.Name()
		}
	}})
	defer p.stop()
	h := must(p.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	id = h.ID()
	asst := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock("A paragraph.", "", false)))
	rs := must(h.AppendGroup(bg, []event.Draft{
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: route})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asst})),
	}))
	must(h.Flush(bg))
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	f := translate.Fragment{Seq: rs[1].Seq}
	sp := must(translate.ParseSpec(model.ID, "", "zh"))
	if got, err := p.tr.TranslateIn(bg, p.svc, id, f, sp); err != nil || got != "段落。" {
		t.Fatalf("TranslateIn = %q, %v", got, err)
	}
	if !committed {
		t.Error("the request was not committed when the model was called")
	}
	if n := len(p.svc.Live()); n != 0 {
		t.Errorf("%d sessions made live", n)
	}
	at := scripted.Attempts()
	if len(at) != 1 {
		t.Fatalf("%d attempts, want 1", len(at))
	}
	if msgs := must(at[0].Request.Messages()); len(msgs) != 2 || msgs[1].Blocks()[0].Text.Text != "A paragraph." {
		t.Errorf("the rebuilt request sent %d messages", len(msgs))
	}
	var order []string
	for _, rec := range must(sqliteReader(t, path, id)) {
		if rec.Type == translate.RequestType.Name() || rec.Type == translate.OutcomeType.Name() {
			order = append(order, rec.Type)
		}
	}
	if !slices.Equal(order, []string{translate.RequestType.Name(), translate.OutcomeType.Name()}) {
		t.Errorf("the log holds %q, want the request then its outcome", order)
	}
}

// Requests to different target languages differ in what the model sees, not
// only in their identity.
func TestSystemNamesTheTarget(t *testing.T) {
	fr, zh := model.System(language.Und, language.French), model.System(language.Und, language.Chinese)
	if fr == zh || !strings.HasPrefix(fr, model.Instruction) || !strings.Contains(fr, "Target language: fr.") ||
		strings.Contains(fr, "Source language") {
		t.Errorf("System(und, fr) = %q; System(und, zh) = %q", fr, zh)
	}
}

// sqliteReader reads session id's committed records through its own store
// connection, as another reader of the home would.
func sqliteReader(t *testing.T, path string, id session.ID) ([]event.Record, error) {
	t.Helper()
	st, err := sqlite.Open(bg, path)
	if err != nil {
		return nil, err
	}
	defer st.Close(bg)
	r, err := st.OpenRead(bg, string(id))
	if err != nil {
		return nil, err
	}
	defer r.Close(bg)
	return r.Read(bg, 0, 0, store.ReadOptions{})
}

// A failed attempt is one failed outcome; nothing is retried and nothing is
// saved.
//
//dsh:test DH-T-XMISC-2
func TestAFailedSendIsOneFailedOutcome(t *testing.T) {
	path := temphome.New(t).DB()
	scripted := tkmodel.NewScripted(t, tkmodel.Fails(&vocab.Failure{Code: vocab.CodeServer, Class: vocab.Permanent, Message: "down"}))
	p := boot(t, path, scripted)
	defer p.stop()
	h := must(p.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	defer h.Close(bg)
	asst := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock("Only paragraph.", "", false)))
	rs := must(h.AppendGroup(bg, []event.Draft{
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: route})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asst})),
	}))
	must(h.Flush(bg))
	f := translate.Fragment{Seq: rs[1].Seq}
	sp := must(translate.ParseSpec(model.ID, "", "zh"))
	if _, err := p.tr.Translate(bg, h, f, sp); err == nil {
		t.Fatal("a failed attempt translated")
	}
	if n := len(scripted.Attempts()); n != 1 {
		t.Errorf("%d attempts, want 1", n)
	}
	var outs []translate.OutcomePayload
	for _, ev := range must(h.Read(bg, 0, 0)) {
		if o, err := translate.OutcomeType.As(ev); err == nil {
			outs = append(outs, o)
		}
	}
	if len(outs) != 1 || outs[0].Outcome != translate.OutcomeFailed || outs[0].ErrorClass != string(vocab.Permanent) {
		t.Fatalf("outcomes = %+v", outs)
	}
	if _, ok, err := p.tr.Lookup(bg, h, f, sp); ok || err != nil {
		t.Errorf("Lookup after a failure = %v, %v", ok, err)
	}
}
