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
		tok = strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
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
			if err != nil || i < 0 || i >= len(c) || (len(tok) > 1 && tok[0] == '0') {
				return nil, fmt.Errorf("no element at %s", at)
			}
			v = c[i]
		default:
			return nil, fmt.Errorf("no field at %s: the value there is not an object or array", at)
		}
	}
	return v, nil
}
