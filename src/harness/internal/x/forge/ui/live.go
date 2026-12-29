package forgeui

import (
	"reflect"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// throttle lets one press per session through in each period.
type throttle struct {
	every time.Duration
	mu    sync.Mutex
	last  map[session.ID]time.Time
}

func (t *throttle) allow(id session.ID, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for x, at := range t.last {
		if now.Sub(at) >= t.every {
			delete(t.last, x)
		}
	}
	if _, held := t.last[id]; held {
		return false
	}
	if t.last == nil {
		t.last = map[session.ID]time.Time{}
	}
	t.last[id] = now
	return true
}

// wakers are the open pages of each session.
type wakers struct {
	mu    sync.Mutex
	pages map[session.ID]map[chan struct{}]bool
}

// add is a new page of id, woken through the channel until drop is called.
func (w *wakers) add(id session.ID) (ch chan struct{}, drop func()) {
	ch = make(chan struct{}, 1)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pages == nil {
		w.pages = map[session.ID]map[chan struct{}]bool{}
	}
	if w.pages[id] == nil {
		w.pages[id] = map[chan struct{}]bool{}
	}
	w.pages[id][ch] = true
	return ch, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if delete(w.pages[id], ch); len(w.pages[id]) == 0 {
			delete(w.pages, id)
		}
	}
}

// open reports whether a page of id is open.
func (w *wakers) open(id session.ID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.pages[id]) > 0
}

func (w *wakers) wake(id session.ID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for ch := range w.pages[id] {
		poke(ch)
	}
}

// poke wakes ch's reader; one wake-up waiting covers any number of changes.
func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// source is the topic: the always-on subscription of a session's stream keeps
// that session's section current, for the owner only. An open page is also what
// keeps the statuses polled: the watch ends with the subscription.
func (p *panel) source(owner *cordis.Context) stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() == "" && sub.Session() != "" && sub.Principal().IsOwner() {
				go p.follow(owner, sub)
			}
			return nil
		}}
}

func (p *panel) follow(owner *cordis.Context, sub stream.Subscription) {
	ctx, rq, sid := sub.Context(), sub.Env(), sub.Session()
	pr := sub.Principal()
	rq.Principal = ui.Principal{Kind: pr.Kind, ID: pr.ID}
	wake, drop := p.wake.add(sid)
	defer func() {
		if drop(); !p.wake.open(sid) {
			p.checkouts.forget(sid)
		}
	}()
	watch, err := owner.Apply(Name+".watch", func(c *cordis.Context) error {
		return p.bind.Watch(c, sid, func() { poke(wake) })
	})
	if err != nil {
		p.log("%s: session %s: its statuses are not followed: %v", Name, sid, err)
		return
	}
	defer watch.Dispose()

	// The page was drawn before the stream opened: the first read of each region
	// is drawn as it is, then only a change.
	var cards *Cards
	var ctl *Controls
	var op *Operation
	var co *Checkout
	p.inspect(sid)
	p.probe(sid, true)
	head := p.headOf(sid)
	look := time.NewTicker(headEvery)
	defer look.Stop()
	for {
		if next, err := p.cards(ctx, sid, rq.FormToken); err != nil {
			p.missed(sub, "change requests", err)
		} else if cards == nil || !reflect.DeepEqual(next, *cards) {
			cards = &next
			draw := next
			draw.OOB = true
			sub.Replace("#forge-cards", func() (ui.SafeHTML, error) { return cardsView.HTML(rq, draw) })
		}
		if next, err := p.controls(ctx, sid, rq.FormToken); err != nil {
			p.missed(sub, "worktree", err)
		} else if ctl == nil || !reflect.DeepEqual(next, *ctl) {
			ctl = &next
			draw := next
			draw.OOB = true
			sub.Replace("#forge-worktree", func() (ui.SafeHTML, error) { return controlsView.HTML(rq, draw) })
		}
		if next := p.operation(sid, rq.FormToken); op == nil || !reflect.DeepEqual(next, *op) {
			op = &next
			draw := next
			draw.OOB = true
			sub.Replace("#forge-worktree-op", func() (ui.SafeHTML, error) { return operationView.HTML(rq, draw) })
		}
		if next := p.checkout(sid); co == nil || next != *co {
			co = &next
			draw := next
			draw.OOB = true
			head = p.headOf(sid)
			sub.Replace("#forge-checkout", func() (ui.SafeHTML, error) { return checkoutView.HTML(rq, draw) })
			sub.Replace("#forge-signin", func() (ui.SafeHTML, error) { return signInView.HTML(rq, draw) })
			sub.Replace("#forge-changes-count", func() (ui.SafeHTML, error) { return countView.HTML(rq, draw) })
		}
		for woken := false; !woken; {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				woken = true
			case <-look.C:
				if now := p.headOf(sid); now != head {
					head = now
					p.inspect(sid)
				}
			}
		}
	}
}

// missed logs a region that could not be read; the next change reads it again.
func (p *panel) missed(sub stream.Subscription, what string, err error) {
	if sub.Context().Err() == nil {
		p.log("%s: session %s: its %s could not be read: %v", Name, sub.Session(), what, err)
	}
}
