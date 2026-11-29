// Package keys is area C1's keyboard commands (docs/harness/areas/ui-core.md
// §6.1, DH-D-UICORE-6, C71): a registry of the commands a shortcut can trigger,
// each with a default chord in a scope, a keymap of the chords a person chose
// instead, stored per principal through a prefs.Pref, and the table the stream
// script dispatches from, emitted as JSON into the shell's hidden #ui-keys.
//
// Two commands of one scope never share a chord: a default that another
// command of its scope already has fails registration, and a rebinding to a
// chord another command of its scope holds is refused with that command named.
// Commands of different scopes ("global", "composer") may share one; the script
// picks the scope of the focused element first. Rebinding is a form action
// (RebindForm, served as the keys.rebind route); a change redraws #ui-keys of
// every open page through the shell source.
package keys

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The reasons this package raises.
const (
	// ReasonUnknown is a command id that is not registered.
	ReasonUnknown herr.Reason = "ui/keys-unknown"
	// ReasonInvalid is a malformed command or chord, or a chord the browser keeps.
	ReasonInvalid herr.Reason = "ui/keys-invalid"
	// ReasonConflict is a chord another command of the same scope already has.
	ReasonConflict herr.Reason = "ui/keys-conflict"
)

// Sentinels for errors.Is.
var (
	ErrUnknown  = herr.New(ReasonUnknown, "")
	ErrInvalid  = herr.New(ReasonInvalid, "")
	ErrConflict = herr.New(ReasonConflict, "")
)

// The form fields RebindForm reads; other fields (the form token) are ignored.
const (
	FieldCommand = "command"
	FieldChord   = "chord"
)

// ScopeGlobal is the scope of a command that applies anywhere on the page.
const ScopeGlobal = "global"

// TableVersion is the version of the #ui-keys JSON.
const TableVersion = 1

var (
	idPattern    = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9-]+)+$`)
	scopePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// Command is one action a shortcut can trigger. ID is dotted lower-case
// ("composer.send") and names the element that performs it (data-command), so a
// key and a click run the same code path; Label is its catalogue key; Default is
// its chord before any rebinding (zero: unbound until a person binds it); Scope
// is where on the page it applies.
type Command struct {
	ID      string
	Label   msg.Key
	Default Chord
	Scope   string
}

// Keymap is one principal's rebindings: command id to the chord it has instead
// of its default. It is the value of the keymap preference.
type Keymap map[string]Chord

// Validate refuses a keymap with a malformed id or a chord not in canonical form.
func (k Keymap) Validate() error {
	for id, c := range k {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("keymap: %q is not a command id", id)
		}
		if !c.canonical() {
			return fmt.Errorf("keymap: %q of %s is not a canonical chord", c, id)
		}
	}
	return nil
}

// Binding is one command's chord in effect for a principal.
type Binding struct {
	ID      string `json:"id"`
	Scope   string `json:"scope"`
	Chord   Chord  `json:"chord"`
	Default Chord  `json:"default"`
}

// ConflictError is a chord refused because another command of the scope has it.
type ConflictError struct {
	Command, Owner, Scope string
	Chord                 Chord
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("keys: %s cannot take %s: %s has it in scope %s", e.Command, e.Chord, e.Owner, e.Scope)
}

// Unwrap makes errors.Is(err, ErrConflict) hold.
func (e *ConflictError) Unwrap() error { return ErrConflict }

// Reason is ui/keys-conflict.
func (e *ConflictError) Reason() string { return string(ReasonConflict) }

// Option configures New.
type Option func(*Registry)

// OnChange sets the hook told after the set of commands changes; Component wires
// it to the shell's Refresh, so open pages redraw #ui-keys. A rebinding reaches
// the shell through the preference store's own hook.
func OnChange(fn func()) Option { return func(r *Registry) { r.onChange = fn } }

// Registry is the command registry and the per-principal keymap. It is safe for
// concurrent use.
type Registry struct {
	keymap   prefs.Pref[Keymap]
	onChange func()

	mu   sync.Mutex
	cmds map[string]*Command

	bind sync.Mutex // serialises read-check-write of a rebinding
}

// New is an empty registry whose rebindings are stored in keymap. The zero Pref
// keeps every command on its default and refuses a rebinding.
func New(keymap prefs.Pref[Keymap], opts ...Option) *Registry {
	r := &Registry{keymap: keymap, onChange: func() {}, cmds: map[string]*Command{}}
	for _, o := range opts {
		o(r)
	}
	return r
}

// check refuses a malformed command; it returns c with its default canonical.
func (c Command) check() (Command, error) {
	switch {
	case !idPattern.MatchString(c.ID):
		return c, herr.Newf(ReasonInvalid, "command id %q is not dotted lower-case segments", c.ID)
	case !scopePattern.MatchString(c.Scope):
		return c, herr.Newf(ReasonInvalid, "command %s: scope %q is not a lower-case word", c.ID, c.Scope)
	case !msg.Has(c.Label):
		return c, herr.Newf(ReasonInvalid, "command %s: label %q is not in every catalogue", c.ID, c.Label)
	}
	if c.Default != "" {
		d, err := ParseChord(string(c.Default))
		if err != nil {
			return c, herr.Wrap(ReasonInvalid, err, "the default of command "+c.ID)
		}
		c.Default = d
	}
	return c, nil
}

// Add registers c until the returned remove is called. A malformed command is
// ui/keys-invalid; an id already registered, or a default another command of
// the scope already has, is ui/keys-conflict naming that command.
func (r *Registry) Add(c Command) (remove func(), err error) {
	if c, err = c.check(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	if _, dup := r.cmds[c.ID]; dup {
		r.mu.Unlock()
		return nil, herr.Newf(ReasonConflict, "command %s is already registered", c.ID)
	}
	if c.Default != "" {
		for _, o := range r.cmds {
			if o.Scope == c.Scope && o.Default == c.Default {
				r.mu.Unlock()
				return nil, &ConflictError{Command: c.ID, Owner: o.ID, Scope: c.Scope, Chord: c.Default}
			}
		}
	}
	p := &c
	r.cmds[c.ID] = p
	r.mu.Unlock()
	r.onChange()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			if r.cmds[p.ID] == p {
				delete(r.cmds, p.ID)
			}
			r.mu.Unlock()
			r.onChange()
		})
	}, nil
}

// Register adds c as an effect of owner: unloading owner removes the command (a
// person's rebinding of it stays stored).
func (r *Registry) Register(owner *cordis.Context, c Command) error {
	_, err := owner.Effect("command "+c.ID, func() (cordis.Disposer, error) {
		remove, err := r.Add(c)
		if err != nil {
			return nil, err
		}
		return func() error { remove(); return nil }, nil
	})
	return err
}

// Commands are the registered commands, sorted by id.
func (r *Registry) Commands() []Command {
	r.mu.Lock()
	out := make([]Command, 0, len(r.cmds))
	for _, c := range r.cmds {
		out = append(out, *c)
	}
	r.mu.Unlock()
	slices.SortFunc(out, func(a, b Command) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

func held(scope string, c Chord) string { return scope + "\x00" + string(c) }

// resolve is who's bindings, sorted by id, and the command holding each chord
// of each scope. A rebound command never holds its default, so the commands are
// placed in two phases with no ordering between rebindings: first every command
// without a rebinding takes its default (registration keeps those apart), then
// every rebound command, in id order, takes its stored chord. Swaps and cycles
// of rebindings ("A to B's chord, B to A's") therefore resolve as stored. A
// stored chord that is held anyway (a command registered after the rebinding
// was stored has it as its default, or the stored keymap names one chord twice)
// is skipped: that command falls back to its default when that is free, else is
// unbound, so a scope never has a chord twice.
func (r *Registry) resolve(ctx context.Context, who access.Principal) ([]Binding, map[string]string) {
	cmds := r.Commands()
	km := r.keymap.Get(ctx, who)
	out := make([]Binding, len(cmds))
	holder := map[string]string{}
	var rebound []int
	for i, c := range cmds {
		out[i] = Binding{ID: c.ID, Scope: c.Scope, Default: c.Default}
		if want, ok := km[c.ID]; ok && want != c.Default {
			rebound = append(rebound, i)
			continue
		}
		if c.Default != "" {
			out[i].Chord = c.Default
			holder[held(c.Scope, c.Default)] = c.ID
		}
	}
	take := func(b *Binding, c Chord) bool {
		if c == "" {
			return true
		}
		if _, taken := holder[held(b.Scope, c)]; taken {
			return false
		}
		b.Chord = c
		holder[held(b.Scope, c)] = b.ID
		return true
	}
	var skipped []int
	for _, i := range rebound {
		if !take(&out[i], km[out[i].ID]) {
			skipped = append(skipped, i)
		}
	}
	for _, i := range skipped {
		take(&out[i], out[i].Default)
	}
	return out, holder
}

// Bindings are who's bindings in effect, sorted by id.
func (r *Registry) Bindings(ctx context.Context, who access.Principal) []Binding {
	b, _ := r.resolve(ctx, who)
	return b
}

// Rebind gives command id the chord chord for who. An unknown id is
// ui/keys-unknown; a malformed or browser-kept chord is ui/keys-invalid; a chord
// another command of the same scope has for who is a *ConflictError
// (ui/keys-conflict) naming that command. Rebinding to the default drops the
// rebinding. The stored keymap is unchanged when it fails.
func (r *Registry) Rebind(ctx context.Context, who access.Principal, id, chord string) error {
	c, err := ParseChord(chord)
	if err != nil {
		return err
	}
	return r.store(ctx, who, id, c, false)
}

// Reset returns command id to its default for who. While another command of the
// scope holds that default for who (it was rebound onto it), the reset is a
// *ConflictError naming that command and the stored keymap is unchanged.
func (r *Registry) Reset(ctx context.Context, who access.Principal, id string) error {
	return r.store(ctx, who, id, "", true)
}

func (r *Registry) store(ctx context.Context, who access.Principal, id string, c Chord, reset bool) error {
	r.bind.Lock()
	defer r.bind.Unlock()
	r.mu.Lock()
	cmd, ok := r.cmds[id]
	var scope string
	var def Chord
	if ok {
		scope, def = cmd.Scope, cmd.Default
	}
	r.mu.Unlock()
	if !ok {
		return herr.Newf(ReasonUnknown, "command %q is not registered", id)
	}
	if reset {
		c = def
	}
	if c != "" {
		_, holder := r.resolve(ctx, who)
		if owner, taken := holder[held(scope, c)]; taken && owner != id {
			return &ConflictError{Command: id, Owner: owner, Scope: scope, Chord: c}
		}
	}
	km := maps.Clone(r.keymap.Get(ctx, who))
	if km == nil {
		km = Keymap{}
	}
	if c == def {
		if _, had := km[id]; !had {
			return nil
		}
		delete(km, id)
	} else {
		km[id] = c
	}
	return r.keymap.Set(ctx, who, km)
}

// RebindForm is the rebinding form action: FieldCommand names the command and
// FieldChord its new chord; an empty chord resets the command to its default.
// It fails as Rebind does, and a form without a command is ui/keys-invalid.
func (r *Registry) RebindForm(ctx context.Context, who access.Principal, form url.Values) error {
	id := strings.TrimSpace(form.Get(FieldCommand))
	if id == "" {
		return herr.Newf(ReasonInvalid, "the rebinding form has no %s field", FieldCommand)
	}
	chord := strings.TrimSpace(form.Get(FieldChord))
	if chord == "" {
		return r.Reset(ctx, who, id)
	}
	return r.Rebind(ctx, who, id, chord)
}

// table is the #ui-keys JSON.
type table struct {
	Version  int       `json:"version"`
	Commands []Binding `json:"commands"`
}

var tableView = ui.Register[string]("keys.table", template.Must(ui.Template("keys").Parse(
	`{{define "keys.table"}}{{.}}{{end}}`)))

// JSON is the #ui-keys table for who: the version and who's bindings, sorted by
// id.
func (r *Registry) JSON(ctx context.Context, who access.Principal) ([]byte, error) {
	b := r.Bindings(ctx, who)
	return json.Marshal(table{Version: TableVersion, Commands: b})
}

// Table is the content of #ui-keys for rq's principal: the JSON, as HTML text
// (the stream script reads the element's textContent).
func (r *Registry) Table(ctx context.Context, rq ui.Req) (ui.SafeHTML, error) {
	raw, err := r.JSON(ctx, access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID})
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return tableView.HTML(rq, string(raw))
}
