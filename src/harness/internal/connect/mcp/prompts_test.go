package mcp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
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

// DH-D-CONNECT-10 (C169), plan scenario "Prompt becomes a human command, not a
// tool": the stub runs as a real stdio child; its prompt review(file, focus?)
// is in the human command list as /mcp:stub:review with file required and focus
// optional, no prompt is a model tool, and running it sends the rendered text as
// the person's message. A prompt the server fails to render fails the command
// and sends nothing.
func TestPromptBecomesAHumanCommandOverStdio(t *testing.T) {
	root, svc, _ := promptEnv(t)
	confine(t, root, &approver{}, nil)
	ctx := context.Background()
	tab := scope.NewTable(root)
	reg := command.NewRegistry(tab)
	if _, err := command.Key.Provide(root, reg); err != nil {
		t.Fatal(err)
	}
	child, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{"stub": {Command: []string{stubmcp.Build(t)}}}})
	if err == nil {
		err = child.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	// Registered after Build's temporary directory, so the child exits first.
	t.Cleanup(child.Dispose)
	sc, err := tab.New(root, "agent-a")
	if err != nil {
		t.Fatal(err)
	}
	name := fleet.CommandName("stub", "review")
	eventually(t, "the prompt commands", func() bool {
		_, ok := reg.Lookup(sc.Key(), name)
		return ok
	})
	var listed []string
	for _, c := range reg.List(sc.Key()) {
		listed = append(listed, c.Name)
	}
	for _, want := range []string{"mcp:stub:greet", "mcp:stub:review", "mcp:stub:broken"} {
		if !slices.Contains(listed, want) {
			t.Fatalf("human command list %v lacks %s", listed, want)
		}
	}
	c, _ := reg.Lookup(sc.Key(), name)
	args := map[string]bool{}
	for f := range c.Args.Fields() {
		if f.Kind != "string" {
			t.Fatalf("argument %s is %q, want string", f.Path, f.Kind)
		}
		args[f.Path] = f.Required
	}
	if len(args) != 2 || !args["/file"] || args["/focus"] {
		t.Fatalf("review's arguments %v, want file required and focus optional", args)
	}
	full, deferred := declared(t, svc)
	if !slices.Contains(full, "mcp__stub__echo") {
		t.Fatalf("the server's tool is missing: %v", full)
	}
	for _, n := range append(full, deferred...) {
		if strings.Contains(n, "review") || strings.Contains(n, "greet") || strings.Contains(n, "broken") {
			t.Fatalf("a prompt reached the model as tool %q", n)
		}
	}

	h, err := session.NewService(root, memstore.New(), session.Config{}).Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s-stdio"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close(ctx) })
	inbox, err := agent.OpenInbox(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	target := command.Target{Agent: agent.Ref{Session: "s-stdio", Incarnation: 1}, Scope: sc.Key(), Log: h, Inbox: inbox, Owner: "alice"}
	alice := human.Actor{Channel: "cli", Name: "alice"}
	if _, err := reg.Execute(ctx, target, alice, "/"+name+` {"focus":"errors"}`); !errors.Is(err, command.ErrInvalid) {
		t.Fatalf("review without its required file: %v, want %v", err, command.ErrInvalid)
	}
	res, err := reg.Execute(ctx, target, alice, "/"+name+` {"file":"main.go"}`)
	if err != nil || res.Outcome != command.OutcomeOK {
		t.Fatalf("review: %+v, %v", res, err)
	}
	res, err = reg.Execute(ctx, target, alice, "/"+name+` {"file":"main.go","focus":"errors"}`)
	if err != nil || res.Outcome != command.OutcomeOK {
		t.Fatalf("review with focus: %+v, %v", res, err)
	}
	p := inbox.Pending(agent.ListNextTurn)
	want := []string{
		fleet.RenderPrompt("stub", "review", []conn.PromptMessage{{Role: "user", Block: conn.Block{Type: "text", Text: "Review main.go."}}}),
		fleet.RenderPrompt("stub", "review", []conn.PromptMessage{{Role: "user", Block: conn.Block{Type: "text", Text: "Review main.go. Focus on errors."}}}),
	}
	if len(p) != 2 {
		t.Fatalf("inbox %+v, want the two rendered prompts", p)
	}
	for i, m := range p {
		if m.By != "alice" || m.Source != agent.SourceCommand || m.Text != want[i] {
			t.Fatalf("message %d %+v, want %q sent by alice", i, m, want[i])
		}
	}

	res, err = reg.Execute(ctx, target, alice, "/"+fleet.CommandName("stub", "broken"))
	if err != nil || res.Outcome != command.OutcomeFailed || !strings.Contains(res.Detail, stubmcp.BrokenPromptError) {
		t.Fatalf("broken: %+v, %v; want a failed command naming the server's error", res, err)
	}
	if n := len(inbox.Pending(agent.ListNextTurn)); n != 2 {
		t.Fatalf("the failed prompt sent a message: %d pending", n)
	}
}
