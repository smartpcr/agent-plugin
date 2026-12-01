// Package jsontext joins streamed JSON string deltas for the wire drivers. A
// vendor may split a UTF-16 surrogate pair across two events ("\ud83d" then
// "\ude00"); decoding each delta alone would give two U+FFFD. The driver holds
// back a trailing unpaired high half and joins it with the next delta of the
// same block (areas/llm.md §6.2).
package jsontext

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Joiner decodes the raw JSON string deltas of one block. The zero value is
// ready.
type Joiner struct{ held string }

// Join decodes one raw JSON string delta, holding a trailing high-surrogate
// escape for the next delta. ok is false when raw is not a JSON string; absent
// or null raw is "" and ok.
func (j *Joiner) Join(raw json.RawMessage) (string, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return "", true
	}
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return "", false
	}
	s = `"` + j.held + s[1:]
	j.held = ""
	if esc, ok := trailingHigh(s); ok {
		j.held = esc
		s = s[:len(s)-1-len(esc)] + `"`
	}
	var out string
	if json.Unmarshal([]byte(s), &out) != nil {
		return "", false
	}
	return out, true
}

// Flush ends the block: a high half still held is one U+FFFD.
func (j *Joiner) Flush() string {
	if j.held == "" {
		return ""
	}
	j.held = ""
	return "\uFFFD"
}

// trailingHigh reports the \uD800-\uDBFF escape that ends the JSON string
// literal s, when it is a real escape (an odd run of backslashes before 'u').
func trailingHigh(s string) (string, bool) {
	body := s[:len(s)-1]
	if len(body) < 7 {
		return "", false
	}
	esc := body[len(body)-6:]
	if esc[0] != '\\' || esc[1] != 'u' {
		return "", false
	}
	v, err := strconv.ParseUint(esc[2:], 16, 16)
	if err != nil || v < 0xD800 || v > 0xDBFF {
		return "", false
	}
	n := 0
	for i := len(body) - 6; i >= 1 && body[i] == '\\'; i-- {
		n++
	}
	return esc, n%2 == 1
}
