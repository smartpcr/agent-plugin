package stream

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
)

// ErrInterestCap is Watch's error past InterestsPerTab interests.
var ErrInterestCap = errors.New("stream: the tab watches the most interests it may")

// Interest is one live region a tab shows: a topic and a key within it (a
// directory, a roster). It is added only on the server, by a fragment route that
// renders the region (rq.Tab().Watch), and removed by Unwatch.
type Interest struct {
	Topic string
	Key   string
}

// Tab is one browser tab (architecture.md §4.3, I-6). Its id is minted into the
// page at first render and carried by the X-Dsh-Tab header and the tab= query. It
// is memory only, and dropped TabGrace after its last stream closed; a stream
// naming an id the hub does not know gets reset first. Its fields are guarded by
// the hub's lock.
type Tab struct {
	h         *hub
	id        string
	principal access.Principal
	interests []Interest
	streams   map[*Connection]struct{}
	// lastClosed is when the last stream closed, or the mint when none opened.
	lastClosed time.Time
	parked     bool
}

// ID is the tab's id.
func (t *Tab) ID() string { return t.id }

// Principal is who the tab acts as.
func (t *Tab) Principal() access.Principal { return t.principal }

// Interests are the tab's interests in the order they were added.
func (t *Tab) Interests() []Interest {
	t.h.mu.Lock()
	defer t.h.mu.Unlock()
	return slices.Clone(t.interests)
}

// LastStreamClosed is when the tab's last stream closed; zero while one is open.
func (t *Tab) LastStreamClosed() time.Time {
	t.h.mu.Lock()
	defer t.h.mu.Unlock()
	if len(t.streams) > 0 {
		return time.Time{}
	}
	return t.lastClosed
}

// Parked reports whether the tab's last stream was parked.
func (t *Tab) Parked() bool {
	t.h.mu.Lock()
	defer t.h.mu.Unlock()
	return t.parked
}

// Watch adds the interest {topic, key}; a repeat is no change. Past
// InterestsPerTab it fails with ErrInterestCap. Each open stream of the tab
// attaches the topic's source for key and sends its baseline.
func (t *Tab) Watch(topic, key string) error {
	in := Interest{Topic: topic, Key: key}
	t.h.mu.Lock()
	if slices.Contains(t.interests, in) {
		t.h.mu.Unlock()
		return nil
	}
	if len(t.interests) >= t.h.cfg.InterestsPerTab {
		t.h.mu.Unlock()
		return ErrInterestCap
	}
	t.interests = append(t.interests, in)
	// Posting under the lock keeps each stream's operations in the order of the
	// interest changes, so a racing Unwatch's detach always follows this attach.
	for _, c := range t.openStreams() {
		c.post(func() { c.attachTopic(in) })
	}
	t.h.mu.Unlock()
	return nil
}

// Unwatch removes the interest {topic, key}: each open stream of the tab detaches
// it and forgets the regions it wrote.
func (t *Tab) Unwatch(topic, key string) {
	in := Interest{Topic: topic, Key: key}
	t.h.mu.Lock()
	i := slices.Index(t.interests, in)
	if i < 0 {
		t.h.mu.Unlock()
		return
	}
	t.interests = slices.Delete(t.interests, i, i+1)
	for _, c := range t.openStreams() {
		c.post(func() { c.detach(in) })
	}
	t.h.mu.Unlock()
}

// openStreams is the tab's open streams; the hub's lock is held.
func (t *Tab) openStreams() []*Connection {
	out := make([]*Connection, 0, len(t.streams))
	for c := range t.streams {
		out = append(out, c)
	}
	return out
}

// newTabID is 16 random hex characters.
func newTabID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (h *hub) NewTab(p access.Principal) *Tab {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sweepLocked()
	id := newTabID()
	for h.tabs[id] != nil {
		id = newTabID()
	}
	return h.addTabLocked(id, p)
}

func (h *hub) Tab(id string, p access.Principal) (*Tab, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sweepLocked()
	t, ok := h.tabs[id]
	if !ok || t.principal != p {
		return nil, false
	}
	return t, true
}

func (h *hub) addTabLocked(id string, p access.Principal) *Tab {
	t := &Tab{h: h, id: id, principal: p, streams: map[*Connection]struct{}{}, lastClosed: h.opts.Now()}
	h.tabs[id] = t
	return t
}

// sweepLocked drops every tab with no open stream whose last one closed more than
// TabGrace ago; the hub's lock is held.
func (h *hub) sweepLocked() {
	now := h.opts.Now()
	for id, t := range h.tabs {
		if len(t.streams) == 0 && now.Sub(t.lastClosed) > h.cfg.TabGrace {
			delete(h.tabs, id)
		}
	}
	h.sweepOpensLocked(now)
}
