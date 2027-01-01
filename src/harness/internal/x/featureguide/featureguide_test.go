package featureguide_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	plugintool "github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/featureguide"
)

// browsers are the shipped bundles that insert the group x.browser, one per
// provider. They are alternatives: a tree holds a group id once.
var browsers = []string{"x.browser-cdp", "x.browser-mcp"}

// tree is the composed tree of every shipped optional bundle (profile.Bundle),
// browser being the one of browsers it stacks, with x.feature-guide on and
// x.browser on with its provider off, beside a group that is not optional and
// an "x." group nested in another group, which is no bundle.
func tree(t *testing.T, browser string) []plugins.Info {
	t.Helper()
	if !slices.Contains(profile.BundleNames(), browser) {
		t.Fatalf("no shipped bundle %s", browser)
	}
	entries := []loader.EntryOptions{
		{ID: "core", Group: true, Children: []loader.EntryOptions{{ID: "session", Name: "session.service"}}},
		{ID: "plugins", Group: true, Children: []loader.EntryOptions{{ID: "x.nested", Group: true}}},
	}
	for _, name := range profile.BundleNames() {
		if !strings.HasPrefix(name, profile.OptionalPrefix) || name != browser && slices.Contains(browsers, name) {
			continue
		}
		l, err := profile.Bundle(name)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, l.Ops[0].Entries...)
	}
	list := featureguide.Tree(entries)
	for i, e := range list {
		switch e.ID {
		case "x.feature-guide", "x.browser":
			list[i].Disabled = false
		case "x.browser" + loader.Separator + strings.TrimPrefix(browser, "x.browser-"):
			list[i].Disabled = true
		}
	}
	return list
}

// runnable fails unless every `dsh plugin enable` of text names a shipped
// profile right after it (the command is refused without one, P-161 (4)) and
// both examples are there.
func runnable(t *testing.T, what, text string) {
	t.Helper()
	const enable = "dsh plugin enable"
	for _, after := range strings.Split(text, enable)[1:] {
		rest, ok := strings.CutPrefix(after, " --profile ")
		name, _, _ := strings.Cut(rest, " ")
		if !ok || !slices.Contains(profile.Names(), name) {
			t.Errorf("%s: %q does not name a profile", what, enable+strings.SplitN(after, "\n", 2)[0])
		}
	}
	for _, name := range []string{profile.Web, profile.Headless} {
		if want := enable + " --profile " + name + " x.reasoning-translation"; !strings.Contains(text, want) {
			t.Errorf("%s does not hold %q", what, want)
		}
	}
}

func registry(t *testing.T, p skill.Provider) skill.Registry {
	t.Helper()
	c := cordis.New()
	t.Cleanup(c.Dispose)
	r := skill.New(skill.Default(), nil)
	if _, err := r.RegisterProvider(c, p, featureguide.Options()); err != nil {
		t.Fatal(err)
	}
	return r
}

// DH-T-XMISC-8: the catalogue holds the optional bundles only, in the
// configured language, with states on, off and partly; the skill is the
// model's only and its body (a golden file) names the plugins page and the
// command and no tool action. The body is the same whichever browser bundle is
// stacked.
func TestCatalogueAndBody(t *testing.T) {
	for _, browser := range browsers {
		for _, lang := range []string{"en", "zh"} {
			t.Run(browser+"/"+lang, func(t *testing.T) { catalogueAndBody(t, tree(t, browser), lang) })
		}
	}
}

func catalogueAndBody(t *testing.T, list []plugins.Info, lang string) {
	r := registry(t, featureguide.Provider{Lang: lang, Plugins: func(context.Context) ([]plugins.Info, error) { return list, nil }})
	cat, err := r.Snapshot(t.Context(), skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Entries) != 1 {
		t.Fatalf("%s: %d skills listed, want optional-features alone", lang, len(cat.Entries))
	}
	if e := cat.Entries[0]; e.Name != featureguide.SkillName || !e.ModelInvocable || e.UserInvocable || e.Provider != featureguide.Name {
		t.Fatalf("%s: entry %+v, want %s for the model only", lang, e, featureguide.SkillName)
	}
	if _, err := r.Load(t.Context(), skill.View{}, featureguide.SkillName, skill.ByUser); herr.Kind(err) != skill.CodeNotUserInvocable {
		t.Errorf("%s: loaded by the user: %v, want %s", lang, err, skill.CodeNotUserInvocable)
	}
	d, err := r.Load(t.Context(), skill.View{}, featureguide.SkillName, skill.ByModel)
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "skill/optional-features."+lang, d.Body.Text)
	committed, err := os.ReadFile(golden.Path("skill/optional-features." + lang))
	if err != nil {
		t.Fatal(err)
	}
	runnable(t, "the committed "+lang+" snapshot", string(committed))
	for _, want := range []string{"plugins page", "dsh plugin enable", "x.reasoning-translation (off)", "x.feature-guide (on)", "x.autoreview (off)", "x.browser (partly)", "x.chat-import (off)", "x.computermcp (off)", "x.forge (off)", "x.hooks (off)", "x.inspect (off)", "x.ralph (off)", "x.session-recall (off)", "x.termtools (off)", "x.timeline (off)", "x.webhook (off)", "x.worktree (off)"} {
		if !strings.Contains(d.Body.Text, want) {
			t.Errorf("%s: the body does not hold %q", lang, want)
		}
	}
	for _, not := range []string{"core", "x.nested", plugintool.ToolName} {
		if strings.Contains(d.Body.Text, not) {
			t.Errorf("%s: the body names %q", lang, not)
		}
	}
	rows := featureguide.Rows(list, lang)
	if len(rows) != 15 {
		t.Errorf("%s rows = %+v, want the fifteen shipped optional bundles", lang, rows)
	}
	for _, r := range rows {
		if r.Title == r.ID || r.Description == "" {
			t.Errorf("%s: %s has no catalogue title or description: %+v", lang, r.ID, r)
		}
	}
}

// The component registers no tool (it injects the skill registry alone; the
// tool catalogue of a launch with the guide on is boot's
// TestFeatureGuideCannotEnable), a load with no composed tree to list fails
// rather than guessing, and a language the catalogue lacks is refused.
func TestComponentWithoutATree(t *testing.T) {
	if inject := featureguide.Component.Inject(); len(inject) != 1 || inject[0].Name != skill.Key.Name() {
		t.Errorf("%s injects %v, want the skill registry alone", featureguide.Name, inject)
	}
	root := cordis.New()
	t.Cleanup(root.Dispose)
	r := skill.New(skill.Default(), nil)
	if err := must(root.Apply("skills", func(c *cordis.Context) error {
		_, err := skill.Key.Provide(c, skill.Registry(r))
		return err
	})).Wait(); err != nil {
		t.Fatal(err)
	}
	if err := must(root.Use(featureguide.Component, featureguide.Config{})).Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Load(t.Context(), skill.View{}, featureguide.SkillName, skill.ByModel); herr.Kind(err) != skill.CodeReadFailed {
		t.Errorf("load with no composed tree: %v, want %s", err, skill.CodeReadFailed)
	}
	if err := must(root.Use(featureguide.Component, featureguide.Config{Language: "fr"})).Wait(); err == nil {
		t.Error("a language the catalogue lacks was accepted")
	}
}
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
