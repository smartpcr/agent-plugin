package skilltool_test

import (
	"context"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	skilltool "github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	route vocab.RouteID = "r/skill"
	body                = "REVIEW-BODY: read the diff twice."
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// recorder keeps every request the driver streamed.
type recorder struct {
	driver.Models
	mu   sync.Mutex
	sent []session.Request
}

func (r *recorder) Prepare(ctx context.Context, rt vocab.RouteID, model string, c vocab.Controls) (llm.Prepared, error) {
	p, err := r.Models.Prepare(ctx, rt, model, c)
	return recorded{Prepared: p, r: r}, err
}

type recorded struct {
	llm.Prepared
	r *recorder
}

func (p recorded) Stream(ctx context.Context, req session.Request, sink llm.AttemptSink) iter.Seq[vocab.Chunk] {
	p.r.mu.Lock()
	p.r.sent = append(p.r.sent, req)
	p.r.mu.Unlock()
	return p.Prepared.Stream(ctx, req, sink)
}

type stubAgent struct {
	agent.Agent
	ref agent.Ref
}

func (a stubAgent) Ref() agent.Ref      { return a.ref }
func (a stubAgent) ScopeKey() scope.Key { return scope.Key{} }

// texts is every text of a request: text blocks and tool-result parts, with
// the source kind of each message ("" for none).
func texts(t *testing.T, req session.Request) (all []string, kinds []string) {
	t.Helper()
	for _, m := range must(req.Messages()) {
		src, _ := m.Source()
		for _, b := range m.Blocks() {
			switch {
			case b.Text != nil:
				all, kinds = append(all, b.Text.Text), append(kinds, src.Kind)
			case b.ToolResult != nil:
				for _, p := range b.ToolResult.Parts {
					if p.Text != nil {
						all, kinds = append(all, p.Text.Text), append(kinds, "tool-result")
					}
				}
			}
		}
	}
	return all, kinds
}

// DH-D-CONTEXT-9 (C107), stage 2.8 scenario "Model loads a skill by tool": a
// scripted model sees the catalogue before its first request, calls the skill
// tool for review (and for a name no provider has), and its next request holds
// the review body exactly once, in a result naming the project source, beside
// the not-found refusal; the unchanged catalogue is not published again.
//
//dsh:test DH-T-CONTEXT-21
func TestModelLoadsASkillByTool(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(root.Use(c, cordis.None{})).Wait())
	}
	var (
		svc tools.Service
		tab scope.Table
	)
	must(0, must(root.Inject([]string{tools.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if svc, err = tools.Key.Get(c); err != nil {
			return err
		}
		tab, err = scope.TableKey.Get(c)
		return err
	})).Wait())

	reg := skill.New(skill.Default(), nil)
	review := skill.Definition{
		Entry: skill.Entry{Candidate: skill.Candidate{Name: "review", Description: "Review a change.", ModelInvocable: true, Path: "/p/.dsh/skills/review/SKILL.md", Dir: "/p/.dsh/skills/review"}},
		Body:  skill.Body{Text: body, Digest: "d1", Bytes: len(body), Resources: []string{"checklist.md"}},
	}
	must(reg.RegisterProvider(root, skill.Static(review), skill.ProviderOptions{Name: "test.project", Class: skill.ClassProject}))
	var (
		mu    sync.Mutex
		asked []agent.Ref
	)
	sk := must(skilltool.New(reg, func(a agent.Ref) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, a)
		return "/p", nil
	}, skilltool.Default()))
	must(svc.Register(root, sk.Declaration()))

	st := memstore.New()
	sess := must(session.NewService(root, st, session.Config{}).Create(context.Background(), nil, session.CreateOptions{Header: session.Header{ID: "s-skill"}}))
	t.Cleanup(func() { _ = sess.Close(context.Background()) })
	pipe, _ := must2(request.New(root, request.Options{
		Table:    tab,
		Sessions: func(agent.Ref) (request.Log, error) { return sess, nil },
		Scopes:   func(agent.Ref) (scope.Key, error) { return scope.Key{}, nil },
	}))
	must(pipe.Register(root, sk))

	rt := llm.New()
	fakemodel.Register(t, rt, route, fakemodel.NewTransport(t,
		fakemodel.Calls(fakemodel.Tool("c1", skilltool.ToolName, `{"name":"review"}`), fakemodel.Tool("c2", skilltool.ToolName, `{"name":"nope"}`)),
		fakemodel.Reply("done")))
	sent := &recorder{Models: rt}
	inbox := must(agent.OpenInbox(context.Background(), sess))
	mod := must(agent.OpenModel(context.Background(), sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: route}}))
	drv := must(driver.Start(driver.Options{
		Context: root, Agent: stubAgent{ref: agent.Ref{Session: "s-skill", Incarnation: 1}},
		Session: sess, Inbox: inbox, Model: mod, Models: sent, Tools: svc, Prompt: must(prompt.New(root, tab, prompt.Config{})),
	}))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = drv.Close(ctx)
	})
	must(inbox.Send(context.Background(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "review my change"}))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := drv.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}

	sent.mu.Lock()
	reqs := sent.sent
	sent.mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	first, kinds := texts(t, reqs[0])
	catalogue := ""
	for i, k := range kinds {
		if k == request.KindSkillCatalog {
			catalogue = first[i]
		}
	}
	if !strings.Contains(catalogue, "- review (project): Review a change.") {
		t.Fatalf("first request has no catalogue listing review: %q", first)
	}
	if strings.Contains(strings.Join(first, "\n"), body) {
		t.Fatal("the body reached the model before it was loaded")
	}

	second, kinds := texts(t, reqs[1])
	joined := strings.Join(second, "\n")
	if n := strings.Count(joined, body); n != 1 {
		t.Fatalf("the body is in the next request %d times, want once:\n%s", n, joined)
	}
	var result, refusal string
	for i, k := range kinds {
		switch {
		case k == "tool-result" && strings.Contains(second[i], body):
			result = second[i]
		case k == "tool-result":
			refusal = second[i]
		}
	}
	for _, want := range []string{`<skill_content name="review" class="project" provider="test.project"`, `path="/p/.dsh/skills/review/SKILL.md"`, "from a file in the workspace", "checklist.md"} {
		if !strings.Contains(result, want) {
			t.Errorf("result lacks %q:\n%s", want, result)
		}
	}
	if !strings.Contains(refusal, string(skill.CodeNotFound)) {
		t.Errorf("the unknown name's result = %q, want %s", refusal, skill.CodeNotFound)
	}
	if n := strings.Count(joined, "- review (project)"); n != 1 {
		t.Errorf("the unchanged catalogue is in the next request %d times, want once", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) == 0 || asked[0].Session != "s-skill" {
		t.Errorf("directory lookups %v, want the session's agent", asked)
	}
}

// DH-D-CONTEXT-9: a body over maxBodyBytes is refused naming its size and
// path, and a skill the model may not invoke is refused by name.
//
//dsh:test DH-T-CONTEXT-22
func TestToolRefusals(t *testing.T) {
	c := cordis.New()
	t.Cleanup(c.Dispose)
	reg := skill.New(skill.Default(), nil)
	big := strings.Repeat("x", 64)
	defs := []skill.Definition{
		{Entry: skill.Entry{Candidate: skill.Candidate{Name: "big", Description: "d", ModelInvocable: true, Path: "/u/big.md"}}, Body: skill.Body{Text: big, Bytes: len(big)}},
		{Entry: skill.Entry{Candidate: skill.Candidate{Name: "manual", Description: "d", UserInvocable: true}}, Body: skill.Body{Text: "m"}},
	}
	must(reg.RegisterProvider(c, skill.Static(defs...), skill.ProviderOptions{Name: "test.user", Class: skill.ClassUser}))
	cfg := skilltool.Default()
	cfg.MaxBodyBytes = 32
	sk := must(skilltool.New(reg, func(agent.Ref) (string, error) { return "", nil }, cfg))
	_, err := sk.Run(context.Background(), skilltool.In{Name: "big"}, tools.Run{})
	if !errHas(err, skill.CodeTooLarge, "64 bytes", "/u/big.md") {
		t.Errorf("big: %v", err)
	}
	if _, err := sk.Run(context.Background(), skilltool.In{Name: "manual"}, tools.Run{}); !errHas(err, skill.CodeNotModelInvocable) {
		t.Errorf("manual: %v", err)
	}
	if _, err := sk.Run(context.Background(), skilltool.In{Name: "Bad Name"}, tools.Run{}); !errHas(err, skill.CodeInvalidName) {
		t.Errorf("bad name: %v", err)
	}
}

func errHas(err error, code herr.Reason, parts ...string) bool {
	if !herr.Has(err, code) {
		return false
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			return false
		}
	}
	return true
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}
