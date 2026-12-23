package host

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// ComponentName is the catalogue name of Component.
const ComponentName = "plugin.host"

// TrustInstalled is the trust level of a plugin a loader entry runs.
const TrustInstalled = "installed"

// LockPath is the kernel lock an entry holds while it owns plugin id's copy and
// state under <home>/plugins/<id>: several hosts on one home share them, and
// only one runs the plugin. It lies beside that tree, never inside it, and
// nothing deletes it, so a purge cannot swap the file a start and a purge
// (or two starts) exclude each other on.
func LockPath(home string, id plugin.ID) string {
	return filepath.Join(home, "plugins", "."+string(id)+".lock")
}

// The values of Config.ModelAuthored.
const (
	// ModelAuthoredAsk lets plugin_manager attach a model-authored plugin
	// after the owner's consent (the default).
	ModelAuthoredAsk = "ask"
	// ModelAuthoredOff removes attaching: every Attach refuses
	// plugin/model-authored-off before any consent or copy.
	ModelAuthoredOff = "off"
)

// Config is plugin.host's config (extensions.md UP-CFG-dsh-cordis-host-runner,
// P-29). The base entry carries none, so every home is ask; the owner turns
// attaching off with a merge on plugins:plugin.host in their profile layer.
type Config struct {
	ModelAuthored string `json:"modelAuthored,omitempty" dsh:"live,enum=ask|off"`
}

// DefaultConfig is the config of an entry that sets none.
func DefaultConfig() Config { return Config{ModelAuthored: ModelAuthoredAsk} }

// Validate implements cordis.Validator: modelAuthored is ask or off.
func (c Config) Validate() error {
	if c.ModelAuthored != ModelAuthoredAsk && c.ModelAuthored != ModelAuthoredOff {
		return fmt.Errorf("plugin.host: modelAuthored is %q; it must be %q or %q", c.ModelAuthored, ModelAuthoredAsk, ModelAuthoredOff)
	}
	return nil
}

// Component is plugin.host (extensions.md §6.4): it provides plugin.Service in
// its scope and asks about every plugin tool's call. The plugins themselves
// run under the entries (plugin.entry) that call Run. A config update is
// accepted in place: it governs the next Attach and restarts neither the host
// nor any plugin it runs.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, cfg Config) error {
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ld, _ := launch.DataKey.Lookup(ctx)
	if _, err := svc.Decide(ctx, PolicyName, policy); err != nil {
		return err
	}
	mgr := NewManager(ld.Home, ld.Safe, ld.Version)
	mgr.Configure(cfg)
	if err := mgr.Bind(ctx); err != nil {
		return err
	}
	if _, err := cordis.AcceptUpdate(ctx, mgr.Configure); err != nil {
		return err
	}
	_, err = plugin.Key.Provide(ctx, plugin.Service(mgr))
	return err
}, cordis.WithDefaults(DefaultConfig), cordis.WithInject(tools.Key.Name()))

// Item is plugin.host's catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: ComponentName, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{plugin.Key.Name()}}
}

// Manager is plugin.Service over a harness home.
type Manager struct {
	home, version string
	// dsh is version parsed for requires.dsh (extensions.md §6.2); zero for a
	// build with no release version (a "(devel)" build), which skips the range.
	dsh      version.Version
	safe     bool
	stopTree StopTree

	mu  sync.Mutex
	run map[plugin.ID]*running
	// root is plugin.host's own context: an attach reads the agents, sessions
	// and approval service through it. attached holds each attachment by
	// session and id.
	root     *cordis.Context
	attached map[attachKey]*attachment
	// unbound is set once plugin.host's context unloads: no attach starts after.
	unbound bool
	// starting counts the attaches past the unbound check that have not yet
	// published (or failed) their start; the unload waits for them.
	starting sync.WaitGroup
	// beforeStart, set only by tests, runs just before an attach starts.
	beforeStart func()
	// startSettled and beforeStopReason, set only by tests, run once an
	// attach whose plugin did not reach running has settled its detached
	// reason, and as a stop, its tree gone, is about to read that reason.
	startSettled, beforeStopReason func()
	// shareEnded, set only by tests, runs once a plugin's share (its
	// subscriptions, feed, tools and skills) has ended.
	shareEnded func(plugin.ID)
	// attachOff is Config.ModelAuthored == off, read by each Attach.
	attachOff atomic.Bool
}

// Configure applies plugin.host's config: the next Attach reads it.
func (m *Manager) Configure(c Config) { m.attachOff.Store(c.ModelAuthored == ModelAuthoredOff) }

// ModelAuthored is the modelAuthored value the next Attach reads.
func (m *Manager) ModelAuthored() string {
	if m.attachOff.Load() {
		return ModelAuthoredOff
	}
	return ModelAuthoredAsk
}

// running is one claimed plugin id: a supervised process, or a descriptor with
// none (disabled in safe mode). orphan marks a process whose stop was not
// confirmed when its entry unloaded: the record and its lock stay (the
// process's credential leases with it) until Restart confirms the tree gone,
// so no copy starts over it.
type running struct {
	p      *Plugin
	d      plugin.Descriptor
	lock   *fsx.FileLock
	orphan bool
	mcp    *mcpEntry // a protocol-mcp plugin's fleet entry (p is nil)
}

// runningVersion is the build's version as requires.dsh reads it: the Go
// module's "v" prefix dropped. A build without a release version (launch's
// "(devel)") is the zero version, against which no range is checked.
func runningVersion(s string) version.Version {
	if s == "" || s == launch.DevelVersion {
		return version.Version{}
	}
	if len(s) > 1 && s[0] == 'v' && s[1] >= '0' && s[1] <= '9' {
		s = s[1:]
	}
	v, err := version.Parse(s)
	if err != nil {
		return version.Version{}
	}
	return v
}

// NewManager runs plugins from home; with safe (--safe) every one is disabled.
func NewManager(home string, safe bool, version string) *Manager {
	return &Manager{home: home, safe: safe, version: version, dsh: runningVersion(version), run: map[plugin.ID]*running{}, attached: map[attachKey]*attachment{},
		stopTree: func(ctx context.Context, p *subprocess.Process, grace time.Duration) error {
			return p.StopTree(ctx, grace)
		}}
}

// Plugins implements plugin.Service.
func (m *Manager) Plugins() []plugin.Descriptor {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]plugin.Descriptor, 0, len(m.run))
	for _, id := range slices.Sorted(maps.Keys(m.run)) {
		if r := m.run[id]; r.p != nil {
			out = append(out, r.p.Descriptor())
		} else {
			out = append(out, r.d.Clone())
		}
	}
	return out
}

// Restart implements plugin.Service: the operator's restart of a running
// plugin, or the cleanup retry of one whose entry unloaded with its stop
// unconfirmed.
func (m *Manager) Restart(ctx context.Context, id plugin.ID) error {
	m.mu.Lock()
	r := m.run[id]
	orphan := r != nil && r.orphan
	m.mu.Unlock()
	if r == nil || (r.p == nil && r.mcp == nil) {
		return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is not running", id))
	}
	if orphan {
		return m.finish(ctx, id, r)
	}
	if r.mcp != nil {
		return r.mcp.cycle(ctx)
	}
	r.p.Restart()
	return nil
}

// finish closes r's process and, once its tree is confirmed gone (its leases
// released with it), unlocks and drops it; otherwise r stays, marked orphan.
func (m *Manager) finish(ctx context.Context, id plugin.ID, r *running) error {
	stop := func(ctx context.Context) error { return r.mcp.down(ctx) }
	if r.p != nil {
		stop = r.p.Close
	}
	if err := stop(ctx); err != nil {
		m.mu.Lock()
		r.orphan = true
		m.mu.Unlock()
		return fmt.Errorf("plugin %s: stop unconfirmed, its lock is kept until a restart confirms it: %w", id, err)
	}
	m.release(r)
	m.drop(id)
	return nil
}

func (m *Manager) release(r *running) {
	if r.lock != nil {
		_ = r.lock.Unlock()
	}
}

// Run implements plugin.Service (DH-D-EXT-4): it inspects the approved copy
// under <home>/plugins/<id>/code (made from e.Dir when missing), checks the
// grant record against it, locks <home>/plugins/<id>/state and supervises the
// process confined through owner's sandbox, its tools registered in owner's
// layer while it runs.
func (m *Manager) Run(owner *cordis.Context, e plugin.Entry) (*cordis.EffectHandle, error) {
	if m.home == "" {
		return nil, errors.New("plugin.host: no harness home")
	}
	src := manifest.Inspect(e.Dir, manifest.Host{})
	if !src.OK() {
		return nil, src.Err()
	}
	id := src.Manifest.Name
	root := filepath.Join(m.home, "plugins", string(id))
	code, err := manifest.Copy(e.Dir, filepath.Join(root, "code"), e.Digest)
	if err != nil {
		return nil, err
	}
	rep := manifest.Inspect(code, manifest.Host{})
	if !rep.OK() {
		return nil, rep.Err()
	}
	if err := e.Validate(rep.Manifest, rep.Digest); err != nil {
		return nil, err
	}
	if m.safe {
		return m.idle(owner, rep.Manifest, e, code, plugin.Status{State: plugin.StateDisabled, Message: "safe mode starts no plugin"})
	}
	svc, err := tools.Key.Get(owner)
	if err != nil {
		return nil, err
	}
	store, _ := secret.Key.Lookup(owner)
	var secrets subprocess.SecretNames
	var acquire func(context.Context) (Credentials, error)
	if store != nil {
		secrets = store
	}
	if len(e.Credentials) > 0 {
		acquire = func(ctx context.Context) (Credentials, error) { return credentials(ctx, store, rep.Manifest, e) }
	}
	state := filepath.Join(root, "state")
	spec := Spec{Manifest: rep.Manifest, Entry: e, Code: code, StateDir: state, Trust: TrustInstalled,
		Acquire: acquire, Secrets: secrets, Mask: store.MaskString, HostVersion: m.version}
	if rep.Manifest.Protocol == plugin.ProtocolMCP {
		return m.runMCP(owner, spec)
	}
	return owner.Effect("plugin."+string(id), func() (cordis.Disposer, error) {
		r := &running{}
		if err := m.hold(id, state, r); err != nil {
			return nil, err
		}
		reg, _ := skill.Key.Lookup(owner)
		notify := Notifier(owner)
		b := newBridge(owner, svc, reg, id, notify)
		started := markStarting(svc)
		var o *owned
		fail := func(err error) (cordis.Disposer, error) {
			started()
			if o != nil {
				o.end()
			} else {
				b.close()
			}
			m.release(r)
			m.drop(id)
			return nil, err
		}
		// The plugin's share ends with owner's fiber (DH-D-EXT-9): its
		// committed-event subscription, feed, tools and skills.
		o, err := own(owner, b, m.shareEnded)
		if err != nil {
			return fail(err)
		}
		if slices.ContainsFunc(e.Grants, func(c plugin.Capability) bool { return c.Name == plugin.CapEventsRead }) {
			h, err := session.Committed.On(owner, b.feed.committed)
			if err != nil {
				return fail(err)
			}
			o.add(h)
		}
		s := spec
		s.Prepare = Confined(owner, state, e)
		s.Handlers = map[string]jsonrpc.Handler{
			plugin.MethodCallTool:     b.callTool,
			plugin.MethodSubscribe:    b.subscribeHandler(true),
			plugin.MethodUnsubscribe:  b.subscribeHandler(false),
			plugin.MethodAppendRecord: b.appendRecord,
		}
		s.OnNotify = b.notified
		s.OnChange = func(d plugin.Descriptor) {
			notify(b.change(d))
			// The first settled report ends the start mark, after b.change has
			// filed the tools of a running plugin.
			if d.Status.State != plugin.StateStarting {
				started()
			}
		}
		p, err := start(context.Background(), s, m.stopTree)
		if err != nil {
			return fail(err)
		}
		b.attach(p)
		m.mu.Lock()
		r.p = p
		m.mu.Unlock()
		return func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 4*DefaultCloseTimeout)
			defer cancel()
			defer b.withdraw()
			started()
			o.end()
			return m.finish(ctx, id, r)
		}, nil
	})
}

// credentials acquires e's mapped credentials (credential.use, DH-D-EXT-4) for
// one start of the child: "ENV=value" entries, each value held by a lease the
// supervisor releases once that start's tree is gone. Revoked closes when any
// lease is revoked (secret.Lease: the holder ends the use and acquires again).
// An unavailable one names the credential and its reference, never a value.
func credentials(ctx context.Context, store *secret.Store, m *plugin.Manifest, e plugin.Entry) (Credentials, error) {
	var env []string
	var leases []*secret.Lease
	release := func() {
		for _, l := range leases {
			l.Release()
		}
	}
	fail := func(format string, a ...any) (Credentials, error) {
		release()
		return Credentials{}, fmt.Errorf(format, a...)
	}
	for _, c := range m.Credentials {
		ref, ok := e.Credentials[c.Name]
		if !ok {
			continue // not granted: the child runs without it
		}
		if store == nil {
			return fail("credential %s: no secret store in this scope", c.Name)
		}
		r, err := secret.Parse(ref)
		if err != nil {
			return fail("credential %s: %v", c.Name, err)
		}
		l, err := store.Acquire(ctx, r)
		if err != nil {
			return fail("credential %s (%s) is unavailable: %v", c.Name, r, err)
		}
		leases = append(leases, l)
		env = append(env, c.Env+"="+l.Reveal())
	}
	revoked := make(chan struct{})
	var once sync.Once
	for _, l := range leases {
		go func() {
			<-l.Revoked() // also closed by release, which ends this goroutine
			once.Do(func() { close(revoked) })
		}()
	}
	return Credentials{Env: env, Revoked: revoked, Release: release}, nil
}

// idle shows the plugin with no process in status s: disabled in safe mode
// (DH-ADR-BOOT-12). Nothing starts and nothing is registered.
func (m *Manager) idle(owner *cordis.Context, man *plugin.Manifest, e plugin.Entry, code string, s plugin.Status) (*cordis.EffectHandle, error) {
	d := plugin.Descriptor{ID: man.Name, Title: man.Title, Version: man.Version, Protocol: man.Protocol,
		Dir: e.Dir, Code: code, Digest: e.Digest, Trust: TrustInstalled, Granted: plugin.CloneGrants(e.Grants), Status: s}
	return owner.Effect("plugin."+string(man.Name), func() (cordis.Disposer, error) {
		if err := m.claim(man.Name, &running{d: d}); err != nil {
			return nil, err
		}
		plugin.StateChanged.Notify(owner, d.Clone())
		return func() error { m.drop(man.Name); return nil }, nil
	})
}

// hold claims id for r and takes its ownership lock (LockPath), so no second
// copy runs over its state in this process or another and no purge removes it.
func (m *Manager) hold(id plugin.ID, state string, r *running) error {
	if err := m.claim(id, r); err != nil {
		return err
	}
	err := os.MkdirAll(state, 0o700)
	if err == nil {
		r.lock, err = fsx.TryLock(LockPath(m.home, id))
		if errors.Is(err, fsx.ErrLocked) {
			err = plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is in use by another process", id))
		}
	}
	if err != nil {
		m.drop(id)
	}
	return err
}

func (m *Manager) claim(id plugin.ID, r *running) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.run[id]; ok {
		return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s already runs on this host", id))
	}
	m.run[id] = r
	return nil
}

func (m *Manager) drop(id plugin.ID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.run, id)
}
