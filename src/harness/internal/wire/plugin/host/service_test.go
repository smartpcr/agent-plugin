package host_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// trustedSeam plans every start trusted: the stand-in for the sandbox backend.
type trustedSeam struct{}

func (trustedSeam) Describe(context.Context) []sandbox.Status { return nil }
func (trustedSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (trustedSeam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("service_test: the stub plugin, built by the test"), nil
}

// scoped is a tree with the tool service and the sandbox services, and the
// secret store when one is given; rec records its plugin.StateChanged.
func scoped(t *testing.T, store *secret.Store) (*cordis.Context, tools.Service, *recorder) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	done := func(f *cordis.Fiber, err error) {
		t.Helper()
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	done(root.Use(scope.Component, cordis.None{}))
	var tab scope.Table
	done(root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	}))
	svc := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
	errs := []error{
		second(tools.Key.Provide(root, svc)),
		second(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{}))),
		second(sandbox.ServiceKey.Provide(root, sandbox.Service(trustedSeam{}))),
	}
	if store != nil {
		errs = append(errs, second(secret.Key.Provide(root, store)))
	}
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	return root, svc, listen(t, root)
}

func second[T any](_ T, err error) error { return err }

// source lays out the stub's source directory with a grant record granting
// what its manifest requests: tools.offer, and credential.use for each of creds.
func source(t *testing.T, o stubplugin.Options, creds []plugin.Credential, refs map[string]string) plugin.Entry {
	t.Helper()
	caps := []plugin.Capability{{Name: plugin.CapToolsOffer}}
	for _, c := range creds {
		caps = append(caps, plugin.Capability{Name: plugin.CapCredentialUse, Parameters: &plugin.Parameters{Name: c.Name}})
	}
	src := t.TempDir()
	bin := stubplugin.Build(t)
	name := "stub-plugin" + filepath.Ext(bin)
	b, err := os.ReadFile(bin)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, name), b, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	m := plugin.Manifest{Format: plugin.ManifestFormat, Name: plugin.ID(o.Name), Version: o.Version, Protocol: plugin.ProtocolPlugin,
		ProtocolVersions: []int{1}, Run: plugin.Run{Command: "./" + name, Args: o.Flags()}, Capabilities: caps, Credentials: creds}
	raw, err := json.Marshal(m)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, plugin.ManifestFile), raw, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	digest, err := manifest.Digest(src)
	if err != nil {
		t.Fatal(err)
	}
	return plugin.Entry{Dir: src, Digest: digest, Version: o.Version, Grants: caps, Credentials: refs}
}

func declared(t *testing.T, svc tools.Service) []string {
	t.Helper()
	v, err := svc.Resolve(context.Background(), tools.Target{})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	var names []string
	for _, d := range tools.Declared(v) {
		names = append(names, d.Name())
	}
	return names
}

// DH-D-HOST-10 (H-9): host.inventory lists the plugin processes plugin.Service
// supervises, a running stub as a row with its state, drawn in the page's
// plugin section.
func TestInventoryListsRunningPlugin(t *testing.T) {
	root, _, rec := scoped(t, nil)
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	if err := second(plugin.Key.Provide(root, plugin.Service(m))); err != nil {
		t.Fatal(err)
	}
	e := source(t, stubplugin.Options{Name: "stub", Version: "1.2.3", TextFile: "greeting.txt"}, nil, nil)
	h, err := m.Run(root, e)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	rec.await(t, plugin.StateRunning, 30*time.Second)
	inv := inventory.New(root)
	got := inv.Plugins()
	want := inventory.Plugin{Directory: e.Dir, Name: "stub", Version: "1.2.3", State: string(plugin.StateRunning)}
	if !got.Available || !slices.Equal(got.Rows, []inventory.Plugin{want}) {
		t.Fatalf("plugins = %+v, want available with %+v", got, want)
	}
	html, err := inventory.PluginsView.HTML(ui.Req{Lang: "en"}, got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), `data-plugin="stub"`) || strings.Contains(html.String(), "not-available-yet") {
		t.Fatalf("plugin section: %s", html)
	}
}

// An entry that unloads while its tree's stop is unconfirmed leaves the
// plugin listed stopping-unconfirmed, its state directory locked and its
// tools withdrawn; Restart retries the cleanup, and only a confirmed one frees
// the id and the lock.
func TestUnloadWithUnconfirmedStopKeepsRecordAndLock(t *testing.T) {
	root, svc, rec := scoped(t, nil)
	home := t.TempDir()
	stop := &flakyStop{}
	m := host.NewManagerWithStop(home, "0.0.0-test", stop.stop)
	e := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil)
	h, err := m.Run(root, e)
	if err != nil {
		t.Fatal(err)
	}
	rec.await(t, plugin.StateRunning, 30*time.Second)
	stop.failing.Store(-1)
	h.Dispose()

	ds := m.Plugins()
	if len(ds) != 1 || ds[0].Status.State != plugin.StateStoppingUnconfirmed {
		t.Fatalf("after an unconfirmed unload: %+v", ds)
	}
	if slices.Contains(declared(t, svc), host.ToolName("stub", "greet")) {
		t.Fatal("an unloaded plugin's tool stayed registered")
	}
	other := host.NewManager(home, false, "0.0.0-test")
	if _, err := other.Run(root, e); err == nil || !strings.Contains(err.Error(), "another process") {
		t.Fatalf("a second host started over a surviving tree: %v", err)
	}
	if _, err := m.Run(root, e); err == nil || !strings.Contains(err.Error(), "already runs") {
		t.Fatalf("the same host started over a surviving tree: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := m.Restart(ctx, "stub"); err == nil {
		t.Fatal("a cleanup retry confirmed a tree the stop could not end")
	}
	if ds := m.Plugins(); len(ds) != 1 {
		t.Fatalf("a failed cleanup retry dropped the record: %+v", ds)
	}

	stop.failing.Store(0)
	if err := m.Restart(ctx, "stub"); err != nil {
		t.Fatal(err)
	}
	if ds := m.Plugins(); len(ds) != 0 {
		t.Fatalf("after a confirmed cleanup: %+v", ds)
	}
	h2, err := other.Run(root, e)
	if err != nil {
		t.Fatalf("the lock outlived the confirmed cleanup: %v", err)
	}
	h2.Dispose()
}

// plugin.StateChanged carries the descriptor as the bridge left it: the
// registered tool names, or the refusal of a colliding set, as Plugins shows.
func TestStateChangedCarriesTheBridgedDescriptor(t *testing.T) {
	tool := host.ToolName("stub", "greet")
	for name, collide := range map[string]bool{"registered": false, "refused": true} {
		t.Run(name, func(t *testing.T) {
			root, svc, rec := scoped(t, nil)
			if collide {
				if _, err := svc.Register(root, tools.Dynamic(tools.DynamicSpec{Name: tool, Description: "Taken.", Origin: "test",
					Schema: json.RawMessage(`{"type":"object"}`), Reach: tools.ReachDirect,
					Run: func(context.Context, json.RawMessage, tools.Run) (json.RawMessage, error) { return nil, nil }})); err != nil {
					t.Fatal(err)
				}
			}
			m := host.NewManager(t.TempDir(), false, "0.0.0-test")
			h, err := m.Run(root, source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}, nil, nil))
			if err != nil {
				t.Fatal(err)
			}
			defer h.Dispose()
			got := rec.await(t, plugin.StateRunning, 30*time.Second)
			ev := got[slices.IndexFunc(got, func(d plugin.Descriptor) bool { return d.Status.State == plugin.StateRunning })]
			listed := m.Plugins()[0]
			if !slices.Equal(ev.Tools, listed.Tools) || ev.Status.Message != listed.Status.Message {
				t.Fatalf("event %v %q, listed %v %q", ev.Tools, ev.Status.Message, listed.Tools, listed.Status.Message)
			}
			if collide {
				if len(ev.Tools) != 0 || !strings.HasPrefix(ev.Status.Message, "tools refused") {
					t.Fatalf("a colliding set: %v %q", ev.Tools, ev.Status.Message)
				}
			} else if !slices.Equal(ev.Tools, []string{tool}) {
				t.Fatalf("tools %v, want [%s]", ev.Tools, tool)
			}
		})
	}
}

// A granted credential reaches the child alone, as its mapped variable: the
// host's copy of the secret's own variable is scrubbed, and no descriptor
// carries the value.
func TestCredentialDeliveredToTheChildOnly(t *testing.T) {
	const value = "tok-5ecret-123"
	ref := secret.MustParse("secret://vendor/token")
	t.Setenv(ref.EnvName(), "host-copy-of-the-secret")
	store := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		return value, name == ref.EnvName()
	}))
	store.Name(ref)
	root, _, rec := scoped(t, store)
	envFile := filepath.Join(t.TempDir(), "env.txt")
	creds := []plugin.Credential{{Name: "vendor", Env: "STUB_TOKEN"}}
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	h, err := m.Run(root, source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", EnvFile: envFile}, creds, map[string]string{"vendor": ref.String()}))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	got := rec.await(t, plugin.StateRunning, 30*time.Second)
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Split(string(raw), "\n")
	if !slices.Contains(env, "STUB_TOKEN="+value) {
		t.Fatal("the child did not get its mapped credential")
	}
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(strings.ToUpper(kv), ref.EnvName()+"=") }) {
		t.Fatalf("the child inherited the host's %s", ref.EnvName())
	}
	if _, ok := os.LookupEnv("STUB_TOKEN"); ok {
		t.Fatal("the mapped credential leaked into the host's environment")
	}
	b, _ := json.Marshal(append(got, m.Plugins()...))
	if strings.Contains(string(b), value) {
		t.Fatal("a descriptor carries the credential's value")
	}
}

// A granted credential the store cannot resolve leaves the plugin
// waiting-credentials, naming the credential: no process starts.
func TestUnavailableCredentialWaits(t *testing.T) {
	root, _, _ := scoped(t, secret.NewStore())
	envFile := filepath.Join(t.TempDir(), "env.txt")
	creds := []plugin.Credential{{Name: "vendor", Env: "STUB_TOKEN"}}
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	h, err := m.Run(root, source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", EnvFile: envFile}, creds, map[string]string{"vendor": "secret://vendor/token"}))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	ds := m.Plugins()
	if len(ds) != 1 || ds[0].Status.State != plugin.StateWaitingCredentials || !strings.Contains(ds[0].Status.Message, "credential vendor") {
		t.Fatalf("descriptors %+v", ds)
	}
	if _, err := os.Stat(envFile); !os.IsNotExist(err) {
		t.Fatal("a plugin waiting for its credential started")
	}
}
