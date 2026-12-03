package ui

import (
	"errors"
	"html/template"
	"net/http/httptest"
	"reflect"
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
