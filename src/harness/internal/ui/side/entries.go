package side

import (
	"context"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// The start page's entry choices (DH-ADR-UISIDE-9): each kind's "new" button
// is an entry a person may hide, kept in the stored list side.hidden; the
// panel's More menu holds the hidden ones and the plugin links.
const (
	HiddenPref   = "side.hidden"
	MoreID       = "side-more"
	RouteEntries = "side.entries"
	PathEntries  = "/side/entries"
)

// Entries are the start page's hideable entries.
type Entries struct {
	List  entries.List
	Links func(p ui.Principal) (plugins, create string)
}

// newEntries are the "new" buttons of the registered kinds for rq, each drawn
// and marked Hidden when the person hid it.
func (s Surface) newEntries(ctx context.Context, rq ui.Req, sid string) []shell.Entry {
	var hidden []string
	if s.Entries != nil {
		hidden = s.Entries.List.Get(ctx, principal(rq))
	}
	var out []shell.Entry
	for _, k := range s.Kinds.All() {
		if k.New == nil {
			continue
		}
		h, err := newView.HTML(rq, newForm{Action: k.New(sid), Label: rq.T(k.NewLabel), Token: rq.FormToken})
		if err != nil {
			if s.Log != nil {
				s.Log("ui/side: drawing the new button of %s: %v", k.Name, err)
			}
			continue
		}
		out = append(out, shell.Entry{ID: k.Name, Label: k.NewLabel, Hidden: slices.Contains(hidden, k.Name), HTML: h})
	}
	return out
}

// more is the start page's More menu for rq; nothing when no list is kept.
func (s Surface) more(rq ui.Req, es []shell.Entry) (ui.SafeHTML, error) {
	if s.Entries == nil {
		return ui.SafeHTML{}, nil
	}
	m := entries.Menu{ID: MoreID, Action: PathEntries, Token: rq.FormToken, Entries: es}
	if s.Entries.Links != nil {
		m.Plugins, m.Create = s.Entries.Links(rq.Principal)
	}
	return entries.Draw(rq, m)
}

// entriesRoute is side.entries: it hides or shows a kind's "new" button.
func (s Surface) entriesRoute() web.Route {
	return entries.Route(RouteEntries, PathEntries, s.Entries.List, func(context.Context, ui.Req) []string {
		var ids []string
		for _, k := range s.Kinds.All() {
			if k.New != nil {
				ids = append(ids, k.Name)
			}
		}
		return ids
	})
}
