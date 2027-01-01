package inspect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	folds "github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory"
)

// The event reader (DH-D-XINSPECT-3, C223): a session's log, every event once and
// unshaped, a bounded page at a time.
const (
	LogName = "x.inspect.log"

	RouteLog   = "session.log"
	RouteEvent = "session.log.event"
	// RouteStats is x/stats' page, which the log page links to while it exists.
	RouteStats = "session.stats"

	DefaultLogPageSize = 200
	previewRunes       = 160
	logOrder           = 70
)

// LogConfig is x.inspect.log's configuration.
type LogConfig struct {
	// LogPageSize (200) is the most events one page of the log shows.
	LogPageSize int `json:"logPageSize,omitempty"`
}

// LogPath is the log page of session sid, and StatsPath its statistics page.
func LogPath(sid session.ID) string   { return "/sessions/" + url.PathEscape(string(sid)) + "/log" }
func StatsPath(sid session.ID) string { return "/sessions/" + url.PathEscape(string(sid)) + "/stats" }

// Source is what the session pages read: the tree's session store through one query
// service, and the mask of released secrets. Query is false while no store runs.
type Source struct {
	Query func() (*query.Service, store.Store, bool)
	Mask  func(string) string
}

// NewSource reads the store and the secret store of ctx at each call, so a page
// answers again once a store that was replaced is back.
func NewSource(ctx *cordis.Context) Source {
	var (
		mu sync.Mutex
		st store.Store
		q  *query.Service
	)
	return Source{
		Query: func() (*query.Service, store.Store, bool) {
			now, ok := session.StoreKey.Lookup(ctx)
			if !ok || now == nil {
				return nil, nil, false
			}
			mu.Lock()
			defer mu.Unlock()
			if q == nil || st != now {
				st, q = now, query.New(now)
			}
			return q, st, true
		},
		Mask: func(s string) string {
			if sec, ok := secret.Key.Lookup(ctx); ok && sec != nil {
				return sec.MaskString(s)
			}
			return s
		},
	}
}

// Unavailable is the answer while no session store runs, and Failed the answer to a
// read that failed: 404 for a session the store does not hold, else 500, whose error
// goes to log alone.
func Unavailable() web.Response {
	return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the session store is not running", RetryAfter: 1}
}

func Failed(rq *web.Request, log func(string, ...any), err error) web.Response {
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
		return &web.Problem{Status: http.StatusNotFound, Detail: "no such session or event"}
	}
	if log != nil {
		log("x/inspect: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

// FoldAt is how one projection stands at the log's head.
type FoldAt struct {
	Key     string    `json:"key"`
	State   string    `json:"state"`
	AsOfSeq event.Seq `json:"asOfSeq"`
}

// Event is one row of the log page.
type Event struct {
	Seq        event.Seq `json:"seq"`
	Time       int64     `json:"time"`
	Type       string    `json:"type"`
	Class      string    `json:"class"`
	ReplacedBy event.Seq `json:"replacedBy,omitempty"`
	Turn       int       `json:"turn,omitempty"`
	Step       int       `json:"step,omitempty"`
	Preview    string    `json:"preview,omitempty"`

	Group      bool   `json:"-"` // the first row shown of its turn and step
	Focus      bool   `json:"-"`
	Href       string `json:"-"`
	Trajectory string `json:"-"`
}

// Detail is one event whole, its strings masked. Cold is there when asked for.
type Detail struct {
	Event
	Version int             `json:"version"`
	Cites   []event.Seq     `json:"cites,omitempty"`
	Call    string          `json:"call,omitempty"`
	Payload json.RawMessage `json:"payload"`
	Cold    json.RawMessage `json:"cold,omitempty"`

	ColdHref string `json:"-"`
}

// Text is a raw part laid out for reading.
func (Detail) Text(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Indent(&b, raw, "", "  ") != nil {
		return string(raw)
	}
	return b.String()
}

// LogPage is one page of a session's log: the matching events from From on. Next is
// the position the following page starts at; More says it holds events already.
type LogPage struct {
	Session session.ID `json:"session"`
	From    event.Seq  `json:"from"`
	Next    event.Seq  `json:"next"`
	Head    event.Seq  `json:"head"`
	More    bool       `json:"more"`
	Events  []Event    `json:"events"`
	Folds   []FoldAt   `json:"folds,omitempty"`

	// Pending is a session whose event index is still being built.
	Pending        bool     `json:"pending,omitempty"`
	Type, Class    string   `json:"-"`
	Types, Classes []string `json:"-"`
	Path           string   `json:"-"`
	Retry          string   `json:"-"` // this page as it was asked for
	Earlier, Newer string   `json:"-"`
	Stats, Traject string   `json:"-"`
}

type place struct{ turn, step int }

// places are the turn and step of every event of an index: zero outside one.
func places(x folds.EventIndex, turns folds.TurnIndex) map[event.Seq]place {
	out := make(map[event.Seq]place, len(x.Events))
	var at place
	n := 0
	for _, e := range x.Events {
		switch e.Type {
		case event.TurnStartType.Name():
			if at = (place{}); n < len(turns.Turns) {
				at.turn = turns.Turns[n].Turn
			}
			n++
		case event.StepStartType.Name():
			at.step++
		}
		out[e.Seq] = at
		if e.Type == event.TurnEndType.Name() {
			at = place{}
		}
	}
	return out
}

func cut(s string) string {
	if utf8.RuneCountInString(s) <= previewRunes {
		return s
	}
	return string([]rune(s)[:previewRunes-1]) + "…"
}

// reader reads the log of one source.
type reader struct {
	src      Source
	size     int
	standing func(context.Context, session.ID) ([]FoldAt, error)
	log      func(string, ...any)
}

type logQuery struct {
	from, seq  event.Seq
	jump       bool
	typ, class string
	wantsFolds bool
}

func (r reader) event(sid session.ID, e folds.EventEntry, rec store.Record, at place, m mask.Masker) Event {
	return Event{Seq: e.Seq, Time: rec.Time, Type: e.Type, Class: e.Class, ReplacedBy: e.ReplacedBy, Turn: at.turn, Step: at.step,
		Preview: cut(m.JSON(rec.Payload)), Href: LogPath(sid) + "/" + strconv.FormatInt(int64(e.Seq), 10),
		Trajectory: trajectory.Path(sid) + "?at=" + strconv.FormatInt(int64(e.Seq), 10)}
}

// page is the page of q. The filter is over the event index, so a page is full
// whatever part of the log matches.
func (r reader) page(ctx context.Context, sid session.ID, q logQuery) (LogPage, error) {
	qs, st, ok := r.src.Query()
	if !ok {
		return LogPage{}, errNoStore
	}
	p := LogPage{Session: sid, From: q.from, Type: q.typ, Class: q.class, Path: LogPath(sid), Events: []Event{},
		Classes: []string{folds.ClassCurrent, folds.ClassShadowed, folds.ClassLogOnly}, Traject: trajectory.Path(sid)}
	link := func(at string, seq event.Seq) string {
		v := url.Values{at: {strconv.FormatInt(int64(seq), 10)}}
		if q.typ != "" {
			v.Set("type", q.typ)
		}
		if q.class != "" {
			v.Set("class", q.class)
		}
		return p.Path + "?" + v.Encode()
	}
	o, err := qs.Observe(ctx, sid, query.Window{Limit: 1})
	if errors.Is(err, folds.ErrBehind) {
		p.Pending, p.Retry = true, link("from", q.from)
		if q.jump {
			p.Retry = link("seq", q.seq)
		}
		return p, nil
	}
	if err != nil {
		return p, err
	}
	p.Head, p.Next = o.Head, max(q.from, o.Head)
	types := map[string]bool{}
	var match []folds.EventEntry
	first := -1
	for _, e := range o.Views.Index.Events {
		types[e.Type] = true
		if q.typ != "" && e.Type != q.typ || q.class != "" && e.Class != q.class {
			continue
		}
		if first < 0 && e.Seq >= q.from {
			first = len(match)
		}
		match = append(match, e)
	}
	p.Types = slices.Sorted(maps.Keys(types))
	if first < 0 {
		first = len(match)
	}
	shown := match[first:min(len(match), first+r.size)]
	if end := first + len(shown); end < len(match) {
		p.More, p.Next = true, match[end].Seq
	}
	if first > 0 {
		p.Earlier = link("from", match[max(0, first-r.size)].Seq)
	}
	p.Newer = link("from", p.Next)
	if len(shown) > 0 {
		rd, err := st.OpenRead(ctx, string(sid))
		if err != nil {
			return p, err
		}
		defer func() { _ = rd.Close(ctx) }()
		seqs := make([]event.Seq, len(shown))
		for i, e := range shown {
			seqs[i] = e.Seq
		}
		recs, err := rd.ReadSeqs(ctx, seqs, store.ReadOptions{})
		if err != nil {
			return p, err
		}
		if len(recs) != len(shown) {
			return p, fmt.Errorf("the log of %s holds %d of %d events of its index", sid, len(recs), len(shown))
		}
		at, m := places(o.Views.Index, o.Views.Turns), mask.New(r.src.Mask)
		for i, e := range shown {
			ev := r.event(sid, e, recs[i], at[e.Seq], m)
			ev.Group = i == 0 || at[e.Seq] != at[shown[i-1].Seq]
			ev.Focus = q.jump && e.Seq == q.seq
			p.Events = append(p.Events, ev)
		}
	}
	if r.standing != nil && q.wantsFolds {
		if p.Folds, err = r.standing(ctx, sid); err != nil {
			return p, err
		}
	}
	return p, nil
}

var errNoStore = errors.New("inspect: the session store is not running")

// detail is event seq whole.
func (r reader) detail(ctx context.Context, sid session.ID, seq event.Seq, cold bool) (Detail, error) {
	qs, st, ok := r.src.Query()
	if !ok {
		return Detail{}, errNoStore
	}
	x, err := qs.Index(ctx, sid)
	if err != nil {
		return Detail{}, err
	}
	e, ok := x.Entry(seq)
	if !ok {
		return Detail{}, store.Errorf(store.CodeNotFound, "session %s has no event %d", sid, seq)
	}
	rd, err := st.OpenRead(ctx, string(sid))
	if err != nil {
		return Detail{}, err
	}
	defer func() { _ = rd.Close(ctx) }()
	recs, err := rd.ReadSeqs(ctx, []event.Seq{seq}, store.ReadOptions{WithAux: cold})
	if err != nil {
		return Detail{}, err
	}
	if len(recs) != 1 {
		return Detail{}, store.Errorf(store.CodeNotFound, "session %s has no event %d", sid, seq)
	}
	m := mask.New(r.src.Mask)
	d := Detail{Event: r.event(sid, e, recs[0], place{}, m), Version: recs[0].Version, Cites: e.Cites, Call: e.Call, Payload: rawOf(recs[0].Payload, m)}
	if cold && recs[0].Cold != "" {
		d.Cold = rawOf(recs[0].Cold, m)
	}
	if !cold {
		d.ColdHref = d.Href + "?cold=1"
	}
	return d, nil
}

func rawOf(s string, m mask.Masker) json.RawMessage {
	out := m.JSON(s)
	if !json.Valid([]byte(out)) {
		b, _ := json.Marshal(out)
		return b
	}
	return json.RawMessage(out)
}

func seqOf(s string) (event.Seq, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return event.Seq(max(n, 0)), err == nil && n >= 0
}

func (r reader) fail(rq *web.Request, err error) web.Response {
	if errors.Is(err, errNoStore) {
		return Unavailable()
	}
	return Failed(rq, r.log, err)
}

// LogRoutes are the owner-only routes of the event reader over src, pages of at most
// size events: session.log, filtered by ?type= and ?class=, from ?from= or at the
// event ?seq=, and session.log.event, one event whole, with its cold part by ?cold=1.
// standing reads how the projections stand; nil draws no panel of them.
func LogRoutes(src Source, size int, standing func(context.Context, session.ID) ([]FoldAt, error), log func(string, ...any), stats func() bool) []web.Route {
	if size <= 0 {
		size = DefaultLogPageSize
	}
	r := reader{src: src, size: size, standing: standing, log: log}
	bad := func(what string) web.Response {
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: what}
	}
	return []web.Route{
		page(web.Route{Name: "session.log", Pattern: "/sessions/{sid}/log", Kind: web.Page, Access: access.Owner(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
			sid, u := session.ID(rq.Session("sid")), rq.URL()
			v := u.Query()
			q := logQuery{typ: v.Get("type"), class: v.Get("class"), wantsFolds: true}
			var ok bool
			if s := v.Get("from"); s != "" {
				if q.from, ok = seqOf(s); !ok {
					return bad("from is an event position")
				}
			}
			if s := v.Get("seq"); s != "" {
				if q.seq, ok = seqOf(s); !ok {
					return bad("seq is an event position")
				}
				q.from, q.jump = q.seq, true
			}
			if q.class != "" && !slices.Contains([]string{folds.ClassCurrent, folds.ClassShadowed, folds.ClassLogOnly}, q.class) {
				return bad("no such class")
			}
			p, err := r.page(rq.Context(), sid, q)
			if err != nil {
				return r.fail(rq, err)
			}
			if wantsJSON(rq) {
				return answer(p)
			}
			// The rows' follower takes rows alone: given this page it would be gone.
			if p.Pending && rq.Header("HX-Target") == "log-follow" {
				return web.NoContent()
			}
			if stats != nil && stats() {
				p.Stats = StatsPath(sid)
			}
			return web.PageView(logView, p, SessionPage(rq, msg.InspectLog, sid, p.Head))
		}}),
		page(web.Route{Name: "session.log.event", Pattern: "/sessions/{sid}/log/{seq}", Kind: web.Fragment, Access: access.Owner(access.Session("sid"), access.Opaque("seq")), Handle: func(rq *web.Request) web.Response {
			seq, ok := seqOf(rq.Param("seq"))
			if !ok {
				return bad("seq is an event position")
			}
			u := rq.URL()
			d, err := r.detail(rq.Context(), session.ID(rq.Session("sid")), seq, u.Query().Get("cold") == "1")
			switch {
			case errors.Is(err, folds.ErrBehind):
				return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the session's event index is being built", RetryAfter: 1}
			case err != nil:
				return r.fail(rq, err)
			case wantsJSON(rq):
				return answer(d)
			}
			return web.View(detailView, d)
		}}),
	}
}

// SessionPage is the page of a session titled key, whose stream goes on from head:
// replayed from the log's start, its frames have no target here.
func SessionPage(rq *web.Request, key msg.Key, sid session.ID, head event.Seq) ui.Page {
	p := title(rq, key)
	p.Session, p.Cursor = string(sid), uint64(head)
	return p
}

// HeaderLink is a link in the session header to one of the owner's session pages,
// drawn for those route admits.
func HeaderLink(ctx *cordis.Context, name, route string, order int, key msg.Key, path func(session.ID) string) shell.Contribution {
	return shell.Permitted(ctx, route, shell.Contribution{Region: shell.RegionHeader, ID: name, Order: order,
		Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			return linkView.HTML(rq, headerLink{Route: route, Href: path(session.ID(sc.Session)), Text: string(key)})
		}})
}

// LogComponent is x.inspect.log: the event reader over the tree's session store, and
// where a shell is, its link in the session header.
var LogComponent = cordis.Define(LogName, func(ctx *cordis.Context, cfg LogConfig) error {
	if cfg.LogPageSize < 0 || cfg.LogPageSize > query.MaxWindow {
		return fmt.Errorf("%s: logPageSize must be from 1 to %d", LogName, query.MaxWindow)
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := ctx.Inject([]string{shell.Key.Name()}, func(ctx *cordis.Context) error {
		sh, err := shell.Key.Get(ctx)
		if err != nil {
			return err
		}
		return sh.Contribute(ctx, HeaderLink(ctx, LogName, RouteLog, logOrder, msg.InspectLog, LogPath))
	}); err != nil {
		return err
	}
	standing := func(rc context.Context, sid session.ID) ([]FoldAt, error) { return foldsAt(ctx, rc, sid) }
	_, err = routes.Handle(ctx, LogRoutes(NewSource(ctx), cfg.LogPageSize, standing, ctx.Logger().Errorf,
		func() bool { return hasRoute(routes, "/sessions/{sid}/stats") })...)
	return err
}, cordis.WithInject(web.Key.Name()))

// foldsAt is how each registered projection stands for session sid, as stored.
func foldsAt(ctx *cordis.Context, rc context.Context, sid session.ID) ([]FoldAt, error) {
	reg, ok := folds.Key.Lookup(ctx)
	svc, held := session.Key.Lookup(ctx)
	if !ok || !held || reg == nil || svc == nil {
		return nil, nil
	}
	s, done, err := svc.OpenRead(rc, sid)
	if err != nil {
		return nil, err
	}
	defer done()
	snap, err := reg.Snapshot(rc, s, nil, folds.Stored)
	if err != nil {
		return nil, err
	}
	var out []FoldAt
	for _, k := range snap.Keys() {
		v, _ := snap.Value(k)
		out = append(out, FoldAt{Key: k, State: v.State.String(), AsOfSeq: v.AsOfSeq})
	}
	return out, nil
}
