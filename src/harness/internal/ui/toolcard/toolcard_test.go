package toolcard

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// The evidence of call c1, one draft per journal record.
func callDraft() event.Draft {
	return must(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "shell", Arguments: `{"command":"ls /home/me/repo/src","cwd":"/home/me/repo"}`}))
}

func askedDraft() event.Draft {
	return must(approval.AskedType.Draft(approval.Asked{ID: "ap1", Kind: approval.KindApproval, Agent: "root", Tool: "shell", Call: "c1", Reason: "runs a command"}))
}

func decidedDraft(o approval.Outcome) event.Draft {
	return must(approval.DecidedType.Draft(approval.Decided{ID: "ap1", Tool: "shell", Call: "c1", Outcome: o, By: approval.By{Principal: "owner"}}))
}

// resultDraft is c1's tool/result carrying meta as its source data; text is
// what the model was given.
func resultDraft(isError bool, meta, text string) event.Draft {
	var src *vocab.Source
	if meta != "" {
		src = &vocab.Source{Kind: "tool", Producers: []string{"tools"}, Data: json.RawMessage(meta)}
	}
	m := must(vocab.RestoreMessage("r1", vocab.RoleTool, src, vocab.ToolResultBlock("c1", isError, vocab.TextPart(text))))
	return must(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{Message: m, CallID: "c1", IsError: isError}))
}

// closerDraft is the closer the session writes for c1 when it reopens a log
// the host died in: started is whether its tool/call began it.
func closerDraft(started bool) event.Draft {
	ds := must(surface.Closers(surface.Brackets{Calls: []surface.Call{{ID: "c1", Name: "shell", Started: started}}}, surface.CauseInterrupted, 9))
	return ds[0]
}

// lateDraft is c1's tool/late-return, as tools/core's deadline writes it.
func lateDraft(ok bool) event.Draft {
	return must(tools.LateReturnType.Draft(tools.LateReturn{CallID: "c1", Tool: "shell", OK: ok}))
}

// events stamps drafts as records 1, 2, ...
func events(ds ...event.Draft) []event.Event {
	out := make([]event.Event, len(ds))
	for i, d := range ds {
		out[i] = event.Of(must(d.Stamp(event.Seq(i+1), 0)))
	}
	return out
}

// fold is the card's facts after evs, through the node definition's own Match
// and Fold as C79 runs them: the start first, then its updates.
func fold(t *testing.T, evs []event.Event) Facts {
	t.Helper()
	d := Def()
	var s transcript.State
	for i, ev := range evs {
		id, role, _, ok := d.Match(ev)
		if !ok || id != "c1" {
			t.Fatalf("event %d (%s) does not match call c1: %q %v", i, ev.Type(), id, ok)
		}
		if (role == transcript.Start) != (i == 0) {
			t.Fatalf("event %d (%s) has role %v", i, ev.Type(), role)
		}
		s = d.Fold(s, ev)
	}
	var f Facts
	if err := json.Unmarshal(s, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// histories are the journal evidence of a card in each state the log can
// record; preparing is the live stream's, so no history folds to it.
var histories = map[State]func() []event.Event{
	WaitingApproval: func() []event.Event { return events(callDraft(), askedDraft()) },
	Running: func() []event.Event {
		return events(callDraft(), askedDraft(), decidedDraft(approval.OutcomeAllowedOnce))
	},
	Finished: func() []event.Event {
		return events(callDraft(), resultDraft(false, `{"stage":"shape"}`, "README.md\n/home/me/repo/src/main.go\n<b>not markup</b>"))
	},
	Failed: func() []event.Event {
		return events(callDraft(), resultDraft(true, `{"code":"tools/timeout","stage":"body"}`, "tools/timeout: the call ran past its budget"))
	},
	Denied: func() []event.Event {
		return events(callDraft(), askedDraft(), decidedDraft(approval.OutcomeRejected),
			resultDraft(true, `{"code":"approval/rejected","stage":"approval","by":"owner"}`, "approval/rejected: the owner rejected the call"))
	},
	Cancelled: func() []event.Event {
		return events(callDraft(), resultDraft(true, `{"code":"tools/aborted","stage":"body"}`, "tools/aborted: the turn was cancelled"))
	},
	NotStarted: func() []event.Event {
		return events(resultDraft(true, `{"code":"tools/not-started","stage":"resolve"}`, `tools/not-started: "shell" is not a tool of this step`))
	},
	OutcomeUnknown: func() []event.Event {
		return events(callDraft(), askedDraft(), decidedDraft(approval.OutcomeAllowedOnce), closerDraft(true))
	},
}

// Every state pinned: a card in each of the nine states, drawn in en and zh,
// equals its golden (TC-12g). Each logged state's card is the fold of the
// journal sequence the state machine names for it; the preparing card is the
// live stream's row, drawn from what the stream knows (name and arguments).
func TestEveryStateMatchesItsGolden(t *testing.T) {
	for _, st := range States {
		f := Facts{Call: "c1", Name: "shell", Args: `{"command":"ls /home/me/repo/src","cwd":"/home/me/repo"}`, State: Preparing}
		if st != Preparing {
			if f = fold(t, histories[st]()); f.State != st {
				t.Fatalf("history of %s folds to %s", st, f.State)
			}
		}
		f.Cwd, f.Home = "/home/me/repo", "/home/me"
		for _, lang := range ui.Langs {
			h := must(HTML(ui.Req{Lang: lang}, f)).String()
			golden.Assert(t, string(st)+"-"+lang, h+"\n")
		}
	}
}

// P-214 (6): mcp/authorization-required at resolve is a call that never started,
// so its tool/result alone starts the card and it reads not-started; from the
// body, where the call had its record and its approval, it reads failed.
func TestAuthorizationRefusalReadsByItsStage(t *testing.T) {
	const text = `mcp/authorization-required: MCP server "web" needs its account linked; nothing was sent`
	refusal := func(stage string) event.Draft {
		return resultDraft(true, `{"code":"mcp/authorization-required","stage":"`+stage+`","by":"mcp.fleet/account"}`, text)
	}
	for _, tc := range []struct {
		name string
		evs  []event.Event
		want State
	}{
		{"resolve", events(refusal("resolve")), NotStarted},
		{"body", events(callDraft(), askedDraft(), decidedDraft(approval.OutcomeAllowedOnce), refusal("body")), Failed},
	} {
		f := fold(t, tc.evs)
		if f.State != tc.want || f.Result == nil || f.Result.Code != "mcp/authorization-required" {
			t.Fatalf("%s: folds to %s with %+v; want %s with the code", tc.name, f.State, f.Result, tc.want)
		}
		if h := must(HTML(ui.Req{Lang: ui.Langs[0]}, f)).String(); !strings.Contains(h, `data-state="`+string(tc.want)+`"`) || !strings.Contains(h, "mcp/authorization-required") {
			t.Fatalf("%s draws %s", tc.name, h)
		}
	}
}

// P-214 (6): the card of a call refused at resolve reads not-started with its code
// when the transcript draws the record as it arrives, and again when the session
// is reopened from its home and the page is loaded.
func TestAuthorizationRefusalReadsTheSameAfterReload(t *testing.T) {
	home := temphome.New(t)
	open := func() (*sqlite.Store, session.Service) {
		r := cordis.New()
		r.Loggers().ClearExporters()
		t.Cleanup(r.Dispose)
		st := must(sqlite.OpenHome(t.Context(), home))
		return st, session.NewService(r, st, session.Config{})
	}
	reads := func(when, drawn string) {
		t.Helper()
		if strings.Count(drawn, `data-call="c1"`) != 1 || !strings.Contains(drawn, `data-call="c1" data-state="not-started"`) || !strings.Contains(drawn, "mcp/authorization-required") {
			t.Errorf("%s the card is not a not-started one with its code:\n%s", when, drawn)
		}
	}
	service := func(st *sqlite.Store) (*query.Service, *transcript.Service) {
		q := query.New(st)
		tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
		must(tr.Define(Def()))
		return q, tr
	}
	en := ui.Req{Lang: "en", Tab: "t1"}

	st, svc := open()
	h := must(svc.Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}}))
	use := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ToolUseBlock("c1", "mcp__web__echo", json.RawMessage(`{"text":"hi"}`))))
	must(h.AppendGroup(t.Context(), []event.Draft{
		must(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: use})),
	}))
	q, tr := service(st)
	if page := must(tr.Page(t.Context(), en, "s1")).Main.String(); strings.Contains(page, `data-call="c1"`) {
		t.Fatalf("a card before the result:\n%s", page)
	}
	must(h.AppendGroup(t.Context(), []event.Draft{resultDraft(true, `{"code":"mcp/authorization-required","stage":"resolve","by":"mcp.fleet/account"}`,
		`mcp/authorization-required: MCP server "web" needs its account linked; nothing was sent`)}))
	recs := must(q.Observe(t.Context(), "s1", query.Window{Limit: 100})).Events
	rec := recs[len(recs)-1]
	reads("live", tr.Events(en, []stream.Event{{Name: stream.EventSession, ID: fmt.Sprintf("s1:%d", rec.Seq), Record: rec}}).String())
	if err := h.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	st, svc = open()
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	h, _, err := svc.Open(t.Context(), nil, "s1", session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(t.Context()) })
	_, tr = service(st)
	reads("after the reload", must(tr.Page(t.Context(), en, "s1")).Main.String())
}

// A preparing card shows the argument fields complete so far while the model
// writes the call (DH-D-UTIL-12, TC-28 gate half): its argument deltas fed one
// byte per frame through the transcript's live tail (Service.Live, the path
// the stream hub draws), the tail's row at every step holds exactly the fields
// whose values have fully arrived. The live tail keeps one reader per call;
// transcript/live's tests pin that each value is read once.
//
//dsh:test DH-T-UTIL-10
func TestPreparingCardShowsFieldsCompleteSoFar(t *testing.T) {
	full := `{"path":"/home/me/repo/a.go","line":12,"opts":{"all":true}}`
	want := map[int][]string{
		len(`{"path":"/home/me/re`):                    nil,
		len(`{"path":"/home/me/repo/a.go",`):           {`"path": "/home/me/repo/a.go"`},
		len(`{"path":"/home/me/repo/a.go","line":12`):  {`"path": "/home/me/repo/a.go"`},
		len(`{"path":"/home/me/repo/a.go","line":12,`): {`"path": "/home/me/repo/a.go"`, `"line": 12`},
		len(full) - 1: {`"path": "/home/me/repo/a.go"`, `"line": 12`, `"all": true`},
		len(full):     {`"path": "/home/me/repo/a.go"`, `"line": 12`, `"all": true`},
	}
	tr := transcript.New(transcript.Options{})
	if _, err := tr.Define(Def()); err != nil {
		t.Fatal(err)
	}
	env := ui.Req{Lang: "en", Tab: "t1"}
	frame := func(seq int, f agent.StreamFrame) stream.LiveTail {
		f.Session, f.Turn, f.Step, f.Attempt, f.Seq = "s1", 1, 1, 1, seq
		return stream.LiveTail{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Frames: []agent.StreamFrame{f}}
	}
	tr.Live(env, "s1", frame(0, agent.StreamFrame{Kind: agent.FrameStart}))
	var row string
	for i := range len(full) {
		f := agent.StreamFrame{Kind: agent.FrameChunk, Call: "c1", Args: full[i : i+1]}
		if i == 0 {
			f.Tool = "read"
		}
		// A flush that changes nothing draws nothing; the row stays as drawn.
		if h := tr.Live(env, "s1", frame(i+1, f)).String(); h != "" {
			row = html.UnescapeString(h)
		}
		w, check := want[i+1]
		if !check {
			continue
		}
		if !strings.Contains(row, `class="t-live-call"`) || !strings.Contains(row, "read") {
			t.Fatalf("after %d bytes the live tail has no preparing row for read:\n%s", i+1, row)
		}
		for _, x := range w {
			if !strings.Contains(row, x) {
				t.Errorf("after %d bytes the row lacks %s:\n%s", i+1, x, row)
			}
		}
		if len(w) == 0 && strings.Contains(row, "tc-args") {
			t.Errorf("after %d bytes the row shows arguments before any field is complete:\n%s", i+1, row)
		}
	}
}

// No state without a journal record: a logged call with no other record reads
// running (and nothing folds to preparing); a call whose approval was asked and
// not answered reads waiting-approval, never running; a repeated ask after the
// answer does not wait again; and a decision for another state, a repeated
// result or a late approval never moves a settled card.
func TestNoStateWithoutAJournalRecord(t *testing.T) {
	if f := fold(t, histories[WaitingApproval]()); f.State != WaitingApproval || f.Result != nil || f.Decision != "" {
		t.Fatalf("asked without an answer = %+v", f)
	}
	if f := fold(t, events(callDraft())); f.State != Running || f.Decision != "" {
		t.Fatalf("a call with no other record = %+v, want running with no decision", f)
	}
	for st, h := range histories {
		for i := range h() {
			if f := fold(t, h()[:i+1]); f.State == Preparing {
				t.Errorf("the first %d records of the %s history fold to preparing", i+1, st)
			}
		}
	}
	if f := fold(t, events(callDraft(), askedDraft(), decidedDraft(approval.OutcomeAllowedOnce), askedDraft())); f.State != Running {
		t.Errorf("an ask after the call was allowed = %s, want running", f.State)
	}
	for o, want := range map[approval.Outcome]State{
		approval.OutcomeAllowedOnce: Running, approval.OutcomeAllowedByGrant: Running,
		approval.OutcomeRejected: Denied, approval.OutcomeUnavailable: Denied, approval.OutcomeCancelled: Cancelled,
	} {
		if f := fold(t, events(callDraft(), askedDraft(), decidedDraft(o))); f.State != want {
			t.Errorf("decided %s = %s, want %s", o, f.State, want)
		}
	}
	if f := fold(t, histories[Denied]()); f.State != Denied || f.Result == nil || f.Result.Code != "approval/rejected" || f.Result.By != "owner" {
		t.Fatalf("a rejected call's result was not kept: %+v", f)
	}
	f := fold(t, histories[Finished]())
	for _, ev := range events(askedDraft(), decidedDraft(approval.OutcomeRejected), closerDraft(true)) {
		f = must(Fold(f, ev))
	}
	if f.State != Finished || f.Result.Code != "" {
		t.Fatalf("a settled card moved: %+v", f)
	}
	if _, err := Fold(Facts{}, events(must(event.TurnStartType.Draft(event.TurnStart{Turn: 1})))[0]); err == nil {
		t.Fatal("a turn/start folded into a card")
	}
}

// The closers decide what a reopened log shows: a call begun by its tool/call
// is outcome-unknown, one held by an unanswered approval is denied, and one no
// tool/call began starts its own not-started card.
func TestClosersSettleAsTheLogSays(t *testing.T) {
	if f := fold(t, events(callDraft(), closerDraft(true))); f.State != OutcomeUnknown || f.Result.Code != "tools/outcome-unknown" {
		t.Errorf("a started call closed = %+v", f)
	}
	held := must(surface.Closers(surface.Brackets{Calls: []surface.Call{{ID: "c1", Name: "shell", Started: true, Held: "ap1"}}}, surface.CauseInterrupted, 9))[0]
	if f := fold(t, events(callDraft(), askedDraft(), held)); f.State != Denied {
		t.Errorf("a held call closed = %s, want denied", f.State)
	}
	if f := fold(t, events(closerDraft(false))); f.State != NotStarted || f.Name != "" {
		t.Errorf("a call never begun, closed = %+v", f)
	}
}

// A late return adds "returned later" with success or failure to an
// outcome-unknown card and leaves it outcome-unknown: the model was answered
// that the outcome is unknown, and the log still says so.
func TestLateReturnKeepsOutcomeUnknown(t *testing.T) {
	en := ui.Req{Lang: "en"}
	for _, ok := range []bool{true, false} {
		f := fold(t, events(callDraft(), closerDraft(true), lateDraft(ok), lateDraft(!ok)))
		if f.State != OutcomeUnknown || f.Late == nil || f.Late.OK != ok || f.Result.Code != "tools/outcome-unknown" {
			t.Fatalf("late return ok=%v folds to %+v", ok, f)
		}
		want, attr := en.T(msg.ToolcardReturnedFailed), `data-late="failed"`
		if ok {
			want, attr = en.T(msg.ToolcardReturnedLater), `data-late="ok"`
		}
		h := must(HTML(en, f)).String()
		if !strings.Contains(h, want) || !strings.Contains(h, attr) || !strings.Contains(h, `data-state="outcome-unknown"`) || !strings.Contains(h, en.T(msg.ToolcardUnknownHint)) {
			t.Errorf("late return ok=%v drawn as:\n%s", ok, h)
		}
	}
	if h := must(HTML(en, fold(t, histories[OutcomeUnknown]()))).String(); strings.Contains(h, "tc-late") {
		t.Errorf("an outcome-unknown card with no late return says it returned:\n%s", h)
	}
}

// The approval decision that let a call run is on its card: a session grant
// reads "allowed by session grant", a one-time answer "allowed once".
func TestCardSaysWhatAllowedIt(t *testing.T) {
	en := ui.Req{Lang: "en"}
	for o, k := range map[approval.Outcome]msg.Key{approval.OutcomeAllowedByGrant: msg.ToolcardAllowedByGrant, approval.OutcomeAllowedOnce: msg.ToolcardAllowedOnce} {
		f := fold(t, events(callDraft(), askedDraft(), decidedDraft(o), resultDraft(false, `{"stage":"shape"}`, "ok")))
		h := must(HTML(en, f)).String()
		if f.State != Finished || f.Decision != o || !strings.Contains(h, `data-decision="`+string(o)+`"`) || !strings.Contains(h, en.T(k)) {
			t.Errorf("decided %s: %+v drawn as:\n%s", o, f, h)
		}
	}
	if h := must(HTML(en, fold(t, histories[Finished]()))).String(); strings.Contains(h, "tc-decision") || strings.Contains(h, "data-decision") {
		t.Errorf("a call no approval decided names a decision:\n%s", h)
	}
}

// Output is bounded and folded: a result past OutputHeadLines lines shows its
// head inside a closed disclosure and says how many lines are not shown;
// markup in arguments and output is text.
func TestOutputIsBoundedAndFolded(t *testing.T) {
	var b strings.Builder
	for i := range OutputHeadLines + 5 {
		fmt.Fprintf(&b, "line %d <script>\n", i)
	}
	f := Facts{Call: "c1", Name: "shell", Args: `{"x":"<img>"}`, State: Finished, Result: &Result{Text: b.String()}}
	c := must(Draw(ui.Req{Lang: "en"}, f))
	body := c.Body.String()
	switch {
	case !strings.Contains(body, `<details class="tc-output">`) || strings.Contains(body, "<details open"):
		t.Errorf("output is not folded: %.200q", body)
	case !strings.Contains(body, fmt.Sprintf("line %d", OutputHeadLines-1)) || strings.Contains(body, fmt.Sprintf("line %d ", OutputHeadLines)):
		t.Errorf("output not cut at %d lines", OutputHeadLines)
	case !strings.Contains(body, "5 more lines not shown."):
		t.Errorf("no cut note: ...%q", body[max(0, len(body)-200):])
	case strings.Contains(body, "<script>") || strings.Contains(c.Call.String(), "<img>"):
		t.Error("markup in arguments or output was drawn as markup")
	}
	if c := must(Draw(ui.Req{Lang: "en"}, Facts{Call: "c1", State: Running})); c.Body.String() != "" {
		t.Errorf("a card without output has a body: %q", c.Body)
	}
	if _, err := Draw(ui.Req{}, Facts{Call: "c1", State: "queued"}); err == nil {
		t.Error("a state outside the nine drew")
	}
}

// A result the pipeline cut before logging says so in words, outside the
// folded output, even when the pipeline's own marker lies past the shown head:
// incomplete logged output is not confused with the card's presentation cut.
func TestLoggedTruncationIsSaid(t *testing.T) {
	en := ui.Req{Lang: "en"}
	var b strings.Builder
	for i := range OutputHeadLines + 3 {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	b.WriteString("[output truncated by the pipeline]\n")
	m := `{"code":"tools/failed","stage":"body","truncated":true}`
	f := fold(t, events(callDraft(), resultDraft(true, m, b.String())))
	if !f.Result.Truncated {
		t.Fatalf("the pipeline's truncated flag was not folded: %+v", f.Result)
	}
	body := must(Draw(en, f)).Body.String()
	note := `<p class="tc-truncated" role="note">` + html.EscapeString(en.T(msg.ToolcardTruncated)) + `</p>`
	switch {
	case strings.Contains(body, "output truncated by the pipeline"):
		t.Fatalf("the marker was expected past the head: %q", body)
	case !strings.HasPrefix(body, note):
		t.Errorf("no visible truncation notice before the folded output: %.300q", body)
	case !strings.Contains(body, "4 more lines not shown."):
		t.Errorf("the presentation cut is not said apart from the truncation: ...%q", body[max(0, len(body)-200):])
	}
	f.Result.Truncated = false
	if body := must(Draw(en, f)).Body.String(); strings.Contains(body, "tc-truncated") {
		t.Errorf("an untruncated result says it was truncated: %.300q", body)
	}
}

// Restart shows outcome unknown, in process (flow F5): a stored session whose
// call was running when its writer stopped, reopened on the same home, draws
// its card outcome-unknown in the transcript, with no cancel action. The
// process-level run over the built dsh is TC-14s.
func TestReopenedSessionDrawsOutcomeUnknown(t *testing.T) {
	home := temphome.New(t)
	open := func() (*sqlite.Store, session.Service) {
		r := cordis.New()
		r.Loggers().ClearExporters()
		t.Cleanup(r.Dispose)
		st := must(sqlite.OpenHome(t.Context(), home))
		return st, session.NewService(r, st, session.Config{})
	}
	st, svc := open()
	h := must(svc.Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}}))
	use := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ToolUseBlock("c1", "shell", json.RawMessage(`{"command":"sleep 100"}`))))
	must(h.AppendGroup(t.Context(), []event.Draft{
		must(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: use})),
		callDraft(), askedDraft(), decidedDraft(approval.OutcomeAllowedOnce),
	}))
	if err := h.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	st, svc = open()
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	h, rep, err := svc.Open(t.Context(), nil, "s1", session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(t.Context()) })
	if !rep.Interrupted {
		t.Fatal("the reopened session was not interrupted")
	}
	q := query.New(st)
	tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
	must(tr.Define(Def()))
	page := must(tr.Page(t.Context(), ui.Req{Lang: "en"}, "s1")).Main.String()
	if !strings.Contains(page, `data-call="c1" data-state="outcome-unknown"`) || strings.Contains(page, `data-state="running"`) {
		t.Fatalf("the reopened card is not outcome-unknown:\n%s", page)
	}
	if strings.Contains(strings.ToLower(page), "cancel") {
		t.Fatalf("the outcome-unknown card offers a cancel action:\n%s", page)
	}
}

// TestTodoRowDrawsTheList is the transcript half of DH-D-TOOLS-8: each
// todo/write is its own row, drawn as the list it wrote with how many are done.
func TestTodoRowDrawsTheList(t *testing.T) {
	d := TodoDef()
	w := must(todo.WriteType.Draft(todo.WritePayload{CallID: "c1", Todos: []todo.Item{
		{Content: "read <a>", Status: todo.Completed}, {Content: "edit", Status: todo.InProgress}, {Content: "test", Status: todo.Pending}}}))
	ev := events(w)[0]
	id, role, _, ok := d.Match(ev)
	if !ok || role != transcript.Start || id != "1" {
		t.Fatalf("match %q %v %v", id, role, ok)
	}
	h := d.View(d.Fold(nil, ev), ui.Req{Lang: "en"}).Shell.String()
	for _, want := range []string{"Tasks: 1 of 3 done", `data-status="completed">read &lt;a&gt;`, `data-status="in_progress">edit`, `data-status="pending">test`} {
		if !strings.Contains(h, want) {
			t.Errorf("row lacks %q:\n%s", want, h)
		}
	}
	if !strings.Contains(d.View(d.Fold(nil, ev), ui.Req{Lang: "zh"}).Shell.String(), "已完成 1 / 3") {
		t.Error("zh row is not translated")
	}
}
