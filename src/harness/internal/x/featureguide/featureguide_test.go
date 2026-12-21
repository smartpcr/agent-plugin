package featureguide_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	plugintool "github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/featureguide"
)

// tree is a composed tree with three optional bundles (one off, one on, one
// on with a part off), a group that is not optional, and an "x." group nested
// in another group, which is no bundle.
var tree = []plugins.Info{
	{ID: "core", Group: true},
	{ID: "core:session", Name: "session.service"},
	{ID: "x.reasoning-translation", Group: true, Disabled: true},
	{ID: "x.reasoning-translation:translate", Name: "translate.service"},
	{ID: "x.feature-guide", Group: true},
	{ID: "x.feature-guide:feature-guide", Name: featureguide.Name},
	{ID: "x.browser-mcp", Group: true},
	{ID: "x.browser-mcp:browser", Name: "x.browser.mcp", Disabled: true},
	{ID: "plugins", Group: true},
	{ID: "plugins:x.nested", Group: true},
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
// command and no tool action.
func TestCatalogueAndBody(t *testing.T) {
	for _, lang := range []string{"en", "zh"} {
		r := registry(t, featureguide.Provider{Lang: lang, Plugins: func(context.Context) ([]plugins.Info, error) { return tree, nil }})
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
		for _, want := range []string{"plugins page", "dsh plugin enable", "x.reasoning-translation (off)", "x.feature-guide (on)", "x.browser-mcp (partly)"} {
			if !strings.Contains(d.Body.Text, want) {
				t.Errorf("%s: the body does not hold %q", lang, want)
			}
		}
		for _, not := range []string{"core", "x.nested", plugintool.ToolName} {
			if strings.Contains(d.Body.Text, not) {
				t.Errorf("%s: the body names %q", lang, not)
			}
		}
	}
	rows := featureguide.Rows(tree, "zh")
	if len(rows) != 3 || rows[0].Title != "推理翻译" {
		t.Errorf("zh rows = %+v, want three optional bundles titled in Chinese", rows)
	}
}

// Scenario "Feature guide cannot enable": with the feature guide on, no tool
// enables a plugin and the skill text names `dsh plugin enable`. The component
// reaches the skill registry alone, so it registers no tool; plugin_manager,
// the one tool over the plugins listing, has no enabling action; and with no
// running profile configuration a load fails rather than guessing.
func TestFeatureGuideCannotEnable(t *testing.T) {
	var inject []string
	for _, d := range featureguide.Component.Inject() {
		inject = append(inject, d.Name)
	}
	if !reflect.DeepEqual(inject, []string{skill.Key.Name()}) {
		t.Errorf("%s injects %v, want the skill registry alone", featureguide.Name, inject)
	}
	field, _ := reflect.TypeFor[plugintool.In]().FieldByName("Action")
	if tag := field.Tag.Get("dsh"); !strings.Contains(tag, "enum=") || strings.Contains(tag, "enable") {
		t.Errorf("%s actions %q: want an enum without an enabling action", plugintool.ToolName, tag)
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
		t.Errorf("load with no running profile configuration: %v, want %s", err, skill.CodeReadFailed)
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
