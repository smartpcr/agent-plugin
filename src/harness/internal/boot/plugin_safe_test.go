package boot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	pluginstool "github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
)

// P-29, extensions.md §8 item 2, DH-ADR-BOOT-12: a --safe launch of the
// base-stacked web profile disables the plugins group, base's plugin.host with
// it, so no plugin.Service is in scope. plugin_manager, mounted outside that
// group, still refuses an attach for a session bound to the owner's answerer
// with plugin/safe-mode -- not plugin/unavailable -- before any consent or copy:
// the answerer was asked nothing, <home>/plugins/attached holds nothing, and
// the session log has no plugin-host/attached.
func TestSafeLaunchRefusesAttachAsSafeMode(t *testing.T) {
	var def profile.Definition
	for _, d := range profile.Definitions() {
		if d.Name == profile.Web {
			def = d
		}
	}
	homeDir := shortHome(t)
	if err := home.Ensure(home.New(homeDir)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	scratch := stubSource(t)

	type found struct {
		tools    tools.Service
		hosted   bool
		sessions session.Service
		who      agent.Ref
	}
	got := make(chan found, 1)
	var asks atomic.Int32
	probe := catalog.Item{Name: "x.safe-attach-probe", Component: cordis.Define("x.safe-attach-probe", func(c *cordis.Context, _ cordis.None) error {
		ts, err := tools.Key.Get(c)
		if err != nil {
			return err
		}
		sessions, err := session.Key.Get(c)
		if err != nil {
			return err
		}
		reg, err := human.Key.Get(c)
		if err != nil {
			return err
		}
		s, err := sessions.Create(context.Background(), c, session.CreateOptions{})
		if err != nil {
			return err
		}
		who := agent.Ref{Session: s.ID(), Incarnation: 1}
		if _, err := reg.RegisterAnswerer(c, "x.owner", askCounter{reg, &asks}); err != nil {
			return err
		}
		if _, err := reg.Bind(c, who, human.Binding{Channel: "x.owner"}); err != nil {
			return err
		}
		_, hosted := plugin.Key.Lookup(c)
		select {
		case got <- found{tools: ts, hosted: hosted, sessions: sessions, who: who}:
		default:
		}
		return nil
	}, cordis.WithInject(tools.Key.Name(), session.Key.Name(), human.Key.Name()))}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{fakeRouteItem(t), probe})...)
	if err != nil {
		t.Fatal(err)
	}
	// The probe and plugin_manager sit at the top level, outside the plugins
	// group --safe disables.
	overlay := filepath.Join(filepath.Dir(homeDir), "route.yml")
	temphome.Write(t, overlay, routeOverlay(def.Name)+"- insert:\n    - id: probe\n      name: x.safe-attach-probe\n"+
		"    - id: plugin-manager\n      name: "+plugins.ToolComponent+"\n")
	var tree []loader.EntryOptions
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts := Options{
		Request: launch.Request{Args: []string{"dsh", def.Name}, Cwd: filepath.Dir(homeDir), Home: homeDir,
			Profile: def.Name, Safe: true, Overlays: []string{overlay}},
		Profile: def, Catalog: cat, Steps: composedSteps{tree: &tree}, App: app, Stderr: &stderr,
	}
	done := runJoined(t, app, func() int { return Process(ctx, opts) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("web --safe ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("web --safe never reached ready:\n%s", stderr.String())
	}
	var p found
	select {
	case p = <-got:
	case <-time.After(10 * time.Second):
		t.Fatalf("no probe at the top level; entries %v:\n%s", entryIDs(tree), stderr.String())
	}
	i := slices.IndexFunc(tree, func(e loader.EntryOptions) bool { return e.ID == plugins.Group })
	if i < 0 || !tree[i].Disabled {
		t.Fatalf("the --safe tree's %s group is not disabled: entries %v", plugins.Group, entryIDs(tree))
	}
	if p.hosted {
		t.Fatal("a plugin.Service is in scope of a --safe launch")
	}

	v, err := p.tools.Resolve(ctx, tools.Target{Agent: p.who})
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"action": "attach", "dir": scratch})
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	res, err := p.tools.ExecuteBatch(callCtx, tools.Batch{View: v, Log: discard{}, Origin: tools.OriginUser,
		Calls: []tools.CallRequest{{ID: "c1", Name: pluginstool.ToolName, Arguments: string(args)}}})
	cancel()
	v.Release()
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Results[0]; !r.IsError || !strings.Contains(r.Text, plugin.ReasonSafeMode) || strings.Contains(r.Text, plugin.ReasonUnavailable) {
		t.Fatalf("attach in a --safe launch: %+v, want %s", r, plugin.ReasonSafeMode)
	}
	if n := asks.Load(); n != 0 {
		t.Fatalf("the owner was asked %d times, want none", n)
	}
	if es, err := os.ReadDir(filepath.Join(homeDir, "plugins", "attached")); err == nil && len(es) > 0 {
		t.Fatalf("<home>/plugins/attached holds %d entries, want none", len(es))
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	log, ok := p.sessions.Get(p.who.Session)
	if !ok {
		t.Fatalf("session %s is gone", p.who.Session)
	}
	evs, err := log.Read(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(evs, func(e event.Event) bool { return e.Type() == host.AttachedType.Name() }) {
		t.Fatal("the session log has plugin-host/attached")
	}
	app.Stop(launch.Completed, output.OK)
	if status := <-done; status != output.OK {
		t.Errorf("web --safe stopped with %d:\n%s", status, stderr.String())
	}
}
