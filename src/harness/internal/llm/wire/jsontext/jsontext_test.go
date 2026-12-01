package jsontext

import (
	"encoding/json"
	"testing"
)

// A surrogate pair split across deltas joins to its character; an escaped
// backslash before "u" is no escape; a half still held at the end is one
// U+FFFD; a delta that is not a JSON string is refused.
func TestJoinerJoinsSplitSurrogates(t *testing.T) {
	var j Joiner
	got := ""
	for _, raw := range []string{`"a\ud83d"`, `"\ude00b"`, `"\\ud83d"`, `null`, `"\uD83D"`} {
		s, ok := j.Join(json.RawMessage(raw))
		if !ok {
			t.Fatalf("Join(%s) refused", raw)
		}
		got += s
	}
	got += j.Flush()
	if want := "a😀b\\ud83d\uFFFD"; got != want {
		t.Fatalf("joined %q, want %q", got, want)
	}
	if j.Flush() != "" {
		t.Error("a second Flush returned text")
	}
	if _, ok := j.Join(json.RawMessage(`12`)); ok {
		t.Error("a number was accepted as a string delta")
	}
}
