package composer

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/complete"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/modelpicker"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.composer"

// Key is the draft store.
var Key = cordis.NewServiceKey[*Store]("ui.composer")

// Commands are the keymap commands the composer registers in its scope: Enter
// sends, Shift+Enter breaks the line. Both can be rebound (Stage 3.8).
var Commands = []keys.Command{
	{ID: CommandSubmit, Label: msg.KeysComposerSubmit, Default: "Enter", Scope: Scope},
	{ID: CommandNewline, Label: msg.KeysComposerNewline, Default: "Shift+Enter", Scope: Scope},
}

// Component is ui.composer: it opens the draft store over the home database,
// provides it under Key and, as the session routes' drafts, under
// sessions.DraftsKey, registers Commands on ui.keys, composer.view,
// composer.draft and composer.module on host.web, the island <dsh-composer>
// and its Seat on ui.shell, and declares composer.controls (RegionControls)
// with the model picker in it. A running turn is read from the live agents.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := keys.Key.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	s, err := Open(ctx.Lifetime(), db)
	if err != nil {
		return err
	}
	for _, c := range Commands {
		if err := reg.Register(ctx, c); err != nil {
			return err
		}
	}
	status := func(c context.Context, id session.ID) (bool, string) {
		agents, ok := agent.Agents.Lookup(ctx)
		if !ok || agents == nil {
			return false, ""
		}
		return Running(c, agents, id)
	}
	picker := modelpicker.Deps{
		Catalogue: func() (*llm.Catalogue, bool) {
			c, ok := conversation.Key.Lookup(ctx)
			if !ok || c == nil || c.Catalogue() == nil {
				return nil, false
			}
			return c.Catalogue(), true
		},
		Runtime: func() (*llm.Runtime, bool) { return llm.RuntimeKey.Lookup(ctx) },
		Agents:  func() (agent.Registry, bool) { return agent.Agents.Lookup(ctx) },
		Sessions: func() (modelpicker.Reader, bool) {
			sv, ok := session.Key.Lookup(ctx)
			if !ok || sv == nil {
				return nil, false
			}
			return sv, true
		},
		Log: ctx.Logger().Errorf,
	}
	// composer.controls is a region of its own (P-35): the model picker is its
	// first contribution, and any component adds its control after it.
	if err := DeclareControls(ctx, sh); err != nil {
		return err
	}
	if err := sh.Contribute(ctx, PickerSeat(picker)); err != nil {
		return err
	}
	controls := RegionOf(sh)
	if _, err := routes.Handle(ctx, Routes(s, status, controls, sh, ctx.Logger().Errorf)...); err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, modelpicker.Routes(picker)...); err != nil {
		return err
	}
	if err := sh.AddIsland(ctx, Island()); err != nil {
		return err
	}
	if _, err := routes.Scripts(ctx, Libraries()...); err != nil {
		return err
	}
	if err := sh.Contribute(ctx, shell.Permitted(ctx, "session.prompt", Seat(s, status, controls, sh))); err != nil {
		return err
	}
	if _, err := sessions.DraftsKey.Provide(ctx, Hook{s}); err != nil {
		return err
	}
	// The "/" and "@" menus of the island: the registry, with the host's own
	// sources (skills, files, sessions) registered for this component's life.
	cr := complete.New(complete.DefaultConfig)
	for _, src := range sessions.TreeSources(ctx) {
		if err := cr.Register(ctx, src); err != nil {
			return err
		}
	}
	if _, err := complete.Key.Provide(ctx, cr); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(kv.DBKey.Name(), web.Key.Name(), keys.Key.Name(), shell.Key.Name()))

// RegionControls is composer.controls (ui-chat.md §3 and §6.1): the
// per-session controls beside Send, a List region the composer declares and
// any component contributes to, drawn for the composer's session (its Scope's
// Session). The model picker is its first entry (PickerSeat, Order 10).
const RegionControls = "composer.controls"

// ControlsRegion is composer.controls as Component declares it.
func ControlsRegion() shell.Region {
	return shell.Region{Name: RegionControls, Kind: shell.List,
		Doc: "the per-session controls beside the composer's Send button; Scope.Session is the composer's session"}
}

// DeclareControls declares composer.controls on sh as an effect of ctx.
func DeclareControls(ctx *cordis.Context, sh shell.Shell) error {
	return sh.Declare(ctx, ControlsRegion())
}

// PickerSeat is d's model picker as composer.controls' contribution (Order
// 10). A picker that cannot be drawn is left to load in its place, so the
// region's other controls do not take its place from it.
func PickerSeat(d modelpicker.Deps) shell.Contribution {
	pick := Picker(d)
	return shell.Contribution{Region: RegionControls, ID: modelpicker.Route, Order: 10,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			if h := pick(ctx, rq, session.ID(sc.Session), rq.FormToken); !h.IsZero() {
				return h, nil
			}
			return pickerLoad.HTML(rq, Form{Session: session.ID(sc.Session)})
		}}
}

// RegionOf is composer.controls drawn from sh's contributions for the form's
// session and its token: what Seat and composer.view put in the composer.
func RegionOf(sh shell.Shell) Controls {
	return func(ctx context.Context, env ui.Req, id session.ID, token string) ui.SafeHTML {
		env.FormToken = token
		return sh.RenderRegion(ctx, env, RegionControls, shell.Scope{Session: string(id)}, ui.SafeHTML{})
	}
}

// Picker is composer.controls as d's model picker; a picker that cannot be
// drawn is left to load (its route then answers the failure).
func Picker(d modelpicker.Deps) Controls {
	return func(ctx context.Context, env ui.Req, id session.ID, token string) ui.SafeHTML {
		p, err := d.Picker(ctx, id, token, "")
		if err != nil {
			return ui.SafeHTML{}
		}
		h, err := modelpicker.HTML(env, p)
		if err != nil {
			if d.Log != nil {
				d.Log("composer: model picker: %v", err)
			}
			return ui.SafeHTML{}
		}
		return h
	}
}

// Hook is s as the session routes' drafts.
type Hook struct{ S *Store }

// Sent clears the draft that carried requestID at revision rev (Store.Clear).
func (h Hook) Sent(ctx context.Context, who access.Principal, id session.ID, requestID string, rev uint64) error {
	_, err := h.S.Clear(ctx, who, id, requestID, rev)
	return err
}

// Attached lists the uploaded file on the draft.
func (h Hook) Attached(ctx context.Context, who access.Principal, id session.ID, ref, name string) error {
	_, err := h.S.Attach(ctx, who, id, Attachment{Ref: ref, Name: name})
	return err
}

// Staged is what the draft carrying requestID at rev lists; none when the
// stored draft is another.
func (h Hook) Staged(ctx context.Context, who access.Principal, id session.ID, requestID string, rev uint64) ([]sessions.Attachment, error) {
	d, err := h.S.Get(ctx, who, id)
	if err != nil || d.RequestID != requestID || d.Rev != rev {
		return nil, err
	}
	out := make([]sessions.Attachment, 0, len(d.Attachments))
	for _, a := range d.Attachments {
		out = append(out, sessions.Attachment{Ref: a.Ref, Name: a.Name})
	}
	return out, nil
}

// waitingWindow is the page size Running reads the log in, backwards from its
// end, for the message a turn answers.
const waitingWindow = 64

// Running reports whether the live agent of id runs a turn, and then the text
// of the latest user message of its session.
func Running(ctx context.Context, agents agent.Registry, id session.ID) (bool, string) {
	a, ok := agents.Get(id)
	if !ok || a.Status() != agent.StatusRunning {
		return false, ""
	}
	return true, waitingText(ctx, a.Session())
}

// waitingText is the text of the latest user message of rs. It reads rs a
// page of waitingWindow events at a time, backwards from its end, so a turn of
// any length keeps the message it answers; "" for none or a failed read.
func waitingText(ctx context.Context, rs session.ReadSession) string {
	for end := rs.Len(); end > 0; {
		from := session.Offset(0)
		if end > waitingWindow {
			from = end - waitingWindow
		}
		evs, err := rs.Read(ctx, from, int(end-from))
		if err != nil {
			return ""
		}
		for i := len(evs) - 1; i >= 0; i-- {
			if t, ok := userText(evs[i]); ok {
				return t
			}
		}
		end = from
	}
	return ""
}

// userText is the shown text of a user message event.
func userText(ev event.Event) (string, bool) {
	if ev.Type() != event.UserMessage.Name() {
		return "", false
	}
	p, err := event.UserMessage.As(ev)
	if err != nil {
		return "", false
	}
	if p.Display != "" {
		return p.Display, true
	}
	for _, b := range p.Message.Blocks() {
		if b.Text != nil && b.Text.Text != "" {
			return b.Text.Text, true
		}
	}
	return "", false
}
