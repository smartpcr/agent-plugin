package skilltool_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// mutable is a provider whose listing and bodies a test edits between turns;
// err fails every listing. It is registered with a zero MaxAge and, like a
// provider that watches its source, invalidates its listing when set changes
// it (DH-ADR-CONTEXT-7), so the next step sees the change however coarse the
// clock: a positive MaxAge is reused until the clock moves past it, and
// Windows' monotonic clock can read the same instant across several steps.
type mutable struct {
	mu     sync.Mutex
	defs   []skill.Candidate
	skip   []skill.Skipped
	err    error
	bodies map[string]string

	reg  *skill.Service // set by the rig; nil before registration
	name string         // the provider's registered name
}

func (m *mutable) setBody(name, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bodies == nil {
		m.bodies = map[string]string{}
	}
	m.bodies[name] = text
}

func (m *mutable) set(err error, defs ...skill.Candidate) {
	m.mu.Lock()
	m.defs, m.err = defs, err
	reg, name := m.reg, m.name
	m.mu.Unlock()
	if reg != nil {
		reg.Invalidate(nil, name)
	}
}

func (m *mutable) List(context.Context, skill.Lookup) (skill.Observation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return skill.Observation{Candidates: append([]skill.Candidate(nil), m.defs...), Skipped: m.skip}, m.err
}

func (m *mutable) Load(_ context.Context, _ skill.Lookup, c skill.Candidate) (skill.Body, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	text, ok := m.bodies[c.Name]
	if !ok {
		return skill.Body{}, errors.New("no body")
	}
	return skill.Body{Text: text, Digest: fmt.Sprintf("d%x", sha256.Sum256([]byte(text)))[:13], Bytes: len(text)}, nil
}

func cand(name, desc, path string) skill.Candidate {
	return skill.Candidate{Name: name, Description: desc, ModelInvocable: true, Path: path}
}

// catRig is an agent whose requests carry the catalogue of two providers, a
// project one and a user one, each listed again at the first step after a
// change.
type catRig struct {
	project, user *mutable
	sess          request.Log
	inbox         *agent.Inbox
	drv           *driver.Driver
	sent          *recorder
}

func newCatRig(t *testing.T, turns int) *catRig {
	t.Helper()
	var replies []fakemodel.Turn
	for range turns {
		replies = append(replies, fakemodel.Reply("ok"))
	}
	return newSkillRig(t, nil, replies...)
}

// newSkillRig is the rig with the skill tool and the invocation contributor
// too, commands named by isCommand, and the model's scripted turns.
func newSkillRig(t *testing.T, isCommand func(string) bool, replies ...fakemodel.Turn) *catRig {
	t.Helper()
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
	r := &catRig{project: &mutable{}, user: &mutable{}}
	reg := skill.New(skill.Default(), nil)
	r.project.reg, r.project.name = reg, "test.project"
	r.user.reg, r.user.name = reg, "test.user"
	must(reg.RegisterProvider(root, r.project, skill.ProviderOptions{Name: r.project.name, Class: skill.ClassProject}))
	must(reg.RegisterProvider(root, r.user, skill.ProviderOptions{Name: r.user.name, Class: skill.ClassUser}))
	sk := must(skilltool.New(reg, func(agent.Ref) (string, error) { return "/p", nil }, skilltool.Default()))

	sess := must(session.NewService(root, memstore.New(), session.Config{}).Create(context.Background(), nil, session.CreateOptions{Header: session.Header{ID: "s-cat"}}))
	t.Cleanup(func() { _ = sess.Close(context.Background()) })
	r.sess = sess
	pipe, _ := must2(request.New(root, request.Options{
		Table:    tab,
		Sessions: func(agent.Ref) (request.Log, error) { return sess, nil },
		Scopes:   func(agent.Ref) (scope.Key, error) { return scope.Key{}, nil },
	}))
	must(pipe.Register(root, sk))
	var cmds skilltool.IsCommand
	if isCommand != nil {
		cmds = func(_ agent.Ref, name string) (bool, error) { return isCommand(name), nil }
	}
	must(pipe.Register(root, sk.Invocations(cmds)))
	must(svc.Register(root, sk.Declaration()))
	rt := llm.New()
	fakemodel.Register(t, rt, route, fakemodel.NewTransport(t, replies...))
	r.sent = &recorder{Models: rt}
	r.inbox = must(agent.OpenInbox(context.Background(), sess))
	mod := must(agent.OpenModel(context.Background(), sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: route}}))
	r.drv = must(driver.Start(driver.Options{
		Context: root, Agent: stubAgent{ref: agent.Ref{Session: "s-cat", Incarnation: 1}},
		Session: sess, Inbox: r.inbox, Model: mod, Models: r.sent, Tools: svc, Prompt: must(prompt.New(root, tab, prompt.Config{})),
	}))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = r.drv.Close(ctx)
	})
	return r
}

// turn runs one turn and returns the catalogue texts of its request, in order.
func (r *catRig) turn(t *testing.T, text string) []string {
	t.Helper()
	all, kinds := r.run(t, text)
	return ofKind(all, kinds, request.KindSkillCatalog)
}

// run runs one turn and returns the texts and source kinds of its last request.
func (r *catRig) run(t *testing.T, text string) (all, kinds []string) {
	t.Helper()
	must(r.inbox.Send(context.Background(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: text}))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.drv.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	r.sent.mu.Lock()
	req := r.sent.sent[len(r.sent.sent)-1]
	r.sent.mu.Unlock()
	return texts(t, req)
}

// ofKind is the texts of all whose source kind is k.
func ofKind(all, kinds []string, k string) []string {
	var out []string
	for i, kk := range kinds {
		if kk == k {
			out = append(out, all[i])
		}
	}
	return out
}

// shadowFull replaces the first whole catalogue on the surface with a
// checkpoint, as a compaction does.
func (r *catRig) shadowFull(t *testing.T) {
	t.Helper()
	h := r.sess.History()
	for i := range h.Len() {
		n := h.At(i)
		m := must(n.Message())
		if src, ok := m.Source(); !ok || src.Kind != request.KindSkillCatalog || !strings.Contains(string(src.Data), `"form":"full"`) {
			continue
		}
		cp := must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("Summary: earlier work.")))
		must(r.sess.Append(context.Background(), must(event.UserMessage.Draft(event.Replace(n.Seq(), n.Seq()), event.UserMessagePayload{Message: cp}, n.Seq()))))
		return
	}
	t.Fatal("no whole catalogue on the surface")
}

// DH-D-CONTEXT-9 (ADR-CONTEXT-8): the catalogue shows each entry's whenToUse;
// a change publishes a delta when that is shorter than the list; a change of
// source alone (the project's winner removed, the user's identically described
// skill now winning) is a change; and once a compaction shadows the whole list
// the whole list is published again.
//
//dsh:test DH-T-CONTEXT-21
func TestCatalogueChangesAndRestoration(t *testing.T) {
	r := newCatRig(t, 5)
	long := strings.Repeat("Covers many kinds of change. ", 6)
	alpha := cand("alpha", "Alpha. "+long, "/p/.dsh/skills/alpha.md")
	alpha.WhenToUse = "Before a release."
	r.project.set(nil, alpha, cand("beta", "Beta. "+long, "/p/.dsh/skills/beta.md"),
		cand("gamma", "Gamma.", "/p/.dsh/skills/gamma.md"), cand("delta", "Delta. "+long, "/p/.dsh/skills/delta.md"))
	r.user.set(nil, cand("gamma", "Gamma.", "/h/skills/gamma.md"))

	cats := r.turn(t, "one")
	if len(cats) != 1 || !strings.Contains(cats[0], "- alpha (project): Alpha.") || !strings.Contains(cats[0], "When to use: Before a release.") ||
		!strings.Contains(cats[0], "- gamma (project): Gamma.") {
		t.Fatalf("first catalogue = %q", cats)
	}

	// A small change: one description; the delta names only it.
	r.project.set(nil, alpha, cand("beta", "Beta, revised.", "/p/.dsh/skills/beta.md"),
		cand("gamma", "Gamma.", "/p/.dsh/skills/gamma.md"), cand("delta", "Delta. "+long, "/p/.dsh/skills/delta.md"))
	cats = r.turn(t, "two")
	if len(cats) != 2 || !strings.Contains(cats[1], "Changed:\n- beta (project): Beta, revised.") ||
		strings.Contains(cats[1], "alpha") || strings.Contains(cats[1], "delta (project)") {
		t.Fatalf("after one change, catalogues = %q, want the list and a delta naming beta", cats)
	}

	// A change of source alone: the user's gamma, described the same, wins.
	r.project.set(nil, alpha, cand("beta", "Beta, revised.", "/p/.dsh/skills/beta.md"), cand("delta", "Delta. "+long, "/p/.dsh/skills/delta.md"))
	cats = r.turn(t, "three")
	if len(cats) != 3 || !strings.Contains(cats[2], "- gamma (user): Gamma.") {
		t.Fatalf("after the source change, catalogues = %q, want a delta naming the user's gamma", cats)
	}

	// Unchanged: nothing new.
	if cats = r.turn(t, "four"); len(cats) != 3 {
		t.Fatalf("unchanged catalogue published again: %q", cats)
	}

	// A compaction shadows the whole list: the whole current list returns.
	r.shadowFull(t)
	cats = r.turn(t, "five")
	last := cats[len(cats)-1]
	for _, want := range []string{"- alpha (project)", "- beta (project): Beta, revised.", "- gamma (user): Gamma.", "- delta (project)"} {
		if !strings.Contains(last, want) {
			t.Errorf("after compaction the newest catalogue lacks %q:\n%s", want, last)
		}
	}
}

// ADR-CONTEXT-8: incomplete discovery is stated and skipped definitions are
// named, even when no skill can be listed; the notice is not repeated.
//
//dsh:test DH-T-CONTEXT-21
func TestCatalogueStatesFailuresWithoutEntries(t *testing.T) {
	r := newCatRig(t, 2)
	r.project.set(errors.New("disk gone"))
	r.user.skip = []skill.Skipped{{Name: "broken", Path: "/h/skills/broken.md", Reason: "front matter: description is required"}}
	cats := r.turn(t, "one")
	if len(cats) != 1 || !strings.Contains(cats[0], "No skills are available") || !strings.Contains(cats[0], "could not be read") ||
		!strings.Contains(cats[0], "Skipped skill definition broken: front matter: description is required") {
		t.Fatalf("catalogues with a failing provider and no skill = %q, want the incomplete notice", cats)
	}
	if cats = r.turn(t, "two"); len(cats) != 1 {
		t.Fatalf("the unchanged notice was published again: %q", cats)
	}
}
