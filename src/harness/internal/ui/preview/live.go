package preview

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Topic is an open preview's interest, keyed InterestKey(sid, kind, path).
// When the file changes, a light preview (text, Markdown, image) is drawn
// again in place; a heavier one (PDF, sheet, office) keeps what it shows and
// says the file changed, with a reload link (ui-sidebar-workspace.md §6.2).
// A file no watch or poll can follow any more is marked stale.
const Topic = "preview"

// InterestKey is the key of the kind preview of p in session sid.
func InterestKey(sid session.ID, kind Kind, p string) string {
	return string(sid) + "/" + string(kind) + "/" + p
}

func splitKey(key string) (session.ID, Kind, string, bool) {
	sid, rest, ok := strings.Cut(key, "/")
	kind, p, ok2 := strings.Cut(rest, "/")
	return session.ID(sid), Kind(kind), p, ok && ok2 && sid != "" && p != ""
}

// redraws are the kinds drawn again when their file changes.
var redraws = map[Kind]bool{KindText: true, KindMarkdown: true, KindImage: true}

type changedData struct {
	Reload, Problem string
	Stale           bool
}

var errBadKey = errors.New("ui/preview: a preview interest is keyed <session>/<kind>/<path>")

// Live serves the preview topic over the same reader and directories as the
// routes.
type Live struct{ d Deps }

// NewLive is the preview topic over d's reader and working directories.
func NewLive(d Deps) *Live {
	d.Limits = d.Limits.withDefaults()
	return &Live{d: d}
}

// Source is the preview topic, decided on the key's session as the routes are.
func (l *Live) Source() stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.On(access.Session("sid")),
		Resources: func(_ context.Context, key string) ([]access.Resource, error) {
			sid, _, _, ok := splitKey(key)
			if !ok {
				return nil, errBadKey
			}
			return []access.Resource{{Kind: access.ResourceSession, ID: string(sid)}}, nil
		},
		Open: func(sub stream.Subscription) error {
			if sub.Key() == "" {
				return nil
			}
			go l.follow(sub)
			return nil
		}}
}

// follow waits for changes of the previewed file; the route drew the first
// page, so nothing is drawn until the file changes.
func (l *Live) follow(sub stream.Subscription) {
	ctx := sub.Context()
	sid, kind, p, _ := splitKey(sub.Key())
	notice := changedData{Reload: href("/sessions/"+url.PathEscape(string(sid))+"/preview", url.Values{"path": {p}, "as": {string(kind)}})}
	tell := func(c changedData) {
		sub.Replace("#pv-changed", func() (ui.SafeHTML, error) { return changedView.HTML(sub.Env(), c) })
	}
	var svc *wsfiles.Service
	if l.d.Files != nil {
		svc, _ = l.d.Files()
	}
	var root string
	var err error
	if svc != nil && l.d.Dir != nil {
		root, err = l.d.Dir(sid)
	}
	var changes <-chan struct{}
	if svc != nil && err == nil && root != "" && watchable(p) {
		changes, err = svc.Watch(ctx, root, p)
	}
	if changes == nil {
		notice.Stale = true
		tell(notice)
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-changes:
			if !ok {
				if ctx.Err() == nil {
					notice.Stale = true
					tell(notice)
				}
				return
			}
		}
		if !redraws[kind] {
			tell(notice)
			continue
		}
		pg, err := l.d.page(ctx, sub.Env(), svc, root, string(sid), view{path: p, kind: kind, line: 1})
		if err != nil {
			c := notice
			if c.Problem = string(herr.Kind(err)); c.Problem == "" {
				c.Problem = "unreadable"
			}
			tell(c)
			continue
		}
		pg.OOB = true
		sub.Replace("#pv", func() (ui.SafeHTML, error) { return pageView.HTML(sub.Env(), pg) })
	}
}

// watchable reports whether a preview of p can be followed: watching stays
// inside the session's directory.
func watchable(p string) bool {
	return p != "" && !filepath.IsAbs(p) && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "\\")
}

// retarget makes key the tab's only preview interest: the tab shows one
// preview in #pv, so the interest of the one it replaced is retired first,
// which also frees the regions that subscription wrote. An empty key only
// retires. A tab that cannot list its interests (no stream) watches nothing.
func retarget(tab interface {
	Watch(topic, key string) error
	Unwatch(topic, key string)
}, key string) {
	lister, ok := tab.(interface{ Interests() []stream.Interest })
	if !ok {
		return
	}
	for _, in := range lister.Interests() {
		if in.Topic == Topic && in.Key != key {
			tab.Unwatch(Topic, in.Key)
		}
	}
	if key != "" {
		_ = tab.Watch(Topic, key)
	}
}
