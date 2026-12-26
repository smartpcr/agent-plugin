package msg

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Language is one language a Catalog offers: its tag (a primary language
// subtag), its name written in itself, and its writing direction.
type Language struct {
	Tag  string
	Name string
	Dir  string // "ltr" or "rtl"
}

// Builtin are the languages the compiled-in catalogue knows, in the order
// Languages lists them: the two baselines of ui.Langs, then upstream's six
// further languages (DH-D-UICORE-10).
var Builtin = []Language{
	{Tag: "en", Name: "English", Dir: "ltr"},
	{Tag: "zh", Name: "中文", Dir: "ltr"},
	{Tag: "ja", Name: "日本語", Dir: "ltr"},
	{Tag: "ko", Name: "한국어", Dir: "ltr"},
	{Tag: "fr", Name: "Français", Dir: "ltr"},
	{Tag: "de", Name: "Deutsch", Dir: "ltr"},
	{Tag: "es", Name: "Español", Dir: "ltr"},
	{Tag: "pt", Name: "Português", Dir: "ltr"},
}

// Catalog is the text of each registered language by key (C237). English and
// Chinese, the languages of ui.Langs, are mandatory: they hold the same keys in
// every namespace, and any other language may hold only keys they hold, with
// the English format verbs. A key a language lacks falls back to English.
type Catalog struct {
	mu     sync.RWMutex
	langs  []Language
	tables map[string]map[Key]string
}

// NewCatalog is an empty catalogue.
func NewCatalog() *Catalog { return &Catalog{tables: map[string]map[Key]string{}} }

// Namespace is the namespace of k: the text before its first dot.
func Namespace(k Key) string {
	ns, _, _ := strings.Cut(string(k), ".")
	return ns
}

// Register adds lang with its text. The baselines (en, zh) must hold the same
// keys; any other language is registered after both and may hold only keys of
// the baselines, each with the English format verbs. Every text is non-empty.
// A refusal names the language, the namespace and the key.
func (c *Catalog) Register(lang Language, text map[Key]string) error {
	if !validTag(lang.Tag) {
		return fmt.Errorf("msg: language tag %q is not a primary language subtag", lang.Tag)
	}
	if lang.Name == "" {
		return fmt.Errorf("msg: %s: the language has no name", lang.Tag)
	}
	if lang.Dir != "ltr" && lang.Dir != "rtl" {
		return fmt.Errorf("msg: %s: direction %q is neither ltr nor rtl", lang.Tag, lang.Dir)
	}
	for _, k := range sortedKeys(text) {
		if strings.TrimSpace(text[k]) == "" {
			return fmt.Errorf("msg: %s: namespace %s: key %q has no text", lang.Tag, Namespace(k), k)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, dup := c.tables[lang.Tag]; dup {
		return fmt.Errorf("msg: %s: the language is registered twice", lang.Tag)
	}
	if slices.Contains(ui.Langs, lang.Tag) {
		for _, other := range ui.Langs {
			if base, ok := c.tables[other]; ok && other != lang.Tag {
				if err := sameKeys(other, base, lang.Tag, text); err != nil {
					return err
				}
			}
		}
		for _, l := range c.langs {
			if !slices.Contains(ui.Langs, l.Tag) {
				return fmt.Errorf("msg: %s: register the baselines %v before %s", lang.Tag, ui.Langs, l.Tag)
			}
		}
	} else {
		for _, base := range ui.Langs {
			if _, ok := c.tables[base]; !ok {
				return fmt.Errorf("msg: %s: register the baselines %v first; %s is missing", lang.Tag, ui.Langs, base)
			}
		}
		en := c.tables[ui.DefaultLang]
		for _, k := range sortedKeys(text) {
			want, ok := en[k]
			if !ok {
				return fmt.Errorf("msg: %s: namespace %s: key %q is not in the mandatory baselines", lang.Tag, Namespace(k), k)
			}
			if verbs(want) != verbs(text[k]) {
				return fmt.Errorf("msg: %s: namespace %s: key %q has verbs %q, English has %q", lang.Tag, Namespace(k), k, verbs(text[k]), verbs(want))
			}
		}
	}
	c.langs = append(c.langs, lang)
	c.tables[lang.Tag] = maps.Clone(text)
	return nil
}

// sameKeys fails when the baselines a and b differ in a key or its format verbs.
func sameKeys(aTag string, a map[Key]string, bTag string, b map[Key]string) error {
	for _, pair := range [][2]string{{aTag, bTag}, {bTag, aTag}} {
		from, to := a, b
		if pair[0] == bTag {
			from, to = b, a
		}
		for _, k := range sortedKeys(from) {
			if _, ok := to[k]; !ok {
				return fmt.Errorf("msg: %s: namespace %s: mandatory key %q is missing (%s holds it)", pair[1], Namespace(k), k, pair[0])
			}
		}
	}
	for _, k := range sortedKeys(a) {
		if verbs(a[k]) != verbs(b[k]) {
			return fmt.Errorf("msg: namespace %s: key %q: %s has verbs %q, %s has %q", Namespace(k), k, aTag, verbs(a[k]), bTag, verbs(b[k]))
		}
	}
	return nil
}

// validTag reports whether tag is a lower-case primary language subtag.
func validTag(tag string) bool {
	if len(tag) < 2 || len(tag) > 3 {
		return false
	}
	for _, r := range tag {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

// sortedKeys are the keys of t in byte order.
func sortedKeys(t map[Key]string) []Key { return slices.Sorted(maps.Keys(t)) }

// verbs is the complete format directives of s, in order and separated by
// spaces: flags, argument index, width, precision and verb, so "%02d" and
// "%02s" or "%[1]d" and "%[2]d" differ. "%%" is literal text and no directive; a
// percent sign that ends s is kept as the directive "%!".
func verbs(s string) string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			continue
		}
		j := i + 1
		for j < len(s) && strings.IndexByte("+-# 0", s[j]) >= 0 {
			j++
		}
		// An index, a width or a precision, each possibly an indexed or starred
		// argument, in any order fmt accepts.
	scan:
		for j < len(s) {
			switch c := s[j]; {
			case c == '[':
				end := strings.IndexByte(s[j:], ']')
				if end < 0 {
					j = len(s)
					break scan
				}
				j += end + 1
			case c == '*' || c == '.' || (c >= '0' && c <= '9'):
				j++
			default:
				break scan
			}
		}
		if j >= len(s) {
			out = append(out, s[i:]+"!")
			break
		}
		if s[j] != '%' || j > i+1 {
			out = append(out, s[i:j+1])
		}
		i = j
	}
	return strings.Join(out, " ")
}

// Languages are the registered languages in registration order.
func (c *Catalog) Languages() []Language {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return slices.Clone(c.langs)
}

// Tags are the tags of the registered languages in registration order.
func (c *Catalog) Tags() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, len(c.langs))
	for i, l := range c.langs {
		out[i] = l.Tag
	}
	return out
}

// Lookup is k's non-empty text in lang itself, without a fallback.
func (c *Catalog) Lookup(lang string, k Key) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.tables[lang][k]
	return s, ok && s != ""
}

// Text is k's text in lang, else in English, else k itself, formatted with args
// when there are any.
func (c *Catalog) Text(lang string, k Key, args ...any) string {
	text, ok := c.Lookup(lang, k)
	if !ok {
		if text, ok = c.Lookup(ui.DefaultLang, k); !ok {
			text = string(k)
		}
	}
	if len(args) > 0 {
		return fmt.Sprintf(text, args...)
	}
	return text
}

// Table is a copy of lang's text; nil for a language that is not registered.
func (c *Catalog) Table(lang string) map[Key]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return maps.Clone(c.tables[lang])
}

// Match is the registered language the first resolvable preference names, else
// English. Each preference is a stored choice or an Accept-Language value: its
// ranges are tried by weight (the first listed wins a tie) and matched by
// primary subtag, so "pt-BR" is pt and "zh-TW" is zh; "*" is English and a
// range weighted 0 is refused.
func (c *Catalog) Match(prefs ...string) string {
	tags := c.Tags()
	for _, p := range prefs {
		if l, ok := MatchAmong(tags, p); ok {
			return l
		}
	}
	return ui.DefaultLang
}

// MatchAmong is the language of tags that the Accept-Language value header
// prefers, by the rules of Catalog.Match; false when it names none of them.
func MatchAmong(tags []string, header string) (string, bool) {
	best, bestQ := "", 0.0
	for _, part := range strings.Split(header, ",") {
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		q := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				continue
			}
			q = f
		}
		if q <= bestQ {
			continue
		}
		primary, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
		if primary == "*" {
			primary = ui.DefaultLang
		}
		if slices.Contains(tags, primary) {
			best, bestQ = primary, q
		}
	}
	return best, best != ""
}

// Load reads each catalogue/<lang>.json of fsys and registers it in the order of
// Builtin, so the baselines come first. Both baselines of ui.Langs must be
// present; a file whose language Builtin does not name is refused.
func Load(fsys fs.FS) (*Catalog, error) {
	raw, err := loadFS(fsys)
	if err != nil {
		return nil, err
	}
	for _, base := range ui.Langs {
		if _, ok := raw[base]; !ok {
			return nil, fmt.Errorf("msg: catalogue %s.json is missing: %v are mandatory in every namespace", base, ui.Langs)
		}
	}
	c := NewCatalog()
	for _, l := range Builtin {
		t, ok := raw[l.Tag]
		if !ok {
			continue
		}
		if err := c.Register(l, t); err != nil {
			return nil, err
		}
		delete(raw, l.Tag)
	}
	if len(raw) > 0 {
		tag := slices.Min(slices.Collect(maps.Keys(raw)))
		return nil, fmt.Errorf("msg: catalogue %s.json: %q is not a built-in language", tag, tag)
	}
	return c, nil
}

//go:embed catalogue/*.json
var files embed.FS

// def is the compiled-in catalogue; a broken one stops the program at start.
var def = func() *Catalog {
	c, err := Load(files)
	if err != nil {
		panic(err.Error())
	}
	return c
}()

// Default is the compiled-in catalogue.
func Default() *Catalog { return def }

// loadFS reads each catalogue/<lang>.json of fsys.
func loadFS(fsys fs.FS) (map[string]map[Key]string, error) {
	entries, err := fs.ReadDir(fsys, "catalogue")
	if err != nil {
		return nil, fmt.Errorf("msg: %w", err)
	}
	out := map[string]map[Key]string{}
	for _, e := range entries {
		b, err := fs.ReadFile(fsys, path.Join("catalogue", e.Name()))
		if err != nil {
			return nil, fmt.Errorf("msg: %w", err)
		}
		t := map[Key]string{}
		if err := json.Unmarshal(b, &t); err != nil {
			return nil, fmt.Errorf("msg: catalogue %s: %w", e.Name(), err)
		}
		out[strings.TrimSuffix(e.Name(), ".json")] = t
	}
	return out, nil
}

func init() {
	ui.SetCatalogue(lookup)
	ui.SetLanguages(def.Tags, func(lang string) string {
		for _, l := range def.Languages() {
			if l.Tag == lang {
				return l.Dir
			}
		}
		return ui.DefaultDir
	})
}

// lookup is key's non-empty text in lang.
func lookup(lang string, key Key) (string, bool) { return def.Lookup(lang, key) }

// Has reports whether key has non-empty text in every language of ui.Langs: a
// kit partial's label key must (DH-D-UIKIT-1).
func Has(key Key) bool {
	for _, lang := range ui.Langs {
		if _, ok := lookup(lang, key); !ok {
			return false
		}
	}
	return true
}

// Table is a copy of the catalogue of lang; nil for a language it lacks.
func Table(lang string) map[Key]string { return def.Table(lang) }

// T is key's text in req.Lang, else English, formatted with args.
func T(req ui.Req, key Key, args ...any) string { return req.T(key, args...) }
