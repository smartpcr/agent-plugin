package board

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory"
)

// Name is the component's catalogue name.
const Name = "ui.team"

// SectionOrder places the board above the jobs in the session panel.
const SectionOrder = 30

// TimelinePage is the most messages one timeline page shows; ScanEvents is
// how much of each member's log, newest first, the timeline reads.
var (
	TimelinePage = 50
	ScanEvents   = 2000
)

// Deps are the services the views read, each looked up when used: a build
// without a subagent runtime draws the session's own board.
type Deps struct {
	Sessions func() (session.Service, bool)
	Board    func() (*team.Board, bool)
	Tree     func() (subagent.Runtime, bool)
	// Mask hides the secret store's released values; nil leaves text alone.
	Mask func(string) string
}

// members is sid's tree, the root first. The session stands alone only when no
// subagent runtime is composed; a runtime that cannot read the tree is an
// error, never a different root to draw or act on.
func (d Deps) members(ctx context.Context, sid session.ID) ([]subagent.Member, error) {
	if d.Tree != nil {
		if rt, ok := d.Tree(); ok && rt != nil {
			ms, err := rt.Tree(ctx, sid)
			if err != nil {
				return nil, fmt.Errorf("reading the tree of %q: %w", sid, err)
			}
			if len(ms) == 0 {
				return nil, fmt.Errorf("the tree of %q is empty", sid)
			}
			return ms, nil
		}
	}
	return []subagent.Member{{Session: sid}}, nil
}

// read calls fn with id's log, held or opened for reading.
func (d Deps) read(ctx context.Context, id session.ID, fn func(session.ReadSession) error) error {
	s, ok := d.Sessions()
	if !ok || s == nil {
		return errors.New("no session service")
	}
	if h, ok := s.Get(id); ok {
		return fn(h)
	}
	r, done, err := s.OpenRead(ctx, id)
	if err != nil {
		return err
	}
	defer done()
	return fn(r)
}

// Section is the Shared tasks section of the page's session: the board of its
// tree's root, the members a task is reassigned to, whether a switch needs
// confirming, and the peer's form token.
type Section struct {
	Board
	Session   session.ID
	Members   []subagent.Member
	Requested bool
	Token     string
	OOB       bool
	// Version is the fingerprint the section was drawn at.
	Version string
	// Flip draws the create form out of band with a poll's live region: the
	// mode changed since the browser drew it, so the form appears or goes.
	Flip bool
}

// Since is the poll cursor: the mode and the fingerprint the live region was
// drawn at.
func (s Section) Since() string {
	if s.On {
		return "on." + s.Version
	}
	return "off." + s.Version
}

// Load is the section of sid's tree.
func (d Deps) Load(ctx context.Context, sid session.ID, token string) (Section, error) {
	ms, err := d.members(ctx, sid)
	if err != nil {
		return Section{}, err
	}
	root := ms[0].Session
	var st team.State
	if err := d.read(ctx, root, func(r session.ReadSession) (err error) { st, err = team.ReadBoard(ctx, r); return }); err != nil {
		return Section{}, err
	}
	return Section{Board: Build(root, st, ms), Session: sid, Members: ms, Requested: st.Requested, Token: token,
		Version: version(st, ms)}, nil
}

// version fingerprints what the section draws: the board's mode and task
// revisions, the request flag and the members. An open section polls with it
// and is redrawn only when it moved, by the owner or any agent of the tree.
func version(st team.State, ms []subagent.Member) string {
	h := fnv.New64a()
	fmt.Fprintf(h, "%v|%v|%+v|%+v", st.On, st.Requested, st.Tasks, ms)
	return strconv.FormatUint(h.Sum64(), 36)
}

// PollEvery is how often an open board asks whether it changed.
const PollEvery = "5s"

func (s Section) base() string { return "/sessions/" + url.PathEscape(string(s.Session)) }

// Mode, Tasks, Task and Messages are the section's route paths.
func (s Section) Mode() string          { return s.base() + "/team-mode" }
func (s Section) Tasks() string         { return s.base() + "/board/tasks" }
func (s Section) Task(id string) string { return s.Tasks() + "/" + url.PathEscape(id) }
func (s Section) Messages() string      { return s.base() + "/team/messages" }
func (s Section) Refresh() string       { return s.base() + "/board" }
func (s Section) DOMID() string         { return "board-" + string(s.Root) }
func (s Section) Ops(c Card) []team.Op  { return ops(c) }
func (s Section) Others(c Card) []subagent.Member {
	return slices.DeleteFunc(slices.Clone(s.Members), func(m subagent.Member) bool { return m.Session == c.Owner })
}

// Pick is the id of c's owner select. A redraw keeps the select the owner
// is choosing in (hx-preserve) while the id is the same, so it names the
// task's revision and the choices: a change to either draws a fresh one.
func (s Section) Pick(c Card) string {
	h := fnv.New64a()
	for _, m := range s.Others(c) {
		fmt.Fprintf(h, "%s\x00%s\x00", m.Session, m.Name)
	}
	return "task-" + c.ID + "-owner-" + strconv.Itoa(c.Revision) + "-" + strconv.FormatUint(h.Sum64(), 36)
}

// ops are the one-click operations of a card; reassign has its own form.
func ops(c Card) []team.Op {
	switch c.Status {
	case team.StatusCompleted:
		return []team.Op{team.OpReopen, team.OpDelete}
	case team.StatusInProgress:
		return []team.Op{team.OpComplete, team.OpRelease, team.OpDelete}
	}
	return []team.Op{team.OpComplete, team.OpDelete}
}

// Entry is one agent-to-agent message: when it reached To's inbox, who sent
// it, its text and the link to it in To's trajectory.
type Entry struct {
	At       time.Time
	Seq      event.Seq
	From, To string
	Text     string
	Link     string
	// recipient is To's session and index the message's place in its splice:
	// the cursor's tie-breaks, so a page may end inside one splice.
	recipient session.ID
	index     int
}

func (e Entry) cursor() string {
	return strconv.FormatInt(e.At.UnixMilli(), 10) + "." + strconv.FormatInt(int64(e.Seq), 10) + "." +
		strconv.Itoa(e.index) + "." + string(e.recipient)
}

// after reports whether e sorts newer than o: time, then seq, then recipient,
// then the later place in one splice.
func (e Entry) after(o Entry) bool {
	if c := e.At.Compare(o.At); c != 0 {
		return c > 0
	}
	if e.Seq != o.Seq {
		return e.Seq > o.Seq
	}
	if e.recipient != o.recipient {
		return e.recipient > o.recipient
	}
	return e.index > o.index
}

// Timeline is one page of the tree's messages, newest first: Unread names a
// member whose log could not be read, Partial one whose older messages lie
// beyond ScanEvents, and Next the cursor of the following page.
type Timeline struct {
	Session  session.ID
	Entries  []Entry
	Unread   []string
	Partial  []string
	Next     string
	Empty    bool
	Messages string
}

func parseCursor(c string) (Entry, bool) {
	p := strings.SplitN(c, ".", 4)
	if len(p) != 4 {
		return Entry{}, false
	}
	ms, err1 := strconv.ParseInt(p[0], 10, 64)
	seq, err2 := strconv.ParseInt(p[1], 10, 64)
	i, err3 := strconv.Atoi(p[2])
	if err1 != nil || err2 != nil || err3 != nil || i < 0 {
		return Entry{}, false
	}
	return Entry{At: time.UnixMilli(ms), Seq: event.Seq(seq), index: i, recipient: session.ID(p[3])}, true
}

// Messages is the page of sid's tree's messages older than before (all when
// nil), read from the last ScanEvents events of each member's log; an error
// when the tree cannot be read.
func (d Deps) Messages(ctx context.Context, sid session.ID, before *Entry) (Timeline, error) {
	tl := Timeline{Session: sid, Messages: Section{Session: sid}.Messages()}
	mask := d.Mask
	if mask == nil {
		mask = func(s string) string { return s }
	}
	ms, err := d.members(ctx, sid)
	if err != nil {
		return Timeline{}, err
	}
	name := func(id string) string {
		if i := slices.IndexFunc(ms, func(m subagent.Member) bool { return string(m.Session) == id }); i >= 0 && ms[i].Name != "" {
			return ms[i].Name
		}
		return id
	}
	var all []Entry
	for _, m := range ms {
		err := d.read(ctx, m.Session, func(r session.ReadSession) error {
			from := max(0, int64(r.Len())-int64(ScanEvents))
			if from > 0 {
				tl.Partial = append(tl.Partial, name(string(m.Session)))
			}
			for at := from; at < int64(r.Len()); {
				evs, err := r.Read(ctx, session.Offset(at), 500)
				if err != nil || len(evs) == 0 {
					return err
				}
				for _, ev := range evs {
					if ev.Type() != agent.SplicedType.Name() {
						continue
					}
					sp, err := agent.SplicedType.As(ev)
					if err != nil {
						continue
					}
					link := trajectory.MessageLink(m.Session, ev.Seq())
					for i, in := range sp.Inserted {
						if in.Source != subagent.SourceAgentMessage {
							continue
						}
						text := strings.TrimPrefix(in.Text, "Message from agent "+in.By+":\n")
						all = append(all, Entry{At: time.UnixMilli(ev.Time()), Seq: ev.Seq(), From: name(in.By), To: name(string(m.Session)),
							recipient: m.Session, index: i, Text: mask(text), Link: link})
					}
				}
				at = int64(evs[len(evs)-1].Seq()) + 1
			}
			return nil
		})
		if err != nil {
			tl.Unread = append(tl.Unread, name(string(m.Session)))
		}
	}
	slices.SortFunc(all, func(a, b Entry) int {
		if a.after(b) {
			return -1
		}
		if b.after(a) {
			return 1
		}
		return cmp.Compare(a.From, b.From)
	})
	if before != nil {
		all = slices.DeleteFunc(all, func(e Entry) bool { return !before.after(e) })
	}
	if len(all) > TimelinePage {
		all = all[:TimelinePage]
		tl.Next = all[len(all)-1].cursor()
	}
	tl.Entries, tl.Empty = all, len(all) == 0
	return tl, nil
}

const section = `{{define "work/board/section"}}<section class="sp-section work-board" id="{{.DOMID}}" aria-label="{{t "work.board.title"}}"` +
	` hx-target="this" hx-swap="outerHTML"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
	`<h3 class="sp-section-title">{{t "work.board.title"}}</h3>{{template "work/board/create" .}}{{template "work/board/live" .}}` +
	`<a class="wb-timeline" href="{{.Messages}}">{{t "work.board.timeline"}}</a></section>{{end}}` +
	// The create form sits outside the polled live region, so a background
	// redraw never clears what the owner is typing.
	`{{define "work/board/create"}}<form class="wb-create" id="{{.DOMID}}-create" hx-post="{{.Tasks}}" hx-target="#{{.DOMID}}" data-route="board.create"` +
	`{{if not .On}} hidden{{end}}{{if .Flip}} hx-swap-oob="true"{{end}}><input type="hidden" name="_token" value="{{.Token}}">` +
	`<input name="subject" required aria-label="{{t "work.board.subject"}}" placeholder="{{t "work.board.subject"}}">` +
	`<input name="description" aria-label="{{t "work.board.description"}}" placeholder="{{t "work.board.description"}}">` +
	`<button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "work.board.create"}}</span></button></form>{{end}}` +
	`{{define "work/board/live"}}<div class="wb-live" id="{{.DOMID}}-live" hx-target="this" hx-swap="outerHTML"` +
	` hx-get="{{.Refresh}}?since={{.Since}}" hx-trigger="every ` + PollEvery + `" data-version="{{.Version}}">` +
	`<form class="wb-mode" hx-target="#{{.DOMID}}" hx-put="{{.Mode}}" data-route="board.mode"><input type="hidden" name="_token" value="{{.Token}}">` +
	`<input type="hidden" name="on" value="{{if .On}}false{{else}}true{{end}}">` +
	`{{if .Requested}}<label class="wb-confirm"><input type="checkbox" name="confirm" value="true"> {{t "work.board.confirm"}}</label>{{end}}` +
	`<button type="submit" class="k-button" data-size="sm" id="{{.DOMID}}-mode"><span class="k-button-label">{{if .On}}{{t "work.board.turn-off"}}{{else}}{{t "work.board.turn-on"}}{{end}}</span></button></form>` +
	`{{if .On}}{{if .Empty}}<p class="wb-empty">{{t "work.board.empty"}}</p>{{end}}` +
	`{{range .Groups}}<h4 class="wb-group" data-status="{{.Status}}">{{t (status .Status)}}</h4><ul class="wb-cards">` +
	`{{range .Cards}}<li class="wb-card" id="task-{{.ID}}" data-task="{{.ID}}" data-revision="{{.Revision}}" data-status="{{.Status}}">` +
	`<span class="wb-subject">{{.Subject}}</span>` +
	`{{if .Blocked}} <span class="wb-blocked" title="{{range .BlockedBy}}#{{.}} {{end}}">{{t "work.board.blocked"}}</span>{{end}}` +
	`{{if .Owner}} <a class="wb-owner" href="{{.OwnerLink}}">{{.OwnerName}}</a>{{else}} <span class="wb-unowned">{{t "work.board.unowned"}}</span>{{end}}` +
	`{{if .WriteScopes}} <span class="wb-scopes" title="{{t "work.board.advisory"}}">{{range .WriteScopes}}<code>{{.}}</code> {{end}}({{t "work.board.advisory"}})</span>{{end}}` +
	`{{$c := .}}{{range $.Ops .}}<form class="wb-op" hx-put="{{$.Task $c.ID}}" hx-target="#{{$.DOMID}}" data-route="board.update"><input type="hidden" name="_token" value="{{$.Token}}">` +
	`<input type="hidden" name="op" value="{{.}}"><input type="hidden" name="revision" value="{{$c.Revision}}">` +
	`<button type="submit" class="k-button" data-size="sm" id="task-{{$c.ID}}-{{.}}"><span class="k-button-label">{{t (op .)}}</span></button></form>{{end}}` +
	`{{with $.Others $c}}<form class="wb-op" hx-put="{{$.Task $c.ID}}" hx-target="#{{$.DOMID}}" data-route="board.update"><input type="hidden" name="_token" value="{{$.Token}}">` +
	`<input type="hidden" name="op" value="reassign"><input type="hidden" name="revision" value="{{$c.Revision}}">` +
	`<select name="owner" id="{{$.Pick $c}}" hx-preserve="true" aria-label="{{t "work.board.op.reassign"}}">{{range .}}<option value="{{.Session}}">{{if .Name}}{{.Name}}{{else}}{{.Session}}{{end}}</option>{{end}}</select>` +
	`<button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "work.board.op.reassign"}}</span></button></form>{{end}}` +
	`</li>{{end}}</ul>{{end}}{{end}}</div>{{if .Flip}}{{template "work/board/create" .}}{{end}}{{end}}`

const timeline = `{{define "work/board/timeline"}}<section class="work-timeline" id="team-messages" aria-label="{{t "work.board.timeline"}}">` +
	`<h2>{{t "work.board.timeline"}}</h2>` +
	`{{range .Unread}}<p class="wt-unread" role="note">{{t "work.board.unread" .}}</p>{{end}}` +
	`{{range .Partial}}<p class="wt-partial" role="note">{{t "work.board.partial" .}}</p>{{end}}` +
	`{{if .Empty}}<p class="wt-empty">{{t "work.board.no-messages"}}</p>{{end}}` +
	`<ol class="wt-list">{{range .Entries}}<li class="wt-entry" data-seq="{{.Seq}}"><time datetime="{{.At.UTC.Format "2006-01-02T15:04:05.000Z07:00"}}">{{.At.UTC.Format "15:04:05"}}</time> ` +
	`<span class="wt-from">{{.From}}</span> → <span class="wt-to">{{.To}}</span> <a class="wt-link" href="{{.Link}}">{{t "work.board.open"}}</a>` +
	`<pre class="wt-text">{{.Text}}</pre></li>{{end}}</ol>` +
	`{{if .Next}}<a class="wt-older" href="{{.Messages}}?before={{.Next}}">{{t "work.board.older"}}</a>{{end}}</section>{{end}}`

var (
	set = template.Must(kit.Template("work/board").Funcs(template.FuncMap{
		"status": func(s team.Status) msg.Key { return msg.Key("work.board.status." + string(s)) },
		"op":     func(o team.Op) msg.Key { return msg.Key("work.board.op." + string(o)) },
	}).Parse(section + timeline))
	sectionView   = ui.Register[Section]("work/board/section", set)
	liveView      = ui.Register[Section]("work/board/live", set)
	timelineView  = ui.Register[Timeline]("work/board/timeline", set)
	errNoSessions = &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the session service is not running", RetryAfter: 1}
)

// SectionHTML is s as the session panel draws it.
func SectionHTML(rq ui.Req, s Section) (ui.SafeHTML, error) { return sectionView.HTML(rq, s) }

func owner(p ui.Principal) bool { return access.Principal{Kind: p.Kind, ID: p.ID}.IsOwner() }

// Contributions is the section, drawn for the owner on a session page.
func Contributions(d Deps) []shell.Contribution {
	return []shell.Contribution{{Region: sessionpanel.RegionSection, ID: Name, Order: SectionOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" || !owner(rq.Principal) {
				return ui.SafeHTML{}, nil
			}
			if s, ok := d.Sessions(); !ok || s == nil {
				return ui.SafeHTML{}, nil
			}
			s, err := d.Load(ctx, session.ID(sc.Session), rq.FormToken)
			if err != nil {
				return ui.SafeHTML{}, err
			}
			return SectionHTML(rq, s)
		}}}
}

type modeForm struct {
	On      bool `json:"on"`
	Confirm bool `json:"confirm,omitempty"`
}

type createForm struct {
	Subject     string `json:"subject"`
	Description string `json:"description,omitempty"`
}

type updateForm struct {
	Op       string `json:"op" dsh:"enum=claim|release|complete|reopen|reassign|delete"`
	Revision int    `json:"revision" dsh:"min=1"`
	Owner    string `json:"owner,omitempty"`
}

// Routes are board.read, board.mode, board.create, board.update and
// team.messages, the owner's only, each acting as the owner principal on the
// board of the session's tree. A switch that needs confirming and a change
// against a stale revision answer 409 with the team code as the reason and the
// section redrawn out of band, so the page shows what is current.
func Routes(d Deps, log func(string, ...any)) []web.Route {
	type ready struct {
		b   *team.Board
		sid session.ID
		a   team.Actor
	}
	open := func(rq *web.Request) (ready, web.Response) {
		if !rq.Principal().IsOwner() {
			return ready{}, &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "the board is the owner's"}
		}
		if s, ok := d.Sessions(); !ok || s == nil {
			return ready{}, errNoSessions
		}
		b, _ := d.Board()
		return ready{b: b, sid: session.ID(rq.Session("sid")), a: team.Actor{Principal: "owner:" + rq.Principal().ID}}, nil
	}
	redraw := func(rq *web.Request, r ready) web.Response {
		s, err := d.Load(rq.Context(), r.sid, rq.Env().FormToken)
		if err != nil {
			return fail(rq, log, err)
		}
		if rq.Header("HX-Request") != "true" {
			return web.Go(theme.Back(rq.Header("Referer")))
		}
		return web.View(sectionView, s)
	}
	act := func(rq *web.Request, fn func(r ready, root session.ID) error) web.Response {
		r, refused := open(rq)
		if refused != nil {
			return refused
		}
		if r.b == nil {
			return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the team board is not running", RetryAfter: 1}
		}
		ms, err := d.members(rq.Context(), r.sid)
		if err != nil {
			return fail(rq, log, err)
		}
		if err := fn(r, ms[0].Session); err != nil {
			var te *team.Error
			if errors.As(err, &te) && (te.Code == team.CodeStale || te.Code == team.CodeConfirm) {
				p := &web.Problem{Status: http.StatusConflict, Reason: string(te.Code), Detail: te.Msg}
				if s, err := d.Load(rq.Context(), r.sid, rq.Env().FormToken); err == nil {
					s.OOB = true
					p.OOB, _ = sectionView.HTML(rq.Env(), s)
				}
				return p
			}
			return fail(rq, log, err)
		}
		return redraw(rq, r)
	}
	rule := access.On(access.Session("sid"))
	return []web.Route{
		{Name: "board.read", Method: http.MethodGet, Pattern: "/sessions/{sid}/board", Kind: web.Fragment, Access: rule,
			Handle: func(rq *web.Request) web.Response {
				r, refused := open(rq)
				if refused != nil {
					return refused
				}
				s, err := d.Load(rq.Context(), r.sid, rq.Env().FormToken)
				if err != nil {
					return fail(rq, log, err)
				}
				u := rq.URL()
				since := u.Query().Get("since")
				if since == s.Since() {
					return web.NoContent()
				}
				// Only the live region is redrawn; the create form keeps its
				// draft unless the mode itself changed.
				was, _, _ := strings.Cut(since, ".")
				now, _, _ := strings.Cut(s.Since(), ".")
				s.Flip = was != now
				return web.View(liveView, s)
			}},
		{Name: "board.mode", Method: http.MethodPut, Pattern: "/sessions/{sid}/team-mode", Kind: web.Action, Access: rule, Form: &modeForm{},
			Handle: func(rq *web.Request) web.Response {
				f, bad := web.FormAs[*modeForm](rq)
				if bad != nil {
					return bad
				}
				return act(rq, func(r ready, root session.ID) error { return r.b.SetMode(rq.Context(), root, r.a, f.On, f.Confirm) })
			}},
		{Name: "board.create", Method: http.MethodPost, Pattern: "/sessions/{sid}/board/tasks", Kind: web.Action, Access: rule, Form: &createForm{},
			Handle: func(rq *web.Request) web.Response {
				f, bad := web.FormAs[*createForm](rq)
				if bad != nil {
					return bad
				}
				return act(rq, func(r ready, root session.ID) error {
					_, err := r.b.Create(rq.Context(), root, r.a, team.New{Subject: strings.TrimSpace(f.Subject), Description: f.Description})
					return err
				})
			}},
		{Name: "board.update", Method: http.MethodPut, Pattern: "/sessions/{sid}/board/tasks/{tid}", Kind: web.Action,
			Access: access.On(access.Session("sid"), access.Opaque("tid")), Form: &updateForm{},
			Handle: func(rq *web.Request) web.Response {
				f, bad := web.FormAs[*updateForm](rq)
				if bad != nil {
					return bad
				}
				return act(rq, func(r ready, root session.ID) error {
					_, err := r.b.Update(rq.Context(), root, r.a, team.Update{ID: rq.Param("tid"), Op: team.Op(f.Op),
						ExpectedRevision: f.Revision, Owner: session.ID(f.Owner)})
					return err
				})
			}},
		{Name: "team.messages", Method: http.MethodGet, Pattern: "/sessions/{sid}/team/messages", Kind: web.Page, Access: rule,
			Handle: func(rq *web.Request) web.Response {
				r, refused := open(rq)
				if refused != nil {
					return refused
				}
				var before *Entry
				u := rq.URL()
				if c := u.Query().Get("before"); c != "" {
					e, ok := parseCursor(c)
					if !ok {
						return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "before is a timeline cursor"}
					}
					before = &e
				}
				tl, err := d.Messages(rq.Context(), r.sid, before)
				if err != nil {
					return fail(rq, log, err)
				}
				return web.View(timelineView, tl)
			}},
	}
}

// fail answers a board error.
func fail(rq *web.Request, log func(string, ...any), err error) web.Response {
	var te *team.Error
	if errors.As(err, &te) {
		switch te.Code {
		case team.CodeNotFound:
			return &web.Problem{Status: http.StatusNotFound, Reason: string(te.Code), Detail: te.Msg}
		case team.CodeNotAllowed:
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Reason: string(te.Code), Detail: te.Msg}
		case team.CodeInvalid, team.CodeCycle, team.CodeModeOff:
			return &web.Problem{Status: http.StatusUnprocessableEntity, Reason: string(te.Code), Detail: te.Msg}
		case team.CodeUnavailable, team.CodeNotReady:
			return &web.Problem{Status: http.StatusServiceUnavailable, Reason: string(te.Code), Detail: te.Msg, RetryAfter: 1}
		}
	}
	var se *subagent.Error
	if errors.As(err, &se) && (se.Code == subagent.CodeLedger || se.Code == subagent.CodeBoundary) {
		return &web.Problem{Status: http.StatusServiceUnavailable, Reason: string(se.Code), Detail: "the session's tree cannot be read", RetryAfter: 1}
	}
	if log != nil {
		log("ui/work/board: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

// Component is ui.team: the Shared tasks section in the session panel, its
// mode, create and update routes, and the tree's read-only message timeline.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	d := Deps{
		Sessions: func() (session.Service, bool) { return session.Key.Lookup(ctx) },
		Board:    func() (*team.Board, bool) { return team.Key.Lookup(ctx) },
		Tree:     func() (subagent.Runtime, bool) { return subagent.Key.Lookup(ctx) },
		Mask: func(s string) string {
			if st, ok := secret.Key.Lookup(ctx); ok && st != nil {
				return st.MaskString(s)
			}
			return s
		},
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := work.Contribute(ctx, sh, Contributions(d)); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(d, ctx.Logger().Errorf)...)
	return err
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))
