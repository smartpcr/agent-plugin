package ui

import (
	"errors"
	"strings"
	"testing"
)

// The zero View fails without output; a view made through the seam renders into a
// SafeHTML, and a failing one returns no fragment.
func TestViewSeam(t *testing.T) {
	var zero View[int]
	if h, err := zero.Render(Req{}, 1); !errors.Is(err, ErrNoView) || !h.IsZero() {
		t.Fatalf("zero view: %q, %v", h, err)
	}
	ok := newView("test.ok", func(env Req, n int) (string, error) { return "<b>" + env.Lang + "</b>", nil })
	if h, err := ok.Render(Req{Lang: "zh"}, 1); err != nil || h.String() != "<b>zh</b>" || ok.Name() != "test.ok" {
		t.Fatalf("view: %q, %v", h, err)
	}
	bad := newView("test.bad", func(Req, int) (string, error) { return "<partial", errors.New("boom") })
	if h, err := bad.Render(Req{}, 1); err == nil || !h.IsZero() {
		t.Fatalf("failed view: %q, %v", h, err)
	}
	if string(trusted("<i>").HTML()) != "<i>" {
		t.Fatal("HTML lost the text")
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
