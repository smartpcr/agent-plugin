package catalogs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
)

// A launch that ends before what is awaited is reported with its status, and
// its shutdown neither waits again for the consumed result nor reports the
// same status twice.
func TestLaunchEarlyExit(t *testing.T) {
	l := start(func() int { return 3 }, func() {}, func() string { return "diag" }, time.Minute)
	err := l.wait(context.Background(), "ready", make(chan struct{}))
	if err == nil || !strings.Contains(err.Error(), "ended with 3 before ready") || !strings.Contains(err.Error(), "diag") {
		t.Fatalf("wait = %v, want the early exit with its status", err)
	}
	if err := l.wait(context.Background(), "again", make(chan struct{})); err == nil {
		t.Fatal("a second wait does not see the ended launch")
	}
	began := time.Now()
	if err := l.end(); err != nil {
		t.Fatalf("end = %v, want nil once the exit is reported", err)
	}
	if time.Since(began) > 5*time.Second {
		t.Fatalf("end waited %s for a launch that had ended", time.Since(began))
	}
}

// A cancelled wait returns the context's error; the launch is then stopped and
// its status kept for the shutdown.
func TestLaunchCancelled(t *testing.T) {
	release := make(chan struct{})
	l := start(func() int { <-release; return output.OK }, func() { close(release) }, func() string { return "" }, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.wait(ctx, "ready", make(chan struct{})); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait = %v, want context.Canceled", err)
	}
	if err := l.end(); err != nil {
		t.Fatalf("end = %v, want nil for a launch that stops with OK", err)
	}
}

// A launch that stops with a failure, or does not stop in time, fails the
// shutdown.
func TestLaunchShutdownFailures(t *testing.T) {
	release := make(chan struct{})
	l := start(func() int { <-release; return 4 }, func() { close(release) }, func() string { return "" }, time.Minute)
	if err := l.end(); err == nil || !strings.Contains(err.Error(), "stopped with 4") {
		t.Fatalf("end = %v, want the failed status", err)
	}
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	stuck := start(func() int { <-never; return output.OK }, func() {}, func() string { return "" }, 50*time.Millisecond)
	if err := stuck.end(); err == nil || !strings.Contains(err.Error(), "did not stop") {
		t.Fatalf("end = %v, want the shutdown timeout", err)
	}
}

// The minimal preset, whose shell backend is chosen by the operating system, is
// declared once per backend with the backend fixed; a preset without such a
// shell is kept as it is.
func TestPerBackendFixesTheShell(t *testing.T) {
	presets, err := agentpreset.ShippedAll()
	if err != nil {
		t.Fatal(err)
	}
	out, err := perBackend(presets)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range out {
		got[p.ID] = ""
		if ch := p.Children["shell"]; ch != nil {
			var cfg struct{ Backend string }
			if err := json.Unmarshal(ch.Config, &cfg); err != nil {
				t.Fatal(err)
			}
			got[p.ID] = cfg.Backend
		}
	}
	want := map[string]string{"minimal-bash": "bash", "minimal-pwsh": "pwsh", "script": "", "creator": "", agentpreset.Standard: ""}
	if len(got) != len(want) {
		t.Fatalf("presets = %v, want %v", got, want)
	}
	for id, backend := range want {
		if b, ok := got[id]; !ok || b != backend {
			t.Errorf("preset %s backend = %q (declared %v), want %q", id, b, ok, backend)
		}
	}
}

// A preset that extends another keeps its parent, remapped to the parent's
// catalogue id, so the script preset is the standard preset plus its own child.
func TestOverlayKeepsPresetInheritance(t *testing.T) {
	presets, err := agentpreset.ShippedAll()
	if err != nil {
		t.Fatal(err)
	}
	text, err := overlayYAML("s", "r", "w", presets, []string{"x.extra"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(text, "\n") {
		cfg, ok := strings.CutPrefix(strings.TrimSpace(line), "config: ")
		if !ok || !strings.HasPrefix(cfg, "{") {
			continue
		}
		var d agentpreset.Declaration
		if err := json.Unmarshal([]byte(cfg), &d); err != nil {
			t.Fatal(err)
		}
		if d.ID == presetID("script") {
			found = true
			if d.Extends != presetID(agentpreset.Standard) {
				t.Errorf("script extends %q, want %q", d.Extends, presetID(agentpreset.Standard))
			}
		}
	}
	if !found {
		t.Fatalf("the overlay declares no %s:\n%s", presetID("script"), text)
	}
	if !strings.Contains(text, `- id: "x.extra"`) {
		t.Errorf("the overlay does not mount the extra item:\n%s", text)
	}
}
