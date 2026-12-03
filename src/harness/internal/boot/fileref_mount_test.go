package boot

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/fileref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// DH-D-CONTEXT-4 (C102): context.fileref ships off until the completion stage
// (optional.yml; composed.golden holds the shipped web tree without it). A layer
// that opts in, inserting it as a top-level entry as optional.yml directs,
// reaches host.routes.files' realm: a top-level probe -- the realm the route's
// Mentions looks fileref.Key up in -- is injected with the service and lists a
// directory through it. Installed as a preset child the key would be isolated
// at the preset revision and the route would answer 503.
func TestOptInFileRefReachesTheRoutesRealm(t *testing.T) {
	var def profile.Definition
	for _, d := range profile.Definitions() {
		if d.Name == profile.Web {
			def = d
		}
	}
	found := make(chan *fileref.Service, 1)
	probe := catalog.Item{Name: "x.fileref-probe", Component: cordis.Define("x.fileref-probe", func(ctx *cordis.Context, _ cordis.None) error {
		svc, err := fileref.Key.Get(ctx)
		if err == nil {
			found <- svc
		}
		return err
	}, cordis.WithInject(fileref.Key.Name()))}

	homeDir := shortHome(t)
	overlay := filepath.Join(filepath.Dir(homeDir), "route.yml")
	temphome.Write(t, overlay, routeOverlay(def.Name)+"- insert:\n    - id: context.fileref\n      name: context.fileref\n    - id: probe\n      name: x.fileref-probe\n")
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{fakeRouteItem(t), probe})...)
	if err != nil {
		t.Fatal(err)
	}
	var tree []loader.EntryOptions
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts := Options{
		Request: launch.Request{Args: []string{"dsh", def.Name}, Cwd: filepath.Dir(homeDir), Home: homeDir, Profile: def.Name, Overlays: []string{overlay}},
		Profile: def, Catalog: cat, Steps: composedSteps{tree: &tree}, App: app, Stderr: &stderr,
	}
	done := runJoined(t, app, func() int { return Process(context.Background(), opts) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("web ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("web never reached ready:\n%s", stderr.String())
	}
	defer func() {
		app.Stop(launch.Completed, output.OK)
		if status := <-done; status != output.OK {
			t.Errorf("web stopped with %d:\n%s", status, stderr.String())
		}
	}()

	var svc *fileref.Service
	select {
	case svc = <-found:
	case <-time.After(10 * time.Second):
		t.Fatalf("the host realm holds no file-reference service; entries %v:\n%s", entryIDs(tree), stderr.String())
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := svc.List(t.Context(), root, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Candidates) == 0 || got.Candidates[0].Path != "main.go" {
		t.Fatalf("candidates %+v, want main.go", got.Candidates)
	}
}

func entryIDs(tree []loader.EntryOptions) []string {
	var ids []string
	for _, e := range tree {
		ids = append(ids, e.ID)
	}
	return ids
}
