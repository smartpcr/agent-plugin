package stream

import (
	"cmp"
	"errors"
	"fmt"
	"html"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// ErrParked is the error of a stream the hub closed to free a connection of its
// peer; it was sent park first.
var ErrParked = errors.New("stream: parked to free a connection")

// ErrReplaced is the error of an attention stream a newer one of its peer closed.
var ErrReplaced = errors.New("stream: replaced by a newer attention stream")

// ErrRevoked is the error of a stream whose principal lost the stream's rule.
var ErrRevoked = errors.New("stream: access to the stream was revoked")

// ErrReconnecting is the error of a tab that opened more than ReconnectBurst
// streams within ReconnectWindow; Connect returns it as a *ReconnectError.
var ErrReconnecting = errors.New("stream: the tab reconnects too fast")

// ReconnectError is Connect's refusal of a reconnect burst: the route answers
// 429 with Retry-After (api.md §6.2, stream/reconnecting).
type ReconnectError struct {
	// RetryAfter is when the tab's oldest open in the window leaves it.
	RetryAfter time.Duration
}

func (e *ReconnectError) Error() string {
	return fmt.Sprintf("%v; retry after %v", ErrReconnecting, e.RetryAfter)
}

func (e *ReconnectError) Unwrap() error { return ErrReconnecting }

// Problem is the 429 answer, its Retry-After in whole seconds and at least one.
func (e *ReconnectError) Problem() *web.Problem {
	secs := int((e.RetryAfter + time.Second - 1) / time.Second)
	return &web.Problem{Status: http.StatusTooManyRequests, Detail: "the stream reconnects too fast",
		RetryAfter: max(secs, 1)}
}

// admitLocked counts one open of tab, or refuses it past ReconnectBurst opens in
// ReconnectWindow; a refused open is not counted. The hub's lock is held.
func (h *hub) admitLocked(tab string, now time.Time) error {
	cut := now.Add(-h.cfg.ReconnectWindow)
	opens := slices.DeleteFunc(h.opens[tab], func(t time.Time) bool { return !t.After(cut) })
	if len(opens) >= h.cfg.ReconnectBurst {
		h.opens[tab] = opens
		return &ReconnectError{RetryAfter: opens[0].Sub(cut)}
	}
	h.opens[tab] = append(opens, now)
	return nil
}

// sweepOpensLocked forgets the tabs with no open in the window.
func (h *hub) sweepOpensLocked(now time.Time) {
	cut := now.Add(-h.cfg.ReconnectWindow)
	for tab, opens := range h.opens {
		if len(opens) == 0 || !opens[len(opens)-1].After(cut) {
			delete(h.opens, tab)
		}
	}
}

// counted reports whether c is among its peer's StreamsPerPeer: a session or
// shell stream of a known peer on plain HTTP. The attention stream holds its own
// one connection per peer, so it neither displaces a counted stream nor is parked.
func (c *Connection) counted() bool {
	return c.rq.Kind != KindAttention && !c.rq.TLS && c.rq.Peer != ""
}

// overflowLocked marks the streams c's arrival closes and returns them with why:
// a newer attention stream closes the older one of its peer; a counted stream
// over StreamsPerPeer parks the longest-open counted one. The hub's lock is held.
func (h *hub) overflowLocked(c *Connection) (victims []*Connection, cause error) {
	if c.rq.Peer == "" {
		return nil, nil
	}
	if c.rq.Kind == KindAttention {
		for o := range h.conns {
			if o != c && !o.closing && o.rq.Kind == KindAttention && o.rq.Peer == c.rq.Peer {
				o.closing = true
				victims = append(victims, o)
			}
		}
		return victims, ErrReplaced
	}
	if !c.counted() {
		return nil, nil
	}
	var open []*Connection
	for o := range h.conns {
		if !o.closing && o.counted() && o.rq.Peer == c.rq.Peer {
			open = append(open, o)
		}
	}
	if len(open) <= h.cfg.StreamsPerPeer {
		return nil, nil
	}
	slices.SortFunc(open, func(a, b *Connection) int {
		if d := a.started.Compare(b.started); d != 0 {
			return d
		}
		return cmp.Compare(a.serial, b.serial)
	})
	for _, o := range open[:len(open)-h.cfg.StreamsPerPeer] {
		o.closing = true
		victims = append(victims, o)
	}
	return victims, ErrParked
}

func (h *hub) Recheck(p *access.Principal) {
	h.mu.Lock()
	var conns []*Connection
	for c := range h.conns {
		if p == nil || c.rq.Principal == *p {
			conns = append(conns, c)
		}
	}
	h.mu.Unlock()
	for _, c := range conns {
		c.post(c.recheck)
	}
}

// recheck ends the stream with ErrRevoked when its principal lost the stream's
// own rule (api.md §6.2: a stream lives until its principal loses the rule),
// which closes its journal and stops its live tail. Otherwise it drops every
// subscription and attaches again what the principal may still see, so each
// source re-sends its baseline; on the writer. A region the browser shows whose
// writer was dropped and that no re-attached source drew again is cleared, so
// content the principal may no longer see does not stay on screen as current.
func (c *Connection) recheck() {
	if rq := c.rq; !rq.Access.IsZero() && !c.h.allows(c.ctx, rq.Access, rq.Principal, rq.Action, rq.Resources) {
		c.cancel(ErrRevoked)
		return
	}
	c.mu.Lock()
	shown := make(map[string]string, len(c.slots))
	for region, sl := range c.slots {
		shown[region] = sl.owner.topic
	}
	c.mu.Unlock()
	for _, sub := range slices.Clone(c.subs) {
		c.remove(sub)
	}
	c.attachAll()
	c.mu.Lock()
	var gone []string
	for region := range shown {
		if c.slots[region] == nil {
			gone = append(gone, region)
		}
	}
	c.mu.Unlock()
	slices.Sort(gone)
	for _, region := range gone {
		if !c.write(stateEvent(shown[region]), "", clearedRegion(region)) {
			c.cancel(nil)
			return
		}
	}
}

// clearedRegion empties a region whose source the principal may no longer see.
func clearedRegion(region string) string {
	return fmt.Sprintf(`<div id="%s" hx-swap-oob="true" data-revoked="true"></div>`,
		html.EscapeString(strings.TrimPrefix(region, "#")))
}
