package boot

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// DH-D-AGENT-9 (DH-ADR-AGENT-12): standing agents declared in a config layer's
// agent.driver entry start when the release process boots, through the
// registry, with no caller creating them; one whose start fails (a resume of a
// session that is not stored) does not stop the boot or its sibling.
func TestReleaseConfiguredAgentsStartAtBoot(t *testing.T) {
	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		t.Fatal(err)
	}
	var tree []loader.EntryOptions
	opts, homeDir := launchOptions(t, def, &tree)
	root := filepath.Dir(homeDir)
	workdir := filepath.Join(root, "work")
	temphome.Write(t, filepath.Join(workdir, ".keep"), "")
	requests := filepath.Join(root, "requests")
	temphome.Write(t, filepath.Join(requests, ".keep"), "")
	scenario := liveScenario(t, root, 0)

	owners := make(chan *cordis.Context, 1)
	probe := catalog.Item{Name: "x.owner", Component: cordis.Define("x.owner", func(ctx *cordis.Context, _ cordis.None) error {
		owners <- ctx
		return nil
	}, cordis.WithInject(agent.Agents.Name()))}
	if opts.Catalog, err = catalog.Build(opts.Catalog.Items(), []catalog.Item{probe}); err != nil {
		t.Fatal(err)
	}
	overlay := homeDir + "-standing.yml"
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
- id: agent.driver
  merge:
    agents:
      - label: standing
        start: resume-or-create
        dir: %s
        model: {route: replay, model: replay}
      - label: orphan
        start: resume
        session: ses_not_stored
`, quote(t, scenario), quote(t, requests), quote(t, workdir)))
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
	reg, err := agent.Agents.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	// The starts run in their own goroutines; nothing reports the last one.
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, ok := reg.Get("standing"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the configured agent never started:\n%s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, ok := reg.Get("ses_not_stored"); ok {
		t.Fatal("a resume of a session that is not stored started an agent")
	}
	if n := len(reg.List()); n != 1 {
		t.Fatalf("%d live agents, want the one configured agent", n)
	}
}
