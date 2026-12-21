package allprompts_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title/allprompts"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// DH-T-XMISC-7: the two golden prompts, initial and anchored on the current
// generated title; a fallback or a user title does not anchor it.
func TestPromptsGolden(t *testing.T) {
	p := allprompts.New(title.GeneratorConfig{TargetWords: 5, TargetCJKCharacters: 10})
	if p.ID() != allprompts.ID || p.Cadence() != title.EveryPrompt || !p.ChangeOnly() {
		t.Fatalf("provider %s, cadence %v, change-only %v", p.ID(), p.Cadence(), p.ChangeOnly())
	}
	prompts := []title.Message{{Seq: 3, Text: "fix the login bug"}, {Seq: 9, Text: "and add a test for it"}}
	render := func(in title.Input) string {
		pr := must(p.Prompt(in))
		var b strings.Builder
		fmt.Fprintf(&b, "system: %s\n", pr.System)
		for _, m := range pr.Messages {
			fmt.Fprintf(&b, "message %d: %s\n", m.Seq, m.Text)
		}
		return b.String()
	}
	initial := render(title.Input{Prompts: prompts, Current: title.Title{Text: "fix the login bug", Source: title.SourceFallback}})
	golden.Assert(t, "prompts/initial", initial)
	golden.Assert(t, "prompts/anchored", render(title.Input{Prompts: prompts, Current: title.Title{Text: `Login "bug" fix`, Source: title.SourceGenerated}}))
	if got := render(title.Input{Prompts: prompts, Current: title.Title{Text: "Mine", Source: title.SourceUser}, Refresh: true}); got != initial {
		t.Errorf("a user title anchored the prompt:\n%s", got)
	}
	if _, err := p.Prompt(title.Input{}); herr.Kind(err) != title.CodeNoInput {
		t.Errorf("Prompt with no prompts: %v, want %s", err, title.CodeNoInput)
	}
}

// rig is session.title selecting all-prompts, title.all-prompts, and a model
// that plays replies in order.
type rig struct {
	root   *cordis.Context
	svc    session.Service
	titles *title.Service
	ap     *cordis.Fiber
	ended  chan struct{}
	calls  int
}

type modelFunc func(context.Context, session.Request) (title.Attempt, error)

func (f modelFunc) Attempt(ctx context.Context, req session.Request) (title.Attempt, error) {
	return f(ctx, req)
}

func newRig(t *testing.T, gen title.GeneratorConfig, replies ...string) *rig {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	must(0, must(root.Apply("views", func(c *cordis.Context) error {
		_, err := views.Key.Provide(c, reg)
		return err
	})).Wait())
	if gen.Route == "" {
		gen.Route = "replay"
	}
	if err := must(root.Use(title.Component, title.ComponentConfig{Title: title.Config{Provider: allprompts.ID}, Generator: gen})).Wait(); err != nil {
		t.Fatal(err)
	}
	r := &rig{root: root, titles: must(title.Key.Get(root)), ended: make(chan struct{}, 16)}
	r.ap = must(root.Use(allprompts.Component, struct{}{}))
	if err := r.ap.Wait(); err != nil {
		t.Fatal(err)
	}
	release := r.titles.Use(modelFunc(func(context.Context, session.Request) (title.Attempt, error) {
		if r.calls >= len(replies) {
			return title.Attempt{}, fmt.Errorf("no reply %d", r.calls+1)
		}
		m := must(vocab.RestoreMessage(fmt.Sprintf("t%d", r.calls), vocab.RoleAssistant, nil, vocab.TextBlock(replies[r.calls])))
		r.calls++
		return title.Attempt{Message: &m, Finish: vocab.Finish{Reason: vocab.FinishStop}}, nil
	}))
	t.Cleanup(release)
	must(session.Committed.On(root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == event.TurnEndType.Name() {
			r.ended <- struct{}{}
		}
		return nil
	}))
	r.svc = session.NewService(root, memstore.New(), session.Config{Folder: reg})
	t.Cleanup(r.titles.Wait)
	return r
}

func (r *rig) create(t *testing.T, hd session.Header) session.Session {
	t.Helper()
	h := must(r.svc.Create(bg, nil, session.CreateOptions{Header: hd, Scope: scope.Key{}}))
	t.Cleanup(func() { _ = h.Close(bg) })
	return h
}

// turn appends turn n with the user's prompt, ends it and waits until the
// generation it was due, if any, has settled.
func (r *rig) turn(t *testing.T, h session.Session, n int, text string) title.Title {
	t.Helper()
	user := must(vocab.RestoreMessage(fmt.Sprintf("u%d", n), vocab.RoleUser, nil, vocab.TextBlock(text)))
	must(h.AppendGroup(bg, []event.Draft{
		must(event.TurnStartType.Draft(event.TurnStart{Turn: n})),
		must(event.StepStartType.Draft(event.StepStart{Turn: n, Step: 1})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
		must(event.StepEndType.Draft(event.StepEnd{Turn: n, Step: 1})),
		must(event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}})),
	}))
	must(h.Flush(bg))
	select {
	case <-r.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("turn/end was never delivered")
	}
	r.titles.Wait()
	return must(r.titles.Get(bg, h.ID()))
}

// log is h's title events by type: requests, attempts and titles.
func log(t *testing.T, h session.Session) (reqs []title.RequestPayload, attempts []title.AttemptPayload, titles []title.TitlePayload) {
	t.Helper()
	for _, ev := range must(h.Read(bg, 0, int(h.Len()))) {
		switch ev.Type() {
		case title.RequestType.Name():
			reqs = append(reqs, must(title.RequestType.As(ev)))
		case title.AttemptType.Name():
			attempts = append(attempts, must(title.AttemptType.As(ev)))
		case title.TitleType.Name():
			titles = append(titles, must(title.TitleType.As(ev)))
		}
	}
	return reqs, attempts, titles
}

// Scenario "Title event only on change" (DH-T-XMISC-7): three prompts, each
// generating once from all prompts so far; the third reply normalises to the
// second title, so its attempt is accepted and exactly two session/title
// events exist.
func TestTitleEventOnlyOnChange(t *testing.T) {
	r := newRig(t, title.GeneratorConfig{}, "Login bug", "Login bug and tests", "  Login bug\tand tests ")
	h := r.create(t, session.Header{})
	r.turn(t, h, 1, "fix the login bug")
	r.turn(t, h, 2, "now add a test for it")
	got := r.turn(t, h, 3, "thanks, continue")
	if got.Text != "Login bug and tests" || got.Source != title.SourceGenerated {
		t.Fatalf("title = %+v", got)
	}
	reqs, attempts, titles := log(t, h)
	if len(reqs) != 3 || len(attempts) != 3 {
		t.Fatalf("%d requests and %d attempts, want one of each per prompt", len(reqs), len(attempts))
	}
	for i, a := range attempts {
		if a.Outcome != title.OutcomeAccepted {
			t.Errorf("attempt %d settled %s, want accepted", i+1, a.Outcome)
		}
	}
	if len(titles) != 2 || titles[0].Title != "Login bug" || titles[1].Title != "Login bug and tests" {
		t.Fatalf("session/title events = %+v, want exactly the two that changed the title", titles)
	}
	for i, q := range reqs {
		if q.Provider != allprompts.ID || len(q.Messages) != i+1 {
			t.Errorf("request %d by %s holds %d prompts, want all-prompts with %d", i+1, q.Provider, len(q.Messages), i+1)
		}
	}
	if strings.Contains(reqs[0].System, `"Login bug"`) || !strings.Contains(reqs[2].System, `"Login bug and tests"`) {
		t.Errorf("anchoring: first %q, third %q", reqs[0].System, reqs[2].System)
	}
}

// A pinned title and a subagent session are never retitled; a renamed title
// stays.
func TestPinnedAndSubagentAreNotTitled(t *testing.T) {
	r := newRig(t, title.GeneratorConfig{}, "Login bug")
	h := r.create(t, session.Header{})
	r.turn(t, h, 1, "fix the login bug")
	must(r.titles.Rename(bg, h.ID(), "Mine"))
	if got := r.turn(t, h, 2, "something else entirely"); got.Text != "Mine" || got.Requests != 1 {
		t.Errorf("after a rename = %+v, want Mine and no second request", got)
	}
	sub := r.create(t, session.Header{Origin: "subagent", Creator: "parent"})
	if got := r.turn(t, sub, 1, "do the sub task"); got.Requests != 0 {
		t.Errorf("subagent title = %+v, want no request", got)
	}
}

// Over-limit input is reduced by A06's rule: the first prompt and the newest
// that fit, within MaxInputBytes.
func TestOverLimitInputIsReduced(t *testing.T) {
	r := newRig(t, title.GeneratorConfig{MaxInputBytes: 40}, "A", "B", "C")
	h := r.create(t, session.Header{})
	for i, p := range []string{"first prompt is here", "second prompt here", "third prompt here"} {
		r.turn(t, h, i+1, p)
	}
	reqs, _, _ := log(t, h)
	last := reqs[len(reqs)-1]
	total := 0
	for _, m := range last.Messages {
		total += len(m)
	}
	if total > 40 || last.Messages[0] != "first prompt is here" || last.Messages[len(last.Messages)-1] != "third prompt here" {
		t.Errorf("reduced request = %q (%d bytes), want the first and the newest within 40", last.Messages, total)
	}
}

// Unloading title.all-prompts unregisters the provider: no title is due and a
// Refresh names the unknown provider; mounting it again restores it.
func TestUnloadUnregisters(t *testing.T) {
	r := newRig(t, title.GeneratorConfig{}, "Login bug")
	h := r.create(t, session.Header{})
	r.ap.Dispose()
	if got := r.turn(t, h, 1, "fix the login bug"); got.Requests != 0 || got.Source != title.SourceFallback {
		t.Errorf("without the provider = %+v, want the fallback and no request", got)
	}
	if _, err := r.titles.Refresh(bg, h.ID()); herr.Kind(err) != title.CodeUnknownProvider {
		t.Errorf("Refresh without the provider: %v, want %s", err, title.CodeUnknownProvider)
	}
	if err := must(r.root.Use(allprompts.Component, struct{}{})).Wait(); err != nil {
		t.Fatal(err)
	}
	if got, err := r.titles.Refresh(bg, h.ID()); err != nil || got.Text != "Login bug" {
		t.Errorf("Refresh with the provider again = %+v, %v", got, err)
	}
}
