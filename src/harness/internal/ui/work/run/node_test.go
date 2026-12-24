package run_test

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	// A recorded session's import needs the owner of each event type it holds.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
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

// TestRecordedBackgroundRunNode is scenario "Run node shows the job"
// (M5-TC-22): testdata/background_session.dshx is the export of a session of
// the built dsh web whose background workflow had run two members and was
// still running (TestLaneConnectionsAndRunNode, DSH_LANE_RUN_SESSION), with the
// user name in its paths replaced and the file sealed again. Its run
// node names the job, links both members to their sessions, and its Stop stops
// the job, never the turn.
func TestRecordedBackgroundRunNode(t *testing.T) {
	st, err := sqlite.OpenHome(t.Context(), temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	f, err := os.Open("testdata/background_session.dshx")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	h, err := st.Import(t.Context(), f, sqlite.ImportOptions{NewID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	q := query.New(st)
	tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
	if _, err := tr.Define(run.Def()); err != nil {
		t.Fatal(err)
	}
	p, err := tr.Page(t.Context(), ui.Req{Lang: "en", FormToken: "form-p1"}, session.ID(h.ID))
	if err != nil {
		t.Fatal(err)
	}
	nodes := regexp.MustCompile(`(?s)<details class="wr".*?</details>`).FindAllString(p.Main.String(), -1)
	if len(nodes) != 1 {
		t.Fatalf("%d run nodes in the recorded session, want one", len(nodes))
	}
	node := nodes[0]
	golden.Assert(t, "run_node_job", node)
	job := regexp.MustCompile(`class="wr-job" data-job="([^"]+)"`).FindStringSubmatch(node)
	if job == nil {
		t.Fatalf("the node names no job:\n%s", node)
	}
	if n := strings.Count(node, `<a href="/sessions/`); n != 2 {
		t.Errorf("%d member links, want 2", n)
	}
	if !strings.Contains(node, `action="/sessions/s1/jobs/`+job[1]+`/stop"`) || !strings.Contains(node, `data-route="work.job.stop"`) || strings.Contains(node, "/cancel") {
		t.Errorf("the Stop does not stop job %s:\n%s", job[1], node)
	}
}

// TestRunNodeWithoutASession: a node drawn with no session to address offers
// no Stop, though its run is in flight, and a stored state that is not a row
// is refused by the fold instead of being replaced.
func TestRunNodeWithoutASession(t *testing.T) {
	r, err := started(t, "wr1").Stamp(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	s, err := run.Fold(nil, event.Of(r))
	if err != nil {
		t.Fatal(err)
	}
	node := run.Def().View(s, ui.Req{Lang: "en", FormToken: "form-p1"}).Shell.String()
	if !strings.Contains(node, `data-state="running"`) || strings.Contains(node, "<form") || strings.Contains(node, "form-p1") {
		t.Errorf("node without a session:\n%s", node)
	}
	if got, err := run.Fold(transcript.State("{"), event.Of(r)); err == nil {
		t.Errorf("Fold on a broken state = %s, want an error", got)
	}
}
