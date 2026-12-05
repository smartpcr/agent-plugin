package interaction

import (
	"context"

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
	ID      human.ID
	Session session.ID
	Kind    human.Kind
	Title   string
	Body    msg.Key
}

var attentionView = ui.Register[attentionData]("interaction/attention", views)

// AttentionSource is the source of the attention stream (A19, api.md §6.2):
// on the one attention stream per browser, and on no other stream, it sends an
// EventAttention for every item of the "ui" channel pending when the stream
// opens and for each one that arrives later, once per item while it is pending. The event names
// the root session, its title and the kind of item, never transcript content;
// the browser's notify script turns it into a notification.
func AttentionSource(reg human.Registry, a *Answerer, titles Titles) stream.Source {
	return stream.Source{Topic: AttentionTopic, Class: stream.Notice, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" || !stream.Attention(sub) {
				return nil
			}
			told := map[human.ID]bool{}
			changed := a.Changed()
			tell := func() {
				now := map[human.ID]bool{}
				defer func() { told = now }()
				for _, it := range reg.PendingAll() {
					if _, settled, _, ok := a.Lookup(it.ID); !ok || settled {
						continue
					}
					now[it.ID] = true
					if told[it.ID] {
						continue
					}
					d := attentionData{ID: it.ID, Session: rootOf(reg, it.To.Agent, it.Session), Kind: it.Kind, Body: msg.AttentionApproval}
					if it.Kind == human.KindQuestion {
						d.Body = msg.AttentionQuestion
					}
					if titles != nil {
						d.Title = titles(sub.Context(), d.Session)
					}
					if html, err := attentionView.HTML(sub.Env(), d); err == nil {
						sub.Notify(stream.Event{Name: stream.EventAttention, Data: html})
					}
				}
			}
			tell()
			go func() {
				for {
					select {
					case <-sub.Context().Done():
						return
					case <-changed:
						changed = a.Changed()
						tell()
					}
				}
			}()
			return nil
		}}
}
