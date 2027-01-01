package secret

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Source supplies secret values. A source that has no value for a reference
// returns ok false and no error; an error never carries a value.
type Source interface {
	// Origin names the source in descriptions and errors: "env", "file".
	Origin() string
	// Lookup reads the value of r now; it caches nothing.
	Lookup(ctx context.Context, r Ref) (v Value, ok bool, err error)
}

// EnvSource reads Ref.EnvName from lookup, which boot supplies from the launch
// environment snapshot (never from a later os.Getenv).
func EnvSource(lookup func(name string) (string, bool)) Source { return envSource{lookup} }

type envSource struct{ lookup func(string) (string, bool) }

func (envSource) Origin() string { return "env" }

func (s envSource) Lookup(_ context.Context, r Ref) (Value, bool, error) {
	if s.lookup == nil {
		return Value{}, false, nil
	}
	v, ok := s.lookup(r.EnvName())
	if !ok {
		return Value{}, false, nil
	}
	return NewValue(v), true, nil
}

// FileSource reads secret://a/b from the file <dir>/a/b, where dir is
// home.Layout.Secrets. The read is rooted at dir: no link, at any depth, may lead
// outside it, and the final entry must be a regular file, not a link. The opened
// file must be private to its owner (the home's rule); one trailing line ending is
// dropped.
func FileSource(dir string) Source { return fileSource{dir} }

type fileSource struct{ dir string }

func (fileSource) Origin() string { return "file" }

// maxSecretFile bounds a secret file read.
const maxSecretFile = 64 << 10

func (s fileSource) Lookup(_ context.Context, r Ref) (Value, bool, error) {
	if _, err := os.Lstat(s.dir); errors.Is(err, fs.ErrNotExist) {
		return Value{}, false, nil
	}
	if err := home.CheckPrivate(s.dir); err != nil {
		return Value{}, false, herr.Wrap(ReasonSource, err, r.String()+": the secrets directory is refused")
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return Value{}, false, herr.Wrap(ReasonSource, pathless(err), r.String()+": the secrets directory cannot be opened")
	}
	defer root.Close()

	rel := filepath.Join(r.Segments()...)
	info, err := root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return Value{}, false, nil
	}
	if err != nil {
		return Value{}, false, herr.Wrap(ReasonSource, pathless(err), r.String()+": the secret file is refused")
	}
	if !info.Mode().IsRegular() {
		return Value{}, false, herr.Newf(ReasonSource, "%s: the secret file is refused: it is not a regular file", r)
	}
	f, err := root.Open(rel)
	if err != nil {
		return Value{}, false, herr.Wrap(ReasonSource, pathless(err), r.String()+": the secret file cannot be read")
	}
	defer f.Close()
	if err := home.CheckPrivateFile(f); err != nil {
		return Value{}, false, herr.Wrap(ReasonSource, err, r.String()+": the secret file is refused")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSecretFile+1))
	if err != nil {
		return Value{}, false, herr.Wrap(ReasonSource, pathless(err), r.String()+": the secret file cannot be read")
	}
	if len(data) > maxSecretFile {
		return Value{}, false, herr.Newf(ReasonSource, "%s: the secret file is larger than %d bytes", r, maxSecretFile)
	}
	v := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	return NewValue(v), true, nil
}

// pathless drops the path of a *fs.PathError; the caller names the reference.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// Store resolves references through its sources in order: the first source with a
// value wins. It caches no value; it remembers released values only to mask them,
// and the live leases only to revoke them.
type Store struct {
	sources []Source

	mu       sync.Mutex
	named    []Ref
	released Snapshot
	leases   map[Ref][]*Lease
	watchers map[*func(Ref, string)]struct{}
	// suppliers and seen are WatchRefs' references and Refresh's last look.
	suppliers map[*func() []Ref]struct{}
	seen      map[Ref]watched
}

// NewStore returns a store over sources, highest precedence first.
func NewStore(sources ...Source) *Store {
	return &Store{sources: slices.Clone(sources)}
}

// Name records references that configuration names, so References and IsSecretName
// know them before any is resolved.
func (s *Store) Name(refs ...Ref) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range refs {
		if !r.IsZero() && !slices.Contains(s.named, r) {
			s.named = append(s.named, r)
		}
	}
}

// References returns the references configuration has named, in naming order.
func (s *Store) References() []Ref {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.named)
}

// Resolve reads the value of r now, from the first source that has it. Each call
// reads again; a caller resolves per use and drops the value after it.
func (s *Store) Resolve(ctx context.Context, r Ref) (Value, string, error) {
	if r.IsZero() {
		return Value{}, "", herr.New(ReasonBadRef, "no secret reference given")
	}
	s.Name(r)
	for _, src := range s.sources {
		v, ok, err := src.Lookup(ctx, r)
		if err != nil {
			return Value{}, "", err
		}
		if !ok {
			continue
		}
		if v.IsZero() {
			return Value{}, "", herr.Newf(ReasonEmpty, "%s: the %s source holds an empty value", r, src.Origin())
		}
		s.release(r, v)
		return v, src.Origin(), nil
	}
	return Value{}, "", herr.Newf(ReasonNotConfigured,
		"%s is not configured: set %s or write %s/%s under the home",
		r, r.EnvName(), home.SecretsDir, strings.Join(r.Segments(), "/"))
}

// Use resolves r and calls fn once with the value. The error fn returns is masked:
// its text, and the text of everything it wraps, never shows a released value.
// errors.Is still matches what fn's error matched.
func (s *Store) Use(ctx context.Context, r Ref, fn func(Value) error) error {
	v, _, err := s.Resolve(ctx, r)
	if err != nil {
		return err
	}
	if err := fn(v); err != nil {
		return newUseError(r, s.MaskString(err.Error()), err)
	}
	return nil
}

// release remembers that r released v, to mask it. The snapshots taken before
// keep what they had: a new list replaces the old one.
func (s *Store) release(r Ref, v Value) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = s.released.with(Released{Ref: r, Value: v})
}

// Released is one value and the reference that released it.
type Released struct {
	Ref   Ref
	Value Value
}

// Snapshot is a list of released values with their references, fixed when it
// was taken. It lives in memory only and must not be logged; the zero Snapshot
// is empty. Printed, it is an address at most.
type Snapshot struct{ list *[]needle }

// needle is one released value with the forms a text may carry it in.
type needle struct {
	Released
	forms []form
}

// NewSnapshot is the snapshot of pairs. An empty value is dropped, and so is a
// pair that is there already.
func NewSnapshot(pairs ...Released) Snapshot {
	var n Snapshot
	for _, p := range pairs {
		n = n.with(p)
	}
	return n
}

func (n Snapshot) needles() []needle {
	if n.list == nil {
		return nil
	}
	return *n.list
}

// with is n and p; n itself does not change.
func (n Snapshot) with(p Released) Snapshot {
	old := n.needles()
	if p.Value.IsZero() || slices.ContainsFunc(old, func(x needle) bool { return x.Released == p }) {
		return n
	}
	list := append(slices.Clip(old), needle{Released: p, forms: forms(p.Value.Reveal())})
	return Snapshot{list: &list}
}

// Released is the snapshot's values, each with the reference that released it,
// in the order of their release.
func (n Snapshot) Released() []Released {
	var out []Released
	for _, x := range n.needles() {
		out = append(out, x.Released)
	}
	return out
}

// Snapshot is every value this store has released so far. A nil store has
// released nothing.
func (s *Store) Snapshot() Snapshot {
	if s == nil {
		return Snapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.released
}

// Occurrence is one place where a text holds a released value. It carries no
// part of the value.
type Occurrence struct {
	Ref Ref
	// Offset and Length are in bytes.
	Offset, Length int
	// Spelling names the form that stands there: "value", "go", "json-html" or
	// "json" (forms).
	Spelling string
}

// Occurrences is every place where text holds a value of n, in any of its
// forms and at every byte offset, sorted by offset: also a value inside another
// one, one that overlaps another or itself, and one entry for each reference
// when several released the same value.
func (n Snapshot) Occurrences(text string) []Occurrence {
	var out []Occurrence
	for _, x := range n.needles() {
		for _, f := range x.forms {
			for from := 0; ; {
				i := strings.Index(text[from:], f.text)
				if i < 0 {
					break
				}
				out = append(out, Occurrence{Ref: x.Ref, Offset: from + i, Length: len(f.text), Spelling: f.spelling})
				from += i + 1
			}
		}
	}
	slices.SortFunc(out, func(a, b Occurrence) int {
		return cmp.Or(a.Offset-b.Offset, strings.Compare(a.Ref.path, b.Ref.path), a.Length-b.Length, strings.Compare(a.Spelling, b.Spelling))
	})
	return out
}

// MaskString writes Redacted once over each run of text that the occurrences
// of n's values cover together: those that share a byte are one run, those that
// only touch are two. It searches text once and never its own output, so the
// result does not depend on the order of release or on a value that is not in
// text.
func (n Snapshot) MaskString(text string) string {
	var b strings.Builder
	written, start, end := 0, 0, 0
	flush := func() {
		if end > start {
			b.WriteString(text[written:start])
			b.WriteString(Redacted)
			written = end
		}
	}
	for _, o := range n.Occurrences(text) {
		if o.Offset >= end {
			flush()
			start = o.Offset
		}
		end = max(end, o.Offset+o.Length)
	}
	flush()
	if written == 0 {
		return text
	}
	b.WriteString(text[written:])
	return b.String()
}

// CutAt is for a text that breaks off, such as a prefix of a stream: the offset of
// the first value of n, in any of its forms, that text ends within or with, and
// len(text) when it ends in none. The length of a value does not matter: text need
// not hold more than its start. Values that overlap that one belong to it, as in
// MaskString.
func (n Snapshot) CutAt(text string) int {
	at := len(text)
	for _, x := range n.needles() {
		for _, f := range x.forms {
			at = min(at, len(text)-startAtEnd(text, f.text))
		}
	}
	for _, o := range slices.Backward(n.Occurrences(text)) {
		if o.Offset < at && o.Offset+o.Length > at {
			at = o.Offset
		}
	}
	return at
}

// startAtEnd is the length of the longest start of v that text ends with, found in
// one pass (Knuth, Morris and Pratt), since a text may repeat the start of v.
func startAtEnd(text, v string) int {
	v = v[:min(len(v), len(text))]
	if v == "" {
		return 0
	}
	shorter := make([]int, len(v)) // of v[:i+1], the longest start that it also ends with
	next := func(k int, c byte) int {
		for k > 0 && (k == len(v) || v[k] != c) {
			k = shorter[k-1]
		}
		if v[k] == c {
			k++
		}
		return k
	}
	for i := 1; i < len(v); i++ {
		shorter[i] = next(shorter[i-1], v[i])
	}
	k := 0
	for i := range len(text) {
		k = next(k, text[i])
	}
	return k
}

// form is one spelling of a value.
type form struct{ spelling, text string }

// forms are the spellings of v a text can hold: v itself, the inside of its Go
// quoted form, and the inside of its JSON string form with and without HTML
// escaping (a tool result renders a value as JSON, which escapes "<", ">" and
// "&" by default).
func forms(v string) []form {
	out := []form{{"value", v}}
	add := func(spelling, quoted string) {
		if len(quoted) >= 2 {
			if inner := quoted[1 : len(quoted)-1]; inner != "" && !slices.ContainsFunc(out, func(f form) bool { return f.text == inner }) {
				out = append(out, form{spelling, inner})
			}
		}
	}
	add("go", strconv.Quote(v))
	for _, html := range []bool{true, false} {
		spelling := "json"
		if html {
			spelling = "json-html"
		}
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(html)
		if enc.Encode(v) == nil {
			add(spelling, strings.TrimSuffix(b.String(), "\n"))
		}
	}
	return out
}

// Mask replaces every value this store has released, in each form forms names,
// with Redacted.
func (s *Store) Mask(p []byte) []byte { return []byte(s.MaskString(string(p))) }

// MaskString is Mask for a string: Snapshot.MaskString over what this store has
// released at this moment. A nil store has released nothing.
func (s *Store) MaskString(text string) string { return s.Snapshot().MaskString(text) }

// IsSecretName reports whether an environment variable holds a secret: the
// variable of a reference configuration named (secret://github/pat is GITHUB_PAT),
// or a name SecretShaped reports. Case is ignored on every system. It is the
// predicate env.NAME in expressions refuses (DH-ADR-BOOT-5), and, passed as
// subprocess.EnvOptions.Secrets, the names BuildEnv removes from a child's
// environment (SP-11). A nil store knows no reference and checks the shape only.
func (s *Store) IsSecretName(name string) bool {
	u := strings.ToUpper(name)
	if s != nil {
		s.mu.Lock()
		named := slices.ContainsFunc(s.named, func(r Ref) bool { return r.EnvName() == u })
		s.mu.Unlock()
		if named {
			return true
		}
	}
	return SecretShaped(u)
}

// secretSuffixes mark credential-shaped variable names.
var secretSuffixes = []string{"_API_KEY", "_APIKEY", "_TOKEN", "_SECRET", "_PASSWORD", "_PASSWD", "_CREDENTIALS", "_PRIVATE_KEY"}

// SecretShaped reports a variable name shaped like a credential.
func SecretShaped(name string) bool {
	u := strings.ToUpper(name)
	for _, suf := range secretSuffixes {
		if u == suf[1:] || strings.HasSuffix(u, suf) {
			return true
		}
	}
	return false
}

// newUseError masks cause. The result holds no field that can print the unmasked
// error: only the masked text, the reason, and a closure for errors.Is, which fmt
// prints as an address at most.
func newUseError(r Ref, msg string, cause error) *useError {
	reason := string(ReasonUse)
	if rr, ok := herr.ReasonOf(cause); ok {
		reason = string(rr)
	}
	return &useError{ref: r, msg: msg, reason: reason, is: func(target error) bool { return errors.Is(cause, target) }}
}

// useError is the masked error of a failed use. It does not unwrap, so no caller
// can reach the unmasked text; Is delegates to the original chain.
type useError struct {
	ref    Ref
	msg    string
	reason string
	is     func(error) bool
}

func (e *useError) Error() string { return e.ref.String() + ": " + e.msg }

func (e *useError) Is(target error) bool { return e.is != nil && e.is(target) }

func (e *useError) Reason() string { return e.reason }

// Format makes every verb print Error(), so %#v and %+v cannot dump fields.
func (e *useError) Format(f fmt.State, verb rune) {
	if verb == 'q' {
		fmt.Fprintf(f, "%q", e.Error())
		return
	}
	io.WriteString(f, e.Error())
}

// GoString implements fmt.GoStringer.
func (e *useError) GoString() string { return e.Error() }

// LogValue implements slog.LogValuer.
func (e *useError) LogValue() slog.Value { return slog.StringValue(e.Error()) }
