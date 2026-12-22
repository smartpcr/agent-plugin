package builtin

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/fsprovider"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// skill.registry provides the one registry, skill.office registers the
// embedded Office skills in it, and skill.filesystem registers one provider per
// class its config includes, each under skill.filesystem/<class>, with the
// user homes the config sets kept as given.
func TestSkillComponentsRegisterTheirProviders(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	use := func(c *cordis.Component, cfg any) *cordis.Fiber {
		t.Helper()
		f, err := root.Use(c, cfg)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	use(skillRegistry, skill.Default())
	reg, err := skill.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	wd := workdirtest.New()
	if _, err := fs.Key.Provide(root, fs.FS(local.New())); err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Key.Provide(root, ops.New(root, local.New(), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd})); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	providers := func() []string {
		t.Helper()
		c, err := reg.Snapshot(context.Background(), skill.View{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, p := range c.Providers {
			names = append(names, p.Name)
		}
		return names
	}
	if got := providers(); !slices.Contains(got, "skill.embedded") {
		t.Fatalf("skill.registry providers = %v, want skill.embedded", got)
	}

	use(skillOffice, cordis.None{})
	if got := providers(); !slices.Contains(got, office.Options().Name) {
		t.Fatalf("after skill.office: providers = %v, want %s", got, office.Options().Name)
	}

	cfg := fsprovider.Default()
	cfg.CustomDirs = []string{t.TempDir()}
	cfg.HarnessHome, cfg.AgentsHome = t.TempDir(), t.TempDir()
	files := use(skillFilesystem, cfg)
	got := providers()
	for _, c := range []skill.Class{skill.ClassProject, skill.ClassCustom, skill.ClassUser} {
		if !slices.Contains(got, "skill.filesystem/"+string(c)) {
			t.Errorf("after skill.filesystem: providers = %v, want skill.filesystem/%s", got, c)
		}
	}
	files.Dispose()
	if got := providers(); slices.ContainsFunc(got, func(n string) bool { return strings.HasPrefix(n, "skill.filesystem/") }) {
		t.Errorf("skill.filesystem unloaded but providers = %v", got)
	}
}

// compact.basic's image budget is the selected catalogue entry's, matched as
// its window is; with no catalogue, or no entry, no budget is declared.
func TestCatalogueImagesFollowTheSelectedEntry(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	images := catalogueImages(root)
	if n, ok := images(agent.ModelSelection{Route: "vendor", Model: "seeing"}); ok || n != 0 {
		t.Fatalf("images with no catalogue = %d, %v; want 0, false", n, ok)
	}
	entry := func(id string, budget llm.ImageBudget) llm.Entry {
		return llm.Entry{ID: vocab.RouteID("vendor/" + id), Route: "vendor", Model: id, Wire: llm.WireAnthropic, DisplayName: id, ContextWindow: 8000, Images: budget}
	}
	cat, err := llm.NewCatalogue("vendor/seeing",
		entry("seeing", llm.ImageBudget{MaxImages: 4, MaxBytes: 1 << 20, MaxEdge: 1568}),
		entry("blind", llm.ImageBudget{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := llm.CatalogueKey.Provide(root, cat); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		sel  agent.ModelSelection
		want int
		ok   bool
	}{
		{agent.ModelSelection{Route: "vendor", Model: "seeing"}, 4, true},
		{agent.ModelSelection{Route: "vendor", Model: "blind"}, 0, true},
		{agent.ModelSelection{Route: "vendor/seeing"}, 4, true},
		{agent.ModelSelection{Route: "vendor", Model: "unlisted"}, 0, false},
	} {
		if n, ok := images(c.sel); n != c.want || ok != c.ok {
			t.Errorf("images(%+v) = %d, %v; want %d, %v", c.sel, n, ok, c.want, c.ok)
		}
	}
}

type sessionAgent struct {
	agent.Agent
	s session.ReadSession
}

func (a sessionAgent) Session() session.ReadSession { return a.s }

type agentsByRef struct {
	agent.Registry
	live map[agent.Ref]agent.Agent
}

func (r agentsByRef) Resolve(ref agent.Ref) (agent.Agent, error) {
	if a, ok := r.live[ref]; ok {
		return a, nil
	}
	return nil, errors.New("no such agent")
}

type writableSession struct{ session.Session }

type readOnlySession struct{ session.ReadSession }

// compact.basic and compact.recall read an agent's live session only: an agent
// the registry cannot resolve, or one whose session is read-only, is refused.
func TestLiveSessionsServeOnlyALiveSession(t *testing.T) {
	live, read, gone := agent.Ref{Session: "live", Incarnation: 1}, agent.Ref{Session: "read", Incarnation: 1}, agent.Ref{Session: "gone", Incarnation: 1}
	ws := writableSession{}
	sessions := liveSessions(agentsByRef{live: map[agent.Ref]agent.Agent{
		live: sessionAgent{s: ws},
		read: sessionAgent{s: readOnlySession{}},
	}})
	if s, err := sessions(live); err != nil || s != session.Session(ws) {
		t.Errorf("live agent: %v, %v; want its session", s, err)
	}
	if s, err := sessions(read); err == nil || s != nil || !strings.Contains(err.Error(), "is not live") {
		t.Errorf("read-only session: %v, %v; want refused as not live", s, err)
	}
	if s, err := sessions(gone); err == nil || s != nil {
		t.Errorf("unresolved agent: %v, %v; want an error", s, err)
	}
}

// context.sessionref's query fails closed: with no session store mounted, or a
// store with no workspace registry to tell hidden sessions, no query is opened.
func TestStoreQueryFailsClosedWithoutAStoreOrRegistry(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	q := storeQuery(root)
	if svc, err := q(context.Background()); err == nil || svc != nil || !strings.Contains(err.Error(), "no session store") {
		t.Fatalf("no store: %v, %v; want refused naming the store", svc, err)
	}
	if _, err := session.StoreKey.Provide(root, memstore.New()); err != nil {
		t.Fatal(err)
	}
	if svc, err := q(context.Background()); err == nil || svc != nil || !strings.Contains(err.Error(), "no workspace registry") {
		t.Fatalf("store without a registry: %v, %v; want refused naming the registry", svc, err)
	}
}
