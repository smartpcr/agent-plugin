//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	pluginstool "github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/answerer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// Stage 5.6 (M5-TC-19, P-25, P-29, P-30; DH-D-EXT-7, DH-D-BOOT-10,
// DH-D-BUNDLE-10): a creator-preset session attaches a model-written plugin
// through plugin_manager. Each scenario drives the real code: the composed
// config service over a temp home with the real plugin.host and
// boot.plugins.tool, the real `dsh plugin` CLI, an in-process web boot of the
// shipped profile, and two real `dsh --profile sdk` processes on one home
// against a loopback model provider.

const mapcFeature = "external_children_client_tools_connectors_and_authored_plugins_model_authored_plugin_attach_and_creator_preset.feature"

// mapcWait bounds every poll of a running host.
const mapcWait = 30 * time.Second

// mapcSuite is the suite's *testing.T, set by the TestE2E entrypoint.
var mapcSuite struct{ t *testing.T }

// ---- One scenario's testing.TB ----

// mapcFatal is the panic a fatal mapcTB call unwinds the step with.
type mapcFatal struct{}

// mapcTB is one scenario's testing.TB for the test kit: its cleanups run when
// the scenario ends, a failure fails the running step (a fatal one stops it),
// and a skip is refused, since a required scenario never skips.
type mapcTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	failed   bool
	cleanups []func()
}

func (t *mapcTB) Helper() {}

func (t *mapcTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *mapcTB) TempDir() string {
	d, err := os.MkdirTemp("", "mapc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// A just-stopped child process can hold a file open briefly on Windows.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if procwait.Poll(ctx, func() bool { err = os.RemoveAll(d); return err == nil }) != nil {
			t.Errorf("removing %s: %v", d, err)
		}
	})
	return d
}

func (t *mapcTB) record(s string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs, t.failed = append(t.errs, s), true
}

func (t *mapcTB) Error(a ...any)            { t.record(strings.TrimSuffix(fmt.Sprintln(a...), "\n")) }
func (t *mapcTB) Errorf(f string, a ...any) { t.record(fmt.Sprintf(f, a...)) }
func (t *mapcTB) Fail()                     { t.record("failed") }
func (t *mapcTB) FailNow()                  { t.Fail(); panic(mapcFatal{}) }
func (t *mapcTB) Fatal(a ...any)            { t.Error(a...); panic(mapcFatal{}) }
func (t *mapcTB) Fatalf(f string, a ...any) { t.Errorf(f, a...); panic(mapcFatal{}) }
func (t *mapcTB) Skip(a ...any)             { t.Fatal(append([]any{"a required scenario never skips:"}, a...)...) }
func (t *mapcTB) Skipf(f string, a ...any)  { t.Fatalf("a required scenario never skips: "+f, a...) }
func (t *mapcTB) SkipNow()                  { t.Fatal("a required scenario never skips") }
func (t *mapcTB) Skipped() bool             { return false }
func (t *mapcTB) Setenv(k, _ string) {
	t.Fatalf("Setenv %s: a scenario changes no process environment", k)
}
func (t *mapcTB) Chdir(string)                { t.Fatal("Chdir: a scenario keeps the working directory") }
func (t *mapcTB) Logf(f string, a ...any)     { fmt.Printf("    | "+f+"\n", a...) }
func (t *mapcTB) Log(a ...any)                { fmt.Print("    | " + fmt.Sprintln(a...)) }
func (t *mapcTB) Failed() bool                { t.mu.Lock(); defer t.mu.Unlock(); return t.failed }
func (t *mapcTB) Context() context.Context    { return context.Background() }
func (t *mapcTB) Deadline() (time.Time, bool) { return time.Time{}, false }

// take returns and clears the failures recorded so far.
func (t *mapcTB) take() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	err := errors.New(strings.Join(t.errs, "\n"))
	t.errs = nil
	return err
}

// run runs one step's body: a failure it records is the step's error.
func (t *mapcTB) run(f func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(mapcFatal); !ok {
				panic(r)
			}
		}
		err = t.take()
	}()
	f()
	return nil
}

// end runs the cleanups, last registered first, and returns every failure they
// record (and any left unreported by a step). A cleanup that fails or panics
// does not stop the ones registered before it.
func (t *mapcTB) end() error {
	errs := []error{t.take()}
	for {
		t.mu.Lock()
		n := len(t.cleanups)
		if n == 0 {
			t.mu.Unlock()
			break
		}
		f := t.cleanups[n-1]
		t.cleanups = t.cleanups[:n-1]
		t.mu.Unlock()
		errs = append(errs, t.cleanup(f))
	}
	return errors.Join(errs...)
}

// cleanup runs one cleanup: a failure it records, or any panic, is its error.
func (t *mapcTB) cleanup(f func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(mapcFatal); !ok {
				t.record(fmt.Sprintf("cleanup panicked: %v", r))
			}
		}
		err = t.take()
	}()
	f()
	return nil
}

// ---- Shared fakes ----

// mapcTrusted plans every start trusted: the stand-in for the sandbox backend.
type mapcTrusted struct{}

func (mapcTrusted) Describe(context.Context) []sandbox.Status { return nil }
func (mapcTrusted) Reprobe(context.Context) []sandbox.Status  { return nil }
func (mapcTrusted) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("stage 5.6 e2e: the stub plugin, built by the test"), nil
}

// mapcNoScope refuses every user-manager scope, so a Linux boot takes the
// process-group rung instead of asking the developer's systemd.
type mapcNoScope struct{}

func (mapcNoScope) DelegateScope(context.Context, string, int) error {
	return errors.New("stage 5.6 e2e: no user service manager is asked for a scope")
}

// mapcGuarded is the real composed config service. It counts every Apply and
// refuses it, because an attach must never edit config (DH-ADR-30, INV-M5-7).
type mapcGuarded struct {
	*config.Service
	applied atomic.Int32
}

func (g *mapcGuarded) Apply(context.Context, config.Edit) (string, error) {
	g.applied.Add(1)
	return "", errors.New("attach applied a config edit")
}

// mapcOwner is the owner's approval channel: it allows every ask once.
type mapcOwner struct {
	human.Registry
	asks atomic.Int32
}

func (o *mapcOwner) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	o.asks.Add(1)
	return human.Answer{Outcome: human.OutcomeAllowedOnce}, human.Actor{Channel: "tui", Name: "owner"}, nil
}

// mapcMember is an agent with a scope and nothing else.
type mapcMember struct {
	ref  agent.Ref
	sess session.Session
	sc   *scope.Scope
}

func (a *mapcMember) Ref() agent.Ref               { return a.ref }
func (a *mapcMember) Session() session.ReadSession { return a.sess }
func (a *mapcMember) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *mapcMember) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *mapcMember) Status() agent.Status         { return agent.StatusIdle }
func (a *mapcMember) State() agent.State           { return agent.StateLive }
func (a *mapcMember) Close(context.Context) error  { return a.sc.Close() }

// mapcDiscard is a step's session log that keeps nothing.
type mapcDiscard struct{}

func (mapcDiscard) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{Seq: 1}, nil
}
func (mapcDiscard) Flush(context.Context) (event.Offset, error) { return event.Seq(1), nil }

func mapcSecond[T any](_ T, err error) error { return err }

// mapcGreet is the stub's one tool, as plugin.host registers it.
var mapcGreet = host.ToolName("stub", "greet")

// mapcHostID is the one plugin.host of a base-stacked profile.
var mapcHostID = plugins.Group + loader.Separator + plugins.HostID

// mapcStub lays out testkit/stubplugin's directory under a fresh dir: the
// binary, the greeting greet answers with, and a manifest requesting caps.
func mapcStub(tb *mapcTB, caps []plugin.Capability) string {
	src := filepath.Join(tb.TempDir(), "stub")
	bin := stubplugin.Build(tb)
	name := "stub-plugin" + filepath.Ext(bin)
	b, err := os.ReadFile(bin)
	if err != nil {
		tb.Fatal(err)
	}
	if err := os.MkdirAll(src, 0o700); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, name), b, 0o755); err != nil {
		tb.Fatal(err)
	}
	temphome.Write(tb, filepath.Join(src, "greeting.txt"), "hello from a model-written plugin")
	o := stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}
	raw, err := json.Marshal(plugin.Manifest{Format: plugin.ManifestFormat, Name: "stub", Version: o.Version, Protocol: plugin.ProtocolPlugin,
		ProtocolVersions: []int{1}, Capabilities: caps, Run: plugin.Run{Command: "./" + name, Args: o.Flags()}})
	if err != nil {
		tb.Fatal(err)
	}
	temphome.Write(tb, filepath.Join(src, plugin.ManifestFile), string(raw))
	return src
}

// mapcOffer is the one capability a stub that offers greet requests.
var mapcOffer = []plugin.Capability{{Name: plugin.CapToolsOffer, Reason: "offers greet"}}

// mapcWeb is the shipped web profile: base-stacked, and the one that reloads.
func mapcWeb(tb *mapcTB) profile.Definition {
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		tb.Fatal(err)
	}
	return def
}

// mapcCompose is the composed config service over the home's web profile stack.
func mapcCompose(tb *mapcTB, homeDir string) *config.Service {
	def := mapcWeb(tb)
	svc, err := config.NewService(config.ServiceOptions{Stack: func(r config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: homeDir, Read: profile.ReadFile(r)})
	}})
	if err != nil {
		tb.Fatal(err)
	}
	return svc
}

// mapcHosts are the ids of every plugin.host entry of the composed tree.
func mapcHosts(cs *config.Service) []string {
	var hosts []string
	var walk func(prefix string, es []loader.EntryOptions)
	walk = func(prefix string, es []loader.EntryOptions) {
		for _, e := range es {
			if e.Name == plugins.HostName {
				hosts = append(hosts, prefix+e.ID)
			}
			walk(prefix+e.ID+loader.Separator, e.Children)
		}
	}
	walk("", cs.Desired().Report.Tree)
	return hosts
}

// mapcOneBaseHost fails unless the tree composes cleanly and holds exactly one
// plugin.host, plugins:plugin.host, owned by the base layer.
func mapcOneBaseHost(tb *mapcTB, cs *config.Service) {
	if _, _, issues := loader.Compose(cs.Desired().Layers); len(issues) > 0 {
		tb.Fatalf("composition issues: %v", issues)
	}
	if hosts := mapcHosts(cs); !slices.Equal(hosts, []string{mapcHostID}) {
		tb.Fatalf("plugin.host entries %v, want exactly %s", hosts, mapcHostID)
	}
	if owner, ok := cs.Owner(mapcHostID); !ok || owner != profile.BundleLabel+"base" {
		tb.Fatalf("%s is owned by %q (%v), want the base layer", mapcHostID, owner, ok)
	}
}

// mapcAttachedIn reports whether a session log holds plugin-host/attached.
func mapcAttachedIn(tb *mapcTB, log session.ReadSession) bool {
	evs, err := log.Read(context.Background(), 0, 1000)
	if err != nil {
		tb.Fatal(err)
	}
	return slices.ContainsFunc(evs, func(e event.Event) bool { return e.Type() == host.AttachedType.Name() })
}

func mapcWaitFor(tb *mapcTB, what string, log fmt.Stringer, cond func() bool) {
	ctx, cancel := context.WithTimeout(context.Background(), mapcWait)
	defer cancel()
	if procwait.Poll(ctx, cond) != nil {
		tb.Fatalf("timed out waiting for %s:\n%s", what, log)
	}
}

// ---- The scenario state ----

type mapcState struct {
	tb  *mapcTB
	ctx context.Context

	// The in-process host over the composed config service.
	home     string
	golden   []byte
	headless bool
	src      string
	cs       *mapcGuarded
	ts       tools.Service
	owner    *mapcOwner
	caller   *mapcMember
	other    *mapcMember
	res      tools.Result

	// The real dsh plugin CLI.
	env    []string
	digest string

	// The booted web host.
	web      *mapcWebHost
	webFound chan mapcProbe

	// plugin.host's config.
	loads  map[string]mapcLoad
	failed string

	// The real dsh --profile sdk processes.
	rel *mapcRelease

	// The creator preset.
	decls   []agentpreset.Declaration
	creator map[string]agentpreset.Child
}

// ---- Attach on a host over the composed config service ----

func (s *mapcState) homeWithGolden() {
	s.home = temphome.Dir(s.tb)
	b, err := os.ReadFile(filepath.Join("testdata", "mapc", "attach-profile.golden"))
	if err != nil {
		s.tb.Fatal(err)
	}
	s.golden = b
	temphome.Write(s.tb, profile.LayerPath(s.home, profile.Web), string(b))
}

func (s *mapcState) freshHome() {
	s.home = temphome.Dir(s.tb)
	if _, err := os.Stat(profile.LayerPath(s.home, profile.Web)); !errors.Is(err, os.ErrNotExist) {
		s.tb.Fatalf("a fresh home already has a writable layer: %v", err)
	}
}

func (s *mapcState) headlessHome() {
	s.freshHome()
	s.headless = true
}

func (s *mapcState) scratchPlugin() { s.src = mapcStub(s.tb, mapcOffer) }

// sessions starts the host: the composed config service, the real tool
// pipeline, plugin.host's manager and boot.plugins.tool on a cordis root. The
// owner consents unless the host is headless. A creator-preset session and
// another session each get a live agent.
func (s *mapcState) sessions() {
	tb := s.tb
	s.cs = &mapcGuarded{Service: mapcCompose(tb, s.home)}
	root := cordis.New()
	root.Loggers().ClearExporters()
	tb.Cleanup(root.Dispose)
	wait := func(f *cordis.Fiber, err error) {
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			tb.Fatal(err)
		}
	}
	wait(root.Use(scope.Component, cordis.None{}))
	tab, err := scope.TableKey.Get(root)
	if err != nil {
		tb.Fatal(err)
	}
	ts := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
	sessions := session.NewService(root, memstore.New(), session.Config{})
	reg := agent.NewRegistry(root)
	m := host.NewManager(s.home, false, "0.0.0-test")
	var asks human.Registry
	if !s.headless {
		s.owner = &mapcOwner{}
		asks = s.owner
	}
	for _, err := range []error{
		mapcSecond(tools.Key.Provide(root, ts)),
		mapcSecond(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{}))),
		mapcSecond(sandbox.ServiceKey.Provide(root, sandbox.Service(mapcTrusted{}))),
		mapcSecond(session.Key.Provide(root, sessions)),
		mapcSecond(agent.Agents.Provide(root, reg)),
		mapcSecond(approval.Key.Provide(root, approval.New(approval.Config{Registry: asks}))),
		mapcSecond(plugin.Key.Provide(root, plugin.Service(m))),
		m.Bind(root),
		mapcSecond(plugins.LiveKey.Provide(root, plugins.Live{Config: s.cs})),
	} {
		if err != nil {
			tb.Fatal(err)
		}
	}
	wait(root.Use(pluginstool.Component, cordis.None{}))
	s.ts = ts

	agents := map[session.ID]*mapcMember{}
	if _, err := reg.SetFactory(root, agent.FactoryFunc(func(o *cordis.Context, c agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		sc, err := tab.New(o, string(c.Session))
		if err != nil {
			return nil, err
		}
		log, _ := sessions.Get(c.Session)
		a := &mapcMember{ref: ref, sess: log, sc: sc}
		agents[c.Session] = a
		return a, nil
	})); err != nil {
		tb.Fatal(err)
	}
	newAgent := func(preset string) *mapcMember {
		ss, err := sessions.Create(s.ctx, nil, session.CreateOptions{Header: session.Header{Preset: preset}})
		if err != nil {
			tb.Fatal(err)
		}
		h, err := reg.Create(root, agent.CreateOptions{Session: ss.ID(), Preset: preset})
		if err != nil {
			tb.Fatal(err)
		}
		tb.Cleanup(func() { _ = h.Dispose(context.Background()) })
		return agents[ss.ID()]
	}
	s.caller, s.other = newAgent("creator"), newAgent(agentpreset.Standard)
}

// call runs one plugin_manager call for a through the real pipeline.
func (s *mapcState) call(a *mapcMember, args string) tools.Result {
	v, err := s.ts.Resolve(s.ctx, tools.Target{Agent: a.ref, Scope: a.ScopeKey()})
	if err != nil {
		s.tb.Fatal(err)
	}
	defer v.Release()
	ctx, cancel := context.WithTimeout(s.ctx, mapcWait)
	defer cancel()
	res, err := s.ts.ExecuteBatch(ctx, tools.Batch{View: v, Log: mapcDiscard{},
		Calls: []tools.CallRequest{{ID: "c1", Name: pluginstool.ToolName, Arguments: args}}})
	if err != nil {
		s.tb.Fatal(err)
	}
	return res.Results[0]
}

func (s *mapcState) declared(a *mapcMember) []string {
	v, err := s.ts.Resolve(s.ctx, tools.Target{Agent: a.ref, Scope: a.ScopeKey()})
	if err != nil {
		s.tb.Fatal(err)
	}
	defer v.Release()
	var names []string
	for _, d := range tools.Declared(v) {
		names = append(names, d.Name())
	}
	return names
}

func (s *mapcState) attach() {
	args, _ := json.Marshal(map[string]string{"action": "attach", "dir": s.src})
	s.res = s.call(s.caller, string(args))
}

func (s *mapcState) attachSucceeded() {
	if s.res.IsError || !strings.Contains(s.res.Text, `"attached":{"id":"stub"`) {
		s.tb.Fatalf("attach: %+v", s.res)
	}
	if n := s.owner.asks.Load(); n != 1 {
		s.tb.Fatalf("the owner was asked %d times, want one consent", n)
	}
	if !mapcAttachedIn(s.tb, s.caller.sess) {
		s.tb.Fatal("the creator-preset session's log has no plugin-host/attached")
	}
}

func (s *mapcState) sessionOnly() {
	if got := s.declared(s.caller); !slices.Contains(got, mapcGreet) {
		s.tb.Fatalf("the creator-preset session does not declare %s: %v", mapcGreet, got)
	}
	if got := s.declared(s.other); slices.Contains(got, mapcGreet) {
		s.tb.Fatalf("another session declares %s: %v", mapcGreet, got)
	}
	if got := s.call(s.other, `{"action":"list"}`); got.IsError || strings.Contains(got.Text, `"attached":true`) {
		s.tb.Fatalf("another session's plugin_manager list shows the attachment: %+v", got)
	}
}

func (s *mapcState) noConfigEdit() {
	if n := s.cs.applied.Load(); n != 0 {
		s.tb.Fatalf("attach applied %d config edits", n)
	}
	if _, _, issues := loader.Compose(s.cs.Desired().Layers); len(issues) > 0 {
		s.tb.Fatalf("composition issues after the attach: %v", issues)
	}
}

func (s *mapcState) profileEqualsGolden() {
	after, err := os.ReadFile(profile.LayerPath(s.home, profile.Web))
	if err != nil {
		s.tb.Fatal(err)
	}
	if !bytes.Equal(after, s.golden) {
		s.tb.Fatalf("the profile file changed:\n%s\nwant the before-golden:\n%s", after, s.golden)
	}
}

func (s *mapcState) treeRead() {
	s.tb.Logf("composed plugin.host entries: %v", mapcHosts(s.cs.Service))
}

func (s *mapcState) oneBaseHost() { mapcOneBaseHost(s.tb, s.cs.Service) }

func (s *mapcState) layerHasNoEntry() {
	path := profile.LayerPath(s.home, profile.Web)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		s.tb.Fatal(err)
	}
	layer, _, err := profile.ParseLayer(profile.ProfileLabel, path, raw)
	if err != nil {
		s.tb.Fatal(err)
	}
	if len(layer.Ops) != 0 {
		s.tb.Fatalf("the writable layer holds %+v after the attach, want no entry", layer.Ops)
	}
}

func (s *mapcState) failsWith(reason string) {
	if !s.res.IsError || !strings.Contains(s.res.Text, reason) {
		s.tb.Fatalf("attach result %+v, want an error %s", s.res, reason)
	}
}

func (s *mapcState) noCopy() {
	attached := filepath.Join(s.home, "plugins", "attached")
	if es, err := os.ReadDir(attached); err == nil && len(es) > 0 {
		s.tb.Fatalf("%s holds %d entries, want none", attached, len(es))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.tb.Fatal(err)
	}
}

func (s *mapcState) noAttachedEvent() {
	log := session.ReadSession(nil)
	if s.web != nil {
		l, ok := s.web.sessions.Get(s.web.who.Session)
		if !ok {
			s.tb.Fatalf("session %s is gone", s.web.who.Session)
		}
		log = l
	} else {
		log = s.caller.sess
	}
	if mapcAttachedIn(s.tb, log) {
		s.tb.Fatal("the session log has plugin-host/attached")
	}
}

// ---- The real dsh plugin CLI ----

var mapcDigest = regexp.MustCompile(`(?m)^digest (sha256:[0-9a-f]+)\r?$`)

// mapcIsolated is an environment whose user directories are under dir and
// whose provider credentials are blank.
func mapcIsolated(dir string) []string {
	var env []string
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"} {
		env = append(env, name+"="+filepath.Join(dir, strings.ToLower(name)))
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"} {
		env = append(env, name+"=")
	}
	return env
}

func (s *mapcState) baseStackedHome() {
	s.home = temphome.New(s.tb).Root()
	s.env = append(mapcIsolated(s.tb.TempDir()), "DSH_HOME="+s.home)
	if owner, ok := mapcCompose(s.tb, s.home).Owner(mapcHostID); !ok || owner != profile.BundleLabel+"base" {
		s.tb.Fatalf("before any install %s is owned by %q (%v), want the base layer", mapcHostID, owner, ok)
	}
}

// dsh runs the real dsh on the home and returns its standard output.
func (s *mapcState) dsh(args ...string) string {
	h, err := launcher.Run(s.tb, 2*time.Minute, launcher.Program{
		Argv: append([]string{dshbin.Path(s.tb), "--home", s.home}, args...),
		Env:  s.env, Dir: filepath.Dir(s.home),
	})
	if err != nil {
		s.tb.Fatalf("dsh %v: %v\n%s%s", args, err, h.Stdout.String(), h.Stderr.String())
	}
	if code := h.Process.ExitCode(); code != 0 {
		s.tb.Fatalf("dsh %v exited %d:\n%s%s", args, code, h.Stdout.String(), h.Stderr.String())
	}
	return h.Stdout.String()
}

func (s *mapcState) inspected() {
	s.src = mapcStub(s.tb, mapcOffer)
	out := s.dsh("plugin", "inspect", s.src)
	m := mapcDigest.FindStringSubmatch(out)
	if m == nil {
		s.tb.Fatalf("dsh plugin inspect printed no digest:\n%s", out)
	}
	s.digest = m[1]
}

func (s *mapcState) pluginAdd() {
	s.dsh("plugin", "add", "--profile", profile.Web, "--digest", s.digest, "--grant", plugin.CapToolsOffer, s.src)
}

func (s *mapcState) insertsOnly() {
	path := profile.LayerPath(s.home, profile.Web)
	raw, err := os.ReadFile(path)
	if err != nil {
		s.tb.Fatal(err)
	}
	layer, _, err := profile.ParseLayer(profile.ProfileLabel, path, raw)
	if err != nil {
		s.tb.Fatal(err)
	}
	if len(layer.Ops) != 1 || layer.Ops[0].Kind != loader.OpInsert || layer.Ops[0].ID != plugins.Group {
		s.tb.Fatalf("writable layer ops %+v, want one insert into %s:\n%s", layer.Ops, plugins.Group, raw)
	}
	var got []string
	for _, e := range layer.Ops[0].Entries {
		got = append(got, e.Name+"@"+e.ID)
	}
	if want := []string{plugins.ToolComponent + "@" + plugins.ToolComponent, plugins.EntryName + "@stub"}; !slices.Equal(got, want) {
		s.tb.Fatalf("the insert holds %v, want %v", got, want)
	}
}

func (s *mapcState) noIssue(pattern string) {
	parts := strings.Split(pattern, "...")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(strings.TrimSpace(p))
	}
	re := regexp.MustCompile(strings.Join(parts, ".*"))
	_, _, issues := loader.Compose(mapcCompose(s.tb, s.home).Desired().Layers)
	for _, is := range issues {
		if re.MatchString(fmt.Sprint(is)) {
			s.tb.Fatalf("composition reports %v", is)
		}
	}
	if len(issues) > 0 {
		s.tb.Fatalf("composition issues: %v", issues)
	}
}

func (s *mapcState) stillOneBaseHost() { mapcOneBaseHost(s.tb, mapcCompose(s.tb, s.home)) }

// ---- The booted web host (P-29) ----

// mapcWebHost is the shipped web profile booted in process on a temp home.
type mapcWebHost struct {
	opts     boot.Options
	mgr      *plugins.Manager
	app      *bootlaunch.Control
	stderr   *testkit.Buffer
	tools    tools.Service
	plugins  plugin.Service
	sessions session.Service
	who      agent.Ref
	answer   *answerer.Answerer
	pid      int
}

// mapcProbe is what the probe in the plugins group hands the test.
type mapcProbe struct {
	c        *cordis.Context
	tools    tools.Service
	plugins  plugin.Service
	sessions session.Service
	reg      human.Registry
	who      agent.Ref
}

// mapcRouteItem is the x.route catalogue item: the scripted model route on
// llm.runtime (no turn is scripted, so no request may reach it).
func mapcRouteItem(tb *mapcTB) catalog.Item {
	return catalog.Item{Name: "x.route", Component: cordis.Define("x.route", func(ctx *cordis.Context, _ cordis.None) error {
		rt, err := llm.RuntimeKey.Get(ctx)
		if err != nil {
			return err
		}
		_, err = ctx.Effect("x.route", func() (cordis.Disposer, error) {
			reg, err := rt.Register("x.route", llm.Route{ID: "fake", Models: []llm.Model{{Name: model.ModelName}},
				Adapter: model.NewAdapter(model.NewTransport(tb))})
			if err != nil {
				return nil, err
			}
			return func() error { reg.Close(); return nil }, nil
		})
		return err
	}, cordis.WithInject(llm.RuntimeKey.Name()))}
}

func (s *mapcState) installed() {
	tb := s.tb
	def := mapcWeb(tb)
	def.Reload = 20 * time.Millisecond
	s.home = filepath.Join(temphome.Short(tb), "home")
	if err := home.Ensure(home.New(s.home)); err != nil {
		tb.Fatal(err)
	}
	found := make(chan mapcProbe, 1)
	probe := catalog.Item{Name: "x.attach-probe", Component: cordis.Define("x.attach-probe", func(c *cordis.Context, _ cordis.None) error {
		p := mapcProbe{c: c}
		var err error
		if p.tools, err = tools.Key.Get(c); err != nil {
			return err
		}
		if p.plugins, err = plugin.Key.Get(c); err != nil {
			return err
		}
		if p.sessions, err = session.Key.Get(c); err != nil {
			return err
		}
		if p.reg, err = human.Key.Get(c); err != nil {
			return err
		}
		ss, err := p.sessions.Create(context.Background(), c, session.CreateOptions{Header: session.Header{Preset: "creator"}})
		if err != nil {
			return err
		}
		p.who = agent.Ref{Session: ss.ID(), Incarnation: 1}
		select {
		case found <- p:
		default:
		}
		return nil
	}, cordis.WithInject(tools.Key.Name(), plugin.Key.Name(), session.Key.Name(), human.Key.Name()))}
	seam := catalog.Item{Name: "x.trusted-sandbox", Component: cordis.Define("x.trusted-sandbox", func(c *cordis.Context, _ cordis.None) error {
		_, err := sandbox.ServiceKey.Provide(c, sandbox.Service(mapcTrusted{}))
		return err
	})}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{mapcRouteItem(tb), probe, seam})...)
	if err != nil {
		tb.Fatal(err)
	}
	w := &mapcWebHost{stderr: &testkit.Buffer{}}
	w.opts = boot.Options{
		Request: bootlaunch.Request{Args: []string{"dsh", def.Name}, Cwd: filepath.Dir(s.home), Home: s.home, Profile: def.Name},
		Profile: def, Catalog: cat, UserManager: mapcNoScope{},
	}
	if w.mgr, err = boot.PluginManager(s.ctx, w.opts, nil); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = w.mgr.Close(context.Background()) })
	src := mapcStub(tb, mapcOffer)
	rep, err := w.mgr.Inspect(s.ctx, src)
	if err != nil || !rep.OK() {
		tb.Fatalf("inspect: %v %v", err, rep.Err())
	}
	if _, err := w.mgr.Add(s.ctx, src, rep.Digest, []plugin.Capability{{Name: plugin.CapToolsOffer}}, plugins.AddOptions{AcceptUnenforced: true}); err != nil {
		tb.Fatal(err)
	}
	s.web = w
	s.webFound = found
}

func (s *mapcState) booted() {
	tb, w := s.tb, s.web
	overlay := filepath.Join(filepath.Dir(s.home), "overlay.yml")
	temphome.Write(tb, overlay, "- insert:\n    - id: route\n      name: x.route\n"+
		"- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n"+
		"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n"+
		"- id: plugins\n  insert:\n    - id: probe\n      name: x.attach-probe\n"+
		"- id: sandbox.local\n  remove: true\n- insert:\n    - id: trusted-sandbox\n      name: x.trusted-sandbox\n")
	w.opts.Request.Overlays = []string{overlay}
	w.app = bootlaunch.NewApp()
	w.opts.App, w.opts.Stderr = w.app, w.stderr
	in, pw := io.Pipe()
	w.opts.Stdio = &bootlaunch.Stdio{In: in, Out: io.Discard}
	done, joined := make(chan int, 1), make(chan struct{})
	opts := w.opts
	go func() {
		defer close(joined)
		done <- boot.Process(context.Background(), opts)
	}()
	tb.Cleanup(func() {
		w.app.Stop(bootlaunch.Requested, output.OK)
		_ = pw.Close()
		select {
		case <-joined:
			if status := <-done; status != output.OK {
				tb.Errorf("web stopped with %d:\n%s", status, w.stderr.String())
			}
		case <-time.After(mapcWait):
			tb.Errorf("web did not return after the stop:\n%s", w.stderr.String())
		}
	})
	select {
	case <-w.app.Ready():
	case status := <-done:
		done <- status
		tb.Fatalf("web ended with %d before ready:\n%s", status, w.stderr.String())
	case <-time.After(60 * time.Second):
		tb.Fatalf("web never reached ready:\n%s", w.stderr.String())
	}
	var p mapcProbe
	select {
	case p = <-s.webFound:
	case <-time.After(10 * time.Second):
		tb.Fatalf("no probe in the plugins group:\n%s", w.stderr.String())
	}
	w.tools, w.plugins, w.sessions, w.who = p.tools, p.plugins, p.sessions, p.who
	// The owner's answerer has no scripted reply: any ask fails the scenario.
	w.answer = answerer.Register(tb, p.c, p.reg, "x.owner")
	if _, err := p.reg.Bind(p.c, p.who, human.Binding{Channel: "x.owner"}); err != nil {
		tb.Fatal(err)
	}
	if got := s.modelAuthored(); got != host.ModelAuthoredAsk {
		tb.Fatalf("modelAuthored %q before the merge, want %s", got, host.ModelAuthoredAsk)
	}
}

func (s *mapcState) modelAuthored() string {
	m, ok := s.web.plugins.(interface{ ModelAuthored() string })
	if !ok {
		s.tb.Fatalf("plugin.Service %T reports no modelAuthored", s.web.plugins)
	}
	return m.ModelAuthored()
}

func (s *mapcState) stubRunning() {
	w := s.web
	mapcWaitFor(s.tb, "the installed stub running", w.stderr, func() bool {
		ds := w.plugins.Plugins()
		if len(ds) == 1 && ds[0].Status.State == plugin.StateRunning && ds[0].Pid != 0 {
			w.pid = ds[0].Pid
		}
		return w.pid != 0
	})
}

func (s *mapcState) mergeLayer(merge, id string) {
	key, value, ok := strings.Cut(merge, ":")
	if !ok {
		s.tb.Fatalf("merge %q is not key: value", merge)
	}
	path := profile.LayerPath(s.home, profile.Web)
	held, err := os.ReadFile(path)
	if err != nil {
		s.tb.Fatal(err)
	}
	temphome.Write(s.tb, path, string(held)+"- id: "+id+"\n  merge:\n    "+strings.TrimSpace(key)+": "+strings.TrimSpace(value)+"\n")
	want := strings.TrimSpace(value)
	mapcWaitFor(s.tb, "plugin.host taking "+merge, s.web.stderr, func() bool { return s.modelAuthored() == want })
}

func (s *mapcState) attachScratch() {
	w := s.web
	v, err := w.tools.Resolve(s.ctx, tools.Target{Agent: w.who})
	if err != nil {
		s.tb.Fatal(err)
	}
	defer v.Release()
	args, _ := json.Marshal(map[string]string{"action": "attach", "dir": mapcStub(s.tb, mapcOffer)})
	ctx, cancel := context.WithTimeout(s.ctx, mapcWait)
	defer cancel()
	res, err := w.tools.ExecuteBatch(ctx, tools.Batch{View: v, Log: mapcDiscard{}, Origin: tools.OriginUser,
		Calls: []tools.CallRequest{{ID: "c1", Name: pluginstool.ToolName, Arguments: string(args)}}})
	if err != nil {
		s.tb.Fatal(err)
	}
	s.res = res.Results[0]
}

func (s *mapcState) keepsPid() {
	ds := s.web.plugins.Plugins()
	if len(ds) != 1 || ds[0].Pid != s.web.pid || ds[0].Status.State != plugin.StateRunning {
		s.tb.Fatalf("the installed stub after the merge: %+v, want still running as pid %d", ds, s.web.pid)
	}
}

func (s *mapcState) askedNothing() {
	if asked := s.web.answer.Asked(); len(asked) != 0 {
		s.tb.Fatalf("the owner was asked %d times, want none: %+v", len(asked), asked)
	}
}

// ---- plugin.host's config (P-29) ----

type mapcLoad struct {
	resolved string
	err      error
	provided bool
}

// mapcJSON is a one-level YAML flow map, such as {modelAuthored: off}, as JSON.
func mapcJSON(tb *mapcTB, flow string) string {
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(flow), "{"), "}"))
	if body == "" {
		return ""
	}
	m := map[string]string{}
	for _, kv := range strings.Split(body, ",") {
		k, v, ok := strings.Cut(kv, ":")
		if !ok {
			tb.Fatalf("config %q is not a flow map", flow)
		}
		m[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// load mounts plugin.host with raw on a fresh tree of its dependencies.
func (s *mapcState) load(raw string) mapcLoad {
	tb := s.tb
	root := cordis.New()
	root.Loggers().ClearExporters()
	tb.Cleanup(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		tb.Fatal(err)
	}
	tab, err := scope.TableKey.Get(root)
	if err != nil {
		tb.Fatal(err)
	}
	ts := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
	for _, err := range []error{
		mapcSecond(tools.Key.Provide(root, ts)),
		mapcSecond(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{}))),
		mapcSecond(sandbox.ServiceKey.Provide(root, sandbox.Service(mapcTrusted{}))),
	} {
		if err != nil {
			tb.Fatal(err)
		}
	}
	f, err = root.Use(host.Component, json.RawMessage(raw))
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		_, ok := plugin.Key.Lookup(root)
		return mapcLoad{err: err, provided: ok}
	}
	svc, err := plugin.Key.Get(root)
	if err != nil {
		tb.Fatal(err)
	}
	m, ok := svc.(interface{ ModelAuthored() string })
	if !ok {
		tb.Fatalf("plugin.Service %T reports no modelAuthored", svc)
	}
	return mapcLoad{resolved: m.ModelAuthored(), provided: true}
}

func (s *mapcState) hostLoadable() { s.loads = map[string]mapcLoad{} }

func (s *mapcState) loadThree(off, maybe string) {
	for _, flow := range []string{"", off, maybe} {
		s.loads[flow] = s.load(mapcJSON(s.tb, flow))
	}
}

func (s *mapcState) resolvesTo(flow, want string) {
	l, ok := s.loads[flow]
	if !ok {
		s.tb.Fatalf("the config %q was never loaded", flow)
	}
	if l.err != nil || l.resolved != want {
		s.tb.Fatalf("config %q: modelAuthored %q (%v), want %q", flow, l.resolved, l.err, want)
	}
}

func (s *mapcState) emptyResolves(want string) { s.resolvesTo("", want) }

func (s *mapcState) failsNaming(flow, name string) {
	l, ok := s.loads[flow]
	if !ok {
		s.tb.Fatalf("the config %q was never loaded", flow)
	}
	if l.err == nil || !strings.Contains(l.err.Error(), name) {
		s.tb.Fatalf("config %q: load error %v, want one naming %s", flow, l.err, name)
	}
	s.failed = flow
}

func (s *mapcState) noService() {
	if l := s.loads[s.failed]; l.err == nil || l.provided {
		s.tb.Fatalf("the failed load %q provided plugin.Service (err %v)", s.failed, l.err)
	}
}

// ---- Resume does not restore an attached plugin (P-30) ----

// mapcSDK is one real `dsh --home <home> --profile sdk` speaking the SDK
// protocol over its stdio.
type mapcSDK struct {
	tb *mapcTB
	s  *launcher.Session
}

type mapcRelease struct {
	argv    []string
	home    string
	work    string
	env     []string
	src     string
	p       *model.Provider
	sid     string
	mu      sync.Mutex
	outcome string
	asks    []protocol.ApprovalRequest
	host    *mapcSDK
	evs     []protocol.Event
	before  int
}

func (r *mapcRelease) start(tb *mapcTB, ctx context.Context) *mapcSDK {
	h := &mapcSDK{tb: tb}
	h.s = launcher.Start(tb, launcher.Program{
		Argv: r.argv, Env: r.env, Dir: r.work,
		RPC: jsonrpc.Options{Methods: map[string]jsonrpc.Handler{
			"approval/request": func(_ context.Context, raw json.RawMessage) (any, error) {
				var q protocol.ApprovalRequest
				if err := json.Unmarshal(raw, &q); err != nil {
					return nil, err
				}
				r.mu.Lock()
				defer r.mu.Unlock()
				r.asks = append(r.asks, q)
				if r.outcome == "" {
					return nil, errors.New("no consent is scripted yet")
				}
				return protocol.ApprovalResult{Outcome: r.outcome}, nil
			},
		}},
	})
	var info protocol.InitializeResult
	h.call(ctx, "initialize", protocol.InitializeParams{ProtocolVersions: []int{protocol.Version},
		ClientInfo: protocol.Implementation{Name: "stage-5.6-e2e", Version: "1"}, Capabilities: protocol.ClientCapabilities{Approvals: true}}, &info)
	return h
}

func (h *mapcSDK) call(ctx context.Context, method string, params, result any) {
	if err := h.s.Client.Call(ctx, method, params, result); err != nil {
		h.tb.Fatalf("%s: %v\nstderr:\n%s", method, err, h.s.Stderr.String())
	}
}

func (h *mapcSDK) prompt(ctx context.Context, id, text string) {
	var r protocol.SessionPromptResult
	h.call(ctx, "session/prompt", protocol.SessionPromptParams{SessionID: id,
		Content: []protocol.ContentBlock{{Type: "text", Text: text}}}, &r)
	h.call(ctx, "session/wait", protocol.SessionRef{SessionID: id}, &protocol.LastSeqResult{})
}

func (h *mapcSDK) history(ctx context.Context, id string) []protocol.Event {
	var all []protocol.Event
	after := int64(-1)
	for {
		var r protocol.SessionHistoryResult
		h.call(ctx, "session/history", map[string]any{"sessionId": id, "afterSeq": after, "limit": 5000}, &r)
		all = append(all, r.Events...)
		if !r.More || len(r.Events) == 0 {
			return all
		}
		after = r.Events[len(r.Events)-1].Seq
	}
}

// mapcPayload decodes an event's data into v; a payload committed as a JSON
// string holding the object is unwrapped first.
func mapcPayload(tb *mapcTB, ev protocol.Event, v any) {
	raw := []byte(ev.Data)
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = []byte(s)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		tb.Fatalf("event %d %s: %v: %s", ev.Seq, ev.Type, err, ev.Data)
	}
}

// mapcDeclared are the tool names an openai-chat request body declares.
func mapcDeclared(tb *mapcTB, body []byte) []string {
	var req struct {
		Tools []struct {
			Function struct{ Name string } `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		tb.Fatalf("request body: %v", err)
	}
	var names []string
	for _, tl := range req.Tools {
		names = append(names, tl.Function.Name)
	}
	return names
}

func mapcDetached(tb *mapcTB, evs []protocol.Event) []host.Detached {
	var out []host.Detached
	for _, ev := range evs {
		if ev.Type != host.DetachedType.Name() {
			continue
		}
		var d host.Detached
		mapcPayload(tb, ev, &d)
		if d.ID == "stub" {
			out = append(out, d)
		}
	}
	return out
}

// mapcToolCall is a streamed openai-chat turn calling tool name once with args.
func mapcToolCall(id, name, args string) model.Response {
	quoted, _ := json.Marshal(args)
	return model.SSE(
		fmt.Sprintf(`{"id":"c","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%q,"arguments":%s}}]}}]}`,
			id, name, quoted),
		`{"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"id":"c","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3}}`,
		`[DONE]`,
	)
}

// mapcCreatorDecl is the shipped creator.yml indented as the config of a
// layer's agent.preset entry.
func mapcCreatorDecl(tb *mapcTB) string {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "boot", "agentpreset", "presets", "creator.yml"))
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := agentpreset.ParseDeclaration("creator.yml", data, "creator"); err != nil {
		tb.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = "        " + l
		}
	}
	return strings.Join(lines, "\n")
}

func (s *mapcState) realSDK(cmd string) {
	tb := s.tb
	words := strings.Fields(cmd)
	if len(words) < 2 || words[0] != "dsh" {
		tb.Fatalf("%q is not a dsh command line", cmd)
	}
	root := tb.TempDir()
	r := &mapcRelease{work: filepath.Join(root, "work")}
	temphome.Write(tb, filepath.Join(r.work, "README.md"), "x\n")
	caps := []plugin.Capability{{Name: plugin.CapToolsOffer}}
	if runtime.GOOS == "windows" {
		// A Windows restricted token cannot deny the network and an attach has
		// no acceptUnenforced, so the stub asks net.outbound and the consent grants it.
		caps = append(caps, plugin.Capability{Name: plugin.CapNetOutbound})
	}
	r.src = mapcStub(tb, caps)
	attachArgs, _ := json.Marshal(map[string]string{"action": "attach", "dir": r.src})
	r.p = model.NewProvider(tb,
		mapcToolCall("call_attach", pluginstool.ToolName, string(attachArgs)),
		model.ChatText("attached"),
		mapcToolCall("call_list", pluginstool.ToolName, `{"action":"list"}`),
		model.ChatText("listed"),
	)
	layout := temphome.New(tb)
	r.home = layout.Root()
	baseURL, _ := json.Marshal(r.p.URL + "/v1")
	temphome.UserLayer(tb, r.home, fmt.Sprintf(`- insert:
    - id: keyed
      name: %[2]s
      config:
        baseURL: %[1]s
        key: secret://dshtest/attach-key
        models: [gpt-test]
    - id: human.secrets
      name: human.secrets
    - id: preset.creator
      name: agent.preset
      config:
%[3]s
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]s
`, baseURL, builtin.OpenAIChatName, mapcCreatorDecl(tb)))
	ref, err := secret.Parse("secret://dshtest/attach-key")
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := secret.NewStore(file.New(layout.Secrets(), file.Options{})).Set(s.ctx, ref, secret.NewValue("dshtest-attach-key"), ""); err != nil {
		tb.Fatal(err)
	}
	r.env = mapcIsolated(root)
	r.argv = append([]string{dshbin.Path(tb), "--home", r.home}, words[1:]...)
	r.host = r.start(tb, s.ctx)
	s.rel = r
}

func (s *mapcState) creatorAttached(outcome string) {
	r := s.rel
	r.mu.Lock()
	r.outcome = outcome
	r.mu.Unlock()
	var created protocol.SessionCreateResult
	r.host.call(s.ctx, "session/create", protocol.SessionCreateParams{Cwd: r.work, AgentPreset: "creator",
		Model: &protocol.ModelRoute{Provider: "openai-chat", Model: "gpt-test"}}, &created)
	r.sid = created.SessionID
	r.host.prompt(s.ctx, r.sid, "write a plugin and attach it")
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.ContainsFunc(r.asks, func(a protocol.ApprovalRequest) bool { return strings.Contains(a.Reason, "attach plugin stub") }) {
		s.tb.Fatalf("the host sent no attach consent (%d approval requests)\nstderr:\n%s", len(r.asks), r.host.s.Stderr.String())
	}
}

func (s *mapcState) attachedAndDeclared() {
	r := s.rel
	attached := 0
	for _, ev := range r.host.history(s.ctx, r.sid) {
		if ev.Type == host.AttachedType.Name() {
			var a host.Attached
			mapcPayload(s.tb, ev, &a)
			if a.ID == "stub" {
				attached++
			}
		}
	}
	if attached != 1 {
		s.tb.Fatalf("the history holds %d plugin-host/attached for stub, want 1\nstderr:\n%s", attached, r.host.s.Stderr.String())
	}
	seen := r.p.Seen()
	if len(seen) != 2 || !slices.Contains(mapcDeclared(s.tb, seen[1].Body), mapcGreet) {
		s.tb.Fatalf("after the attach the provider got %d requests; the second must declare %s\n%s", len(seen), mapcGreet, r.host.s.Stderr.String())
	}
}

func (s *mapcState) killed() {
	h := s.rel.host
	ctx, cancel := context.WithTimeout(context.Background(), 3*launcher.Grace)
	defer cancel()
	if err := h.s.Process.StopTree(ctx, 0); err != nil {
		s.tb.Fatalf("kill: %v", err)
	}
	_ = h.s.Client.Close()
}

func (s *mapcState) resumedOnSecond() {
	r := s.rel
	r.host = r.start(s.tb, s.ctx)
	var resumed protocol.SessionResumeResult
	r.host.call(s.ctx, "session/resume", protocol.SessionResumeParams{SessionID: r.sid}, &resumed)
	r.host.prompt(s.ctx, r.sid, "list the plugins")
	r.evs = r.host.history(s.ctx, r.sid)
}

func (s *mapcState) oneDetached(reason string) {
	r := s.rel
	got := mapcDetached(s.tb, r.evs)
	if len(got) != 1 || string(got[0].Reason) != reason {
		s.tb.Fatalf("after the resume the history holds detached %+v for stub, want exactly one %s\nstderr:\n%s", got, reason, r.host.s.Stderr.String())
	}
	r.before = len(got)
}

func (s *mapcState) resumedDeclaresNoStub() {
	r := s.rel
	seen := r.p.Seen()
	if len(seen) != 4 {
		s.tb.Fatalf("the provider got %d requests, want 4\nstderr:\n%s", len(seen), r.host.s.Stderr.String())
	}
	for _, name := range mapcDeclared(s.tb, seen[2].Body) {
		if strings.HasPrefix(name, "plugin__stub__") {
			s.tb.Fatalf("the resumed request declares %s", name)
		}
	}
}

func (s *mapcState) listShowsNoAttachment() {
	var results []event.ToolResultPayload
	for _, ev := range s.rel.evs {
		if ev.Type != event.ToolResult.Name() {
			continue
		}
		var p event.ToolResultPayload
		mapcPayload(s.tb, ev, &p)
		if p.CallID == "call_list" {
			results = append(results, p)
		}
	}
	if len(results) != 1 {
		s.tb.Fatalf("the history holds %d tool/result events for call_list, want 1", len(results))
	}
	res := results[0]
	if res.IsError {
		s.tb.Fatalf("the plugin_manager list result is an error: %s", mapcResultText(s.tb, res))
	}
	var out pluginstool.Out
	text := mapcResultText(s.tb, res)
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		s.tb.Fatalf("the plugin_manager list result is not a %s Out: %v: %s", pluginstool.ToolName, err, text)
	}
	for _, p := range out.Plugins {
		if p.ID == "stub" || p.Attached {
			s.tb.Fatalf("the list result shows the attachment %+v: %s", p, text)
		}
	}
}

// mapcResultText is the text of the tool_result block a tool/result payload
// carries for its call.
func mapcResultText(tb *mapcTB, p event.ToolResultPayload) string {
	for _, b := range p.Message.Blocks() {
		if b.Kind != vocab.KindToolResult || b.ToolResult == nil || b.ToolResult.CallID != p.CallID {
			continue
		}
		var sb strings.Builder
		for _, part := range b.ToolResult.Parts {
			if part.Text != nil {
				sb.WriteString(part.Text.Text)
			}
		}
		return sb.String()
	}
	tb.Fatalf("the tool/result for %s carries no tool_result block", p.CallID)
	return ""
}

func (s *mapcState) closedAndResumed() {
	r := s.rel
	var closed protocol.LastSeqResult
	r.host.call(s.ctx, "session/close", protocol.SessionRef{SessionID: r.sid}, &closed)
	var resumed protocol.SessionResumeResult
	r.host.call(s.ctx, "session/resume", protocol.SessionResumeParams{SessionID: r.sid}, &resumed)
	r.evs = r.host.history(s.ctx, r.sid)
}

func (s *mapcState) noFurtherDetached() {
	if got := mapcDetached(s.tb, s.rel.evs); len(got) != s.rel.before {
		s.tb.Fatalf("the reactivation after session/close appended detached: %+v", got)
	}
}

// ---- The creator preset ----

func (s *mapcState) shippedCreator() {
	cat, err := builtin.Catalog()
	if err != nil {
		s.tb.Fatal(err)
	}
	if s.decls, err = agentpreset.ShippedAll(); err != nil {
		s.tb.Fatal(err)
	}
	for _, is := range agentpreset.Validate(agentpreset.Config{Default: agentpreset.Standard}, s.decls, cat) {
		if strings.HasPrefix(is.String(), "preset creator") {
			s.tb.Errorf("creator.yml: %v", is)
		}
	}
}

func (s *mapcState) composed() {
	var err error
	if s.creator, err = agentpreset.Compose(s.decls, "creator"); err != nil {
		s.tb.Fatal(err)
	}
}

func (s *mapcState) equalsGolden() {
	var sb strings.Builder
	for _, key := range slices.Sorted(maps.Keys(s.creator)) {
		c := s.creator[key]
		fmt.Fprintf(&sb, "%s component=%s", key, c.Component)
		if c.Disabled {
			sb.WriteString(" disabled")
		}
		if len(c.Config) > 0 {
			fmt.Fprintf(&sb, " config=%s", c.Config)
		}
		sb.WriteByte('\n')
	}
	want, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "boot", "builtin", "testdata", "creator.golden"))
	if err != nil {
		s.tb.Fatal(err)
	}
	if got := sb.String(); got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		s.tb.Fatalf("creator composes to\n%s\nwant testdata/creator.golden\n%s", got, want)
	}
}

func (s *mapcState) standardPlus() {
	std, err := agentpreset.Compose(s.decls, agentpreset.Standard)
	if err != nil {
		s.tb.Fatal(err)
	}
	added := map[string]string{"boot.plugins.tool": plugins.ToolComponent, "harness-docs": builtin.SkillHarnessDocsName}
	for key, component := range added {
		if _, inStd := std[key]; inStd {
			s.tb.Errorf("standard already has %s", key)
		}
		if got := s.creator[key].Component; got != component {
			s.tb.Errorf("creator %s component = %q, want %q", key, got, component)
		}
	}
	for key, c := range std {
		got, ok := s.creator[key]
		switch {
		case !ok:
			s.tb.Errorf("creator drops standard's %s", key)
		case key == "persona":
			var sp, cp struct{ Prefix string }
			if json.Unmarshal(c.Config, &sp) != nil || json.Unmarshal(got.Config, &cp) != nil || !strings.HasPrefix(cp.Prefix, sp.Prefix+" ") {
				s.tb.Errorf("creator persona %q does not extend standard's %q", cp.Prefix, sp.Prefix)
			}
		case !reflect.DeepEqual(got, c):
			s.tb.Errorf("creator %s = %+v, want standard's %+v", key, got, c)
		}
	}
	if len(s.creator) != len(std)+len(added) {
		s.tb.Errorf("creator has %d children, want standard's %d plus %d", len(s.creator), len(std), len(added))
	}
}

// ---- Step trace ----

// mapcKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var mapcKW map[string][]string

func mapcKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(mapcFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

type mapcTraced struct {
	id, text string
	done     bool
}

// mapcTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type mapcTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []mapcTraced
	start   time.Time
	failed  bool
}

func (tr *mapcTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = mapcTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(mapcKW[tr.name]) {
			kw = mapcKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, mapcTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			// The scenario already fails; godog carries err on.
			return c, nil
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := mapcKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

// mapcLit is the anchored pattern of a step text with no argument.
func mapcLit(text string) string { return "^" + regexp.QuoteMeta(text) + "$" }

// mapcLifecycle gives each scenario a fresh state over suiteT's TB, and ends it
// by running its cleanups. A cleanup failure fails the scenario.
func mapcLifecycle(ctx *godog.ScenarioContext, s *mapcState, suiteT func() testing.TB, out io.Writer) {
	var cancel context.CancelFunc = func() {}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		t := suiteT()
		if t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = mapcState{tb: &mapcTB{TB: t}}
		s.ctx, cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		return c, nil
	})
	// Registered before the trace, so godog runs it first: the scenario's hosts,
	// processes and homes are released and checked before the trace check.
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		defer cancel()
		if s.tb == nil {
			return c, nil
		}
		if cerr := s.tb.end(); cerr != nil {
			fmt.Fprintf(out, "  -> error: cleanup: %s\n", strings.SplitN(cerr.Error(), "\n", 2)[0])
			return c, fmt.Errorf("cleanup: %w", cerr)
		}
		return c, nil
	})
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_model_authored_plugin_attach_and_creator_preset(ctx *godog.ScenarioContext) {
	s := &mapcState{}
	mapcLifecycle(ctx, s, func() testing.TB {
		if mapcSuite.t == nil {
			return nil
		}
		return mapcSuite.t
	}, os.Stdout)
	(&mapcTrace{}).register(ctx)

	do := func(f func()) func() error { return func() error { return s.tb.run(f) } }
	do1 := func(f func(string)) func(string) error {
		return func(a string) error { return s.tb.run(func() { f(a) }) }
	}
	do2 := func(f func(string, string)) func(string, string) error {
		return func(a, b string) error { return s.tb.run(func() { f(a, b) }) }
	}

	ctx.Step(mapcLit("a temp home whose profile file holds the committed before-golden and no plugin was ever installed"), do(s.homeWithGolden))
	ctx.Step(mapcLit("a model-written stub plugin in a scratch dir"), do(s.scratchPlugin))
	ctx.Step(mapcLit("a creator-preset session and another session on a host over the composed config service"), do(s.sessions))
	ctx.Step(mapcLit("the owner consents and plugin_manager attach runs for the creator-preset session"), do(s.attach))
	ctx.Step(mapcLit("the attach succeeds after exactly one consent"), do(s.attachSucceeded))
	ctx.Step(mapcLit("the stub's tool is declared in that session only"), do(s.sessionOnly))
	ctx.Step(mapcLit("the attach applied no config edit"), do(s.noConfigEdit))
	ctx.Step(mapcLit("the profile file bytes equal the before-golden"), do(s.profileEqualsGolden))

	ctx.Step(mapcLit("a fresh temp home on a base-stacked profile with no writable-layer plugin entries"), do(s.freshHome))
	ctx.Step(mapcLit("the composed tree is read"), do(s.treeRead))
	ctx.Step(mapcLit("the tree holds exactly one plugin.host, at plugins/plugin.host owned by the base layer"), do(s.oneBaseHost))
	ctx.Step(mapcLit("the writable layer file still has no entry"), do(s.layerHasNoEntry))

	ctx.Step(mapcLit("a fresh temp home on a base-stacked profile"), do(s.baseStackedHome))
	ctx.Step(mapcLit("testkit/stubplugin in a plugin dir, inspected by the real dsh plugin inspect"), do(s.inspected))
	ctx.Step(mapcLit("dsh plugin add installs testkit/stubplugin"), do(s.pluginAdd))
	ctx.Step(mapcLit("the writable layer inserts only boot.plugins.tool and plugin.entry@stub into the group plugins"), do(s.insertsOnly))
	ctx.Step(`^composition reports no "([^"]*)" issue$`, do1(s.noIssue))
	ctx.Step(mapcLit("the composed tree still holds exactly one plugin.host, owned by the base layer"), do(s.stillOneBaseHost))

	ctx.Step(mapcLit("a headless host on a fresh temp home, with no owner to answer"), do(s.headlessHome))
	ctx.Step(mapcLit("plugin_manager attach is called for the creator-preset session"), do(s.attach))
	ctx.Step(`^it fails "([^"]*)"$`, do1(s.failsWith))
	ctx.Step(mapcLit("no copy is made under the home"), do(s.noCopy))
	ctx.Step(mapcLit("the session log has no plugin-host/attached"), do(s.noAttachedEvent))

	ctx.Step(mapcLit("a fresh temp home on a base-stacked profile with testkit/stubplugin installed"), do(s.installed))
	ctx.Step(mapcLit("the host booted on that home, with a creator-preset session and a fake owner answerer"), do(s.booted))
	ctx.Step(mapcLit("the installed stub is running"), do(s.stubRunning))
	ctx.Step(`^the writable layer merges "([^"]*)" into "([^"]*)"$`, do2(s.mergeLayer))
	ctx.Step(mapcLit("plugin_manager attach is then called on a scratch plugin dir"), do(s.attachScratch))
	ctx.Step(mapcLit("the installed stub keeps its process id"), do(s.keepsPid))
	ctx.Step(`^the attach fails "([^"]*)"$`, do1(s.failsWith))
	ctx.Step(mapcLit("the answerer was asked nothing"), do(s.askedNothing))
	ctx.Step(mapcLit(`"<home>/plugins/attached" holds nothing`), do(s.noCopy))

	ctx.Step(mapcLit("plugin.host loaded in a test tree"), do(s.hostLoadable))
	ctx.Step(`^its config is empty, "([^"]*)" or "([^"]*)"$`, do2(s.loadThree))
	ctx.Step(`^the empty config resolves modelAuthored to "([^"]*)"$`, do1(s.emptyResolves))
	ctx.Step(`^"([^"]*)" resolves it to "([^"]*)"$`, do2(s.resolvesTo))
	ctx.Step(`^"([^"]*)" fails the load with an error naming "([^"]*)"$`, do2(s.failsNaming))
	ctx.Step(mapcLit("the failed load provides no plugin.Service"), do(s.noService))

	ctx.Step(`^a real "([^"]*)" on a temp home with a scripted loopback model provider$`, do1(s.realSDK))
	ctx.Step(`^its creator-preset session attached the stub plugin after an "([^"]*)" consent$`, do1(s.creatorAttached))
	ctx.Step(mapcLit("the history holds plugin-host/attached and the provider's next request declared the stub's tool"), do(s.attachedAndDeclared))
	ctx.Step(mapcLit("the host is killed"), do(s.killed))
	ctx.Step(mapcLit("a second host on the same home resumes the session and is prompted"), do(s.resumedOnSecond))
	ctx.Step(`^the history holds exactly one plugin-host/detached with reason "([^"]*)" for the stub$`, do1(s.oneDetached))
	ctx.Step(mapcLit("the resumed request declares no stub tool"), do(s.resumedDeclaresNoStub))
	ctx.Step(mapcLit("the plugin_manager list result shows no attachment"), do(s.listShowsNoAttachment))
	ctx.Step(mapcLit("the session is closed with session/close and resumed again on that host"), do(s.closedAndResumed))
	ctx.Step(mapcLit("the reactivation appends no further plugin-host/detached"), do(s.noFurtherDetached))

	ctx.Step(mapcLit("the shipped creator.yml"), do(s.shippedCreator))
	ctx.Step(mapcLit("it is composed"), do(s.composed))
	ctx.Step(mapcLit("the entry list equals testdata/creator.golden"), do(s.equalsGolden))
	ctx.Step(mapcLit("it is the standard preset plus boot.plugins.tool and harness-docs"), do(s.standardPlus))
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_model_authored_plugin_attach_and_creator_preset(t *testing.T) {
	mapcSuite.t = t
	t.Cleanup(func() { mapcSuite.t = nil })
	var err error
	if mapcKW, err = mapcKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	t.Run("cleanup_failures_fail_the_scenario", mapcCleanupFailuresFailTheScenario)
	if t.Failed() {
		t.FailNow()
	}
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_model_authored_plugin_attach_and_creator_preset",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_model_authored_plugin_attach_and_creator_preset,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{mapcFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the model-authored plugin attach and creator preset scenarios failed")
	}
}

// mapcCleanupFailuresFailTheScenario guards the suite's own teardown: a cleanup
// that records an error, fails fatally or panics must fail its scenario through
// godog, every cleanup must still run (last registered first), and a scenario
// whose cleanups pass must pass.
func mapcCleanupFailuresFailTheScenario(t *testing.T) {
	const feature = `Feature: cleanup failures
  Scenario: failing cleanups
    Given cleanups that fail

  Scenario: clean cleanups
    Given cleanups that pass
`
	var (
		mu  sync.Mutex
		ran []string
		got = map[string]error{}
	)
	note := func(s string) { mu.Lock(); ran = append(ran, s); mu.Unlock() }
	suite := godog.TestSuite{
		Name: "mapc cleanup regression",
		ScenarioInitializer: func(ctx *godog.ScenarioContext) {
			s := &mapcState{}
			mapcLifecycle(ctx, s, func() testing.TB { return t }, io.Discard)
			ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
				mu.Lock()
				got[sc.Name] = err
				mu.Unlock()
				return c, nil
			})
			ctx.Step(`^cleanups that fail$`, func() error {
				return s.tb.run(func() {
					s.tb.Cleanup(func() { note("errorf"); s.tb.Errorf("process tree still alive") })
					s.tb.Cleanup(func() { note("fatal"); s.tb.Fatal("home not removed") })
					s.tb.Cleanup(func() { note("panic"); panic("web host did not stop") })
				})
			})
			ctx.Step(`^cleanups that pass$`, func() error {
				return s.tb.run(func() { s.tb.Cleanup(func() { note("clean") }) })
			})
		},
		Options: &godog.Options{
			Format:          "pretty",
			FeatureContents: []godog.Feature{{Name: "cleanup.feature", Contents: []byte(feature)}},
			Strict:          true,
			Output:          io.Discard,
		},
	}
	if suite.Run() == 0 {
		t.Error("the suite passed although a scenario's cleanups failed")
	}
	if want := []string{"panic", "fatal", "errorf", "clean"}; !slices.Equal(ran, want) {
		t.Errorf("cleanups ran %v, want %v", ran, want)
	}
	err := got["failing cleanups"]
	if err == nil {
		t.Fatal("the failing cleanups' scenario ended with no error")
	}
	for _, want := range []string{"cleanup panicked: web host did not stop", "home not removed", "process tree still alive"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the scenario's error %q does not name %q", err, want)
		}
	}
	if err, ok := got["clean cleanups"]; !ok || err != nil {
		t.Errorf("the clean scenario ended with %v (ran %v), want no error", err, ok)
	}
}
