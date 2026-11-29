package theme_test

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// rule is one parsed CSS item: an at-rule statement ("@layer a, b;"), or a
// block with its prelude, declarations and nested rules.
type rule struct {
	prelude   string
	statement bool
	decls     []decl
	rules     []*rule
}

type decl struct{ prop, value string }

// parseCSS reads the stylesheet's structure: comments dropped, strings and
// parentheses kept whole, every block closed. It is the layer test's parser, not
// a general one: it refuses what the stylesheet must not hold (an unclosed
// block or comment, a stray "}").
func parseCSS(src string) ([]*rule, error) {
	p := &cssParser{src: src}
	if err := p.stripComments(); err != nil {
		return nil, err
	}
	rules, decls, err := p.items(true)
	if err != nil {
		return nil, err
	}
	if len(decls) > 0 {
		return nil, fmt.Errorf("css: a declaration %q outside any rule", decls[0].prop)
	}
	return rules, nil
}

type cssParser struct {
	src string
	pos int
}

func (p *cssParser) stripComments() error {
	var b strings.Builder
	for s := p.src; s != ""; {
		i := strings.Index(s, "/*")
		if i < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:i])
		j := strings.Index(s[i+2:], "*/")
		if j < 0 {
			return fmt.Errorf("css: an unclosed comment")
		}
		b.WriteByte(' ')
		s = s[i+2+j+2:]
	}
	p.src = b.String()
	return nil
}

// until reads to the next ';', '{' or '}' outside strings and parentheses and
// returns the text before it and the stop byte (0 at the end).
func (p *cssParser) until() (string, byte, error) {
	start, depth := p.pos, 0
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == '"' || c == '\'':
			end := strings.IndexByte(p.src[p.pos+1:], c)
			if end < 0 {
				return "", 0, fmt.Errorf("css: an unclosed string")
			}
			p.pos += end + 2
			continue
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && (c == ';' || c == '{' || c == '}'):
			text := strings.TrimSpace(p.src[start:p.pos])
			p.pos++
			return text, c, nil
		}
		p.pos++
	}
	return strings.TrimSpace(p.src[start:]), 0, nil
}

// items reads rules and declarations until the end (top) or the closing '}'.
func (p *cssParser) items(top bool) ([]*rule, []decl, error) {
	var rules []*rule
	var decls []decl
	for {
		text, stop, err := p.until()
		if err != nil {
			return nil, nil, err
		}
		switch stop {
		case 0:
			if !top {
				return nil, nil, fmt.Errorf("css: an unclosed block")
			}
			if text != "" {
				return nil, nil, fmt.Errorf("css: trailing text %q", text)
			}
			return rules, decls, nil
		case '{':
			inner, innerDecls, err := p.items(false)
			if err != nil {
				return nil, nil, err
			}
			rules = append(rules, &rule{prelude: squash(text), decls: innerDecls, rules: inner})
		case ';', '}':
			if text != "" {
				if strings.HasPrefix(text, "@") {
					rules = append(rules, &rule{prelude: squash(text), statement: true})
				} else {
					prop, value, ok := strings.Cut(text, ":")
					if !ok {
						return nil, nil, fmt.Errorf("css: %q is not a declaration", text)
					}
					decls = append(decls, decl{prop: strings.TrimSpace(prop), value: squash(value)})
				}
			}
			if stop == '}' {
				if top {
					return nil, nil, fmt.Errorf("css: a stray }")
				}
				return rules, decls, nil
			}
		}
	}
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// String is r's declarations, one per line, for a containment check.
func (r *rule) String() string {
	var b strings.Builder
	walk(r, func(prelude string, d decl) { fmt.Fprintf(&b, "%s { %s: %s }\n", prelude, d.prop, d.value) })
	return b.String()
}

// walk calls fn with every declaration under r and the prelude of its rule.
func walk(r *rule, fn func(prelude string, d decl)) {
	walkIn(r, nil, func(outer []string, d decl) { fn(outer[len(outer)-1], d) })
}

// walkIn calls fn with every declaration under r and the preludes of the rules
// around it, outermost first.
func walkIn(r *rule, outer []string, fn func(outer []string, d decl)) {
	outer = append(slices.Clip(outer), r.prelude)
	for _, d := range r.decls {
		fn(outer, d)
	}
	for _, c := range r.rules {
		walkIn(c, outer, fn)
	}
}

func stylesheet(t *testing.T) (string, map[string]*rule) {
	t.Helper()
	b, err := fs.ReadFile(assets.Files(), assets.Style)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := parseCSS(string(b))
	if err != nil {
		t.Fatal(err)
	}
	layers := map[string]*rule{}
	for _, r := range rules {
		if name, ok := strings.CutPrefix(r.prelude, "@layer "); ok && !r.statement {
			layers[name] = r
		}
	}
	return string(b), layers
}

// colourLiteral matches a colour written as a value: a hex colour, a colour
// function, or a named colour.
var colourLiteral = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(|` +
	`\b(white|black|red|green|blue|yellow|orange|purple|pink|gray|grey|silver|maroon|navy|teal|olive|lime|aqua|fuchsia|cyan|magenta)\b`)

// varRef is a token read, dropped before a value is searched for a colour
// literal so a token's own name ("--ui-static-white") is not one.
var varRef = regexp.MustCompile(`var\(--[a-z0-9-]+`)

func literal(v string) bool { return colourLiteral.MatchString(varRef.ReplaceAllString(v, "var(")) }

// colourProps are the properties whose whole value is one colour.
var colourProps = regexp.MustCompile(`^(color|background|background-color|fill|stroke|[a-z-]+-color)$`)

var tokenRead = regexp.MustCompile(`var\((--[a-z0-9-]+)`)

// tokenValue matches a value built only of tokens and colour keywords.
var tokenValue = regexp.MustCompile(`^(var\(--ui-[a-z0-9-]+(, ?var\(--ui-[a-z0-9-]+\))?\)|currentColor|transparent|inherit|none)$`)

// The embedded stylesheet declares exactly the six layers, in order, first;
// each layer is one block; only the tokens layer writes a colour, every alias
// there is a light-dark() pair, every colour the kit paints is a token, every
// token read is defined; hover is only under (hover: hover) and motion only
// under prefers-reduced-motion: no-preference; it imports nothing and names no
// other origin; and the file equals ui/theme/testdata/style.golden (TC-08g).
// Contrast is TestStylesheetContrast (DH-T-UIKIT-6). DH-T-UIKIT-5 is proven in
// part: no fixture per rule for the radius, shadow and prefix rules.
//
//dsh:test DH-T-UIKIT-5, DH-T-UIKIT-7
func TestStylesheetLayersAndTokens(t *testing.T) {
	src, layers := stylesheet(t)
	for _, banned := range []string{"@import", "url(", "//"} {
		if strings.Contains(src, banned) {
			t.Errorf("the stylesheet holds %q: it loads nothing and names no other origin", banned)
		}
	}
	if n := strings.Count(src, "!important"); n != 1 || !strings.Contains(layers["reset"].String(), "!important") {
		t.Errorf("the stylesheet has %d !important, want only the reset's [hidden]", n)
	}
	for name, l := range layers {
		walkIn(l, nil, func(outer []string, d decl) {
			in := strings.Join(outer, " ")
			sel := outer[len(outer)-1]
			if strings.Contains(sel, ":hover") && !strings.Contains(in, "@media (hover: hover)") {
				t.Errorf("%s: %s styles hover outside @media (hover: hover)", name, sel)
			}
			if (strings.HasPrefix(d.prop, "transition") || strings.HasPrefix(d.prop, "animation")) && !strings.Contains(in, "@media (prefers-reduced-motion: no-preference)") {
				t.Errorf("%s: %s { %s } moves outside prefers-reduced-motion: no-preference", name, sel, d.prop)
			}
		})
	}
	rules, err := parseCSS(src)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"reset", "tokens", "base", "kit", "feature", "user"}
	if len(rules) == 0 || !rules[0].statement || rules[0].prelude != "@layer "+strings.Join(want, ", ") {
		t.Fatalf("the first rule is %+v, want the statement @layer %s", rules[0], strings.Join(want, ", "))
	}
	var order []string
	for _, r := range rules[1:] {
		name, ok := strings.CutPrefix(r.prelude, "@layer ")
		if !ok || r.statement {
			t.Errorf("top-level rule %q is outside a layer", r.prelude)
			continue
		}
		order = append(order, name)
	}
	if !slices.Equal(order, want) {
		t.Errorf("the layer blocks are %q, want each of %q once in order", order, want)
	}

	defined := map[string]bool{}
	for _, l := range layers {
		walk(l, func(_ string, d decl) {
			if strings.HasPrefix(d.prop, "--") {
				defined[d.prop] = true
			}
		})
	}
	for name, l := range layers {
		walk(l, func(prelude string, d decl) {
			if name != "tokens" && literal(d.value) {
				t.Errorf("%s: %s { %s: %s } writes a colour outside the tokens layer", name, prelude, d.prop, d.value)
			}
			if name == "tokens" && strings.HasPrefix(d.prop, "--ui-") && !strings.HasPrefix(d.prop, "--ui-static-") && literal(d.value) {
				t.Errorf("tokens: alias %s = %s is a literal; an alias is light-dark() of static tokens", d.prop, d.value)
			}
			if name == "kit" && colourProps.MatchString(d.prop) {
				if !tokenValue.MatchString(d.value) {
					t.Errorf("kit: %s { %s: %s } paints a colour that is not a token", prelude, d.prop, d.value)
				}
			}
			for _, m := range tokenRead.FindAllStringSubmatch(d.value, -1) {
				if !defined[m[1]] {
					t.Errorf("%s: %s { %s: %s } reads %s, which no rule defines", name, prelude, d.prop, d.value, m[1])
				}
			}
		})
	}
	tokens := layers["tokens"]
	aliases := 0
	walk(tokens, func(prelude string, d decl) {
		for _, scale := range []string{"--ui-bg-", "--ui-label-", "--ui-border-", "--ui-state-"} {
			if strings.HasPrefix(d.prop, scale) {
				aliases++
				if !regexp.MustCompile(`^light-dark\(var\(--ui-static-[a-z0-9-]+\), var\(--ui-static-[a-z0-9-]+\)\)$`).MatchString(d.value) {
					t.Errorf("tokens: %s = %s, want light-dark() of two static tokens", d.prop, d.value)
				}
			}
		}
	})
	for _, scale := range []string{"--ui-space-1", "--ui-space-9", "--ui-radius-xs", "--ui-text-base", "--ui-text-2xl", "--ui-motion-fast", "--ui-font-body"} {
		if !defined[scale] {
			t.Errorf("the tokens layer has no %s", scale)
		}
	}
	if aliases < 12 {
		t.Errorf("the tokens layer has %d colour aliases, want the bg, label, border and state scales", aliases)
	}
	golden.Assert(t, "style", src)
}

// The user layer has a rule for every text size and font the menu offers, so
// each choice changes the page.
func TestUserLayerCoversEveryChoice(t *testing.T) {
	_, layers := stylesheet(t)
	user := map[string]string{}
	walk(layers["user"], func(prelude string, d decl) { user[prelude] = d.prop + ": " + d.value })
	for _, s := range theme.TextSizes() {
		sel := fmt.Sprintf(`:root[data-text-size="%d"]`, s)
		if got, want := user[sel], fmt.Sprintf("--ui-text-base: %dpx", s); got != want {
			t.Errorf("user layer %s = %q, want %q", sel, got, want)
		}
	}
	for _, f := range theme.Fonts {
		sel := fmt.Sprintf(`:root[data-font="%s"]`, f)
		if got, want := user[sel], fmt.Sprintf("--ui-font-body: var(--ui-font-%s)", f); got != want {
			t.Errorf("user layer %s = %q, want %q", sel, got, want)
		}
	}
	if len(user) != len(theme.TextSizes())+len(theme.Fonts) {
		t.Errorf("the user layer has %d rules, want one per size and font", len(user))
	}
}

// The parser refuses the shapes that would hide a layer from the test.
func TestParseCSSRefusesBrokenInput(t *testing.T) {
	for _, src := range []string{"@layer a { x { color: red; }", "a { b: c; } }", "/* open", `a { content: "x }`, "color: red;"} {
		if _, err := parseCSS(src); err == nil {
			t.Errorf("parseCSS(%q) succeeded", src)
		}
	}
}
