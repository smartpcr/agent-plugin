package toolcmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Select returns the value at pointer (RFC 6901) in the JSON document doc.
// Numbers keep their text.
func Select(doc []byte, pointer string) (any, error) {
	if err := strictValue(doc, new(any)); err != nil {
		return nil, fmt.Errorf("not JSON: %w", located(doc, err))
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(doc))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return nil, fmt.Errorf("not JSON: %w", err)
	}
	if pointer == "" {
		return v, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, fmt.Errorf("%q is not a JSON pointer: it must be empty or start with /", pointer)
	}
	at := ""
	for _, tok := range strings.Split(pointer[1:], "/") {
		tok, ok := unescape(tok)
		if !ok {
			return nil, fmt.Errorf("%q is not a JSON pointer: ~ must be followed by 0 or 1", pointer)
		}
		at += "/" + tok
		switch c := v.(type) {
		case map[string]any:
			next, ok := c[tok]
			if !ok {
				return nil, fmt.Errorf("no field at %s", at)
			}
			v = next
		case []any:
			i, err := strconv.Atoi(tok)
			if !isIndex(tok) || err != nil || i >= len(c) {
				return nil, fmt.Errorf("no element at %s", at)
			}
			v = c[i]
		default:
			return nil, fmt.Errorf("no field at %s: the value there is not an object or array", at)
		}
	}
	return v, nil
}

// isIndex reports whether tok is RFC 6901's array-index: 0, or digits without a
// leading zero; no sign.
func isIndex(tok string) bool {
	if tok == "" || (len(tok) > 1 && tok[0] == '0') {
		return false
	}
	for _, r := range tok {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// unescape decodes ~1 to / and ~0 to ~; any other ~ is malformed.
func unescape(tok string) (string, bool) {
	if !strings.Contains(tok, "~") {
		return tok, true
	}
	var b strings.Builder
	for i := 0; i < len(tok); i++ {
		if tok[i] != '~' {
			b.WriteByte(tok[i])
			continue
		}
		if i+1 >= len(tok) || (tok[i+1] != '0' && tok[i+1] != '1') {
			return "", false
		}
		b.WriteByte(map[byte]byte{'0': '~', '1': '/'}[tok[i+1]])
		i++
	}
	return b.String(), true
}
