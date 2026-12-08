package ui

import (
	"fmt"
	"sync/atomic"
)

// MsgKey names one message of the catalogue (C66). ui/msg declares every key as
// msg.Key, an alias of this type, so host packages that may not import ui/msg
// (rule 6) still name a message with the same type.
type MsgKey string

// Catalogue is the text of key in lang; false when the catalogue lacks it.
type Catalogue func(lang string, key MsgKey) (string, bool)

// Langs are the mandatory baseline languages, which hold every key; the first is
// the fallback. A Req may carry any language of Offered.
var Langs = []string{"en", "zh"}

var catalogue atomic.Pointer[Catalogue]

// SetCatalogue installs c, the one catalogue ui/msg compiles in; nil removes it.
// It is the seam through which the host, which may import no ui/<feature>
// package, renders catalogue text.
func SetCatalogue(c Catalogue) {
	if c == nil {
		catalogue.Store(nil)
		return
	}
	catalogue.Store(&c)
}

// T is key's text in r.Lang, else in English, else the key itself, formatted
// with args when there are any.
func (r Req) T(key MsgKey, args ...any) string {
	text := string(key)
	if c := catalogue.Load(); c != nil {
		if s, ok := (*c)(r.Lang, key); ok {
			text = s
		} else if s, ok := (*c)(DefaultLang, key); ok {
			text = s
		}
	}
	if len(args) > 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}

// DirOf is the writing direction of lang, as the installed catalogue states it
// (SetLanguages); DefaultDir without one.
func DirOf(lang string) string {
	if l := languages.Load(); l != nil && l.dir != nil {
		if d := l.dir(lang); d != "" {
			return d
		}
	}
	return DefaultDir
}

// langSeam is the catalogue's offered languages and their directions.
type langSeam struct {
	tags func() []string
	dir  func(lang string) string
}

var languages atomic.Pointer[langSeam]

// SetLanguages installs the languages the catalogue offers and the direction of
// each (C237); a nil tags removes them. ui/msg installs its catalogue's.
func SetLanguages(tags func() []string, dir func(lang string) string) {
	if tags == nil {
		languages.Store(nil)
		return
	}
	languages.Store(&langSeam{tags: tags, dir: dir})
}

// Offered are the languages a Req may carry: the installed catalogue's, else
// Langs. Langs, the mandatory baselines, are always among them.
func Offered() []string {
	if l := languages.Load(); l != nil {
		if tags := l.tags(); len(tags) > 0 {
			return tags
		}
	}
	return Langs
}
