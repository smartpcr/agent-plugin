package host_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

var grants = []plugin.Capability{{Name: plugin.CapToolsOffer}}

// approved lays out the stub as an installed plugin on a temp home: a source
// directory with its manifest and binary, and the approved copy of it.
func approved(t *testing.T, o stubplugin.Options) (*plugin.Manifest, plugin.Entry, string) {
	t.Helper()
	bin := stubplugin.Build(t)
	src, home := t.TempDir(), t.TempDir()
	name := "stub-plugin" + filepath.Ext(bin)
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, name), b, 0o755); err != nil {
		t.Fatal(err)
	}
	m := &plugin.Manifest{
		Format: plugin.ManifestFormat, Name: plugin.ID(o.Name), Version: o.Version, Protocol: plugin.ProtocolPlugin,
		Run: plugin.Run{Command: "./" + name, Args: o.Flags()}, Capabilities: grants,
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, plugin.ManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	digest, err := manifest.Digest(src)
	if err != nil {
		t.Fatal(err)
	}
	code, err := manifest.Copy(src, filepath.Join(home, "plugins", o.Name, "code"), digest)
	if err != nil {
		t.Fatal(err)
	}
	return m, plugin.Entry{Dir: src, Digest: digest, Version: o.Version, Grants: grants}, code
}

// recorder collects plugin.StateChanged on a tree.
type recorder struct {
	mu  sync.Mutex
	got []plugin.Descriptor
}

func listen(t *testing.T, root *cordis.Context) *recorder {
	t.Helper()
	r := &recorder{}
	if _, err := plugin.StateChanged.On(root, func(_ *cordis.Context, d plugin.Descriptor) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.got = append(r.got, d)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

// await waits until a descriptor in state s was recorded.
func (r *recorder) await(t *testing.T, s plugin.State, within time.Duration) []plugin.Descriptor {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		r.mu.Lock()
		got := slices.Clone(r.got)
		r.mu.Unlock()
		if slices.ContainsFunc(got, func(d plugin.Descriptor) bool { return d.Status.State == s }) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s within %s; recorded %v", s, within, states(got))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func states(ds []plugin.Descriptor) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = string(d.Status.State)
	}
	return out
}

func start(t *testing.T, root *cordis.Context, m *plugin.Manifest, e plugin.Entry, code string, b host.Budget) *host.Plugin {
	t.Helper()
	p, err := host.Start(context.Background(), host.Spec{
		Manifest: m, Entry: e, Code: code, StateDir: t.TempDir(), Trust: "installed",
		Launch: sandbox.Trusted("host_test: the stub plugin, built by the test"),
		Budget: b, CloseTimeout: 2 * time.Second, StartupTimeout: 20 * time.Second,
		OnChange: host.Notifier(root),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := p.Close(ctx); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return p
}

// TC-20: the stub in crash mode with a restart budget of 2 crashes three times:
// two restarts occur, the third crash leaves it failed, and plugin.StateChanged
// records each step.
func TestCrashRestartedWithinBudgetThenFailed(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0", ExitAfter: 300 * time.Millisecond})
	root := testkit.Tree(t)
	rec := listen(t, root)
	p := start(t, root, m, e, code, host.Budget{MaxRestarts: 2, InitialDelay: 50 * time.Millisecond, MaxDelay: time.Second})

	got := rec.await(t, plugin.StateFailed, 90*time.Second)
	want := []string{"starting", "running", "restarting", "starting", "running", "restarting", "starting", "running", "failed"}
	if !slices.Equal(states(got), want) {
		t.Fatalf("plugin.StateChanged recorded %v, want %v", states(got), want)
	}
	if a, b := got[2].Status, got[5].Status; a.Attempt != 1 || b.Attempt != 2 || a.Next != 50*time.Millisecond || b.Next != 100*time.Millisecond {
		t.Errorf("restarts = %+v, %+v; want attempts 1 and 2 after 50ms and 100ms", a, b)
	}
	for _, i := range []int{1, 4, 7} {
		if d := got[i]; d.Pid == 0 || d.Confinement != string(sandbox.StateUnconfined) || !slices.Equal(d.Tools, []string{"echo"}) {
			t.Errorf("running descriptor %d = %+v", i, d)
		}
	}
	last := got[len(got)-1]
	if last.Status.Stage != plugin.StageRestart || last.Restarts != 2 || last.Pid != 0 {
		t.Errorf("failed descriptor = %+v; want stage restart after 2 restarts and no process", last)
	}
	if !strings.Contains(last.LastExit, "code 3") || !strings.Contains(last.LastExit, "crashing as asked") {
		t.Errorf("last exit = %q; want the crash's code and stderr", last.LastExit)
	}
	if d := p.Descriptor(); d.Status.State != plugin.StateFailed || p.Session() != nil {
		t.Errorf("after the budget: %+v, session %v", d, p.Session())
	}
}

// An operator restart revives a failed plugin with a fresh budget; Close ends it
// closed with its tree gone.
func TestOperatorRestartAfterFailureThenClose(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0", ExitAfter: 200 * time.Millisecond})
	root := testkit.Tree(t)
	rec := listen(t, root)
	p := start(t, root, m, e, code, host.Budget{MaxRestarts: 0, InitialDelay: 10 * time.Millisecond})
	rec.await(t, plugin.StateFailed, 60*time.Second)
	rec.mu.Lock()
	rec.got = nil
	rec.mu.Unlock()
	p.Restart()
	got := rec.await(t, plugin.StateFailed, 60*time.Second)
	if want := []string{"starting", "running", "failed"}; !slices.Equal(states(got), want) {
		t.Fatalf("after the operator restart: %v, want %v", states(got), want)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if d := p.Descriptor(); d.Status.State != plugin.StateClosed {
		t.Errorf("after close: %+v", d.Status)
	}
}

// A copy whose bytes no longer match the approved digest never starts.
func TestTamperedCopyFailsVerify(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0"})
	if err := os.WriteFile(filepath.Join(code, "extra.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := testkit.Tree(t)
	rec := listen(t, root)
	start(t, root, m, e, code, host.Budget{MaxRestarts: 2, InitialDelay: 10 * time.Millisecond})
	got := rec.await(t, plugin.StateFailed, 30*time.Second)
	last := got[len(got)-1]
	if !slices.Equal(states(got), []string{"starting", "failed"}) || last.Status.Stage != plugin.StageVerify || last.Status.Reason != plugin.ReasonDigestMismatch {
		t.Fatalf("recorded %v, last %+v", states(got), last.Status)
	}
}
