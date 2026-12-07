//go:build testhook

package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// TestSessionsName is the catalogue name of the testhook sessions item: once
// loaded beside host.conversation it creates one session per prompt in
// Workspace, as a browser's session.create and session.prompt would, and writes
// TestSessionLine, the session's id and the prompt's index on standard error.
// A built-binary test thereby has a web host holding sessions, idle or mid-turn
// (a model that never finishes), without signing in. No release build carries
// the tag.
const TestSessionsName = "host.testkit-sessions"

// TestSessionLine prefixes each line the item writes: "<prefix> <index> <id>".
const TestSessionLine = "testkit-session:"

// TestSessionsConfig names the workspace, the route the sessions use (with the
// kit's model) and the prompts, one session each.
type TestSessionsConfig struct {
	Workspace string   `json:"workspace"`
	Route     string   `json:"route"`
	Prompts   []string `json:"prompts"`
}

var testSessions = cordis.Define(TestSessionsName, func(ctx *cordis.Context, cfg TestSessionsConfig) error {
	cmds, err := conversation.Key.Get(ctx)
	if err != nil {
		return err
	}
	// The sessions are made after the load, so the host's other entries are in.
	life := ctx.Lifetime()
	go func() {
		for i, p := range cfg.Prompts {
			id, err := testSession(life, cmds, cfg, p)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s %d failed: %v\n", TestSessionLine, i, err)
				return
			}
			fmt.Fprintf(os.Stderr, "%s %d %s\n", TestSessionLine, i, id)
		}
	}()
	return nil
}, cordis.WithInject(conversation.Key.Name()))

func testSession(ctx context.Context, cmds conversation.Commands, cfg TestSessionsConfig, prompt string) (string, error) {
	sel := agent.ModelSelection{Route: vocab.RouteID(cfg.Route), Model: model.ModelName}
	// The route's item, and the agent factory that fills the session's seat, may
	// load after this one: either not available yet is asked for again for a while.
	var c conversation.Created
	var err error
	for deadline := time.Now().Add(30 * time.Second); ; {
		c, err = cmds.Create(ctx, conversation.CreateRequest{Workspace: cfg.Workspace, Model: sel})
		if err == nil || !notLoadedYet(err) || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err != nil {
		return "", err
	}
	if _, err := cmds.Prompt(ctx, conversation.PromptRequest{Session: c.Session, RequestID: "testkit-" + string(c.Session), Text: prompt}); err != nil {
		return "", err
	}
	return string(c.Session), nil
}

// notLoadedYet reports whether err is a create refused only because an entry it
// needs has not loaded yet: the route's model, the agent factory, or the agent
// preset (the preset registry declares its presets once its own entry loads,
// in no order promised against this one). A preset that is really missing still
// fails, at the caller's deadline, with the same error.
func notLoadedYet(err error) bool {
	var ce *conversation.Error
	return errors.As(err, &ce) && ce.Code == conversation.CodeModelUnavailable ||
		errors.Is(err, agent.ErrNoFactory) || errors.Is(err, agentpreset.ErrNotFound)
}

func init() {
	extra = append(extra, catalog.Item{Name: TestSessionsName, Component: testSessions, Config: reflect.TypeFor[TestSessionsConfig]()})
}
