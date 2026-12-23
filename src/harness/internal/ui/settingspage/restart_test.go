package settingspage_test

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settingspage"
)

// counts are the loads and unloads of the test's components, by key, and a
// channel closed at each change.
type counts struct {
	mu      sync.Mutex
	load    map[string]int
	unload  map[string]int
	changed chan struct{}
}

func newCounts() *counts {
	return &counts{load: map[string]int{}, unload: map[string]int{}, changed: make(chan struct{})}
}

func (c *counts) add(m map[string]int, key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m[key]++
	close(c.changed)
	c.changed = make(chan struct{})
}

// loaded counts a load of key and, on its unload, an unload.
func (c *counts) loaded(ctx *cordis.Context, key string) error {
	c.add(c.load, key)
	_, err := ctx.Effect("count "+key, func() (cordis.Disposer, error) {
		return func() error { c.add(c.unload, key); return nil }, nil
	})
	return err
}

func (c *counts) snapshot() (map[string]int, map[string]int, chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, u := map[string]int{}, map[string]int{}
	for k, v := range c.load {
		l[k] = v
	}
	for k, v := range c.unload {
		u[k] = v
	}
	return l, u, c.changed
}

// await waits until every key of want has loaded and unloaded once more than
// in base, then reports that no other key did.
func (c *counts) await(t *testing.T, bl, bu map[string]int, want []string, keys []string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		load, unload, changed := c.snapshot()
		done := true
		for _, k := range want {
			if load[k] < bl[k]+1 || unload[k] < bu[k]+1 {
				done = false
			}
		}
		if done {
			for _, k := range keys {
				n := 0
				if slices.Contains(want, k) {
					n = 1
				}
				if load[k] != bl[k]+n || unload[k] != bu[k]+n {
					t.Errorf("%s loaded %d and unloaded %d times since the preview, want %d each", k, load[k]-bl[k], unload[k]-bu[k], n)
				}
			}
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("waiting for %v to reload: loads %v unloads %v (base %v %v)", want, load, unload, bl, bu)
		}
	}
}

// stubRuntime is the delegation seam the stand-in manager provides.
type stubRuntime struct{ subagent.Runtime }

// subagentItems are stand-ins of subagent.manager (keyed by its maxDepth),
// tool.subagent and subagent.tools with the services the shipped ones inject and
// provide, shell.bash, and the probes x.probe-one and x.probe-two, each
// injecting subagent.Key, all counted in c.
func subagentItems(c *counts) []catalog.Item {
	manager := cordis.Define(subagent.Name, func(ctx *cordis.Context, cfg subagent.Config) error {
		if err := c.loaded(ctx, fmt.Sprintf("manager%d", cfg.MaxDepth)); err != nil {
			return err
		}
		_, err := subagent.Key.Provide(ctx, stubRuntime{})
		return err
	})
	injecting := func(name string) catalog.Item {
		return catalog.Item{Name: name, Component: cordis.Define(name, func(ctx *cordis.Context, _ cordis.None) error {
			return c.loaded(ctx, name)
		}, cordis.WithInject(subagent.Key.Name()))}
	}
	bash := cordis.Define("shell.bash", func(ctx *cordis.Context, _ cordis.None) error { return c.loaded(ctx, "shell.bash") })
	return []catalog.Item{
		{Name: subagent.Name, Component: manager, Config: reflect.TypeFor[subagent.Config](), Provides: []string{subagent.Key.Name()}},
		injecting(subagenttools.TargetName), injecting(subagenttools.ControlName),
		injecting("x.probe-one"), injecting("x.probe-two"),
		{Name: "shell.bash", Component: bash},
	}
}

const subagentLayer = `- insert:
    - id: subagent.manager
      name: subagent.manager
      config:
        maxActive: 2
    - id: tool.subagent
      name: tool.subagent
    - id: subagent.tools
      name: subagent.tools
    - id: probe
      name: x.probe-one
    - id: shell.bash
      name: shell.bash
`

const isolatedLayer = subagentLayer + `    - id: iso
      group: true
      isolate:
        subagent.manager: true
      children:
        - id: subagent.manager
          name: subagent.manager
          config:
            maxDepth: 2
        - id: inner
          group: true
          children:
            - id: probe
              name: x.probe-two
`

var listed = regexp.MustCompile(`<li>([^<]*)</li>`)

// restarts are the entries a preview dialog lists.
func restarts(body string) []string {
	var out []string
	for _, m := range listed.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

// restarted delivers the ids each Reloaded notice reaching ctx names as changed
// in place: the pinned loader lists a config-only change under Updated (it
// passes the config to fiber.Update, which reloads a component without an
// update hook, as subagent.manager is) and a change of shape under Restarted.
func restarted(t *testing.T, ctx *cordis.Context) <-chan []string {
	t.Helper()
	ch := make(chan []string, 16)
	if _, err := loader.Reloaded.On(ctx, func(_ *cordis.Context, n loader.ReloadNotice) error {
		ch <- append(slices.Clone(n.Updated), n.Restarted...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ch
}

func maxActive(rev, v string) url.Values {
	return url.Values{"revision": {rev}, "field": {"config.maxActive"}, "value": {v}}
}

// previewThenApply posts the edit to entry's preview, checks it lists want and
// writes nothing, then applies it at the previewed revision.
func previewThenApply(t *testing.T, s *site, entry string, want []string) {
	t.Helper()
	previewThenSet(t, s, entry, "config.maxActive", "4", want)
}

// previewThenSet is previewThenApply of field=v.
func previewThenSet(t *testing.T, s *site, entry, field, v string, want []string) {
	t.Helper()
	before, rev := s.read(t), s.cs.Revision()
	form := func() url.Values { return url.Values{"revision": {rev}, "field": {field}, "value": {v}} }
	code, body := s.post(t, "/settings/"+entry+"/preview", form())
	if code != http.StatusOK {
		t.Fatalf("preview %s: %d %s", entry, code, body)
	}
	if got := restarts(body); !slices.Equal(got, want) {
		t.Errorf("preview of %s lists %v, want %v", entry, got, want)
	}
	if s.read(t) != before || s.cs.Revision() != rev {
		t.Fatal("the preview wrote the settings file")
	}
	if code, body := s.post(t, "/settings/"+entry+"/apply", confirmed(t, form(), body)); code != http.StatusOK {
		t.Fatalf("apply %s: %d %s", entry, code, body)
	}
}

// Subagent bounds preview names what restarts (P-20): the shipped card's field
// lists the manager and every entry injecting subagent.Key, writes nothing; the
// apply writes maxActive: 4, the notice names the manager only, and exactly
// the announced entries reload.
func TestSubagentBoundsPreviewNamesWhatRestarts(t *testing.T) {
	c := newCounts()
	s := serve(t, subagentLayer, subagentItems(c), settings.RestartCard)
	notices := restarted(t, s.tree)
	bl, bu, _ := c.snapshot()
	previewThenApply(t, s, "subagent.manager", []string{"subagent.manager", "tool.subagent", "subagent.tools", "probe"})
	if after := s.read(t); !strings.Contains(after, "maxActive: 4") {
		t.Fatalf("the file after apply:\n%s", after)
	}
	c.await(t, bl, bu, []string{"manager0", "tool.subagent", "subagent.tools", "x.probe-one"},
		[]string{"manager0", "tool.subagent", "subagent.tools", "x.probe-one", "shell.bash"})
	select {
	case got := <-notices:
		if !slices.Equal(got, []string{"subagent.manager"}) {
			t.Errorf("the apply's reload notice names %v, want the direct change [subagent.manager] only", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no reload notice after the apply")
	}
}

// Restart preview stays inside the edited manager's realm (P-20): iso isolates
// subagent.manager privately and its nested group inherits that, so editing the
// root manager lists and reloads neither the isolated manager nor P2, and the
// mirrored edit lists and reloads those two only.
func TestRestartPreviewStaysInsideTheRealm(t *testing.T) {
	c := newCounts()
	s := serve(t, isolatedLayer, subagentItems(c), settings.RestartCard)
	all := []string{"manager0", "tool.subagent", "subagent.tools", "x.probe-one", "shell.bash", "manager2", "x.probe-two"}
	bl, bu, _ := c.snapshot()
	previewThenApply(t, s, "subagent.manager", []string{"subagent.manager", "tool.subagent", "subagent.tools", "probe"})
	c.await(t, bl, bu, []string{"manager0", "tool.subagent", "subagent.tools", "x.probe-one"}, all)

	bl, bu, _ = c.snapshot()
	previewThenApply(t, s, "iso:subagent.manager", []string{"iso:subagent.manager", "iso:inner:probe"})
	c.await(t, bl, bu, []string{"manager2", "x.probe-two"}, all)
}

// feedKey is the service the bridge and the sources of chainLayer provide.
var feedKey = cordis.NewServiceKey[string]("x.feed")

// chainItems are subagentItems with the parts of a two-step chain: x.bridge
// injects subagent.Key and provides feedKey, x.source provides feedKey and
// injects nothing, and x.leaf declares no inject of its own. A source and a leaf
// count under their configured level, so each entry has its own key.
func chainItems(c *counts) []catalog.Item {
	cfg := reflect.TypeFor[probeConfig]()
	feeds := []string{feedKey.Name()}
	bridge := cordis.Define("x.bridge", func(ctx *cordis.Context, _ cordis.None) error {
		if err := c.loaded(ctx, "bridge"); err != nil {
			return err
		}
		_, err := feedKey.Provide(ctx, "bridge")
		return err
	}, cordis.WithInject(subagent.Key.Name()))
	source := cordis.Define("x.source", func(ctx *cordis.Context, p probeConfig) error {
		if err := c.loaded(ctx, p.Level); err != nil {
			return err
		}
		_, err := feedKey.Provide(ctx, p.Level)
		return err
	})
	leaf := cordis.Define("x.leaf", func(ctx *cordis.Context, p probeConfig) error { return c.loaded(ctx, p.Level) })
	return append(subagentItems(c),
		catalog.Item{Name: "x.bridge", Component: bridge, Provides: feeds},
		catalog.Item{Name: "x.source", Component: source, Config: cfg, Provides: feeds},
		catalog.Item{Name: "x.leaf", Component: leaf, Config: cfg})
}

// chainLayer holds the leaf entries that declare x.feed in the tree: one in the
// bridge's realm, one in a private realm with its own source, and one in the
// realm "east" that a group elsewhere shares with its source.
const chainLayer = `- insert:
    - id: leaf
      name: x.leaf
      inject: [x.feed]
      config: {level: leaf}
    - id: subagent.manager
      name: subagent.manager
      config: {maxActive: 2}
    - id: bridge
      name: x.bridge
    - id: idle
      name: x.leaf
      config: {level: idle}
    - id: private
      group: true
      isolate: {x.feed: true}
      children:
        - id: source
          name: x.source
          config: {level: private-source}
        - id: leaf
          name: x.leaf
          inject: [x.feed]
          config: {level: private-leaf}
    - id: east
      group: true
      isolate: {x.feed: east}
      children:
        - id: source
          name: x.source
          config: {level: east-source}
    - id: annex
      group: true
      isolate: {x.feed: east}
      children:
        - id: leaf
          name: x.leaf
          inject: [x.feed]
          config: {level: annex-leaf}
`

// The dialog closes over dependents transitively and over tree-declared injects
// (P-20): editing the manager restarts the bridge that injects it and then the
// leaf that only its tree entry ties to the bridge's service. The leaves whose
// x.feed resolves to another realm, and one that declares no inject, are neither
// listed nor reloaded; a source edited in the shared realm "east" takes the leaf
// of the other group of that realm, and no other.
func TestRestartsFollowTheChainAndTreeInjects(t *testing.T) {
	c := newCounts()
	s := serve(t, chainLayer, chainItems(c), settings.RestartCard,
		settingspage.Card{Entry: "x.source", Fields: []settingspage.Field{{Path: "config.port", Restart: true}}})
	all := []string{"manager0", "bridge", "leaf", "idle", "private-source", "private-leaf", "east-source", "annex-leaf"}
	bl, bu, _ := c.snapshot()
	for _, k := range all {
		if bl[k] != 1 {
			t.Fatalf("%s loaded %d times before any edit, want 1: %v", k, bl[k], bl)
		}
	}
	previewThenApply(t, s, "subagent.manager", []string{"leaf", "subagent.manager", "bridge"})
	c.await(t, bl, bu, []string{"manager0", "bridge", "leaf"}, all)

	bl, bu, _ = c.snapshot()
	previewThenSet(t, s, "east:source", "config.port", "7", []string{"east:source", "annex:leaf"})
	c.await(t, bl, bu, []string{"east-source", "annex-leaf"}, all)
}

// Restart routes refuse a field no card offers (P-20): an entry whose component
// has no card, and a field of subagent.manager the card does not offer, are
// refused and nothing is written.
func TestRestartRoutesRefuseAFieldNoCardOffers(t *testing.T) {
	s := serve(t, subagentLayer, subagentItems(newCounts()), settings.RestartCard)
	before, rev := s.read(t), s.cs.Revision()
	for path, form := range map[string]url.Values{
		"/settings/shell.bash/preview":       maxActive(rev, "4"),
		"/settings/subagent.manager/preview": {"revision": {rev}, "field": {"config.model"}, "value": {"x"}},
		"/settings/subagent.manager/apply":   {"revision": {rev}, "field": {"config.model"}, "value": {"x"}},
		"/settings/nowhere/preview":          maxActive(rev, "4"),
	} {
		if code, body := s.post(t, path, form); code != http.StatusBadRequest {
			t.Errorf("%s %v: %d %s, want 400", path, form, code, body)
		}
	}
	if s.read(t) != before || s.cs.Revision() != rev {
		t.Fatal("a refused request wrote the settings file")
	}
}

// The shipped card is drawn on every subagent.manager entry, each posting its
// four bounds, with their composed values, to its own preview.
func TestRestartCardDrawnForEachManager(t *testing.T) {
	s := serve(t, isolatedLayer, subagentItems(newCounts()), settings.RestartCard)
	h, err := settingspage.Forms(ui.Req{Lang: "en", FormToken: "form-owner"}, s.cs, []settingspage.Card{settings.RestartCard})
	if err != nil {
		t.Fatal(err)
	}
	page := string(h.HTML())
	for _, want := range []string{`hx-post="/settings/subagent.manager/preview"`, `hx-post="/settings/iso:subagent.manager/preview"`,
		`name="revision" value="` + s.cs.Revision() + `"`, `name="_token" value="form-owner"`,
		`name="field" value="config.maxActive"`, `name="field" value="config.maxDepth"`,
		`name="field" value="config.maxStartsPerTree"`, `name="field" value="config.noticeMaxBytes"`,
		`id="restart-card-0-0" name="value" value="2"`, `id="restart-card-1-1" name="value" value="2"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the cards lack %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "shell.bash") {
		t.Errorf("a card is drawn for an entry with none:\n%s", page)
	}
}
