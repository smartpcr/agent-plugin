package team

import (
	"context"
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

// Config is team.board's configuration.
type Config struct {
	// MaxTasks bounds the live tasks of one board; 0 is DefaultMaxTasks.
	MaxTasks int `json:"maxTasks,omitempty"`
}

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
	_, err = Key.Provide(ctx, b)
	return err
}, cordis.WithInject(session.Key.Name(), subagent.Key.Name()))

// Item is the team.board catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
