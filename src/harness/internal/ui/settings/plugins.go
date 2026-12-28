package settings

import (
	"context"
	"fmt"
	"hash/fnv"
	"html/template"
	"io/fs"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
)

// The plugins section (DH-D-UISET-6, C135): every installed plugin with its
// state, supplying layer and granted capabilities, and the way to add one from
// a local directory. Adding is two steps: the inspection reads the directory
// and runs nothing, listing every capability the manifest requests, all
// unticked, with the digest of the bytes shown; the add then passes exactly the
// ticked subset and that digest to plugins.Manager, which refuses a directory
// whose bytes changed since. A ticked credential.use names the secret reference
// the credential is read from; the grant record refuses one left unmapped and a
// mapping whose credential is not granted. An installed plugin is re-approved
// the same way (its recorded directory inspected again, the ticked capabilities
// granted at the digest shown), restarted, or removed with its approved copy
// kept. The section also lists this installation's optional features (each
// top-level "x." group and the entries under it, DH-D-XMISC-6), and one route
// switches one on or off (P-161 (3)). No
// route installs from a registry, reads an index or updates a plugin
// (DH-T-UISET-17).

// PluginsRegion is the element every plugin form replaces with its answer.
const PluginsRegion = "settings-plugins"

// PluginRowsRegion is the element of the plugin cards and the optional
// features inside it, which the section's stream redraws.
const PluginRowsRegion = "plugins-rows"

// The plugin routes (ui-settings-plugins.md §6.2).
const (
	PluginsPath       = "/plugins"
	PluginInspectPath = PluginsPath + "/inspect"
	// PluginParam names an installed plugin in <PluginsPath>/{plugin}/grant,
	// /restart and /remove.
	PluginParam = "plugin"
	// FeaturesPath/{feature} switches an optional feature. It is no path under
	// PluginsPath, whose second segment names an installed plugin.
	FeaturesPath = "/optional-features"
	// OptionalPrefix starts an optional feature's group id
	// (profile.OptionalPrefix, whose package's tests import this one).
	OptionalPrefix = "x."
	FeatureParam   = "feature"
)

// PluginManager is what the section needs of boot/plugins.Manager; the section
// closes each one it opens.
type PluginManager interface {
	List(ctx context.Context) ([]plugins.Info, error)
	Inspect(ctx context.Context, dir string) (manifest.Report, error)
	Add(ctx context.Context, dir, digest string, grants []plugin.Capability, o plugins.AddOptions) (plugins.Result, error)
	// GrantWith re-approves with the credential mapping the form typed.
	GrantWith(ctx context.Context, id, digest string, grants []plugin.Capability, credentials map[string]string) (plugins.Result, error)
	Restart(ctx context.Context, id string) (plugins.Result, error)
	Remove(ctx context.Context, id string, purge bool) (plugins.Result, error)
	SetEnabled(ctx context.Context, id string, on bool) (plugins.Result, error)
	Close(ctx context.Context) error
}

type pluginRow struct {
	ID, Name, Layer, Version, Status, Off string
	// Dir is the recorded directory a re-approval inspects again.
	Dir                          string
	Disabled, Protected, Running bool
	Granted                      []string
	// Changed: the recorded directory's bytes no longer match the approved
	// digest; the approved copy keeps running until a re-approval.
	Changed  bool
	Restarts int
	LastExit string
}

// featureRow is an optional feature, or with Part set an entry under one. On is
// its own switch; Held: it is on under a feature that is off, so it does not run.
// Title and Description are message keys, "" without a text: the stream shares
// one listing across tabs of different languages, so only the template
// translates them.
type featureRow struct {
	ID                 string
	Title, Description msg.Key
	On, Held, Part     bool
}

type capabilityRow struct {
	// Key is the value its checkbox posts: the capability's name, and for
	// credential.use the credential it names after a colon.
	Key, Name, Reason, Detail string
	// Credential is the credential a credential.use request names, whose
	// secret reference the add and re-approval forms ask for; on a
	// re-approval an empty reference keeps the one the record maps.
	Credential string
}

type pluginReport struct {
	// For is the installed plugin a re-approval grants to; "" for an add.
	For                                                               string
	Dir, Name, Version, Title, Description, Protocol, Command, Digest string
	Files                                                             int
	Bytes                                                             int64
	Capabilities                                                      []capabilityRow
	Problems                                                          []string
	OK                                                                bool
}

type pluginsData struct {
	ID, Token string
	Off       bool
	Rows      []pluginRow
	Features  []featureRow
	// Dir re-fills the directory field; Report is the inspection to approve.
	Dir    string
	Report *pluginReport
	// Outcome is "added", "approved", "restarted", "removed", "inspected",
	// "switched", "refused" (a feature switch) or "failed"; Problem says why.
	Outcome, Problem string
	// OOB marks the rows a stream frame redraws in place (hx-swap-oob).
	OOB bool
}

var pluginsView = ui.Register[pluginsData]("settings.plugins", template.Must(views.Parse(
	`{{define "settings.plugins.rows"}}<div class="settings-plugin-rows" id="plugins-rows"{{if .OOB}} hx-swap-oob="true"{{end}}>`+
		`{{range .Rows}}<section class="settings-card" id="plugin-{{.ID}}" data-plugin="{{.ID}}" data-state="{{.Status}}" aria-labelledby="plugin-{{.ID}}-title">`+
		`<h2 id="plugin-{{.ID}}-title">{{.Name}}{{if .Version}} <small>{{.Version}}</small>{{end}}</h2>`+
		`<p class="settings-help">{{t "settings.plugins.state"}} {{if .Status}}<code>{{.Status}}</code>{{else}}{{t "settings.plugins.stopped"}}{{end}}{{if .Off}} · {{t "settings.plugins.off-launch"}}{{end}}{{if .Disabled}} · {{t "settings.plugins.disabled"}}{{end}} · {{t "settings.providers.from"}} <code>{{.Layer}}</code></p>`+
		`{{if or .LastExit .Restarts}}<p class="settings-help" id="plugin-{{.ID}}-exit">{{if .LastExit}}{{t "settings.plugins.exit"}} <code>{{.LastExit}}</code>{{end}}{{if .Restarts}} · {{t "settings.plugins.restarts" .Restarts}}{{end}}</p>{{end}}`+
		`{{if .Changed}}<p class="settings-note" id="plugin-{{.ID}}-changed" role="status">{{t "settings.plugins.source-changed"}}</p>{{end}}`+
		`<p class="settings-help" id="plugin-{{.ID}}-grants">{{t "settings.plugins.granted"}} {{range $i, $g := .Granted}}{{if $i}}, {{end}}<code>{{$g}}</code>{{else}}{{t "settings.plugins.granted.none"}}{{end}}</p>`+
		`{{if .Protected}}<p class="settings-note">{{t "settings.plugins.protected"}}</p>{{else}}<div class="settings-actions" id="plugin-{{.ID}}-actions">`+
		`{{if .Dir}}<form class="settings-inline" id="plugin-{{.ID}}-review-form" hx-post="/plugins/inspect" hx-target="#{{$.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="dir" value="{{.Dir}}"><input type="hidden" name="plugin" value="{{.ID}}">`+
		`<button type="submit" class="k-button" data-size="sm" id="plugin-{{.ID}}-review">{{t "settings.plugins.review"}}</button></form>{{end}}`+
		`<form class="settings-inline" id="plugin-{{.ID}}-restart-form" hx-post="/plugins/{{.ID}}/restart" hx-target="#{{$.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{$.Token}}"><button type="submit" class="k-button" data-size="sm" id="plugin-{{.ID}}-restart">{{t "settings.plugins.restart"}}</button></form>`+
		`<form class="settings-inline" id="plugin-{{.ID}}-remove-form" hx-post="/plugins/{{.ID}}/remove" hx-target="#{{$.ID}}" hx-swap="outerHTML" hx-confirm="{{t "settings.plugins.remove.confirm"}}">`+
		`<input type="hidden" name="_token" value="{{$.Token}}"><button type="submit" class="k-button" data-size="sm" data-variant="danger" id="plugin-{{.ID}}-remove">{{t "settings.plugins.remove"}}</button></form>`+
		`</div>{{end}}</section>`+
		`{{else}}<p class="settings-none" id="plugins-none">{{t "settings.plugins.none"}}</p>{{end}}`+
		`{{if .Features}}<section class="settings-card" id="optional-features" aria-labelledby="optional-features-title"><h2 id="optional-features-title">{{t "settings.plugins.features"}}</h2>`+
		`<p class="settings-help">{{t "settings.plugins.features.help"}}</p>`+
		`{{range .Features}}<form class="settings-inline" data-feature="{{.ID}}" data-state="{{if .On}}on{{else}}off{{end}}"{{if .Part}} data-part{{end}} hx-post="/optional-features/{{.ID}}" hx-target="#{{$.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{$.Token}}">{{if not .On}}<input type="hidden" name="on" value="true">{{end}}`+
		`<span>{{if .Title}}{{t .Title}} {{end}}<code>{{.ID}}</code> · {{if .Held}}{{t "settings.plugins.features.held"}}{{else if .On}}{{t "settings.plugins.features.on"}}{{else}}{{t "settings.plugins.features.off"}}{{end}}</span> `+
		`<button type="submit" class="k-button" data-size="sm" aria-label="{{if .On}}{{t "settings.plugins.features.turn-off"}}{{else}}{{t "settings.plugins.features.turn-on"}}{{end}} {{if .Title}}{{t .Title}}{{else}}{{.ID}}{{end}}">{{if .On}}{{t "settings.plugins.features.turn-off"}}{{else}}{{t "settings.plugins.features.turn-on"}}{{end}}</button>`+
		`{{if .Description}}<small class="settings-help">{{t .Description}}</small>{{end}}</form>{{end}}</section>{{end}}</div>{{end}}`+
		`{{define "settings.plugins"}}<div class="settings-plugins" id="{{.ID}}"{{if .Outcome}} data-outcome="{{.Outcome}}"{{end}}>`+
		`{{if .Off}}<p class="settings-none" id="plugins-off">{{t "settings.plugins.off"}}</p>{{else}}`+
		`{{if eq .Outcome "added"}}<p class="settings-note" id="plugins-outcome" role="status">{{t "settings.plugins.added"}}</p>`+
		`{{else if eq .Outcome "approved"}}<p class="settings-note" id="plugins-outcome" role="status">{{t "settings.plugins.approved"}}</p>`+
		`{{else if eq .Outcome "restarted"}}<p class="settings-note" id="plugins-outcome" role="status">{{t "settings.plugins.restarted"}}</p>`+
		`{{else if eq .Outcome "removed"}}<p class="settings-note" id="plugins-outcome" role="status">{{t "settings.plugins.removed"}}</p>`+
		`{{else if eq .Outcome "switched"}}<p class="settings-note" id="plugins-outcome" role="status">{{t "settings.plugins.features.switched"}}</p>`+
		`{{else if eq .Outcome "refused"}}<p class="settings-note" id="plugins-outcome" role="alert">{{t "settings.plugins.features.refused"}} {{.Problem}}</p>`+
		`{{else if eq .Outcome "failed"}}<p class="settings-note" id="plugins-outcome" role="alert">{{t "settings.plugins.failed"}} {{.Problem}}</p>{{end}}`+
		`{{template "settings.plugins.rows" .}}`+
		`<section class="settings-card" id="plugin-add" aria-labelledby="plugin-add-title"><h2 id="plugin-add-title">{{t "settings.plugins.add"}}</h2>`+
		`<form class="settings-field" id="plugin-inspect-form" hx-post="/plugins/inspect" hx-target="#{{.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{.Token}}"><label for="plugin-dir">{{t "settings.plugins.dir"}}</label> `+
		`<input type="text" id="plugin-dir" name="dir" value="{{.Dir}}" spellcheck="false" required aria-describedby="plugin-dir-help">`+
		`<p class="settings-help" id="plugin-dir-help">{{t "settings.plugins.dir.help"}}</p>`+
		`<button type="submit" class="k-button" data-size="sm" id="plugin-inspect">{{t "settings.plugins.inspect"}}</button></form>`+
		`{{with .Report}}<div class="settings-report" id="plugin-report" data-digest="{{.Digest}}">`+
		`<h3 id="plugin-report-title">{{if .Name}}{{.Name}} <small>{{.Version}}</small>{{else}}<code>{{.Dir}}</code>{{end}}</h3>`+
		`{{if .Title}}<p>{{.Title}}</p>{{end}}{{if .Description}}<p class="settings-help">{{.Description}}</p>{{end}}`+
		`<dl class="settings-facts"><dt>{{t "settings.plugins.protocol"}}</dt><dd><code>{{.Protocol}}</code></dd><dt>{{t "settings.plugins.command"}}</dt><dd><code>{{.Command}}</code></dd>`+
		`<dt>{{t "settings.plugins.digest"}}</dt><dd><code id="plugin-report-digest">{{.Digest}}</code></dd><dt>{{t "settings.plugins.files"}}</dt><dd>{{.Files}} · {{.Bytes}} B</dd></dl>`+
		`{{range .Problems}}<p class="settings-note" role="alert" data-problem>{{.}}</p>{{end}}`+
		`{{if .OK}}<form class="settings-field" id="plugin-add-form" hx-post="{{if .For}}/plugins/{{.For}}/grant{{else}}/plugins{{end}}" hx-target="#{{$.ID}}" hx-swap="outerHTML"{{if .For}} data-plugin="{{.For}}"{{end}}>`+
		`<input type="hidden" name="_token" value="{{$.Token}}">{{if not .For}}<input type="hidden" name="dir" value="{{.Dir}}">{{end}}<input type="hidden" name="digest" value="{{.Digest}}">`+
		`<fieldset id="plugin-capabilities"><legend>{{t "settings.plugins.requests"}}</legend>`+
		`{{range $i, $c := .Capabilities}}<label class="settings-capability"><input type="checkbox" id="plugin-cap-{{$i}}" name="grant" value="{{$c.Key}}"> <code>{{$c.Name}}</code>{{if $c.Detail}} <small>{{$c.Detail}}</small>{{end}}{{if $c.Reason}} {{$c.Reason}}{{end}}</label>`+
		`{{if $c.Credential}}<label class="settings-field" for="plugin-ref-{{$i}}">{{t "settings.plugins.ref"}} <code>{{$c.Credential}}</code></label>`+
		`<input type="hidden" name="refFor" value="{{$c.Credential}}"><input type="text" id="plugin-ref-{{$i}}" name="ref" spellcheck="false" autocomplete="off" placeholder="secret://owner/name">{{end}}`+
		`{{else}}<p class="settings-help" id="plugin-capabilities-none">{{t "settings.plugins.requests.none"}}</p>{{end}}</fieldset>`+
		`<p class="settings-help" id="plugin-add-help">{{if .For}}{{t "settings.plugins.review.help"}}{{else}}{{t "settings.plugins.add.help"}}{{end}}</p>`+
		`<button type="submit" class="k-button" data-size="sm" id="plugin-add-save">{{t "settings.plugins.add.save"}}</button></form>{{end}}</div>{{end}}`+
		`</section>{{end}}</div>{{end}}`)))

// pluginRowsView is the plugin cards alone: what the section's stream redraws,
// leaving an open inspection and the add form as they are.
var pluginRowsView = ui.Register[pluginsData]("settings.plugins.rows", views)

// PluginCards draws the plugins section for env over d.
func PluginCards(ctx context.Context, env ui.Req, d Deps) (ui.SafeHTML, error) {
	return pluginsView.HTML(env, d.plugins(ctx, env, nil))
}

// plugins is the section's data, listed through m when one is open.
func (d Deps) plugins(ctx context.Context, env ui.Req, m PluginManager) pluginsData {
	p := pluginsData{ID: PluginsRegion, Token: env.FormToken}
	if m == nil {
		if m = d.openPlugins(); m == nil {
			p.Off = true
			return p
		}
		defer closeManager(m)
	}
	list, err := m.List(ctx)
	if err != nil {
		p.Outcome, p.Problem = "failed", err.Error()
	}
	p.Features = features(list)
	for _, info := range list {
		if info.Group || info.Name != plugins.EntryName || !strings.HasPrefix(info.ID, plugins.Group+loader.Separator) {
			continue
		}
		id := strings.TrimPrefix(info.ID, plugins.Group+loader.Separator)
		row := pluginRow{ID: id, Name: id, Layer: info.Layer, Disabled: info.Disabled, Protected: info.Protected, Off: info.Off}
		granted := []plugin.Capability(nil)
		if rec := info.Record; rec != nil {
			row.Version, row.Dir, granted = rec.Version, rec.Dir, rec.Grants
			row.Changed = rec.Dir != "" && sourceChanged(rec.Dir, rec.Digest)
		}
		if pd := info.Plugin; pd != nil {
			row.Name, row.Version, row.Status, row.Running, granted = string(pd.ID), pd.Version, pd.Status.String(), pd.Pid != 0, pd.Granted
			row.Restarts, row.LastExit = pd.Restarts, pd.LastExit
		}
		for _, g := range granted {
			row.Granted = append(row.Granted, grantText(g))
		}
		p.Rows = append(p.Rows, row)
	}
	return p
}

// optional reports whether info is an optional feature (a top-level group whose
// id has OptionalPrefix) or, with part, an entry under one of list's.
func optional(list []plugins.Info, info plugins.Info) (feature, part bool) {
	top, _, under := strings.Cut(info.ID, loader.Separator)
	if !strings.HasPrefix(top, OptionalPrefix) {
		return false, false
	}
	if !under {
		return info.Group, false
	}
	return false, slices.ContainsFunc(list, func(g plugins.Info) bool { return g.ID == top && g.Group })
}

// features are list's optional features, each followed by its entries.
func features(list []plugins.Info) []featureRow {
	var out []featureRow
	for _, info := range list {
		feature, part := optional(list, info)
		if !feature && !part {
			continue
		}
		row := featureRow{ID: info.ID, On: !info.Disabled, Part: part}
		row.Held = row.On && slices.ContainsFunc(list, func(g plugins.Info) bool {
			return g.Disabled && strings.HasPrefix(info.ID, g.ID+loader.Separator)
		})
		row.Title, row.Description, _ = msg.OptionalFeature(info.ID)
		out = append(out, row)
	}
	return out
}

// PluginsTopic is the topic the plugins section's tab watches (key
// PluginsKey), and pluginsInterval how often its source re-reads the plugins:
// each status, exit and restart, and (through sourceChanged's cache) whether a
// recorded directory changed.
const (
	PluginsTopic    = "settings.plugins"
	PluginsKey      = "plugins"
	pluginsInterval = time.Second
)

// PluginsSource is the plugins section's live interest over d: each watching
// tab's section is redrawn when what it shows moves, so a plugin's exit,
// restart and changed source appear on the open page. One poller per source
// lists the plugins for every watching tab; it runs only while a tab watches.
func PluginsSource(d Deps) stream.Source {
	f := &pluginsFan{d: d, subs: map[*pluginsWatch]struct{}{}}
	return stream.Source{Topic: PluginsTopic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() == "" {
				return nil
			}
			f.join(sub)
			return nil
		}}
}

// pluginsFan shares one listing loop across the tabs watching the section.
type pluginsFan struct {
	d    Deps
	mu   sync.Mutex
	subs map[*pluginsWatch]struct{}
	stop context.CancelFunc
	kick chan struct{}
}

// pluginsWatch is one watching tab; last and drawn are touched only by the
// loop that draws it.
type pluginsWatch struct {
	sub   stream.Subscription
	last  pluginsData
	drawn bool
}

func (f *pluginsFan) join(sub stream.Subscription) {
	w := &pluginsWatch{sub: sub}
	f.mu.Lock()
	f.subs[w] = struct{}{}
	if f.stop == nil {
		ctx, cancel := context.WithCancel(context.Background())
		f.stop, f.kick = cancel, make(chan struct{}, 1)
		go f.loop(ctx, f.kick)
	}
	select {
	case f.kick <- struct{}{}: // the new tab is drawn now, not on the next tick
	default:
	}
	f.mu.Unlock()
	go func() {
		<-sub.Context().Done()
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.subs, w)
		if len(f.subs) == 0 && f.stop != nil {
			f.stop()
			f.stop, f.kick = nil, nil
		}
	}()
}

func (f *pluginsFan) loop(ctx context.Context, kick <-chan struct{}) {
	t := time.NewTicker(pluginsInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
		data := f.d.plugins(ctx, ui.Req{}, nil)
		f.mu.Lock()
		watching := make([]*pluginsWatch, 0, len(f.subs))
		for w := range f.subs {
			watching = append(watching, w)
		}
		f.mu.Unlock()
		for _, w := range watching {
			if w.sub.Context().Err() != nil {
				continue
			}
			env := w.sub.Env()
			m := data
			m.Token, m.OOB = env.FormToken, true
			if w.drawn && reflect.DeepEqual(w.last, m) {
				continue
			}
			w.last, w.drawn = m, true
			w.sub.Replace("#"+PluginRowsRegion, func() (ui.SafeHTML, error) { return pluginRowsView.HTML(env, m) })
		}
	}
}

// How often a recorded directory is looked at for a change. The directory is
// only stat-walked (names, sizes, modes and times, no bytes read) at most every
// sourceStatEvery, and its full digest is recomputed only when that walk moved
// or sourceRehashEvery passed, so a large directory open on the page does not
// cost a full hash per tick.
const (
	sourceStatEvery   = 5 * time.Second
	sourceRehashEvery = 5 * time.Minute
	sourceForgetAfter = 10 * time.Minute
)

type sourceKey struct{ dir, digest string }

type sourceCheck struct {
	mu                    sync.Mutex
	stamp                 uint64
	changed, known        bool
	statted, hashed, used time.Time
}

var sourceChecks = struct {
	sync.Mutex
	m map[sourceKey]*sourceCheck
}{m: map[sourceKey]*sourceCheck{}}

// sourceChanged is manifest.SourceChanged for dir against the approved
// digest, cached per (dir, digest).
func sourceChanged(dir, digest string) bool {
	now := time.Now()
	k := sourceKey{dir, digest}
	sourceChecks.Lock()
	c := sourceChecks.m[k]
	if c == nil {
		c = &sourceCheck{}
		sourceChecks.m[k] = c
	}
	c.used = now
	for key, old := range sourceChecks.m {
		if old != c && old.mu.TryLock() {
			if now.Sub(old.used) > sourceForgetAfter {
				delete(sourceChecks.m, key)
			}
			old.mu.Unlock()
		}
	}
	sourceChecks.Unlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.known && now.Sub(c.statted) < sourceStatEvery {
		return c.changed
	}
	stamp := dirStamp(dir)
	c.statted = now
	if c.known && stamp == c.stamp && now.Sub(c.hashed) < sourceRehashEvery {
		return c.changed
	}
	c.changed = manifest.SourceChanged(dir, digest)
	c.stamp, c.hashed, c.known = stamp, now, true
	return c.changed
}

// dirStamp is a fingerprint of dir's tree from metadata alone.
func dirStamp(dir string) uint64 {
	h := fnv.New64a()
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			fmt.Fprintf(h, "%s\x00err\x00", p)
			return nil
		}
		info, err := e.Info()
		if err != nil {
			fmt.Fprintf(h, "%s\x00err\x00", p)
			return nil
		}
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00%d\x00", p, info.Size(), info.Mode(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		fmt.Fprintf(h, "\x00walk\x00%v", err)
	}
	return h.Sum64()
}

func (d Deps) openPlugins() PluginManager {
	if d.Plugins == nil {
		return nil
	}
	m, ok := d.Plugins()
	if !ok {
		return nil
	}
	return m
}

func closeManager(m PluginManager) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.Close(ctx)
}

func grantText(c plugin.Capability) string {
	if p := params(c); p != "" {
		return c.Name + " (" + p + ")"
	}
	return c.Name
}

// params is the text of c's parameters: its tools, event types or credential.
func params(c plugin.Capability) string {
	if p := c.Parameters; p != nil {
		switch {
		case len(p.Tools) > 0:
			return strings.Join(p.Tools, ", ")
		case len(p.Types) > 0:
			return strings.Join(p.Types, ", ")
		}
		return p.Name
	}
	return ""
}

func report(rep manifest.Report) *pluginReport {
	r := &pluginReport{Dir: rep.Dir, Digest: rep.Digest, Files: rep.Files, Bytes: rep.Bytes, OK: rep.OK()}
	for _, pb := range rep.Problems {
		r.Problems = append(r.Problems, pb.String())
	}
	if m := rep.Manifest; m != nil {
		r.Name, r.Version, r.Title, r.Description, r.Protocol = string(m.Name), m.Version, m.Title, m.Description, m.Protocol
		r.Command = strings.Join(append([]string{m.Run.Command}, m.Run.Args...), " ")
		for _, c := range m.Capabilities {
			row := capabilityRow{Key: capabilityKey(c), Name: c.Name, Reason: c.Reason, Detail: params(c)}
			if c.Name == plugin.CapCredentialUse && c.Parameters != nil {
				row.Credential = c.Parameters.Name
			}
			r.Capabilities = append(r.Capabilities, row)
		}
	}
	return r
}

func capabilityKey(c plugin.Capability) string {
	if c.Name == plugin.CapCredentialUse && c.Parameters != nil {
		return c.Name + ":" + c.Parameters.Name
	}
	return c.Name
}

type (
	pluginInspectForm struct {
		Dir string `json:"dir" dsh:"min=1"`
		// Plugin is the installed plugin a re-approval inspects: its recorded
		// directory is read, not Dir.
		Plugin string `json:"plugin,omitempty"`
	}
	pluginAddForm struct {
		Dir    string   `json:"dir" dsh:"min=1"`
		Digest string   `json:"digest" dsh:"min=1"`
		Grant  []string `json:"grant,omitempty"`
		// RefFor and Ref pair each credential.use request with the secret
		// reference typed for it; an empty Ref maps nothing.
		RefFor []string `json:"refFor,omitempty"`
		Ref    []string `json:"ref,omitempty"`
	}
	pluginGrantForm struct {
		Digest string   `json:"digest" dsh:"min=1"`
		Grant  []string `json:"grant,omitempty"`
		// RefFor and Ref map a credential.use the re-approval grants, as on
		// the add form; an empty Ref keeps the record's mapping.
		RefFor []string `json:"refFor,omitempty"`
		Ref    []string `json:"ref,omitempty"`
	}
	// pluginFeatureForm asks for a feature on with On "true"; an absent or
	// empty On asks for it off.
	pluginFeatureForm struct {
		On string `json:"on,omitempty"`
	}
)

// PluginRoutes are the plugin section's writes over d: inspect, which reads a
// directory and runs nothing, add, an installed plugin's re-approval, restart
// and removal, and the optional features' switch. All are the owner's.
func PluginRoutes(d Deps) []web.Route {
	one := access.On(access.Opaque(PluginParam))
	at := PluginsPath + "/{" + PluginParam + "}"
	return []web.Route{
		{Name: "plugin.inspect", Method: http.MethodPost, Pattern: PluginInspectPath, Kind: web.Action, Access: access.Owner(), Form: &pluginInspectForm{}, Handle: owner(d.inspectPlugin)},
		{Name: "plugin.add", Method: http.MethodPost, Pattern: PluginsPath, Kind: web.Action, Access: access.Owner(), Form: &pluginAddForm{}, Handle: owner(d.addPlugin)},
		{Name: "plugin.grant", Method: http.MethodPost, Pattern: at + "/grant", Kind: web.Action, Access: one, Form: &pluginGrantForm{}, Handle: owner(d.grantPlugin)},
		{Name: "plugin.restart", Method: http.MethodPost, Pattern: at + "/restart", Kind: web.Action, Access: one, Handle: owner(d.restartPlugin)},
		{Name: "plugin.remove", Method: http.MethodPost, Pattern: at + "/remove", Kind: web.Action, Access: one, Handle: owner(d.removePlugin)},
		{Name: "plugin.feature", Method: http.MethodPost, Pattern: FeaturesPath + "/{" + FeatureParam + "}", Kind: web.Action,
			Access: access.On(access.Opaque(FeatureParam)), Form: &pluginFeatureForm{}, Handle: owner(d.switchFeature)},
	}
}

// entryID is the plugins group entry of the installed plugin id.
func entryID(id string) string { return plugins.Group + loader.Separator + id }

// recorded is the directory the installed plugin id was approved from.
func recorded(ctx context.Context, m PluginManager, id string) (string, bool) {
	list, err := m.List(ctx)
	if err != nil {
		return "", false
	}
	for _, info := range list {
		if info.ID == entryID(id) && info.Name == plugins.EntryName && info.Record != nil {
			return info.Record.Dir, true
		}
	}
	return "", false
}

// requested is each ticked key as the manifest of rep requests it; a key the
// manifest does not request is refused.
func requested(rep manifest.Report, keys []string) ([]plugin.Capability, error) {
	var grants []plugin.Capability
	for _, key := range keys {
		i := -1
		if rep.Manifest != nil {
			i = slices.IndexFunc(rep.Manifest.Capabilities, func(c plugin.Capability) bool { return capabilityKey(c) == key })
		}
		if i < 0 {
			return nil, fmt.Errorf("%q is not a capability the manifest requests", key)
		}
		grants = append(grants, plugin.CloneGrants(rep.Manifest.Capabilities[i:i+1])...)
	}
	return grants, nil
}

// references maps each credential to the reference typed for it. A malformed
// reference is refused without quoting it: a value may have been pasted where
// a reference belongs.
func references(names, refs []string) (map[string]string, error) {
	if len(names) != len(refs) {
		return nil, fmt.Errorf("%d credential references for %d credentials", len(refs), len(names))
	}
	var out map[string]string
	for i, name := range names {
		ref := strings.TrimSpace(refs[i])
		if ref == "" {
			continue
		}
		if _, err := secret.Parse(ref); err != nil {
			return nil, fmt.Errorf("credential %s: %w", name, err)
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = ref
	}
	return out, nil
}

func (d Deps) pluginAnswer(rq *web.Request, m PluginManager, fill func(*pluginsData)) web.Response {
	p := d.plugins(rq.Context(), rq.Env(), m)
	if fill != nil {
		fill(&p)
	}
	return web.View(pluginsView, p)
}

func (d Deps) inspectPlugin(rq *web.Request) web.Response {
	v, bad := web.FormAs[*pluginInspectForm](rq)
	if bad != nil {
		return bad
	}
	m := d.openPlugins()
	if m == nil {
		return d.pluginAnswer(rq, nil, nil)
	}
	defer closeManager(m)
	dir, id := strings.TrimSpace(v.Dir), strings.TrimSpace(v.Plugin)
	if id != "" {
		rec, ok := recorded(rq.Context(), m, id)
		if !ok {
			return d.pluginAnswer(rq, m, func(p *pluginsData) { p.Outcome, p.Problem = "failed", "plugin "+id+" is not installed" })
		}
		dir = rec
	}
	rep, err := m.Inspect(rq.Context(), dir)
	return d.pluginAnswer(rq, m, func(p *pluginsData) {
		if id == "" {
			p.Dir = dir
		}
		if err != nil {
			p.Outcome, p.Problem = "failed", err.Error()
			return
		}
		p.Outcome, p.Report = "inspected", report(rep)
		p.Report.For = id
	})
}

// addPlugin adds the directory at the digest the report showed with the
// ticked capabilities, each as the manifest requests it. A capability the
// manifest does not request is refused before the manager is asked; a changed
// directory writes nothing and answers with its new report, all unticked.
func (d Deps) addPlugin(rq *web.Request) web.Response {
	v, bad := web.FormAs[*pluginAddForm](rq)
	if bad != nil {
		return bad
	}
	m := d.openPlugins()
	if m == nil {
		return d.pluginAnswer(rq, nil, nil)
	}
	defer closeManager(m)
	dir := strings.TrimSpace(v.Dir)
	rep, err := m.Inspect(rq.Context(), dir)
	failed := func(problem string, withReport bool) web.Response {
		return d.pluginAnswer(rq, m, func(p *pluginsData) {
			p.Dir, p.Outcome, p.Problem = dir, "failed", problem
			if withReport && err == nil {
				p.Report = report(rep)
			}
		})
	}
	if err != nil {
		return failed(err.Error(), false)
	}
	if rep.Digest != v.Digest {
		return failed(rq.Env().T(msg.SettingsPluginsChanged), true)
	}
	grants, gerr := requested(rep, v.Grant)
	if gerr != nil {
		return failed(gerr.Error(), true)
	}
	refs, rerr := references(v.RefFor, v.Ref)
	if rerr != nil {
		return failed(rerr.Error(), true)
	}
	if _, err := m.Add(rq.Context(), dir, v.Digest, grants, plugins.AddOptions{Credentials: refs}); err != nil {
		return failed(err.Error(), true)
	}
	return d.pluginAnswer(rq, m, func(p *pluginsData) { p.Outcome = "added" })
}

// grantPlugin re-approves the installed plugin: its recorded directory is
// inspected again and the ticked capabilities are granted at the digest the
// report showed, with the secret reference typed for each credential.use (a
// new version may request a credential the record does not map yet). Changed
// bytes write nothing and answer with the new report.
func (d Deps) grantPlugin(rq *web.Request) web.Response {
	v, bad := web.FormAs[*pluginGrantForm](rq)
	if bad != nil {
		return bad
	}
	m := d.openPlugins()
	if m == nil {
		return d.pluginAnswer(rq, nil, nil)
	}
	defer closeManager(m)
	id := rq.Param(PluginParam)
	var rep manifest.Report
	inspected := false
	failed := func(problem string) web.Response {
		return d.pluginAnswer(rq, m, func(p *pluginsData) {
			p.Outcome, p.Problem = "failed", problem
			if inspected {
				p.Report = report(rep)
				p.Report.For = id
			}
		})
	}
	dir, ok := recorded(rq.Context(), m, id)
	if !ok {
		return failed("plugin " + id + " is not installed")
	}
	rep, err := m.Inspect(rq.Context(), dir)
	if err != nil {
		return failed(err.Error())
	}
	inspected = true
	if rep.Digest != v.Digest {
		return failed(rq.Env().T(msg.SettingsPluginsChanged))
	}
	grants, err := requested(rep, v.Grant)
	if err != nil {
		return failed(err.Error())
	}
	refs, err := references(v.RefFor, v.Ref)
	if err != nil {
		return failed(err.Error())
	}
	if _, err := m.GrantWith(rq.Context(), entryID(id), v.Digest, grants, refs); err != nil {
		return failed(err.Error())
	}
	return d.pluginAnswer(rq, m, func(p *pluginsData) { p.Outcome = "approved" })
}

// restartPlugin asks for a fresh start of the installed plugin.
func (d Deps) restartPlugin(rq *web.Request) web.Response {
	return d.pluginOp(rq, "restarted", func(ctx context.Context, m PluginManager, id string) error {
		_, err := m.Restart(ctx, id)
		return err
	})
}

// removePlugin removes the installed plugin's entry; its approved copy and
// state are kept and the operator's directory is never touched.
func (d Deps) removePlugin(rq *web.Request) web.Response {
	return d.pluginOp(rq, "removed", func(ctx context.Context, m PluginManager, id string) error {
		_, err := m.Remove(ctx, id, false)
		return err
	})
}

func (d Deps) pluginOp(rq *web.Request, outcome string, op func(context.Context, PluginManager, string) error) web.Response {
	m := d.openPlugins()
	if m == nil {
		return d.pluginAnswer(rq, nil, nil)
	}
	defer closeManager(m)
	if err := op(rq.Context(), m, entryID(rq.Param(PluginParam))); err != nil {
		return d.pluginAnswer(rq, m, func(p *pluginsData) { p.Outcome, p.Problem = "failed", err.Error() })
	}
	return d.pluginAnswer(rq, m, func(p *pluginsData) { p.Outcome = outcome })
}

// switchFeature turns an optional feature, or an entry under one, on or off
// through plugins.Manager.SetEnabled. Any other id is refused before the
// manager is asked, so the route reaches no other part of the tree.
func (d Deps) switchFeature(rq *web.Request) web.Response {
	v, bad := web.FormAs[*pluginFeatureForm](rq)
	if bad != nil {
		return bad
	}
	m := d.openPlugins()
	if m == nil {
		return d.pluginAnswer(rq, nil, nil)
	}
	defer closeManager(m)
	refused := func(problem string) web.Response {
		return d.pluginAnswer(rq, m, func(p *pluginsData) { p.Outcome, p.Problem = "refused", problem })
	}
	if v.On != "" && v.On != "true" {
		return refused(fmt.Sprintf("on=%q", v.On))
	}
	id := rq.Param(FeatureParam)
	list, err := m.List(rq.Context())
	if err != nil {
		return refused(err.Error())
	}
	if !slices.ContainsFunc(list, func(info plugins.Info) bool {
		feature, part := optional(list, info)
		return info.ID == id && (feature || part)
	}) {
		return refused(rq.Env().T(msg.SettingsPluginsFeatureUnknown, id))
	}
	if _, err := m.SetEnabled(rq.Context(), id, v.On == "true"); err != nil {
		return refused(err.Error())
	}
	return d.pluginAnswer(rq, m, func(p *pluginsData) { p.Outcome = "switched" })
}
