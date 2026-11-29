package kit

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

var (
	en = ui.Req{Lang: "en"}
	zh = ui.Req{Lang: "zh"}
)

func cancel() *Request {
	return &Request{Route: "session.cancel", Path: "/sessions/s1/cancel", Token: "form-p1", Target: "#main", Swap: "outerHTML"}
}

// A button without an accessible name fails validation naming what is missing,
// and its view writes nothing; with a label it is a <button> carrying its name
// and, in its no-script form, the form token (DH-T-UIKIT-2; TC-09a).
//
//dsh:test DH-T-UIKIT-2
func TestButtonNeedsAccessibleName(t *testing.T) {
	b := Button{Action: Action{Do: cancel()}}
	err := b.Validate()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no accessible name") || !strings.Contains(err.Error(), "session.cancel") {
		t.Fatalf("Validate: %v, want the missing accessible name of session.cancel", err)
	}
	var w bytes.Buffer
	if err := Views.Button.Render(&w, en, b); err == nil || w.Len() != 0 {
		t.Fatalf("Render: %v, wrote %q", err, w.String())
	}

	b.ID, b.Label = "cancel", Msg(msg.KitClose)
	for _, c := range []struct {
		env   ui.Req
		label string
	}{{en, "Close"}, {zh, "关闭"}} {
		h, err := Views.Button.HTML(c.env, b)
		if err != nil {
			t.Fatalf("%s: %v", c.env.Lang, err)
		}
		got := h.String()
		for _, want := range []string{
			`<form class="k-action" method="post" action="/sessions/s1/cancel" data-route="session.cancel" hx-post="/sessions/s1/cancel" hx-target="#main" hx-swap="outerHTML">`,
			`<input type="hidden" name="_token" value="form-p1">`,
			`<button type="submit" id="cancel" class="k-button" data-variant="primary" data-size="md">`,
			`<span class="k-button-label">` + c.label + `</span></button></form>`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %s\nlacks %s", c.env.Lang, got, want)
			}
		}
		if err := Lint(onPage(got)); err != nil {
			t.Errorf("%s: lint: %v", c.env.Lang, err)
		}
	}

	// An icon-only button is named by Name, drawn as aria-label.
	b.Label, b.Name = Text{}, Msg(msg.KitMoreActions)
	h, err := Views.Button.HTML(en, b)
	if err != nil || !strings.Contains(h.String(), `aria-label="More actions"`) {
		t.Fatalf("named button: %q, %v", h, err)
	}

	// Its icon is a decorative <use> of the glyph sprite.
	b.Icon = IconMore
	h, err = Views.Button.HTML(en, b)
	want := `<svg class="k-icon" width="16" height="16" aria-hidden="true" focusable="false"><use href="` + IconMore.Href() + `"></use></svg>`
	if err != nil || !strings.Contains(h.String(), want) || !strings.HasSuffix(IconMore.Href(), "#dsh-icon-more-regular") {
		t.Fatalf("icon button: %q, %v; want %s", h, err, want)
	}
}

// Data is drawn as escaped text only, with no element around it (TC-09a, H-8).
func TestDataIsEscapedTextOnly(t *testing.T) {
	h, err := Views.Data.HTML(en, Data{Value: "<b>x</b>"})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.String(); got != "&lt;b&gt;x&lt;/b&gt;" {
		t.Fatalf("Data: %q", got)
	}
	nodes, err := parse(h.String())
	if err != nil || len(nodes) != 0 {
		t.Fatalf("Data drew elements %v (%v)", nodes, err)
	}
}

// Validate refuses each malformed struct, and a refused struct writes zero
// bytes, alone and nested in a feature's view (DH-T-UIKIT-2; TC-09a).
//
//dsh:test DH-T-UIKIT-2
func TestValidateRefuses(t *testing.T) {
	label := Msg(msg.KitClose)
	pressed := true
	cases := []struct {
		name   string
		v      Validator
		render func(*bytes.Buffer) error
		want   string
	}{
		{"button no name", Button{Action: Action{Submit: true}}, nil, "no accessible name"},
		{"button blank label", Button{Label: Verbatim(" "), Action: Action{Submit: true}}, nil, "no accessible name"},
		{"button blank name", Button{Name: Verbatim("\t\n "), Action: Action{Do: cancel()}}, nil, "no accessible name"},
		{"button blank reason", Button{ID: "b", Label: label, Action: Action{Submit: true}, State: State{Disabled: true, Reason: Verbatim(" ")}}, nil, "blank disabled reason"},
		{"button label and name", Button{Label: label, Name: label, Action: Action{Submit: true}}, nil, "both Label and Name"},
		{"button unknown variant", Button{Label: label, Variant: "loud", Action: Action{Submit: true}}, nil, "variant"},
		{"button unknown size", Button{Label: label, Size: "xl", Action: Action{Submit: true}}, nil, "size"},
		{"button unknown icon", Button{Label: label, Icon: "fish-logo", Action: Action{Submit: true}}, nil, "not a kit icon"},
		{"button no action", Button{Label: label}, nil, "no action"},
		{"button two actions", Button{Label: label, Action: Action{Submit: true, Href: "/x"}}, nil, "two actions"},
		{"button reason not disabled", Button{ID: "b", Label: label, Action: Action{Submit: true}, State: State{Reason: label}}, nil, "not disabled"},
		{"button reason no id", Button{Label: label, Action: Action{Submit: true}, State: State{Disabled: true, Reason: label}}, nil, "needs an id"},
		{"button disabled link", Button{Label: label, Action: Action{Href: "/x"}, State: State{Disabled: true}}, nil, "cannot be disabled"},
		{"button bad id", Button{ID: `x" onclick="y`, Label: label, Action: Action{Submit: true}, State: State{Pressed: &pressed}}, nil, "is not an id"},
		{"label key not in catalogue", Button{Label: Msg("kit.nope"), Action: Action{Submit: true}}, nil, `"kit.nope" is not in the catalogue`},
		{"href javascript", Button{Label: label, Action: Action{Href: "javascript:alert(1)"}}, nil, "address"},
		{"href protocol-relative", Button{Label: label, Action: Action{Href: "//evil.example/"}}, nil, "address"},
		{"post without token", Button{Label: label, Action: Action{Do: &Request{Route: "session.cancel", Path: "/sessions/s1/cancel"}}}, nil, "needs the form token"},
		{"request off origin", Button{Label: label, Action: Action{Do: &Request{Route: "r", Path: "https://evil.example/", Method: "GET"}}}, nil, "not a path of this origin"},
		{"request bad method", Button{Label: label, Action: Action{Do: &Request{Route: "r", Path: "/x", Method: "DELETE"}}}, nil, "method"},
		{"request bad target", Button{Label: label, Action: Action{Do: &Request{Route: "r", Path: "/x", Method: "GET", Target: "main"}}}, nil, "target"},
		{"request bad swap", Button{Label: label, Action: Action{Do: &Request{Route: "r", Path: "/x", Method: "GET", Swap: "eval"}}}, nil, "swap"},
		{"get request with query", Button{Label: label, Action: Action{Do: &Request{Route: "r", Path: "/x?a=1", Method: "GET"}}}, nil, "drops its path's query"},
		{"field no id", Field{Name: "q", Label: label}, nil, "id is required"},
		{"field no label", Field{ID: "q", Name: "q"}, nil, "no accessible name"},
		{"field blank label", Field{ID: "q", Name: "q", Label: Verbatim("  ")}, nil, "no accessible name"},
		{"list blank name", List{Label: Verbatim(" "), Items: []Item{{Text: label}}}, nil, "no accessible name"},
		{"list blank item link", List{Label: label, Items: []Item{{Text: Verbatim(" "), Href: "/x"}}}, nil, "no text"},
		{"list blank empty text", List{Label: label, Empty: Verbatim(" ")}, nil, "no Empty text"},
		{"notice blank body", Notice{Body: Verbatim(" ")}, nil, "no body"},
		{"notice blank title", Notice{ID: "n", Title: Verbatim(" "), Body: label}, nil, "blank title"},
		{"badge blank label", Badge{Label: Verbatim(" ")}, nil, "no label"},
		{"field reserved name", Field{ID: "q", Name: "_token", Label: label}, nil, "reserved"},
		{"field unknown type", Field{ID: "q", Name: "q", Label: label, Type: "color"}, nil, "not a field control"},
		{"list no name", List{Items: []Item{{Text: label}}}, nil, "no accessible name"},
		{"list empty without empty text", List{Label: label}, nil, "no Empty text"},
		{"list duplicate ids", List{ID: "l", Label: label, Items: []Item{{ID: "a", Text: label}, {ID: "a", Text: label}}}, nil, `"a" is used twice`},
		{"list link id taken", List{ID: "l", Label: label, Items: []Item{{ID: "a", Text: label, Href: "/a"}, {ID: "a-link", Text: label}}}, nil, `"a-link" is used twice`},
		{"list item no text", List{Label: label, Items: []Item{{}}}, nil, "no text"},
		{"list current without link", List{Label: label, Items: []Item{{Text: label, Current: true}}}, nil, "no link"},
		{"notice no body", Notice{Title: label}, nil, "no body"},
		{"notice unknown tone", Notice{Body: label, Tone: "loud"}, nil, "tone"},
		{"badge no label", Badge{}, nil, "no label"},
		{"badge unknown tone", Badge{Label: label, Tone: "loud"}, nil, "tone"},
	}
	for _, c := range cases {
		err := c.v.Validate()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Validate = %v, want %q", c.name, err, c.want)
			continue
		}
		var w bytes.Buffer
		if err := render(&w, en, c.v); err == nil || w.Len() != 0 {
			t.Errorf("%s: Render = %v, wrote %q", c.name, err, w.String())
		}
	}

	// Nested in a feature's own view, the refused partial fails the whole view.
	set := Template("kit.test.feature")
	view := ui.Register[Button]("kit.test.feature", template.Must(set.Parse(`{{define "kit.test.feature"}}<p>before</p>{{template "kit/button" .}}{{end}}`)))
	var w bytes.Buffer
	if err := view.Render(&w, en, Button{Action: Action{Do: cancel()}}); err == nil || w.Len() != 0 {
		t.Fatalf("nested: %v, wrote %q", err, w.String())
	}
	if err := view.Render(&w, en, Button{Label: label, Action: Action{Do: cancel()}}); err != nil || !strings.HasPrefix(w.String(), "<p>before</p><form") {
		t.Fatalf("nested valid: %v, %q", err, w.String())
	}
}

// render draws v through its registered view.
func render(w *bytes.Buffer, env ui.Req, v Validator) error {
	switch v := v.(type) {
	case Text:
		return Views.Text.Render(w, env, v)
	case Data:
		return Views.Data.Render(w, env, v)
	case Button:
		return Views.Button.Render(w, env, v)
	case Field:
		return Views.Field.Render(w, env, v)
	case List:
		return Views.List.Render(w, env, v)
	case Notice:
		return Views.Notice.Render(w, env, v)
	case Badge:
		return Views.Badge.Render(w, env, v)
	}
	return fmt.Errorf("no view for %T", v)
}

// examples is every partial in each of its states, with text from text: the
// accessibility lint and the hostile-string table run over all of them.
func examples(text func(string) Text) map[string]Validator {
	no, yes := false, true
	return map[string]Validator{
		"text":               text("plain"),
		"text msg":           Msg(msg.SessionsTitleSession, "s1"),
		"data":               Data{Value: text("v").Value()},
		"button link":        Button{ID: "go", Label: text("open"), Variant: Ghost, Action: Action{Href: "/sessions/s1"}, State: State{Current: true}},
		"button do":          Button{ID: "cancel", Label: text("cancel"), Variant: Danger, Size: SM, Action: Action{Do: cancel()}},
		"button do get":      Button{ID: "more", Name: text("more"), Action: Action{Do: &Request{Route: "sessions.list", Path: "/sessions/more", Method: "GET", Confirm: "confirm-1"}}},
		"button submit":      Button{Label: text("save"), Action: Action{Submit: true}, State: State{Busy: true}},
		"button opens":       Button{ID: "menu-1", Name: text("menu"), Variant: Toolbar, Action: Action{Opens: "menu-1-pop"}, State: State{Pressed: &no}},
		"button opens off":   Button{ID: "menu-2", Name: text("menu"), Variant: Toolbar, Action: Action{Opens: "menu-2-pop"}, State: State{Disabled: true, Reason: text("busy")}},
		"button toggle":      Button{Label: text("wrap"), Variant: Outline, Action: Action{Submit: true}, State: State{Pressed: &yes}},
		"button disabled":    Button{Label: text("send"), Action: Action{Submit: true}, State: State{Disabled: true}},
		"button reason":      Button{ID: "send", Label: text("send"), Action: Action{Do: cancel()}, State: State{Disabled: true, Reason: text("busy")}},
		"field":              Field{ID: "q", Name: "q", Label: text("query"), Value: text("v").Value(), Placeholder: text("hint")},
		"field help error":   Field{ID: "n", Name: "n", Label: text("name"), Help: text("help"), Error: text("bad"), Type: Email, Required: true},
		"field textarea":     Field{ID: "m", Name: "m", Label: text("message"), Type: Multiline, Value: text("v").Value(), Disabled: true},
		"list":               List{ID: "l", Label: text("sessions"), Items: []Item{{ID: "l-1", Text: text("one"), Href: "/sessions/1", Current: true}, {Text: text("two")}}},
		"list ordered":       List{Label: text("steps"), Ordered: true, Items: []Item{{Text: text("one")}}},
		"list empty":         List{ID: "e", Label: text("sessions"), Empty: text("none")},
		"notice":             Notice{ID: "n1", Title: text("title"), Body: text("body")},
		"notice error":       Notice{Tone: ToneError, Body: text("failed")},
		"notice untitled ok": Notice{Tone: ToneSuccess, Body: text("saved")},
		"badge":              Badge{Label: text("3")},
		"badge tone":         Badge{Label: text("live"), Tone: ToneWarning},
	}
}

// pageContext is what the page around an example fragment holds: the shell's
// #main swap target and the confirm dialog and popover the examples name. Lint
// checks every id reference against the whole page, so a fragment is linted in
// it rather than alone.
const pageContext = `<main id="main"></main>` +
	`<div id="confirm-1" role="dialog" aria-label="confirm"></div>` +
	`<div id="menu-1-pop" popover></div>`

// onPage places fragment on a page with pageContext.
func onPage(fragment string) string { return fragment + pageContext }

func names(m map[string]Validator) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Every example of every partial renders in en and zh and passes the
// accessibility lint: each interactive element has a name, a role and a place
// in the focus order (DH-T-UIKIT-4; TC-09a).
//
//dsh:test DH-T-UIKIT-4
func TestExamplesPassLint(t *testing.T) {
	ex := examples(Verbatim)
	for _, name := range names(ex) {
		for _, env := range []ui.Req{en, zh} {
			var w bytes.Buffer
			if err := render(&w, env, ex[name]); err != nil {
				t.Errorf("%s %s: %v", name, env.Lang, err)
				continue
			}
			if err := Lint(onPage(w.String())); err != nil {
				t.Errorf("%s %s: %v\n%s", name, env.Lang, err, w.String())
			}
		}
	}
	h, err := Views.Text.HTML(zh, Msg(msg.SessionsTitleSession, "<s1>"))
	if err != nil || h.String() != "会话 &lt;s1&gt;" {
		t.Errorf("zh message with an argument: %q, %v", h, err)
	}
}

// A table of hostile strings through every Text and data field yields no new
// element, attribute, hx-* attribute or javascript: address; a hostile id or
// address is refused (DH-T-UIKIT-3, extends the UI stack's hostile-string test; TC-09a).
//
//dsh:test DH-T-UIKIT-3
func TestHostileStringsAddNoMarkup(t *testing.T) {
	hostile := []string{
		`<script>alert(1)</script>`,
		`"><img src=x onerror=alert(1)>`,
		`' autofocus onfocus='alert(1)`,
		`<a href="javascript:alert(1)">x</a>`,
		`" hx-get="/admin" hx-trigger="load`,
		`{{.}}`, `</textarea><b>`, `&lt;b&gt;`, `<!--`, "\x00\u2028",
	}
	benign := examples(Verbatim)
	for _, s := range hostile {
		ex := examples(func(string) Text { return Verbatim(s) })
		for _, name := range names(ex) {
			var want, got bytes.Buffer
			if err := render(&want, en, benign[name]); err != nil {
				t.Fatalf("%s benign: %v", name, err)
			}
			if err := render(&got, en, ex[name]); err != nil {
				t.Errorf("%s with %q: %v", name, s, err)
				continue
			}
			if a, b := shape(t, want.String()), shape(t, got.String()); !slices.Equal(a, b) {
				t.Errorf("%s with %q changed the markup:\n%v\n%v\n%s", name, s, a, b, got.String())
			}
		}
	}
	for _, s := range hostile {
		for _, v := range []Validator{
			Button{ID: s, Label: Verbatim("x"), Action: Action{Submit: true}},
			Button{Label: Verbatim("x"), Action: Action{Href: s}},
			Button{Label: Verbatim("x"), Action: Action{Opens: s}},
			Button{Label: Verbatim("x"), Action: Action{Do: &Request{Route: "r", Path: "/x", Token: "t", Target: "#" + s}}},
			Field{ID: s, Name: "q", Label: Verbatim("x")},
			Field{ID: "q", Name: s, Label: Verbatim("x")},
			List{Label: Verbatim("x"), Items: []Item{{Text: Verbatim("x"), Href: s}}},
			Notice{ID: s, Body: Verbatim("x")},
		} {
			if err := v.Validate(); !errors.Is(err, ErrInvalid) {
				t.Errorf("%#v with hostile %q: Validate = %v", v, s, err)
			}
		}
		// A path is escaped like any attribute; one that could leave its
		// attribute or the origin is refused.
		if strings.ContainsAny(s, "\"'<> \x00") {
			p := Button{Label: Verbatim("x"), Action: Action{Do: &Request{Route: "r", Path: "/x" + s, Token: "t"}}}
			if err := p.Validate(); !errors.Is(err, ErrInvalid) {
				t.Errorf("path with hostile %q: Validate = %v", s, err)
			}
		}
	}
}

// shape is each element of markup as its tag and attribute names, failing on a
// javascript: address.
func shape(t *testing.T, markup string) []string {
	t.Helper()
	nodes, err := parse(markup)
	if err != nil {
		t.Fatalf("parse %q: %v", markup, err)
	}
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		attrs := slices.Clone(n.order)
		sort.Strings(attrs)
		for _, a := range attrs {
			if address(a) && strings.Contains(strings.ToLower(n.attrs[a]), "javascript:") {
				t.Errorf("<%s %s=%q> carries a javascript: address", n.tag, a, n.attrs[a])
			}
		}
		out = append(out, n.tag+"["+strings.Join(attrs, " ")+"]")
	}
	return out
}

// address reports whether attribute a carries an address.
func address(a string) bool {
	return a == "href" || a == "src" || a == "action" || a == "formaction" || strings.HasPrefix(a, "hx-")
}

// The lint refuses each accessibility fault, with a fixture per rule
// (DH-T-UIKIT-4; TC-09a).
//
//dsh:test DH-T-UIKIT-4
func TestLintRefuses(t *testing.T) {
	for _, c := range []struct{ markup, want string }{
		{`<div role="button" tabindex="0">Go</div>`, "not on a native control"},
		{`<span tabindex="0">x</span>`, "not on a native control"},
		{`<button type="button"></button>`, "button has no accessible name"},
		{`<button type="button" aria-label=" "></button>`, "no accessible name"},
		{`<a href="/x"></a>`, "link has no accessible name"},
		{`<input id="q" name="q">`, "textbox has no accessible name"},
		{`<label for="q"></label><input id="q" name="q">`, "no accessible name"},
		{`<button type="button" role="presentation">x</button>`, `role "presentation"`},
		{`<button type="button" tabindex="-1">x</button>`, "out of the focus order"},
		{`<button tabindex="-2">Go</button>`, "out of the focus order"},
		{`<a href="/x" tabindex=" -01 ">x</a>`, "out of the focus order"},
		{`<div role="link" tabindex="-5">x</div>`, "out of the focus order"},
		{`<a href="/x" tabindex="+1">x</a>`, "positive"},
		{`<a href="/x" tabindex="01">x</a>`, "positive"},
		{`<p tabindex="1.5">x</p>`, "not a number"},
		{`<button role="status"></button>`, "button has no accessible name"},
		{`<button role="status">Go</button>`, `non-interactive role "status"`},
		{`<a href="/x" role="none">x</a>`, `non-interactive role "none"`},
		{`<input role="presentation" aria-label="q">`, `non-interactive role "presentation"`},
		{`<main id="main"><button type="button">Go</button></main>`, `inside swap target <main id="main">`},
		{`<div id="list"><p><a href="/x">x</a></p></div><button type="button" id="b" hx-get="/l" hx-target="#list">Go</button>`, `inside swap target <div id="list">`},
		{`<div hx-swap-oob="true" id="n"><button type="button">x</button></div>`, "inside swap target"},
		{`<main id="main"><a href="/x" disabled>Go</a></main>`, `link inside swap target <main id="main">`},
		{`<main id="main"><div disabled><button type="button">Go</button></div></main>`, "inside swap target"},
		{`<main id="main"><fieldset disabled><legend><button type="button">Go</button></legend></fieldset></main>`, "inside swap target"},
		{`<a href="/x" tabindex="2">x</a>`, "positive"},
		{`<p id="a">x</p><p id="a">y</p>`, `"a" is used twice`},
		{`<button type="button" aria-describedby="gone">x</button>`, `"gone", which is not on the page`},
		{`<label for="gone">x</label>`, `"gone"`},
		{`<img src="/x.svg">`, "no alt"},
		{`<dialog open><p>x</p></dialog>`, "dialog is not labelled"},
		{`<p class="x`, "unterminated"},
	} {
		if err := Lint(c.markup); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Lint(%s) = %v, want %q", c.markup, err, c.want)
		}
	}
	for _, ok := range []string{
		`<label for="q">Query</label><input id="q" name="q">`,
		`<label>Query <input name="q"></label>`,
		`<input type="hidden" name="_token" value="t"><input type="submit" value="Send">`,
		`<p id="t">Title</p><button type="button" aria-labelledby="t"></button>`,
		`<a>not a link</a><main tabindex="-1" id="main">x</main><img src="/x" alt="">`,
		`<a href="/x" tabindex=" 0 ">x</a><button tabindex="-0">y</button><p tabindex="-1">z</p>`,
		`<button role="switch" aria-checked="false">Dark</button><a href="/x" role="tab">t</a>`,
		`<main id="main"><button type="button" id="go">Go</button><button type="button" disabled>Off</button><input type="hidden" name="_token" value="t"></main>`,
		`<main id="main"><fieldset disabled><legend>L</legend><button type="button">Off</button><input aria-label="q" name="q"></fieldset></main>`,
		`<div id="list"><a href="/x" id="x">x</a></div><button type="button" id="b" hx-get="/l" hx-target="#list">Go</button>`,
		`<dialog aria-labelledby="h"><h2 id="h">Confirm</h2></dialog>`,
		`<script>if (a<b) {}</script><!-- <button></button> -->`,
	} {
		if err := Lint(ok); err != nil {
			t.Errorf("Lint(%s) = %v", ok, err)
		}
	}
}

// A state is drawn as the attribute that means it, so what is drawn and what a
// screen reader hears cannot differ (ui-kit.md §6.1; TC-09a).
func TestStatesAreAttributes(t *testing.T) {
	ex := examples(Verbatim)
	for name, want := range map[string]string{
		"button disabled":  `<button type="button" class="k-button" data-variant="primary" data-size="md" disabled>`,
		"button reason":    `<button type="button" id="send" class="k-button" data-variant="primary" data-size="md" aria-disabled="true" aria-describedby="send-reason"><span class="k-button-label">send</span></button><span class="k-reason" id="send-reason">busy</span>`,
		"button submit":    `aria-busy="true"`,
		"button toggle":    `aria-pressed="true"`,
		"button opens":     `aria-label="menu" aria-pressed="false" popovertarget="menu-1-pop"></button>`,
		"button link":      `<a id="go" class="k-button" data-variant="ghost" data-size="md" aria-current="page" href="/sessions/s1">`,
		"field help error": `<input class="k-input" type="email" id="n" name="n" value="" aria-describedby="n-help n-error" aria-invalid="true" required>`,
		"list":             `<a id="l-1-link" href="/sessions/1" aria-current="page">one</a>`,
		"list empty":       `<p class="k-list-empty" id="e">none</p>`,
		"notice":           `role="status" aria-labelledby="n1-title"`,
		"notice error":     `role="alert"`,
		"badge tone":       `<span class="k-badge" data-tone="warning">live</span>`,
	} {
		var w bytes.Buffer
		if err := render(&w, en, ex[name]); err != nil || !strings.Contains(w.String(), want) {
			t.Errorf("%s: %v\n%s\nlacks %s", name, err, w.String(), want)
		}
	}
}

// A disabled opener stays focusable and described by its reason but opens
// nothing: native activation of a popovertarget would ignore aria-disabled.
func TestDisabledOpenerOpensNothing(t *testing.T) {
	var w bytes.Buffer
	if err := render(&w, en, examples(Verbatim)["button opens off"]); err != nil {
		t.Fatal(err)
	}
	got := w.String()
	if strings.Contains(got, "popovertarget") || !strings.Contains(got, `aria-disabled="true" aria-describedby="menu-2-reason"`) {
		t.Fatalf("disabled opener: %s", got)
	}
	if err := Lint(got); err != nil {
		t.Fatal(err)
	}
}

// Whitespace names nothing, but whitespace is still data: Data draws it as is.
func TestWhitespaceIsDataNotAName(t *testing.T) {
	var w bytes.Buffer
	if err := render(&w, en, Data{Value: " \t "}); err != nil || w.String() != " \t " {
		t.Fatalf("whitespace data: %v, %q", err, w.String())
	}
	if err := render(&w, en, Verbatim("  ")); err != nil {
		t.Fatalf("whitespace text: %v", err)
	}
}

// Ids are unique per page: two partials writing one id fail the page's lint.
func TestIDsUniquePerPage(t *testing.T) {
	b := Button{ID: "save", Label: Msg(msg.KitCopy), Action: Action{Submit: true}}
	one, err := Views.Button.HTML(en, b)
	if err != nil {
		t.Fatal(err)
	}
	page := ui.Join(one, one).String()
	if err := Lint(page); err == nil || !strings.Contains(err.Error(), `id "save" is used twice`) {
		t.Fatalf("Lint over two buttons with one id: %v", err)
	}
	f := Field{ID: "q", Name: "q", Label: Msg(msg.KitCopy), Help: Verbatim("h")}
	if err := (List{ID: "q-help", Label: Verbatim("x"), Items: []Item{{ID: "q-help", Text: Verbatim("x")}}}).Validate(); err == nil {
		t.Error("a list writing one id twice was accepted")
	}
	fh, err := Views.Field.HTML(en, f)
	if err != nil {
		t.Fatal(err)
	}
	if err := Lint(ui.Join(fh, one).String()); err != nil {
		t.Errorf("field and button: %v", err)
	}
}
