// Package settingspage saves the settings fields that need a restart in two
// steps (C236, DH-D-UISET-10, ui-settings-plugins.md §6.2 step 6):
// POST /settings/{entry}/preview composes the candidate tree with
// config.Service.Candidate, writes nothing and answers a dialog naming every
// entry that would restart; POST /settings/{entry}/apply applies the same
// fields with config.Service.Apply at the revision the preview was taken at. A
// stale revision is 409 and leaves the layer file unchanged. Only a field a
// written card offers and marks Restart may be posted; any other form key is
// refused.
package settingspage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Route names and patterns of the two steps (§6.2).
const (
	PreviewRoute = "settings.preview"
	ApplyRoute   = "settings.apply"
	PreviewPath  = "POST /settings/{entry}/preview"
	ApplyPath    = "POST /settings/{entry}/apply"
	// RevisionKey is the form key carrying the revision the preview was taken at.
	RevisionKey = "revision"
)

// Field is one field a written card offers. Path is "config.<field>[.<field>...]";
// Restart marks a field saved by preview then apply.
type Field struct {
	Path    string
	Restart bool
}

// Card is a written card: the entry it edits and the fields it offers.
type Card struct {
	Entry  string
	Fields []Field
}

// Config is the part of config.Service the two steps use.
type Config interface {
	Current() *config.Snapshot
	Candidate(config.Edit) (*config.Snapshot, error)
	Apply(context.Context, config.Edit) (string, error)
}

// Page serves the two routes over cfg for the cards.
type Page struct {
	cfg   Config
	cards map[string]Card
}

// New is the page over cfg with a card per entry; a later card for the same
// entry replaces an earlier one.
func New(cfg Config, cards ...Card) *Page {
	p := &Page{cfg: cfg, cards: map[string]Card{}}
	for _, c := range cards {
		p.cards[c.Entry] = c
	}
	return p
}

// Mount registers the two routes on mux.
func (p *Page) Mount(mux *http.ServeMux) {
	mux.HandleFunc(PreviewPath, p.Preview)
	mux.HandleFunc(ApplyPath, p.Apply)
}

// Dialog is what the preview answers: the revision the apply must carry, the
// posted fields and every entry that would restart.
type Dialog struct {
	Entry    string
	Revision string
	Action   string
	Fields   []Posted
	Restarts []string
}

// Posted is one posted field and its value as sent.
type Posted struct{ Path, Value string }

var dialogView = ui.Register[Dialog]("settingspage.restart", template.Must(ui.Template("settingspage.restart").Parse(
	`<dialog class="restart-preview" open aria-labelledby="restart-title">`+
		`<h2 id="restart-title">{{t "settings.restart.title"}}</h2>`+
		`{{if .Restarts}}<ul class="restarts">{{range .Restarts}}<li>{{.}}</li>{{end}}</ul>{{else}}<p>{{t "settings.restart.none"}}</p>{{end}}`+
		`<form method="post" action="{{.Action}}">`+
		`<input type="hidden" name="revision" value="{{.Revision}}">`+
		`{{range .Fields}}<input type="hidden" name="{{.Path}}" value="{{.Value}}">{{end}}`+
		`<button type="submit">{{t "settings.restart.apply"}}</button>`+
		`<button type="submit" formmethod="dialog">{{t "kit.cancel"}}</button>`+
		`</form></dialog>`)))

// Preview composes the candidate of the posted fields and writes nothing.
func (p *Page) Preview(w http.ResponseWriter, r *http.Request) {
	entry, edit, posted, err := p.edit(r)
	if err != nil {
		fail(w, err)
		return
	}
	cand, err := p.cfg.Candidate(edit)
	if err != nil {
		fail(w, err)
		return
	}
	if err := cand.Report.Err(); err != nil {
		fail(w, herr.Wrap(config.ReasonRejected, err, "edit rejected"))
		return
	}
	var current *config.Report
	if snap := p.cfg.Current(); snap != nil {
		current = snap.Report
	}
	d := Dialog{Entry: entry, Revision: edit.Revision, Action: "/settings/" + entry + "/apply", Fields: posted,
		Restarts: Restarts(current, cand.Report)}
	html, err := dialogView.HTML(web.EnvOf(r), d)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(html.String()))
}

// Apply applies the posted fields at the revision the preview was taken at and
// answers the new revision.
func (p *Page) Apply(w http.ResponseWriter, r *http.Request) {
	_, edit, _, err := p.edit(r)
	if err != nil {
		fail(w, err)
		return
	}
	rev, err := p.cfg.Apply(r.Context(), edit)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{RevisionKey: rev})
}

// errRefused is a request without a revision or naming a field the entry's
// card does not offer for a restart.
var errRefused = errors.New("settingspage: refused")

// edit is the config edit the request posts: one merge of every posted field
// into the entry's config, at the posted revision.
func (p *Page) edit(r *http.Request) (string, config.Edit, []Posted, error) {
	entry := r.PathValue("entry")
	card, ok := p.cards[entry]
	if !ok {
		return entry, config.Edit{}, nil, fmt.Errorf("%w: entry %q has no written card", errRefused, entry)
	}
	if err := r.ParseForm(); err != nil {
		return entry, config.Edit{}, nil, fmt.Errorf("%w: %v", errRefused, err)
	}
	revision := r.PostForm.Get(RevisionKey)
	if revision == "" {
		return entry, config.Edit{}, nil, fmt.Errorf("%w: no revision", errRefused)
	}
	keys := make([]string, 0, len(r.PostForm))
	for k := range r.PostForm {
		if k != RevisionKey {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return entry, config.Edit{}, nil, fmt.Errorf("%w: no field", errRefused)
	}
	slices.Sort(keys)
	patch := map[string]any{}
	posted := make([]Posted, 0, len(keys))
	for _, k := range keys {
		i := slices.IndexFunc(card.Fields, func(f Field) bool { return f.Path == k })
		if i < 0 {
			return entry, config.Edit{}, nil, fmt.Errorf("%w: unknown key %q for %s", errRefused, k, entry)
		}
		if !card.Fields[i].Restart {
			return entry, config.Edit{}, nil, fmt.Errorf("%w: field %q of %s is not marked Restart", errRefused, k, entry)
		}
		steps, ok := strings.CutPrefix(k, "config.")
		if !ok || steps == "" {
			return entry, config.Edit{}, nil, fmt.Errorf("%w: field %q is not a config field", errRefused, k)
		}
		v := r.PostForm.Get(k)
		if err := put(patch, strings.Split(steps, "."), value(v)); err != nil {
			return entry, config.Edit{}, nil, err
		}
		posted = append(posted, Posted{Path: k, Value: v})
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return entry, config.Edit{}, nil, err
	}
	return entry, config.Edit{Revision: revision, Ops: []loader.Op{{Kind: loader.OpMerge, ID: entry, Patch: raw}}}, posted, nil
}

// value is v itself when it is JSON, else v as a JSON string.
func value(v string) json.RawMessage {
	if json.Valid([]byte(v)) {
		return json.RawMessage(v)
	}
	b, _ := json.Marshal(v)
	return b
}

// put sets steps of m to v, making the mappings on the way; a field posted
// together with a field inside it is refused.
func put(m map[string]any, steps []string, v json.RawMessage) error {
	for _, s := range steps[:len(steps)-1] {
		next, ok := m[s].(map[string]any)
		if !ok {
			if _, taken := m[s]; taken {
				return fmt.Errorf("%w: field %q is posted with a field inside it", errRefused, s)
			}
			next = map[string]any{}
			m[s] = next
		}
		m = next
	}
	last := steps[len(steps)-1]
	if _, taken := m[last]; taken {
		return fmt.Errorf("%w: field %q is posted with a field inside it", errRefused, last)
	}
	m[last] = v
	return nil
}

// Restarts are the ids of the entries the candidate composes differently from
// the current tree, adds or removes, in tree order: the entries applying it
// restarts.
func Restarts(current, candidate *config.Report) []string {
	before := map[string]config.PreviewEntry{}
	if current != nil {
		for _, e := range current.Entries() {
			before[e.ID] = e
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range candidate.Entries() {
		seen[e.ID] = true
		if b, ok := before[e.ID]; !ok || !same(b, e) {
			out = append(out, e.ID)
		}
	}
	if current != nil {
		for _, e := range current.Entries() {
			if !seen[e.ID] {
				out = append(out, e.ID)
			}
		}
	}
	return out
}

// same reports whether a and b compose the same entry; which layer supplied a
// value, or where it was written, restarts nothing.
func same(a, b config.PreviewEntry) bool {
	a.Fields, b.Fields, a.Layer, b.Layer, a.At, b.At = nil, nil, "", "", "", ""
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// fail answers err: 409 for a stale revision, 400 for a refused request and 422
// for an edit the config service refuses otherwise.
func fail(w http.ResponseWriter, err error) {
	code := http.StatusUnprocessableEntity
	switch {
	case errors.Is(err, errRefused):
		code = http.StatusBadRequest
	case herr.Has(err, config.ReasonStale):
		code = http.StatusConflict
	}
	http.Error(w, err.Error(), code)
}
