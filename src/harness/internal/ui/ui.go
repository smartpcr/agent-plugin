// Package ui is area C1's root contract (architecture.md §3.3 C67, §3.4 rules 2
// and 6): the types the host needs before the UI exists.
//
// It is a leaf toward the host: it imports no internal/host package and no
// internal/ui/<feature> package, so host/web and host/stream can depend on it.
// Outside this package nothing builds a SafeHTML from text: a registered view
// (Register) renders one, Join concatenates them, and FromSanitizer, called by
// Stage 4.1's one sanitizer, wraps sanitized markup. Archtest rule 2 refuses any
// html/template.HTML conversion elsewhere.
package ui

import (
	"errors"
	"html/template"
	"io"
)

// SafeHTML is HTML that may be written to a response as it is. It has no public
// constructor from a string (rule 2): only a registered view and FromSanitizer
// produce one. The zero value is the empty fragment.
type SafeHTML struct{ s string }

// trusted is the constructor seam: the one way to make a SafeHTML from text. Its
// callers are this package's view rendering, Join and FromSanitizer.
func trusted(s string) SafeHTML { return SafeHTML{s: s} }

// String is the HTML text.
func (h SafeHTML) String() string { return h.s }

// HTML is the text for an html/template data value, inside this package's views.
func (h SafeHTML) HTML() template.HTML { return template.HTML(h.s) }

// IsZero reports whether h is the empty fragment.
func (h SafeHTML) IsZero() bool { return h.s == "" }

// Principal is who a request acts as, as a view sees it. It has the fields of
// host/access's Principal, which host/web converts into it; this package cannot
// import host/access.
type Principal struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
}

// Req is what a view may know about the request it renders for (architecture.md
// §4.5), resolved on the host (DH-ADR-GOUISTACK-8). host/web builds one per
// request; the shell environment (Stage 3.2) fills language, zone and theme.
type Req struct {
	// Lang is one of Offered: a mandatory baseline ("en", "zh") or a further
	// language of the catalogue.
	Lang string
	// Dir is "ltr" or "rtl".
	Dir string
	// Zone is an IANA time zone name.
	Zone string
	// Theme is "light", "dark" or "system".
	Theme     string
	Principal Principal
	// Tab is the browser tab's id, from the tab header or the tab= query.
	Tab      string
	Platform string
	// Partial is true for an htmx request: the fragment alone, no page layout.
	Partial bool
	// Side is the side tab the URL selects (?side=<tab>, ui-sidebar-workspace.md), the key the shell's keyed
	// aside draws; "" names none.
	Side string
	// Side2 is the side tab the URL selects in the second pane (?side2=<tab>).
	Side2 string
	// FormToken is the peer's form token, which a state-changing form carries as
	// its _token field.
	FormToken string
}

// The defaults of an unresolved Req.
const (
	DefaultLang  = "en"
	DefaultDir   = "ltr"
	DefaultZone  = "UTC"
	DefaultTheme = "system"
)

// ErrNoView is the error of rendering a View no registration made.
var ErrNoView = errors.New("ui: the view is not registered")

// View is a registered view of data type T (architecture.md §4.5): Register makes
// one. Its zero value renders nothing and fails with ErrNoView.
type View[T any] struct {
	name   string
	render func(Req, T) (SafeHTML, error)
}

// Name is the view's registered name; empty for the zero View.
func (v View[T]) Name() string { return v.name }

// HTML draws data for env into a buffer: on error no fragment is returned, so a
// failed view writes nothing (DH-LIB-GOUISTACK-R13).
func (v View[T]) HTML(env Req, data T) (SafeHTML, error) {
	if v.render == nil {
		return SafeHTML{}, ErrNoView
	}
	return v.render(env, data)
}

// Render draws data for env and writes it to w only once the whole view has
// rendered: a view that fails halfway writes nothing.
func (v View[T]) Render(w io.Writer, env Req, data T) error {
	h, err := v.HTML(env, data)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, h.s)
	return err
}

// BasePolicy is the page Content-Security-Policy of DH-ADR-GOUISTACK-3: no inline
// script, no evaluation, no inline style, no nonce. host/web is its only writer
// (rule 3); it adds one script-src hash per registered import map (Stage 3.4).
const BasePolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; " +
	"font-src 'self'; connect-src 'self'; frame-src 'self'; manifest-src 'self'; " +
	"form-action 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'"
