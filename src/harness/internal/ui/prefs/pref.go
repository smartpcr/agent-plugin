package prefs

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// FormField is the form field a preference's value is read from: the value of a
// scalar or list preference ("value=280"), or the prefix of a struct
// preference's fields ("value.theme=dark"). Other fields (the form token) are
// ignored.
const FormField = "value"

// Pref is a typed handle on one declared preference: one value per principal.
// The zero Pref reads its zero Default and refuses Set.
type Pref[T any] struct {
	Name    string
	Default T
	h       *handle[T]
}

// Keyed is a typed handle on a preference with one value per principal and
// caller-given key (a workspace root, an element key).
type Keyed[T any] struct {
	Name    string
	Default T
	h       *handle[T]
}

// formOf is the form shape of a preference: its value under FormField.
type formOf[T any] struct {
	Value T `json:"value"`
}

type handle[T any] struct {
	s     *Store
	d     *decl
	name  string
	tname string
	typ   *schema.Type
	form  *schema.Type
	def   json.RawMessage
	keyed bool
}

// Define declares name on s with default def, until s ends: for a store a
// component owns itself. A component that uses the shared store calls Declare.
func Define[T any](s *Store, name string, def T) (Pref[T], error) {
	h, err := define(s, name, def, false)
	if err != nil {
		return Pref[T]{}, err
	}
	return Pref[T]{Name: name, Default: def, h: h}, nil
}

// DefineKeyed is Define for a Keyed preference.
func DefineKeyed[T any](s *Store, name string, def T) (Keyed[T], error) {
	h, err := define(s, name, def, true)
	if err != nil {
		return Keyed[T]{}, err
	}
	return Keyed[T]{Name: name, Default: def, h: h}, nil
}

// Declare declares name on the store under Key with default def, as an effect
// of owner: unloading owner frees the name (stored values stay). T's shape comes
// from the schema package, and def must be a valid T. The owner injects Key.
func Declare[T any](owner *cordis.Context, name string, def T) (Pref[T], error) {
	h, err := declare(owner, name, def, false)
	if err != nil {
		return Pref[T]{}, err
	}
	return Pref[T]{Name: name, Default: def, h: h}, nil
}

// DeclareKeyed is Declare for a Keyed preference.
func DeclareKeyed[T any](owner *cordis.Context, name string, def T) (Keyed[T], error) {
	h, err := declare(owner, name, def, true)
	if err != nil {
		return Keyed[T]{}, err
	}
	return Keyed[T]{Name: name, Default: def, h: h}, nil
}

func declare[T any](owner *cordis.Context, name string, def T, keyed bool) (*handle[T], error) {
	s, err := Key.Get(owner)
	if err != nil {
		return nil, err
	}
	var h *handle[T]
	_, err = owner.Effect("pref "+name, func() (cordis.Disposer, error) {
		var err error
		if h, err = define(s, name, def, keyed); err != nil {
			return nil, err
		}
		return func() error { s.forget(name, h.d); return nil }, nil
	})
	return h, err
}

func define[T any](s *Store, name string, def T, keyed bool) (*handle[T], error) {
	if s == nil {
		return nil, herr.Newf(ReasonInvalid, "preference %q: no store", name)
	}
	tname := reflect.TypeFor[T]().String()
	typ, err := schema.Of[T]()
	if err != nil {
		return nil, herr.Wrap(ReasonInvalid, err, "preference "+name+" of type "+tname)
	}
	form, err := schema.Of[formOf[T]]()
	if err != nil {
		return nil, herr.Wrap(ReasonInvalid, err, "preference "+name+" of type "+tname)
	}
	h := &handle[T]{s: s, name: name, tname: tname, typ: typ, form: form, keyed: keyed}
	if h.def, err = h.encode(def); err != nil {
		return nil, herr.Wrap(ReasonInvalid, err, "the default of preference "+name)
	}
	h.d = &decl{typ: tname, keyed: keyed, setForm: h.setForm}
	if err := s.declare(name, h.d); err != nil {
		return nil, err
	}
	return h, nil
}

// encode is v as stored JSON, checked against T's shape and its Validate.
func (h *handle[T]) encode(v T) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if issues := h.typ.Decode(raw, new(T)); len(issues) > 0 {
		return nil, issues
	}
	return raw, nil
}

func (h *handle[T]) dflt() T {
	var v T
	_ = json.Unmarshal(h.def, &v) // h.def was encoded from a valid T
	return v
}

func (h *handle[T]) get(who access.Principal, key string) T {
	if h == nil {
		var zero T
		return zero
	}
	if h.keyed && key == "" {
		return h.dflt()
	}
	row := rowKey(who, h.name, key, h.keyed)
	raw, ok, err := h.s.get(row)
	if err == nil && !ok {
		return h.dflt()
	}
	if err == nil {
		var v T
		issues := h.typ.Decode(raw, &v)
		if len(issues) == 0 {
			return v
		}
		err = issues
	}
	h.s.report(row, raw, h.tname, err)
	return h.dflt()
}

func (h *handle[T]) set(ctx context.Context, who access.Principal, key string, v T) error {
	if h == nil {
		return herr.New(ReasonUnknown, "an undeclared preference")
	}
	if !h.s.holds(h.name, h.d) {
		return herr.Newf(ReasonUnknown, "preference %q is not declared", h.name)
	}
	if h.keyed && key == "" {
		return herr.Newf(ReasonInvalid, "keyed preference %q needs a key", h.name)
	}
	raw, err := h.encode(v)
	if err != nil {
		return herr.Wrap(ReasonInvalid, err, "preference "+h.name)
	}
	return h.s.put(ctx, rowKey(who, h.name, key, h.keyed), raw)
}

// decode reads a T from the FormField fields of form, by the kinds T declares.
func (h *handle[T]) decode(form url.Values) (T, error) {
	var zero T
	if h == nil {
		return zero, herr.New(ReasonUnknown, "an undeclared preference")
	}
	vals := url.Values{}
	for k, vs := range form {
		if k == FormField || strings.HasPrefix(k, FormField+".") {
			vals[k] = vs
		}
	}
	var w formOf[T]
	if issues := h.form.DecodeForm(vals, &w); len(issues) > 0 {
		return zero, herr.Wrap(ReasonInvalid, issues, "preference "+h.name)
	}
	if _, err := h.encode(w.Value); err != nil {
		return zero, herr.Wrap(ReasonInvalid, err, "preference "+h.name)
	}
	return w.Value, nil
}

// setForm is decode then set: the stored value is unchanged when it fails.
func (h *handle[T]) setForm(ctx context.Context, who access.Principal, key string, form url.Values) error {
	v, err := h.decode(form)
	if err != nil {
		return err
	}
	return h.set(ctx, who, key, v)
}

// Get is who's value: the stored one, or Default when there is none or the
// stored one is not a valid T (reported to the store's log once).
func (p Pref[T]) Get(_ context.Context, who access.Principal) T { return p.h.get(who, "") }

// Set stores v as who's value and reports the change. A value that is not a
// valid T is ui/pref-invalid; a handle whose declaration has ended is
// ui/pref-unknown.
func (p Pref[T]) Set(ctx context.Context, who access.Principal, v T) error {
	return p.h.set(ctx, who, "", v)
}

// Decode reads a value from a form (FormField) without storing it: a value that
// does not read as a valid T is ui/pref-invalid.
func (p Pref[T]) Decode(form url.Values) (T, error) { return p.h.decode(form) }

// SetForm is Decode then Set: the stored value is unchanged when it fails.
func (p Pref[T]) SetForm(ctx context.Context, who access.Principal, form url.Values) error {
	return p.h.setForm(ctx, who, "", form)
}

// Get is who's value for key, as Pref.Get; an empty key reads Default.
func (k Keyed[T]) Get(_ context.Context, who access.Principal, key string) T {
	return k.h.get(who, key)
}

// Set stores v as who's value for key, as Pref.Set; an empty key is
// ui/pref-invalid.
func (k Keyed[T]) Set(ctx context.Context, who access.Principal, key string, v T) error {
	return k.h.set(ctx, who, key, v)
}

// Decode is Pref.Decode.
func (k Keyed[T]) Decode(form url.Values) (T, error) { return k.h.decode(form) }

// SetForm is Decode then Set.
func (k Keyed[T]) SetForm(ctx context.Context, who access.Principal, key string, form url.Values) error {
	return k.h.setForm(ctx, who, key, form)
}
