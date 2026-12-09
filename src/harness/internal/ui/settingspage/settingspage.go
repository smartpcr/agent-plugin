// Package settingspage saves the settings fields that need a restart in two
// steps (C236, DH-D-UISET-10, ui-settings-plugins.md §6.2 step 6):
// POST /settings/{entry}/preview composes the candidate tree with
// config.Service.Candidate, writes nothing and answers a dialog naming every
// entry that would restart; POST /settings/{entry}/apply applies the same
// fields with config.Service.Apply at the revision the preview was taken at. A
// stale revision is 409 and leaves the layer file unchanged.
//
// Both routes are registered through web.Routes (ui.settings does), so the
// pipeline admits them: the owner's only, with the same-origin and form-token
// checks of every change, and a strict form, so a form key the routes do not
// declare is refused. A field must be one a written card offers and marks
// Restart; any other is refused.
package settingspage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The two steps are one route, RouteName at Pattern, StepParam naming the
// step: /settings/{entry}/preview and /settings/{entry}/apply (§6.2). One
// wildcard pattern is less specific than every literal settings route
// (permission.set's /settings/permissions/{sid} among them), so it conflicts
// with none; any other step is 404. Both parameters are opaque.
const (
	RouteName   = "settings.restart"
	EntryParam  = "entry"
	StepParam   = "step"
	Pattern     = "/settings/{" + EntryParam + "}/{" + StepParam + "}"
	StepPreview = "preview"
	StepApply   = "apply"
)

// Field is one field a written card offers. Path is "config.<field>[.<field>...]";
// Restart marks a field saved by preview then apply.
type Field struct {
	Path    string
	Restart bool
}

// Card is a written card: the component whose entries it edits (its catalogue
// name, so every entry of that component in the tree takes the card) and the
// fields it offers.
type Card struct {
	Entry  string
	Fields []Field
}

// written are the cards features offer through Offer.
var written struct {
	sync.Mutex
	cards map[string]Card
}

// Offer adds written cards, each replacing an earlier card of its entry; a
// feature whose entry has fields that need a restart offers its card at init.
func Offer(cards ...Card) {
	written.Lock()
	defer written.Unlock()
	if written.cards == nil {
		written.cards = map[string]Card{}
	}
	for _, c := range cards {
		written.cards[c.Entry] = c
	}
}

// Written are the offered cards, by entry.
func Written() []Card {
	written.Lock()
	defer written.Unlock()
	out := make([]Card, 0, len(written.cards))
	for _, c := range written.cards {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b Card) int { return strings.Compare(a.Entry, b.Entry) })
	return out
}

// Config is the part of config.Service the two steps use.
type Config interface {
	Current() *config.Snapshot
	Candidate(config.Edit) (*config.Snapshot, error)
	Apply(context.Context, config.Edit) (string, error)
	Catalog() config.Catalog
}

// Deps are what the routes read on each request: the config service, false
// while none runs, and the written cards.
type Deps struct {
	Config func() (Config, bool)
	Cards  func() []Card
}

// restartForm is both steps' form: the revision the preview was taken at and
// the posted fields, Field[i] set to Value[i]. The pipeline decodes it
// strictly, so any other key is refused.
type restartForm struct {
	Revision string   `json:"revision" dsh:"min=1"`
	Field    []string `json:"field"`
	Value    []string `json:"value"`
}

// Routes are the two steps over d, the owner's.
func Routes(d Deps) []web.Route {
	return []web.Route{{Name: RouteName, Method: http.MethodPost, Pattern: Pattern, Kind: web.Action,
		Access: access.On(access.Opaque(EntryParam), access.Opaque(StepParam)), Form: &restartForm{},
		Handle: owner(func(rq *web.Request) web.Response {
			switch rq.Param(StepParam) {
			case StepPreview:
				return d.preview(rq)
			case StepApply:
				return d.apply(rq)
			}
			return &web.Problem{Status: http.StatusNotFound, Detail: "no such settings step"}
		})}}
}

func owner(next func(*web.Request) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "settings are the owner's"}
		}
		return next(rq)
	}
}

// Dialog is what the preview answers: the revision and form token the apply
// carries, the posted fields, every entry that would restart and the id of the
// preview request.
type Dialog struct {
	Entry    string
	Revision string
	Token    string
	Request  string
	Action   string
	Fields   []Posted
	Restarts []string
}

// Posted is one posted field and its value as sent.
type Posted struct{ Path, Value string }

// Applied is what apply answers: the revision the layers are at now.
type Applied struct{ Entry, Revision string }

var (
	dialogView = ui.Register[Dialog]("settingspage.restart", template.Must(ui.Template("settingspage.restart").Parse(
		`<dialog class="restart-preview" open aria-labelledby="restart-title" data-request="{{.Request}}">`+
			`<h2 id="restart-title">{{t "settings.restart.title"}}</h2>`+
			`{{if .Restarts}}<ul class="restarts">{{range .Restarts}}<li>{{.}}</li>{{end}}</ul>{{else}}<p>{{t "settings.restart.none"}}</p>{{end}}`+
			`<form method="post" action="{{.Action}}" hx-post="{{.Action}}">`+
			`<input type="hidden" name="_token" value="{{.Token}}">`+
			`<input type="hidden" name="revision" value="{{.Revision}}">`+
			`{{range .Fields}}<input type="hidden" name="field" value="{{.Path}}"><input type="hidden" name="value" value="{{.Value}}">{{end}}`+
			`<button type="submit">{{t "settings.restart.apply"}}</button></form>`+
			// Cancel is its own native dialog form: htmx intercepts every submit
			// of the hx-post form above and would keep the dialog open.
			`<form method="dialog" class="restart-cancel"><button type="submit">{{t "kit.cancel"}}</button></form>`+
			`</dialog>`)))
	appliedView = ui.Register[Applied]("settingspage.applied", template.Must(ui.Template("settingspage.applied").Parse(
		`<p class="restart-applied" data-entry="{{.Entry}}" data-revision="{{.Revision}}">{{t "settings.live.pending"}}</p>`)))
	formsView = ui.Register[forms]("settingspage.cards", template.Must(ui.Template("settingspage.cards").Parse(
		`{{range .Forms}}{{$e := .Elem}}<section class="settings-card restart-card" id="{{$e}}" data-entry="{{.ID}}"><h2><code>{{.ID}}</code></h2>`+
			`<form method="post" action="{{.Action}}" hx-post="{{.Action}}" hx-target="#{{$e}}-preview" hx-swap="innerHTML">`+
			`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="revision" value="{{.Revision}}">`+
			`{{range $i, $f := .Fields}}<p><label for="{{$e}}-{{$i}}"><code>{{$f.Path}}</code></label>`+
			`<input type="hidden" name="field" value="{{$f.Path}}"><input id="{{$e}}-{{$i}}" name="value" value="{{$f.Value}}" inputmode="numeric"></p>{{end}}`+
			`<button type="submit" class="k-button" data-size="sm" id="{{$e}}-preview-open">{{t "settings.live.save"}}</button></form>`+
			`<div id="{{$e}}-preview"></div></section>{{end}}`)))
)

// Form is one written card drawn for one entry: its Restart fields with their
// composed values, posted to the entry's preview.
type Form struct {
	Elem, ID, Action, Token, Revision string
	Fields                            []Posted
}

type forms struct{ Forms []Form }

// Forms draws the written cards for every enabled entry of cfg's current tree
// whose component takes one, in tree order; nothing when none does.
func Forms(rq ui.Req, cfg Config, cards []Card) (ui.SafeHTML, error) {
	var snap *config.Snapshot
	if cfg != nil {
		snap = cfg.Current()
	}
	if snap == nil || snap.Report == nil {
		return ui.SafeHTML{}, nil
	}
	var fs forms
	for _, e := range snap.Report.Entries() {
		at := slices.IndexFunc(cards, func(c Card) bool { return c.Entry == e.Name })
		if e.Group || e.Disabled || at < 0 {
			continue
		}
		f := Form{Elem: fmt.Sprintf("restart-card-%d", len(fs.Forms)), ID: e.ID, Token: rq.FormToken, Revision: snap.Revision,
			Action: "/settings/" + url.PathEscape(e.ID) + "/" + StepPreview}
		for _, fl := range cards[at].Fields {
			if fl.Restart {
				f.Fields = append(f.Fields, Posted{Path: fl.Path, Value: composed(e.Config, fl.Path)})
			}
		}
		fs.Forms = append(fs.Forms, f)
	}
	if len(fs.Forms) == 0 {
		return ui.SafeHTML{}, nil
	}
	return formsView.HTML(rq, fs)
}

// composed is the JSON text of the field at path ("config.a.b") of an entry's
// composed config, "" when it is not set.
func composed(cfg json.RawMessage, path string) string {
	steps, ok := strings.CutPrefix(path, "config.")
	if !ok {
		return ""
	}
	raw := cfg
	for _, s := range strings.Split(steps, ".") {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return ""
		}
		if raw, ok = m[s]; !ok {
			return ""
		}
	}
	return string(raw)
}

func (d Deps) preview(rq *web.Request) web.Response {
	cfg, entry, edit, posted, bad := d.edit(rq)
	if bad != nil {
		return bad
	}
	cand, err := cfg.Candidate(edit)
	if err != nil {
		return problem(err)
	}
	if err := cand.Report.Err(); err != nil {
		return problem(herr.Wrap(config.ReasonRejected, err, "edit rejected"))
	}
	var current *config.Report
	if snap := cfg.Current(); snap != nil {
		current = snap.Report
	}
	return web.View(dialogView, Dialog{Entry: entry, Revision: edit.Revision, Token: rq.Env().FormToken, Request: rq.RequestID(),
		Action: "/settings/" + entry + "/" + StepApply, Fields: posted, Restarts: Restarts(cfg.Catalog(), current, cand.Report)})
}

func (d Deps) apply(rq *web.Request) web.Response {
	cfg, entry, edit, _, bad := d.edit(rq)
	if bad != nil {
		return bad
	}
	rev, err := cfg.Apply(rq.Context(), edit)
	if err != nil {
		return problem(err)
	}
	return web.View(appliedView, Applied{Entry: entry, Revision: rev})
}

// refused is a 400 naming why.
func refused(format string, args ...any) *web.Problem {
	return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: fmt.Sprintf(format, args...)}
}

// edit is the config edit the request posts: one merge of every posted field
// into the entry's config, at the posted revision.
func (d Deps) edit(rq *web.Request) (Config, string, config.Edit, []Posted, web.Response) {
	entry := rq.Param(EntryParam)
	var cfg Config
	ok := d.Config != nil
	if ok {
		cfg, ok = d.Config()
	}
	if !ok || cfg == nil {
		return nil, entry, config.Edit{}, nil, &web.Problem{Status: http.StatusServiceUnavailable, Code: web.CodeInternal, Detail: "no config service"}
	}
	var name string
	if snap := cfg.Current(); snap != nil && snap.Report != nil {
		for _, e := range snap.Report.Entries() {
			if e.ID == entry && !e.Group {
				name = e.Name
			}
		}
	}
	if name == "" {
		return nil, entry, config.Edit{}, nil, refused("no entry %q in the composed tree", entry)
	}
	var card Card
	found := false
	if d.Cards != nil {
		for _, c := range d.Cards() {
			if c.Entry == name {
				card, found = c, true
			}
		}
	}
	if !found {
		return nil, entry, config.Edit{}, nil, refused("entry %q (%s) has no written card", entry, name)
	}
	f, bad := web.FormAs[*restartForm](rq)
	if bad != nil {
		return nil, entry, config.Edit{}, nil, bad
	}
	if len(f.Field) == 0 {
		return nil, entry, config.Edit{}, nil, refused("no field")
	}
	if len(f.Field) != len(f.Value) {
		return nil, entry, config.Edit{}, nil, refused("%d fields with %d values", len(f.Field), len(f.Value))
	}
	patch := map[string]any{}
	posted := make([]Posted, 0, len(f.Field))
	for i, k := range f.Field {
		at := slices.IndexFunc(card.Fields, func(fl Field) bool { return fl.Path == k })
		if at < 0 {
			return nil, entry, config.Edit{}, nil, refused("unknown key %q for %s", k, entry)
		}
		if !card.Fields[at].Restart {
			return nil, entry, config.Edit{}, nil, refused("field %q of %s is not marked Restart", k, entry)
		}
		steps, ok := strings.CutPrefix(k, "config.")
		if !ok || steps == "" {
			return nil, entry, config.Edit{}, nil, refused("field %q is not a config field", k)
		}
		// an empty input of a drawn card leaves its field as it is
		if f.Value[i] == "" {
			continue
		}
		if msg := put(patch, strings.Split(steps, "."), value(f.Value[i])); msg != "" {
			return nil, entry, config.Edit{}, nil, refused("%s", msg)
		}
		posted = append(posted, Posted{Path: k, Value: f.Value[i]})
	}
	if len(posted) == 0 {
		return nil, entry, config.Edit{}, nil, refused("no field has a value")
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return nil, entry, config.Edit{}, nil, problem(err)
	}
	return cfg, entry, config.Edit{Revision: f.Revision, Ops: []loader.Op{{Kind: loader.OpMerge, ID: entry, Patch: raw}}}, posted, nil
}

// value is v itself when it is JSON, else v as a JSON string.
func value(v string) json.RawMessage {
	if json.Valid([]byte(v)) {
		return json.RawMessage(v)
	}
	b, _ := json.Marshal(v)
	return b
}

// put sets steps of m to v, making the mappings on the way; it names the
// conflict when a field is posted twice or together with a field inside it.
func put(m map[string]any, steps []string, v json.RawMessage) string {
	for _, s := range steps[:len(steps)-1] {
		next, ok := m[s].(map[string]any)
		if !ok {
			if _, taken := m[s]; taken {
				return fmt.Sprintf("field %q is posted with a field inside it", s)
			}
			next = map[string]any{}
			m[s] = next
		}
		m = next
	}
	last := steps[len(steps)-1]
	if _, taken := m[last]; taken {
		return fmt.Sprintf("field %q is posted twice or with a field inside it", last)
	}
	m[last] = v
	return ""
}

// Restarts are the ids, in tree order, of the entries applying the candidate
// restarts (P-20): those it composes differently from the current tree, adds or
// removes, closed over their dependents. An entry D is a dependent of a listed
// entry P when D injects (its component's Inject or its tree inject) a service
// S that P's catalogue item Provides, and S resolves to the same realm at D as
// at P; the rule repeats from each added entry. cat resolves names to items;
// nil adds no dependent.
func Restarts(cat config.Catalog, current, candidate *config.Report) []string {
	before := map[string]config.PreviewEntry{}
	if current != nil {
		for _, e := range current.Entries() {
			before[e.ID] = e
		}
	}
	listed := map[string]bool{}
	var queue []string
	seen := map[string]bool{}
	for _, e := range candidate.Entries() {
		seen[e.ID] = true
		if b, ok := before[e.ID]; !ok || !same(b, e) {
			listed[e.ID] = true
			queue = append(queue, e.ID)
		}
	}
	ns := nodes(cat, candidate.Tree)
	byID := map[string]node{}
	for _, n := range ns {
		byID[n.id] = n
	}
	for len(queue) > 0 {
		p, ok := byID[queue[0]]
		queue = queue[1:]
		if !ok {
			continue
		}
		for _, s := range p.provides {
			for _, d := range ns {
				if !listed[d.id] && slices.Contains(d.inject, s) && d.realms[s] == p.realms[s] {
					listed[d.id] = true
					queue = append(queue, d.id)
				}
			}
		}
	}
	var out []string
	for _, e := range candidate.Entries() {
		if listed[e.ID] {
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

// node is one enabled component entry of a tree: what it injects, what it
// provides and the realm each isolated service resolves to at it.
type node struct {
	id       string
	inject   []string
	provides []string
	realms   map[string]string
}

// nodes are the enabled component entries of tree, each with the realms its
// path isolates, as the loader builds them: a group's Isolate overlays its
// children's, the entry's own overlays that; a value "true" is the realm
// private to the entry that sets it ("S#<id>"), any other the shared realm
// "S@<value>", and no value the root realm ("").
func nodes(cat config.Catalog, tree []loader.EntryOptions) []node {
	var out []node
	var walk func(entries []loader.EntryOptions, parent string, realms map[string]string)
	walk = func(entries []loader.EntryOptions, parent string, realms map[string]string) {
		for _, e := range entries {
			if e.Disabled {
				continue
			}
			id := e.ID
			if parent != "" && id != "" {
				id = parent + loader.Separator + id
			}
			own := maps.Clone(realms)
			for s, v := range e.Isolate {
				if own == nil {
					own = map[string]string{}
				}
				if v == "true" {
					own[s] = s + "#" + id
				} else {
					own[s] = s + "@" + v
				}
			}
			if e.Group {
				walk(e.Children, id, own)
				continue
			}
			n := node{id: id, inject: slices.Clone(e.Inject), realms: own}
			if cat != nil {
				if item, err := cat.Lookup(e.Name); err == nil {
					n.provides = item.Provides
					if item.Component != nil {
						for _, dep := range item.Component.Inject() {
							n.inject = append(n.inject, dep.Name)
						}
					}
				}
			}
			out = append(out, n)
		}
	}
	walk(tree, "", nil)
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

// problem answers a refusal of the config service: 409 for a stale revision,
// 422 otherwise.
func problem(err error) web.Response {
	if herr.Has(err, config.ReasonStale) {
		return &web.Problem{Status: http.StatusConflict, Code: web.CodeSettingsConflict, Detail: err.Error()}
	}
	return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: err.Error()}
}
