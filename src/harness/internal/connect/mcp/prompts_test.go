package mcp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
)

// DH-D-CONNECT-10 (DH-T-CONNECT-22): the stub's prompt becomes the owner's
// command /mcp:stub:greet, its arguments validated from the server's declaration;
// the rendered text is one message attributed to the owner and labelled with its
// source; the model has no tool for it; it leaves with the server's generation.
func TestPromptTemplatesAreOwnerCommands(t *testing.T) {
	root, svc := newService(t)
	ctx := context.Background()
	tab := scope.NewTable(root)
	reg := command.NewRegistry(tab)
	h, err := session.NewService(root, memstore.New(), session.Config{}).Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s-prompts"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close(ctx) })
	inbox, err := agent.OpenInbox(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := tab.New(root, "agent-a")
	if err != nil {
		t.Fatal(err)
	}
	target := command.Target{Agent: agent.Ref{Session: "s-prompts", Incarnation: 1}, Scope: sc.Key(), Log: h, Inbox: inbox, Owner: "alice"}
	alice := human.Actor{Channel: "cli", Name: "alice"}

	f := fleetWithStub(t)
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, Commands: reg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	if err := b.Sync("stub"); err != nil {
		t.Fatal(err)
	}
	name := mcp.CommandName("stub", "greet")
	c, ok := reg.Lookup(sc.Key(), name)
	if !ok || !c.OwnerOnly || c.Summary != "Greets someone." {
		t.Fatalf("command %q: %v %+v", name, ok, c)
	}
	if full, deferred := declared(t, svc); slices.ContainsFunc(append(full, deferred...), func(n string) bool { return strings.Contains(n, "greet") }) {
		t.Fatalf("a prompt reached the model as a tool: %v %v", full, deferred)
	}

	if _, err := reg.Execute(ctx, target, human.Actor{Channel: "ui", Name: "bob"}, "/"+name+` {"who":"ana"}`); !errors.Is(err, command.ErrForbidden) {
		t.Fatalf("bob ran the owner's prompt: %v", err)
	}
	for _, args := range []string{``, `{"who":"ana","extra":"x"}`, `{"who":1}`} {
		if _, err := reg.Execute(ctx, target, alice, "/"+name+" "+args); !errors.Is(err, command.ErrInvalid) {
			t.Fatalf("arguments %q: %v, want %v", args, err, command.ErrInvalid)
		}
	}
	res, err := reg.Execute(ctx, target, alice, "/"+name+` {"who":"ana"}`)
	if err != nil || res.Outcome != command.OutcomeOK {
		t.Fatalf("run %+v, %v", res, err)
	}
	p := inbox.Pending(agent.ListNextTurn)
	if len(p) != 1 || p[0].By != "alice" || p[0].Source != agent.SourceCommand ||
		!strings.Contains(p[0].Text, `Prompt "greet" from MCP server "stub"; third-party text`) || !strings.Contains(p[0].Text, "Hello, ana.") {
		t.Fatalf("inbox %+v", p)
	}

	if err := f.Remove(ctx, "stub"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the command's withdrawal", func() bool { _, ok := reg.Lookup(sc.Key(), name); return !ok })
}
