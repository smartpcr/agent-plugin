package trajectory

import (
	"context"
	"errors"
	"html/template"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat/fileactions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory/values"
)

// Name is the component's catalogue name.
const Name = "ui.trajectory"

// HeaderOrder places the trajectory link in the session header.
const HeaderOrder = 60

// The route names.
const (
	RouteOpen     = "trajectory.open"
	RouteRows     = "trajectory.rows"
	RouteRecord   = "trajectory.record"
	RouteOverview = "trajectory.overview"
)

// InspectorPageBytes is the most of a record's text one inspector page shows;
// ExcerptRunes the most a row shows.
var (
	InspectorPageBytes = 256 << 10
	ExcerptRunes       = 240
)

// Path is the trajectory page of session sid.
func Path(sid session.ID) string { return "/sessions/" + url.PathEscape(string(sid)) + "/trajectory" }

// RecordLink is the page opened at record id, scrolled to it.
func RecordLink(sid session.ID, r Record) string {
	return Path(sid) + "?record=" + url.QueryEscape(r.ID) + "#" + r.Anchor()
}

// MessageLink is the page opened at the agent messages that event seq (an
// inbox splice) brought into sid's conversation.
func MessageLink(sid session.ID, seq event.Seq) string {
	return RecordLink(sid, Record{ID: KindUser + ":" + strconv.FormatInt(int64(seq), 10), Seq: seq})
}

func inspectPath(sid session.ID, id string) string {
	return Path(sid) + "/records/" + url.PathEscape(id)
}

type row struct {
	Record
	Link, Inspect string
	Focus         bool
	// Files is the gallery partial of the record's Attached files.
	Files template.HTML
}

// chunk is a run of rows with the controls that page around it: Earlier
// loads the window before it in place of its own link, Newer the one after.
type chunk struct {
	Rows []row
	// Live are the open step's rows at the head, drawn inside the follower
	// that replaces itself (and them) with each read.
	Live         []row
	Earlier      string
	Newer        string
	Follow       bool
	Hits         int
	Search, More bool
	SearchMore   string
	Empty        bool
	// Cut is a window holding part of a step longer than Bound events.
	Cut   bool
	Bound int
}

type pageData struct {
	Session  session.ID
	Overview string
	Rows, Q  string
	Kind     string
	Kinds    []string
	Chunk    chunk
}

type inspector struct {
	Record
	From, To, Total int
	Text            string
	Earlier, Later  string
	Back            string
	// Value is the address of the typed value of a record that can have one. Typed
	// says this is that value, and Absent why there is none.
	Value  string
	Typed  bool
	Absent msg.Key
}

var (
	kindKeys = map[string]msg.Key{KindUser: msg.WorkTrajKindUser, KindAssistant: msg.WorkTrajKindAssistant, KindTool: msg.WorkTrajKindTool,
		KindSystem: msg.WorkTrajKindSystem, KindContext: msg.WorkTrajKindContext, KindCompaction: msg.WorkTrajKindCompaction}
	stateKeys = map[string]msg.Key{StateRunning: msg.WorkTrajRunning, StateDone: msg.WorkTrajDone,
		StateFailed: msg.WorkTrajFailed, StateInterrupted: msg.WorkTrajInterrupted}
	absentKeys = map[values.Availability]msg.Key{values.Evicted: msg.WorkTrajValueEvicted,
		values.NotLive: msg.WorkTrajValueNotLive, values.TooLarge: msg.WorkTrajValueTooLarge}
)

func excerpt(s string) string {
	if utf8.RuneCountInString(s) <= ExcerptRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == ExcerptRunes {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

const rowTpl = `{{define "work/trajectory/row"}}<li class="traj-rec" id="{{.Anchor}}" data-record="{{.ID}}" data-kind="{{.Kind}}" data-state="{{.State}}"{{if .Focus}} aria-current="true"{{end}}>` +
	`<a class="traj-pos" href="{{.Link}}">{{t "work.trajectory.step" .Turn .Step}}</a> ` +
	`<span class="traj-kind">{{t (kind .Kind)}}</span>{{if .Title}} <span class="traj-title">{{.Title}}</span>{{end}} ` +
	`<span class="traj-state">{{t (state .State)}}</span>` +
	`{{if .HasDur}} <span class="traj-dur">{{t "work.trajectory.duration" .Dur}}</span>{{end}}` +
	`{{if .Usage}} <span class="traj-usage">{{t "work.trajectory.tokens" .Usage.Total}}</span>{{end}}` +
	`{{if .Failed}} <span class="traj-attempts">{{t "work.trajectory.failed-attempts" .Failed}}</span>{{end}}` +
	`{{if .Text}}<p class="traj-excerpt">{{excerpt .Text}}</p>{{end}}{{.Files}}` +
	`<a class="traj-inspect" href="{{.Inspect}}" hx-get="{{.Inspect}}" hx-target="#traj-open" hx-swap="innerHTML">{{t "work.trajectory.inspect"}}</a></li>{{end}}`

const chunkTpl = `{{define "work/trajectory/chunk"}}` +
	`{{if .Earlier}}<a class="traj-earlier" href="{{.Earlier}}" hx-get="{{.Earlier}}" hx-target="this" hx-swap="outerHTML">{{t "work.trajectory.earlier"}}</a>{{end}}` +
	`{{if .Search}}<p class="traj-hits" role="status">{{t "work.trajectory.hits" .Hits}}</p>{{end}}` +
	`{{if .Cut}}<p class="traj-cut" role="note">{{t "work.trajectory.cut" .Bound}}</p>{{end}}` +
	`{{if .Rows}}<ol class="traj-list">{{range .Rows}}{{template "work/trajectory/row" .}}{{end}}</ol>{{else if .Empty}}<p class="traj-empty">{{t "work.trajectory.empty"}}</p>{{end}}` +
	`{{if .More}}<a class="traj-search-more" href="{{.SearchMore}}" hx-get="{{.SearchMore}}" hx-target="this" hx-swap="outerHTML">{{t "work.trajectory.search-more"}}</a>{{end}}` +
	`{{if .Newer}}<div id="traj-more" class="traj-more" hx-get="{{.Newer}}" hx-target="this" hx-swap="outerHTML" hx-sync="this:drop"` +
	` hx-trigger="{{if .Follow}}every 5s{{else}}click{{end}}">` +
	`{{if .Live}}<ol class="traj-list traj-live" aria-live="polite">{{range .Live}}{{template "work/trajectory/row" .}}{{end}}</ol>{{end}}` +
	`<a href="{{.Newer}}">{{t "work.trajectory.newer"}}</a></div>{{end}}{{end}}`

var (
	set = template.Must(kit.Template("work/trajectory").Funcs(template.FuncMap{
		"kind":    func(k string) msg.Key { return kindKeys[k] },
		"state":   func(s string) msg.Key { return stateKeys[s] },
		"excerpt": excerpt,
		"lane":    lane,
	}).Parse(rowTpl + chunkTpl + overviewTpl +
		`{{define "work/trajectory/page"}}<section class="traj" id="traj" data-session="{{.Session}}" aria-label="{{t "work.trajectory.title"}}">` +
		`<h2 class="traj-heading">{{t "work.trajectory.title"}}</h2>` +
		`{{template "work/trajectory/overview-pending" .Overview}}` +
		`<form class="traj-search" role="search" method="get" action="{{.Rows}}" hx-get="{{.Rows}}" hx-target="#traj-rows" hx-swap="innerHTML">` +
		`<input type="search" name="q" value="{{.Q}}" aria-label="{{t "work.trajectory.query"}}" placeholder="{{t "work.trajectory.query"}}"> ` +
		`<select name="kind" aria-label="{{t "work.trajectory.kind"}}"><option value="">{{t "work.trajectory.kind.all"}}</option>` +
		`{{range .Kinds}}<option value="{{.}}"{{if eq . $.Kind}} selected{{end}}>{{t (kind .)}}</option>{{end}}</select> ` +
		`<button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "work.trajectory.search"}}</span></button></form>` +
		`<div id="traj-rows" class="traj-rows">{{template "work/trajectory/chunk" .Chunk}}</div>` +
		`<aside id="traj-open" class="traj-open" aria-live="polite"></aside></section>` +
		// The session stream draws the transcript (rows, live tail, cursor) into
		// any session page; this page shows none of it but holds their targets,
		// so a frame lands out of sight rather than failing for want of one.
		`<div class="traj-stream" hidden><section id="transcript"></section><div id="transcript-live"></div><div id="stream-cursor"></div></div>{{end}}` +
		`{{define "work/trajectory/inspector"}}<article class="traj-inspector" data-record="{{.ID}}">` +
		`<h3><span class="traj-kind">{{t (kind .Kind)}}</span>{{if .Title}} <span class="traj-title">{{.Title}}</span>{{end}}{{if .Typed}} {{t "work.trajectory.value"}}{{end}}</h3>` +
		`{{with .Value}}<a class="traj-value" href="{{.}}" hx-get="{{.}}" hx-target="#traj-open" hx-swap="innerHTML">{{t "work.trajectory.value.show"}}</a>{{end}}` +
		`{{if .Typed}}<a class="traj-back" href="{{.Back}}" hx-get="{{.Back}}" hx-target="#traj-open" hx-swap="innerHTML">{{t "work.trajectory.inspect"}}</a>{{end}}` +
		`{{if .Absent}}<p class="traj-absent" role="status">{{t .Absent}}</p>{{else}}` +
		`<p class="traj-range">{{t "work.trajectory.range" .From .To .Total}}</p>` +
		`{{if .Earlier}}<a class="traj-page-earlier" href="{{.Earlier}}" hx-get="{{.Earlier}}" hx-target="#traj-open" hx-swap="innerHTML">{{t "work.trajectory.page-earlier"}}</a>{{end}}` +
		`<pre class="traj-body">{{.Text}}</pre>` +
		`{{if .Later}}<a class="traj-page-later" href="{{.Later}}" hx-get="{{.Later}}" hx-target="#traj-open" hx-swap="innerHTML">{{t "work.trajectory.page-later"}}</a>{{end}}{{end}}` +
		`</article>{{end}}` +
		`{{define "work/trajectory/link"}}<a class="traj-link" href="{{.}}" data-route="trajectory.open">{{t "work.trajectory.title"}}</a>{{end}}`))
	pageView      = ui.Register[pageData]("work/trajectory/page", set)
	chunkView     = ui.Register[chunk]("work/trajectory/chunk", set)
	inspectorView = ui.Register[inspector]("work/trajectory/inspector", set)
	overviewView  = ui.Register[overviewData]("work/trajectory/overview", set)
	linkView      = ui.Register[string]("work/trajectory/link", set)
)

// galleried are the record kinds whose files the gallery partial draws
// (DH-D-UICHAT-9): user messages, assistant output and tool results.
var galleried = map[string]bool{KindUser: true, KindAssistant: true, KindTool: true}

func rows(env ui.Req, sid session.ID, recs []Record, focus string) ([]row, error) {
	out := make([]row, len(recs))
	for i, r := range recs {
		out[i] = row{Record: r, Link: RecordLink(sid, r), Inspect: inspectPath(sid, r.ID), Focus: r.ID == focus}
		// Every address is the session.attachment byte route of sid, which
		// answers only a ref the session holds.
		files := slices.Clone(r.Attached)
		for j := range files {
			files[j].Session = string(sid)
		}
		g, err := fileactions.Gallery(env, r.Anchor()+"-files", files)
		if err != nil {
			return nil, err
		}
		out[i].Files = g.HTML()
	}
	return out, nil
}

func (w Window) chunk(env ui.Req, sid session.ID, focus string, earlier, newer bool) (chunk, error) {
	rs, err := rows(env, sid, w.Records, focus)
	if err != nil {
		return chunk{}, err
	}
	c := chunk{Rows: rs, Empty: earlier && newer && len(w.Records) == 0, Cut: w.Cut, Bound: MaxStepEvents}
	if earlier && w.Earlier {
		c.Earlier = Path(sid) + "/rows?before=" + strconv.FormatInt(int64(w.From), 10)
	}
	if newer {
		c.Rows, c.Live = c.Rows[:w.Open], c.Rows[w.Open:]
		c.Newer, c.Follow = Path(sid)+"/rows?after="+strconv.FormatInt(int64(w.Next), 10), !w.More
	}
	return c, nil
}

func (f Found) chunk(env ui.Req, sid session.ID, q, kind string) (chunk, error) {
	rs, err := rows(env, sid, f.Hits, "")
	if err != nil {
		return chunk{}, err
	}
	c := chunk{Rows: rs, Hits: len(f.Hits), Search: true, More: f.Stopped, Cut: f.Cut, Bound: MaxStepEvents}
	if f.Stopped {
		v := url.Values{"before": {strconv.FormatInt(int64(f.Before), 10)}, "q": {q}, "kind": {kind}}
		c.SearchMore = Path(sid) + "/rows?" + v.Encode()
	}
	return c, nil
}

func seqParam(v url.Values, name string) (event.Seq, bool, *web.Problem) {
	s := v.Get(name)
	if s == "" {
		return 0, false, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, false, &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: name + " is an event position"}
	}
	return event.Seq(n), true, nil
}

func kindParam(v url.Values) (string, *web.Problem) {
	k := v.Get("kind")
	if _, ok := kindKeys[k]; k != "" && !ok {
		return "", &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "no such record kind"}
	}
	return k, nil
}

func fail(rq *web.Request, log func(string, ...any), err error) web.Response {
	switch {
	case errors.Is(err, ErrUnavailable):
		return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the session store is not running", RetryAfter: 1}
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrDeleted):
		return &web.Problem{Status: http.StatusNotFound, Detail: "no such session"}
	}
	if log != nil {
		log("ui/work/trajectory: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

// Routes are trajectory.open (the page: the tail, or the window that holds
// ?record=, ?turn= or ?at=), trajectory.rows (the window ?before= or ?after=
// a position, or the records that match ?q= and ?kind=, newest first) and
// trajectory.record (one record's text, or with ?part=value the typed value its
// call returned, a page from byte ?from=) and trajectory.overview, each under
// the session's access rule: whoever may read the session may read its
// trajectory.
func Routes(r Reader, log func(string, ...any)) []web.Route {
	rule := access.On(access.Session("sid"))
	return []web.Route{
		{Name: RouteOpen, Method: http.MethodGet, Pattern: "/sessions/{sid}/trajectory", Kind: web.Page, Access: rule,
			Handle: func(rq *web.Request) web.Response {
				sid, u := session.ID(rq.Session("sid")), rq.URL()
				v := u.Query()
				kind, bad := kindParam(v)
				if bad != nil {
					return bad
				}
				focus := v.Get("record")
				at, hasAt, bad := seqParam(v, "at")
				if bad != nil {
					return bad
				}
				if s, ok := SeqOf(focus); focus != "" {
					if !ok {
						return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "record is <kind>:<position>"}
					}
					at, hasAt = s, true
				} else if t := v.Get("turn"); t != "" {
					n, err := strconv.Atoi(t)
					if err != nil || n < 0 {
						return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "turn is a number"}
					}
					s, found, err := r.TurnStart(rq.Context(), sid, n)
					if err != nil {
						return fail(rq, log, err)
					}
					if !found {
						return &web.Problem{Status: http.StatusNotFound, Detail: "no such turn"}
					}
					at, hasAt = s, true
				}
				head, err := r.head(rq.Context(), sid)
				if err != nil {
					return fail(rq, log, err)
				}
				var w Window
				if hasAt {
					w, err = r.At(rq.Context(), sid, at)
				} else {
					w, err = r.Tail(rq.Context(), sid)
				}
				if err != nil {
					return fail(rq, log, err)
				}
				ch, err := w.chunk(rq.Env(), sid, focus, true, true)
				if err != nil {
					return fail(rq, log, err)
				}
				d := pageData{Session: sid, Overview: overviewPath(sid), Rows: Path(sid) + "/rows", Q: v.Get("q"), Kind: kind, Kinds: Kinds, Chunk: ch}
				// The page's stream goes on from the head it was drawn at: replayed
				// from the log's start, its transcript frames have no target here.
				return web.PageView(pageView, d, ui.Page{Title: rq.Env().T(msg.WorkTrajTitle), Session: string(sid), Cursor: uint64(head.Head)})
			}},
		{Name: RouteRows, Method: http.MethodGet, Pattern: "/sessions/{sid}/trajectory/rows", Kind: web.Fragment, Access: rule,
			Handle: func(rq *web.Request) web.Response {
				sid, u := session.ID(rq.Session("sid")), rq.URL()
				v := u.Query()
				kind, bad := kindParam(v)
				if bad != nil {
					return bad
				}
				before, hasBefore, bad := seqParam(v, "before")
				if bad != nil {
					return bad
				}
				after, hasAfter, bad := seqParam(v, "after")
				if bad != nil {
					return bad
				}
				if q := v.Get("q"); q != "" || kind != "" {
					f, err := r.Search(rq.Context(), sid, before, q, kind)
					if err != nil {
						return fail(rq, log, err)
					}
					c, err := f.chunk(rq.Env(), sid, q, kind)
					if err != nil {
						return fail(rq, log, err)
					}
					return web.View(chunkView, c)
				}
				var (
					w   Window
					err error
				)
				switch {
				case hasAfter:
					w, err = r.After(rq.Context(), sid, after)
				case hasBefore:
					w, err = r.Before(rq.Context(), sid, before)
				default:
					w, err = r.Tail(rq.Context(), sid)
				}
				if err != nil {
					return fail(rq, log, err)
				}
				c, err := w.chunk(rq.Env(), sid, "", !hasAfter, !hasBefore)
				if err != nil {
					return fail(rq, log, err)
				}
				return web.View(chunkView, c)
			}},
		{Name: RouteRecord, Method: http.MethodGet, Pattern: "/sessions/{sid}/trajectory/records/{rid}", Kind: web.Fragment,
			Access: access.On(access.Session("sid"), access.Opaque("rid")),
			Handle: func(rq *web.Request) web.Response {
				sid, id, u := session.ID(rq.Session("sid")), rq.Param("rid"), rq.URL()
				from := 0
				if s := u.Query().Get("from"); s != "" {
					n, err := strconv.Atoi(s)
					if err != nil || n < 0 {
						return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "from is a byte offset"}
					}
					from = n
				}
				rec, ok, err := r.Find(rq.Context(), sid, id)
				if err != nil {
					return fail(rq, log, err)
				}
				if !ok {
					return &web.Problem{Status: http.StatusNotFound, Detail: "no such record"}
				}
				return r.inspect(rq, sid, rec, from)
			}},
		r.overviewRoute(rule, log),
	}
}

// Inspect is the page of rec's text from byte from (rounded down to a
// character; at or past the end, the empty page at the end), at most
// InspectorPageBytes long, with its neighbours' links.
func Inspect(sid session.ID, rec Record, from int) inspector {
	t := rec.Text
	from = min(from, len(t))
	for from > 0 && from < len(t) && !utf8.RuneStart(t[from]) {
		from--
	}
	to := min(len(t), from+InspectorPageBytes)
	for to > from && to < len(t) && !utf8.RuneStart(t[to]) {
		to--
	}
	if to == from && from < len(t) {
		_, n := utf8.DecodeRuneInString(t[from:])
		to = from + n
	}
	in := inspector{Record: rec, From: from, To: to, Total: len(t), Text: t[from:to]}
	base := inspectPath(sid, rec.ID) + "?from="
	if from > 0 {
		in.Earlier = base + strconv.Itoa(max(0, from-InspectorPageBytes))
	}
	if to < len(t) {
		in.Later = base + strconv.Itoa(to)
	}
	return in
}

// inspect is part ?part= of rec: its text, or the typed value it returned. A call
// that runs, failed or was read without its result has no value to offer.
func (r Reader) inspect(rq *web.Request, sid session.ID, rec Record, from int) web.Response {
	u := rq.URL()
	part := u.Query().Get("part")
	if part != "" && part != "value" {
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "part is value"}
	}
	var st *values.Store
	if r.Values != nil && rec.Kind == KindTool && rec.State == StateDone {
		st, _ = r.Values()
	}
	if part == "" {
		in := Inspect(sid, rec, from)
		if st != nil {
			in.Value = inspectPath(sid, rec.ID) + "?part=value"
		}
		return web.View(inspectorView, in)
	}
	if st == nil {
		return &web.Problem{Status: http.StatusNotFound, Detail: "the record has no typed value"}
	}
	raw, how := st.Get(sid, rec.Last)
	rec.Text = ""
	if how == values.Live {
		rec.Text = compact(mask.New(r.Mask).JSON(string(raw)))
	}
	in := Inspect(sid, rec, from)
	in.Typed, in.Back, in.Absent = true, inspectPath(sid, rec.ID), absentKeys[how]
	for _, l := range []*string{&in.Earlier, &in.Later} {
		if *l != "" {
			*l += "&part=value"
		}
	}
	return web.View(inspectorView, in)
}

// HeaderLink is the session header's link to its trajectory.
func HeaderLink() shell.Contribution {
	return shell.Contribution{Region: shell.RegionHeader, ID: Name, Order: HeaderOrder,
		Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			return linkView.HTML(rq, Path(session.ID(sc.Session)))
		}}
}

// Component is ui.trajectory: the trajectory routes over the tree's session
// store, read through one query service per store, with the secret store's
// released values masked, and the header link on a session page.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	src := &source{ctx: ctx}
	r := Reader{Query: src.query, Mask: src.mask, Values: func() (*values.Store, bool) { return values.Key.Lookup(ctx) }}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := sh.Contribute(ctx, shell.Permitted(ctx, RouteOpen, HeaderLink())); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(r, ctx.Logger().Errorf)...)
	return err
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))

type source struct {
	ctx *cordis.Context

	mu sync.Mutex
	st store.Store
	q  *query.Service
}

func (s *source) query() (*query.Service, bool) {
	st, ok := session.StoreKey.Lookup(s.ctx)
	if !ok || st == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.q == nil || s.st != st {
		s.st, s.q = st, query.New(st)
	}
	return s.q, true
}

func (s *source) mask(text string) string {
	if st, ok := secret.Key.Lookup(s.ctx); ok && st != nil {
		return st.MaskString(text)
	}
	return text
}
