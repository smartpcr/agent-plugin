package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// The stub programs are built once per test binary (testkit/dshbin), not once
// per test: an uncached link per test made the package outrun go test's default
// 10m timeout on a loaded Windows host. dshbin.Main removes the builds.
func TestMain(m *testing.M) { dshbin.Main(m) }

// stubPluginBin is the stub plugin's program, built once per test binary; every
// test copies it into its own plugin source directory.
func stubPluginBin(t testing.TB) string {
	t.Helper()
	return dshbin.Program(t, stubplugin.Package)
}

// stubMCPBin is the stub MCP server's program, built once per test binary.
func stubMCPBin(t testing.TB) string {
	t.Helper()
	return dshbin.Program(t, stubmcp.Package)
}

var grants = []plugin.Capability{{Name: plugin.CapToolsOffer}}

// approved lays out the stub as an installed plugin on a temp home: a source
// directory with its manifest and binary, and the approved copy of it.
func approved(t *testing.T, o stubplugin.Options) (*plugin.Manifest, plugin.Entry, string) {
	t.Helper()
	bin := stubPluginBin(t)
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

func spec(t *testing.T, root *cordis.Context, m *plugin.Manifest, e plugin.Entry, code string, b host.Budget) host.Spec {
	return host.Spec{
		Manifest: m, Entry: e, Code: code, StateDir: t.TempDir(), Trust: "installed",
		Launch: sandbox.Trusted("host_test: the stub plugin, built by the test"),
		Budget: b, CloseTimeout: 2 * time.Second, StartupTimeout: 20 * time.Second,
		OnChange: host.Notifier(root),
	}
}

func start(t *testing.T, root *cordis.Context, m *plugin.Manifest, e plugin.Entry, code string, b host.Budget) *host.Plugin {
	t.Helper()
	return launch(t, spec(t, root, m, e, code, b), nil)
}

// launch starts s, with stop replacing the tree stop when set; the cleanup
// closes it with the real stop.
func launch(t *testing.T, s host.Spec, stop *flakyStop) *host.Plugin {
	t.Helper()
	var p *host.Plugin
	var err error
	if stop != nil {
		p, err = host.StartWithStop(context.Background(), s, stop.stop)
	} else {
		p, err = host.Start(context.Background(), s)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if stop != nil {
			stop.block.Store(false)
			stop.failing.Store(0)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := p.Close(ctx); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return p
}

// flakyStop fails its next `failing` tree stops (all of them while negative),
// then stops trees for real; while block is set a stop waits for its ctx to end.
type flakyStop struct {
	failing atomic.Int32
	block   atomic.Bool
}

func (f *flakyStop) stop(ctx context.Context, p *subprocess.Process, grace time.Duration) error {
	if f.block.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	if n := f.failing.Load(); n < 0 || (n > 0 && f.failing.CompareAndSwap(n, n-1)) {
		return errors.New("flaky stop: the tree survived")
	}
	return p.StopTree(ctx, grace)
}

func (r *recorder) reset() {
	r.mu.Lock()
	r.got = nil
	r.mu.Unlock()
}

func (r *recorder) snapshot() []plugin.Descriptor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

// TC-20: the stub in crash mode with a restart budget of 2 crashes three times:
// two restarts occur, the third crash leaves it closed (extensions.md §6.3), and plugin.StateChanged
// records each step.
func TestCrashRestartedWithinBudgetThenClosed(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0", ExitAfter: 300 * time.Millisecond})
	root := testkit.Tree(t)
	rec := listen(t, root)
	p := start(t, root, m, e, code, host.Budget{MaxRestarts: 2, InitialDelay: 50 * time.Millisecond, MaxDelay: time.Second})

	got := rec.await(t, plugin.StateClosed, 90*time.Second)
	want := []string{"starting", "running", "restarting", "starting", "running", "restarting", "starting", "running", "closed"}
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
		t.Errorf("closed descriptor = %+v; want stage restart after 2 restarts and no process", last)
	}
	if !strings.Contains(last.LastExit, "code 3") || !strings.Contains(last.LastExit, "crashing as asked") {
		t.Errorf("last exit = %q; want the crash's code and stderr", last.LastExit)
	}
	if d := p.Descriptor(); d.Status.State != plugin.StateClosed || len(d.Tools) != 0 || p.Session() != nil {
		t.Errorf("after the budget: %+v, session %v", d, p.Session())
	}
}

// An operator restart revives a plugin its spent budget closed, with a fresh
// budget; Close ends it closed with its tree gone.
func TestOperatorRestartAfterFailureThenClose(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0", ExitAfter: 200 * time.Millisecond})
	root := testkit.Tree(t)
	rec := listen(t, root)
	p := start(t, root, m, e, code, host.Budget{MaxRestarts: 0, InitialDelay: 10 * time.Millisecond})
	rec.await(t, plugin.StateClosed, 60*time.Second)
	rec.mu.Lock()
	rec.got = nil
	rec.mu.Unlock()
	p.Restart()
	got := rec.await(t, plugin.StateClosed, 60*time.Second)
	if want := []string{"starting", "running", "closed"}; !slices.Equal(states(got), want) {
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

// A plugin that answers initialize as another version fails at the handshake
// at once: the identity mismatch spends no restart (extensions.md §6.4).
func TestIdentityMismatchFailsWithoutRestart(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0"})
	m.Version = "9.9.9"
	root := testkit.Tree(t)
	rec := listen(t, root)
	start(t, root, m, e, code, host.Budget{MaxRestarts: 2, InitialDelay: 10 * time.Millisecond})
	got := rec.await(t, plugin.StateFailed, 30*time.Second)
	last := got[len(got)-1]
	if !slices.Equal(states(got), []string{"starting", "failed"}) || last.Status.Stage != plugin.StageHandshake || last.Status.Reason != plugin.ReasonIdentityMismatch {
		t.Fatalf("recorded %v, last %+v", states(got), last.Status)
	}
}

// A failed start whose cleanup cannot confirm the tree gone holds it: the
// plugin is stopping-unconfirmed and nothing replaces it until an operator
// restart confirms the stop.
func TestUnconfirmedStartCleanupBlocksReplacement(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0"})
	m.Version = "9.9.9"
	root := testkit.Tree(t)
	rec := listen(t, root)
	stop := &flakyStop{}
	stop.failing.Store(1)
	p := launch(t, spec(t, root, m, e, code, host.Budget{MaxRestarts: 2, InitialDelay: 10 * time.Millisecond}), stop)
	rec.await(t, plugin.StateStoppingUnconfirmed, 30*time.Second)
	time.Sleep(500 * time.Millisecond)
	if got := states(rec.snapshot()); !slices.Equal(got, []string{"starting", "stopping-unconfirmed"}) {
		t.Fatalf("while the stop is unconfirmed: %v", got)
	}
	p.Restart()
	got := rec.await(t, plugin.StateFailed, 30*time.Second)
	if want := []string{"starting", "stopping-unconfirmed", "starting", "failed"}; !slices.Equal(states(got), want) {
		t.Fatalf("after the operator restart: %v, want %v", states(got), want)
	}
}

// Close on a tree that will not stop reports it and leaves the plugin
// stopping-unconfirmed; a later Close retries the stop and ends it closed.
func TestCloseRetriesUnconfirmedStop(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0"})
	root := testkit.Tree(t)
	rec := listen(t, root)
	stop := &flakyStop{}
	p := launch(t, spec(t, root, m, e, code, host.Budget{}), stop)
	rec.await(t, plugin.StateRunning, 30*time.Second)
	stop.failing.Store(-1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.Close(ctx); err == nil {
		t.Fatal("close confirmed a tree the stop could not end")
	}
	if d := p.Descriptor(); d.Status.State != plugin.StateStoppingUnconfirmed {
		t.Fatalf("after a failed close: %+v", d.Status)
	}
	stop.failing.Store(0)
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if d := p.Descriptor(); d.Status.State != plugin.StateClosed {
		t.Errorf("after the second close: %+v", d.Status)
	}
}

// A process that stays alive but stops answering ping is hung: two missed pings
// end it as a crash would.
func TestHungPluginIsStopped(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0", HangPings: true})
	root := testkit.Tree(t)
	rec := listen(t, root)
	s := spec(t, root, m, e, code, host.Budget{MaxRestarts: 0, InitialDelay: 10 * time.Millisecond})
	s.PingInterval, s.PingTimeout = 100*time.Millisecond, 100*time.Millisecond
	launch(t, s, nil)
	got := rec.await(t, plugin.StateClosed, 30*time.Second)
	last := got[len(got)-1]
	if !slices.Equal(states(got), []string{"starting", "running", "closed"}) || !strings.Contains(last.LastExit, "hung") {
		t.Fatalf("recorded %v, last %+v (exit %q)", states(got), last.Status, last.LastExit)
	}
}

// A Close retrying an unconfirmed stop keeps to the caller's deadline.
func TestCloseRetryHonoursDeadline(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0"})
	root := testkit.Tree(t)
	rec := listen(t, root)
	stop := &flakyStop{}
	p := launch(t, spec(t, root, m, e, code, host.Budget{}), stop)
	rec.await(t, plugin.StateRunning, 30*time.Second)
	stop.failing.Store(-1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.Close(ctx); err == nil {
		t.Fatal("close confirmed a tree the stop could not end")
	}
	stop.block.Store(true)
	short, cancelShort := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancelShort()
	began := time.Now()
	if err := p.Close(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("close past its deadline: %v", err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("close took %s; its deadline was 300ms", took)
	}
	if d := p.Descriptor(); d.Status.State != plugin.StateStoppingUnconfirmed {
		t.Errorf("after the timed-out close: %+v", d.Status)
	}
}
