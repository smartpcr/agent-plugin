//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_component_inventory.feature:
// C69, host.inventory (DH-D-HOST-10; TC-14a, H-9). Proofs are in-process: a
// cordis tree with the real host/web route table, ui/shell and host/stream hub,
// host.inventory loaded as a component, and the plugin section rendered into a
// buffer and compared with the committed host/inventory/testdata/plugins.golden.
// Nothing is skipped.

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// invGoldenDir is host/inventory's testdata, relative to this package directory
// (src/harness/test/e2e/harness-DSH-M3), where go test runs.
var invGoldenDir = filepath.Join("..", "..", "..", "internal", "host", "inventory", "testdata")

type invState struct {
	root   *cordis.Context
	routes *web.Routes
	shell  shell.Shell
	hub    stream.Hub
	inv    inventory.Inventory
	fibers map[string]*cordis.Fiber
	names  []string

	mu      sync.Mutex
	changes []inventory.Change

	before, after []inventory.Entry
	unloaded      string
	got           []inventory.Change

	plugins  inventory.Plugins
	rendered map[string]string
	order    []string
}

func (s *invState) dispose() {
	if s.root != nil {
		s.root.Dispose()
		s.root = nil
	}
}

// invRows are what component name contributes to the listing, in listing order.
func invRows(name string) []inventory.Entry {
	return []inventory.Entry{
		{Component: name, Kind: inventory.KindComponent, Name: name},
		{Component: name, Kind: inventory.KindRoute, Name: name + ".show"},
		{Component: name, Kind: inventory.KindRegion, Name: name + ".panel"},
		{Component: name, Kind: inventory.KindSource, Name: name + ".events"},
	}
}

func (s *invState) load(name string, body func(*cordis.Context) error) (*cordis.Fiber, error) {
	f, err := s.root.Apply(name, body)
	if err != nil {
		return nil, fmt.Errorf("apply %s: %w", name, err)
	}
	if err := f.Wait(); err != nil {
		return nil, fmt.Errorf("%s did not settle: %w", name, err)
	}
	return f, nil
}

// contribute is a component body registering name's route, region and source.
func (s *invState) contribute(name string) func(*cordis.Context) error {
	ok := func(*web.Request) web.Response { return web.Bytes("text/plain", strings.NewReader("ok")) }
	return func(c *cordis.Context) error {
		if _, err := s.routes.Handle(c, web.Route{Name: name + ".show", Method: http.MethodGet, Pattern: "/" + name,
			Kind: web.Page, Access: access.Owner(), Handle: ok}); err != nil {
			return err
		}
		if err := s.shell.Declare(c, shell.Region{Name: name + ".panel", Kind: shell.List}); err != nil {
			return err
		}
		return s.hub.Register(c, stream.Source{Topic: name + ".events", Access: access.Owner(),
			Open: func(stream.Subscription) error { return nil }})
	}
}

// base builds a tree holding the host's route table, shell and hub, with
// host.inventory loaded and a listener recording every inventory.Changed.
func (s *invState) base() error {
	s.root = cordis.New(cordis.WithExporters())
	s.routes, s.shell, s.hub = web.New(web.Config{}, web.Options{}), shell.New(), stream.New()
	s.fibers = map[string]*cordis.Fiber{}
	if _, err := web.Key.Provide(s.root, s.routes); err != nil {
		return err
	}
	if _, err := shell.Key.Provide(s.root, s.shell); err != nil {
		return err
	}
	if _, err := stream.Key.Provide(s.root, s.hub); err != nil {
		return err
	}
	// Use starts host.inventory as a child fiber that settles after its parent's
	// body returns, so wait on the child itself before reading its service.
	var child *cordis.Fiber
	if _, err := s.load("inventory", func(c *cordis.Context) error {
		f, err := c.Use(inventory.Component, cordis.None{})
		child = f
		return err
	}); err != nil {
		return err
	}
	if child == nil {
		return errors.New("Use(host.inventory) returned no fiber")
	}
	if err := child.Wait(); err != nil {
		return fmt.Errorf("host.inventory did not settle: %w", err)
	}
	if _, err := s.load("listener", func(c *cordis.Context) error {
		_, err := inventory.Changed.On(c, func(_ *cordis.Context, ch inventory.Change) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.changes = append(s.changes, ch)
			return nil
		})
		return err
	}); err != nil {
		return err
	}
	inv, err := inventory.Key.Get(s.root)
	if err != nil {
		return fmt.Errorf("host.inventory provided no inventory: %w", err)
	}
	s.inv = inv
	return nil
}

// --- Scenario: Inventory follows composition (TC-14a) ---

func (s *invState) aCompositionWith(a, b, c string) error {
	if err := s.base(); err != nil {
		return err
	}
	s.names = []string{a, b, c}
	for _, name := range s.names {
		f, err := s.load(name, s.contribute(name))
		if err != nil {
			return err
		}
		s.fibers[name] = f
	}
	return nil
}

func (s *invState) inventoryListsEach() error {
	s.before = s.inv.List()
	for _, name := range s.names {
		for _, want := range invRows(name) {
			if !slices.Contains(s.before, want) {
				return fmt.Errorf("listing %v lacks %v before any unload", s.before, want)
			}
		}
	}
	s.mu.Lock()
	s.changes = nil
	s.mu.Unlock()
	return nil
}

func (s *invState) componentUnloads(name string) error {
	f, ok := s.fibers[name]
	if !ok {
		return fmt.Errorf("no component %q in the composition", name)
	}
	s.unloaded = name
	f.Dispose()
	s.mu.Lock()
	s.got = slices.Clone(s.changes)
	s.mu.Unlock()
	s.after = s.inv.List()
	return nil
}

func (s *invState) changedFiresOnce() error {
	if len(s.got) != 1 {
		return fmt.Errorf("inventory.Changed fired %d times on one unload, want once: %+v", len(s.got), s.got)
	}
	return nil
}

func (s *invState) changeRemovesExactly(name string) error {
	if len(s.got) != 1 {
		return fmt.Errorf("want one change, got %+v", s.got)
	}
	c := s.got[0]
	if len(c.Added) != 0 {
		return fmt.Errorf("the unload of %s added %v, want nothing", name, c.Added)
	}
	if want := invRows(name); !slices.Equal(c.Removed, want) {
		return fmt.Errorf("the unload of %s removed %v, want exactly %v", name, c.Removed, want)
	}
	return nil
}

func (s *invState) listingLosesExactly(name string) error {
	var lost []inventory.Entry
	for _, e := range s.before {
		if !slices.Contains(s.after, e) {
			lost = append(lost, e)
		}
	}
	for _, e := range s.after {
		if !slices.Contains(s.before, e) {
			return fmt.Errorf("the listing gained %v on an unload", e)
		}
	}
	want := invRows(name)
	if !slices.Equal(lost, want) || len(s.after) != len(s.before)-len(want) {
		return fmt.Errorf("the listing lost %v (now %d rows of %d), want exactly %v", lost, len(s.after), len(s.before), want)
	}
	for _, e := range s.after {
		if e.Component == name {
			return fmt.Errorf("the listing still names %s: %v", name, e)
		}
	}
	return nil
}

func (s *invState) othersStillListed(a, b string) error {
	for _, name := range []string{a, b} {
		for _, want := range invRows(name) {
			if !slices.Contains(s.after, want) {
				return fmt.Errorf("after unloading %s the listing %v lacks %v", s.unloaded, s.after, want)
			}
		}
	}
	return nil
}

// --- Scenario: Plugin rows held open (H-9) ---

func (s *invState) inventoryFragment() error {
	if err := s.base(); err != nil {
		return err
	}
	if _, err := s.load("alpha", s.contribute("alpha")); err != nil {
		return err
	}
	s.plugins = inventory.Snapshot(s.inv).Plugins
	return nil
}

func (s *invState) pluginSectionRendered(a, b string) error {
	s.rendered = map[string]string{}
	s.order = []string{a, b}
	for _, lang := range s.order {
		if !slices.Contains(ui.Langs, lang) {
			return fmt.Errorf("language %q is not in ui.Langs %v", lang, ui.Langs)
		}
		h, err := inventory.PluginsView.HTML(ui.Req{Lang: lang}, s.plugins)
		if err != nil {
			return fmt.Errorf("%s: render the plugin section: %w", lang, err)
		}
		s.rendered[lang] = h.String()
	}
	return nil
}

func (s *invState) noPluginAvailable() error {
	if s.plugins.Available || len(s.plugins.Rows) != 0 {
		return fmt.Errorf("plugins = %+v, want none available and no row until EXT-4", s.plugins)
	}
	return nil
}

func (s *invState) eachLanguageReadsKey(key string) error {
	k := msg.Key(key)
	if !msg.Has(k) {
		return fmt.Errorf("key %q is not in the catalogue", key)
	}
	texts := map[string]bool{}
	for _, lang := range s.order {
		text, ok := msg.Table(lang)[k]
		if !ok || text == "" {
			return fmt.Errorf("%s has no text for %q", lang, key)
		}
		texts[text] = true
		want := `<p class="not-available-yet">` + html.EscapeString(text) + `</p>`
		if !strings.Contains(s.rendered[lang], want) {
			return fmt.Errorf("%s: plugin section %q does not read %q", lang, s.rendered[lang], want)
		}
	}
	if len(texts) != len(s.order) {
		return fmt.Errorf("%q reads the same text in %v; each language needs its own", key, s.order)
	}
	return nil
}

func (s *invState) listsNoRow() error {
	for _, lang := range s.order {
		out := s.rendered[lang]
		if strings.Contains(out, "<li") || strings.Contains(out, "<ul") || strings.Contains(out, "data-plugin") {
			return fmt.Errorf("%s: the plugin section lists a row: %s", lang, out)
		}
	}
	return nil
}

func (s *invState) matchesGolden(name string) error {
	file := filepath.Join(invGoldenDir, name+".golden")
	want, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read the committed golden %s: %w", file, err)
	}
	var b strings.Builder
	for _, lang := range ui.Langs {
		out, ok := s.rendered[lang]
		if !ok {
			return fmt.Errorf("the plugin section was not rendered in %s", lang)
		}
		b.WriteString(lang + ": " + out + "\n")
	}
	norm := strings.ReplaceAll(string(want), "\r\n", "\n")
	if got := b.String(); got != norm {
		return fmt.Errorf("the plugin section differs from %s:\n%s", file, golden.Diff(norm, got))
	}
	return nil
}

func (s *invState) pageCarriesSameSection(a, b string) error {
	frag := inventory.Snapshot(s.inv)
	if len(frag.Entries) == 0 {
		return errors.New("the inventory page fragment lists no entry for a composed component")
	}
	for _, lang := range []string{a, b} {
		page, err := inventory.Page.HTML(ui.Req{Lang: lang}, frag)
		if err != nil {
			return fmt.Errorf("%s: render the inventory page: %w", lang, err)
		}
		if !strings.Contains(page.String(), s.rendered[lang]) {
			return fmt.Errorf("%s: the page %q does not carry the plugin section %q", lang, page, s.rendered[lang])
		}
		if !strings.Contains(page.String(), "alpha.show") {
			return fmt.Errorf("%s: the page %q lacks the composed route alpha.show", lang, page)
		}
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_component_inventory(ctx *godog.ScenarioContext) {
	s := &invState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	ctx.Step(`^an in-memory composition with the components "([^"]+)", "([^"]+)" and "([^"]+)"$`, s.aCompositionWith)
	ctx.Step(`^the inventory lists the route, region and source of each of them$`, s.inventoryListsEach)
	ctx.Step(`^the component "([^"]+)" unloads$`, s.componentUnloads)
	ctx.Step(`^inventory\.Changed fires once$`, s.changedFiresOnce)
	ctx.Step(`^that change removes exactly the rows of "([^"]+)" and adds nothing$`, s.changeRemovesExactly)
	ctx.Step(`^the listing loses exactly the route, region and source rows of "([^"]+)"$`, s.listingLosesExactly)
	ctx.Step(`^the rows of "([^"]+)" and "([^"]+)" are still listed$`, s.othersStillListed)

	ctx.Step(`^the inventory page fragment of an in-memory composition$`, s.inventoryFragment)
	ctx.Step(`^its plugin section is rendered in "([^"]+)" and "([^"]+)"$`, s.pluginSectionRendered)
	ctx.Step(`^the plugin part reports no plugin available and no row$`, s.noPluginAvailable)
	ctx.Step(`^each language reads the "([^"]+)" key$`, s.eachLanguageReadsKey)
	ctx.Step(`^the plugin section lists no row in any language$`, s.listsNoRow)
	ctx.Step(`^the rendering matches the committed golden "([^"]+)"$`, s.matchesGolden)
	ctx.Step(`^the whole inventory page carries the same plugin section in "([^"]+)" and "([^"]+)"$`, s.pageCarriesSameSection)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_component_inventory(t *testing.T) {
	suite := godog.TestSuite{
		Name:                "dh_s_20_ui_shell_and_design_system_component_inventory",
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_component_inventory,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_component_inventory.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("dh_s_20_ui_shell_and_design_system_component_inventory: a scenario failed or is undefined")
	}
}
