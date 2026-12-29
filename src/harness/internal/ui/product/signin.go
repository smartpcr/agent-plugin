package product

import (
	"context"
	"crypto/rand"
	"html/template"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// SignInTopic is the stream source that tells open pages of a new browser's
// sign-in (P-266).
const SignInTopic = "signin"

// signInData is one notice. It never names the new session: no peer id, no
// browser label.
type signInData struct {
	ID        string
	At        time.Time
	RevokeAll string
	Token     string
}

// The notice is appended to #notices beside #shell-notices, which each
// connection redraws, so it stays until the page state script dismisses it.
var signInView = ui.Register[signInData]("product.signin", template.Must(ui.Template("product.signin").Parse(
	`{{define "product.signin"}}<div hx-swap-oob="beforeend:#notices"><div id="{{.ID}}" class="product-signin" role="alert" data-notice="signin">`+
		`<p>{{t "product.sign-in"}} <time datetime="{{.At.UTC.Format "2006-01-02T15:04:05Z07:00"}}">{{.At.Local.Format "2006-01-02 15:04:05 MST"}}</time></p>`+
		`<form hx-post="{{.RevokeAll}}"><input type="hidden" name="_token" value="{{.Token}}"><button type="submit" class="k-button" data-variant="danger">{{t "product.sign-out-all"}}</button></form>`+
		`<button type="button" class="k-button" data-variant="ghost" data-notice-dismiss>{{t "product.dismiss"}}</button></div></div>{{end}}`)))

// SignIns holds the open owner streams a sign-in is announced on.
type SignIns struct {
	log    func(format string, args ...any)
	render func(ui.Req, signInData) (ui.SafeHTML, error)

	mu   sync.Mutex
	subs map[stream.Subscription]struct{}
}

// NewSignIns is a SignIns with no stream open. log takes a notice that could not
// be drawn.
func NewSignIns(log func(format string, args ...any)) *SignIns {
	return &SignIns{log: log, render: signInView.HTML, subs: map[stream.Subscription]struct{}{}}
}

// Source keeps each stream's always-on subscription while it is open. The
// attention stream has no page to draw a notice on.
func (n *SignIns) Source() stream.Source {
	return stream.Source{Topic: SignInTopic, Class: stream.Notice, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" || stream.Attention(sub) {
				return nil
			}
			n.mu.Lock()
			n.subs[sub] = struct{}{}
			n.mu.Unlock()
			context.AfterFunc(sub.Context(), func() {
				n.mu.Lock()
				defer n.mu.Unlock()
				delete(n.subs, sub)
			})
			return nil
		}}
}

// Announce sends every open stream one notice of s, unless s renewed the session
// of a browser that was already signed in: its other tabs may be open, and no new
// browser came. A new browser's own page opens its stream only after the sign-in,
// so it gets none. A page whose notice cannot be drawn is logged, without its form
// token, and the others still get theirs.
func (n *SignIns) Announce(s auth.SignIn) {
	if s.Renewed {
		return
	}
	n.mu.Lock()
	subs := make([]stream.Subscription, 0, len(n.subs))
	for sub := range n.subs {
		subs = append(subs, sub)
	}
	n.mu.Unlock()
	id := "signin-" + rand.Text()
	for _, sub := range subs {
		if sub.Context().Err() != nil {
			continue
		}
		rq := sub.Env()
		html, err := n.render(rq, signInData{ID: id, At: s.At, RevokeAll: auth.RevokeAllPath, Token: rq.FormToken})
		if err != nil {
			reason := err.Error()
			if rq.FormToken != "" {
				reason = strings.ReplaceAll(reason, rq.FormToken, "[form token]")
			}
			n.log("ui.product: draw the sign-in notice of an open page: %s", reason)
			continue
		}
		sub.Notify(stream.Event{Data: html})
	}
}
