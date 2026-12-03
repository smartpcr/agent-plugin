package host

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// ComponentName is the catalogue name of Component.
const ComponentName = "plugin.host"

// TrustInstalled is the trust level of a plugin a loader entry runs.
const TrustInstalled = "installed"

// LockFile is the kernel lock an entry holds on its plugin's state directory:
// several hosts on one home share the directory, and only one runs the plugin.
const LockFile = ".dsh-plugin.lock"

// Component is plugin.host (extensions.md §6.4): it provides plugin.Service in
// its scope and asks about every plugin tool's call. The plugins themselves
// run under the entries (plugin.entry) that call Run.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, _ cordis.None) error {
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ld, _ := launch.DataKey.Lookup(ctx)
	if _, err := svc.Decide(ctx, PolicyName, policy); err != nil {
		return err
	}
	_, err = plugin.Key.Provide(ctx, plugin.Service(NewManager(ld.Home, ld.Safe, ld.Version)))
	return err
}, cordis.WithInject(tools.Key.Name()))

// Item is plugin.host's catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: ComponentName, Component: Component, Provides: []string{plugin.Key.Name()}}
}

// Manager is plugin.Service over a harness home.
type Manager struct {
	home, version string
	safe          bool

	mu  sync.Mutex
	run map[plugin.ID]*running
}

type running struct {
	p *Plugin
	d plugin.Descriptor // a plugin with no process (disabled)
}

// NewManager runs plugins from home; with safe (--safe) every one is disabled.
func NewManager(home string, safe bool, version string) *Manager {
	return &Manager{home: home, safe: safe, version: version, run: map[plugin.ID]*running{}}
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

// Restart implements plugin.Service.
func (m *Manager) Restart(_ context.Context, id plugin.ID) error {
	m.mu.Lock()
	r := m.run[id]
	m.mu.Unlock()
	if r == nil || r.p == nil {
		return plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is not running", id))
	}
	r.p.Restart()
	return nil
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
	if src.Manifest.Protocol != plugin.ProtocolPlugin {
		return nil, plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s speaks %s; only protocol plugin runs under plugin.host", id, src.Manifest.Protocol))
	}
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
		return m.disabled(owner, rep.Manifest, e, code)
	}
	svc, err := tools.Key.Get(owner)
	if err != nil {
		return nil, err
	}
	state := filepath.Join(root, "state")
	return owner.Effect("plugin."+string(id), func() (cordis.Disposer, error) {
		if err := m.claim(id, &running{}); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(state, 0o700); err != nil {
			m.drop(id)
			return nil, err
		}
		lock, err := fsx.TryLock(filepath.Join(state, LockFile))
		if err != nil {
			m.drop(id)
			if errors.Is(err, fsx.ErrLocked) {
				return nil, plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s is in use by another process", id))
			}
			return nil, err
		}
		b := newBridge(owner, svc, id)
		notify := Notifier(owner)
		p, err := Start(context.Background(), Spec{
			Manifest: rep.Manifest, Entry: e, Code: code, StateDir: state, Trust: TrustInstalled,
			Prepare: Confined(owner, state, e.Grants), HostVersion: m.version,
			Handlers: map[string]jsonrpc.Handler{plugin.MethodCallTool: b.callTool},
			OnChange: func(d plugin.Descriptor) {
				b.change(d)
				notify(d)
			},
		})
		if err != nil {
			_ = lock.Unlock()
			m.drop(id)
			return nil, err
		}
		b.attach(p)
		m.mu.Lock()
		m.run[id].p = p
		m.mu.Unlock()
		return func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 4*DefaultCloseTimeout)
			defer cancel()
			err := p.Close(ctx)
			b.withdraw()
			if err == nil {
				// An unconfirmed stop keeps the lock, so no second copy starts
				// over a surviving tree.
				err = lock.Unlock()
			}
			m.drop(id)
			return err
		}, nil
	})
}

// disabled shows the plugin disabled (safe mode, DH-ADR-BOOT-12): nothing
// starts and nothing is registered.
func (m *Manager) disabled(owner *cordis.Context, man *plugin.Manifest, e plugin.Entry, code string) (*cordis.EffectHandle, error) {
	d := plugin.Descriptor{ID: man.Name, Title: man.Title, Version: man.Version, Protocol: man.Protocol,
		Dir: e.Dir, Code: code, Digest: e.Digest, Trust: TrustInstalled, Granted: plugin.CloneGrants(e.Grants),
		Status: plugin.Status{State: plugin.StateDisabled, Message: "safe mode starts no plugin"}}
	return owner.Effect("plugin."+string(man.Name), func() (cordis.Disposer, error) {
		if err := m.claim(man.Name, &running{d: d}); err != nil {
			return nil, err
		}
		plugin.StateChanged.Notify(owner, d.Clone())
		return func() error { m.drop(man.Name); return nil }, nil
	})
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
