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

// Langs are the languages a Req may carry; the first is the fallback.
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

// DirOf is the writing direction of lang. Both catalogue languages are "ltr";
// a right-to-left language added to Langs answers "rtl" here.
func DirOf(string) string { return DefaultDir }
