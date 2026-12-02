package team

import (
	"context"
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Name is the board component's catalogue name.
const Name = "team.board"

// Key is the board service (subagent-team.md "Services": team.Key).
var Key = cordis.NewServiceKey[*Board](Name)

// DefaultMaxTasks is Config.MaxTasks' default.
const DefaultMaxTasks = 256

// Config is team.board's configuration (UP-CFG-dsh-agent-team).
type Config struct {
	// MaxTasks bounds the live tasks of one board; 0 is DefaultMaxTasks.
	MaxTasks int `json:"maxTasks,omitempty"`
	// DefaultEnabled saves team mode on as the initial selection of every
	// root created while the component is loaded (a new session or a fork;
	// never a subagent, which shares its root's). A resumed root keeps the
	// selection it has.
	DefaultEnabled bool `json:"defaultEnabled,omitempty"`
	// ReleaseOnOwnerFailure, on unless set false, releases the tasks of an
	// owner whose latest run settled as anything but completed: at each
	// settlement, and at the first read of a resumed root.
	ReleaseOnOwnerFailure *bool `json:"releaseOnOwnerFailure,omitempty"`
}

// ConfigPrincipal is the actor of a selection DefaultEnabled saved.
const ConfigPrincipal = "config:" + Name

// Component is team.board: the board over the session service, its actors
// and owners checked against the delegation tree of subagent.Key. When the
// fold registry is mounted the teamBoard fold is registered in it.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	s, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	rt, err := subagent.Key.Get(ctx)
	if err != nil {
		return err
	}
	if v, ok := views.Key.Lookup(ctx); ok {
		if _, err := views.Ensure(v, BoardView()); err != nil {
			return err
		}
	}
	b := NewBoard(s, func(ctx context.Context, root session.ID) ([]subagent.Member, error) {
		return rt.Tree(ctx, root)
	})
	b.maxTasks = c.MaxTasks
	if c.ReleaseOnOwnerFailure == nil || *c.ReleaseOnOwnerFailure {
		b.ReleasingOnOwnerFailure()
		if _, err := session.Committed.On(ctx, func(_ *cordis.Context, a session.CommittedArgs) error {
			return Settle(context.Background(), b, a)
		}); err != nil {
			return err
		}
	}
	if c.DefaultEnabled {
		if _, err := session.Created.On(ctx, func(_ *cordis.Context, a session.CreatedArgs) error {
			return SeedMode(context.Background(), a.Session)
		}); err != nil {
			return err
		}
	}
	_, err = Key.Provide(ctx, b)
	return err
}, cordis.WithInject(session.Key.Name(), subagent.Key.Name()))

// SeedMode saves team mode on as the initial selection of the new root s; a
// subagent is skipped. A failure vetoes the session's publication, so no root
// starts with a mode other than the configured one.
func SeedMode(ctx context.Context, s session.Session) error {
	if s.Header().Origin == "subagent" {
		return nil
	}
	d, err := ModeType.Draft(Mode{On: true, Actor: Actor{Principal: ConfigPrincipal}})
	if err != nil {
		return err
	}
	if _, err := s.Append(ctx, d); err != nil {
		return fmt.Errorf("team.board: saving the default team mode of %s: %w", s.ID(), err)
	}
	return nil
}

// Settle runs the release derivation when a is a subagent/settled committed
// to a root's ledger; any other event is ignored.
func Settle(ctx context.Context, b *Board, a session.CommittedArgs) error {
	if a.Event.Type() != subagent.SettledType.Name() {
		return nil
	}
	l, err := subagent.ReadLedger(ctx, a.Session)
	if err != nil {
		b.Rederive(a.Session.ID())
		return fmt.Errorf("team.board: reading the ledger of %s: %w", a.Session.ID(), err)
	}
	_, err = b.ReleaseFailedOwners(ctx, a.Session.ID(), l)
	return err
}

// Item is the team.board catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
