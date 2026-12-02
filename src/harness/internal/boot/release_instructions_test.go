package boot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
)

// K13, G6 of DSH-M2-GAPS: in one release process (the release catalogue, no
// build tags) one live agent bound to the standard preset runs two turns on a
// replay route. Turn one's request (requests/000.json) carries AGENTS.md; the
// file is then rewritten outside the agent, and turn two's request (001.json)
// of the same agent carries the edited text, which only util.watch reports.
// The agents home is set in the preset child's config and that value is read.
func TestReleaseLiveAgentSeesAnExternalInstructionEdit(t *testing.T) {
	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		t.Fatal(err)
	}
	var tree []loader.EntryOptions
	opts, homeDir := launchOptions(t, def, &tree)
	root := filepath.Dir(homeDir)
	workdir := filepath.Join(root, "work")
	agentsMD := filepath.Join(workdir, "AGENTS.md")
	temphome.Write(t, agentsMD, "T1: always answer in haiku.\n")
	agentsHome := filepath.Join(root, "agents")
	temphome.Write(t, filepath.Join(agentsHome, "AGENTS.md"), "CONFIGURED-AGENTS-HOME\n")
	requests := filepath.Join(root, "requests")
	temphome.Write(t, filepath.Join(requests, ".keep"), "")
	scenario := liveScenario(t, root, 2)

	owners := make(chan *cordis.Context, 1)
	probe := catalog.Item{Name: "x.owner", Component: cordis.Define("x.owner", func(ctx *cordis.Context, _ cordis.None) error {
		owners <- ctx
		return nil
	}, cordis.WithInject(agent.Agents.Name(), agentpreset.Key.Name(), session.Key.Name(), watch.Key.Name()))}
	if opts.Catalog, err = catalog.Build(opts.Catalog.Items(), []catalog.Item{probe}); err != nil {
		t.Fatal(err)
	}
	overlay := homeDir + "-live.yml"
	temphome.Write(t, overlay, fmt.Sprintf(`- insert:
    - id: replay
      name: llm.replay
      config:
        scenario: %s
        requests: %s
        route: replay
        model: replay
    - id: owner
      name: x.owner
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
      context.instructions:
        config:
          agentsHome: %s
`, quote(t, scenario), quote(t, requests), quote(t, agentsHome)))
	opts.Request.Overlays = append(opts.Request.Overlays, overlay)

	app := launch.NewApp()
	var stderr testkit.Buffer
	opts.App, opts.Stderr = app, &stderr
	in, w := io.Pipe()
	t.Cleanup(func() { w.Close() })
	opts.Stdio = &launch.Stdio{In: in, Out: io.Discard}
	done := runJoined(t, app, func() int { return Process(context.Background(), opts) })
	defer func() {
		app.Stop(launch.Completed, output.OK)
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			t.Errorf("headless did not stop:\n%s", stderr.String())
		}
	}()
	var owner *cordis.Context
	select {
	case owner = <-owners:
	case status := <-done:
		t.Fatalf("headless ended with %d before the probe mounted:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("the probe never mounted:\n%s", stderr.String())
	}
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("headless ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("headless never reached ready:\n%s", stderr.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	a := liveAgent(t, ctx, owner, workdir)
	// A watch of our own on AGENTS.md, on the same util.watch service the
	// instruction chain uses, reports the external edit once it has settled.
	watcher, err := watch.Key.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	changed := make(chan error, 1)
	wh, err := watcher.Watch(owner, watch.Target{Path: agentsMD, Settle: 2 * time.Second}, func(err error) {
		select {
		case changed <- err:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer wh.Close()
	turn := func(n int, text string) string {
		t.Helper()
		if _, err := agent.Send(ctx, a, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, By: "test", Text: text}); err != nil {
			t.Fatalf("turn %d: %v", n, err)
		}
		p := filepath.Join(requests, fmt.Sprintf("%03d.json", n-1))
		for {
			if err := agent.WaitIdle(ctx, a); err != nil {
				t.Fatalf("turn %d: %v\n%s", n, err, stderr.String())
			}
			if b, err := os.ReadFile(p); err == nil {
				return string(b)
			}
			select {
			case <-ctx.Done():
				t.Fatalf("turn %d wrote no %s:\n%s", n, p, stderr.String())
			case <-time.After(50 * time.Millisecond):
			}
		}
	}

	r := turn(1, "hello")
	for _, want := range []string{"<instructions>", "T1: always answer in haiku.", "CONFIGURED-AGENTS-HOME"} {
		if !strings.Contains(r, want) {
			t.Fatalf("turn one's request lacks %q:\n%s", want, r)
		}
	}
	temphome.Write(t, agentsMD, "T2: answer in prose, at length.\n")
	// The chain's watch settles (100 ms by default) and marks the chain; ours
	// settles 2s after the same edit, so the next request waits well past it.
	select {
	case err := <-changed:
		if err != nil {
			t.Fatalf("the watch of AGENTS.md failed: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("util.watch never reported the AGENTS.md edit:\n%s", stderr.String())
	}
	r = turn(2, "again")
	if !strings.Contains(r, "T2: answer in prose, at length.") {
		t.Fatalf("turn two's request lacks the edited AGENTS.md:\n%s", r)
	}
	if _, err := os.Stat(filepath.Join(requests, "002.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("two turns made a third request (%v)", err)
	}
}

// liveAgent creates an agent in workdir on the replay route and binds it to the
// standard preset in its Setup, as the headless carrier does.
func liveAgent(t *testing.T, ctx context.Context, owner *cordis.Context, workdir string) agent.Agent {
	t.Helper()
	agents, err := agent.Agents.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	presets, err := agentpreset.Key.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := session.Key.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	h, err := agents.Create(owner, agent.CreateOptions{
		Session: "ses_live0000000000000000000000000001", Preset: agentpreset.Standard, Cwd: workdir,
		Model: agent.ModelSelection{Route: "replay", Model: "replay"},
		Setup: func(sc *cordis.Context, a agent.Agent) (func() error, error) {
			s, live := sessions.Get(a.Ref().Session)
			own, ok := a.(interface{ OwnScope() *scope.Scope })
			if !ok || !live {
				return nil, errors.New("the agent's scope or session cannot be bound")
			}
			_, err := presets.Bind(ctx, agentpreset.Target{Session: s, Scope: own.OwnScope(), Owner: sc}, agentpreset.Standard, agentpreset.CauseCreate)
			return nil, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Dispose(context.Background()) })
	return h.Agent()
}

// liveScenario writes an authored replay scenario of n text answers under dir
// and returns its path.
func liveScenario(t *testing.T, dir string, n int) string {
	t.Helper()
	sc := filepath.Join(dir, "scenario")
	temphome.Write(t, filepath.Join(sc, "scenario.json"), `{"profile":"headless","input":"hello","recording":"authored","route":"replay","model":"replay"}`+"\n")
	log := `{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}` + "\n"
	for i := 1; i <= n; i++ {
		log += fmt.Sprintf(`{"seq":%d,"time":"<time>","type":"assistant/message","pv":4,"op":1,"data":"{\"message\":{\"blocks\":[{\"kind\":\"text\",\"text\":{\"text\":\"noted\"}}],\"id\":\"<msg:%d>\",\"role\":\"assistant\"},\"request_digest\":\"<digest:%d>\",\"served_by\":\"replay\"}"}`, i-1, i, i) + "\n"
	}
	temphome.Write(t, filepath.Join(sc, "session.jsonl"), log)
	return sc
}

// quote is s as a JSON string, which is also a YAML scalar.
func quote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
