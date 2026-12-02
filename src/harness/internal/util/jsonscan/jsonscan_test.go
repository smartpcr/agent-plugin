package jsonscan_test

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/jsonscan"
)

// args is a tool call's argument text with every kind of value, escapes, a
// surrogate pair, multibyte text and brackets inside nested strings.
const args = `{ "path" : "src/日本/main.go", "line":42, "flag":true, "none":null,
 "opts":{"a":[1,2,{"b":"}]\""}],"c":-1.5e3}, "list":["x","y"],
 "content":"hello \"world\"\n\u00e9\ud83d\ude00 tab\there \\ end", "after":"z"}`

// ends are the offsets at which each top-level value of text ends, read with
// encoding/json as an independent oracle.
func ends(t *testing.T, text string) (names []string, at []int64) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(text))
	depth, key := 0, true
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return names, at
		}
		if err != nil {
			t.Fatal(err)
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			depth++
			if depth == 2 {
				key = true // the next depth-1 token after this value is a key
			}
			continue
		case json.Delim('}'), json.Delim(']'):
			depth--
			if depth == 1 {
				at = append(at, dec.InputOffset())
			}
			continue
		}
		if depth != 1 {
			continue
		}
		if key {
			names = append(names, tok.(string))
		} else {
			at = append(at, dec.InputOffset())
		}
		key = !key
	}
}

func decodeAll(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// Given a partially streamed JSON argument, each chunk yields the fields
// complete so far, and the path reads as a growing prefix of its whole value
// (TC-28 gate half, scenario "Pick-list filter and argument reader").
//
//dsh:test DH-T-UTIL-10
func TestChunksYieldFieldsCompleteSoFar(t *testing.T) {
	names, at := ends(t, args)
	if len(names) != 8 || len(at) != 8 {
		t.Fatalf("oracle read %v ending at %v", names, at)
	}
	whole := decodeAll(t, args)
	var r jsonscan.Reader
	for i := 0; i < len(args); i += 7 {
		j := min(i+7, len(args))
		r.Append(args[i:j])
		var want []string
		for k, end := range at {
			if int64(j) >= end && (end < int64(len(args)) || j == len(args)) {
				want = append(want, names[k])
			}
		}
		// A scalar is complete only once the byte after it has arrived.
		want = slices.DeleteFunc(want, func(n string) bool {
			k := slices.Index(names, n)
			_, scalar := whole[n].(float64)
			_, b := whole[n].(bool)
			return (scalar || b || whole[n] == nil) && int64(j) == at[k]
		})
		if got := r.Fields(); !slices.Equal(got, want) {
			t.Fatalf("after %d bytes Fields = %v, want %v", j, got, want)
		}
		if p, ok := r.String("path", 0); ok && !strings.HasPrefix(whole["path"].(string), p.Value) {
			t.Fatalf("after %d bytes path = %q, not a prefix", j, p.Value)
		}
	}
	if !r.Complete() || r.Err() != nil {
		t.Fatalf("Complete = %v, Err = %v", r.Complete(), r.Err())
	}
	checkWhole(t, &r, whole)
}

// checkWhole compares every field of r with encoding/json's reading.
func checkWhole(t *testing.T, r *jsonscan.Reader, whole map[string]any) {
	t.Helper()
	for k, v := range whole {
		raw, ok := r.Raw(k)
		if !ok {
			t.Fatalf("Raw(%q) not available", k)
		}
		var got any
		if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, v) {
			t.Fatalf("Raw(%q) = %s (%v), want %#v", k, raw, err, v)
		}
		if s, isString := v.(string); isString {
			txt, ok := r.String(k, 0)
			if !ok || txt.Value != s || !txt.Complete || txt.Cut {
				t.Fatalf("String(%q) = %+v, %v; want %q complete", k, txt, ok, s)
			}
		} else if _, ok := r.String(k, 0); ok {
			t.Fatalf("String(%q) on a %T value succeeded", k, v)
		}
	}
}

// A field split across fragments at every byte position reads the same as the
// whole text, also when a field is read between the fragments, and when the text
// arrives one byte at a time with a read after each byte.
//
//dsh:test DH-T-UTIL-10
func TestSplitAtEveryByte(t *testing.T) {
	whole := decodeAll(t, args)
	for i := 0; i <= len(args); i++ {
		var r jsonscan.Reader
		r.Append(args[:i])
		for k := range whole {
			if txt, ok := r.String(k, 0); ok {
				if s, _ := whole[k].(string); !strings.HasPrefix(s, txt.Value) {
					t.Fatalf("split %d: partial %q = %q, not a prefix of %q", i, k, txt.Value, s)
				}
			}
		}
		r.Append(args[i:])
		if !r.Complete() {
			t.Fatalf("split %d: not complete: %v", i, r.Err())
		}
		checkWhole(t, &r, whole)
	}
	var r jsonscan.Reader
	for i := range len(args) {
		r.Append(args[i : i+1])
		r.String("content", 0)
		r.String("path", 3)
	}
	checkWhole(t, &r, whole)
}

// Values nobody asks for are not decoded: an invalid escape in an unrequested
// field is not reported, and only the requested field's decoder starts.
//
//dsh:test DH-T-UTIL-10
func TestUnrequestedValuesAreNotDecoded(t *testing.T) {
	var r jsonscan.Reader
	r.Append(`{"content":"` + strings.Repeat("x", 1<<16) + `\q","path":"a.go"}`)
	if !r.Complete() {
		t.Fatalf("not complete: %v", r.Err())
	}
	if p, ok := r.String("path", 0); !ok || p.Value != "a.go" {
		t.Fatalf("String(path) = %+v, %v", p, ok)
	}
	if n := jsonscan.Decoded(&r); n != 1 {
		t.Fatalf("decoded %d fields, want 1", n)
	}
	if _, ok := r.String("content", 0); ok {
		t.Fatal("an invalid escape decoded")
	}
	if _, ok := r.String("missing", 0); ok {
		t.Fatal("a missing key read")
	}
}

// max cuts the value at a character boundary and reports the cut; a later read
// with a larger bound continues.
//
//dsh:test DH-T-UTIL-10
func TestMaxCutsAtACharacter(t *testing.T) {
	var r jsonscan.Reader
	r.Append(`{"s":"日本語"}`)
	if txt, ok := r.String("s", 4); !ok || txt.Value != "日" || !txt.Cut || txt.Complete {
		t.Fatalf("String(s, 4) = %+v, %v", txt, ok)
	}
	if txt, ok := r.String("s", 0); !ok || txt.Value != "日本語" || txt.Cut || !txt.Complete {
		t.Fatalf("String(s, 0) = %+v, %v", txt, ok)
	}
	if txt, ok := r.String("s", 7); !ok || txt.Value != "日本" || !txt.Cut {
		t.Fatalf("String(s, 7) after a full read = %+v, %v", txt, ok)
	}
}

// Text that is not one object, or whose brackets do not pair, is an error.
//
//dsh:test DH-T-UTIL-10
func TestStructuralErrors(t *testing.T) {
	for _, s := range []string{`[1]`, `{"a" 1}`, `{"a":[}`, `{"a":{]}`, `{"a":1}x`, `{,}`, `{"a":1,}`, `{"a":@}`, `{"a":"b"}{`} {
		var r jsonscan.Reader
		r.Append(s)
		if r.Err() == nil || r.Complete() {
			t.Errorf("%s: Err = %v, Complete = %v", s, r.Err(), r.Complete())
		}
	}
	var r jsonscan.Reader
	r.Append(" \n{}\t")
	if !r.Complete() || len(r.Fields()) != 0 {
		t.Errorf("empty object: Complete = %v, Fields = %v", r.Complete(), r.Fields())
	}
}

// Escapes, surrogates and invalid bytes decode as encoding/json decodes them.
//
//dsh:test DH-T-UTIL-10
func TestEscapesMatchEncodingJSON(t *testing.T) {
	for _, v := range []string{`\ud83d\ude00`, `\ud83d`, `\ud83dx`, `\ude00`, `\ud83d\u0041`, `\ud83d\ud83d`, "\xff\xfe", "a\xe6\x97", `\u0000\/\b\f`} {
		text := `{"v":"` + v + `"}`
		var want map[string]string
		if err := json.Unmarshal([]byte(text), &want); err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		for i := 0; i <= len(text); i++ {
			var r jsonscan.Reader
			r.Append(text[:i])
			r.String("v", 0)
			r.Append(text[i:])
			if got, ok := r.String("v", 0); !ok || got.Value != want["v"] {
				t.Fatalf("%q split %d = %q, %v; want %q", text, i, got.Value, ok, want["v"])
			}
		}
	}
}

// FuzzReader: no input panics; a split reads the same as the whole; for a valid
// object every field equals encoding/json's reading.
//
//dsh:test DH-T-UTIL-10
func FuzzReader(f *testing.F) {
	f.Add(args, uint(17))
	f.Add(`{"a":"\ud83d\ude00","b":[{"c":"]"}]}`, uint(9))
	f.Add(`{"a":1e5 , "a":"dup"}`, uint(3))
	f.Add(`{"x":"\u12`, uint(8))
	f.Fuzz(func(t *testing.T, text string, split uint) {
		i := int(split % uint(len(text)+1))
		var whole, parts jsonscan.Reader
		whole.Append(text)
		parts.Append(text[:i])
		for _, k := range parts.Fields() {
			parts.String(k, 5)
		}
		parts.Append(text[i:])
		if (whole.Err() == nil) != (parts.Err() == nil) || whole.Complete() != parts.Complete() || !slices.Equal(whole.Fields(), parts.Fields()) {
			t.Fatalf("split %d differs: %v/%v %v/%v", i, whole.Err(), parts.Err(), whole.Fields(), parts.Fields())
		}
		for _, k := range whole.Fields() {
			a, aok := whole.String(k, 0)
			b, bok := parts.String(k, 0)
			if a != b || aok != bok {
				t.Fatalf("split %d: String(%q) = %+v/%v and %+v/%v", i, k, a, aok, b, bok)
			}
			ra, _ := whole.Raw(k)
			rb, _ := parts.Raw(k)
			if !bytes.Equal(ra, rb) {
				t.Fatalf("split %d: Raw(%q) = %s and %s", i, k, ra, rb)
			}
		}
		var m map[string]any
		if json.Unmarshal([]byte(text), &m) != nil || m == nil || !json.Valid([]byte(text)) {
			return
		}
		if !whole.Complete() {
			t.Fatalf("valid object not complete: %v", whole.Err())
		}
		checkWhole(t, &whole, m)
	})
}
