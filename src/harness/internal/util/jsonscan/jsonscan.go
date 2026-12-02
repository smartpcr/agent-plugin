// Package jsonscan reads a tool call's JSON arguments while they arrive
// (DH-D-UTIL-12, upstream util.values PartialArguments): a tool card can show a
// path while the model is still writing the call.
//
// A Reader takes the argument text in fragments. Append only tracks quotes,
// escapes and nesting, and remembers where each top-level key's value starts and
// ends; no value is decoded until a caller asks for it, and a requested string is
// decoded once, resuming where the last request stopped, so reading a growing
// text per fragment stays linear. A fragment boundary may fall anywhere,
// including inside a key, an escape or a multibyte character: the result is the
// same as for the whole text.
//
// The scanner checks the top-level object's shape and that every nested bracket
// closes with its own kind; it does not validate what a nested value holds. Raw
// validates a value when it is requested.
package jsonscan

import (
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf16"
	"unicode/utf8"
)

// Text is a string field as far as it has been read.
type Text struct {
	// Value is the decoded text so far, never ending inside an escape or a character.
	Value string
	// Complete is true when Value is the whole value.
	Complete bool
	// Cut is true when Value stops at the requested maximum.
	Cut bool
}

type state uint8

const (
	stStart    state = iota // before the opening brace
	stFirstKey              // after the opening brace: a key or the closing brace
	stKey                   // inside a key
	stColon                 // after a key
	stValue                 // after a colon
	stString                // inside a string value
	stNested                // inside an object or array value
	stScalar                // inside a number, true, false or null
	stNext                  // after a value: a comma or the closing brace
	stNextKey               // after a comma: a key
	stDone                  // after the closing brace
)

type field struct {
	name       string
	start, end int // value offsets in buf; end is -1 while the value is open
	dec        *decoder
	seen       bool // a value of this key has closed before
}

// Reader indexes streamed JSON object text. The zero value is ready to use. A
// Reader is not safe for concurrent use.
type Reader struct {
	buf      []byte
	pos      int
	st       state
	keyStart int
	cur      *field
	stack    []byte // open brackets inside the current value
	inStr    bool   // inside a string nested in the current value
	esc      bool   // the previous byte of the current string was a backslash
	fields   []*field
	byName   map[string]*field
	err      error
	decoded  int // fields whose decoding was started, for the package's tests
	changes  int // top-level values closed or reopened, repeats included
	added    int // keys whose first value closed
}

// Progress reports changes, which grows exactly when Fields or a Raw value may
// have changed (a value closing, or a repeated key's next value beginning and
// so hiding the field until it closes), and added, which grows when a key's
// first value closes. A caller that keeps what it drew skips the rest while
// changes is unchanged, and may only extend what it drew while both grew by
// the same amount and the fields it drew still lead Fields.
func (r *Reader) Progress() (changes, added int) { return r.changes, r.added }

// Append adds the next fragment of the argument text and scans it.
func (r *Reader) Append(delta string) {
	if r.err != nil {
		return
	}
	r.buf = append(r.buf, delta...)
	r.scan()
}

// Err is the first structural error found, or nil.
func (r *Reader) Err() error { return r.err }

// Complete reports whether the whole object has arrived without error.
func (r *Reader) Complete() bool { return r.err == nil && r.st == stDone }

// Fields names the top-level fields whose values have fully arrived, in the order
// their keys first appeared. A repeated key keeps its first place and its last
// value.
func (r *Reader) Fields() []string {
	var out []string
	for _, f := range r.fields {
		if f.end >= 0 {
			out = append(out, f.name)
		}
	}
	return out
}

// String reads the string value of key as far as it has arrived. max bounds the
// bytes of the returned Value (cut at a character boundary); max <= 0 means no
// bound. ok is false when the key has not arrived, its value is not a string, or
// the string holds an invalid escape or control character.
func (r *Reader) String(key string, max int) (t Text, ok bool) {
	f := r.byName[key]
	if f == nil || f.start < 0 || r.buf[f.start] != '"' {
		return Text{}, false
	}
	if f.dec == nil {
		f.dec = &decoder{raw: f.start + 1}
		r.decoded++
	}
	limit, closed := len(r.buf), f.end >= 0
	if closed {
		limit = f.end - 1
	}
	if !f.dec.run(r.buf, limit, closed, max) {
		return Text{}, false
	}
	out, cut := f.dec.out, f.dec.held
	if max > 0 && len(out) > max {
		n := max
		for n > 0 && !utf8.RuneStart(out[n]) {
			n--
		}
		out, cut = out[:n], true
	}
	return Text{Value: string(out), Complete: closed && !cut && f.dec.raw >= limit, Cut: cut}, true
}

// Raw returns the complete value of key as valid JSON, or false when the value
// has not fully arrived or is not valid.
func (r *Reader) Raw(key string) (json.RawMessage, bool) {
	f := r.byName[key]
	if f == nil || f.end < 0 {
		return nil, false
	}
	v := r.buf[f.start:f.end]
	if !json.Valid(v) {
		return nil, false
	}
	return json.RawMessage(append([]byte(nil), v...)), true
}

func (r *Reader) fail(format string, args ...any) {
	r.err = fmt.Errorf("jsonscan: offset %d: "+format, append([]any{r.pos}, args...)...)
}

func space(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func scalarByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '+' || c == '.'
}

// scan advances the state machine over the bytes appended since the last scan.
func (r *Reader) scan() {
	for ; r.pos < len(r.buf) && r.err == nil; r.pos++ {
		c := r.buf[r.pos]
		switch r.st {
		case stStart, stFirstKey, stColon, stValue, stNext, stNextKey, stDone:
			if space(c) {
				continue
			}
		}
		switch r.st {
		case stStart:
			if c != '{' {
				r.fail("want an object, got %q", c)
				return
			}
			r.st = stFirstKey
		case stFirstKey, stNextKey:
			switch {
			case c == '"':
				r.st, r.keyStart, r.esc = stKey, r.pos, false
			case c == '}' && r.st == stFirstKey:
				r.st = stDone
			default:
				r.fail("want a key, got %q", c)
			}
		case stKey:
			if r.esc {
				r.esc = false
			} else if c == '\\' {
				r.esc = true
			} else if c == '"' {
				var name string
				if err := json.Unmarshal(r.buf[r.keyStart:r.pos+1], &name); err != nil {
					r.fail("bad key: %v", err)
					return
				}
				r.cur = r.field(name)
				r.st = stColon
			}
		case stColon:
			if c != ':' {
				r.fail("want a colon, got %q", c)
				return
			}
			r.st = stValue
		case stValue:
			if r.cur.end >= 0 {
				r.changes++
			}
			r.cur.start, r.cur.end, r.cur.dec = r.pos, -1, nil
			switch {
			case c == '"':
				r.st, r.esc = stString, false
			case c == '{' || c == '[':
				r.st, r.stack, r.inStr, r.esc = stNested, append(r.stack[:0], c), false, false
			case scalarByte(c):
				r.st = stScalar
			default:
				r.fail("want a value, got %q", c)
			}
		case stString:
			if r.esc {
				r.esc = false
			} else if c == '\\' {
				r.esc = true
			} else if c == '"' {
				r.close(r.pos + 1)
			}
		case stNested:
			r.nested(c)
		case stScalar:
			if scalarByte(c) {
				continue
			}
			r.close(r.pos)
			r.pos-- // the byte after a scalar belongs to stNext
		case stNext:
			switch c {
			case ',':
				r.st = stNextKey
			case '}':
				r.st = stDone
			default:
				r.fail("want a comma or a closing brace, got %q", c)
			}
		case stDone:
			r.fail("text after the object: %q", c)
		}
	}
}

// nested tracks one byte inside an object or array value.
func (r *Reader) nested(c byte) {
	if r.inStr {
		switch {
		case r.esc:
			r.esc = false
		case c == '\\':
			r.esc = true
		case c == '"':
			r.inStr = false
		}
		return
	}
	switch c {
	case '"':
		r.inStr = true
	case '{', '[':
		r.stack = append(r.stack, c)
	case '}', ']':
		open := r.stack[len(r.stack)-1]
		if (open == '{') != (c == '}') {
			r.fail("%q closes %q", c, open)
			return
		}
		r.stack = r.stack[:len(r.stack)-1]
		if len(r.stack) == 0 {
			r.close(r.pos + 1)
		}
	}
}

func (r *Reader) close(end int) {
	r.changes++
	if !r.cur.seen {
		r.cur.seen = true
		r.added++
	}
	r.cur.end = end
	r.cur = nil
	r.st = stNext
}

// field returns the record for name, reusing a repeated key's record.
func (r *Reader) field(name string) *field {
	if r.byName == nil {
		r.byName = map[string]*field{}
	}
	if f, ok := r.byName[name]; ok {
		return f
	}
	f := &field{name: name, start: -1, end: -1}
	r.fields = append(r.fields, f)
	r.byName[name] = f
	return f
}

var errEscape = errors.New("jsonscan: invalid string")

// decoder decodes one string value incrementally: raw is the next undecoded
// offset in the reader's buffer.
type decoder struct {
	raw  int
	out  []byte
	held bool // the last run stopped because the next character would pass max
	err  error
}

// run decodes from d.raw up to limit. It waits at an escape or a character that
// is not complete unless closed says no more bytes will come. It stops before a
// character that would make out longer than max (when max > 0).
func (d *decoder) run(buf []byte, limit int, closed bool, max int) bool {
	if d.err != nil {
		return false
	}
	d.held = false
	var tmp [8]byte
	for d.raw < limit {
		unit, n, wait := d.next(buf[d.raw:limit], closed, tmp[:0])
		if d.err != nil {
			return false
		}
		if wait {
			return true
		}
		if max > 0 && len(d.out)+len(unit) > max {
			d.held = true
			return true
		}
		d.out = append(d.out, unit...)
		d.raw += n
	}
	return true
}

// next decodes the first character of b into dst, returning the bytes it used.
// wait is true when b ends before the character does.
func (d *decoder) next(b []byte, closed bool, dst []byte) (unit []byte, n int, wait bool) {
	c := b[0]
	switch {
	case c == '\\':
		if len(b) < 2 {
			return nil, 0, !closed || d.bad()
		}
		switch b[1] {
		case '"', '\\', '/':
			return append(dst, b[1]), 2, false
		case 'b':
			return append(dst, '\b'), 2, false
		case 'f':
			return append(dst, '\f'), 2, false
		case 'n':
			return append(dst, '\n'), 2, false
		case 'r':
			return append(dst, '\r'), 2, false
		case 't':
			return append(dst, '\t'), 2, false
		case 'u':
			r, ok := hex4(b[2:])
			if !ok {
				if len(b) < 6 && !closed && allHex(b[2:]) {
					return nil, 0, true
				}
				return nil, 0, d.bad()
			}
			if !utf16.IsSurrogate(r) {
				return utf8.AppendRune(dst, r), 6, false
			}
			// A high surrogate pairs with a following \u low surrogate; otherwise,
			// as encoding/json does, it reads as U+FFFD.
			if r < 0xDC00 {
				rest := b[6:]
				if len(rest) < 6 && !closed && prefixOfLow(rest) {
					return nil, 0, true
				}
				if len(rest) >= 6 && rest[0] == '\\' && rest[1] == 'u' {
					if lo, ok := hex4(rest[2:]); ok {
						if p := utf16.DecodeRune(r, lo); p != utf8.RuneError {
							return utf8.AppendRune(dst, p), 12, false
						}
					}
				}
			}
			return utf8.AppendRune(dst, utf8.RuneError), 6, false
		default:
			return nil, 0, d.bad()
		}
	case c < 0x20:
		return nil, 0, d.bad()
	case c < utf8.RuneSelf:
		return append(dst, c), 1, false
	}
	if !utf8.FullRune(b) && !closed {
		return nil, 0, true
	}
	r, size := utf8.DecodeRune(b)
	if r == utf8.RuneError && size == 1 {
		return utf8.AppendRune(dst, utf8.RuneError), 1, false
	}
	return append(dst, b[:size]...), size, false
}

func (d *decoder) bad() bool {
	d.err = errEscape
	return false
}

func hexVal(c byte) (rune, bool) {
	switch {
	case c >= '0' && c <= '9':
		return rune(c - '0'), true
	case c >= 'a' && c <= 'f':
		return rune(c - 'a' + 10), true
	case c >= 'A' && c <= 'F':
		return rune(c - 'A' + 10), true
	}
	return 0, false
}

func hex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var r rune
	for _, c := range b[:4] {
		v, ok := hexVal(c)
		if !ok {
			return 0, false
		}
		r = r<<4 | v
	}
	return r, true
}

func allHex(b []byte) bool {
	for _, c := range b {
		if _, ok := hexVal(c); !ok {
			return false
		}
	}
	return true
}

// prefixOfLow reports whether b could still become a \u escape.
func prefixOfLow(b []byte) bool {
	switch {
	case len(b) == 0:
		return true
	case b[0] != '\\':
		return false
	case len(b) == 1:
		return true
	case b[1] != 'u':
		return false
	}
	return allHex(b[2:])
}
