package keys

import (
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Chord is one key with its modifiers in canonical form: the modifiers in the
// order Ctrl, Alt, Shift, Meta, then the key, joined by "+" ("Ctrl+Shift+K",
// "Enter"). The zero Chord is no binding.
type Chord string

// modifiers are the modifier names in canonical order, with the spellings each
// is read from (case-insensitive).
var modifiers = []struct {
	name    string
	aliases []string
}{
	{"Ctrl", []string{"ctrl", "control"}},
	{"Alt", []string{"alt", "option"}},
	{"Shift", []string{"shift"}},
	{"Meta", []string{"meta", "cmd", "command", "super"}},
}

// named are the keys other than a letter or a digit, by lower-case spelling.
var named = func() map[string]string {
	m := map[string]string{}
	for _, k := range []string{"Enter", "Escape", "Tab", "Space", "Backspace", "Delete", "Insert",
		"Home", "End", "PageUp", "PageDown", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight",
		"F1", "F2", "F3", "F4", "F5", "F6", "F7", "F8", "F9", "F10", "F11", "F12",
		"/", ".", ",", ";", "'", "[", "]", "\\", "-", "=", "`"} {
		m[strings.ToLower(k)] = k
	}
	m["esc"] = "Escape"
	m["return"] = "Enter"
	return m
}()

// reserved are the chords a page cannot take from the browser, or must leave to
// keyboard navigation (DH-ADR-UICORE-6; L:shortcuts.1): no command may default to
// or be bound to one.
var reserved = map[Chord]bool{
	"Tab": true, "Shift+Tab": true, "Ctrl+Tab": true, "Ctrl+Shift+Tab": true,
	"Ctrl+T": true, "Ctrl+N": true, "Ctrl+W": true, "Ctrl+Shift+T": true, "Ctrl+Shift+N": true, "Ctrl+Shift+W": true,
	"Meta+T": true, "Meta+N": true, "Meta+W": true, "Meta+Q": true, "Shift+Meta+T": true, "Shift+Meta+N": true,
	"Alt+F4": true,
}

// ParseChord reads s as a chord: "+"-separated modifiers (Ctrl, Alt, Shift,
// Meta and their usual spellings, each at most once) then one key (a letter, a
// digit, a named key or a punctuation key), case-insensitive. It returns the
// canonical form; anything else, and a chord the browser reserves, is
// ui/keys-invalid.
func ParseChord(s string) (Chord, error) {
	parts := strings.Split(strings.TrimSpace(s), "+")
	key, mods := parts[len(parts)-1], parts[:len(parts)-1]
	have := make([]bool, len(modifiers))
	for _, m := range mods {
		i := modifierIndex(strings.ToLower(strings.TrimSpace(m)))
		if i < 0 {
			return "", herr.Newf(ReasonInvalid, "chord %q: %q is not a modifier", s, m)
		}
		if have[i] {
			return "", herr.Newf(ReasonInvalid, "chord %q: %s is given twice", s, modifiers[i].name)
		}
		have[i] = true
	}
	k, ok := keyName(strings.TrimSpace(key))
	if !ok {
		return "", herr.Newf(ReasonInvalid, "chord %q: %q is not a key", s, key)
	}
	var b strings.Builder
	for i, m := range modifiers {
		if have[i] {
			b.WriteString(m.name)
			b.WriteByte('+')
		}
	}
	b.WriteString(k)
	c := Chord(b.String())
	if reserved[c] {
		return "", herr.Newf(ReasonInvalid, "chord %s is kept by the browser", c)
	}
	return c, nil
}

func modifierIndex(lower string) int {
	for i, m := range modifiers {
		for _, a := range m.aliases {
			if a == lower {
				return i
			}
		}
	}
	return -1
}

// keyName is the canonical name of one key: an upper-case letter, a digit, or a
// named key.
func keyName(k string) (string, bool) {
	if len(k) == 1 {
		c := k[0]
		switch {
		case c >= 'a' && c <= 'z':
			return string(c - 'a' + 'A'), true
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			return k, true
		}
	}
	n, ok := named[strings.ToLower(k)]
	return n, ok
}

// canonical reports whether c is a chord in its canonical form.
func (c Chord) canonical() bool {
	p, err := ParseChord(string(c))
	return err == nil && p == c
}
