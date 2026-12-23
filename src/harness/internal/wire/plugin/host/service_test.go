package host_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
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
	return scopedWith(t, store, trustedSeam{})
}

// scopedWith is scoped with seam as the sandbox seam.
func scopedWith(t *testing.T, store *secret.Store, seam sandbox.Service) (*cordis.Context, tools.Service, *recorder) {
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
		second(sandbox.ServiceKey.Provide(root, seam)),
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
	if o.Skill != "" {
		caps = append(caps, plugin.Capability{Name: plugin.CapSkillsProvide})
	}
	if len(o.Subscribe) > 0 {
		caps = append(caps, plugin.Capability{Name: plugin.CapEventsRead, Parameters: &plugin.Parameters{Types: o.Subscribe}})
	}
	if o.Record != "" {
		caps = append(caps, plugin.Capability{Name: plugin.CapRecordsWrite})
	}
	for _, c := range creds {
		caps = append(caps, plugin.Capability{Name: plugin.CapCredentialUse, Parameters: &plugin.Parameters{Name: c.Name}})
	}
	src := t.TempDir()
	bin := stubPluginBin(t)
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

// H-12 with H-9: an approved stub providing skill deploy has it merged into
// the skill catalogue with source plugin:<name>, its body read from the
// plugin, while host.inventory lists the process; unloading the plugin takes
// the skill out of the catalogue.
func TestPluginSkillMergedAndListed(t *testing.T) {
	root, _, rec := scoped(t, nil)
	reg := skill.New(skill.Default(), nil)
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	for _, err := range []error{second(skill.Key.Provide(root, skill.Registry(reg))), second(plugin.Key.Provide(root, plugin.Service(m)))} {
		if err != nil {
			t.Fatal(err)
		}
	}
	h, err := m.Run(root, source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", Skill: "deploy"}, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	rec.await(t, plugin.StateRunning, 30*time.Second)
	ctx := context.Background()
	cat, err := reg.Snapshot(ctx, skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	e, ok := cat.Lookup("deploy")
	if !ok || e.Provider != host.SkillProvider("stub") || e.Provider != "plugin:stub" || e.Class != skill.ClassPlugin {
		t.Fatalf("deploy in the catalogue: %v %+v", ok, e)
	}
	def, err := reg.Load(ctx, skill.View{}, "deploy", skill.ByModel)
	if err != nil || !strings.Contains(def.Body.Text, "Steps the stub plugin gives for deploy.") {
		t.Fatalf("deploy's body: %q, %v", def.Body.Text, err)
	}
	rows := inventory.New(root).Plugins()
	if !rows.Available || len(rows.Rows) != 1 || rows.Rows[0].Name != "stub" || rows.Rows[0].State != string(plugin.StateRunning) {
		t.Fatalf("inventory plugins: %+v", rows)
	}
	if d := m.Plugins()[0]; !slices.Equal(d.Skills, []string{"deploy"}) || d.Pid == 0 {
		t.Fatalf("descriptor: %+v", d)
	}

	h.Dispose()
	cat, err = reg.Snapshot(ctx, skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cat.Lookup("deploy"); ok {
		t.Fatal("an unloaded plugin's skill stayed in the catalogue")
	}
	if rows := inventory.New(root).Plugins(); len(rows.Rows) != 0 {
		t.Fatalf("an unloaded plugin is still listed: %+v", rows)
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

// vault is a secret source a test rewrites: set, rotate, unset.
type vault struct {
	mu sync.Mutex
	v  map[string]string
}

func (v *vault) set(name, value string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if value == "" {
		delete(v.v, name)
	} else {
		v.v[name] = value
	}
}

func (v *vault) store(refs ...secret.Ref) *secret.Store {
	s := secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		v.mu.Lock()
		defer v.mu.Unlock()
		x, ok := v.v[name]
		return x, ok
	}))
	s.Name(refs...)
	return s
}

func childEnv(t *testing.T, file string) []string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(string(raw), "\n")
}

// A granted credential the store cannot resolve leaves the plugin
// waiting-credentials, naming the credential, with no process; once it is
// set, an operator restart acquires it and starts the plugin.
func TestUnavailableCredentialWaits(t *testing.T) {
	ref := secret.MustParse("secret://vendor/token")
	v := &vault{v: map[string]string{}}
	store := v.store(ref)
	root, _, rec := scoped(t, store)
	envFile := filepath.Join(t.TempDir(), "env.txt")
	creds := []plugin.Credential{{Name: "vendor", Env: "STUB_TOKEN"}}
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	h, err := m.Run(root, source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", EnvFile: envFile}, creds, map[string]string{"vendor": ref.String()}))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	rec.await(t, plugin.StateWaitingCredentials, 30*time.Second)
	ds := m.Plugins()
	if len(ds) != 1 || ds[0].Status.State != plugin.StateWaitingCredentials || !strings.Contains(ds[0].Status.Message, "credential vendor") || ds[0].Pid != 0 {
		t.Fatalf("descriptors %+v", ds)
	}
	if _, err := os.Stat(envFile); !os.IsNotExist(err) {
		t.Fatal("a plugin waiting for its credential started")
	}

	v.set(ref.EnvName(), "tok-late")
	if err := m.Restart(context.Background(), "stub"); err != nil {
		t.Fatal(err)
	}
	rec.await(t, plugin.StateRunning, 30*time.Second)
	if !slices.Contains(childEnv(t, envFile), "STUB_TOKEN=tok-late") {
		t.Fatal("the restart did not acquire the credential set since")
	}
}

// A lease the store revokes ends the child's use (secret.Lease): a rotated
// value stops the child and starts one on the new value without spending the
// restart budget, and an unset one leaves the plugin waiting-credentials with
// no process holding the old value.
func TestRevokedCredentialRestartsOnANewLease(t *testing.T) {
	ref := secret.MustParse("secret://vendor/token")
	v := &vault{v: map[string]string{ref.EnvName(): "tok-one"}}
	store := v.store(ref)
	root, _, rec := scoped(t, store)
	envFile := filepath.Join(t.TempDir(), "env.txt")
	creds := []plugin.Credential{{Name: "vendor", Env: "STUB_TOKEN"}}
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	h, err := m.Run(root, source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", EnvFile: envFile}, creds, map[string]string{"vendor": ref.String()}))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	rec.await(t, plugin.StateRunning, 30*time.Second)
	first := m.Plugins()[0].Pid
	if !slices.Contains(childEnv(t, envFile), "STUB_TOKEN=tok-one") {
		t.Fatal("the child did not get the first value")
	}

	rec.reset()
	v.set(ref.EnvName(), "tok-two")
	if n, err := store.Refresh(context.Background()); err != nil || n != 1 {
		t.Fatalf("refresh revoked %d: %v", n, err)
	}
	rec.await(t, plugin.StateRunning, 30*time.Second)
	d := m.Plugins()[0]
	if d.Pid == first || d.Restarts != 0 || !strings.Contains(d.LastExit, "rotated") {
		t.Fatalf("after rotation: pid %d (was %d), restarts %d, last exit %q", d.Pid, first, d.Restarts, d.LastExit)
	}
	if !slices.Contains(childEnv(t, envFile), "STUB_TOKEN=tok-two") {
		t.Fatal("the replacement child did not get the rotated value")
	}

	rec.reset()
	v.set(ref.EnvName(), "")
	if n, err := store.Refresh(context.Background()); err != nil || n != 1 {
		t.Fatalf("refresh revoked %d: %v", n, err)
	}
	rec.await(t, plugin.StateWaitingCredentials, 30*time.Second)
	if d := m.Plugins()[0]; d.Status.State != plugin.StateWaitingCredentials || d.Pid != 0 {
		t.Fatalf("after unset: %+v", d)
	}
}

// A child that prints its credential to standard error and crashes leaves the
// value masked in every descriptor: the exit, the restarting status and the
// listing carry the redaction, never the value.
func TestCredentialMaskedInDiagnostics(t *testing.T) {
	const value = "tok-5ecret-456"
	ref := secret.MustParse("secret://vendor/token")
	v := &vault{v: map[string]string{ref.EnvName(): value}}
	root, _, rec := scoped(t, v.store(ref))
	creds := []plugin.Credential{{Name: "vendor", Env: "STUB_TOKEN"}}
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	h, err := m.Run(root, source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", StderrEnv: "STUB_TOKEN", ExitAfter: 200 * time.Millisecond},
		creds, map[string]string{"vendor": ref.String()}))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	got := rec.await(t, plugin.StateRestarting, 30*time.Second)
	b, _ := json.Marshal(append(got, m.Plugins()...))
	if strings.Contains(string(b), value) {
		t.Fatalf("a descriptor carries the credential's value: %s", b)
	}
	d := got[slices.IndexFunc(got, func(d plugin.Descriptor) bool { return d.Status.State == plugin.StateRestarting })]
	if !strings.Contains(d.Status.Message, "stub-plugin: token "+secret.Redacted) {
		t.Fatalf("the crash diagnostics lost the masked stderr: %q", d.Status.Message)
	}
}

// DH-T-EXT-10 with DH-D-EXT-9 through the manager: a running stub subscribed
// to plugin:writer/note is sent only that type, and records into the event's
// session land as plugin:stub/<record> (the owner set by the host), while a
// session it never served nor heard from is plugin/capability-denied. Its
// tools/changed and skills/changed make the host list again: the new tool
// and skill replace the old ones without a restart. Unload ends delivery.
func TestPluginEventsRecordsAndAnnouncedChanges(t *testing.T) {
	root, svc, rec := scoped(t, nil)
	sessions := session.NewService(root, memstore.New(), session.Config{})
	reg := skill.New(skill.Default(), nil)
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	for _, err := range []error{
		second(session.Key.Provide(root, sessions)),
		second(skill.Key.Provide(root, skill.Registry(reg))),
		second(plugin.Key.Provide(root, plugin.Service(m))),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "events.jsonl")
	o := stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt", Skill: "deploy",
		Subscribe: []string{"plugin:writer/note"}, EventsFile: file, Record: "seen", Announce: "fresh", Burst: 20}
	h, err := m.Run(root, source(t, o, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	rec.await(t, plugin.StateRunning, 30*time.Second)
	pid := m.Plugins()[0].Pid
	lines := awaitLines(t, file, func(ls []map[string]any) bool { return len(ls) >= 1 })
	if lines[0]["request"] != plugin.MethodSubscribe || lines[0]["outcome"] != "ok" {
		t.Fatalf("subscribe: %v", lines[0])
	}

	ctx := context.Background()
	s, err := sessions.Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	for _, typ := range []string{"plugin:writer/other", "plugin:writer/note"} {
		if _, err := s.AppendPluginRecord(ctx, typ, json.RawMessage(`{"n":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	lines = awaitLines(t, file, func(ls []map[string]any) bool { return len(ls) >= 4 })
	var notified, outcomes []string
	for _, l := range lines {
		if l["method"] == plugin.MethodEventsNotify {
			var ev struct{ Type, Session string }
			b, _ := json.Marshal(l["params"])
			_ = json.Unmarshal(b, &ev)
			notified = append(notified, ev.Type)
			if ev.Session != string(s.ID()) {
				t.Fatalf("event of session %q, want %q", ev.Session, s.ID())
			}
		}
		if l["request"] == plugin.MethodAppendRecord {
			outcomes = append(outcomes, l["outcome"].(string))
		}
	}
	if !slices.Equal(notified, []string{"plugin:writer/note"}) {
		t.Fatalf("notified %v, want only the subscribed type", notified)
	}
	if len(outcomes) != 2 || outcomes[0] != "ok" || !strings.HasPrefix(outcomes[1], plugin.ReasonCapabilityDenied) {
		t.Fatalf("record outcomes %v, want ok then capability-denied", outcomes)
	}
	evs, err := s.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, ev := range evs {
		types = append(types, ev.Type())
	}
	if !slices.Contains(types, "plugin:stub/seen") {
		t.Fatalf("log %v has no plugin:stub/seen", types)
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		d := m.Plugins()[0]
		if slices.Equal(d.Tools, []string{"plugin__stub__fresh"}) && slices.Equal(d.Skills, []string{"fresh"}) {
			if d.Pid != pid {
				t.Fatalf("the refresh restarted the process: pid %d, was %d", d.Pid, pid)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("descriptor after the announcement: %+v", d)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if names := declared(t, svc); !slices.Contains(names, "plugin__stub__fresh") || slices.Contains(names, "plugin__stub__greet") {
		t.Fatalf("declared after the announcement: %v", names)
	}
	cat, err := reg.Snapshot(ctx, skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cat.Lookup("fresh"); !ok {
		t.Fatal("the announced skill is not in the catalogue")
	}
	if _, ok := cat.Lookup("deploy"); ok {
		t.Fatal("the withdrawn skill stayed in the catalogue")
	}
	// The burst of 20 tools/changed coalesced into a pass or two.
	time.Sleep(300 * time.Millisecond)
	if n := count(awaitLines(t, file, func([]map[string]any) bool { return true }), "listed", plugin.MethodToolsList); n == 0 || n > 3 {
		t.Fatalf("tools/list answered %d times for a burst of 20 tools/changed", n)
	}

	// An event over the plugin's 1 MiB line limit cannot be sent: it is told
	// as a gap of its seq before the next event, and the descriptor says so.
	big, err := s.AppendPluginRecord(ctx, "plugin:writer/note", json.RawMessage(`{"big":"`+strings.Repeat("x", 3<<19)+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendPluginRecord(ctx, "plugin:writer/note", json.RawMessage(`{"n":3}`)); err != nil {
		t.Fatal(err)
	}
	lines = awaitLines(t, file, func(ls []map[string]any) bool {
		return count(ls, "method", plugin.MethodEventsGap) > 0 && count(ls, "method", plugin.MethodEventsNotify) >= 2
	})
	var after []string
	for _, l := range lines {
		if l["method"] == plugin.MethodEventsGap || l["method"] == plugin.MethodEventsNotify {
			p := l["params"].(map[string]any)
			after = append(after, fmt.Sprintf("%s %v %v", l["method"], p["seq"], p["from"]))
		}
	}
	gap := fmt.Sprintf("%s <nil> %d", plugin.MethodEventsGap, big.Seq)
	i := slices.Index(after, gap)
	if i < 0 || i+1 >= len(after) || after[i+1] != fmt.Sprintf("%s %d <nil>", plugin.MethodEventsNotify, big.Seq+1) {
		t.Fatalf("want the gap of seq %d then event %d, got %v", big.Seq, big.Seq+1, after)
	}
	if d := m.Plugins()[0]; !strings.Contains(d.Status.Message, "not delivered") {
		t.Fatalf("descriptor does not report the undelivered event: %+v", d.Status)
	}

	h.Dispose()
	before := len(awaitLines(t, file, func([]map[string]any) bool { return true }))
	if _, err := s.AppendPluginRecord(ctx, "plugin:writer/note", json.RawMessage(`{"n":2}`)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if after := awaitLines(t, file, func([]map[string]any) bool { return true }); len(after) != before {
		t.Fatalf("delivered after unload: %v", after[before:])
	}
	if names := declared(t, svc); slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "plugin__stub__") }) {
		t.Fatalf("tools after unload: %v", names)
	}
}

// count is the number of lines whose key is value.
func count(ls []map[string]any, key, value string) int {
	n := 0
	for _, l := range ls {
		if l[key] == value {
			n++
		}
	}
	return n
}

// A plugin whose listing stalls after it announced a change does not hold up
// its own unload: the refresh is cancelled and the stop is published.
func TestUnloadCancelsAStalledRefresh(t *testing.T) {
	root, svc, rec := scoped(t, nil)
	sessions := session.NewService(root, memstore.New(), session.Config{})
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	for _, err := range []error{second(session.Key.Provide(root, sessions)), second(plugin.Key.Provide(root, plugin.Service(m)))} {
		if err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "events.jsonl")
	o := stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt", Subscribe: []string{"plugin:writer/note"},
		EventsFile: file, Announce: "fresh", Burst: 20, StallList: true}
	h, err := m.Run(root, source(t, o, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	rec.await(t, plugin.StateRunning, 30*time.Second)
	ctx := context.Background()
	s, err := sessions.Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	if _, err := s.AppendPluginRecord(ctx, "plugin:writer/note", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	listings := func(ls []map[string]any) int {
		return count(ls, "listed", plugin.MethodToolsList) + count(ls, "listed", plugin.MethodSkillsList)
	}
	awaitLines(t, file, func(ls []map[string]any) bool { return listings(ls) > 0 })
	time.Sleep(300 * time.Millisecond)
	if n := listings(awaitLines(t, file, func([]map[string]any) bool { return true })); n != 1 {
		t.Fatalf("%d listings in flight for one stalled refresh", n)
	}
	began := time.Now()
	h.Dispose()
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("unload took %s behind a stalled listing", took)
	}
	if got := rec.await(t, plugin.StateClosed, 5*time.Second); got[len(got)-1].Status.State != plugin.StateClosed {
		t.Fatalf("last state %v", states(got))
	}
	if names := declared(t, svc); slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "plugin__stub__") }) {
		t.Fatalf("tools after unload: %v", names)
	}
}

// awaitLines reads the stub's JSON-lines file until ok holds.
func awaitLines(t *testing.T, file string, ok func([]map[string]any) bool) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var ls []map[string]any
		if b, err := os.ReadFile(file); err == nil {
			for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				var l map[string]any
				if json.Unmarshal([]byte(line), &l) == nil {
					ls = append(ls, l)
				}
			}
		}
		if ok(ls) {
			return ls
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", file, ls)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
