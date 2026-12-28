package ui

import (
	"errors"
	"html/template"
	"maps"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The zero View fails without output; a registered view renders into a SafeHTML
// with the request's helpers; a name is registered once.
func TestViewRegistry(t *testing.T) {
	var zero View[int]
	if h, err := zero.HTML(Req{}, 1); !errors.Is(err, ErrNoView) || !h.IsZero() {
		t.Fatalf("zero view: %q, %v", h, err)
	}
	t.Cleanup(func() { SetCatalogue(nil) })
	SetCatalogue(func(lang string, key MsgKey) (string, bool) { return lang + ":" + string(key), true })
	set := template.Must(Template("test.registry").Parse(`{{define "test.ok"}}<b>{{t "k.x"}} {{.}}</b>{{end}}`))
	ok := Register[string]("test.ok", set)
	if h, err := ok.HTML(Req{Lang: "zh"}, "<i>"); err != nil || h.String() != "<b>zh:k.x &lt;i&gt;</b>" || ok.Name() != "test.ok" {
		t.Fatalf("view: %q, %v", h, err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("a second registration of test.ok did not panic")
			}
		}()
		Register[string]("test.ok", set)
	}()
	Register[int]("test.missing", set)
	if err := Check(); err == nil || !strings.Contains(err.Error(), `"test.missing"`) || strings.Contains(err.Error(), `"test.ok"`) {
		t.Errorf("Check: %v", err)
	}
	registry.Lock()
	delete(registry.views, "test.missing")
	registry.Unlock()
	if err := Check(); err != nil {
		t.Errorf("Check over the remaining views: %v", err)
	}
	if string(trusted("<i>").HTML()) != "<i>" {
		t.Fatal("HTML lost the text")
	}
	if got := Join(trusted("<a>"), SafeHTML{}, trusted("</a>")).String(); got != "<a></a>" {
		t.Errorf("Join: %q", got)
	}
	if got := FromSanitizer([]byte("<p>x</p>")).String(); got != `<div class="sanitized" hx-disable><p>x</p></div>` {
		t.Errorf("FromSanitizer: %q", got)
	}
}

// A view whose template fails halfway writes nothing to its writer and returns
// the error (DH-T-UICORE-1; TC-08a).
func TestRenderWritesNothingOnError(t *testing.T) {
	set := template.Must(Template("test.halfway").Funcs(template.FuncMap{
		"boom": func() (string, error) { return "", errors.New("boom") },
	}).Parse(`{{define "test.halfway"}}<section>written before the failure {{boom}}</section>{{end}}`))
	v := Register[int]("test.halfway", set)
	rec := httptest.NewRecorder()
	if err := v.Render(rec, Req{}, 1); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Render: %v", err)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("a failed view wrote %q", rec.Body.String())
	}
	var b strings.Builder
	if err := SessionsPlaceholder().Render(&b, Req{}, SessionMarks{}); err != nil || !strings.HasPrefix(b.String(), `<section class="sessions"`) {
		t.Fatalf("placeholder Render: %q, %v", b.String(), err)
	}
}

// The placeholders' data types hold no body (M3-C-1): every string field is a
// kind, an id or a candidate, so no model or tool text can be drawn through them.
// Sources is a candidate's source class (a skill's project, user, ...).
func TestPlaceholderDataHasNoBody(t *testing.T) {
	allowed := map[string]bool{"Kind": true, "Session": true, "ID": true, "Notice": true, "Items": true, "Sources": true}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[SessionMarks](), reflect.TypeFor[SessionMark](), reflect.TypeFor[Completions]()} {
		for f := range typ.Fields() {
			name := strings.ToLower(f.Name)
			for _, banned := range []string{"body", "text", "content", "title", "message", "payload"} {
				if strings.Contains(name, banned) {
					t.Errorf("%s.%s is a body field", typ.Name(), f.Name)
				}
			}
			if k := f.Type.Kind(); (k == reflect.String || k == reflect.Slice && f.Type.Elem().Kind() == reflect.String) && !allowed[f.Name] {
				t.Errorf("%s.%s is a free text field", typ.Name(), f.Name)
			}
		}
	}
	h, err := SessionsPlaceholder().HTML(Req{}, SessionMarks{Sessions: []SessionMark{{ID: "<b>", Events: 3, Last: time.Unix(0, 0)}}})
	if err != nil || !strings.Contains(h.String(), "&lt;b&gt;") || !strings.Contains(h.String(), `<span>3</span>`) {
		t.Fatalf("sessions: %q, %v", h, err)
	}
}

// The base policy has no nonce, no unsafe source and frames nothing.
func TestBasePolicy(t *testing.T) {
	for _, banned := range []string{"unsafe-inline", "unsafe-eval", "unsafe-hashes", "nonce-"} {
		if strings.Contains(BasePolicy, banned) {
			t.Errorf("BasePolicy contains %q", banned)
		}
	}
	if !strings.HasSuffix(BasePolicy, "frame-ancestors 'none'") {
		t.Errorf("BasePolicy %q does not end with frame-ancestors 'none'", BasePolicy)
	}
}

// Req.T draws the installed catalogue in the request's language, else English,
// else the key; without a catalogue it is the key.
func TestReqTSeam(t *testing.T) {
	t.Cleanup(func() { SetCatalogue(nil) })
	if got := (Req{Lang: "zh"}).T("k.only"); got != "k.only" {
		t.Fatalf("no catalogue: %q", got)
	}
	SetCatalogue(func(lang string, key MsgKey) (string, bool) {
		texts := map[string]map[MsgKey]string{"en": {"k.both": "both %d", "k.en": "english"}, "zh": {"k.both": "两者 %d"}}
		s, ok := texts[lang][key]
		return s, ok
	})
	for _, c := range []struct {
		lang string
		key  MsgKey
		args []any
		want string
	}{
		{"zh", "k.both", []any{2}, "两者 2"},
		{"en", "k.both", []any{2}, "both 2"},
		{"zh", "k.en", nil, "english"},
		{"zh", "k.none", nil, "k.none"},
	} {
		if got := (Req{Lang: c.lang}).T(c.key, c.args...); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.lang, c.key, got, c.want)
		}
	}
}

// restoreRegistries puts the views and examples back as they were when t ends,
// so a test that registers its own can run again in the same process.
func restoreRegistries(t *testing.T) {
	t.Helper()
	registry.Lock()
	defer registry.Unlock()
	views, byKey, order := maps.Clone(registry.views), maps.Clone(examples.byKey), slices.Clone(examples.order)
	t.Cleanup(func() {
		registry.Lock()
		defer registry.Unlock()
		registry.views, examples.byKey, examples.order = views, byKey, order
	})
}

// The catalogue's languages decide what a request may carry and its direction;
// without them the baselines are offered, left to right. A view asked for a
// language that is not offered draws English.
func TestLanguagesSeam(t *testing.T) {
	restoreRegistries(t)
	t.Cleanup(func() { SetLanguages(nil, nil); SetCatalogue(nil) })
	if got := Offered(); !slices.Equal(got, Langs) || DirOf("ar") != DefaultDir {
		t.Fatalf("no languages: %v, %q", got, DirOf("ar"))
	}
	SetLanguages(func() []string { return nil }, nil)
	if got := Offered(); !slices.Equal(got, Langs) || DirOf("ar") != DefaultDir {
		t.Errorf("no tag and no direction: %v, %q", got, DirOf("ar"))
	}
	offered := []string{"en", "zh", "ar"}
	SetLanguages(func() []string { return offered }, func(lang string) string { return map[string]string{"en": "ltr", "ar": "rtl"}[lang] })
	if got := Offered(); !slices.Equal(got, offered) {
		t.Errorf("offered: %v, want %v", got, offered)
	}
	for lang, want := range map[string]string{"en": "ltr", "ar": "rtl", "zh": DefaultDir} {
		if got := DirOf(lang); got != want {
			t.Errorf("DirOf(%s) = %q, want %q", lang, got, want)
		}
	}
	SetCatalogue(func(lang string, _ MsgKey) (string, bool) { return lang, true })
	v := Register[int]("test.lang", template.Must(Template("test.lang").Parse(`{{define "test.lang"}}{{t "k.x"}}{{end}}`)))
	for lang, want := range map[string]string{"ar": "ar", "fr": "en", "": "en"} {
		if h, err := v.HTML(Req{Lang: lang}, 0); err != nil || h.String() != want {
			t.Errorf("a view in %q: %q, %v, want %q", lang, h, err, want)
		}
	}
}

// An import map's text, hash and element agree, no value ends the element, and
// neither the maps it was made from nor the copies it returns change it.
func TestImportMap(t *testing.T) {
	var zero ImportMap
	if !zero.Empty() || !zero.Script().IsZero() || zero.Text() != `{"imports":{},"integrity":{}}` || zero.Text() != NewImportMap(nil, nil).Text() {
		t.Errorf("the zero map: empty %v, %q, %q", zero.Empty(), zero.Script(), zero.Text())
	}
	if got := zero.Imports(); got == nil || len(got) != 0 {
		t.Errorf("the zero map's imports: %#v", got)
	}
	imports, integrity := map[string]string{"dsh-b": "/b.js", "dsh-a": "/</script>.js"}, map[string]string{"/b.js": Integrity([]byte("b"))}
	m := NewImportMap(imports, integrity)
	want := `{"imports":{"dsh-a":"/\u003c/script\u003e.js","dsh-b":"/b.js"},"integrity":{"/b.js":"` + integrity["/b.js"] + `"}}`
	clear(imports)
	clear(m.Imports())
	clear(m.Integrity())
	if m.Empty() || m.Text() != want || m.Imports()["dsh-b"] != "/b.js" || m.Integrity()["/b.js"] != integrity["/b.js"] {
		t.Errorf("map: %q %v %v, want %q", m.Text(), m.Imports(), m.Integrity(), want)
	}
	if got := m.Script().String(); got != `<script type="importmap">`+want+`</script>` {
		t.Errorf("element: %q", got)
	}
	// The SHA-384 of no bytes, as published.
	if got := Integrity(nil); got != "sha384-OLBgp1GsljhM2TJ+sbHjaiH9txEUvgdDTAzHv2P24donTt6/529l+9Ua0vFImLlb" {
		t.Errorf("integrity of nothing: %q", got)
	}
	if m.Hash() != Integrity([]byte(want)) || m.Hash() == zero.Hash() {
		t.Errorf("hash: %q", m.Hash())
	}
}

// A custom element takes a hyphenated tag and data- attributes only, whose
// values are escaped.
func TestCustomElement(t *testing.T) {
	h, err := CustomElement("dsh-x", []Attr{{Name: "data-src", Value: `"><script>`}}, trusted("<b>in</b>"))
	if err != nil || h.String() != `<dsh-x data-src="&#34;&gt;&lt;script&gt;"><b>in</b></dsh-x>` {
		t.Errorf("element: %q, %v", h, err)
	}
	for _, c := range []struct{ tag, attr string }{{"script", "data-a"}, {"dsh-x onload", "data-a"}, {"Dsh-x", "data-a"}, {"dsh-x", "onclick"}, {"dsh-x", "data-a b"}} {
		if h, err := CustomElement(c.tag, []Attr{{Name: c.attr}}, SafeHTML{}); err == nil || !h.IsZero() {
			t.Errorf("<%s %s>: %q, %v, want an error", c.tag, c.attr, h, err)
		}
	}
}

// Examples are listed by view and then in the order they were added, each drawn
// from its own data; a bad or repeated one panics.
func TestExamples(t *testing.T) {
	restoreRegistries(t)
	set := template.Must(Template("test.ex").Parse(`{{define "test.ex.b"}}b{{.}}{{end}}{{define "test.ex.a"}}a{{.}}{{end}}`))
	b, a := Register[int]("test.ex.b", set), Register[int]("test.ex.a", set)
	AddExample(b, "two", 2)
	AddExample(b, "one", 1)
	AddExample(a, "first-3", 3)
	var got []string
	for _, e := range Examples() {
		h, err := e.HTML(Req{})
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(e.View, "test.ex.") {
			got = append(got, e.State+"="+h.String())
		}
	}
	if want := []string{"first-3=a3", "two=b2", "one=b1"}; !slices.Equal(got, want) {
		t.Errorf("examples: %v, want %v", got, want)
	}
	if names := Names(); !slices.IsSorted(names) || !slices.Contains(names, "test.ex.a") {
		t.Errorf("names: %v", names)
	}
	for name, add := range map[string]func(){
		"an unregistered view": func() { AddExample(View[int]{}, "x", 0) },
		"a state in capitals":  func() { AddExample(a, "Two", 0) },
		"a repeated state":     func() { AddExample(b, "two", 0) },
		"a view with no name":  func() { Register[int]("", set) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s did not panic", name)
				}
			}()
			add()
		}()
	}
}

// A completion list draws each candidate escaped, with its source when it has
// one, and its notice.
func TestCompletionsPlaceholder(t *testing.T) {
	h, err := CompletionsPlaceholder().HTML(Req{}, Completions{Kind: "skill", Items: []string{"<a>", "b"}, Sources: []string{"user"}, Notice: "k.n"})
	if want := `<ul class="completions" data-kind="skill" data-notice="k.n"><li data-source="user">&lt;a&gt;</li><li>b</li></ul>`; err != nil || h.String() != want {
		t.Errorf("completions: %q, %v, want %q", h, err, want)
	}
}
