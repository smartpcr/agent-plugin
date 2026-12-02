package jobs

import (
	"html/template"
	"reflect"
	"sync"
	"time"

	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// The two interests of the job routes (api.md §5.2): the roster of every job
// (key AllJobs) or of one session's (key the session id), and one job's output
// tail (key the job id). Each is a State topic: its region is replaced whole.
const (
	TopicRoster = "jobs"
	TopicOutput = "job-output"
	// AllJobs is the roster key of every job.
	AllJobs = "*"
)

// Config holds the live limits (api.md §6.3, routes/jobs.Config).
type Config struct {
	// OutputFlush is the least time between two redraws of one region; output
	// written within it is coalesced into the next. Zero is 100 ms.
	OutputFlush time.Duration `json:"outputFlush,omitempty"`
	// MaxFrameBytes bounds the output tail one redraw carries; earlier output is
	// paged by offset through job.get. Zero is 65,536.
	MaxFrameBytes int `json:"maxFrameBytes,omitempty"`
}

func (c Config) withDefaults() Config {
	if c.OutputFlush <= 0 {
		c.OutputFlush = 100 * time.Millisecond
	}
	if c.MaxFrameBytes <= 0 {
		c.MaxFrameBytes = 64 << 10
	}
	return c
}

// RosterRegion is the element id of the roster for key.
func RosterRegion(key string) string {
	if key == AllJobs {
		return "jobs"
	}
	return "jobs-" + key
}

// OutputRegion is the element id of job id's output tail.
func OutputRegion(id string) string { return "job-output-" + id }

type rosterData struct {
	ID   string
	Jobs []View
}

type outputData struct {
	ID     string
	Job    string
	Status jobreg.Status
	Gone   bool
	Output Output
}

var liveViews = template.Must(ui.Template("jobs.live").Parse(
	`{{define "jobs.roster"}}<ul id="{{.ID}}" hx-swap-oob="true" data-topic="jobs">` +
		`{{range .Jobs}}<li id="job-{{.ID}}" data-status="{{.Status}}" data-written="{{.Written}}">` +
		`<span class="job-label">{{if .Label}}{{.Label}}{{else}}{{.Kind}}{{end}}</span> <span class="job-status">{{.Status}}</span></li>{{end}}</ul>{{end}}` +
		`{{define "jobs.output"}}<pre id="{{.ID}}" hx-swap-oob="true" data-job="{{.Job}}" data-status="{{.Status}}"` +
		`{{if .Gone}} data-gone="true"{{end}} data-from="{{.Output.From}}" data-to="{{.Output.To}}"` +
		`{{if .Output.Lossy}} data-lossy="true"{{end}}>{{.Output.Text}}</pre>{{end}}`))

var (
	rosterView = ui.Register[rosterData]("jobs.roster", liveViews)
	outputView = ui.Register[outputData]("jobs.output", liveViews)
)

// Live serves the two interests: one per stream subscription, each polling the
// registry every OutputFlush and woken at once by a registry event, so a new
// job, new output or a settlement reaches an open page within one flush. A
// region is redrawn only when what it shows changed, and its latest value wins
// on the stream, so a fast writer costs one bounded frame per flush.
type Live struct {
	jobs func() (jobreg.Registry, bool)
	cfg  Config

	mu sync.Mutex
	ch chan struct{}
}

// NewLive is the live interests over the registry jobs returns.
func NewLive(jobs func() (jobreg.Registry, bool), cfg Config) *Live {
	return &Live{jobs: jobs, cfg: cfg.withDefaults(), ch: make(chan struct{})}
}

// Changed wakes every open subscription; the component calls it on each
// registry event.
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

// Sources are the roster and output topics; both are the owner's, as the routes are.
func (l *Live) Sources() []stream.Source {
	return []stream.Source{
		{Topic: TopicRoster, Class: stream.State, Access: access.Owner(), Open: l.open(l.roster)},
		{Topic: TopicOutput, Class: stream.State, Access: access.Owner(), Open: l.open(l.output)},
	}
}

// open attaches draw to one interest; the always-on subscription carries nothing.
func (l *Live) open(draw func(key string) (string, any, func(ui.Req) (ui.SafeHTML, error), bool)) func(stream.Subscription) error {
	return func(sub stream.Subscription) error {
		if sub.Key() == "" {
			return nil
		}
		go l.follow(sub, draw)
		return nil
	}
}

func (l *Live) follow(sub stream.Subscription, draw func(key string) (string, any, func(ui.Req) (ui.SafeHTML, error), bool)) {
	ctx := sub.Context()
	t := time.NewTicker(l.cfg.OutputFlush)
	defer t.Stop()
	var last any
	drawn := false
	for {
		changed := l.changed()
		if region, model, render, ok := draw(sub.Key()); ok && (!drawn || !reflect.DeepEqual(last, model)) {
			last, drawn = model, true
			sub.Replace("#"+region, func() (ui.SafeHTML, error) { return render(sub.Env()) })
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-changed:
			// A burst of events is still one redraw per flush.
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}
}

func (l *Live) registry() (jobreg.Registry, bool) {
	if l.jobs == nil {
		return nil, false
	}
	reg, ok := l.jobs()
	return reg, ok && reg != nil
}

func (l *Live) roster(key string) (string, any, func(ui.Req) (ui.SafeHTML, error), bool) {
	reg, ok := l.registry()
	if !ok {
		return "", nil, nil, false
	}
	c := caller()
	if key != AllJobs {
		c = jobreg.Caller{Session: session.ID(key)}
	}
	d := rosterData{ID: RosterRegion(key), Jobs: []View{}}
	for _, v := range reg.List(c) {
		d.Jobs = append(d.Jobs, viewOf(v))
	}
	return d.ID, d, func(env ui.Req) (ui.SafeHTML, error) { return rosterView.HTML(env, d) }, true
}

// output is the job's last MaxFrameBytes of output; a job the registry no
// longer knows is drawn gone, once.
func (l *Live) output(key string) (string, any, func(ui.Req) (ui.SafeHTML, error), bool) {
	reg, ok := l.registry()
	if !ok {
		return "", nil, nil, false
	}
	id := jobreg.ID(key)
	d := outputData{ID: OutputRegion(key), Job: key}
	if v, err := reg.Get(id, caller()); err != nil {
		d.Gone = true
	} else {
		from := max(0, v.Written-int64(l.cfg.MaxFrameBytes))
		r, err := reg.ReadAt(id, from, caller())
		if err != nil {
			d.Gone = true
		} else {
			text := r.Text
			if over := len(text) - l.cfg.MaxFrameBytes; over > 0 {
				text, r.From = text[over:], r.From+int64(over)
			}
			d.Status = r.Status
			d.Output = Output{From: r.From, To: r.To, Text: string(text), Lossy: r.Lossy || r.From > 0, State: r.Status}
		}
	}
	return d.ID, d, func(env ui.Req) (ui.SafeHTML, error) { return outputView.HTML(env, d) }, true
}
