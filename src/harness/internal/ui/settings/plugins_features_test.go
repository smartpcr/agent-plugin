package settings_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
)

const (
	translation   = "x.reasoning-translation"
	featuresLayer = "optional-features-layer"
)

// featureEnv is the plugin routes over a real plugins.Manager on a temp home
// whose web layer is the committed optional-features-layer.golden.
type featureEnv struct {
	layer string
	first []byte
	cfg   *config.Service
	owner *httptest.Server
	guest *httptest.Server
	token string
}

func newFeatureEnv(t *testing.T) *featureEnv {
	t.Helper()
	first, err := os.ReadFile(golden.Path(featuresLayer))
	if err != nil {
		t.Fatal(err)
	}
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatal(err)
	}
	root := temphome.Dir(t)
	e := &featureEnv{first: first, layer: temphome.Layer(t, root, def.Name, string(first))}
	if e.cfg, err = config.NewService(config.ServiceOptions{Stack: func(r config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: root, Read: profile.ReadFile(r)})
	}}); err != nil {
		t.Fatal(err)
	}
	d := settings.Deps{Plugins: func() (settings.PluginManager, bool) {
		return plugins.New(e.cfg, plugins.Local{Home: root}, plugins.Options{}), true
	}}
	srv, owner := serve(t, settings.PluginRoutes(d)...)
	e.owner, e.token = srv, owner.FormToken()
	e.guest = serveAs(t, peer{access.Principal{Kind: "guest", ID: "g1"}}, settings.PluginRoutes(d)...)
	return e
}

func (e *featureEnv) bytes(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(e.layer)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *featureEnv) ops(t *testing.T, data []byte) []loader.Op {
	t.Helper()
	l, issues, err := profile.ParseLayer("web", e.layer, data)
	if err != nil || len(issues) > 0 {
		t.Fatalf("parse the layer: %v %v\n%s", err, issues, data)
	}
	return l.Ops
}

// featureForm is the switch the section draws for id: its action, whether it
// says on, and the fields it posts.
func featureForm(t *testing.T, h, id string) (action string, on bool, fields url.Values) {
	t.Helper()
	for _, f := range formRE.FindAllString(h, -1) {
		if !strings.Contains(f, `data-feature="`+id+`"`) {
			continue
		}
		fields = url.Values{}
		for _, m := range hiddenRE.FindAllStringSubmatch(f, -1) {
			fields.Add(m[1], m[2])
		}
		return actionRE.FindStringSubmatch(f)[1], strings.Contains(f, `data-state="on"`), fields
	}
	t.Fatalf("the section has no switch for %s:\n%s", id, h)
	return "", false, nil
}

// Scenario "Only the owner switches an optional feature on the plugins page"
// (P-161 (3)): the owner posts the switch on and then off, each time as the
// section draws it; the composed tree and the section follow, and the layer
// holds its first ops and one override per switch.
func TestOwnerSwitchesAnOptionalFeature(t *testing.T) {
	if settings.OptionalPrefix != profile.OptionalPrefix {
		t.Fatalf("the page reads the prefix %q, the profiles write %q", settings.OptionalPrefix, profile.OptionalPrefix)
	}
	e := newFeatureEnv(t)
	first := e.ops(t, e.first)
	fields, action := url.Values{"on": {"true"}}, settings.FeaturesPath+"/"+translation
	for i, on := range []bool{true, false} {
		if (fields.Get("on") == "true") != on {
			t.Fatalf("the switch drawn before step %d posts %v", i+1, fields)
		}
		fields.Set(web.TokenField, e.token)
		code, h := send(t, e.owner, http.MethodPost, action, fields, nil)
		if code != http.StatusOK || !strings.Contains(h, `data-outcome="switched"`) {
			t.Fatalf("on=%v = %d:\n%s", on, code, h)
		}
		var shown bool
		if action, shown, fields = featureForm(t, h, translation); shown != on {
			t.Errorf("on=%v: the section shows %v", on, shown)
		}
		if _, guide, _ := featureForm(t, h, "x.feature-guide"); !guide {
			t.Errorf("on=%v: x.feature-guide is no longer shown on", on)
		}
		found := false
		for _, entry := range e.cfg.Desired().Report.Tree {
			if entry.ID == translation {
				found = true
				if entry.Disabled == on {
					t.Errorf("on=%v: the composed tree has it disabled=%v", on, entry.Disabled)
				}
			}
		}
		if !found {
			t.Fatalf("the composed tree lacks %s", translation)
		}
		ops := e.ops(t, e.bytes(t))
		if len(ops) != len(first)+i+1 {
			t.Fatalf("on=%v: %d ops, want the first %d and %d more:\n%s", on, len(ops), len(first), i+1, e.bytes(t))
		}
		last := ops[len(ops)-1]
		want := map[bool]string{true: "false", false: "true"}[on]
		if last.Kind != loader.OpOverride || last.ID != translation || len(last.Set) != 1 || string(last.Set["disabled"]) != want {
			t.Errorf("on=%v: the last op is %+v, want override disabled %s", on, last, want)
		}
	}
	if got := e.bytes(t); !strings.HasPrefix(string(got), string(e.first)) {
		t.Errorf("the first ops were rewritten:\n%s", got)
	}
}

// Scenario "A refused switch request leaves the layer file unchanged" (P-161
// (3)): a guest's request, an owner's without the page's forgery check, and an
// owner's for anything that is not an optional feature are each refused and
// the layer file stays the committed golden byte for byte.
func TestRefusedFeatureSwitchWritesNothing(t *testing.T) {
	e := newFeatureEnv(t)
	guest := peer{access.Principal{Kind: "guest", ID: "g1"}}.FormToken()
	for _, c := range []struct {
		name, id, token, on string
		srv                 *httptest.Server
		code                int
	}{
		{"a guest", translation, guest, "true", e.guest, http.StatusForbidden},
		{"no form token", translation, "", "true", e.owner, http.StatusForbidden},
		{"the plugins group", plugins.Group, e.token, "true", e.owner, http.StatusOK},
		{"a base entry", "session.title", e.token, "", e.owner, http.StatusOK},
		{"an unknown id", "x.nope", e.token, "true", e.owner, http.StatusOK},
		{"an unknown entry of a feature", translation + loader.Separator + "nope", e.token, "", e.owner, http.StatusOK},
		{"a value that is neither", translation, e.token, "maybe", e.owner, http.StatusOK},
	} {
		code, h := send(t, c.srv, http.MethodPost, settings.FeaturesPath+"/"+url.PathEscape(c.id),
			url.Values{web.TokenField: {c.token}, "on": {c.on}}, nil)
		if code != c.code || (code == http.StatusOK && !strings.Contains(h, `data-outcome="refused"`)) {
			t.Errorf("%s = %d, want %d and refused:\n%s", c.name, code, c.code, h)
		}
		golden.Assert(t, featuresLayer, e.bytes(t))
	}
}
