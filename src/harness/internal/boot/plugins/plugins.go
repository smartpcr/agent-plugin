// Package plugins is boot.plugins (DH-D-BOOT-9, DH-ADR-BOOT-10): the management
// of installed plugin entries and local plugin directories, a thin layer over the
// config service's one edit path and A22's plugin host. Each change is one
// config.Service.Apply of the profile layer; inspection, the approved copy and
// the process are the host's. Protected entries are refused, nothing is
// downloaded and the operator's directory is never changed.
package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
)

// Group is the id of the group installed plugins are mounted in, EntryName the
// component each one is.
const (
	Group     = "plugins"
	EntryName = "plugin.entry"
)

// ReasonProtected refuses a change to a required or management entry;
// ReasonInvalid an inspection problem or a grant wider than the request;
// ReasonNotFound an id the composed tree lacks; ReasonExists an id taken;
// ReasonClosed a call after Close.
const (
	ReasonProtected herr.Reason = "config/protected"
	ReasonInvalid   herr.Reason = "plugins/invalid"
	ReasonNotFound  herr.Reason = "plugins/not-found"
	ReasonExists    herr.Reason = "plugins/exists"
	ReasonClosed    herr.Reason = "plugins/closed"
)

// management are the component names the manager never disables or removes.
var management = []string{"boot.plugins", "boot.plugins.tool", "plugin.host"}

// Config is what the manager needs of config.Service.
type Config interface {
	Desired() *config.Snapshot
	Owner(id string) (string, bool)
	Apply(ctx context.Context, edit config.Edit) (string, error)
}

// Host is what the manager needs of A22: inspection, the approved copy, the
// purge of a plugin's copy and state, and the running plugins.
type Host interface {
	Inspect(dir string) manifest.Report
	Approve(dir, digest string) error
	Purge(id plugin.ID) error
	Restart(ctx context.Context, id plugin.ID) error
	Plugins() []plugin.Descriptor
}

// Local is the Host over a harness home and the running plugin.Service (nil
// when no plugin host is mounted): a plugin's copy and state live in
// <home>/plugins/<id>.
type Local struct {
	Home    string
	Service plugin.Service
}

func (l Local) Inspect(dir string) manifest.Report { return manifest.Inspect(dir, manifest.Host{}) }

func (l Local) root(id plugin.ID) string { return filepath.Join(l.Home, "plugins", string(id)) }

func (l Local) Approve(dir, digest string) error {
	rep := l.Inspect(dir)
	if !rep.OK() {
		return rep.Err()
	}
	_, err := manifest.Copy(dir, filepath.Join(l.root(rep.Manifest.Name), "code"), digest)
	return err
}

// Purge is host.Purge: refused while any process owns the plugin.
func (l Local) Purge(id plugin.ID) error { return host.Purge(l.Home, id) }

func (l Local) Restart(ctx context.Context, id plugin.ID) error {
	if l.Service == nil {
		return plugin.Errorf(plugin.ReasonUnavailable, "no plugin host is running")
	}
	return l.Service.Restart(ctx, id)
}

func (l Local) Plugins() []plugin.Descriptor {
	if l.Service == nil {
		return nil
	}
	return l.Service.Plugins()
}

// Info is one entry of the composed tree.
type Info struct {
	ID        string             `json:"id"`
	Name      string             `json:"name,omitempty"`
	Group     bool               `json:"group,omitempty"`
	Disabled  bool               `json:"disabled,omitempty"`
	Layer     string             `json:"layer,omitempty"`
	Protected bool               `json:"protected,omitempty"`
	Plugin    *plugin.Descriptor `json:"plugin,omitempty"`
}

// Result is a done change: the profile revision it saved.
type Result struct {
	Revision string `json:"revision"`
}

// AddOptions are an addition's choices beyond the grants.
type AddOptions struct {
	Credentials      map[string]string
	AcceptUnenforced bool
}

// Operation is the plugins.Operation notice, raised for each call's start and
// end after the caller has its result. It carries no path, grant or error text.
type Operation struct {
	ID      int    `json:"id"`
	Action  string `json:"action"`
	Target  string `json:"target"`
	Phase   string `json:"phase"`
	Outcome string `json:"outcome,omitempty"`
}

// Options configure a Manager.
type Options struct {
	// Required are the profile's required entry ids: never disabled or removed.
	Required []string
	// OnOperation hears every Operation on the manager's own goroutine.
	OnOperation func(Operation)
}

// Manager implements DH-D-BOOT-9's plugins.Manager.
type Manager struct {
	cfg  Config
	host Host
	opts Options

	// mu guards seq, active (operations whose notices are not yet queued),
	// pending and closed; wake has one slot and tells the notice goroutine
	// pending grew or the manager closed.
	mu      sync.Mutex
	seq     int
	active  int
	pending []Operation
	closed  bool
	wake    chan struct{}
	done    chan struct{}
}

// New returns the manager over cfg and host; Close stops its notice goroutine.
func New(cfg Config, host Host, opts Options) *Manager {
	m := &Manager{cfg: cfg, host: host, opts: opts, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go m.notify()
	return m
}

// notify delivers queued notices in order, one at a time, without holding mu,
// so a slow listener holds back only later notices, never an operation.
func (m *Manager) notify() {
	defer close(m.done)
	for {
		m.mu.Lock()
		batch, closed := m.pending, m.closed && m.active == 0
		m.pending = nil
		m.mu.Unlock()
		for _, op := range batch {
			if m.opts.OnOperation != nil {
				m.opts.OnOperation(op)
			}
		}
		if len(batch) > 0 {
			continue
		}
		if closed {
			return
		}
		<-m.wake
	}
}

// Close refuses further operations and waits until every notice raised so far
// is delivered or ctx ends; then the notices still queued are delivered in the
// background and ctx's error is returned.
func (m *Manager) Close(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.poke()
	select {
	case <-m.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (m *Manager) poke() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// operate runs fn as one numbered operation and queues its start and end once
// fn has returned: the queue is unbounded, so a listener never delays it.
func (m *Manager) operate(action, target string, fn func() (Result, error)) (Result, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Result{}, herr.Newf(ReasonClosed, "the plugin manager is closed")
	}
	m.seq++
	m.active++
	id := m.seq
	m.mu.Unlock()
	res, err := fn()
	outcome := "done"
	if err != nil {
		outcome = "failed"
		if r, ok := herr.ReasonOf(err); ok {
			outcome = string(r)
		}
	}
	// An operation that began before Close still announces itself: notify
	// drains pending before it returns.
	m.mu.Lock()
	m.pending = append(m.pending,
		Operation{ID: id, Action: action, Target: target, Phase: "start"},
		Operation{ID: id, Action: action, Target: target, Phase: "end", Outcome: outcome})
	m.active--
	m.mu.Unlock()
	m.poke()
	return res, err
}

// List joins the composed tree with the plugin host's descriptors.
func (m *Manager) List(ctx context.Context) ([]Info, error) {
	byID := map[plugin.ID]plugin.Descriptor{}
	for _, d := range m.host.Plugins() {
		byID[d.ID] = d
	}
	var out []Info
	var walk func(prefix string, entries []loader.EntryOptions)
	walk = func(prefix string, entries []loader.EntryOptions) {
		for _, e := range entries {
			id := prefix + e.ID
			info := Info{ID: id, Name: e.Name, Group: e.Group, Disabled: e.Disabled, Protected: m.protected(id, e.Name)}
			info.Layer, _ = m.cfg.Owner(id)
			if d, ok := byID[plugin.ID(e.ID)]; ok && e.Name == EntryName {
				info.Plugin = &d
			}
			out = append(out, info)
			walk(id+loader.Separator, e.Children)
		}
	}
	walk("", m.cfg.Desired().Report.Tree)
	return out, nil
}

// Inspect is the host's inspection of dir: it reads files and runs no code.
func (m *Manager) Inspect(ctx context.Context, dir string) (manifest.Report, error) {
	return m.host.Inspect(dir), nil
}

// Add installs dir's plugin at digest (the one the inspection showed) with
// grants, a subset of what the manifest requests: the host makes the approved
// copy, then one Insert writes plugins:<id>. A refusal copies and writes nothing;
// a failure after the copy writes no entry and leaves the copy unreferenced.
func (m *Manager) Add(ctx context.Context, dir, digest string, grants []plugin.Capability, o AddOptions) (Result, error) {
	return m.operate("add", "", func() (Result, error) {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return Result{}, herr.Wrap(ReasonInvalid, err, "plugin directory")
		}
		rep := m.host.Inspect(abs)
		if !rep.OK() {
			return Result{}, herr.Wrap(ReasonInvalid, rep.Err(), "inspection refused the directory")
		}
		if rep.Digest != digest {
			return Result{}, herr.Newf(ReasonInvalid, "the directory changed since it was inspected: approved %s, it is now %s", digest, rep.Digest)
		}
		e := plugin.Entry{Dir: abs, Digest: digest, Version: rep.Manifest.Version, Grants: grants,
			Credentials: o.Credentials, AcceptUnenforced: o.AcceptUnenforced}
		if err := e.Validate(rep.Manifest, digest); err != nil {
			return Result{}, herr.Wrap(ReasonInvalid, err, "grant record refused")
		}
		snap := m.cfg.Desired()
		id := string(rep.Manifest.Name)
		group, ok := find(snap.Report.Tree, Group)
		if ok && !group.Group {
			return Result{}, herr.Newf(ReasonInvalid, "entry %s is not a group", Group)
		}
		if _, taken := find(snap.Report.Tree, Group+loader.Separator+id); taken {
			return Result{}, herr.Newf(ReasonExists, "plugin %s is installed: remove it first", id)
		}
		raw, err := json.Marshal(e)
		if err != nil {
			return Result{}, err
		}
		if err := m.host.Approve(abs, digest); err != nil {
			return Result{}, err
		}
		entry := loader.EntryOptions{ID: id, Name: EntryName, Config: raw}
		op := loader.Op{Kind: loader.OpInsert, ID: Group, Entries: []loader.EntryOptions{entry}}
		if !ok {
			op = loader.Op{Kind: loader.OpInsert, Entries: []loader.EntryOptions{{ID: Group, Group: true, Children: []loader.EntryOptions{entry}}}}
		}
		return m.apply(ctx, snap, op)
	})
}

// SetEnabled enables or disables an entry or a group (an optional bundle is
// switched as one); disabling a protected entry is refused.
func (m *Manager) SetEnabled(ctx context.Context, id string, on bool) (Result, error) {
	action := map[bool]string{true: "enable", false: "disable"}[on]
	return m.operate(action, id, func() (Result, error) {
		snap := m.cfg.Desired()
		e, err := m.target(snap, id, !on)
		if err != nil {
			return Result{}, err
		}
		if e.Disabled == !on {
			return Result{Revision: snap.Revision}, nil
		}
		disabled, _ := json.Marshal(!on)
		return m.apply(ctx, snap, loader.Op{Kind: loader.OpOverride, ID: id, Set: map[string]json.RawMessage{"disabled": disabled}})
	})
}

// Restart asks the host for a fresh start of the plugin entry id.
func (m *Manager) Restart(ctx context.Context, id string) (Result, error) {
	return m.operate("restart", id, func() (Result, error) {
		snap := m.cfg.Desired()
		e, err := m.target(snap, id, false)
		if err != nil {
			return Result{}, err
		}
		if e.Name != EntryName {
			return Result{}, herr.Newf(ReasonInvalid, "%s is not a plugin entry", id)
		}
		return Result{Revision: snap.Revision}, m.host.Restart(ctx, plugin.ID(e.ID))
	})
}

// Remove deletes the entry id; with purge a plugin's approved copy and state go
// too, once the entry is gone. The operator's directory is never touched.
func (m *Manager) Remove(ctx context.Context, id string, purge bool) (Result, error) {
	return m.operate("remove", id, func() (Result, error) {
		snap := m.cfg.Desired()
		e, err := m.target(snap, id, true)
		if err != nil {
			return Result{}, err
		}
		res, err := m.apply(ctx, snap, loader.Op{Kind: loader.OpRemove, ID: id})
		if err != nil || !purge || e.Name != EntryName {
			return res, err
		}
		if err := m.host.Purge(plugin.ID(e.ID)); err != nil {
			return res, fmt.Errorf("entry removed, purge failed: %w", err)
		}
		return res, nil
	})
}

func (m *Manager) apply(ctx context.Context, snap *config.Snapshot, op loader.Op) (Result, error) {
	rev, err := m.cfg.Apply(ctx, config.Edit{Revision: snap.Revision, Ops: []loader.Op{op}})
	return Result{Revision: rev}, err
}

// target finds id in snap's tree; guard refuses a protected entry, and a group
// holding one at any depth, since disabling or removing it takes them along.
func (m *Manager) target(snap *config.Snapshot, id string, guard bool) (loader.EntryOptions, error) {
	e, ok := find(snap.Report.Tree, id)
	if !ok {
		return e, herr.Newf(ReasonNotFound, "no entry %s", id)
	}
	if guard {
		if hit, ok := m.protectedTree(id, e); ok {
			if hit == id {
				return e, herr.Newf(ReasonProtected, "%s is a required or management entry", id)
			}
			return e, herr.Newf(ReasonProtected, "%s holds the required or management entry %s", id, hit)
		}
	}
	return e, nil
}

// protectedTree returns the first protected entry of e's subtree, e included.
func (m *Manager) protectedTree(id string, e loader.EntryOptions) (string, bool) {
	if m.protected(id, e.Name) {
		return id, true
	}
	for _, c := range e.Children {
		if hit, ok := m.protectedTree(id+loader.Separator+c.ID, c); ok {
			return hit, true
		}
	}
	return "", false
}

func (m *Manager) protected(id, name string) bool {
	return slices.Contains(m.opts.Required, id) || slices.Contains(management, name)
}

// find returns the entry with the tree id id.
func find(entries []loader.EntryOptions, id string) (loader.EntryOptions, bool) {
	head, rest, nested := strings.Cut(id, loader.Separator)
	for _, e := range entries {
		if e.ID != head {
			continue
		}
		if !nested {
			return e, true
		}
		return find(e.Children, rest)
	}
	return loader.EntryOptions{}, false
}
