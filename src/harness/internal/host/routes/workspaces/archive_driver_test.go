package workspaces_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// onePrompt is a Prompter of one fixed section and no tools.
type onePrompt struct{}

func (onePrompt) Assemble(context.Context, prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "test", Order: prompt.OrderHarness, Owner: "routes-test", Text: "You are the test agent."}}}
	fp, err := vocab.Digest(a.Sections[0].Text)
	a.Fingerprint = fp
	return a, err
}

func (onePrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

// Archive with running work (TC-13s) over the real driver: a replay turn blocked in
// the model is listed by a plain archive (409, nothing hidden); with stop=1 the
// turn ends aborted before the session reads archived; DELETE unarchives it.
func TestArchiveStopsARunningReplayTurn(t *testing.T) {
	model := fakemodel.NewScripted(t, fakemodel.Blocks())
	e := newEnvWith(t, envOptions{peer: owner{}, route: "r/a", factory: func(r *cordis.Context, svc session.Service, tab scope.Table) agent.Factory {
		for _, c := range []*cordis.Component{scope.Component, core.Component} {
			must(0, must(r.Use(c, cordis.None{})).Wait())
		}
		var tsvc tools.Service
		must(0, must(r.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
			tsvc, err = tools.Key.Get(c)
			return err
		})).Wait())
		rt := llm.New()
		fakemodel.RegisterScripted(t, rt, "r/a", model)
		var drvCtx *cordis.Context
		must(0, must(r.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })).Wait())
		return must(driver.NewFactory(driver.FactoryOptions{Context: drvCtx, Sessions: svc, Scopes: tab, Models: rt, Tools: tsvc, Prompt: onePrompt{}}))
	}})
	a, ok := e.agents.Get("s1")
	if !ok {
		t.Fatal("no live agent for s1")
	}
	must(agent.Send(bg, a, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "go"}))
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	must(0, model.WaitAttempts(ctx, 1))

	status, body := e.do(t, http.MethodPost, "/sessions/s1/archive", nil)
	if status != http.StatusConflict || !strings.Contains(body, "running a turn") {
		t.Fatalf("archive of a running replay turn = %d %s, want 409 naming the turn", status, body)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveNone {
		t.Fatalf("a refused archive left %q", f.Archive)
	}

	if status, body := e.do(t, http.MethodPost, "/sessions/s1/archive", url.Values{"stop": {"1"}}); status != http.StatusNoContent {
		t.Fatalf("archive with stop=1 = %d %s", status, body)
	}
	var end *event.TurnEnd
	for _, ev := range must(a.Session().Read(bg, 0, 0)) {
		if te, err := event.TurnEndType.As(ev); err == nil {
			end = &te
		}
	}
	if end == nil || end.Turn != 1 || end.Reason.Kind != event.ReasonAborted {
		t.Fatalf("turn/end = %+v, want turn 1 aborted (cancelled)", end)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveArchived {
		t.Fatalf("after stop=1 the session reads %q", f.Archive)
	}
	if status, body := e.do(t, http.MethodDelete, "/sessions/s1/archive", nil); status != http.StatusNoContent {
		t.Fatalf("unarchive = %d %s", status, body)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveNone {
		t.Fatalf("after DELETE the session reads %q", f.Archive)
	}
}
