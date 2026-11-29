// Package prefs is area C1's stored view state (docs/harness/areas/ui-core.md
// §6.1, DH-D-UICORE-5, C70): the preferences the host must know to render the
// first response the way the person left it (collapsed panels, pane sizes,
// scroll positions, appearance, density, the keymap), stored per principal so
// they follow the person to every browser. Unsent text is not a preference: it is
// the composer's draft.
//
// A Store keeps every value as JSON in the authoritative kv namespace ui-prefs of
// the home database (storage.db), keyed by principal and name (and key, for a
// Keyed preference). A component declares a typed handle, Pref[T], with its
// default; T's shape comes from the schema package. A stored value that is not a
// valid T (another build's shape, a hand edit, a value a Validate method refuses)
// reads as the default and is logged once, so a bad row never breaks a page.
// Every committed change is reported to the Store's OnChange hook, which
// Component wires to the shell's Refresh, so open pages redraw through the shell
// source.
package prefs

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Namespace is the kv namespace the preferences are kept in.
const Namespace = "ui-prefs"

// The reasons this package raises.
const (
	// ReasonUnknown is a preference name that is not declared (the route's 404).
	ReasonUnknown herr.Reason = "ui/pref-unknown"
	// ReasonInvalid is a value that is not of the preference's shape (the
	// route's 422), or a malformed declaration.
	ReasonInvalid herr.Reason = "ui/pref-invalid"
)

// Sentinels for errors.Is.
var (
	ErrUnknown = herr.New(ReasonUnknown, "")
	ErrInvalid = herr.New(ReasonInvalid, "")
)

// namePattern is a preference name: dotted lower-case segments ("pane.nav.width").
var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9-]+)*$`)

// Option configures Open and NewMemory.
type Option func(*Store)

// WithLog sets where a stored value that reads as its default is reported, once
// per row and value; by default it is dropped. Component logs to its fiber's
// logger.
func WithLog(log func(format string, args ...any)) Option { return func(s *Store) { s.log = log } }

// OnChange sets the hook told the name of each preference whose stored value
// changed, after the commit: a write through this Store, or another instance's
// write seen by Fresh. It must not call Set.
func OnChange(fn func(name string)) Option { return func(s *Store) { s.onChange = fn } }

// Store is the per-principal preference store. It is safe for concurrent use.
type Store struct {
	ns       *kv.Namespace[json.RawMessage] // nil for a memory store
	cancel   func()
	log      func(format string, args ...any)
	onChange func(name string)
	closed   atomic.Bool

	mu       sync.Mutex
	mem      map[string]json.RawMessage // the memory store's rows
	declared map[string]*decl           // name -> its current declaration
	logged   map[string]bool            // row and value already reported
}

func newStore(opts []Option) *Store {
	s := &Store{log: func(string, ...any) {}, onChange: func(string) {}, cancel: func() {},
		declared: map[string]*decl{}, logged: map[string]bool{}}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Open opens the store over the home database db: the namespace ui-prefs, created
// on first use.
func Open(ctx context.Context, db kv.DB, opts ...Option) (*Store, error) {
	s := newStore(opts)
	ns, err := kv.Open(ctx, db, kv.Spec[json.RawMessage]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	s.ns = ns
	s.cancel = ns.Subscribe(func(c kv.Change) {
		if name, ok := nameOf(c.Key); ok {
			s.changed(name)
		}
	})
	return s, nil
}

// NewMemory is a store that keeps its rows in memory only: for tests and views
// rendered without a home.
func NewMemory(opts ...Option) *Store {
	s := newStore(opts)
	s.mem = map[string]json.RawMessage{}
	return s
}

// Close stops reporting changes, for a memory store too. The database stays
// open: it is storage.db's.
func (s *Store) Close() {
	s.closed.Store(true)
	s.cancel()
}

// changed reports name to OnChange unless the store is closed.
func (s *Store) changed(name string) {
	if !s.closed.Load() {
		s.onChange(name)
	}
}

// Fresh reloads rows another instance wrote since the last read, reporting each
// changed preference to OnChange.
func (s *Store) Fresh(ctx context.Context) error {
	if s.ns == nil {
		return nil
	}
	return s.ns.Fresh(ctx)
}

// Declared reports whether name is a declared preference.
func (s *Store) Declared(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.declared[name]
	return ok
}

// SetForm sets the declared preference name of who from a form, as the handle's
// SetForm: for the route, which knows the name only. An undeclared name is
// ui/pref-unknown; a key given to a preference that is not Keyed, or a value
// that is not of its shape, is ui/pref-invalid and leaves the stored value as it
// was.
func (s *Store) SetForm(ctx context.Context, who access.Principal, name, key string, form url.Values) error {
	s.mu.Lock()
	d := s.declared[name]
	s.mu.Unlock()
	if d == nil {
		return herr.Newf(ReasonUnknown, "preference %q is not declared", name)
	}
	if !d.keyed && key != "" {
		return herr.Newf(ReasonInvalid, "preference %q takes no key", name)
	}
	return d.setForm(ctx, who, key, form)
}

// rowKey is the row of name for who (and key, for a Keyed preference). Each part
// is path-escaped, so no principal id or key can reach another row.
func rowKey(who access.Principal, name, key string, keyed bool) string {
	parts := []string{url.PathEscape(who.Kind), url.PathEscape(who.ID), url.PathEscape(name)}
	if keyed {
		parts = append(parts, url.PathEscape(key))
	}
	return strings.Join(parts, "/")
}

// nameOf is the preference name of a row key.
func nameOf(row string) (string, bool) {
	parts := strings.Split(row, "/")
	if len(parts) < 3 {
		return "", false
	}
	name, err := url.PathUnescape(parts[2])
	return name, err == nil
}

func (s *Store) get(row string) (json.RawMessage, bool, error) {
	if s.ns != nil {
		return s.ns.Get(row)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.mem[row]
	return raw, ok, nil
}

func (s *Store) put(ctx context.Context, row string, raw json.RawMessage) error {
	if s.ns != nil {
		return s.ns.Update(ctx, func(tx *kv.Txn[json.RawMessage]) error { return tx.Put(row, raw) })
	}
	s.mu.Lock()
	s.mem[row] = raw
	s.mu.Unlock()
	if name, ok := nameOf(row); ok {
		s.changed(name)
	}
	return nil
}

// report logs once per row and value that a stored value reads as its default.
func (s *Store) report(row string, raw json.RawMessage, typ string, err error) {
	k := row + "\x00" + string(raw)
	s.mu.Lock()
	seen := s.logged[k]
	s.logged[k] = true
	s.mu.Unlock()
	if !seen {
		s.log("ui.prefs: %s: the stored value %s is not a valid %s (%v): using the default", row, raw, typ, err)
	}
}

// decl is one declaration of a name; a name declared again is a new decl, so a
// handle of an ended declaration cannot write. setForm is its handle's SetForm.
type decl struct {
	typ     string
	keyed   bool
	setForm func(ctx context.Context, who access.Principal, key string, form url.Values) error
}

func (s *Store) declare(name string, d *decl) error {
	if !namePattern.MatchString(name) {
		return herr.Newf(ReasonInvalid, "preference name %q is not dotted lower-case segments", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if was, ok := s.declared[name]; ok {
		return herr.Newf(ReasonInvalid, "preference %q is already declared (as %s)", name, was.typ)
	}
	s.declared[name] = d
	return nil
}

// holds reports whether d is name's current declaration.
func (s *Store) holds(name string, d *decl) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return d != nil && s.declared[name] == d
}

// forget ends declaration d of name; a later declaration of name stays.
func (s *Store) forget(name string, d *decl) {
	s.mu.Lock()
	if s.declared[name] == d {
		delete(s.declared, name)
	}
	s.mu.Unlock()
}
