package boot

import (
	"context"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// bootMinimal boots the release sdk-minimal composition in-process, admitted as
// if DH-E-BUNDLE-5 had passed, with overlay as one more layer, and returns the
// health of the minimal preset once the tree settles ("" when every child is
// active) or the last health seen within the wait.
func bootMinimal(t *testing.T, overlay string) string {
	t.Helper()
	def, err := profile.Lookup(profile.SDKMinimal)
	if err != nil {
		t.Fatal(err)
	}
	var tree []loader.EntryOptions
	opts, homeDir := launchOptions(t, def, &tree)
	regs := make(chan *agentpreset.Registry, 1)
	probe := catalog.Item{Name: "x.presets", Component: cordis.Define("x.presets", func(ctx *cordis.Context, _ cordis.None) error {
		reg, err := agentpreset.Key.Get(ctx)
		if err != nil {
			return err
		}
		select {
		case regs <- reg:
		default:
		}
		return nil
	}, cordis.WithInject(agentpreset.Key.Name()))}
	cat, err := catalog.Build(opts.Catalog.Items(), []catalog.Item{probe})
	if err != nil {
		t.Fatal(err)
	}
	opts.Catalog = cat
	extra := filepath.Join(filepath.Dir(homeDir), "minimal.yml")
	temphome.Write(t, extra, "- insert:\n    - id: probe\n      name: x.presets\n"+overlay)
	opts.Request.Overlays = append(opts.Request.Overlays, extra)
	opts.Enabling = profile.EnablingTable{def.Gate.Scenario: {runtime.GOOS}}

	serverIn, clientIn := io.Pipe()
	clientOut, serverOut := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, clientOut) }()
	t.Cleanup(func() { clientIn.Close(); serverOut.Close() })
	opts.Stdio = &launch.Stdio{In: serverIn, Out: serverOut}
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts.App, opts.Stderr = app, &stderr
	done := runJoined(t, app, func() int { return Process(context.Background(), opts) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("sdk-minimal ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("sdk-minimal never reached ready:\n%s", stderr.String())
	}
	reg := <-regs
	health := "minimal is not declared"
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		health = "minimal is not declared"
		for _, info := range reg.List() {
			if info.ID == "minimal" {
				health = info.Broken
			}
		}
		if health == "" {
			break
		}
	}
	if reg.Default() != "minimal" {
		t.Errorf("the preset default is %q, want minimal", reg.Default())
	}
	app.Stop(launch.Completed, output.OK)
	select {
	case status := <-done:
		if status != output.OK {
			t.Fatalf("sdk-minimal stopped with %d:\n%s", status, stderr.String())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("sdk-minimal did not stop:\n%s", stderr.String())
	}
	return health
}

// The sdk-minimal composition activates every child of the minimal preset --
// persona, the read_image file tool and the persistent shell -- on the release
// catalogue: the shell's sandbox service, terminal host and workdir are all
// mounted. Without sandbox.local the shell waits, so the check is not vacuous.
func TestSDKMinimalActivatesEveryPresetChild(t *testing.T) {
	if health := bootMinimal(t, ""); health != "" {
		t.Fatalf("the minimal preset is broken in sdk-minimal: %s", health)
	}
	health := bootMinimal(t, "- id: sandbox.local\n  disabled: true\n")
	if !strings.Contains(health, "shell") || !strings.Contains(health, "sandbox") {
		t.Fatalf("without sandbox.local the minimal preset health = %q; want its shell waiting for the sandbox", health)
	}
}
