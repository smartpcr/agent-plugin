// Package shell is area C1's page shell (docs/harness/areas/ui-core.md §6.1,
// DH-ADR-UICORE-2): the region registry, the composition epoch and the layout
// every page is drawn through. The owner of a place declares its region, any
// component contributes to one, and both are effects of their fiber, so unloading
// a component removes what it placed and bumps the epoch. Render lays a Page out
// as one complete document that works without script (M3-C-4), with the
// landmarks #notices #nav #header #main #aside #dialogs #announce #ui-state and
// #ui-keys; an htmx request gets only #main's content. An island (island.go) is a
// custom element drawn with its server-rendered fallback, whose module joins the
// route table's import map and page policy in one swap (F-5, M3-C-3).
package shell

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dock"
)

// Page is one document the shell lays out.
type Page = ui.Page

// The regions the layout draws; Component declares them.
const (
	RegionHead    = "shell.head"
	RegionNotices = "shell.notices"
	RegionNav     = "shell.nav"
	RegionHeader  = "shell.header"
	RegionAside   = "shell.aside"
	// RegionMain is drawn in #main beneath every page's view: the interaction
	// region, then, on a session page (Scope.Session), its composer.
	RegionMain = "shell.main"
	// RegionKeys fills the hidden #ui-keys with the shortcut table the stream
	// script dispatches from. ui.keys declares it (a One region it alone writes);
	// undeclared, #ui-keys is empty.
	RegionKeys = "shell.keys"
)

// Env is the view environment of r for principal p, outside a route handler
// (which has web.Request.Env).
func Env(r *http.Request, p access.Principal) ui.Req {
	env := web.EnvOf(r)
	env.Principal = ui.Principal{Kind: string(p.Kind), ID: p.ID}
	return env
}

// Name is the catalogue name of Component.
const Name = "ui.shell"

// Key is the shell.
var Key = cordis.NewServiceKey[Shell]("ui.shell")

// Kind is how a region shows its contributions.
type Kind int

const (
	// One shows a single contribution.
	One Kind = iota
	// List shows every contribution in order.
	List
	// Keyed shows one contribution per key.
	Keyed
	// Wrap nests each contribution around the next.
	Wrap
)

// Region is one place a page shows contributions. Phases, in order, are the
// stages a One region's contributions may claim (a default before an override);
// a contribution with no phase is in the first.
type Region struct {
	Name   string
	Kind   Kind
	Phases []string
	Doc    string
}

// Scope is what a region is drawn for: the session the page shows, a Keyed
// region's key, and the owner's typed value for this place. Cursor is the
// page's Cursor (the next seq past the records it drew) when the region is
// drawn into a full session page; a stream's redraw leaves it 0.
type Scope struct {
	Session, Key string
	Cursor       uint64
	Data         any

	written *afterWrite
}

// afterWrite is what a page's contributions asked to run once the page is
// written.
type afterWrite struct {
	mu  sync.Mutex
	fns []func()
}

// AfterWrite runs fn once the full page this scope is drawn into has been
// written to its response — through a route's layout, once the HTTP response
// is written and flushed (web.AfterDelivery) — and never when rendering,
// writing or delivering it fails; it reports false, running nothing, when the
// scope belongs to no page (a stream's redraw, a region drawn alone).
func (sc Scope) AfterWrite(fn func()) bool {
	if sc.written == nil {
		return false
	}
	sc.written.mu.Lock()
	sc.written.fns = append(sc.written.fns, fn)
	sc.written.mu.Unlock()
	return true
}

func (a *afterWrite) run() {
	a.mu.Lock()
	fns := a.fns
	a.fns = nil
	a.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// Contribution is one thing a component places in a region. Order sorts a List
// (and nests a Wrap, lowest outermost); a One region shows the first of its
// contributions, by phase then ascending Priority, whose Match accepts the scope;
// a Keyed region shows the one whose Key is the scope's, or else one whose Key
// ends in ":" and starts the scope's ("term:" draws "term:3"). Render draws it; inner
// is what a Wrap contribution wraps, and a nil Render passes inner through.
//
// A One region has one writer (architecture.md rule 5): only the component that
// declared it (its fiber or a fiber below it) contributes to it, through phases
// and priorities; any other component's Contribute fails, naming the region and
// its owner, so the load fails.
type Contribution struct {
	Region, ID string
	Order      int
	Key, Phase string
	Priority   int
	Match      func(ui.Req, Scope) bool
	Render     func(ctx context.Context, rq ui.Req, s Scope, inner ui.SafeHTML) (ui.SafeHTML, error)
	// Label names an entry of a List region a person may hide (Hide); an
	// unlabelled contribution is always drawn.
	Label ui.MsgKey
}

// Entry is one labelled contribution of a List region as drawn for a request,
// and whether the person hid it (DH-ADR-UISIDE-9).
type Entry struct {
	ID     string
	Label  ui.MsgKey
	Hidden bool
	HTML   ui.SafeHTML
}

// Shell is the region registry, the composition epoch and the page layout.
type Shell interface {
	// Declare names a region as an effect of owner; a name is declared once.
	Declare(owner *cordis.Context, r Region) error
	// Contribute places c in a declared region as an effect of owner.
	Contribute(owner *cordis.Context, c Contribution) error
	// Epoch increases whenever the set of regions or contributions changes.
	Epoch() uint64
	// Changed is closed when Epoch next increases.
	Changed() <-chan struct{}
	// Refresh increases Epoch without changing the composition, so every open
	// stream redraws its regions: something they render from changed (a stored
	// preference, ui.prefs).
	Refresh()
	// Regions are the declared regions with the fiber that declared each, sorted
	// by name (host.inventory).
	Regions() []Declared
	// Contributions are the placed contributions with the fiber that placed each,
	// sorted by region then id (host.inventory lists each under its component).
	Contributions() []Placed
	// RenderRegion draws region name for s; inner is the owner's content a Wrap
	// region nests its contributions around. An undeclared region draws nothing.
	// A contribution that fails draws a short notice in its place (a failing Wrap
	// layer is skipped), so the rest of the page is complete.
	RenderRegion(ctx context.Context, rq ui.Req, name string, s Scope, inner ui.SafeHTML) ui.SafeHTML
	// SetProduct names the product in every page's <title> as an effect of owner,
	// in place of the catalogue's shell.product; one owner names it at a time.
	SetProduct(owner *cordis.Context, name string) error
	// SetLook sets how every document's <html> is dressed for a request (its
	// appearance, text size and font) as an effect of owner; one owner sets it at
	// a time (ui.theme). Without one a page draws the request's Theme.
	SetLook(owner *cordis.Context, look func(ctx context.Context, rq ui.Req) Look) error
	// Render writes p for rq: the whole document, or only p.Main for a partial
	// request. It writes nothing when it fails.
	Render(ctx context.Context, w io.Writer, rq ui.Req, p Page) error
	// AddIsland registers an island as effects of owner (island.go).
	AddIsland(owner *cordis.Context, is Island) error
	// Islands are the registered islands, sorted by tag (host.inventory).
	Islands() []PlacedIsland
	// RenderIsland draws a registered island with its fallback; nothing otherwise.
	RenderIsland(ctx context.Context, rq ui.Req, tag string, s Scope) ui.SafeHTML
	// Hide sets, as an effect of owner, the ids of List region name's labelled
	// entries a request's person hid: RenderRegion leaves them out. One owner
	// filters a region at a time.
	Hide(owner *cordis.Context, name string, hidden func(ctx context.Context, rq ui.Req) []string) error
	// Entries are region name's labelled entries for rq, in order, each drawn
	// and marked whether it is hidden.
	Entries(ctx context.Context, rq ui.Req, name string, sc Scope) []Entry
}

// Declared is one declared region and the fiber whose effect declared it.
type Declared struct {
	Region
	Owner *cordis.Fiber
}

// Look is how a document's <html> is dressed: Scheme is light, dark or system
// (data-appearance, and the color-scheme the page declares); Size and Font, when
// set, are data-text-size and data-font, which the stylesheet's user layer reads.
// Dock is the frame's region state (ui/dock), its dock.Body written on <body>.
type Look struct {
	Scheme, Size, Font string
	Dock               dock.State
}

// ColorScheme is the color-scheme Scheme declares: "light", "dark", or "light
// dark" for system and anything else.
func (l Look) ColorScheme() string {
	switch l.Scheme {
	case "light", "dark":
		return l.Scheme
	}
	return "light dark"
}

// Placed is one placed contribution and the fiber whose effect placed it.
type Placed struct {
	Contribution
	Owner *cordis.Fiber
}

type shell struct {
	mu      sync.Mutex
	regions map[string]Region
	owners  map[string]*cordis.Fiber // region name -> the fiber that declared it
	placed  map[string]*placed       // region name -> the declared instance's contributions
	islands map[string]*PlacedIsland // tag -> the registered island
	routes  *web.Routes
	epoch   atomic.Uint64
	changed chan struct{} // closed and replaced at each epoch bump, under mu
	seq     uint64
	tabID   func() string
	log     func(format string, args ...any)
	giveUp  int
	release string // the binary's release, #ui-state's data-release
	product string // the <title>'s product name; "" draws shell.product
	look    func(ctx context.Context, rq ui.Req) Look
	hidden  map[string]func(ctx context.Context, rq ui.Req) []string // List region -> its hidden ids
	// navigates reports whether rq's principal is drawn the navigation; nil draws it for everyone.
	navigates func(ctx context.Context, rq ui.Req) bool
}

// placed is one declared instance of a region: redeclaring a name makes a new one.
type placed struct{ items map[string]item }

// item is a contribution with its registration order, the last tie-break.
type item struct {
	Contribution
	seq    uint64
	owner  *cordis.Fiber
	logged *atomic.Bool // the first failure of this registration has been logged
}

// Option configures New.
type Option func(*shell)

// WithTabIDs replaces how a page without a tab mints its tab id (16 random hex
// characters); goldens fix it.
func WithTabIDs(next func() string) Option { return func(s *shell) { s.tabID = next } }

// WithNavigation draws the navigation column only for the principals may admits:
// someone who may list no sessions, such as a share's viewer, gets the page
// without it.
func WithNavigation(may func(ctx context.Context, rq ui.Req) bool) Option {
	return func(s *shell) { s.navigates = may }
}

// WithLog sets where a contribution's failure is logged, once per registration;
// by default it is dropped. Component logs to its fiber's logger.
func WithLog(log func(format string, args ...any)) Option { return func(s *shell) { s.log = log } }

// WithReconnectGiveUp sets how many reconnects the stream script makes before it
// shows stalled (web.Config.ReconnectGiveUp, architecture.md F5); by default
// web.DefaultReconnectGiveUp. Component takes the route table's.
func WithReconnectGiveUp(n int) Option { return func(s *shell) { s.giveUp = n } }

// WithRelease names the release of the running binary on #ui-state, so a page
// can tell when another release answers (ui-core.md §6.2); Component takes the
// launch data's.
func WithRelease(r string) Option { return func(s *shell) { s.release = r } }

// WithRoutes is the route table islands register their modules on; without it
// AddIsland fails. Component takes the mounted table.
func WithRoutes(r *web.Routes) Option { return func(s *shell) { s.routes = r } }

// New returns an empty shell.
func New(opts ...Option) Shell {
	s := &shell{regions: map[string]Region{}, owners: map[string]*cordis.Fiber{}, placed: map[string]*placed{}, islands: map[string]*PlacedIsland{}, hidden: map[string]func(context.Context, ui.Req) []string{},
		tabID: newTabID, log: func(string, ...any) {}, giveUp: web.DefaultReconnectGiveUp, changed: make(chan struct{})}
	for _, o := range opts {
		o(s)
	}
	return s
}

func newTabID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *shell) Declare(owner *cordis.Context, r Region) error {
	if r.Name == "" {
		return errors.New("shell: a region needs a name")
	}
	_, err := owner.Effect("region "+r.Name, func() (cordis.Disposer, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.regions[r.Name]; ok {
			return nil, fmt.Errorf("shell: region %q is already declared", r.Name)
		}
		s.regions[r.Name], s.placed[r.Name], s.owners[r.Name] = r, &placed{items: map[string]item{}}, owner.Fiber()
		s.bumpLocked()
		return func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.regions, r.Name)
			delete(s.placed, r.Name)
			delete(s.owners, r.Name)
			s.bumpLocked()
			return nil
		}, nil
	})
	return err
}

func (s *shell) SetProduct(owner *cordis.Context, name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("shell: a product needs a name")
	}
	_, err := owner.Effect("product", func() (cordis.Disposer, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.product != "" {
			return nil, fmt.Errorf("shell: the product is already named %q", s.product)
		}
		s.product = name
		s.bumpLocked()
		return func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.product = ""
			s.bumpLocked()
			return nil
		}, nil
	})
	return err
}

func (s *shell) SetLook(owner *cordis.Context, look func(ctx context.Context, rq ui.Req) Look) error {
	if look == nil {
		return errors.New("shell: a look needs a function")
	}
	_, err := owner.Effect("look", func() (cordis.Disposer, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.look != nil {
			return nil, errors.New("shell: the look is already set")
		}
		s.look = look
		s.bumpLocked()
		return func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.look = nil
			s.bumpLocked()
			return nil
		}, nil
	})
	return err
}

// lookOf is the look for rq: the owner's, else rq.Theme alone. A look that
// panics is logged and drawn as rq.Theme, so the page is complete; a scheme
// other than light or dark draws as system.
func (s *shell) lookOf(ctx context.Context, rq ui.Req) (out Look) {
	s.mu.Lock()
	look := s.look
	s.mu.Unlock()
	out = Look{Scheme: rq.Theme}
	if look != nil {
		func() {
			defer func() {
				if p := recover(); p != nil {
					s.log("shell: the look failed: %v", p)
					out = Look{Scheme: rq.Theme}
				}
			}()
			out = look(ctx, rq)
		}()
	}
	if out.Scheme != "light" && out.Scheme != "dark" {
		out.Scheme = ui.DefaultTheme
	}
	return out
}

func (s *shell) Regions() []Declared {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Declared, 0, len(s.regions))
	for name, r := range s.regions {
		out = append(out, Declared{Region: r, Owner: s.owners[name]})
	}
	slices.SortFunc(out, func(a, b Declared) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (s *shell) Contribute(owner *cordis.Context, c Contribution) error {
	_, err := owner.Effect("contribution "+c.Region+"/"+c.ID, func() (cordis.Disposer, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		in, ok := s.placed[c.Region]
		if !ok {
			return nil, fmt.Errorf("shell: region %q is not declared", c.Region)
		}
		// Ownership comes first: every refused second writer of a One region is
		// told the region and its owner, whatever else is wrong with its entry.
		if r, by := s.regions[c.Region], owner.Fiber(); r.Kind == One && !within(by, s.owners[c.Region]) {
			return nil, fmt.Errorf("shell: region %q is kind One and owned by %q: %q cannot contribute %q to it (one writer per region)",
				c.Region, s.owners[c.Region].Name(), by.Name(), c.ID)
		}
		if c.ID == "" {
			return nil, errors.New("shell: a contribution needs an id")
		}
		if _, ok := in.items[c.ID]; ok {
			return nil, fmt.Errorf("shell: region %q already holds %q", c.Region, c.ID)
		}
		if err := s.regions[c.Region].admits(c); err != nil {
			return nil, err
		}
		s.seq++
		in.items[c.ID] = item{Contribution: c, seq: s.seq, owner: owner.Fiber(), logged: new(atomic.Bool)}
		s.bumpLocked()
		// The disposer is bound to the region instance this contribution joined
		// (the instance captured as in), never to whatever region holds the name at
		// disposal: a region unloaded and redeclared is a new instance whose
		// contributions this one must not touch.
		return func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(in.items, c.ID)
			if s.placed[c.Region] == in {
				s.bumpLocked()
			}
			return nil
		}, nil
	})
	return err
}

func (s *shell) Epoch() uint64 { return s.epoch.Load() }

func (s *shell) Contributions() []Placed {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Placed
	for _, in := range s.placed {
		for _, it := range in.items {
			out = append(out, Placed{Contribution: it.Contribution, Owner: it.owner})
		}
	}
	slices.SortFunc(out, func(a, b Placed) int {
		return cmp.Or(strings.Compare(a.Region, b.Region), strings.Compare(a.ID, b.ID))
	})
	return out
}

// within reports whether f is owner or a fiber loaded below it.
func within(f, owner *cordis.Fiber) bool {
	for f != nil {
		if f == owner {
			return true
		}
		p := f.Parent()
		if p == nil || p.Fiber() == f {
			return false
		}
		f = p.Fiber()
	}
	return false
}

func (s *shell) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

func (s *shell) Refresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bumpLocked()
}

// bumpLocked increases the epoch and wakes every Changed waiter; s.mu is held.
func (s *shell) bumpLocked() {
	s.epoch.Add(1)
	close(s.changed)
	s.changed = make(chan struct{})
}

// admits refuses a contribution the region cannot hold.
func (r Region) admits(c Contribution) error {
	switch {
	case c.Phase != "" && !slices.Contains(r.Phases, c.Phase):
		return fmt.Errorf("shell: region %q has no phase %q", r.Name, c.Phase)
	case c.Match != nil && r.Kind != One:
		return fmt.Errorf("shell: %q: only a One region elects by Match", c.ID)
	case r.Kind == Keyed && c.Key == "":
		return fmt.Errorf("shell: %q: keyed region %q needs a key", c.ID, r.Name)
	}
	return nil
}

func (s *shell) noNav(ctx context.Context, rq ui.Req) bool {
	return s.navigates != nil && !s.navigates(ctx, rq)
}

func (s *shell) RenderRegion(ctx context.Context, rq ui.Req, name string, sc Scope, inner ui.SafeHTML) ui.SafeHTML {
	if name == RegionNav && s.noNav(ctx, rq) {
		return ui.SafeHTML{}
	}
	r, items, ok := s.sorted(name)
	if !ok {
		return ui.SafeHTML{}
	}
	switch r.Kind {
	case One:
		for _, it := range items {
			if it.Match == nil || it.Match(rq, sc) {
				return s.draw(ctx, rq, sc, it, ui.SafeHTML{}, false)
			}
		}
	case List:
		hidden := s.hiddenIn(ctx, rq, name)
		parts := make([]ui.SafeHTML, 0, len(items))
		for _, it := range items {
			if it.Label != "" && slices.Contains(hidden, it.ID) {
				continue
			}
			parts = append(parts, s.draw(ctx, rq, sc, it, ui.SafeHTML{}, false))
		}
		return ui.Join(parts...)
	case Keyed:
		for _, it := range items {
			if it.Key == sc.Key {
				return s.draw(ctx, rq, sc, it, ui.SafeHTML{}, false)
			}
		}
		for _, it := range items {
			if strings.HasSuffix(it.Key, ":") && len(sc.Key) > len(it.Key) && strings.HasPrefix(sc.Key, it.Key) {
				return s.draw(ctx, rq, sc, it, ui.SafeHTML{}, false)
			}
		}
	case Wrap:
		for i := len(items) - 1; i >= 0; i-- {
			inner = s.draw(ctx, rq, sc, items[i], inner, true)
		}
		return inner
	}
	return ui.SafeHTML{}
}

// draw is one contribution's Render; one that fails or panics is replaced by the
// unavailable notice, or for a Wrap layer by what it wraps; the first failure of
// each registration is logged.
func (s *shell) draw(ctx context.Context, rq ui.Req, sc Scope, it item, inner ui.SafeHTML, wrap bool) (out ui.SafeHTML) {
	if it.Render == nil {
		return inner
	}
	fail := func(cause any) ui.SafeHTML {
		if it.logged.CompareAndSwap(false, true) {
			s.log("shell: contribution %q in region %q failed: %v", it.ID, it.Region, cause)
		}
		if wrap {
			return inner
		}
		h, _ := unavailableView.HTML(rq, it.ID)
		return h
	}
	defer func() {
		if p := recover(); p != nil {
			out = fail(fmt.Sprintf("panic: %v", p))
		}
	}()
	h, err := it.Render(ctx, rq, sc, inner)
	if err != nil {
		return fail(err)
	}
	return h
}

// layout is the data of the page view.
type layout struct {
	Env                               ui.Req
	Look                              Look
	Page                              Page
	Headers, Product                  string
	HTMX, HTMXConfig, Stream          string
	HTMXIntegrity, StreamIntegrity    string
	PageState, PageStateIntegrity     string
	ImportMap                         ui.SafeHTML
	State                             ui.SafeHTML
	Head, Notices, Nav, Header, Aside ui.SafeHTML
	Below                             ui.SafeHTML
	Keys                              ui.SafeHTML
	Dock                              dock.Body
	NoNav                             bool
}

// htmxConfig is the htmx configuration the page carries: no eval, no script in
// swapped content, no indicator style element (an inline style), and no style
// among the attributes settled across a swap: settling copies an element's
// style attribute, set through CSSOM by kit modules (k-tip), with setAttribute,
// which the style-src 'self' policy refuses as an inline style.
const htmxConfig = `{"allowEval":false,"allowScriptTags":false,"includeIndicatorStyles":false,"attributesToSettle":["class","width","height"]}`

var views = template.Must(ui.Template("shell").Parse(`{{define "shell.unavailable"}}<div class="unavailable" data-contribution="{{.}}">{{t "shell.unavailable"}}</div>{{end}}` +
	`{{define "shell.release"}}<div id="release-notice" data-release="{{.}}" role="status" hidden>{{t "shell.release.changed"}} <button type="button" id="release-reload">{{t "shell.release.reload"}}</button></div>{{end}}` +
	`{{define "shell.look"}}data-appearance="{{.Scheme}}"{{with .Size}} data-text-size="{{.}}"{{end}}{{with .Font}} data-font="{{.}}"{{end}}{{end}}` +
	`{{define "shell.page"}}<!doctype html>
<html lang="{{.Env.Lang}}" dir="{{.Env.Dir}}" {{template "shell.look" .Look}}>
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="color-scheme" content="{{.Look.ColorScheme}}"><title>{{with .Page.Title}}{{.}} · {{end}}{{with .Product}}{{.}}{{else}}{{t "shell.product"}}{{end}}</title><meta name="htmx-config" content="{{.HTMXConfig}}">{{.ImportMap.HTML}}<script src="{{.HTMX}}" integrity="{{.HTMXIntegrity}}" defer></script><script src="{{.Stream}}" integrity="{{.StreamIntegrity}}" defer></script><script src="{{.PageState}}" integrity="{{.PageStateIntegrity}}" defer></script>{{.Head.HTML}}</head>
<body hx-headers="{{.Headers}}"{{with .Page.Session}} data-session="{{.}}"{{end}}{{if .Page.Session}} data-cursor="{{.Page.Cursor}}"{{end}}{{with .Dock}}{{if .Rail}} data-nav="rail"{{end}}{{with .NavWidth}} data-nav-width="{{.}}"{{end}}{{with .AsideWidth}} data-aside-width="{{.}}"{{end}}{{if .MainFront}} data-main-front{{end}}{{end}}>
<a class="skip" href="#main">{{t "shell.skip"}}</a>
<k-dock class="frame-dock" data-island><a class="frame-drawer-open" href="#nav" aria-controls="nav" aria-expanded="false"{{if .NoNav}} hidden{{end}}>{{t "shell.nav"}}</a><a class="frame-drawer-close" href="#main">{{t "kit.close"}}</a></k-dock>
<div id="notices" role="region" aria-label="{{t "shell.notices"}}"><div id="shell-notices">{{.Notices.HTML}}</div></div>
<nav id="nav" aria-label="{{t "shell.nav"}}"{{if .NoNav}} hidden{{end}}>{{.Nav.HTML}}</nav>
<header id="header"><h1>{{.Page.Title}}</h1><div id="shell-header">{{.Header.HTML}}</div></header>
<main id="main">{{.Page.Main.HTML}}{{.Below.HTML}}</main>
<aside id="aside" aria-label="{{t "shell.aside"}}">{{.Aside.HTML}}</aside>
<div id="dialogs"></div>
<div id="announce" role="status" aria-live="polite"></div>
{{.State.HTML}}
<div id="ui-keys" hidden>{{.Keys.HTML}}</div>
</body>
</html>
{{end}}`))

var (
	unavailableView = ui.Register[string]("shell.unavailable", views)
	releaseView     = ui.Register[string]("shell.release", views)
	pageView        = ui.Register[layout]("shell.page", views)
)

// ReleaseNotice is the reload prompt (P-266): drawn hidden with the host's
// release, and shown by the page state script on a page another release drew.
func ReleaseNotice(release string) Contribution {
	return Contribution{Region: RegionNotices, ID: "release",
		Render: func(_ context.Context, rq ui.Req, _ Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return releaseView.HTML(rq, release)
		}}
}

// Render writes p for rq. A full document carries the tab id (rq.Tab, else a new
// one) and the form token in the body's hx-headers, so every htmx request names
// its tab. Its only inline script is the import map of the table generation the
// request was served over, admitted by its hash in that generation's CSP; the
// head loads htmx, the stream script and the page state script from ui/assets
// with their integrity, and #ui-state carries the reconnect plan, hidden until the
// stream script starts.
func (s *shell) Render(ctx context.Context, w io.Writer, rq ui.Req, p Page) error {
	if rq.Partial {
		// What replaces #main (a reset's refetch): the view and the region beneath it,
		// and on a session page the cursor the view was drawn through, so the stream
		// script applies the journal frames it held past it only.
		written := &afterWrite{}
		below := s.RenderRegion(ctx, rq, RegionMain, Scope{Session: p.Session, Cursor: p.Cursor, written: written}, ui.SafeHTML{})
		out := p.Main.String() + below.String()
		if p.Session != "" {
			out += `<template data-reset-cursor="` + strconv.FormatUint(p.Cursor, 10) + `"></template>`
		}
		if _, err := io.WriteString(w, out); err != nil {
			return err
		}
		if !web.AfterDelivery(ctx, written.run) {
			written.run()
		}
		return nil
	}
	if rq.Tab == "" {
		rq.Tab = s.tabID()
	}
	headers, err := json.Marshal(map[string]string{web.HeaderTab: rq.Tab, web.HeaderToken: rq.FormToken})
	if err != nil {
		return err
	}
	written := &afterWrite{}
	sc := Scope{Session: p.Session, Cursor: p.Cursor, written: written}
	aside := Scope{Session: p.Session, Key: rq.Side, Cursor: p.Cursor, written: written}
	ind := assets.NewIndicator(assets.Connecting, s.Epoch(), s.giveUp)
	ind.Release = s.release
	ind.Hidden = true
	state, err := ind.HTML(rq)
	if err != nil {
		return err
	}
	look := s.lookOf(ctx, rq)
	rq.Theme = look.Scheme
	var b bytes.Buffer
	err = pageView.Render(&b, rq, layout{
		Env: rq, Look: look, Page: p, Headers: string(headers), Product: s.productName(), State: state, Dock: dock.BodyOf(look.Dock), NoNav: s.noNav(ctx, rq),
		HTMX: assets.URL(assets.HTMX), HTMXConfig: htmxConfig, Stream: assets.URL(assets.Stream),
		HTMXIntegrity: assets.Integrity(assets.HTMX), StreamIntegrity: assets.Integrity(assets.Stream),
		PageState: assets.URL(assets.PageState), PageStateIntegrity: assets.Integrity(assets.PageState),
		ImportMap: web.ImportMapOf(ctx).Script(),
		Head:      s.RenderRegion(ctx, rq, RegionHead, sc, ui.SafeHTML{}),
		Notices:   s.RenderRegion(ctx, rq, RegionNotices, sc, ui.SafeHTML{}),
		Nav:       s.RenderRegion(ctx, rq, RegionNav, sc, ui.SafeHTML{}),
		Header:    s.RenderRegion(ctx, rq, RegionHeader, sc, ui.SafeHTML{}),
		Below:     s.RenderRegion(ctx, rq, RegionMain, sc, ui.SafeHTML{}),
		Aside:     s.RenderRegion(ctx, rq, RegionAside, aside, ui.SafeHTML{}),
		Keys:      s.RenderRegion(ctx, rq, RegionKeys, sc, ui.SafeHTML{}),
	})
	if err != nil {
		return err
	}
	if _, err := b.WriteTo(w); err != nil {
		return err
	}
	// Drawn through the route layout, w is a buffer the pipeline writes to the
	// HTTP response afterwards: the hooks wait for that response to be delivered.
	if !web.AfterDelivery(ctx, written.run) {
		written.run()
	}
	return nil
}

func (s *shell) productName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.product
}

// landmarks are the regions Component declares, the places the layout draws.
var landmarks = []Region{
	{Name: RegionHead, Kind: List, Doc: "extra <head> content: stylesheets, metadata"},
	{Name: RegionNotices, Kind: List, Doc: "#notices: notices above the page"},
	{Name: RegionNav, Kind: List, Doc: "#nav: the navigation"},
	{Name: RegionHeader, Kind: List, Doc: "#header: the page's header controls"},
	{Name: RegionAside, Kind: Keyed, Doc: "#aside: the side tab the URL selects (?side=)"},
	{Name: RegionMain, Kind: List, Doc: "#main beneath the page's view: the interaction region, a session's composer"},
}

// Permitted is c drawn only for a principal that may do action (May) on the
// page's session: a control whose request would be refused is not drawn.
func Permitted(ctx *cordis.Context, action string, c Contribution) Contribution {
	render := c.Render
	c.Render = func(rc context.Context, rq ui.Req, sc Scope, inner ui.SafeHTML) (ui.SafeHTML, error) {
		if !May(ctx, rc, rq, action, sc.Session) {
			return ui.SafeHTML{}, nil
		}
		return render(rc, rq, sc, inner)
	}
	return c
}

// ForAdmitted is c drawn only for a principal the Admitted rule admits: a control
// of an Admitted route is not drawn for a share viewer, whom the route refuses.
func ForAdmitted(c Contribution) Contribution {
	render := c.Render
	c.Render = func(rc context.Context, rq ui.Req, sc Scope, inner ui.SafeHTML) (ui.SafeHTML, error) {
		if (access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}).RoleOnly() {
			return ui.SafeHTML{}, nil
		}
		return render(rc, rq, sc, inner)
	}
	return c
}

// May reports whether rq's principal may do action, a route's name, on session
// sid ("" for an action on none), by host.access of ctx's tree; without one
// nobody may.
func May(ctx *cordis.Context, rc context.Context, rq ui.Req, action, sid string) bool {
	acc, ok := access.Key.Lookup(ctx)
	if !ok || acc == nil {
		return false
	}
	var on []access.Resource
	if sid != "" {
		on = []access.Resource{{Kind: access.ResourceSession, ID: sid}}
	}
	return acc.Decide(rc, access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}, action, on).Allowed
}

// listSessions is the operation the navigation column is for: a principal
// without it is drawn no column (WithNavigation).
const listSessions = "session.list"

// Component is ui.shell: it provides the shell under Key, registers the page
// scripts on the route table (so their hashes join the page policy) and lets
// islands register their modules there, declares the regions
// the layout draws, registers its stream topic (Source) on the hub, and installs
// the layout every Page route's full navigation is drawn through on the route
// table.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	acc, err := access.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := ui.Check(); err != nil {
		return err
	}
	if err := assets.Check(); err != nil {
		return err
	}
	log := ctx.Logger()
	cfg := routes.Config()
	var release string
	if d, ok := bootlaunch.DataKey.Lookup(ctx); ok {
		release = d.Version
	}
	s := New(WithLog(log.Warnf), WithReconnectGiveUp(cfg.ReconnectGiveUp), WithRoutes(routes), WithRelease(release),
		WithNavigation(func(ctx context.Context, rq ui.Req) bool {
			return acc.Decide(ctx, access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}, listSessions, nil).Allowed
		}))
	if _, err := Key.Provide(ctx, s); err != nil {
		return err
	}
	if _, err := routes.Scripts(ctx, PageScripts()...); err != nil {
		return err
	}
	if err := s.AddIsland(ctx, UploadIsland()); err != nil {
		return err
	}
	if err := s.AddIsland(ctx, FiledragIsland()); err != nil {
		return err
	}
	for _, r := range landmarks {
		if err := s.Declare(ctx, r); err != nil {
			return err
		}
	}
	if err := s.Contribute(ctx, ReleaseNotice(release)); err != nil {
		return err
	}
	var stopping <-chan struct{}
	if app, ok := bootlaunch.AppKey.Lookup(ctx); ok && app != nil {
		stopping = app.Stopping()
	}
	if err := hub.Register(ctx, Source(s, stopping)); err != nil {
		return err
	}
	_, err = ctx.Effect("layout", func() (cordis.Disposer, error) {
		routes.SetLayout(s.Render)
		return func() error { routes.SetLayout(nil); return nil }, nil
	})
	return err
}, cordis.WithInject(web.Key.Name(), access.Key.Name(), stream.Key.Name()))

// sorted is region name and its contributions in drawing order.
func (s *shell) sorted(name string) (Region, []item, bool) {
	s.mu.Lock()
	r, ok := s.regions[name]
	var items []item
	if ok {
		for _, it := range s.placed[name].items {
			items = append(items, it)
		}
	}
	s.mu.Unlock()
	if !ok {
		return r, nil, false
	}
	phase := func(p string) int { return max(slices.Index(r.Phases, p), 0) }
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if r.Kind == One {
			if pa, pb := phase(a.Phase), phase(b.Phase); pa != pb {
				return pa < pb
			}
			if a.Priority != b.Priority {
				return a.Priority < b.Priority
			}
		} else if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.seq < b.seq
	})
	return r, items, true
}

func (s *shell) Hide(owner *cordis.Context, name string, hidden func(ctx context.Context, rq ui.Req) []string) error {
	_, err := owner.Effect("hide "+name, func() (cordis.Disposer, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		r, ok := s.regions[name]
		switch {
		case !ok:
			return nil, fmt.Errorf("shell: region %q is not declared", name)
		case r.Kind != List:
			return nil, fmt.Errorf("shell: only a List region hides entries, not %q", name)
		case s.hidden[name] != nil:
			return nil, fmt.Errorf("shell: region %q already hides entries", name)
		}
		s.hidden[name] = hidden
		s.bumpLocked()
		return func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.hidden, name)
			s.bumpLocked()
			return nil
		}, nil
	})
	return err
}

// hiddenIn are the ids region name hides for rq; a failing list hides nothing.
func (s *shell) hiddenIn(ctx context.Context, rq ui.Req, name string) (out []string) {
	s.mu.Lock()
	f := s.hidden[name]
	s.mu.Unlock()
	if f == nil {
		return nil
	}
	defer func() {
		if p := recover(); p != nil {
			s.log("shell: the hidden list of %s failed: %v", name, p)
			out = nil
		}
	}()
	return f(ctx, rq)
}

func (s *shell) Entries(ctx context.Context, rq ui.Req, name string, sc Scope) []Entry {
	r, items, ok := s.sorted(name)
	if !ok || r.Kind != List {
		return nil
	}
	hidden := s.hiddenIn(ctx, rq, name)
	var out []Entry
	for _, it := range items {
		if it.Label == "" {
			continue
		}
		out = append(out, Entry{ID: it.ID, Label: it.Label, Hidden: slices.Contains(hidden, it.ID),
			HTML: s.draw(ctx, rq, sc, it, ui.SafeHTML{}, false)})
	}
	return out
}
