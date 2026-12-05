package jobs

import (
	"reflect"
	"sync"
	"time"

	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Topic is the section's stream topic.
const Topic = "work-jobs"

// Poll is how often a session stream re-reads its jobs when no registry
// event woke it: a progress line or a registry composed after this component
// raises none.
var Poll = time.Second

// Live keeps every open session page's Background jobs section and running
// count current: a job that starts, reports progress, is stopped or settles
// redraws #sp-jobs and #wj-count out of band, without a reload.
type Live struct {
	reg func() (jobreg.Registry, bool)

	mu sync.Mutex
	ch chan struct{}
}

// NewLive is the live section over the registry reg looks up.
func NewLive(reg func() (jobreg.Registry, bool)) *Live {
	return &Live{reg: reg, ch: make(chan struct{})}
}

// Changed wakes every open page; the component calls it on each registry event.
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

// Source is the topic: the always-on subscription of a session stream follows
// that session's jobs, for the owner only, as the section is drawn.
func (l *Live) Source() stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" || sub.Session() == "" || !sub.Principal().IsOwner() {
				return nil
			}
			go l.follow(sub)
			return nil
		}}
}

func (l *Live) follow(sub stream.Subscription) {
	ctx, rq, sid := sub.Context(), sub.Env(), sub.Session()
	p := sub.Principal()
	rq.Principal = ui.Principal{Kind: p.Kind, ID: p.ID}
	read := func() (List, bool) {
		r, ok := l.reg()
		if !ok || r == nil {
			return List{}, false
		}
		return Build(r.List(jobreg.Caller{Session: sid})), true
	}
	// The page was drawn before the stream opened, and a job may have started
	// or settled in between, with nobody yet listening: the first read is
	// drawn as it is, so the panel is current from here on; after that only a
	// change is drawn.
	var last List
	drawn := false
	t := time.NewTicker(Poll)
	defer t.Stop()
	for {
		// Taken before the read, so a change during it still wakes the loop.
		changed := l.changed()
		if next, ok := read(); ok && (!drawn || !reflect.DeepEqual(next, last)) {
			s := Section{List: next, Session: sid, Token: rq.FormToken, OOB: true}
			if !drawn || s.Running() != last.running() {
				sub.Replace("#wj-count", func() (ui.SafeHTML, error) { return IndicatorHTML(rq, s) })
			}
			last, drawn = next, true
			sub.Replace("#sp-jobs", func() (ui.SafeHTML, error) { return SectionHTML(rq, s) })
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-t.C:
		}
	}
}

func (l List) running() int { return len(l.Live) }
