package interaction

import (
	"context"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// keepSettled is how many settled items the answerer remembers, so a tab that
// drew one pending redraws it settled.
const keepSettled = 256

// Answerer is the "ui" channel's answerer. Deliver keeps the item and Withdraw
// marks it settled; neither waits for a browser. Every change closes the
// channel Changed returned, for the stream source to redraw.
type Answerer struct {
	mu      sync.Mutex
	items   map[human.ID]Item
	settled map[human.ID]human.Reason
	order   []human.ID
	changed chan struct{}
}

// NewAnswerer is an answerer holding no item.
func NewAnswerer() *Answerer {
	return &Answerer{items: map[human.ID]Item{}, settled: map[human.ID]human.Reason{}, changed: make(chan struct{})}
}

// Deliver keeps it, drawn by Build, until it is withdrawn.
func (a *Answerer) Deliver(_ context.Context, it human.Item) error {
	b := Build(it)
	a.mu.Lock()
	a.items[it.ID] = b
	a.bumpLocked()
	a.mu.Unlock()
	return nil
}

// Withdraw marks id settled for why (the outcome).
func (a *Answerer) Withdraw(id human.ID, why human.Reason) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.items[id]; !ok {
		return
	}
	if len(a.order) == keepSettled {
		old := a.order[0]
		a.order = a.order[1:]
		delete(a.settled, old)
		delete(a.items, old)
	}
	a.order = append(a.order, id)
	a.settled[id] = why
	a.bumpLocked()
}

// Changed is closed at the next change.
func (a *Answerer) Changed() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.changed
}

// Touch signals a change the answerer does not hold, so the streams redraw: a
// question answered late, through question.reply, changed the questions fold.
func (a *Answerer) Touch() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bumpLocked()
}

// Lookup is the item id as drawn, whether it has settled and why.
func (a *Answerer) Lookup(id human.ID) (it Item, settled bool, why human.Reason, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	it, ok = a.items[id]
	why, settled = a.settled[id]
	return it, settled, why, ok
}

// rooted is the item id as drawn, whether it has settled and why, after noting
// root as the session whose region lists it, so a baseline drawn once its
// subagent is gone still lists it there.
func (a *Answerer) rooted(id human.ID, root session.ID) (it Item, settled bool, why human.Reason, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	it, ok = a.items[id]
	if ok {
		it.Root = root
		a.items[id] = it
	}
	why, settled = a.settled[id]
	return it, settled, why, ok
}

// Recent is the settled items the answerer remembers, oldest first, each as
// drawn with why it settled.
func (a *Answerer) Recent() []Row {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Row, 0, len(a.order))
	for _, id := range a.order {
		out = append(out, Row{Item: a.items[id], Settled: true, Why: a.settled[id]})
	}
	return out
}

func (a *Answerer) bumpLocked() {
	close(a.changed)
	a.changed = make(chan struct{})
}
