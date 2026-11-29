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
// every id an ARIA attribute or a label names exists; no tabindex is positive;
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
		if v, ok := n.attrs["tabindex"]; ok {
			if i, err := strconv.Atoi(v); err != nil || i > 0 {
				fail(n, "tabindex %q is positive or not a number", v)
			}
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
		role, interactive := n.role()
		if !interactive {
			continue
		}
		if !n.native() {
			fail(n, "role %q is not on a native control", role)
		}
		switch n.attrs["role"] {
		case "none", "presentation":
			fail(n, "interactive element has role %q", n.attrs["role"])
		}
		if n.attrs["tabindex"] == "-1" {
			fail(n, "interactive element is taken out of the focus order")
		}
		if !n.named(ids, labels) {
			fail(n, "%s has no accessible name", role)
		}
	}
	return errors.Join(errs...)
}

// node is one element of the linted markup.
type node struct {
	tag    string
	attrs  map[string]string
	order  []string // attribute names in source order, for String
	text   strings.Builder
	parent *node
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

// role is n's role and whether it is interactive.
func (n *node) role() (string, bool) {
	if r := n.attrs["role"]; r != "" && r != "none" && r != "presentation" {
		return r, interactiveRoles[r]
	}
	switch n.tag {
	case "a":
		_, ok := n.attrs["href"]
		return "link", ok
	case "button", "summary":
		return "button", true
	case "select":
		return "combobox", true
	case "textarea":
		return "textbox", true
	case "input":
		switch t := n.attrs["type"]; t {
		case "hidden":
			return "", false
		case "submit", "button", "reset", "image":
			return "button", true
		case "checkbox", "radio":
			return t, true
		case "range":
			return "slider", true
		case "number":
			return "spinbutton", true
		case "search":
			return "searchbox", true
		default:
			return "textbox", true
		}
	}
	if v, ok := n.attrs["tabindex"]; ok && v != "-1" {
		return "focusable " + n.tag, true
	}
	return "", false
}

// native reports whether n is an element the browser makes operable.
func (n *node) native() bool {
	switch n.tag {
	case "button", "input", "select", "textarea", "summary":
		return true
	case "a":
		_, ok := n.attrs["href"]
		return ok
	}
	return false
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
