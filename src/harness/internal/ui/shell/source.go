package shell

import (
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// streamed are the regions a shell event redraws, each with the element of the
// layout it fills. #notices keeps the notices htmx appends beside the region's,
// and #header its title. The keyed aside is drawn for the side tab the stream's
// URL names (side=, which the stream script copies from the page's URL).
var streamed = []struct {
	region, id string
	keyed      bool
}{
	{RegionNotices, "shell-notices", false}, {RegionNav, "nav", false}, {RegionHeader, "shell-header", false},
	{RegionAside, "aside", true}, {RegionKeys, "ui-keys", false},
}

type oob struct {
	ID    string
	Epoch uint64
	Inner ui.SafeHTML
}

var oobView = ui.Register[oob]("shell.oob", template.Must(ui.Template("shell.oob").Parse(
	`{{define "shell.oob"}}<div id="{{.ID}}" hx-swap-oob="innerHTML" data-shell-epoch="{{.Epoch}}">{{.Inner.HTML}}</div>{{end}}`)))

// Source is the shell's stream topic (stream.EventShell, a State class): each
// stream's always-on subscription draws #notices, #nav, #header's controls, #aside
// and the shortcut table #ui-keys
// when it opens, and again on every change of the shell's Epoch, one shell event
// per region carrying the epoch it was drawn at. A page composed before a
// component loaded or unloaded so catches up without a reload, and a reconnect
// catches up on a change it missed. The listener ends with the subscription.
func Source(s Shell) stream.Source {
	return stream.Source{Topic: stream.EventShell, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" {
				return nil
			}
			changed := s.Changed()
			redraw(s, sub)
			go func() {
				for {
					select {
					case <-sub.Context().Done():
						return
					case <-changed:
					}
					changed = s.Changed()
					redraw(s, sub)
				}
			}()
			return nil
		}}
}

// redraw replaces every streamed region of sub; each draws when it is written,
// so the latest composition wins.
func redraw(s Shell, sub stream.Subscription) {
	for _, r := range streamed {
		sc := Scope{Session: string(sub.Session())}
		if r.keyed {
			sc.Key = sub.Env().Side
		}
		sub.Replace("#"+r.id, func() (ui.SafeHTML, error) {
			inner := s.RenderRegion(sub.Context(), sub.Env(), r.region, sc, ui.SafeHTML{})
			return oobView.HTML(sub.Env(), oob{ID: r.id, Epoch: s.Epoch(), Inner: inner})
		})
	}
}
