package nav

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	sviews "github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav/reading"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the component's catalogue name.
const Name = "ui.nav"

// ContributionID is the list's contribution to shell.nav.
const ContributionID = "nav.sessions"

// RegionMark is the List region in each session row's status cell, scoped to
// that row's session: another component's mark on the session (P-42 (1)).
const RegionMark = "nav.session.mark"

// Key is the component's service. It is provided once RegionMark is declared and
// withdrawn with it, so a component that marks rows injects Key and follows the
// list whenever it loads.
var Key = cordis.NewServiceKey[*Nav](Name)

// DeclareMarks declares RegionMark on s as an effect of ctx and answers the
// Deps.Marks that draws it.
func DeclareMarks(ctx *cordis.Context, s shell.Shell) (func(context.Context, ui.Req, session.ID) ui.SafeHTML, error) {
	if err := s.Declare(ctx, shell.Region{Name: RegionMark, Kind: shell.List, Doc: "marks in a session row's status cell"}); err != nil {
		return nil, err
	}
	return func(ctx context.Context, rq ui.Req, sid session.ID) ui.SafeHTML {
		return s.RenderRegion(ctx, rq, RegionMark, shell.Scope{Session: string(sid)}, ui.SafeHTML{})
	}, nil
}

// Component is ui.nav: it opens the reading records on storage.db, contributes
// the list to shell.nav, registers its stream topic and runs its watcher. The
// session store, the agents, the pending interactions and the access service are
// the ones the tree provides when the list is read; one not loaded reads as
// none.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	s, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	reads, err := reading.Open(context.Background(), db)
	if err != nil {
		return err
	}
	marks, err := DeclareMarks(ctx, s)
	if err != nil {
		return err
	}
	t := &tree{ctx: ctx, db: db}
	n := New(Deps{
		Sessions: t.sessions,
		Access:   func() (access.Service, bool) { return access.Key.Lookup(ctx) },
		Running: func(sid session.ID) bool {
			agents, ok := agent.Agents.Lookup(ctx)
			if !ok || agents == nil {
				return false
			}
			a, ok := agents.Get(sid)
			return ok && a.Status() == agent.StatusRunning
		},
		Pending: func() []session.ID {
			h, ok := human.Key.Lookup(ctx)
			if !ok || h == nil {
				return nil
			}
			var out []session.ID
			for _, it := range h.PendingAll() {
				out = append(out, it.Session)
			}
			return out
		},
		Reads: reads,
		Title: t.title,
		Menus: func(kind string) bool {
			r, ok := menu.RegistryKey.Lookup(ctx)
			return ok && r != nil && r.Has(kind)
		},
		OpenIn: func(who ui.Principal) bool {
			rt, _ := web.Key.Lookup(ctx)
			return entries.OpensIn(rt, who)
		},
		Marks: marks,
		Log:   ctx.Logger().Warnf,
	})
	if err := s.Contribute(ctx, shell.Contribution{Region: shell.RegionNav, ID: ContributionID, Render: n.Render}); err != nil {
		return err
	}
	if err := hub.Register(ctx, n.Source()); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, n.Routes()...); err != nil {
		return err
	}
	if err := moreEntries(ctx, s, routes); err != nil {
		return err
	}
	_, err = ctx.Effect("watch", func() (cordis.Disposer, error) {
		wctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); n.Watch(wctx) }()
		return func() error { cancel(); <-done; return nil }, nil
	})
	if err != nil {
		return err
	}
	_, err = Key.Provide(ctx, n)
	return err
}, cordis.WithInject(shell.Key.Name(), stream.Key.Name(), kv.DBKey.Name(), web.Key.Name(), prefs.Key.Name()))

// tree reads the session store of the component's tree on each read, grouped by
// the home database's workspace registry, opened once.
type tree struct {
	ctx *cordis.Context
	db  kv.DB

	mu  sync.Mutex
	reg *workspace.Registry
	// logged is the title each session without a stored title row has in its log.
	logged map[session.ID]loggedTitle
}

// loggedTitle is the newest title in the first head records of a log.
type loggedTitle struct {
	head event.Seq
	text string
}

func (t *tree) sessions() (Lister, bool) {
	st, ok := session.StoreKey.Lookup(t.ctx)
	if !ok || st == nil {
		return nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reg == nil {
		reg, err := workspace.Open(context.Background(), t.db)
		if err != nil {
			t.ctx.Logger().Errorf("ui/nav: open the workspace registry: %v", err)
			return nil, false
		}
		t.reg = reg
	}
	return query.New(st, query.WithWorkspaces(t.reg)), true
}

// titleFold reads the title fold's stored rows; its config shapes only the
// fallback a row already holds.
var titleFold = title.TitleFold(title.Config{})

// title is sid's title: the title service's for a session it has attached,
// else the title fold's stored row at head, so a rename shows while the session
// is live and after it closes. A session no host has opened yet, as an imported
// one, has no such row: its title is its log's. A session the service does not follow, an empty
// log, or a session gone from the store (deleted since it was listed) has no
// title and no error; any other failure to read it is an error.
func (t *tree) title(ctx context.Context, sid session.ID, head event.Seq) (string, error) {
	if ts, ok := title.Key.Lookup(t.ctx); ok && ts != nil {
		v, err := ts.Get(ctx, sid)
		if err == nil {
			return v.Text, nil
		}
		if !herr.Has(err, title.CodeUnavailable) {
			return "", err
		}
	}
	st, ok := session.StoreKey.Lookup(t.ctx)
	if !ok || st == nil || head == 0 {
		return "", nil
	}
	r, err := st.OpenRead(ctx, string(sid))
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close(ctx) }()
	cps, err := r.Checkpoints(ctx)
	if err != nil {
		return "", err
	}
	v, at := sviews.StoredState(titleFold, r.Header(), cps, head)
	if at.State != sviews.Pending {
		return v.Text, nil
	}
	return t.titleInLog(ctx, r, sid, head)
}

// titleInLog is the text of the newest session/title among the first head records
// of r, sid's log, "" for none. The list asks every Interval, so the log is read
// once for each head.
func (t *tree) titleInLog(ctx context.Context, r store.Reader, sid session.ID, head event.Seq) (string, error) {
	t.mu.Lock()
	known, ok := t.logged[sid]
	t.mu.Unlock()
	if ok && known.head == head {
		return known.text, nil
	}
	const page = 256
	text := ""
	for end := head; end > 0 && text == ""; {
		from := end - min(end, page)
		recs, err := r.Read(ctx, from, int(end-from), store.ReadOptions{})
		if err != nil {
			return "", err
		}
		for _, rec := range slices.Backward(recs) {
			if rec.Type != title.TitleType.Name() {
				continue
			}
			p, err := title.TitleType.Decode(rec)
			if err != nil {
				return "", err
			}
			text = p.Title
			break
		}
		end = from
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.logged == nil {
		t.logged = map[session.ID]loggedTitle{}
	}
	t.logged[sid] = loggedTitle{head, text}
	return text, nil
}
