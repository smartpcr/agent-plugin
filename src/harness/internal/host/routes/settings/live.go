package settings

import (
	"encoding/json"
	"html/template"
	"reflect"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Topic is the settings form's interest (api.md §5.2, settings.FormChanged): a
// tab that drew the form of a layer (key) gets the whole form region again when
// the form changes, by a write from any page or a configuration change from
// outside that a reload settled.
const Topic = "settings"

// Interval is how often an open form is compared with the running form: the
// configuration service raises no change event, so the form is polled, and a
// write through these routes wakes it at once.
const Interval = 250 * time.Millisecond

// FormRegion is the element id of the form of layer.
func FormRegion(layer string) string { return "settings-form-" + layer }

type formData struct {
	ID      string
	Version string
	Pending bool
	// Issues redraw an open form when the draft on disk fails differently.
	Issues []string
	Fields []fieldData
}

type fieldData struct {
	Entry, Path, Value, Layer string
	Secret, Computed          bool
}

var liveViews = template.Must(ui.Template("settings.live").Parse(
	`{{define "settings.form"}}<form id="{{.ID}}" hx-swap-oob="true" data-version="{{.Version}}"{{if .Pending}} data-pending="true"{{end}}>` +
		`{{range .Fields}}<label data-entry="{{.Entry}}" data-path="{{.Path}}" data-layer="{{.Layer}}"` +
		`{{if .Secret}} data-secret="true"{{end}}{{if .Computed}} data-computed="true"{{end}}>{{.Entry}} {{.Path}} <output>{{.Value}}</output></label>{{end}}</form>{{end}}`))

var formView = ui.Register[formData]("settings.form", liveViews)

// View draws the form of layer for a tab in place of the plain listing: the
// settings page (ui/settings, C155) provides its editable cards under ViewKey.
// What it draws must be the element FormRegion(layer), marked hx-swap-oob.
type View func(env ui.Req, layer string, f *form.Form) (ui.SafeHTML, error)

// ViewKey is the settings page's View; without one an open form is drawn as the
// plain listing.
var ViewKey = cordis.NewServiceKey[View]("host.routes.settings.view")

// Live serves the settings interest.
type Live struct {
	form     func() (*form.Service, bool)
	interval time.Duration
	view     func() (View, bool)

	mu sync.Mutex
	ch chan struct{}
}

// SetView makes v, looked up at each draw, draw the open forms; call it before
// Source is registered.
func (l *Live) SetView(v func() (View, bool)) { l.view = v }

// NewLive is the interest over the form f returns, compared every interval
// (zero is Interval).
func NewLive(f func() (*form.Service, bool), interval time.Duration) *Live {
	if interval <= 0 {
		interval = Interval
	}
	return &Live{form: f, interval: interval, ch: make(chan struct{})}
}

// Changed wakes every open form; the routes call it after a write they applied.
func (l *Live) Changed() {
	l.mu.Lock()
	close(l.ch)
	l.ch = make(chan struct{})
	l.mu.Unlock()
}

func (l *Live) changed() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ch
}

// Source is the settings topic; the form is the owner's, as the routes are.
func (l *Live) Source() stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() == "" {
				return nil
			}
			go l.follow(sub)
			return nil
		}}
}

func (l *Live) follow(sub stream.Subscription) {
	ctx := sub.Context()
	t := time.NewTicker(l.interval)
	defer t.Stop()
	var last formData
	drawn := false
	for {
		// The select below takes any ready case, so a comparison due when the
		// subscription ended could be taken instead of the end, and again each
		// time one is: the layer files would be read, and held open, for a stream
		// that has closed.
		if ctx.Err() != nil {
			return
		}
		changed := l.changed()
		if d, desc, ok := l.model(sub.Key()); ok && (!drawn || !reflect.DeepEqual(last, d)) {
			last, drawn = d, true
			layer := sub.Key()
			sub.Replace("#"+d.ID, func() (ui.SafeHTML, error) {
				if l.view != nil {
					if v, ok := l.view(); ok && v != nil {
						return v(sub.Env(), layer, desc)
					}
				}
				return formView.HTML(sub.Env(), d)
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-changed:
		}
	}
}

// model is the form of layer as Describe reads it: secret fields carry only
// their presence marker.
func (l *Live) model(layer string) (formData, *form.Form, bool) {
	if l.form == nil || layer != Layer {
		return formData{}, nil, false
	}
	f, ok := l.form()
	if !ok || f == nil {
		return formData{}, nil, false
	}
	desc, err := f.Describe()
	if err != nil {
		return formData{}, nil, false
	}
	d := formData{ID: FormRegion(layer), Version: desc.Revision, Pending: desc.Pending, Fields: []fieldData{}}
	for _, i := range desc.Issues {
		d.Issues = append(d.Issues, i.Error())
	}
	for _, e := range desc.Entries {
		for _, fd := range e.Fields {
			d.Fields = append(d.Fields, fieldData{Entry: e.ID, Path: fd.Path, Value: compact(fd.Value), Layer: fd.Layer, Secret: fd.Secret, Computed: fd.Computed})
		}
	}
	return d, desc, true
}

func compact(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	return string(v)
}
