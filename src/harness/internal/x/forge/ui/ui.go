// Package forgeui is the forge panel (DH-D-XFORGE-6, C212): a section of the
// session panel with a status card for each change request the session works on
// and the controls of its Git worktree, and the panel's local-changes row.
//
// It writes nothing to a code host (DH-ADR-38). A refresh only reads one, adding
// and removing a card change the session's own log, asking for a change request
// queues a message to the agent, and the worktree controls change the user's local
// repository. archtest's rule 5 names each of these routes (P-259).
package forgeui

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/url"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// Cards is the drawn list of change requests. OOB marks a redraw the stream sends.
type Cards struct {
	Session session.ID
	Token   string
	Items   []bind.Item
	// Removed are the addresses the session itself dismissed: each offers undo.
	Removed  []string
	Failures []Lookup
	OOB      bool
}

// Lookup is a branch whose change request could not be looked up.
type Lookup struct{ Repository, Branch, Error string }

func panelPath(id session.ID, suffix string) string {
	return "/sessions/" + url.PathEscape(string(id)) + "/forge" + suffix
}

// Refresh and Bindings are the paths of the refresh control and of the undo of a
// removed card.
func (c Cards) Refresh() string  { return panelPath(c.Session, "/refresh") }
func (c Cards) Bindings() string { return panelPath(c.Session, "/bindings") }

// Remove is where i's card is removed, or "" for a card only a subagent bound,
// which the session cannot dismiss. htmx sends a DELETE's fields in its URL.
func (c Cards) Remove(i bind.Item) string {
	if i.Session != c.Session {
		return ""
	}
	return c.Bindings() + "?" + url.Values{"url": {i.URL}}.Encode()
}

// Add is the "add by link" form, apart from the cards: a status that changes does
// not redraw an address being typed.
type Add struct {
	Session session.ID
	Token   string
}

// Bindings is the path of the form.
func (a Add) Bindings() string { return panelPath(a.Session, "/bindings") }

// Changes is the local-changes row, with the control that asks the agent for a
// change request. RequestID is the form's own: pressing it again sends nothing new.
type Changes struct {
	Session          session.ID
	Token, RequestID string
	// Asks is false where no agent can be asked.
	Asks     bool
	Checkout Checkout
}

// Ask is the path of the control.
func (c Changes) Ask() string { return panelPath(c.Session, "/ask-create") }

// Controls is the drawn state of the session's worktree. It is a region of its
// own, so a status that changes does not redraw a name being typed.
type Controls struct {
	Session session.ID
	Token   string
	// Available is false while no worktree service is composed.
	Available bool
	// Started is set once the session opened a turn: it can no longer move into
	// a new worktree from here. Busy is set while a turn runs.
	Started, Busy bool
	// Making is set while a creation runs: there is nothing to press.
	Making  bool
	Current *worktree.Payload
	// Cleanups are the operations that need attention and those whose checkout is
	// gone, a Done one removed by hand included.
	Cleanups []worktree.Op
	OOB      bool
}

func (c Controls) path(suffix string) string {
	return worktreePath(c.Session, suffix)
}

func worktreePath(id session.ID, suffix string) string {
	return "/sessions/" + url.PathEscape(string(id)) + "/worktree" + suffix
}

// Create, Bases, Leave and Restore are the paths of the worktree controls.
func (c Controls) Create() string  { return c.path("") }
func (c Controls) Bases() string   { return c.path("/bases") }
func (c Controls) Leave() string   { return c.path("/leave") }
func (c Controls) Restore() string { return c.path("/restore") }

// CanRestore reports whether o is one Restore can settle.
func (c Controls) CanRestore(o worktree.Op) bool {
	return o.State == worktree.Uncertain || o.State == worktree.Removed || o.State == worktree.Done
}

// texts are the words of the closed status values; one not listed reads unknown.
var texts = map[string]msg.Key{
	"state." + string(forge.StateOpen): msg.ForgeStateOpen, "state." + string(forge.StateDraft): msg.ForgeStateDraft,
	"state." + string(forge.StateClosed): msg.ForgeStateClosed, "state." + string(forge.StateMerged): msg.ForgeStateMerged,
	"checks." + string(forge.ChecksNone): msg.ForgeChecksNone, "checks." + string(forge.ChecksPending): msg.ForgeChecksPending,
	"checks." + string(forge.ChecksPassing): msg.ForgeChecksPassing, "checks." + string(forge.ChecksFailing): msg.ForgeChecksFailing,
	"review." + string(forge.ReviewNone): msg.ForgeReviewNone, "review." + string(forge.ReviewRequired): msg.ForgeReviewRequired,
	"review." + string(forge.ReviewApproved): msg.ForgeReviewApproved, "review." + string(forge.ReviewChangesRequested): msg.ForgeReviewChanges,
	"merge." + string(forge.MergeClean): msg.ForgeMergeMergeable, "merge." + string(forge.MergeConflicting): msg.ForgeMergeConflicting,
	"cleanup." + string(worktree.Running): msg.ForgeCleanupRunning, "cleanup." + string(worktree.Retained): msg.ForgeCleanupRetained,
	"cleanup." + string(worktree.Uncertain): msg.ForgeCleanupUncertain, "cleanup." + string(worktree.Removed): msg.ForgeCleanupRemoved,
	"cleanup." + string(worktree.Done): msg.ForgeCleanupRemoved, // drawn only once its directory is gone
}

// A title, a branch and a failure come from outside: the templates escape them.
const (
	cards = `{{define "forge/cards"}}<div class="fg-cards" id="forge-cards"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
		`{{if .Items}}<ul class="fg-list">{{range .Items}}<li class="fg-card" data-ref="{{.Ref.Key}}"{{with .Update.Snapshot}} data-state="{{.State}}" data-checks="{{.Checks}}"{{end}}>{{template "forge/card" .}}` +
		`{{with $.Remove .}}<button type="button" class="k-button fg-remove" data-size="sm" hx-delete="{{.}}" hx-swap="none"><span class="k-button-label">{{t "forge.remove"}}</span></button>{{end}}</li>{{end}}</ul>` +
		`<form class="fg-refresh" method="post" action="{{.Refresh}}" hx-post="{{.Refresh}}" hx-swap="none"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<button type="submit" id="forge-refresh" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.refresh"}}</span></button></form>` +
		`{{else}}<p class="fg-empty">{{t "forge.empty"}}</p>{{end}}` +
		`{{range .Removed}}<form class="fg-undo" method="post" action="{{$.Bindings}}" hx-post="{{$.Bindings}}" hx-swap="none"><input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="url" value="{{.}}">` +
		`<span>{{t "forge.removed"}} {{.}}</span> <button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.undo"}}</span></button></form>{{end}}` +
		`{{range .Failures}}<p class="fg-failure" role="note">{{t "forge.lookup-failed" .Branch .Repository}} {{.Error}}</p>{{end}}</div>{{end}}`

	card = `{{define "forge/card"}}` +
		`<a class="fg-link" href="{{.URL}}" target="_blank" rel="noopener noreferrer">{{if .Known}}{{.Ref.Path}}#{{.Ref.Number}}{{else}}{{.URL}}{{end}}</a>` +
		`{{with .Update.Snapshot}} <span class="fg-title">{{.Title}}</span><ul class="fg-status">` +
		`<li class="fg-state">{{t (text "state" .State)}}</li><li class="fg-checks">{{t (text "checks" .Checks)}}</li>` +
		`<li class="fg-review">{{t (text "review" .Review)}}</li><li class="fg-merge">{{t (text "merge" .Mergeability)}}</li>` +
		`<li class="fg-size">+{{.Additions}} -{{.Deletions}}</li>` +
		`{{with .UnresolvedThreads}}<li class="fg-threads">{{t "forge.threads" (atLeast .)}}</li>{{end}}` +
		`{{if .LinkedIssues}}<li class="fg-issues">{{t "forge.issues"}}{{range .LinkedIssues}} <span>{{.}}</span>{{end}}</li>{{end}}</ul>` +
		`{{with $.Update.FetchedAt}}{{if not .IsZero}}<p class="fg-as-of"><time datetime="{{stamp .}}">{{t "forge.as-of" (minute .)}}</time></p>{{end}}{{end}}` +
		`{{else}}{{if not .Known}} <span class="fg-unread">{{t "forge.no-provider"}}</span>{{else if not .Update.Failure}} <span class="fg-unread">{{t "forge.loading"}}</span>{{end}}{{end}}` +
		`{{with .Update.Failure}}<p class="fg-failure" role="note">{{t "forge.read-failed"}} {{.Message}}{{if .SignIn}} <code>{{.SignIn}}</code>{{end}}</p>{{end}}{{end}}`

	add = `{{define "forge/add"}}<form class="fg-add" id="forge-add" method="post" action="{{.Bindings}}" hx-post="{{.Bindings}}" hx-target="this" hx-swap="outerHTML"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<div class="k-field"><label class="k-field-label" for="forge-add-url">{{t "forge.add.url"}}</label><input class="k-input" type="url" id="forge-add-url" name="url" required autocomplete="off"></div>` +
		`<button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.add"}}</span></button></form>{{end}}`

	changes = `{{define "forge/changes"}}<div class="sp-row" data-row="changes" id="forge-changes"><dt>{{t "forge.changes"}}</dt><dd>{{template "forge/count" .Checkout}}{{if .Asks}}` +
		`<form class="fg-ask" method="post" action="{{.Ask}}" hx-post="{{.Ask}}" hx-target="#forge-changes" hx-swap="outerHTML"><input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="requestId" value="{{.RequestID}}">` +
		`<button type="submit" id="forge-ask" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.ask"}}</span></button></form>{{end}}</dd></div>{{end}}`

	// The checkout row and the count are elements of their own: a redraw of either
	// leaves the ask form and its request id alone.
	checkout = `{{define "forge/checkout"}}<div class="sp-row" data-row="checkout" id="forge-checkout"{{if .OOB}} hx-swap-oob="true"{{end}}{{if not .Known}} hidden></div>{{else}}><dt>{{t "forge.checkout"}}</dt>` +
		`<dd title="{{.Path}}">{{if .Branch}}<span class="fg-branch">{{.Branch}}</span>{{else}}{{t "forge.checkout.detached" .Short}}{{end}}` +
		`{{if .Upstream}} <span class="fg-upstream" title="{{.Upstream}}">{{t "forge.checkout.distance" .Ahead .Behind}}</span>{{end}}</dd></div>{{end}}{{end}}` +
		`{{define "forge/count"}}<span class="fg-count" id="forge-changes-count"{{if .OOB}} hx-swap-oob="true"{{end}}>{{if .Known}}{{if .Changed}}{{t "forge.changes.count" (more .Changed .Truncated)}}{{if .FiltersSkipped}} <span class="fg-note">{{t "forge.changes.filters-skipped"}}</span>{{end}}{{else}}{{t "forge.changes.none"}}{{end}}{{end}}</span>{{end}}` +
		`{{define "forge/signin"}}<div class="sp-row" data-row="signin" id="forge-signin"{{if .OOB}} hx-swap-oob="true"{{end}}{{if not .SignIn}} hidden></div>{{else}}><dt>{{t "forge.signin"}}</dt><dd>{{t "forge.signin.text"}} <code>{{.SignIn}}</code></dd></div>{{end}}{{end}}` +
		`{{define "forge/local"}}{{template "forge/checkout" .Checkout}}{{template "forge/signin" .Checkout}}{{template "forge/changes" .}}{{end}}`

	operation = `{{define "forge/operation"}}<section class="fg-operation dock" id="forge-worktree-op" aria-label="{{t "forge.worktree"}}"{{if .OOB}} hx-swap-oob="true"{{end}}{{if not .Making}} hidden></section>{{else}}>` +
		`{{if .Making.Running}}<p role="status">{{t "forge.worktree.creating"}}</p>{{else}}<p role="alert">{{t "forge.worktree.failed"}} {{.Making.Error}}</p>` +
		`<form class="fg-retry" method="post" action="{{.Retry}}" hx-post="{{.Retry}}" hx-swap="none"><input type="hidden" name="_token" value="{{.Token}}"><button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.worktree.retry"}}</span></button></form>` +
		`<form class="fg-dismiss" method="post" action="{{.Dismiss}}" hx-post="{{.Dismiss}}" hx-swap="none"><input type="hidden" name="_token" value="{{.Token}}"><button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.worktree.dismiss"}}</span></button></form>{{end}}</section>{{end}}{{end}}`

	bases = `{{define "forge/bases"}}{{range .}}<option value="{{.}}"></option>{{end}}{{end}}`

	mark = `{{define "forge/mark"}}{{with .Worktree}}<span class="fg-mark" data-mark="worktree" role="img" aria-label="{{t "forge.worktree"}}: {{.}}" title="{{t "forge.worktree"}}: {{.}}">⎇</span>{{end}}` +
		`{{if .Status}}<span class="fg-mark" data-mark="{{.Status}}" role="img" aria-label="{{t .Text}}" title="{{t .Text}}">●</span>{{end}}{{end}}`

	controls = `{{define "forge/controls"}}<div class="fg-worktree" id="forge-worktree"{{if .OOB}} hx-swap-oob="true"{{end}}{{if not .Available}} hidden></div>{{else}}>` +
		`<h4 class="fg-worktree-title">{{t "forge.worktree"}}</h4>` +
		`{{if .Current}}<p class="fg-current" data-worktree="{{.Current.Path}}"><span class="fg-branch">{{.Current.Branch}}</span> <code>{{.Current.Path}}</code></p>` +
		`{{if .Busy}}<p class="fg-note">{{t "forge.worktree.busy"}}</p>{{else}}` +
		`<form class="fg-leave" method="post" action="{{.Leave}}" hx-post="{{.Leave}}" hx-swap="none"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<button type="submit" id="forge-worktree-leave" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.worktree.leave"}}</span></button></form>{{end}}` +
		`{{else if .Making}}<p class="fg-note">{{t "forge.worktree.creating"}}</p>{{else if .Started}}<p class="fg-note">{{t "forge.worktree.started"}}</p>{{else}}` +
		`<form class="fg-create" method="post" action="{{.Create}}" hx-post="{{.Create}}" hx-swap="none"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<div class="k-field"><label class="k-field-label" for="forge-worktree-name">{{t "forge.worktree.name"}}</label><input class="k-input" id="forge-worktree-name" name="name" maxlength="64" autocomplete="off"></div>` +
		`<div class="k-field"><label class="k-field-label" for="forge-worktree-from">{{t "forge.worktree.from"}}</label><input class="k-input" id="forge-worktree-from" name="from" maxlength="255" autocomplete="off" list="forge-worktree-bases" hx-get="{{.Bases}}" hx-trigger="focus once, input changed delay:300ms" hx-target="#forge-worktree-bases" hx-swap="innerHTML"><datalist id="forge-worktree-bases"></datalist></div>` +
		`<button type="submit" id="forge-worktree-create" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.worktree.create"}}</span></button></form>{{end}}` +
		`{{range .Cleanups}}<div class="fg-cleanup" data-op="{{.ID}}" data-state="{{.State}}"><p>{{t (text "cleanup" .State)}} <code>{{.Path}}</code>{{if .Reason}} {{.Reason}}{{end}}{{if .Error}} {{.Error}}{{end}}</p>` +
		`{{if $.CanRestore .}}<form class="fg-restore" method="post" action="{{$.Restore}}" hx-post="{{$.Restore}}" hx-swap="none"><input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="op" value="{{.ID}}">` +
		`<button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.worktree.restore"}}</span></button></form>{{end}}</div>{{end}}</div>{{end}}{{end}}`

	section = `{{define "forge/section"}}<section class="sp-section forge-panel" id="sp-forge" aria-label="{{t "forge.title"}}">` +
		`<h3 class="sp-section-title">{{t "forge.title"}}</h3>{{template "forge/cards" .Cards}}{{template "forge/add" .Add}}{{template "forge/controls" .Controls}}</section>{{end}}`
)

// Panel is the whole section.
type Panel struct {
	Cards    Cards
	Add      Add
	Controls Controls
}

var (
	set = template.Must(kit.Template("forge").Funcs(template.FuncMap{
		"text": func(kind string, v any) msg.Key { return cmp.Or(texts[kind+"."+fmt.Sprint(v)], msg.ForgeUnknown) },
		// The CLI reads the first page of the threads, so the count is a lower bound.
		"atLeast": func(n *int) string { return more(*n, true) },
		"more":    more,
		"stamp":   func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
		"minute":  func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
	}).Parse(card + cards + add + changes + checkout + operation + bases + mark + controls + section))
	sectionView   = ui.Register[Panel]("forge/section", set)
	cardsView     = ui.Register[Cards]("forge/cards", set)
	addView       = ui.Register[Add]("forge/add", set)
	changesView   = ui.Register[Changes]("forge/changes", set)
	controlsView  = ui.Register[Controls]("forge/controls", set)
	localView     = ui.Register[Changes]("forge/local", set)
	checkoutView  = ui.Register[Checkout]("forge/checkout", set)
	countView     = ui.Register[Checkout]("forge/count", set)
	signInView    = ui.Register[Checkout]("forge/signin", set)
	operationView = ui.Register[Operation]("forge/operation", set)
	basesView     = ui.Register[[]string]("forge/bases", set)
	markView      = ui.Register[Mark]("forge/mark", set)
)

// more is n, with a "+" when there may be more.
func more(n int, truncated bool) string {
	if truncated {
		return fmt.Sprintf("%d+", n)
	}
	return fmt.Sprint(n)
}

// panel is the component's running state.
type panel struct {
	cfg       Config
	bind      *bind.Service
	forge     forge.Service
	sessions  session.Service
	folds     *views.Registry
	bound     views.Handle[bind.Bindings]
	commands  func() (conversation.Commands, bool)
	worktrees func() (worktree.Service, bool)
	agents    func() (agent.Registry, bool)
	life      context.Context // the component's
	makings   makings
	checkouts inspections
	wake      wakers
	presses   throttle
	log       func(string, ...any)
}

// cards reads what the session works on.
func (p *panel) cards(ctx context.Context, sid session.ID, token string) (Cards, error) {
	l, err := p.bind.ChangeRequests(ctx, sid)
	if err != nil {
		return Cards{}, err
	}
	c := Cards{Session: sid, Token: token, Items: l.Items}
	if err := p.read(ctx, sid, func(s session.ReadSession) error {
		snap, err := p.folds.Read(ctx, s, bind.FoldKey)
		if err != nil {
			return err
		}
		bs, err := p.bound.Get(snap)
		for _, b := range bs {
			if b.Dismissed {
				c.Removed = append(c.Removed, b.URL)
			}
		}
		return err
	}); err != nil {
		return Cards{}, err
	}
	for _, f := range l.Failures {
		c.Failures = append(c.Failures, Lookup{Repository: f.Repository.Path, Branch: f.Branch, Error: f.Err.Error()})
	}
	return c, nil
}

// read gives fn the live session, or the stored one.
func (p *panel) read(ctx context.Context, sid session.ID, fn func(session.ReadSession) error) error {
	if s, ok := p.sessions.Get(sid); ok {
		return fn(s)
	}
	s, done, err := p.sessions.OpenRead(ctx, sid)
	if err != nil {
		return err
	}
	defer done()
	return fn(s)
}

// section reads the whole panel.
func (p *panel) section(ctx context.Context, sid session.ID, token string) (Panel, error) {
	cs, err := p.cards(ctx, sid, token)
	if err != nil {
		return Panel{}, err
	}
	ct, err := p.controls(ctx, sid, token)
	return Panel{Cards: cs, Add: Add{Session: sid, Token: token}, Controls: ct}, err
}

// changesRow is a local-changes row whose form asks under a request id of its own.
func (p *panel) changesRow(sid session.ID, token string, asks bool) Changes {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return Changes{Session: sid, Token: token, RequestID: hex.EncodeToString(b[:]), Asks: asks, Checkout: p.checkout(sid)}
}

// controls reads the session's worktree and whether a turn was or is open.
func (p *panel) controls(ctx context.Context, sid session.ID, token string) (Controls, error) {
	c := Controls{Session: sid, Token: token}
	ws, ok := p.worktrees()
	if !ok {
		return c, nil
	}
	c.Available = true
	st, err := ws.Of(ctx, sid)
	if err != nil {
		return c, err
	}
	c.Current = st.Current
	if c.Cleanups, err = ws.Pending(ctx, sid); err != nil {
		return c, err
	}
	removed, err := ws.Removed(ctx, sid)
	if err != nil {
		return c, err
	}
	c.Cleanups = append(c.Cleanups, removed...)
	c.Started, c.Busy, err = p.turns(ctx, sid)
	if m, ok := p.makings.get(sid); ok {
		// Every turn since a failed creation was blocked: another can be made.
		c.Making, c.Started = m.Running, false
	}
	return c, err
}

// turns reports whether the session opened a turn and whether one runs now. Only
// a live session can have one running.
func (p *panel) turns(ctx context.Context, sid session.ID) (started, busy bool, err error) {
	if s, ok := p.sessions.Get(sid); ok {
		b := s.Open()
		return b.TurnOpen || b.LastTurn > 0, b.TurnOpen, nil
	}
	s, done, err := p.sessions.OpenRead(ctx, sid)
	if err != nil {
		return false, false, err
	}
	defer done()
	return s.Open().LastTurn > 0, false, nil
}
