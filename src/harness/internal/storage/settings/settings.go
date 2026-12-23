// Package settings is the live-settings form (DH-D-STORAGE-8): it lists what can be
// changed while the system runs, with where each value comes from, and applies an
// edit through boot's one edit path, config.Service (DH-D-BOOT-7), so a stale,
// invalid or shadowed edit changes nothing. It never opens a layer file for
// writing itself.
//
// This is the owner path only (NG-9): the routes and the page are DH-D-API-7 and
// DH-D-UISET-1, and reset, clear and the settled-reload announcement come with them.
package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Error codes of a refused edit.
const (
	// ReasonNotLive is an edit of a field that is not tagged dsh:"live".
	ReasonNotLive herr.Reason = "settings/not-live"
	// ReasonOverridden is an edit a higher layer shadows: it would not take effect.
	ReasonOverridden herr.Reason = "settings/overridden"
	// ReasonUnsaved is an edit that validated but could not be written.
	ReasonUnsaved herr.Reason = "settings/unsaved"
)

// Secret is the presence marker shown instead of a secret field's value.
const Secret = "<set>"

// DefaultLayer is the Layer of a field no layer sets: its value is the component's
// default.
const DefaultLayer = "default"

// Field is one live field of an entry: its path ("config.level"), its effective
// value (what the running component resolved: defaults applied, expressions
// evaluated), the layer that supplies it (DefaultLayer when none does), whether an
// expression computes it (an edit must then overwrite it), and whether it is a
// secret (Value is then the presence marker, or null when unset).
type Field struct {
	Path     string          `json:"path"`
	Value    json.RawMessage `json:"value"`
	Layer    string          `json:"layer,omitempty"`
	Computed bool            `json:"computed,omitempty"`
	Secret   bool            `json:"secret,omitempty"`
	// Kind is the JSON type of the field's shape ("string", "boolean",
	// "integer", "number", "object", "array"), "" when the shape names none; a
	// form picks its control by it.
	Kind string `json:"kind,omitempty"`
}

// Entry is one entry of the tree with live fields.
type Entry struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Fields []Field `json:"fields"`
}

// Form is the live settings: the effective values, those the running tree was
// built from, and the revision of the layers on disk an edit is made against. When
// the files on disk differ from the effective ones (a change saved but not yet
// reloaded, still being applied, or rejected), Pending is set and Issues are what
// the disk's layers fail.
type Form struct {
	Revision string         `json:"revision"`
	Entries  []Entry        `json:"entries"`
	Pending  bool           `json:"pending,omitempty"`
	Issues   []loader.Issue `json:"issues,omitempty"`
}

// Status is the outcome of an edit.
type Status string

const (
	Applied    Status = "applied"
	Overridden Status = "overridden"
	Failed     Status = "failed"
	Unsaved    Status = "unsaved"
	Stale      Status = "stale"
)

// Result is the outcome of an edit: its status, the new revision once applied,
// the layer that shadows it when overridden, the positioned issues when it failed,
// and the coded error of every outcome but Applied.
type Result struct {
	Status   Status
	Revision string
	Layer    string
	Issues   []loader.Issue
	Err      error
}

// Service is the settings form over one config.Service.
type Service struct {
	config  *config.Service
	catalog config.Catalog
}

// New returns the form over cfg, reading config types from cat.
func New(cfg *config.Service, cat config.Catalog) *Service {
	return &Service{config: cfg, catalog: cat}
}

// Key is the running tree's live settings form; boot provides it once the
// validated reload runs, and the settings routes (DH-D-API-7) read it per request.
var Key = cordis.NewServiceKey[*Service]("storage.settings")

// Writable is the path of the layer an edit is written to (the user's settings
// file), or "" when the running tree has none.
func (s *Service) Writable() string { return s.config.Current().Writable() }

// Describe lists every entry with live fields at its effective value: what the
// running component resolved from the accepted tree (config.Service.Effective),
// never a draft on disk that was rejected or not yet reloaded, with the owning
// layer from the accepted tree's index.
func (s *Service) Describe() (*Form, error) {
	eff := s.config.Current()
	form := &Form{Revision: eff.Revision, Entries: []Entry{}}
	switch draft, err := s.config.Draft(); {
	case err != nil:
		form.Pending = true
		form.Issues = []loader.Issue{{Message: err.Error()}}
		var pe *loader.ParseError
		if errors.As(err, &pe) {
			form.Issues = pe.Issues
		}
	case draft.Revision != eff.Revision:
		form.Revision, form.Pending, form.Issues = draft.Revision, true, draft.Report.Issues
	}
	snap := eff
	for _, pe := range snap.Report.Entries() {
		if pe.Group || pe.ID == "" {
			continue
		}
		fields := s.liveFields(pe.Name)
		if len(fields) == 0 {
			continue
		}
		running, known := s.config.Effective(pe.ID)
		entry := Entry{ID: pe.ID, Name: pe.Name}
		for _, f := range fields {
			field := Field{Path: f.path, Secret: f.secret, Kind: f.kind, Value: json.RawMessage("null")}
			if ex, err := snap.Report.Explain(pe.ID, f.path); err == nil {
				field.Layer = ex.Layer
				field.Computed = holdsExpr(ex.Value)
				if len(ex.Value) > 0 && !known {
					field.Value = ex.Value
				}
			} else {
				field.Layer = DefaultLayer
			}
			if known {
				if v, ok := valueAt(running, f.path); ok {
					field.Value = v
				}
			}
			if f.secret && !bytes.Equal(field.Value, []byte("null")) {
				field.Value = json.RawMessage(`"` + Secret + `"`)
			}
			entry.Fields = append(entry.Fields, field)
		}
		form.Entries = append(form.Entries, entry)
	}
	return form, nil
}

// holdsExpr reports whether a composed value is an expression's source.
func holdsExpr(raw json.RawMessage) bool {
	return bytes.Contains(raw, []byte(`"$expr"`)) || bytes.Contains(raw, []byte("${{"))
}

// valueAt is the value at a "config.a.b" path of a resolved config.
func valueAt(config json.RawMessage, path string) (json.RawMessage, bool) {
	steps := strings.Split(path, ".")
	if len(steps) < 2 || steps[0] != "config" {
		return nil, false
	}
	v := config
	for _, step := range steps[1:] {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(v, &m); err != nil {
			return nil, false
		}
		next, ok := m[step]
		if !ok {
			return nil, false
		}
		v = next
	}
	return v, true
}

// Apply sets the entry's live field to value (JSON; null resets it: the writable
// layer's own setting of it is taken out, so the value below shows again, or the
// default when the writable layer inserted the entry), made against revision. It first checks the candidate, so a field error
// names the field and a shadowed edit is refused, then applies it through
// config.Service.Apply with the same operation and revision.
func (s *Service) Apply(ctx context.Context, revision, id, path string, value json.RawMessage) Result {
	return s.ApplyAll(ctx, revision, id, []Change{{Path: path, Value: value}})
}

// Change sets one live field of an entry: Path and Value are those of Apply.
type Change struct {
	Path  string
	Value json.RawMessage
}

// ApplyAll makes changes to one entry as a single edit against revision, each
// as Apply makes it: either all of them are written, or none is.
func (s *Service) ApplyAll(ctx context.Context, revision, id string, changes []Change) Result {
	snap, err := s.config.Draft()
	if err != nil {
		return Result{Status: Unsaved, Err: herr.Wrap(ReasonUnsaved, err, "read layers")}
	}
	var name string
	for _, pe := range snap.Report.Entries() {
		if pe.ID == id {
			name = pe.Name
		}
	}
	if name == "" {
		return failed(herr.Newf(ReasonNotLive, "%s: no such entry", id), loader.Issue{Path: id, Message: "no such entry"})
	}
	fields := s.liveFields(name)
	edit := config.Edit{Revision: revision}
	for _, c := range changes {
		// A path inside a live field ("config.kinds.telemetry.enabled" below the live
		// "config.kinds") edits that field: a live field's own fields are edited
		// through it.
		if !slices.ContainsFunc(fields, func(f liveField) bool { return f.path == c.Path || strings.HasPrefix(c.Path, f.path+".") }) {
			return failed(herr.Newf(ReasonNotLive, "%s.%s is not a live setting", id, c.Path), loader.Issue{Path: id + "." + c.Path, Message: "not a live setting"})
		}
		op, err := mergeOp(id, c.Path, c.Value)
		if err != nil {
			return failed(err, loader.Issue{Path: id + "." + c.Path, Message: err.Error()})
		}
		if bytes.Equal(bytes.TrimSpace(c.Value), []byte("null")) {
			r := s.reset(revision, id, c.Path, op)
			edit.Clear, edit.Ops = append(edit.Clear, r.Clear...), append(edit.Ops, r.Ops...)
			continue
		}
		edit.Ops = append(edit.Ops, op)
	}
	return s.edit(ctx, edit)
}

// reset is the edit resetting id's field at path: the writable layer's merges of
// it are cleared, and op (a null merge) is kept only when the writable layer still
// supplies the field, having inserted the entry.
func (s *Service) reset(revision, id, path string, op loader.Op) config.Edit {
	edit := config.Edit{Revision: revision, Clear: []config.Clear{{ID: id, Path: path}}}
	cand, err := s.config.Candidate(edit)
	if err != nil || cand.Report == nil {
		edit.Ops = []loader.Op{op}
		return edit
	}
	label, _ := cand.Report.Index.Owner(id, path)
	for _, l := range cand.Layers {
		if l.Writable && l.Label == label {
			edit.Ops = []loader.Op{op}
		}
	}
	return edit
}

func failed(err error, issue loader.Issue) Result {
	return Result{Status: Failed, Issues: []loader.Issue{issue}, Err: err}
}

// classify maps an error of config.Service to an outcome.
func classify(err error) Result {
	switch {
	case herr.Has(err, config.ReasonShadowed):
		r := Result{Status: Overridden, Err: herr.Wrap(ReasonOverridden, err, "edit shadowed")}
		var se *config.ShadowedError
		if errors.As(err, &se) && len(se.Fields) > 0 {
			r.Layer = se.Fields[0].Layer
		}
		return r
	case herr.Has(err, config.ReasonStale):
		return Result{Status: Stale, Err: err}
	case herr.Has(err, config.ReasonComputed):
		return Result{Status: Failed, Err: err}
	case herr.Has(err, config.ReasonRejected):
		var pe *loader.ParseError
		r := Result{Status: Failed, Err: err}
		if errors.As(err, &pe) {
			r.Issues = pe.Issues
		}
		return r
	}
	return Result{Status: Unsaved, Err: herr.Wrap(ReasonUnsaved, err, "edit not saved")}
}

// mergeOp is the merge operation setting the config field at path to value.
func mergeOp(id, path string, value json.RawMessage) (loader.Op, error) {
	steps := strings.Split(path, ".")
	if len(steps) < 2 || steps[0] != "config" {
		return loader.Op{}, herr.Newf(ReasonNotLive, "%s: only config fields are settings", path)
	}
	if !json.Valid(value) {
		return loader.Op{}, fmt.Errorf("%s: value is not JSON", path)
	}
	patch := json.RawMessage(bytes.Clone(value))
	for i := len(steps) - 1; i >= 1; i-- {
		wrapped, err := json.Marshal(map[string]json.RawMessage{steps[i]: patch})
		if err != nil {
			return loader.Op{}, err
		}
		patch = wrapped
	}
	return loader.Op{Kind: loader.OpMerge, ID: id, Patch: patch}, nil
}

type liveField struct {
	path   string
	secret bool
	kind   string
}

// liveFields lists the fields of name's config type tagged dsh:"live", nested
// structs included, from the type's derived shape (schema.Fields): a live field's
// own fields are edited through it, so they are not listed again. A config type
// the shape package cannot derive has no live field.
func (s *Service) liveFields(name string) []liveField {
	if s.catalog == nil {
		return nil
	}
	item, err := s.catalog.Lookup(name)
	if err != nil || item.Config == nil {
		return nil
	}
	typ, err := schema.ForType(item.Config)
	if err != nil {
		return nil
	}
	var out []liveField
	var live []string // pointers of the live fields listed, to skip what lies below them
	for f := range typ.Fields() {
		if !f.Live || slices.ContainsFunc(live, func(p string) bool { return strings.HasPrefix(f.Path, p+"/") }) {
			continue
		}
		live = append(live, f.Path)
		out = append(out, liveField{path: "config" + dotted(f.Path), secret: f.Secret, kind: f.Kind})
	}
	return out
}

// dotted spells a JSON Pointer the way a settings path does: "/inner/depth" is
// ".inner.depth".
func dotted(ptr string) string {
	unescape := strings.NewReplacer("~1", "/", "~0", "~")
	var b strings.Builder
	for _, step := range strings.Split(ptr, "/")[1:] {
		b.WriteByte('.')
		b.WriteString(unescape.Replace(step))
	}
	return b.String()
}
