package theme_test

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// rgb is a colour's channels, 0 to 255.
type rgb [3]float64

// luminance is the WCAG 2 relative luminance of c.
func (c rgb) luminance() float64 {
	var l [3]float64
	for i, v := range c {
		v /= 255
		if v <= 0.04045 {
			l[i] = v / 12.92
		} else {
			l[i] = math.Pow((v+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*l[0] + 0.7152*l[1] + 0.0722*l[2]
}

// ratio is the WCAG 2 contrast ratio of a and b.
func ratio(a, b rgb) float64 {
	x, y := a.luminance(), b.luminance()
	if x < y {
		x, y = y, x
	}
	return (x + 0.05) / (y + 0.05)
}

var schemes = [2]string{"light", "dark"}

// swatch is a token's value in the light and the dark scheme.
type swatch struct {
	name string
	c    [2]rgb
}

var (
	hexColour  = regexp.MustCompile(`^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$`)
	lightDark  = regexp.MustCompile(`^light-dark\(var\((--ui-[a-z0-9-]+)\), var\((--ui-[a-z0-9-]+)\)\)$`)
	tokenNames = regexp.MustCompile(`--ui-[a-z0-9-]+`)
)

// palette resolves every colour token of the tokens layer's :root to its light
// and dark value: a static hex is both, an alias is its light-dark() pair.
func palette(tokens *rule) map[string][2]rgb {
	out := map[string][2]rgb{}
	walk(tokens, func(prelude string, d decl) {
		if prelude != ":root" {
			return
		}
		if m := hexColour.FindStringSubmatch(d.value); m != nil {
			var c rgb
			for i := range 3 {
				n, _ := strconv.ParseUint(m[i+1], 16, 8)
				c[i] = float64(n)
			}
			out[d.prop] = [2]rgb{c, c}
		} else if m := lightDark.FindStringSubmatch(d.value); m != nil {
			l, lok := out[m[1]]
			k, dok := out[m[2]]
			if lok && dok {
				out[d.prop] = [2]rgb{l[0], k[1]}
			}
		}
	})
	return out
}

// notGroup is a :not(...) of a selector, which excludes rather than matches.
var notGroup = regexp.MustCompile(`:not\([^()]*\)`)

// disabledOnly reports whether every selector of a rule matches only a disabled
// control; :not(:disabled) matches enabled ones and is not an exemption.
func disabledOnly(prelude string) bool {
	for _, sel := range strings.Split(prelude, ",") {
		s := notGroup.ReplaceAllString(sel, "")
		if !strings.Contains(s, ":disabled") && !strings.Contains(s, `[aria-disabled="true"]`) {
			return false
		}
	}
	return true
}

// contrast is the computed contrast check over layers: in both schemes,
//   - a rule that paints a background also states its text colour, and that
//     text reaches 4.5:1 on that background;
//   - text a rule writes over an inherited surface reaches 4.5:1 on both page
//     surfaces (--ui-bg-primary and --ui-bg-secondary);
//   - a fill other than a --ui-bg-* surface, and each border and outline
//     (control boundaries; --ui-border-light is the divider token) reach 3:1
//     on both page surfaces.
//
// Disabled controls are exempt (WCAG 1.4.3 and 1.4.11 exempt inactive
// components). A token set outside :root (--ui-tone) stands for every value
// assigned to it, and a var() fallback is one more candidate.
func contrast(layers map[string]*rule) []string {
	pal := palette(layers["tokens"])
	assigned := map[string][]string{}
	for name, l := range layers {
		if name == "tokens" {
			continue
		}
		walk(l, func(_ string, d decl) {
			if strings.HasPrefix(d.prop, "--ui-") {
				assigned[d.prop] = append(assigned[d.prop], d.value)
			}
		})
	}
	var swatches func(value string, seen map[string]bool) []swatch
	swatches = func(value string, seen map[string]bool) []swatch {
		var out []swatch
		for _, n := range tokenNames.FindAllString(value, -1) {
			if c, ok := pal[n]; ok {
				out = append(out, swatch{n, c})
			} else if !seen[n] {
				seen[n] = true
				for _, v := range assigned[n] {
					out = append(out, swatches(v, seen)...)
				}
			}
		}
		return out
	}
	surfaces := []swatch{{"--ui-bg-primary", pal["--ui-bg-primary"]}, {"--ui-bg-secondary", pal["--ui-bg-secondary"]}}
	var issues []string
	check := func(sel string, fg, bg swatch, min float64, what string) {
		for i, s := range schemes {
			if r := ratio(fg.c[i], bg.c[i]); r < min {
				issues = append(issues, fmt.Sprintf("%s: %s %s on %s is %.2f:1 in %s, want %.1f:1", sel, what, fg.name, bg.name, r, s, min))
			}
		}
	}
	var visit func(r *rule)
	visit = func(r *rule) {
		for _, c := range r.rules {
			visit(c)
		}
		if len(r.decls) == 0 || disabledOnly(r.prelude) {
			return
		}
		var fg, bg, edges []swatch
		hasFG := false
		for _, d := range r.decls {
			switch {
			case d.prop == "color":
				hasFG = true
				fg = swatches(d.value, map[string]bool{})
			case d.prop == "background" || d.prop == "background-color":
				bg = swatches(d.value, map[string]bool{})
			case strings.HasPrefix(d.prop, "border") || strings.HasPrefix(d.prop, "outline"):
				for _, s := range swatches(d.value, map[string]bool{}) {
					if s.name != "--ui-border-light" {
						edges = append(edges, s)
					}
				}
			}
		}
		if len(bg) > 0 && !hasFG {
			issues = append(issues, fmt.Sprintf("%s: paints a background %s without its text colour", r.prelude, bg[0].name))
		}
		on := bg
		if len(on) == 0 {
			on = surfaces
		}
		for _, f := range fg {
			for _, b := range on {
				check(r.prelude, f, b, 4.5, "text")
			}
		}
		for _, b := range bg {
			if !strings.HasPrefix(b.name, "--ui-bg-") {
				edges = append(edges, b)
			}
		}
		for _, e := range edges {
			for _, s := range surfaces {
				check(r.prelude, e, s, 3, "boundary")
			}
		}
	}
	for _, name := range []string{"base", "kit", "feature"} {
		if l := layers[name]; l != nil {
			visit(l)
		}
	}
	return issues
}

// Every text-on-surface pair the stylesheet draws reaches 4.5:1 and every
// control boundary 3:1, in light and in dark, computed from the token values.
//
//dsh:test DH-T-UIKIT-6
func TestStylesheetContrast(t *testing.T) {
	_, layers := stylesheet(t)
	if pal := palette(layers["tokens"]); len(pal) < 30 {
		t.Fatalf("resolved %d colour tokens, want every static and alias", len(pal))
	}
	for _, issue := range contrast(layers) {
		t.Error(issue)
	}
}

// The contrast check fails each shape of unreadable pair, one fixture per rule.
func TestContrastRefusesUnreadablePairs(t *testing.T) {
	const tokens = `@layer tokens { :root {
		--ui-static-white: #ffffff; --ui-static-black: #000000; --ui-static-pale: #d9d9e3; --ui-static-mid: #767676;
		--ui-bg-primary: light-dark(var(--ui-static-white), var(--ui-static-black));
		--ui-bg-secondary: light-dark(var(--ui-static-white), var(--ui-static-black));
		--ui-bg-tertiary: light-dark(var(--ui-static-pale), var(--ui-static-mid));
		--ui-label-primary: light-dark(var(--ui-static-black), var(--ui-static-white));
		--ui-label-inverse: light-dark(var(--ui-static-white), var(--ui-static-black));
		--ui-label-dim: light-dark(var(--ui-static-pale), var(--ui-static-white));
		--ui-border-light: light-dark(var(--ui-static-pale), var(--ui-static-pale));
		--ui-border-medium: light-dark(var(--ui-static-pale), var(--ui-static-mid));
		--ui-fill: light-dark(var(--ui-static-pale), var(--ui-static-white));
	} }`
	for name, c := range map[string]struct{ kit, want string }{
		"hover background without its text": {`.b { color: var(--ui-label-inverse); background: var(--ui-label-primary); } .b:hover { background: var(--ui-bg-tertiary); }`, "without its text colour"},
		"the danger hover shape":            {`.b[data-v="d"] { color: var(--ui-label-inverse); background: var(--ui-label-primary); } .b:not(:disabled):not([aria-disabled="true"]):hover { background: var(--ui-bg-tertiary); }`, ".b:not(:disabled):not([aria-disabled=\"true\"]):hover: paints a background"},
		"inverse text on a pale hover":      {`.b:hover { color: var(--ui-label-inverse); background: var(--ui-bg-tertiary); }`, "text --ui-label-inverse on --ui-bg-tertiary"},
		"dim text on the page":              {`.r { color: var(--ui-label-dim); }`, "text --ui-label-dim on --ui-bg-primary"},
		"faint input boundary":              {`.i { border: 1px solid var(--ui-border-medium); }`, "boundary --ui-border-medium"},
		"faint fill":                        {`.f { color: var(--ui-label-primary); background: var(--ui-fill); }`, "boundary --ui-fill"},
		"a tone the badge cannot read":      {`.k { color: var(--ui-tone, var(--ui-label-primary)); background: var(--ui-bg-primary); } [data-tone="x"] { --ui-tone: var(--ui-label-dim); }`, "text --ui-label-dim"},
	} {
		rules, err := parseCSS(tokens + "\n@layer kit {" + c.kit + "}")
		if err != nil {
			t.Fatal(name, err)
		}
		layers := map[string]*rule{}
		for _, r := range rules {
			layers[strings.TrimPrefix(r.prelude, "@layer ")] = r
		}
		if got := strings.Join(contrast(layers), "\n"); !strings.Contains(got, c.want) {
			t.Errorf("%s: the check reported %q, want %q", name, got, c.want)
		}
	}
	// The divider token and a disabled control are not held to a boundary.
	rules, _ := parseCSS(tokens + `@layer kit { .d { border: 1px solid var(--ui-border-light); } .b:disabled { color: var(--ui-label-dim); } }`)
	layers := map[string]*rule{}
	for _, r := range rules {
		layers[strings.TrimPrefix(r.prelude, "@layer ")] = r
	}
	if got := contrast(layers); len(got) != 0 {
		t.Errorf("dividers and disabled controls were held to contrast: %q", got)
	}
}
