package ui

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"slices"
	"sort"
	"sync"
)

// The view registry (C67, DH-D-UICORE-1): every View is registered once, under a
// name no other view holds, and renders an html/template, so its output is
// escaped by construction.
var registry = struct {
	sync.Mutex
	views map[string]*template.Template
}{views: map[string]*template.Template{}}

// helpers is the one function map every view template is parsed with; a view
// binds it to a request's language in that language's clone of its set.
func helpers(r Req) template.FuncMap {
	return template.FuncMap{
		// t is catalogue text for a key in the request's language.
		"t": func(key MsgKey, args ...any) string { return r.T(key, args...) },
	}
}

// Template is a new template set named name holding the helper map, for the
// templates a package registers views of.
func Template(name string) *template.Template { return template.New(name).Funcs(helpers(Req{})) }

// Register makes the view name over set's template of that name. set should come
// from Template and must never be executed itself: the view clones it once per
// language on first use. It is
// meant for package-level variables, so it panics on an empty name, a nil set or
// a name already registered; Check reports a name set does not define.
func Register[T any](name string, set *template.Template) View[T] {
	if name == "" || set == nil {
		panic("ui: Register needs a name and a template set")
	}
	registry.Lock()
	defer registry.Unlock()
	if _, ok := registry.views[name]; ok {
		panic(fmt.Sprintf("ui: view %q is registered twice", name))
	}
	registry.views[name] = set
	// The helpers depend only on the request's language, so each language gets
	// one clone, escaped on its first Execute and reused after that.
	var byLang sync.Map // language -> *template.Template
	return View[T]{name: name, render: func(env Req, data T) (SafeHTML, error) {
		lang := env.Lang
		if !slices.Contains(Langs, lang) {
			// T falls back to English for a language the catalogue lacks.
			lang = DefaultLang
		}
		var t *template.Template
		if v, ok := byLang.Load(lang); ok {
			t = v.(*template.Template)
		} else {
			c, err := set.Clone()
			if err != nil {
				return SafeHTML{}, fmt.Errorf("ui: view %q: %w", name, err)
			}
			v, _ := byLang.LoadOrStore(lang, c.Funcs(helpers(Req{Lang: lang})))
			t = v.(*template.Template)
		}
		if t = t.Lookup(name); t == nil {
			return SafeHTML{}, fmt.Errorf("ui: view %q: %w", name, ErrNoView)
		}
		var b bytes.Buffer
		if err := t.Execute(&b, data); err != nil {
			return SafeHTML{}, fmt.Errorf("ui: view %q: %w", name, err)
		}
		return trusted(b.String()), nil
	}}
}

// Check reports every registered view whose template set does not define its
// name; start-up runs it so a missing template fails before a request does.
func Check() error {
	registry.Lock()
	defer registry.Unlock()
	names := make([]string, 0, len(registry.views))
	for name := range registry.views {
		names = append(names, name)
	}
	sort.Strings(names)
	var errs []error
	for _, name := range names {
		if registry.views[name].Lookup(name) == nil {
			errs = append(errs, fmt.Errorf("ui: view %q has no template of that name", name))
		}
	}
	return errors.Join(errs...)
}

// Join is parts one after another; each is already safe, so their concatenation is.
func Join(parts ...SafeHTML) SafeHTML {
	var b bytes.Buffer
	for _, p := range parts {
		b.WriteString(p.s)
	}
	return trusted(b.String())
}

// fromSanitizer is the one constructor of SafeHTML from markup no view rendered.
// It wraps b in a container that carries hx-disable, so nothing inside can issue
// an htmx request. It stays unexported so no package outside ui can forge a
// SafeHTML from arbitrary bytes (rule 2); Stage 4.1 exposes it only to its
// sanitizer, together with an archtest check that resolves every call to it.
func fromSanitizer(b []byte) SafeHTML {
	return trusted(`<div class="sanitized" hx-disable>` + string(b) + `</div>`)
}

// Page is one document the shell lays out (architecture.md §4.5): its title, the
// route's fragment for #main, and the session it shows with the stream cursor
// the page was drawn at. A zero Session is a page that shows none.
type Page struct {
	Title   string
	Main    SafeHTML
	Session string
	Cursor  uint64
}
