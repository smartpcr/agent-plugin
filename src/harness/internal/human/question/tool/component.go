package tool

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// ComponentName is the catalogue name of Component (interaction-credentials.md
// §5: the service and the tool are separate components).
const ComponentName = "tool.ask-user"

// Component is tool.ask-user: it registers ask_user_question in the tool
// registry (tools.Key) of its scope. The question service (question.Key), the
// session service (session.Key) and the agent registry (agent.Agents) are looked
// up at each call, not injected, so a tree without a question service still
// builds its agents and the call reports that no service is mounted.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = reg.Register(ctx, declareLive(ctx))
	return err
}, cordis.WithInject(tools.Key.Name()))

// Item is the tool.ask-user catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: ComponentName, Component: Component, Config: reflect.TypeFor[cordis.None]()}
}

// declareLive is the declaration over the services ctx looks up at call time.
func declareLive(ctx *cordis.Context) *tools.Declaration {
	return tools.Define(tools.Spec[In, Out]{
		Name: Name,
		Description: "Ask the user a question. With wait, block until the answer or the deadline; " +
			"otherwise continue at once: a late answer arrives as a user message naming this call.",
		Run: func(c context.Context, in In, run tools.Run) (Out, error) {
			svc, _ := question.Key.Lookup(ctx)
			return Run(c, svc, LiveResolver(ctx), in, run)
		},
		Effects: []tools.Effect{tools.EffectSession},
	})
}

// LiveResolver resolves an agent through the tree's agent registry and session
// service: its session is the question's log and its own inbox takes a late
// answer.
func LiveResolver(ctx *cordis.Context) Resolver {
	return func(ref agent.Ref) (question.Log, question.Inbox, error) {
		agents, ok := agent.Agents.Lookup(ctx)
		if !ok || agents == nil {
			return nil, nil, errors.New("no agent registry is mounted")
		}
		a, err := agents.Resolve(ref)
		if err != nil {
			return nil, nil, err
		}
		inbox, ok := agent.InboxOf(a)
		if !ok {
			return nil, nil, fmt.Errorf("agent %s keeps no inbox", ref.Session)
		}
		sessions, ok := session.Key.Lookup(ctx)
		if !ok || sessions == nil {
			return nil, nil, errors.New("no session service is mounted")
		}
		s, ok := sessions.Get(ref.Session)
		if !ok {
			return nil, nil, fmt.Errorf("session %s is not live", ref.Session)
		}
		return s, inbox, nil
	}
}
