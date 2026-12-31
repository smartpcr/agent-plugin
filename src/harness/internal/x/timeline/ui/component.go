package timelineui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline/report"
)

const (
	// Name is the component's catalogue name.
	Name = "x.timeline.ui"
	// StripOrder places the strip above the docks (order 5).
	StripOrder = 4
	// SectionOrder places the section after the session panel's work sections.
	SectionOrder = 55
	// Topic is the stream topic of the strip and the section.
	Topic = "timeline.panel"
	// maxUpload is the largest file Import reads and room for the form around it.
	maxUpload = max(session.DefaultMaxEventBytes, 8<<20) + 64<<10
)

// Item is the x.timeline.ui catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component}
}

// Component is x.timeline.ui, mounted with the tree by x.timeline.yml.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	s := &surface{log: ctx.Logger().Errorf}
	var err error
	if s.tree, err = timeline.Key.Get(ctx); err != nil {
		return err
	}
	if s.sessions, err = session.Key.Get(ctx); err != nil {
		return err
	}
	if s.folds, err = views.Key.Get(ctx); err != nil {
		return err
	}
	// The same definition x.timeline.reports registers, which may be off.
	if s.saved, err = views.Ensure(s.folds, report.Fold()); err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	cards, err := transcript.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := cards.Register(ctx, CardDef()); err != nil {
		return err
	}
	if _, err := session.Committed.On(ctx, func(_ *cordis.Context, a session.CommittedArgs) error {
		if strings.HasPrefix(a.Event.Type(), "timeline/") {
			s.wake.wake(a.Session.ID())
		}
		return nil
	}); err != nil {
		return err
	}
	if err := hub.Register(ctx, stream.Source{Topic: Topic, Class: stream.State, Access: access.Owner(), Open: func(sub stream.Subscription) error {
		if sub.Key() == "" && sub.Session() != "" && sub.Principal().IsOwner() {
			go s.follow(sub)
		}
		return nil
	}}); err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, s.routes()...); err != nil {
		return err
	}
	return work.Contribute(ctx, sh, []shell.Contribution{
		{Region: shell.RegionMain, ID: Name + ".strip", Order: StripOrder, Render: s.drawer(func(rq ui.Req, p Panel) (ui.SafeHTML, error) { return stripView.HTML(rq, p.strip()) })},
		{Region: sessionpanel.RegionSection, ID: Name, Order: SectionOrder, Render: s.drawer(sectionView.HTML)},
	})
}, cordis.WithInject(timeline.Key.Name(), session.Key.Name(), views.Key.Name(), shell.Key.Name(), web.Key.Name(), stream.Key.Name(), transcript.Key.Name()))

// drawer draws the session's trees with view, for the owner on a session page.
func (s *surface) drawer(view func(ui.Req, Panel) (ui.SafeHTML, error)) func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
	return func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
		if sc.Session == "" || !(access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}).IsOwner() {
			return ui.SafeHTML{}, nil
		}
		p, err := s.panel(ctx, session.ID(sc.Session), rq.FormToken)
		if err != nil {
			return ui.SafeHTML{}, err
		}
		return view(rq, p)
	}
}

// wakers are the open pages of each session; one waiting wake-up covers any
// number of changes.
type wakers struct {
	mu    sync.Mutex
	pages map[session.ID]map[chan struct{}]bool
}

func (w *wakers) add(id session.ID) (ch chan struct{}, drop func()) {
	ch = make(chan struct{}, 1)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pages == nil {
		w.pages = map[session.ID]map[chan struct{}]bool{}
	}
	if w.pages[id] == nil {
		w.pages[id] = map[chan struct{}]bool{}
	}
	w.pages[id][ch] = true
	return ch, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if delete(w.pages[id], ch); len(w.pages[id]) == 0 {
			delete(w.pages, id)
		}
	}
}

func (w *wakers) wake(id session.ID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for ch := range w.pages[id] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// follow redraws the strip and the section of an open page. The page was drawn
// before its stream opened, so the first read is sent as well.
func (s *surface) follow(sub stream.Subscription) {
	ctx, rq, sid, pr := sub.Context(), sub.Env(), sub.Session(), sub.Principal()
	rq.Principal = ui.Principal{Kind: pr.Kind, ID: pr.ID}
	wake, drop := s.wake.add(sid)
	defer drop()
	var last *Panel
	for {
		p, err := s.panel(ctx, sid, rq.FormToken)
		if err != nil {
			if ctx.Err() == nil {
				s.log("%s: session %s: its task trees could not be read: %v", Name, sid, err)
			}
		} else if last == nil || !reflect.DeepEqual(p, *last) {
			last = &p
			draw := p
			draw.OOB = true
			sub.Replace("#timeline-strip", func() (ui.SafeHTML, error) { return stripView.HTML(rq, draw.strip()) })
			sub.Replace("#sp-timeline", func() (ui.SafeHTML, error) { return sectionView.HTML(rq, draw) })
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
}

type editForm struct {
	Kind     string `json:"kind" dsh:"required,max=16"`
	Tree     string `json:"tree,omitempty" dsh:"max=128"`
	Task     string `json:"task,omitempty" dsh:"max=128"`
	Priority string `json:"priority,omitempty" dsh:"max=16"`
	Text     string `json:"text,omitempty" dsh:"max=8192"`
}

// routes are the surface's, all the owner's only. An edit and an import need the
// session live in this process: only its writer may append.
func (s *surface) routes() []web.Route {
	sid := access.On(access.Session("sid"))
	return []web.Route{
		{Name: "timeline.panel", Method: http.MethodGet, Pattern: "/x/timeline/{sid}", Kind: web.Fragment, Access: sid,
			Handle: s.ownersOnly(func(rq *web.Request, sid session.ID) (web.Response, error) {
				p, err := s.panel(rq.Context(), sid, rq.Env().FormToken)
				return web.View(sectionView, p), err
			})},
		{Name: "timeline.reports", Method: http.MethodGet, Pattern: "/x/timeline/{sid}/reports", Kind: web.Fragment, Access: sid, Handle: s.ownersOnly(s.showReports)},
		{Name: "timeline.edit", Method: http.MethodPost, Pattern: "/x/timeline/{sid}/edit", Kind: web.Action, Access: sid, Form: &editForm{}, Handle: s.ownersOnly(s.edit)},
		{Name: "timeline.export", Method: http.MethodGet, Pattern: "/x/timeline/{sid}/export", Kind: web.Download, Access: sid, Handle: s.ownersOnly(s.export)},
		{Name: "timeline.import", Method: http.MethodPost, Pattern: "/x/timeline/{sid}/import", Kind: web.Upload, Access: sid,
			Limits: web.Limits{MaxFormBytes: maxUpload}, Handle: s.ownersOnly(s.load)},
	}
}

// ownersOnly refuses anyone but the owner before h and answers h's error.
func (s *surface) ownersOnly(h func(*web.Request, session.ID) (web.Response, error)) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Key: msg.TimelineDenied}
		}
		r, err := h(rq, session.ID(rq.Session("sid")))
		if err != nil {
			return s.refuse(rq, err)
		}
		return r
	}
}

func (s *surface) showReports(rq *web.Request, sid session.ID) (web.Response, error) {
	u := rq.URL()
	day := u.Query().Get("day")
	if _, err := time.Parse(dayFormat, day); day != "" && err != nil {
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Key: msg.TimelineReportsDay}, nil
	}
	zone, err := time.LoadLocation(rq.Env().Zone)
	if err != nil {
		zone = time.UTC
	}
	r, err := s.reports(rq.Context(), sid, day, zone)
	return web.View(reportsView, r), err
}

func (s *surface) edit(rq *web.Request, sid session.ID) (web.Response, error) {
	f, bad := web.FormAs[*editForm](rq)
	if bad != nil {
		return bad, nil
	}
	live, ok := s.sessions.Get(sid)
	if !ok {
		return notLive(), nil
	}
	e := timeline.Edit{Kind: timeline.EditKind(f.Kind), Tree: timeline.TreeID(f.Tree), Task: f.Task, Text: f.Text, Priority: timeline.Priority(f.Priority)}
	if f.Priority == normal {
		e.Priority = timeline.Normal
	}
	if err := s.tree.Edit(rq.Context(), live, rq.Principal(), e); err != nil {
		return nil, err
	}
	if e.Kind == timeline.EditDiscuss && rq.Header("HX-Request") == "true" {
		// The comment form comes back empty.
		return web.View(commentView, Comment{Place: Place{Session: sid, Token: rq.Env().FormToken}, Tree: e.Tree, Task: e.Task}), nil
	}
	return done(rq), nil
}

func (s *surface) export(rq *web.Request, sid session.ID) (web.Response, error) {
	u := rq.URL()
	id := timeline.TreeID(u.Query().Get("tree"))
	var b bytes.Buffer
	err := s.read(rq.Context(), sid, func(rs session.ReadSession) error {
		if id == "" {
			v, _, err := s.tree.View(rq.Context(), rs)
			if err != nil {
				return err
			}
			id = v.Selected
		}
		return s.tree.Export(rq.Context(), rs, id, &b)
	})
	return web.Bytes("application/json", bytes.NewReader(b.Bytes()), web.Disposition(fileName(id))), err
}

// fileName is a name every file system takes for the file of tree id.
func fileName(id timeline.TreeID) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, string(id))
	return "timeline-" + safe[:min(len(safe), 64)] + ".json"
}

// load is timeline.import. The whole form is read before anything is written.
func (s *surface) load(rq *web.Request, sid session.ID) (web.Response, error) {
	live, ok := s.sessions.Get(sid)
	if !ok {
		return notLive(), nil
	}
	var file []byte
	var o timeline.ImportOptions
	for mr := rq.Multipart(); ; {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		var b []byte
		if err == nil {
			b, err = io.ReadAll(part)
			_ = part.Close()
		}
		if big := (*http.MaxBytesError)(nil); errors.As(err, &big) {
			return &web.Problem{Status: http.StatusRequestEntityTooLarge}, nil
		}
		if err != nil {
			return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}, nil
		}
		switch {
		case part.FileName() != "":
			file = b
		case part.FormName() == "copy":
			o.Copy = string(b) == "true"
		}
	}
	if file == nil {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Key: msg.TimelineImportNone}, nil
	}
	if _, err := s.tree.Import(rq.Context(), live, bytes.NewReader(file), o); err != nil {
		if r, _ := herr.ReasonOf(err); r == timeline.CodeLimit {
			return &web.Problem{Status: http.StatusRequestEntityTooLarge, Reason: string(r), Detail: err.Error()}, nil
		}
		return nil, err
	}
	return done(rq), nil
}

// done answers a press: the stream redraws the page, and a page without the
// script goes back to where it was.
func done(rq *web.Request) web.Response {
	if rq.Header("HX-Request") == "true" {
		return web.NoContent()
	}
	return web.Go(theme.Back(rq.Header("Referer")))
}

func notLive() *web.Problem {
	return &web.Problem{Status: http.StatusConflict, Key: msg.WebSessionNotLive}
}

func (s *surface) refuse(rq *web.Request, err error) web.Response {
	r, _ := herr.ReasonOf(err)
	status := 0
	switch r {
	case timeline.CodeDenied:
		status = http.StatusForbidden
	case timeline.CodeInvalid:
		status = http.StatusBadRequest
	case timeline.CodeLimit:
		status = http.StatusConflict
	case timeline.CodeNotFound:
		status = http.StatusNotFound
	}
	switch {
	case status != 0:
		return &web.Problem{Status: status, Reason: string(r), Detail: err.Error()}
	case errors.Is(err, store.ErrNotFound):
		return &web.Problem{Status: http.StatusNotFound}
	case errors.Is(err, session.ErrClosed):
		return notLive()
	}
	s.log("%s: route %q (request %s): %v", Name, rq.Route(), rq.RequestID(), err)
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}
