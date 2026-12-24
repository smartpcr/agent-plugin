package nav

import (
	"context"
	"reflect"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav/reading"
)

// Topic is the list's stream topic; its events travel as view events.
const Topic = "nav"

// changed is closed at the next change of the facts or of a reading record.
func (n *Nav) changed() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ch
}

func (n *Nav) bump() {
	n.mu.Lock()
	close(n.ch)
	n.ch = make(chan struct{})
	n.mu.Unlock()
}

// current is the facts Watch last read, or the facts now before it has read any.
func (n *Nav) current(ctx context.Context) (snapshot, error) {
	n.mu.Lock()
	last := n.last
	n.mu.Unlock()
	if last != nil {
		return *last, nil
	}
	return n.facts(ctx)
}

// Watch reads the facts every Interval until ctx ends, and wakes every open
// stream's list when they differ from the last read or a reading record
// changes. The store raises no change event, so the facts are polled; one
// watcher serves every stream.
func (n *Nav) Watch(ctx context.Context) {
	if n.d.Reads != nil {
		defer n.d.Reads.Subscribe(n.bump)()
	}
	t := time.NewTicker(n.d.Interval)
	defer t.Stop()
	for {
		s, err := n.facts(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			n.d.Log("ui/nav: read the session list: %v", err)
		} else {
			n.mu.Lock()
			moved := n.last == nil || !reflect.DeepEqual(*n.last, s)
			n.last = &s
			n.mu.Unlock()
			if moved {
				n.bump()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Source is the list's stream topic (a State class). Each stream's always-on
// subscription follows the list from the composition the shell drew on its
// open: a change of a row's status or the current session redraws that row
// (#sess-…), any other change the whole #nav-list. A session stream records the
// session read through the last journal record it wrote to the browser, never
// past it: a record the stream has not delivered leaves the session Unread.
func (n *Nav) Source() stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" {
				return nil
			}
			go n.follow(sub)
			return nil
		}}
}

func (n *Nav) follow(sub stream.Subscription) {
	ctx, rq, sid := sub.Context(), sub.Env(), sub.Session()
	p := sub.Principal()
	rq.Principal = ui.Principal{Kind: p.Kind, ID: p.ID}
	who := reading.Principal(p.Kind, p.ID)
	changed := n.changed()
	s, err := n.current(ctx)
	if err != nil {
		n.d.Log("ui/nav: read the session list: %v", err)
	}
	last := n.model(ctx, rq, sid, 0, s)
	// The delivered cursor raises no event: a session stream looks at it every
	// Interval as well as on every change.
	var tick <-chan time.Time
	if sid != "" && n.d.Reads != nil {
		t := time.NewTicker(n.d.Interval)
		defer t.Stop()
		tick = t.C
	}
	var read readMark
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			// A record newly read raises the reading store's change, which wakes
			// this loop through changed to redraw.
			read = n.markRead(ctx, who, sub, read)
			continue
		case <-changed:
		}
		changed = n.changed()
		read = n.markRead(ctx, who, sub, read)
		if s, err = n.current(ctx); err != nil {
			continue
		}
		next := n.model(ctx, rq, sid, 0, s)
		n.push(sub, last, next)
		last = next
	}
}

// readMark is the seq a stream last recorded read; ok is false before it
// recorded one.
type readMark struct {
	seq event.Seq
	ok  bool
}

// markRead records sub's session read through the last record sub delivered
// when it is past m; it is the mark now recorded.
func (n *Nav) markRead(ctx context.Context, who string, sub stream.Subscription, m readMark) readMark {
	sid := sub.Session()
	if sid == "" || n.d.Reads == nil {
		return m
	}
	seq, ok := sub.Delivered()
	if !ok || (m.ok && seq <= m.seq) {
		return m
	}
	if err := n.d.Reads.Opened(ctx, who, sid, seq); err != nil {
		n.d.Log("ui/nav: record %s read: %v", sid, err)
		return m
	}
	return readMark{seq, true}
}

// push replaces what changed from last to next on sub: the rows whose mark
// changed when the list's shape is the same, the whole list otherwise.
func (n *Nav) push(sub stream.Subscription, last, next listView) {
	if !sameShape(last, next) {
		next.OOB = true
		sub.Replace("#"+ListID, func() (ui.SafeHTML, error) { return views.List.HTML(sub.Env(), next) })
		return
	}
	for i, g := range next.Groups {
		for j, r := range g.Rows {
			if o := last.Groups[i].Rows[j]; o.Status == r.Status && o.Current == r.Current && o.Pinned == r.Pinned && o.Marks == r.Marks {
				continue
			}
			r.OOB = true
			sub.Replace("#"+r.ID, func() (ui.SafeHTML, error) { return views.Row.HTML(sub.Env(), r) })
		}
	}
}

// sameShape reports whether a and b hold the same groups and rows, in order,
// with the same titles: what a row replacement cannot change.
func sameShape(a, b listView) bool {
	return a.Truncated == b.Truncated && slices.EqualFunc(a.Groups, b.Groups, func(x, y groupView) bool {
		return x.ID == y.ID && sameText(x.Title, y.Title) && slices.EqualFunc(x.Rows, y.Rows, func(r, s rowView) bool {
			return r.ID == s.ID && sameText(r.Title, s.Title)
		})
	})
}

// sameText reports whether a and b draw the same: the list's texts have no
// arguments.
func sameText(a, b kit.Text) bool { return a.Key() == b.Key() && a.Value() == b.Value() }
