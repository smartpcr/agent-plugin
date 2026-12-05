package run_test

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/run"
)

// TestWorkflowNodeInTheTranscript: the registered node kind draws a run from
// the session's own workflow events (DH-D-UIWORK-6): in flight it carries the
// turn's Stop (session.cancel with the peer's token); once the run ends
// cancelled it reads cancelled, offers no Stop and still names no job.
func TestWorkflowNodeInTheTranscript(t *testing.T) {
	home := temphome.New(t)
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	st, err := sqlite.OpenHome(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	svc := session.NewService(r, st, session.Config{})
	h, err := svc.Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(t.Context()) })
	m := workflow.Member{Seq: 1, Label: "api", Child: "s-a", Provider: "local"}
	if _, err := h.AppendGroup(t.Context(), []event.Draft{started(t, "wr1"), member(t, workflow.MemberStartType, "wr1", m)}); err != nil {
		t.Fatal(err)
	}

	q := query.New(st)
	tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
	if _, err := tr.Define(run.Def()); err != nil {
		t.Fatal(err)
	}
	env := ui.Req{Lang: "en", FormToken: "form-p1"}
	page := func() string {
		t.Helper()
		p, err := tr.Page(t.Context(), env, "s1")
		if err != nil {
			t.Fatal(err)
		}
		return p.Main.String()
	}

	live := page()
	for _, want := range []string{`class="wr"`, `data-state="running"`, `action="/sessions/s1/cancel"`,
		`data-route="session.cancel"`, `name="_token" value="form-p1"`, `>api<`} {
		if !strings.Contains(live, want) {
			t.Errorf("running node lacks %q:\n%s", want, live)
		}
	}

	me := m
	me.Outcome = workflow.MemberCancelled
	if _, err := h.AppendGroup(t.Context(), []event.Draft{ended(t, "wr1", me),
		draft(t, workflow.RunEndType, workflow.RunEnd{RunID: "wr1", Stop: workflow.StopCancelled, AgentsStarted: 1,
			Cleanup: workflow.Cleanup{State: workflow.CleanupComplete}})}); err != nil {
		t.Fatal(err)
	}
	done := page()
	switch {
	case !strings.Contains(done, `data-state="cancelled"`):
		t.Errorf("cancelled run does not read cancelled:\n%s", done)
	case strings.Contains(done, "/cancel"):
		t.Errorf("settled run still offers Stop:\n%s", done)
	case strings.Count(done, `class="wr"`) != 1:
		t.Errorf("one run drew %d nodes:\n%s", strings.Count(done, `class="wr"`), done)
	case strings.Contains(strings.ToLower(done), "job"):
		t.Errorf("node names a job:\n%s", done)
	}
}
