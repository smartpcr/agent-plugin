// Package view is translate.view (X6, x-recommendations-misc.md §6.1;
// DH-D-XMISC-3): the toolbar and body of an expanded reasoning block, switched
// between the original and its translation. The reader's choice is the
// per-viewer preference reasoning.view (translation or original). The GET
// route draws saved results only and sends nothing; the POST route switches
// the view, and "View translation" or Retry translates the settled paragraphs
// not yet saved, in order, through the seam. That translation runs detached
// from the request, under the view's lifetime: the POST waits for it only
// briefly, within its handler deadline, and otherwise draws the block as
// translating, so a later draw shows the result or the failure with Retry.
// Every paragraph, original or
// translated, is drawn by the transcript's reasoning partial
// (transcript.Reasoning, the one sanitizer) as untrusted text; code, math and
// tables always show the original. On a session page the block replaces each
// settled reasoning body through the transcript's conversation.reasoning-body
// region (P-43); the routes redraw it in place.
package view

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/text/language"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
)

// Name is the component's catalogue name.
const Name = "translate.view"

// The routes, both on the session (A19).
const (
	RouteShow   = "translate.view.show"
	RouteChange = "translate.view.change"
)

// Pattern is the path of both routes.
const Pattern = "/sessions/{sid}/events/{seq}/reasoning/{block}/translation"

// PrefName is the per-viewer preference: which of the two a reader sees.
const PrefName = "reasoning.view"

// The values of reasoning.view.
const (
	ShowTranslation = "translation"
	ShowOriginal    = "original"
)

// Auto is the TargetLanguage of the request's UI language.
const Auto = "auto"

// DefaultPatience is how long the POST route waits, at most, for the
// translation it started before drawing the block as translating.
const DefaultPatience = 2 * time.Second

// Config is view.Config (x-recommendations-misc.md §6.2).
type Config struct {
	// Provider is the provider id translating; empty is none chosen, so
	// turning the view on sends nothing.
	Provider string `json:"provider,omitempty"`
	// TargetLanguage is a language tag, or auto (the default) for the
	// request's UI language.
	TargetLanguage string `json:"targetLanguage,omitempty"`
}

// Validate refuses a target that is neither auto nor a language tag.
func (c Config) Validate() error {
	if c.TargetLanguage == "" || c.TargetLanguage == Auto {
		return nil
	}
	if _, err := language.Parse(c.TargetLanguage); err != nil {
		return herr.Wrap(translate.CodeInvalid, err, "translate.view: targetLanguage")
	}
	return nil
}

// State is what a block's toolbar says.
type State string

// The states.
const (
	StateNone        State = "none"
	StateUnavailable State = "unavailable"
	StateIdle        State = "idle"
	StateTranslating State = "translating"
	StateTranslated  State = "translated"
	StateFailed      State = "failed"
	StateUnwritable  State = "unwritable"
	// StateOriginal is a block with nothing to translate: every paragraph
	// is code, math or a table, so it always shows the original.
	StateOriginal State = "original"
)

// View draws and changes blocks.
type View struct {
	Config   Config
	Service  *translate.Service
	Sessions session.Service
	// Pref is reasoning.view; the zero Pref reads translation and refuses Set.
	Pref prefs.Pref[string]
	// Patience bounds how long the POST route waits for the translation it
	// started; zero is DefaultPatience. Half the handler's remaining deadline
	// bounds it too, so the block is always drawn before that deadline.
	Patience time.Duration

	mu       sync.Mutex
	inflight map[string]int
	// failed is the error of the last detached translation of a block, kept
	// for its draws until the next change of that block.
	failed map[string]error
	// life is the lifetime of detached translations; Close ends it.
	life   context.Context
	stop   context.CancelFunc
	closed bool
	wg     sync.WaitGroup
}

// Block is one reasoning block as drawn.
type Block struct {
	ID, Path, Token string
	Show            string
	State           State
	Status          string
	// Switch is the label of the switch button, Action its value.
	Switch, Action string
	Retry          bool
	Paras          []Para
}

// Para is one paragraph as drawn.
type Para struct {
	HTML       ui.SafeHTML
	Translated bool
}

var views = template.Must(kit.Template("translate.view").Parse(
	`{{define "translate/block"}}<section id="{{.ID}}" class="rt-block" data-state="{{.State}}" data-show="{{.Show}}">` +
		`<div class="rt-toolbar" role="toolbar" aria-label="{{t "translate.toolbar"}}">` +
		`<form method="post" action="{{.Path}}" hx-post="{{.Path}}" hx-target="#{{.ID}}" hx-swap="outerHTML"><input type="hidden" name="_token" value="{{.Token}}">` +
		`{{with .Switch}}<button type="submit" name="action" value="{{$.Action}}">{{.}}</button>{{end}}` +
		`{{if .Retry}}<button type="submit" name="action" value="retry">{{t "translate.retry"}}</button>{{end}}</form>` +
		`<p class="rt-status" role="status">{{.Status}}</p>` +
		`{{if eq .State "none"}}<a class="rt-settings" href="/settings">{{t "translate.settings"}}</a>{{end}}</div>` +
		`<div class="rt-body">{{range .Paras}}<div class="rt-para{{if .Translated}} rt-translated{{end}}">{{.HTML.HTML}}</div>{{end}}</div></section>{{end}}`))

var blockView = ui.Register[Block]("translate/block", views)

// ErrNoBlock is no reasoning block where a route names one: a 404.
var ErrNoBlock = errors.New("translate.view: no reasoning block there")

// Routes are translate.view.show and translate.view.change.
func (v *View) Routes() []web.Route {
	rule := access.On(access.Session("sid"), access.Opaque("seq"), access.Opaque("block"))
	return []web.Route{
		{Name: RouteShow, Method: http.MethodGet, Pattern: Pattern, Kind: web.Fragment, Access: rule, Handle: v.show},
		{Name: RouteChange, Method: http.MethodPost, Pattern: Pattern, Kind: web.Action, Access: rule, Form: &changeForm{}, Handle: v.change},
	}
}

type changeForm struct {
	Action string `json:"action" dsh:"enum=original|translation|retry"`
}

func (v *View) show(rq *web.Request) web.Response {
	seq, block, ok := where(rq)
	if !ok {
		return &web.Problem{Status: http.StatusNotFound}
	}
	return v.respond(rq, seq, block, nil)
}

func (v *View) change(rq *web.Request) web.Response {
	f, bad := web.FormAs[*changeForm](rq)
	if bad != nil {
		return bad
	}
	seq, block, ok := where(rq)
	if !ok {
		return &web.Problem{Status: http.StatusNotFound}
	}
	err := v.Start(rq.Context(), rq.Env(), rq.Principal(), session.ID(rq.Session("sid")), seq, block, f.Action, v.await(rq.Context()))
	if errors.Is(err, ErrNoBlock) {
		return &web.Problem{Status: http.StatusNotFound}
	}
	return v.respond(rq, seq, block, err)
}

// await is the wait a POST allows the translation it started: Patience, and
// no more than half what is left of ctx's deadline.
func (v *View) await(ctx context.Context) time.Duration {
	wait := v.Patience
	if wait <= 0 {
		wait = DefaultPatience
	}
	if dl, ok := ctx.Deadline(); ok {
		if left := time.Until(dl) / 2; left < wait {
			wait = left
		}
	}
	return wait
}

func (v *View) respond(rq *web.Request, seq event.Seq, block int, failed error) web.Response {
	b, err := v.Draw(rq.Context(), rq.Env(), rq.Principal(), session.ID(rq.Session("sid")), seq, block, failed)
	switch {
	case errors.Is(err, ErrNoBlock):
		return &web.Problem{Status: http.StatusNotFound}
	case err != nil:
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.View(blockView, b)
}

func where(rq *web.Request) (event.Seq, int, bool) {
	seq, err1 := strconv.ParseUint(rq.Param("seq"), 10, 64)
	block, err2 := strconv.Atoi(rq.Param("block"))
	return event.Seq(seq), block, err1 == nil && err2 == nil && block >= 0
}

// Render is the block drawn as HTML, for the region that wraps a reasoning body.
func (v *View) Render(ctx context.Context, env ui.Req, who access.Principal, sid session.ID, seq event.Seq, block int) (ui.SafeHTML, error) {
	b, err := v.Draw(ctx, env, who, sid, seq, block, nil)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return blockView.HTML(env, b)
}

// Contribution places the block around each settled reasoning body of the
// transcript (transcript.RegionReasoningBody): Render for the viewer, in place
// of the original body it wraps. A block it cannot draw fails, so the shell
// skips the layer and the original body shows.
func (v *View) Contribution() shell.Contribution {
	return shell.Contribution{Region: transcript.RegionReasoningBody, ID: Name,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			rb, ok := sc.Data.(transcript.ReasoningBlock)
			if !ok || rb.Seq < 0 {
				return ui.SafeHTML{}, ErrNoBlock
			}
			who := access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
			return v.Render(ctx, rq, who, session.ID(rb.Session), event.Seq(rb.Seq), rb.Block)
		}}
}

// para is one paragraph's text drawn by the reasoning partial.
func para(env ui.Req, text string) ui.SafeHTML {
	h, err := transcript.Reasoning(env, text)
	if err != nil {
		panic(err)
	}
	return h
}

// Change applies action for who: original or translation sets reasoning.view;
// translation and retry then translate, in order, each settled paragraph not
// yet saved, in a session live here or one nobody holds (U-K2-13). It stops at
// the first failure and returns it; nothing else is tried. It sends nothing
// when no provider is chosen. A block that is not there is ErrNoBlock, and
// the preference is left as it was. Change translates under ctx; Start is the
// same change detached from it.
func (v *View) Change(ctx context.Context, env ui.Req, who access.Principal, sid session.ID, seq event.Seq, block int, action string) error {
	work, err := v.prepare(ctx, env, who, sid, seq, block, action)
	if err != nil || work == nil {
		return err
	}
	key := flight(sid, seq, block)
	v.mu.Lock()
	if v.inflight == nil {
		v.inflight = map[string]int{}
	}
	v.inflight[key]++
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.leave(key)
		v.mu.Unlock()
	}()
	return work(ctx)
}

// Start is Change with its translation detached from ctx: it runs under the
// view's lifetime, not the request's, so a request deadline neither cancels a
// paid send nor leaves the rest of the block untried. Start waits up to wait
// for it to end; past that the block draws as translating until it does. The
// translation's error is kept for the block's later draws until its next
// change. A block already translating starts nothing more: that translation
// reports. Errors before the translation (no block, the preference, the
// target) are returned as Change returns them.
func (v *View) Start(ctx context.Context, env ui.Req, who access.Principal, sid session.ID, seq event.Seq, block int, action string, wait time.Duration) error {
	work, err := v.prepare(ctx, env, who, sid, seq, block, action)
	if err != nil || work == nil {
		return err
	}
	key := flight(sid, seq, block)
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return herr.New(translate.CodeUnavailable, "translate.view: the view is closed")
	}
	if v.inflight[key] > 0 {
		v.mu.Unlock()
		return nil
	}
	if v.inflight == nil {
		v.inflight = map[string]int{}
	}
	if v.life == nil {
		v.life, v.stop = context.WithCancel(context.Background())
	}
	v.inflight[key]++
	v.wg.Add(1)
	life := v.life
	v.mu.Unlock()
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	unhook := context.AfterFunc(life, cancel)
	done := make(chan struct{})
	go func() {
		defer v.wg.Done()
		defer close(done)
		err := work(run)
		unhook()
		cancel()
		// The failure is kept before the block stops being busy, so no draw
		// in between sees it idle.
		v.mu.Lock()
		if err != nil {
			if v.failed == nil {
				v.failed = map[string]error{}
			}
			v.failed[key] = err
		}
		v.leave(key)
		v.mu.Unlock()
	}()
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
		case <-ctx.Done():
		}
	}
	return nil
}

// Close cancels the translations Start began, waits until each has ended and
// refuses any more.
func (v *View) Close() {
	v.mu.Lock()
	v.closed = true
	stop := v.stop
	v.mu.Unlock()
	if stop != nil {
		stop()
	}
	v.wg.Wait()
}

// leave ends one translation of key; v.mu is held.
func (v *View) leave(key string) {
	if v.inflight[key]--; v.inflight[key] <= 0 {
		delete(v.inflight, key)
	}
}

// prepare checks the block and sets the preference for action; work, nil when
// there is nothing to send, translates the block's missing paragraphs.
func (v *View) prepare(ctx context.Context, env ui.Req, who access.Principal, sid session.ID, seq event.Seq, block int, action string) (func(context.Context) error, error) {
	show := ShowTranslation
	if action == ShowOriginal {
		show = ShowOriginal
	}
	rs, done, err := v.read(ctx, sid)
	if err != nil {
		return nil, errors.Join(ErrNoBlock, err)
	}
	ps, err := reasoning(ctx, rs, seq, block)
	done()
	if err != nil {
		return nil, err
	}
	if err := v.Pref.Set(ctx, who, show); err != nil {
		return nil, err
	}
	v.mu.Lock()
	delete(v.failed, flight(sid, seq, block))
	v.mu.Unlock()
	if show == ShowOriginal || v.Config.Provider == "" {
		return nil, nil
	}
	sp, err := v.spec(env)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		for i, p := range ps {
			if p.Skip {
				continue
			}
			if _, err := v.Service.TranslateIn(ctx, v.Sessions, sid, translate.Fragment{Seq: seq, Block: block, Para: i}, sp); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

// read is session sid as live here, or as committed when it is not.
func (v *View) read(ctx context.Context, sid session.ID) (session.ReadSession, func(), error) {
	if held, ok := v.Sessions.Get(sid); ok {
		return held, func() {}, nil
	}
	return v.Sessions.OpenRead(ctx, sid)
}

// Draw is the block for who, from saved results only: it sends nothing.
// failed is the error of the change that preceded it, if any. It opens the
// session once and reads the block's message and translations fold once
// (LookupBlock), all under ctx, so a render whose client has gone stops.
func (v *View) Draw(ctx context.Context, env ui.Req, who access.Principal, sid session.ID, seq event.Seq, block int, failed error) (Block, error) {
	// Whether the block is translating is taken before anything saved is read:
	// a translation that ended by then has its results and its failure in what
	// is read next, so a block is never drawn idle between its last save and
	// the end of its translation.
	key := flight(sid, seq, block)
	v.mu.Lock()
	busy, kept := v.inflight[key] > 0, v.failed[key]
	v.mu.Unlock()
	rs, done, err := v.read(ctx, sid)
	if err != nil {
		return Block{}, errors.Join(ErrNoBlock, err)
	}
	defer done()
	ps, err := reasoning(ctx, rs, seq, block)
	if err != nil {
		return Block{}, err
	}
	path := "/sessions/" + string(sid) + "/events/" + strconv.FormatUint(uint64(seq), 10) + "/reasoning/" + strconv.Itoa(block) + "/translation"
	b := Block{ID: "rt-" + strconv.FormatUint(uint64(seq), 10) + "-" + strconv.Itoa(block), Path: path, Token: env.FormToken, Show: ShowOriginal}
	original := func() {
		b.Paras = make([]Para, len(ps))
		for i, p := range ps {
			b.Paras[i] = Para{HTML: para(env, p.Text)}
		}
	}
	if v.Config.Provider == "" {
		b.State, b.Status = StateNone, env.T(msg.TranslateNone)
		original()
		return b, nil
	}
	var st *translate.Status
	for _, s := range v.Service.Providers(ctx) {
		if s.ID == v.Config.Provider {
			st = &s
			break
		}
	}
	sp, err := v.spec(env)
	if st == nil || err != nil {
		b.State, b.Status = StateUnavailable, env.T(msg.TranslateUnavailable, v.Config.Provider)
		original()
		return b, nil
	}
	show := v.Pref.Get(ctx, who)
	if show != ShowOriginal {
		show = ShowTranslation
	}
	// One read of the message and the fold serves every paragraph of the block.
	texts, err := v.Service.LookupBlock(ctx, rs, seq, block, sp)
	if err != nil {
		return Block{}, err
	}
	b.Paras = make([]Para, len(ps))
	saved, missing := 0, 0
	for i, p := range ps {
		b.Paras[i] = Para{HTML: para(env, p.Text)}
		if p.Skip {
			continue
		}
		text, ok := texts[i]
		if !ok {
			missing++
			continue
		}
		saved++
		if show == ShowTranslation {
			b.Paras[i] = Para{HTML: para(env, text), Translated: true}
		}
	}
	if show == ShowTranslation && saved > 0 {
		b.Show, b.Switch, b.Action = ShowTranslation, env.T(msg.TranslateViewOriginal), ShowOriginal
	} else {
		b.Switch, b.Action = env.T(msg.TranslateViewTranslation), ShowTranslation
	}
	// A detached translation's failure stands until the block's next change,
	// unless everything it missed has been saved since.
	if failed == nil && missing > 0 {
		failed = kept
	}
	switch {
	case failed != nil && errors.Is(failed, session.ErrHeldElsewhere):
		b.State, b.Status = StateUnwritable, env.T(msg.TranslateUnwritable)
	case failed != nil && herr.Kind(failed) == translate.CodeUnavailable:
		why := st.Reason
		if st.Available || why == "" {
			why = reason(failed)
		}
		b.State, b.Status = StateUnavailable, env.T(msg.TranslateUnavailable, why)
	case failed != nil:
		b.State, b.Retry = StateFailed, true
		b.Status = env.T(msg.TranslateFailed, reason(failed))
	case busy:
		b.State, b.Status = StateTranslating, env.T(msg.TranslateTranslating)
	case saved == 0 && missing == 0:
		b.State, b.Status = StateOriginal, env.T(msg.TranslateOriginalOnly)
	case missing == 0:
		b.State, b.Status = StateTranslated, env.T(msg.TranslateTranslated, st.ID)
	case !st.Available:
		b.State, b.Status = StateUnavailable, env.T(msg.TranslateUnavailable, st.Reason)
	default:
		b.State, b.Status = StateIdle, env.T(msg.TranslateIdle)
	}
	// Starting a translation is offered only where one can start; switching
	// back to saved results is offered wherever some exist.
	if b.State != StateIdle && b.State != StateFailed && b.Show == ShowOriginal && saved == 0 {
		b.Switch = ""
	}
	return b, nil
}

func (v *View) spec(env ui.Req) (translate.Spec, error) {
	target := v.Config.TargetLanguage
	if target == "" || target == Auto {
		target = env.Lang
	}
	if target == "" {
		target = ui.DefaultLang
	}
	return translate.ParseSpec(v.Config.Provider, "", target)
}

func flight(sid session.ID, seq event.Seq, block int) string {
	return string(sid) + "/" + strconv.FormatUint(uint64(seq), 10) + "/" + strconv.Itoa(block)
}

// reason is what a failed change is called: its error class.
func reason(err error) string {
	if r := herr.Kind(err); r != "" {
		return string(r)
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "error"
}

// reasoning is the paragraphs of block of the assistant message at seq.
func reasoning(ctx context.Context, rs session.ReadSession, seq event.Seq, block int) ([]translate.Paragraph, error) {
	if seq >= rs.Durable() {
		return nil, ErrNoBlock
	}
	evs, err := rs.Read(ctx, seq, 1)
	if err != nil {
		return nil, err
	}
	if len(evs) != 1 {
		return nil, ErrNoBlock
	}
	m, err := event.AssistantMessage.As(evs[0])
	if err != nil {
		return nil, ErrNoBlock
	}
	bs := m.Message.Blocks()
	if block < 0 || block >= len(bs) || bs[block].Kind != vocab.KindReasoning || bs[block].Reasoning == nil || bs[block].Reasoning.Redacted {
		return nil, ErrNoBlock
	}
	return translate.Paragraphs(bs[block].Reasoning.Text), nil
}

// Component is translate.view: it declares reasoning.view, registers the two
// routes and, when the shell has the transcript's region, contributes the
// block to conversation.reasoning-body, all as effects of its fiber, so
// unloading it removes them.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	svc, err := translate.Key.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	pref, err := prefs.Declare(ctx, PrefName, ShowTranslation)
	if err != nil {
		return err
	}
	v := &View{Config: cfg, Service: svc, Sessions: sessions, Pref: pref}
	// Registered first, so unloading removes the routes and the contribution
	// before it stops the translations they started.
	if _, err := ctx.Effect(Name+"/translations", func() (cordis.Disposer, error) {
		return func() error { v.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	if sh, ok := shell.Key.Lookup(ctx); ok && sh != nil && declared(sh) {
		if err := sh.Contribute(ctx, v.Contribution()); err != nil {
			return err
		}
	}
	_, err = routes.Handle(ctx, v.Routes()...)
	return err
}, cordis.WithInject(translate.Key.Name(), session.Key.Name(), web.Key.Name(), prefs.Key.Name()))

// declared reports whether the transcript declared its reasoning region on sh.
func declared(sh shell.Shell) bool {
	for _, d := range sh.Regions() {
		if d.Name == transcript.RegionReasoningBody {
			return true
		}
	}
	return false
}
