package boot

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	fstools "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/tools"
)

// DH-D-AGENT-9 (DH-ADR-AGENT-12): standing agents declared in a config layer's
// agent.driver entry start when the release process is ready, through the
// registry, with no caller creating them, each bound to its preset: one naming
// none gets the default (standard), one naming a layer-declared preset gets
// that preset's children (fs.tools' read in its tool view). A start that fails,
// a resume of a session that is not stored or a preset that does not exist,
// leaves no agent, is notified as driver.StartFailed and does not stop the boot
// or its siblings. A resumed agent is bound to the preset its session records
// (kit), not the one its entry names.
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
	failed := make(chan driver.StartFailedNotice, 4)
	// The probe mounts before the launch is ready, so its listener is in place
	// before the configured agents start.
	probe := catalog.Item{Name: "x.owner", Component: cordis.Define("x.owner", func(ctx *cordis.Context, _ cordis.None) error {
		if _, err := driver.StartFailed.On(ctx, func(_ *cordis.Context, n driver.StartFailedNotice) error {
			failed <- n
			return nil
		}); err != nil {
			return err
		}
		sessions, err := session.Key.Get(ctx)
		if err != nil {
			return err
		}
		h, err := sessions.Create(ctx.Lifetime(), nil, session.CreateOptions{Header: session.Header{ID: "ses_kept", Preset: "kit", Cwd: workdir}})
		if err != nil {
			return err
		}
		if err := h.Close(ctx.Lifetime()); err != nil {
			return err
		}
		owners <- ctx
		return nil
	}, cordis.WithInject(agent.Agents.Name(), agentpreset.Key.Name(), tools.Key.Name(), session.Key.Name()))}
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
    - id: preset.kit
      name: agent.preset
      config:
        id: kit
        name: Kit
        description: A standing agent's kit.
        children:
          fs.tools: {}
- id: agent.driver
  merge:
    agents:
      - label: standing
        start: resume-or-create
        dir: %[4]s
        model: {route: replay, model: replay}
      - label: worker
        start: fresh
        preset: kit
        dir: %[4]s
        model: {route: replay, model: replay}
      - label: kept
        start: resume
        session: ses_kept
        preset: standard
      - label: orphan
        start: resume
        session: ses_not_stored
      - label: lost
        start: fresh
        preset: no-such-preset
        dir: %[4]s
        model: {route: replay, model: replay}
`, quote(t, scenario), quote(t, requests), quote(t, workdir), quote(t, workdir)))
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
	presets, err := agentpreset.Key.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	ts, err := tools.Key.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	notices := map[string]driver.StartFailedNotice{}
	for len(notices) < 2 {
		select {
		case n := <-failed:
			notices[n.Label] = n
		case <-time.After(60 * time.Second):
			t.Fatalf("StartFailed notices %+v, want orphan and lost:\n%s", notices, stderr.String())
		}
	}
	if n := notices["orphan"]; n.Session != "ses_not_stored" || n.Err == nil {
		t.Errorf("orphan's notice %+v", n)
	}
	if n := notices["lost"]; n.Err == nil || !strings.Contains(n.Err.Error(), "no-such-preset") {
		t.Errorf("lost's notice %+v, want its unknown preset", n)
	}
	// The successful starts end before or after the failures; nothing reports
	// the last one.
	// A shortfall is reported below by the agent that never started.
	lctx, lcancel := context.WithTimeout(context.Background(), 30*time.Second+20*time.Millisecond) // the old deadline plus its poll sleep
	defer lcancel()
	_ = procwait.Poll(lctx, func() bool { return len(reg.List()) >= 3 })
	byLabel := map[string]agent.Agent{}
	for _, a := range reg.List() {
		id := string(a.Ref().Session)
		switch {
		case id == "standing":
			byLabel["standing"] = a
		case id == "ses_kept":
			byLabel["kept"] = a
		case strings.HasPrefix(id, "worker-"):
			byLabel["worker"] = a
		default:
			t.Errorf("unexpected live agent %s", id)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	causes := map[string]agentpreset.Cause{"standing": agentpreset.CauseCreate, "worker": agentpreset.CauseCreate, "kept": agentpreset.CauseResume}
	for label, want := range map[string]string{"standing": agentpreset.Standard, "worker": "kit", "kept": "kit"} {
		a, ok := byLabel[label]
		if !ok {
			t.Fatalf("the configured agent %s never started:\n%s", label, stderr.String())
		}
		sc := scope.Of(a.Scope())
		if info, ok := presets.Of(sc); !ok || info.ID != want {
			t.Errorf("%s is bound to %+v (%v), want preset %s", label, info, ok, want)
		}
		rec, err := agentpreset.BindingOf(ctx, a.Session())
		if err != nil || rec.Preset != want || rec.Cause != causes[label] {
			t.Errorf("%s's session records binding %+v (%v), want %s by %s", label, rec, err, want, causes[label])
		}
		view, err := ts.Resolve(ctx, tools.Target{Agent: a.Ref(), Scope: sc})
		if err != nil {
			t.Fatal(err)
		}
		_, hasRead := view.Lookup(fstools.ReadName)
		view.Release()
		if hasRead != (want == "kit") {
			t.Errorf("%s's tool view has read: %v; only the kit preset's fs.tools child gives it", label, hasRead)
		}
	}
}
