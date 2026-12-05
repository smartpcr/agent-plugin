package run_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/run"
)

func fold(t *testing.T, ds ...event.Draft) workflow.Runs {
	t.Helper()
	var s workflow.Runs
	for i, d := range ds {
		r, err := d.Stamp(event.Seq(i+1), int64(i+1))
		if err != nil {
			t.Fatal(err)
		}
		var changed bool
		if s, changed = workflow.ApplyRuns(s, event.Of(r)); !changed {
			t.Fatalf("event %d did not change the fold", i+1)
		}
	}
	return s
}

func draft[T any](t *testing.T, typ *event.Type[T], v T) event.Draft {
	t.Helper()
	d, err := typ.Draft(v)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func started(t *testing.T, id workflow.RunID) event.Draft {
	return draft(t, workflow.RunStartType, workflow.RunStart{RunID: id, HostingCall: "c1",
		Meta: workflow.Meta{Name: "review-all", Description: "review every package"}, Interpreter: "node",
		ScriptSHA256: strings.Repeat("0", 64), Limits: workflow.Limits{MaxAgents: 4, MaxConcurrent: 2, BudgetMs: 60000}})
}

func member(t *testing.T, typ *event.Type[workflow.MemberStart], id workflow.RunID, m workflow.Member) event.Draft {
	return draft(t, typ, workflow.MemberStart{RunID: id, Member: m})
}

func ended(t *testing.T, id workflow.RunID, m workflow.Member) event.Draft {
	return draft(t, workflow.MemberEndType, workflow.MemberEnd{RunID: id, Member: m})
}

// finished is a completed run of three members over two phases, one with no
// label.
func finished(t *testing.T) workflow.Row {
	a := workflow.Member{Seq: 1, Label: "api", Phase: "Review", Child: "s-a", Provider: "local", Model: "deepseek-chat"}
	b := workflow.Member{Seq: 2, Label: "ui", Phase: "Review", Child: "s-b", Provider: "local", Model: "deepseek-chat"}
	c := workflow.Member{Seq: 3, Phase: "Merge", Child: "s-c", Provider: "local"}
	ae, be, ce := a, b, c
	ae.Outcome, be.Outcome, ce.Outcome = workflow.MemberCompleted, workflow.MemberFailed, workflow.MemberCompleted
	s := fold(t, started(t, "wr1"),
		member(t, workflow.MemberStartType, "wr1", a), member(t, workflow.MemberStartType, "wr1", b),
		ended(t, "wr1", ae), ended(t, "wr1", be),
		member(t, workflow.MemberStartType, "wr1", c), ended(t, "wr1", ce),
		draft(t, workflow.RunEndType, workflow.RunEnd{RunID: "wr1", Stop: workflow.StopCompleted, AgentsStarted: 3,
			Cleanup: workflow.Cleanup{State: workflow.CleanupComplete}}))
	return s.Rows[0]
}

// TestFinishedRunNode: the fold row maps to the node with members grouped by
// phase in start order, labels falling back to the child id, and a completed
// run closed by default (DH-T-UIWORK-13, TC-33 gate half).
func TestFinishedRunNode(t *testing.T) {
	got := run.Build(finished(t))
	want := run.Node{ID: "wr1", Name: "review-all", Interpreter: "node", State: "completed", StateKey: msg.WorkRunCompleted,
		Settled: true, Phases: []run.Phase{
			{Title: "Review", Members: []run.Member{
				{Seq: 1, Label: "api", Provider: "local", Model: "deepseek-chat", Outcome: "completed", OutcomeKey: msg.WorkRunMemberCompleted, Link: "/sessions/s-a"},
				{Seq: 2, Label: "ui", Provider: "local", Model: "deepseek-chat", Outcome: "failed", OutcomeKey: msg.WorkRunMemberFailed, Link: "/sessions/s-b"},
			}},
			{Title: "Merge", Members: []run.Member{
				{Seq: 3, Label: "s-c", Provider: "local", Outcome: "completed", OutcomeKey: msg.WorkRunMemberCompleted, Link: "/sessions/s-c"},
			}},
		}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("node\n got %+v\nwant %+v", got, want)
	}
}

// TestRunNodeHasNoJobID: the finished node renders to its golden and carries
// no job id field or job control: the background-run job id waits on
// DH-D-PTC-6 (H-18 held open).
func TestRunNodeHasNoJobID(t *testing.T) {
	for _, lang := range []string{"en", "zh"} {
		h, err := run.HTML(ui.Req{Lang: lang}, run.Build(finished(t)))
		if err != nil {
			t.Fatal(err)
		}
		html := string(h.HTML())
		golden.Assert(t, "node-"+lang, html)
		if low := strings.ToLower(html); strings.Contains(low, "job") {
			t.Errorf("%s node names a job:\n%s", lang, html)
		}
	}
}

// TestOpenRunsAfterAHostDied: a run in flight is open and running with its
// open member running; after the resume closers it reads interrupted with
// the member unknown and an incomplete cleanup, never "running".
func TestOpenRunsAfterAHostDied(t *testing.T) {
	m := workflow.Member{Seq: 1, Label: "api", Child: "s-a", Provider: "local"}
	ds := []event.Draft{started(t, "wr2"), member(t, workflow.MemberStartType, "wr2", m)}
	live := run.Build(fold(t, ds...).Rows[0])
	if live.State != "running" || live.StateKey != msg.WorkRunRunning || !live.Open || live.Settled ||
		live.Phases[0].Members[0].Outcome != "running" || live.Phases[0].Members[0].OutcomeKey != msg.WorkRunMemberRunning {
		t.Fatalf("live run: %+v", live)
	}
	closers, err := workflow.Closers(fold(t, ds...))
	if err != nil {
		t.Fatal(err)
	}
	got := run.Build(fold(t, append(ds, closers...)...).Rows[0])
	want := run.Node{ID: "wr2", Name: "review-all", Interpreter: "node", State: "interrupted", StateKey: msg.WorkRunInterrupted,
		Settled: true, Open: true, CleanupIncomplete: true, Survivors: 1, Phases: []run.Phase{{Members: []run.Member{
			{Seq: 1, Label: "api", Provider: "local", Outcome: "unknown", OutcomeKey: msg.WorkRunMemberUnknown, Link: "/sessions/s-a"},
		}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("interrupted\n got %+v\nwant %+v", got, want)
	}
	h, err := run.HTML(ui.Req{Lang: "en"}, got)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(h.HTML()); !strings.Contains(s, " open>") || !strings.Contains(s, `data-state="interrupted"`) {
		t.Fatalf("interrupted node HTML: %s", s)
	}
}
