package side

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Topic is the side panel's stream topic.
const Topic = "side"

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
func (s Surface) Source() stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != "" || sub.Session() == "" || sub.Env().Side == "" {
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
	changed := s.Tabs.Changed()
	last := s.shape(ctx, p, sid)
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
		next := s.shape(ctx, p, sid)
		if next == last || next == "" {
			continue
		}
		last = next
		sub.Replace("#side", func() (ui.SafeHTML, error) { return s.panel(ctx, rq, string(sid), rq.Side, true) })
	}
}

// shape is what of who's side state in sid the panel draws the strips from:
// each tab's id, address and pane, in order, and the split; "" when it
// cannot be read.
func (s Surface) shape(ctx context.Context, who access.Principal, sid session.ID) string {
	st, err := s.State(ctx, who, sid)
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
