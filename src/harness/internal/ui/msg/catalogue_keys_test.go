package msg_test

import (
	"html/template"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// renderKeys is the sorted key set of table, grouped by namespace.
func renderKeys(lang string, table map[msg.Key]string) (string, []string) {
	byNS := map[string][]string{}
	for k := range table {
		byNS[msg.Namespace(k)] = append(byNS[msg.Namespace(k)], string(k))
	}
	namespaces := make([]string, 0, len(byNS))
	for ns := range byNS {
		namespaces = append(namespaces, ns)
	}
	slices.Sort(namespaces)
	var b strings.Builder
	b.WriteString("# " + lang + ": " + strconv.Itoa(len(namespaces)) + " namespaces, " + strconv.Itoa(len(table)) + " keys\n")
	for _, ns := range namespaces {
		keys := byNS[ns]
		slices.Sort(keys)
		b.WriteString("\n[" + ns + "] " + strconv.Itoa(len(keys)) + "\n")
		for _, k := range keys {
			b.WriteString(k + "\n")
		}
	}
	return b.String(), namespaces
}

// For each of the eight committed catalogues the per-namespace key set equals
// testdata/keys/<lang>.golden, and the en and zh snapshots list every namespace
// any catalogue declares (M5-TC-46, DH-T-UICORE-17).
func TestCatalogueKeysPerNamespace(t *testing.T) {
	c, err := msg.Load(os.DirFS("."))
	if err != nil {
		t.Fatalf("the committed catalogue does not load: %v", err)
	}
	if got := c.Tags(); len(got) != 8 || len(msg.Builtin) != 8 {
		t.Fatalf("languages %v, built-in %v: want eight", got, msg.Builtin)
	}
	declared := map[string]bool{}
	perLang := map[string][]string{}
	for _, l := range c.Languages() {
		text, namespaces := renderKeys(l.Tag, c.Table(l.Tag))
		golden.Assert(t, "keys/"+l.Tag, text)
		perLang[l.Tag] = namespaces
		for _, ns := range namespaces {
			declared[ns] = true
		}
	}
	for _, base := range ui.Langs {
		for ns := range declared {
			if !slices.Contains(perLang[base], ns) {
				t.Errorf("the %s snapshot lacks namespace %s, which a catalogue declares", base, ns)
			}
		}
	}
}

// A catalogue missing a mandatory en or zh key, or a further language holding a
// key the baselines lack or with other format verbs, fails naming namespace and
// key (M5-TC-46 edge).
func TestMandatoryBaselinesPerNamespace(t *testing.T) {
	for name, c := range map[string]struct {
		files fstest.MapFS
		want  []string
	}{
		"zh lacks a key en holds": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.close":"Close","kit.copy":"Copy"}`)},
			"catalogue/zh.json": {Data: []byte(`{"kit.close":"关闭"}`)},
		}, []string{"zh", "namespace kit", `"kit.copy"`}},
		"en lacks a key zh holds": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.close":"Close"}`)},
			"catalogue/zh.json": {Data: []byte(`{"kit.close":"关闭","shell.nav":"导航"}`)},
		}, []string{"en", "namespace shell", `"shell.nav"`}},
		"pt holds a key the baselines lack": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.close":"Close"}`)},
			"catalogue/zh.json": {Data: []byte(`{"kit.close":"关闭"}`)},
			"catalogue/pt.json": {Data: []byte(`{"kit.extra":"Extra"}`)},
		}, []string{"pt", "namespace kit", `"kit.extra"`}},
		"pt differs in format verbs": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.results":"%d results"}`)},
			"catalogue/zh.json": {Data: []byte(`{"kit.results":"%d 个结果"}`)},
			"catalogue/pt.json": {Data: []byte(`{"kit.results":"%s resultados"}`)},
		}, []string{"pt", "namespace kit", `"kit.results"`}},
		"pt differs in width with the same verb letter": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.time":"%02d:%02d"}`)},
			"catalogue/zh.json": {Data: []byte(`{"kit.time":"%02d:%02d"}`)},
			"catalogue/pt.json": {Data: []byte(`{"kit.time":"%02s:%02d"}`)},
		}, []string{"pt", `"kit.time"`, "%02s"}},
		"pt differs in an explicit argument index": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.of":"%[1]d of %[2]d"}`)},
			"catalogue/zh.json": {Data: []byte(`{"kit.of":"%[1]d of %[2]d"}`)},
			"catalogue/pt.json": {Data: []byte(`{"kit.of":"%[1]s de %[2]d"}`)},
		}, []string{"pt", `"kit.of"`, "%[1]s"}},
		"zh differs from en in a width": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.n":"%5d"}`)},
			"catalogue/zh.json": {Data: []byte(`{"kit.n":"%3d"}`)},
		}, []string{"namespace kit", `"kit.n"`, "%5d", "%3d"}},
		"no zh baseline": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.close":"Close"}`)},
			"catalogue/pt.json": {Data: []byte(`{"kit.close":"Fechar"}`)},
		}, []string{"zh.json is missing"}},
		"en only": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.close":"Close"}`)},
		}, []string{"zh.json is missing", "mandatory"}},
		"zh only": {fstest.MapFS{
			"catalogue/zh.json": {Data: []byte(`{"kit.close":"关闭"}`)},
		}, []string{"en.json is missing", "mandatory"}},
		"unknown language file": {fstest.MapFS{
			"catalogue/en.json": {Data: []byte(`{"kit.close":"Close"}`)},
			"catalogue/zh.json": {Data: []byte(`{"kit.close":"关闭"}`)},
			"catalogue/xx.json": {Data: []byte(`{"kit.close":"?"}`)},
		}, []string{"xx.json"}},
	} {
		_, err := msg.Load(c.files)
		if err == nil {
			t.Errorf("%s: loaded, want a refusal", name)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %v, want it to name %s", name, err, w)
			}
		}
	}
}

// Match picks a registered language by primary subtag and falls back to English
// (M5-TC-46 outline); a stored choice wins over the header.
func TestMatchFallsBack(t *testing.T) {
	c := msg.NewCatalog()
	for _, l := range []struct {
		lang msg.Language
		text map[msg.Key]string
	}{
		{msg.Language{Tag: "en", Name: "English", Dir: "ltr"}, map[msg.Key]string{"kit.close": "Close"}},
		{msg.Language{Tag: "zh", Name: "中文", Dir: "ltr"}, map[msg.Key]string{"kit.close": "关闭"}},
		{msg.Language{Tag: "pt", Name: "Português", Dir: "ltr"}, map[msg.Key]string{"kit.close": "Fechar"}},
	} {
		if err := c.Register(l.lang, l.text); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []struct {
		prefs []string
		want  string
	}{
		{[]string{"pt-BR"}, "pt"},
		{[]string{"zh-TW"}, "zh"},
		{[]string{"xx"}, "en"},
		{[]string{"pt", "zh-CN"}, "pt"},
		{[]string{"", "zh-CN, pt;q=0.5"}, "zh"},
		{[]string{"xx", "fr, pt-PT;q=0.3"}, "pt"},
		{[]string{"pt;q=0"}, "en"},
		{nil, "en"},
	} {
		if got := c.Match(m.prefs...); got != m.want {
			t.Errorf("Match(%q) = %q, want %q", m.prefs, got, m.want)
		}
	}
}

// Each of the six further languages is offered with its own name and direction,
// is served by ui.Req through the installed seam, picked from a matching
// Accept-Language, and falls back to English for a key it lacks
// (DH-T-UICORE-17).
func TestFurtherLanguagesOffered(t *testing.T) {
	c := msg.Default()
	langs := c.Languages()
	if len(langs) != 8 || langs[0].Tag != "en" || langs[1].Tag != "zh" {
		t.Fatalf("languages %v: want en, zh, then six more", langs)
	}
	names := map[string]bool{}
	for _, l := range langs {
		if l.Name == "" || names[l.Name] || (l.Dir != "ltr" && l.Dir != "rtl") {
			t.Errorf("language %+v: want its own name and a direction", l)
		}
		names[l.Name] = true
		if !slices.Contains(ui.Offered(), l.Tag) || ui.DirOf(l.Tag) != l.Dir {
			t.Errorf("%s is not offered through ui.Offered/ui.DirOf", l.Tag)
		}
		if got := c.Match("", l.Tag+"-XX, en;q=0.2"); got != l.Tag {
			t.Errorf("Match(%s-XX) = %q", l.Tag, got)
		}
	}
	enText := c.Text("en", msg.ConversationNotFound)
	for _, l := range langs[2:] {
		if _, own := c.Lookup(l.Tag, msg.ConversationNotFound); own {
			t.Fatalf("%s holds %s; pick a key it lacks", l.Tag, msg.ConversationNotFound)
		}
		if got := (ui.Req{Lang: l.Tag}).T(msg.ConversationNotFound); got != enText {
			t.Errorf("%s: missing key renders %q, want the English %q", l.Tag, got, enText)
		}
		own, ok := c.Lookup(l.Tag, msg.KitClose)
		if !ok || own == c.Text("en", msg.KitClose) {
			t.Errorf("%s: kit.close %q is not translated", l.Tag, own)
		}
		if got := (ui.Req{Lang: l.Tag}).T(msg.KitClose); got != own {
			t.Errorf("%s: ui.Req.T(kit.close) = %q, want %q", l.Tag, got, own)
		}
	}
}

// A further language must hold its own baselines-first order, and the same
// directives as English but literal "%%" and reordered flags are accepted.
func TestRegisterGuards(t *testing.T) {
	if err := msg.NewCatalog().Register(msg.Language{Tag: "pt", Name: "Português", Dir: "ltr"}, map[msg.Key]string{"kit.close": "Fechar"}); err == nil || !strings.Contains(err.Error(), "en is missing") {
		t.Errorf("pt before the baselines: %v, want a refusal naming en", err)
	}
	c := msg.NewCatalog()
	for _, l := range []struct {
		lang msg.Language
		text string
	}{
		{msg.Language{Tag: "en", Name: "English", Dir: "ltr"}, "100%% of %-5d (%[1]v)"},
		{msg.Language{Tag: "zh", Name: "中文", Dir: "ltr"}, "全部 100%%：%-5d（%[1]v）"},
		{msg.Language{Tag: "pt", Name: "Português", Dir: "ltr"}, "%-5d de 100%% (%[1]v)"},
	} {
		if err := c.Register(l.lang, map[msg.Key]string{"kit.n": l.text}); err != nil {
			t.Errorf("%s: %v", l.lang.Tag, err)
		}
	}
	if got := c.Text("pt", "kit.n", 7); got != "7     de 100% (7)" {
		t.Errorf("pt text = %q", got)
	}
}

// pageView renders kit.close through the view registry, as every page does.
var pageView = ui.Register[struct{}]("msg-test-page", template.Must(ui.Template("msg-test-page").Parse(`<button>{{t "kit.close"}}</button>`)))

// A view rendered for a further language shows that language's text, and a
// language nobody offers falls back to English (DH-T-UICORE-17).
func TestViewRendersFurtherLanguages(t *testing.T) {
	for lang, want := range map[string]string{
		"pt": "<button>Fechar</button>",
		"zh": "<button>关闭</button>",
		"en": "<button>Close</button>",
		"ru": "<button>Close</button>",
	} {
		got, err := pageView.HTML(ui.Req{Lang: lang}, struct{}{})
		if err != nil {
			t.Fatalf("%s: %v", lang, err)
		}
		if got.String() != want {
			t.Errorf("%s: rendered %q, want %q", lang, got.String(), want)
		}
	}
	for _, l := range msg.Default().Languages()[2:] {
		own, _ := msg.Default().Lookup(l.Tag, msg.KitClose)
		got, err := pageView.HTML(ui.Req{Lang: l.Tag}, struct{}{})
		if err != nil || got.String() != "<button>"+own+"</button>" {
			t.Errorf("%s: rendered %q (%v), want %q", l.Tag, got.String(), err, own)
		}
	}
}
