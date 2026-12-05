package side

import (
	"context"
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
)

// Topic is the side panel's stream topic.
const Topic = "side"

type liveData struct {
	ID   string
	Body ui.SafeHTML
	OOB  bool
}

var (
	liveSet = template.Must(kit.Template("side-live").Parse(
		`{{define "side/live"}}<div class="side-live" id="{{.ID}}"{{if .OOB}} hx-swap-oob="true"{{end}}>{{.Body.HTML}}</div>{{end}}`))
	liveView = ui.Register[liveData]("side/live", liveSet)
)

// LiveID is the element id of tab id's body when the tab has a Rev.
func LiveID(id string) string {
	return "side-live-" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, id)
}

// Poll is how often a session stream looks for a change this process did not
// make: another process's write to the same home, or a kind's roster (a
// terminal created or ended).
var Poll = 2 * time.Second

// Source is the side state's stream topic (a State class, ui-sidebar-workspace.md
// §6.2 "side (the strip of a session)"). A session stream whose page shows the
// side panel (side=) follows the person's side state in that session: when the
// tabs, their panes or the split change, by this page, another page or
// another process, #side is drawn again for the page's own selection
// (side, side2). A change that leaves them as they were draws nothing, so a
// terminal tab's frame is not reloaded for nothing. A page without the panel
// is not opened one (the host does not move a person's panel).
//
// A shown tab whose kind gives it a Rev (an agent's terminal screen) has its
// body alone drawn again when only the Rev changes. Every session page's
// header toggle (#side-toggle) is drawn again when its mark changes (an
// agent's terminal begins or ends, DH-ADR-UISIDE-7) and, on a page without
// the panel, when the tab it opens changes; the panel stays as it is.
func (s Surface) Source() stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" || sub.Session() == "" {
				return nil
			}
			go s.follow(sub)
			return nil
		}}
}

func (s Surface) follow(sub stream.Subscription) {
	ctx, rq, sid := sub.Context(), sub.Env(), sub.Session()
	p := sub.Principal()
	rq.Principal = ui.Principal{Kind: p.Kind, ID: p.ID}
	open := rq.Side != ""
	changed := s.Tabs.Changed()
	st, err := s.State(ctx, p, sid)
	last, revs, mark := shape(st, err), s.revs(rq, st, err), s.toggleKey(st, err, string(sid), open)
	t := time.NewTicker(Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			changed = s.Tabs.Changed()
		case <-t.C:
		}
		st, err := s.State(ctx, p, sid)
		if err != nil {
			continue
		}
		if m := s.toggleKey(st, err, string(sid), open); m != mark {
			mark = m
			sub.Replace("#"+ToggleID, func() (ui.SafeHTML, error) { return s.toggle(ctx, rq, string(sid), true) })
		}
		if !open {
			continue
		}
		next, nrevs := shape(st, err), s.revs(rq, st, err)
		if next != last {
			last, revs = next, nrevs
			sub.Replace("#side", func() (ui.SafeHTML, error) { return s.panel(ctx, rq, string(sid), rq.Side, true) })
			continue
		}
		for id, rev := range nrevs {
			if revs[id] == rev {
				continue
			}
			sub.Replace("#"+LiveID(id), func() (ui.SafeHTML, error) { return s.live(ctx, rq, sid, id) })
		}
		revs = nrevs
	}
}

// revs is the Rev of each tab with one that rq's page shows.
func (s Surface) revs(rq ui.Req, st State, err error) map[string]string {
	out := map[string]string{}
	if err != nil || rq.Side == "" {
		return out
	}
	for _, t := range st.Tabs {
		if t.Rev != "" && (t.ID == rq.Side || t.ID == rq.Side2) {
			out[t.ID] = t.Rev
		}
	}
	return out
}

// live is tab id's body alone, out of band.
func (s Surface) live(ctx context.Context, rq ui.Req, sid session.ID, id string) (ui.SafeHTML, error) {
	st, err := s.State(ctx, principal(rq), sid)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	t, ok := st.Tab(id)
	if !ok {
		return ui.SafeHTML{}, nil
	}
	k, ok := s.Kinds.Kind(t.Kind)
	if !ok {
		return ui.SafeHTML{}, nil
	}
	b, err := k.Body(ctx, rq, sid, t.Addr)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return liveView.HTML(rq, liveData{ID: LiveID(id), Body: b, OOB: true})
}

// toggleKey is what the header toggle is drawn from: the marked tab and, on a
// page without the panel, the tab it opens.
func (s Surface) toggleKey(st State, err error, sid string, open bool) string {
	if err != nil {
		return ""
	}
	href, mark := toggleOf(st, sid)
	if open {
		return mark
	}
	return mark + "|" + href
}

// shape is what of a side state the panel draws the strips from: each tab's
// id, address and pane, in order, and the split; "" when it cannot be read.
func shape(st State, err error) string {
	if err != nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%t", st.Split)
	for _, t := range st.Tabs {
		fmt.Fprintf(&b, "|%s %q %d", t.ID, t.Addr, paneOf(st, t))
	}
	return b.String()
}
