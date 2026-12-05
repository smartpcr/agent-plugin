package interaction

import (
	"context"
	"fmt"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// AttentionTopic is the source that feeds the attention stream.
const AttentionTopic = "interaction.attention"

// Titles is a session's title, "" when it has none or cannot be read.
type Titles func(ctx context.Context, sid session.ID) string

type attentionData struct {
	ID      string
	Session session.ID
	Kind    string
	Title   string
	Body    msg.Key
	// Settled says the item ID no longer waits: the browser drops it from the
	// tab-title marker and shows nothing.
	Settled bool
}

// KindTurn is the attention kind of a turn that finished.
const KindTurn = "turn"

var attentionView = ui.Register[attentionData]("interaction/attention", views)

// Attention feeds the attention stream (A19, api.md §6.2, DH-ADR-GOUISTACK-9):
// on the one attention stream per browser, and on no other stream, it sends an
// EventAttention for every item of the "ui" channel pending when the stream
// opens and for each one that arrives later, once per item while it is
// pending; a settled event when a told item stops waiting; and one event per
// turn a root session finishes (TurnEnded). An event names the root session,
// its title and the kind, never transcript content; the browser's notify
// script turns it into a notification and the tab-title marker.
type Attention struct {
	reg    human.Registry
	a      *Answerer
	titles Titles

	mu   sync.Mutex
	subs map[stream.Subscription]struct{}
}

// NewAttention is the attention feed over reg's items answered through a.
func NewAttention(reg human.Registry, a *Answerer, titles Titles) *Attention {
	return &Attention{reg: reg, a: a, titles: titles, subs: map[stream.Subscription]struct{}{}}
}

// AttentionSource is NewAttention(reg, a, titles).Source().
func AttentionSource(reg human.Registry, a *Answerer, titles Titles) stream.Source {
	return NewAttention(reg, a, titles).Source()
}

func (t *Attention) send(sub stream.Subscription, d attentionData) {
	if t.titles != nil && !d.Settled {
		d.Title = t.titles(sub.Context(), d.Session)
	}
	if html, err := attentionView.HTML(sub.Env(), d); err == nil {
		sub.Notify(stream.Event{Name: stream.EventAttention, Data: html})
	}
}

// TurnEnded tells every open attention stream that turn of the root session
// sid finished; the event's id is the session and the turn, so a browser
// tells it once.
func (t *Attention) TurnEnded(sid session.ID, turn int) {
	t.mu.Lock()
	subs := make([]stream.Subscription, 0, len(t.subs))
	for s := range t.subs {
		subs = append(subs, s)
	}
	t.mu.Unlock()
	d := attentionData{ID: fmt.Sprintf("%s/turn/%d", sid, turn), Session: sid, Kind: KindTurn, Body: msg.AttentionTurn}
	for _, s := range subs {
		if s.Context().Err() == nil {
			t.send(s, d)
		}
	}
}

// Source is the attention stream's source.
func (t *Attention) Source() stream.Source {
	return stream.Source{Topic: AttentionTopic, Class: stream.Notice, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" || !stream.Attention(sub) {
				return nil
			}
			told := map[human.ID]session.ID{}
			changed := t.a.Changed()
			tell := func() {
				now := map[human.ID]session.ID{}
				defer func() { told = now }()
				for _, it := range t.reg.PendingAll() {
					if _, settled, _, ok := t.a.Lookup(it.ID); !ok || settled {
						continue
					}
					if sid, ok := told[it.ID]; ok {
						now[it.ID] = sid
						continue
					}
					d := attentionData{ID: string(it.ID), Session: rootOf(t.reg, it.To.Agent, it.Session), Kind: string(it.Kind), Body: msg.AttentionApproval}
					if it.Kind == human.KindQuestion {
						d.Body = msg.AttentionQuestion
					}
					now[it.ID] = d.Session
					t.send(sub, d)
				}
				for id, sid := range told {
					if _, ok := now[id]; !ok {
						t.send(sub, attentionData{ID: string(id), Session: sid, Settled: true})
					}
				}
			}
			tell()
			t.mu.Lock()
			t.subs[sub] = struct{}{}
			t.mu.Unlock()
			go func() {
				defer func() {
					t.mu.Lock()
					delete(t.subs, sub)
					t.mu.Unlock()
				}()
				for {
					select {
					case <-sub.Context().Done():
						return
					case <-changed:
						changed = t.a.Changed()
						tell()
					}
				}
			}()
			return nil
		}}
}
