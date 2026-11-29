package kit

import (
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"
)

// Lint is the accessibility lint over a rendered page or fragment (DH-T-UIKIT-4,
// TC-09a): every interactive element is a native control with a role, an
// accessible name and a place in the focus order; every id is used once and
// every id an ARIA attribute, a label, a popovertarget, a data-confirm or an
// hx-target ("#<id>") names exists; no tabindex is positive;
// every focusable element inside a swap target (a shell landmark, an hx-target,
// an out-of-band swap) has an id for focus to return to;
// a dialog is labelled and an image has alt text. It reads the markup html/template
// and the kit write (quoted attributes, escaped text), not arbitrary HTML.
func Lint(markup string) error {
	nodes, err := parse(markup)
	if err != nil {
		return err
	}
	var errs []error
	fail := func(n *node, format string, args ...any) {
		errs = append(errs, fmt.Errorf("kit lint: %s: %s", n, fmt.Sprintf(format, args...)))
	}
	ids := map[string]*node{}
	for _, n := range nodes {
		id, ok := n.attrs["id"]
		if !ok {
			continue
		}
		if id == "" {
			fail(n, "empty id")
		} else if ids[id] != nil {
			fail(n, "id %q is used twice on the page", id)
		} else {
			ids[id] = n
		}
	}
	labels := map[string]*node{} // control id -> its <label for>
	for _, n := range nodes {
		if n.tag == "label" && n.attrs["for"] != "" {
			labels[n.attrs["for"]] = n
		}
	}
	targets := swapTargets(nodes)
	for _, n := range nodes {
		for _, attr := range []string{"aria-labelledby", "aria-describedby", "aria-controls", "for"} {
			v, ok := n.attrs[attr]
			if !ok || (attr == "for" && n.tag != "label") {
				continue
			}
			refs := strings.Fields(v)
			if len(refs) == 0 {
				fail(n, "%s names no id", attr)
			}
			for _, ref := range refs {
				if ids[ref] == nil {
					fail(n, "%s names id %q, which is not on the page", attr, ref)
				}
			}
		}
		// A dangling single-id reference fails silently in the browser: the
		// popover never opens, the confirm never shows, htmx drops the swap.
		for _, attr := range []string{"popovertarget", "data-confirm", "hx-target"} {
			ref, ok := n.attrs[attr]
			if !ok {
				continue
			}
			if attr == "hx-target" {
				// Only "#<id>" names an id; "this", "closest …" and the like
				// are relative selectors the kit does not write.
				if ref, ok = strings.CutPrefix(ref, "#"); !ok {
					continue
				}
			}
			if blank(ref) {
				fail(n, "%s names no id", attr)
			} else if ids[ref] == nil {
				fail(n, "%s names id %q, which is not on the page", attr, ref)
			}
		}
		tabindex, hasTabindex, err := n.tabindex()
		if err != nil {
			fail(n, "%v", err)
		}
		if n.tag == "img" {
			if _, ok := n.attrs["alt"]; !ok {
				fail(n, "image has no alt text")
			}
		}
		if n.tag == "dialog" || n.attrs["role"] == "dialog" || n.attrs["role"] == "alertdialog" {
			if blank(n.attrs["aria-label"]) && n.attrs["aria-labelledby"] == "" {
				fail(n, "dialog is not labelled")
			}
		}
		// A native control stays operable whatever role it claims, so its
		// interactivity is read from the element, never from the role override.
		native := n.nativeRole()
		explicit := n.attrs["role"]
		role := native
		if interactiveRoles[explicit] {
			role = explicit
		}
		if role == "" && hasTabindex && tabindex >= 0 {
			role = "focusable " + n.tag
		}
		if role == "" {
			continue
		}
		if native == "" {
			fail(n, "role %q is not on a native control", role)
		} else if explicit != "" && !interactiveRoles[explicit] {
			fail(n, "native %s has the non-interactive role %q", native, explicit)
		}
		if hasTabindex && tabindex < 0 {
			fail(n, "interactive element is taken out of the focus order (tabindex %d)", tabindex)
		}
		if !n.named(ids, labels) {
			fail(n, "%s has no accessible name", role)
		}
		if !n.disabled() && n.attrs["id"] == "" {
			if t := n.inside(targets); t != nil {
				fail(n, "focusable %s inside swap target %s has no id to restore focus to", role, t)
			}
		}
	}
	return errors.Join(errs...)
}

// landmarks are the shell's swap targets (C3's regions): a fragment swapped
// into one restores focus by id, so each focusable element in it has one.
var landmarks = map[string]bool{"notices": true, "nav": true, "header": true, "main": true,
	"aside": true, "dialogs": true}

// swapTargets are the elements a fragment may replace: the shell landmarks,
// every element an hx-target names by id, and every out-of-band swap.
func swapTargets(nodes []*node) map[*node]bool {
	named := map[string]bool{}
	for _, n := range nodes {
		if t, ok := strings.CutPrefix(n.attrs["hx-target"], "#"); ok {
			named[t] = true
		}
	}
	out := map[*node]bool{}
	for _, n := range nodes {
		_, oob := n.attrs["hx-swap-oob"]
		if id := n.attrs["id"]; oob || (id != "" && (landmarks[id] || named[id])) {
			out[n] = true
		}
	}
	return out
}

// disabled reports whether the browser takes n out of the focus order as
// disabled: only a form control honours disabled, its own or a disabled
// fieldset's (outside that fieldset's first legend). On any other element, an
// anchor say, the attribute does nothing.
func (n *node) disabled() bool {
	switch n.tag {
	case "button", "input", "select", "textarea":
	default:
		return false
	}
	if _, ok := n.attrs["disabled"]; ok {
		return true
	}
	child := n
	for p := n.parent; p != nil; child, p = p, p.parent {
		if _, ok := p.attrs["disabled"]; ok && p.tag == "fieldset" && (p.legend == nil || p.legend != child) {
			return true
		}
	}
	return false
}

// inside is the nearest swap target that contains n, or nil.
func (n *node) inside(targets map[*node]bool) *node {
	for p := n.parent; p != nil; p = p.parent {
		if targets[p] {
			return p
		}
	}
	return nil
}

// tabindex is n's tabindex read as the browser reads it (an integer, signs and
// leading zeros allowed) and whether n has one; a positive or non-integer
// tabindex is an error.
func (n *node) tabindex() (int, bool, error) {
	v, ok := n.attrs["tabindex"]
	if !ok {
		return 0, false, nil
	}
	i, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, true, fmt.Errorf("tabindex %q is not a number", v)
	}
	if i > 0 {
		return i, true, fmt.Errorf("tabindex %q is positive", v)
	}
	return i, true, nil
}

// node is one element of the linted markup.
type node struct {
	tag    string
	attrs  map[string]string
	order  []string // attribute names in source order, for String
	text   strings.Builder
	parent *node
	legend *node // a fieldset's first legend child
}

func (n *node) String() string {
	var b strings.Builder
	b.WriteString("<" + n.tag)
	for _, a := range n.order {
		if a == "id" || a == "class" || a == "role" || a == "href" || a == "type" {
			fmt.Fprintf(&b, " %s=%q", a, n.attrs[a])
		}
	}
	b.WriteString(">")
	return b.String()
}

var voids = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true,
	"img": true, "input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true}

// interactiveRoles are the roles of a control a user operates.
var interactiveRoles = map[string]bool{"button": true, "link": true, "checkbox": true, "radio": true,
	"switch": true, "menuitem": true, "menuitemcheckbox": true, "menuitemradio": true, "tab": true,
	"option": true, "textbox": true, "searchbox": true, "combobox": true, "slider": true, "spinbutton": true}

// nativeRole is the role of the control the browser makes n, whatever role
// attribute n carries; empty when n is no native control.
func (n *node) nativeRole() string {
	switch n.tag {
	case "a":
		if _, ok := n.attrs["href"]; ok {
			return "link"
		}
	case "button", "summary":
		return "button"
	case "select":
		return "combobox"
	case "textarea":
		return "textbox"
	case "input":
		switch t := n.attrs["type"]; t {
		case "hidden":
			return ""
		case "submit", "button", "reset", "image":
			return "button"
		case "checkbox", "radio":
			return t
		case "range":
			return "slider"
		case "number":
			return "spinbutton"
		case "search":
			return "searchbox"
		default:
			return "textbox"
		}
	}
	return ""
}

// named reports whether n has an accessible name.
func (n *node) named(ids map[string]*node, labels map[string]*node) bool {
	if !blank(n.attrs["aria-label"]) || !blank(n.attrs["title"]) {
		return true
	}
	if v := n.attrs["aria-labelledby"]; v != "" {
		for _, ref := range strings.Fields(v) {
			if m := ids[ref]; m != nil && !blank(m.text.String()) {
				return true
			}
		}
	}
	switch n.tag {
	case "input", "select", "textarea":
		if t := n.attrs["type"]; n.tag == "input" && (t == "submit" || t == "button" || t == "reset") {
			return !blank(n.attrs["value"])
		}
		if l := labels[n.attrs["id"]]; l != nil && n.attrs["id"] != "" && !blank(l.text.String()) {
			return true
		}
		for p := n.parent; p != nil; p = p.parent {
			if p.tag == "label" && !blank(p.text.String()) {
				return true
			}
		}
		return false
	}
	return !blank(n.text.String())
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// parse reads markup into its elements in document order, each with the text
// of its descendants.
func parse(s string) ([]*node, error) {
	var nodes, open []*node
	text := func(t string) {
		t = html.UnescapeString(t)
		for _, n := range open {
			n.text.WriteString(t)
		}
	}
	for len(s) > 0 {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			text(s)
			break
		}
		text(s[:i])
		s = s[i:]
		switch {
		case strings.HasPrefix(s, "<!--"):
			j := strings.Index(s, "-->")
			if j < 0 {
				return nil, errors.New("kit lint: unterminated comment")
			}
			s = s[j+3:]
		case strings.HasPrefix(s, "<!"):
			j := strings.IndexByte(s, '>')
			if j < 0 {
				return nil, errors.New("kit lint: unterminated declaration")
			}
			s = s[j+1:]
		case strings.HasPrefix(s, "</"):
			j := strings.IndexByte(s, '>')
			if j < 0 {
				return nil, errors.New("kit lint: unterminated end tag")
			}
			tag := strings.ToLower(strings.TrimSpace(s[2:j]))
			s = s[j+1:]
			for k := len(open) - 1; k >= 0; k-- {
				if open[k].tag == tag {
					open = open[:k]
					break
				}
			}
		default:
			n, rest, err := startTag(s)
			if err != nil {
				return nil, err
			}
			s = rest
			if len(open) > 0 {
				n.parent = open[len(open)-1]
				if p := n.parent; n.tag == "legend" && p.tag == "fieldset" && p.legend == nil {
					p.legend = n
				}
			}
			nodes = append(nodes, n)
			if !voids[n.tag] {
				open = append(open, n)
			}
			if n.tag == "script" || n.tag == "style" {
				j := strings.Index(strings.ToLower(s), "</"+n.tag)
				if j < 0 {
					return nil, fmt.Errorf("kit lint: unterminated <%s>", n.tag)
				}
				s = s[j:]
			}
		}
	}
	return nodes, nil
}

// startTag reads one start tag at the head of s.
func startTag(s string) (*node, string, error) {
	i := 1
	for i < len(s) && !isSpace(s[i]) && s[i] != '>' && s[i] != '/' {
		i++
	}
	n := &node{tag: strings.ToLower(s[1:i]), attrs: map[string]string{}}
	if n.tag == "" {
		return nil, "", errors.New("kit lint: a '<' that starts no tag")
	}
	for {
		for i < len(s) && (isSpace(s[i]) || s[i] == '/') {
			i++
		}
		if i >= len(s) {
			return nil, "", fmt.Errorf("kit lint: unterminated <%s>", n.tag)
		}
		if s[i] == '>' {
			return n, s[i+1:], nil
		}
		j := i
		for j < len(s) && !isSpace(s[j]) && s[j] != '=' && s[j] != '>' && s[j] != '/' {
			j++
		}
		name := strings.ToLower(s[i:j])
		val := ""
		i = j
		if i < len(s) && s[i] == '=' {
			i++
			if i < len(s) && (s[i] == '"' || s[i] == '\'') {
				q := s[i]
				k := strings.IndexByte(s[i+1:], q)
				if k < 0 {
					return nil, "", fmt.Errorf("kit lint: unterminated attribute %s of <%s>", name, n.tag)
				}
				val = s[i+1 : i+1+k]
				i += k + 2
			} else {
				k := i
				for k < len(s) && !isSpace(s[k]) && s[k] != '>' {
					k++
				}
				val = s[i:k]
				i = k
			}
		}
		if _, dup := n.attrs[name]; dup {
			return nil, "", fmt.Errorf("kit lint: <%s> repeats attribute %s", n.tag, name)
		}
		n.attrs[name] = html.UnescapeString(val)
		n.order = append(n.order, name)
	}
}

func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' || c == '\f' }
