package oar

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/oarstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// host is a composition root with what the boot provides: the launch data and the
// process registry.
func host(t *testing.T, safe bool) (*cordis.Context, *subprocess.Registry) {
	t.Helper()
	root, reg := cordis.New(), subprocess.NewRegistry()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	must(launch.DataKey.Provide(root, launch.Data{Home: temphome.New(t).Root(), Safe: safe}))
	must(launch.ProcessesKey.Provide(root, reg))
	return root, reg
}

// Through the real component, delegation tool and subagent manager: each instance
// registers under its name; one without Node fails its delegation alone, and the same
// host's next delegation runs, settling with its outcome and how it was confined.
//
//dsh:test DH-T-XHOOKS-10
func TestDelegationThroughTheManager(t *testing.T) {
	root, procs := host(t, false)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(root.Use(c, cordis.None{})).Wait())
	}
	must(0, must(root.Use(prompt.Component, prompt.Defaults())).Wait())
	opts := driver.FactoryOptions{Context: root}
	must(0, must(root.Inject([]string{tools.Key.Name(), prompt.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if opts.Tools, err = tools.Key.Get(c); err != nil {
			return err
		}
		if opts.Prompt, err = prompt.Key.Get(c); err != nil {
			return err
		}
		opts.Scopes, err = scope.TableKey.Get(c)
		return err
	})).Wait())
	const task = `{"description":"copy","prompt":"copy the file","wait":true}`
	tr := fakemodel.NewTransport(t,
		fakemodel.Calls(fakemodel.Tool("c1", "subagent_nonode", task)),
		fakemodel.Calls(fakemodel.Tool("c2", "subagent_oar", task)),
		fakemodel.Reply("ended"))
	models, reg := llm.New(llm.WithInterception(root)), agent.NewRegistry(root)
	fakemodel.Register(t, models, "r/oar", tr)
	sess := session.NewService(root, memstore.New(), session.Config{})
	opts.Models, opts.Sessions = models, sess
	must(reg.SetFactory(root, must(driver.NewFactory(opts))))
	must(agent.Agents.Provide(root, reg))
	must(session.Key.Provide(root, sess))
	must(subagent.Key.Provide(root, subagent.New(reg, subagent.WithInteractions(human.New()), subagent.WithSessions(sess),
		subagent.WithSandbox(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}))))

	seen := t.TempDir()
	good := stubConfig(t, oarstub.Script{Dir: seen, Texts: []oarstub.Text{{ID: "a", Text: "copied"}}})
	bad := stubConfig(t, oarstub.Script{})
	bad.Name, bad.Node = "nonode", filepath.Join(t.TempDir(), "no-such-node")
	for provider, c := range map[string]Config{"oar": good, "nonode": bad} {
		must(0, must(root.Use(Component, c)).Wait())
		r, ok := subagent.RunnerKey(provider).Lookup(root)
		if !ok || r.Provider() != provider || r.Capabilities() != (subagent.Capabilities{}) {
			t.Fatalf("the instance %s registered %v (%v); want a runner of that name that claims no capability", provider, r, ok)
		}
		must(0, must(root.Use(subagenttools.TargetComponent, subagenttools.Config{Instance: provider, Runner: provider})).Wait())
	}

	lead := must(reg.Create(root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: "r/oar"}, Cwd: t.TempDir()}))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	must(agent.Send(ctx, lead.Agent(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "copy the file"}))
	if err := tr.WaitRequests(ctx, 3); err != nil {
		t.Fatalf("the host did not go on after the delegations: %v", err)
	}
	log, done, err := sess.OpenRead(ctx, "lead")
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	var results []string
	for _, ev := range must(log.Read(ctx, 0, 0)) {
		if ev.Type() == event.ToolResult.Name() {
			results = append(results, ev.Raw())
		}
	}
	if len(results) != 2 {
		t.Fatalf("tool results %q; want one a call", results)
	}
	for i, want := range [][]string{
		{`"is_error":true`, string(subagent.CodeUnavailable), "Node.js was not found"},
		{`\"stop\":\"completed\"`, `\"confined\":\"by-product\"`, `\"answer\":\"copied\"`},
	} {
		for _, w := range want {
			if !strings.Contains(results[i], w) {
				t.Errorf("call c%d answered %s; want %s in it", i+1, results[i], w)
			}
		}
	}
	runs := map[string]subagent.Run{}
	for _, r := range must(subagent.ReadLedger(ctx, log)).Runs {
		runs[r.Provider] = r
	}
	if r := runs["oar"]; !r.Settled || r.Stop != subagent.StopCompleted || r.Confined != subagent.ConfinedByProduct || r.Cleanup != subagent.CleanupOK || r.ToolCall != "c2" {
		t.Errorf("the record of the run is %+v; want completed, by-product, cleaned up, for call c2", r)
	}
	if r := runs["nonode"]; !r.Settled || r.Stop == subagent.StopCompleted || !strings.Contains(r.Diagnostic, "Node.js was not found") {
		t.Errorf("the record of the run without Node is %+v", r)
	}
	if s, started := oarstub.Read(seen); !started || s.Prompt == nil || len(procs.Live()) != 0 {
		t.Errorf("the bridge saw %+v and left %d live children", s, len(procs.Live()))
	}
}

// What a run requires of its instance is checked as the component loads, and --safe
// leaves the provider out.
func TestComponentLoad(t *testing.T) {
	restricted := []string{"--permission-mode", "dontAsk"}
	for name, c := range map[string]struct {
		cfg  Config
		safe bool
		want string
	}{
		"no permission mode": {Config{Runtime: "claude"}, false, "allowPermissionBypass"},
		"over the cap":       {Config{Runtime: "claude", LaunchArgs: restricted, MaxDuration: 2 * time.Hour}, false, "cap of 1h0m0s"},
		"safe mode":          {Config{Runtime: "claude", LaunchArgs: restricted}, true, ""},
	} {
		root, _ := host(t, c.safe)
		f, err := root.Use(Component, c.cfg)
		if err == nil {
			err = f.Wait()
		}
		if (err != nil) != (c.want != "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: load = %v; want %q", name, err, c.want)
		}
		if _, ok := subagent.RunnerKey("oar").Lookup(root); ok {
			t.Errorf("%s: a runner was published", name)
		}
	}
}
