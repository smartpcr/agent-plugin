// Package forgeui is the forge panel (DH-D-XFORGE-6, C212): a section of the
// session panel with a status card for each change request the session works on
// and the controls of its Git worktree.
//
// It writes nothing to a code host (DH-ADR-38). Its own routes only read; the
// worktree controls change the user's local repository alone, and archtest's rule 5
// names each of them.
package forgeui

import (
	"cmp"
	"context"
	"fmt"
	"html/template"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// Cards is the drawn list of change requests. OOB marks a redraw the stream sends.
type Cards struct {
	Session  session.ID
	Items    []bind.Item
	Failures []Lookup
	OOB      bool
}

// Lookup is a branch whose change request could not be looked up.
type Lookup struct{ Repository, Branch, Error string }

// Refresh is the path of the refresh control.
func (c Cards) Refresh() string { return "/x/forge/" + url.PathEscape(string(c.Session)) + "/refresh" }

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
	Current       *worktree.Payload
	// Cleanups are the operations that did not end with the checkout removed.
	Cleanups []worktree.Op
	OOB      bool
}

func (c Controls) path(suffix string) string {
	return "/sessions/" + url.PathEscape(string(c.Session)) + "/worktree" + suffix
}

// Create, Leave and Restore are the paths of the worktree controls.
func (c Controls) Create() string  { return c.path("") }
func (c Controls) Leave() string   { return c.path("/leave") }
func (c Controls) Restore() string { return c.path("/restore") }

// CanRestore reports whether o is one Restore can settle.
func (c Controls) CanRestore(o worktree.Op) bool { return o.State == worktree.Uncertain }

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
	"cleanup." + string(worktree.Uncertain): msg.ForgeCleanupUncertain,
}

// A title, a branch and a failure come from outside: the templates escape them.
const (
	cards = `{{define "forge/cards"}}<div class="fg-cards" id="forge-cards"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
		`{{if .Items}}<ul class="fg-list">{{range .Items}}{{template "forge/card" .}}{{end}}</ul>` +
		`<form class="fg-refresh" method="get" action="{{.Refresh}}" hx-get="{{.Refresh}}" hx-swap="none">` +
		`<button type="submit" id="forge-refresh" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.refresh"}}</span></button></form>` +
		`{{else}}<p class="fg-empty">{{t "forge.empty"}}</p>{{end}}` +
		`{{range .Failures}}<p class="fg-failure" role="note">{{t "forge.lookup-failed" .Branch .Repository}} {{.Error}}</p>{{end}}</div>{{end}}`

	card = `{{define "forge/card"}}<li class="fg-card" data-ref="{{.Ref.Key}}"{{with .Update.Snapshot}} data-state="{{.State}}" data-checks="{{.Checks}}"{{end}}>` +
		`<a class="fg-link" href="{{.URL}}" target="_blank" rel="noopener noreferrer">{{if .Known}}{{.Ref.Path}}#{{.Ref.Number}}{{else}}{{.URL}}{{end}}</a>` +
		`{{with .Update.Snapshot}} <span class="fg-title">{{.Title}}</span><ul class="fg-status">` +
		`<li class="fg-state">{{t (text "state" .State)}}</li><li class="fg-checks">{{t (text "checks" .Checks)}}</li>` +
		`<li class="fg-review">{{t (text "review" .Review)}}</li><li class="fg-merge">{{t (text "merge" .Mergeability)}}</li>` +
		`<li class="fg-size">+{{.Additions}} -{{.Deletions}}</li>` +
		`{{with .UnresolvedThreads}}<li class="fg-threads">{{t "forge.threads" (deref .)}}</li>{{end}}` +
		`{{if .LinkedIssues}}<li class="fg-issues">{{t "forge.issues"}}{{range .LinkedIssues}} <span>{{.}}</span>{{end}}</li>{{end}}</ul>` +
		`{{else}}{{if not .Known}} <span class="fg-unread">{{t "forge.no-provider"}}</span>{{else if not .Update.Failure}} <span class="fg-unread">{{t "forge.loading"}}</span>{{end}}{{end}}` +
		`{{with .Update.Failure}}<p class="fg-failure" role="note">{{t "forge.read-failed"}} {{.Message}}{{if .SignIn}} <code>{{.SignIn}}</code>{{end}}</p>{{end}}</li>{{end}}`

	controls = `{{define "forge/controls"}}<div class="fg-worktree" id="forge-worktree"{{if .OOB}} hx-swap-oob="true"{{end}}{{if not .Available}} hidden></div>{{else}}>` +
		`<h4 class="fg-worktree-title">{{t "forge.worktree"}}</h4>` +
		`{{if .Current}}<p class="fg-current" data-worktree="{{.Current.Path}}"><span class="fg-branch">{{.Current.Branch}}</span> <code>{{.Current.Path}}</code></p>` +
		`{{if .Busy}}<p class="fg-note">{{t "forge.worktree.busy"}}</p>{{else}}` +
		`<form class="fg-leave" method="post" action="{{.Leave}}" hx-post="{{.Leave}}" hx-swap="none"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<button type="submit" id="forge-worktree-leave" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.worktree.leave"}}</span></button></form>{{end}}` +
		`{{else if .Started}}<p class="fg-note">{{t "forge.worktree.started"}}</p>{{else}}` +
		`<form class="fg-create" method="post" action="{{.Create}}" hx-post="{{.Create}}" hx-swap="none"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<div class="k-field"><label class="k-field-label" for="forge-worktree-name">{{t "forge.worktree.name"}}</label><input class="k-input" id="forge-worktree-name" name="name" maxlength="64" autocomplete="off"></div>` +
		`<div class="k-field"><label class="k-field-label" for="forge-worktree-from">{{t "forge.worktree.from"}}</label><input class="k-input" id="forge-worktree-from" name="from" maxlength="255" autocomplete="off"></div>` +
		`<button type="submit" id="forge-worktree-create" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.worktree.create"}}</span></button></form>{{end}}` +
		`{{range .Cleanups}}<div class="fg-cleanup" data-op="{{.ID}}" data-state="{{.State}}"><p>{{t (text "cleanup" .State)}} <code>{{.Path}}</code>{{if .Reason}} {{.Reason}}{{end}}{{if .Error}} {{.Error}}{{end}}</p>` +
		`{{if $.CanRestore .}}<form class="fg-restore" method="post" action="{{$.Restore}}" hx-post="{{$.Restore}}" hx-swap="none"><input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="op" value="{{.ID}}">` +
		`<button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "forge.worktree.restore"}}</span></button></form>{{end}}</div>{{end}}</div>{{end}}{{end}}`

	section = `{{define "forge/section"}}<section class="sp-section forge-panel" id="sp-forge" aria-label="{{t "forge.title"}}">` +
		`<h3 class="sp-section-title">{{t "forge.title"}}</h3>{{template "forge/cards" .Cards}}{{template "forge/controls" .Controls}}</section>{{end}}`
)

// Panel is the whole section.
type Panel struct {
	Cards    Cards
	Controls Controls
}

var (
	set = template.Must(kit.Template("forge").Funcs(template.FuncMap{
		"text":  func(kind string, v any) msg.Key { return cmp.Or(texts[kind+"."+fmt.Sprint(v)], msg.ForgeUnknown) },
		"deref": func(n *int) int { return *n },
	}).Parse(card + cards + controls + section))
	sectionView  = ui.Register[Panel]("forge/section", set)
	cardsView    = ui.Register[Cards]("forge/cards", set)
	controlsView = ui.Register[Controls]("forge/controls", set)
)

// panel is the component's running state.
type panel struct {
	bind      *bind.Service
	forge     forge.Service
	sessions  session.Service
	worktrees func() (worktree.Service, bool)
	wake      wakers
	presses   throttle
	log       func(string, ...any)
}

// cards reads what the session works on.
func (p *panel) cards(ctx context.Context, sid session.ID) (Cards, error) {
	l, err := p.bind.ChangeRequests(ctx, sid)
	if err != nil {
		return Cards{}, err
	}
	c := Cards{Session: sid, Items: l.Items}
	for _, f := range l.Failures {
		c.Failures = append(c.Failures, Lookup{Repository: f.Repository.Path, Branch: f.Branch, Error: f.Err.Error()})
	}
	return c, nil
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
	c.Started, c.Busy, err = p.turns(ctx, sid)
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
