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
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
)

// Group is the id of the group installed plugins are mounted in, EntryName the
// component each one is. HostID and HostName are the plugin.host entry the
// first installation mounts in the group; a plugin's name never holds a dot,
// so HostID never clashes with one.
const (
	Group     = "plugins"
	EntryName = "plugin.entry"
	HostName  = host.ComponentName
	HostID    = host.ComponentName
	// ToolComponent is boot.plugins.tool, the read-only plugin_manager tool
	// mounted beside plugin.host, whose service it reads.
	ToolComponent = "boot.plugins.tool"
)

// ReasonProtected refuses a change to a required or management entry;
// ReasonInvalid an inspection problem or a grant wider than the request;
// ReasonNotFound an id the composed tree lacks; ReasonExists an id taken;
// ReasonClosed a call after Close; ReasonInUse a purge a running owner refused.
const (
	ReasonProtected herr.Reason = "config/protected"
	ReasonInvalid   herr.Reason = "plugins/invalid"
	ReasonNotFound  herr.Reason = "plugins/not-found"
	ReasonExists    herr.Reason = "plugins/exists"
	ReasonClosed    herr.Reason = "plugins/closed"
	ReasonInUse     herr.Reason = "plugins/in-use"
)

// purge has the host purge id; a refusal by a live owner is ReasonInUse.
func (m *Manager) purge(id plugin.ID) error {
	err := m.host.Purge(id)
	if herr.Has(err, plugin.ReasonUnavailable) {
		return herr.Newf(ReasonInUse, "%v", err)
	}
	return err
}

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
	// Approved inspects plugin id's approved copy at digest.
	Approved(id plugin.ID, digest string) manifest.Report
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

func (l Local) Approved(id plugin.ID, digest string) manifest.Report {
	return l.Inspect(manifest.CodeDir(filepath.Join(l.root(id), "code"), digest))
}

// ErrNoHost is Local.Restart without a running plugin.Service: the manager of
// a second process restarts through the profile's reconciliation instead.
var ErrNoHost = errors.New("no plugin host runs in this process")

func (l Local) Restart(ctx context.Context, id plugin.ID) error {
	if l.Service == nil {
		return ErrNoHost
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
	// Off is the entry's state in the profile's running hosts when safe mode
	// differs from its configuration: OffSafeLaunch when every running host is a
	// --safe launch, OffSomeLaunches when only the hosts SafeHosts names are.
	Off string `json:"off,omitempty"`
	// SafeHosts are the process ids of the running --safe launches that have the
	// entry off.
	SafeHosts []int `json:"safeHosts,omitempty"`
	// Record is a plugin entry's approved grant record as composed, running or
	// not; it is left out of the JSON listing the model-facing tool answers.
	Record *plugin.Entry `json:"-"`
}

// The Info.Off states: safe mode disables the plugins group for a --safe launch
// only (DH-ADR-BOOT-12), and the configuration keeps it enabled.
const (
	// OffSafeLaunch: every running host of the profile is a --safe launch.
	OffSafeLaunch = "safe launch"
	// OffSomeLaunches: some running hosts are --safe launches and have the entry
	// off; the others run it.
	OffSomeLaunches = "some safe launches"
)

// SafeLaunch returns list with every entry of the plugins group (the group and
// each entry under it) marked as the profile's running hosts have it: safe are
// the process ids of its running --safe launches and others the number of its
// other running hosts. With no safe launch the list is unchanged.
func SafeLaunch(list []Info, safe []int, others int) []Info {
	out := slices.Clone(list)
	if len(safe) == 0 {
		return out
	}
	off := OffSafeLaunch
	if others > 0 {
		off = OffSomeLaunches
	}
	for i, info := range out {
		if info.ID == Group || strings.HasPrefix(info.ID, Group+loader.Separator) {
			out[i].Off, out[i].SafeHosts = off, slices.Clone(safe)
		}
	}
	return out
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
	return List(m.cfg, m.host.Plugins(), m.opts.Required), nil
}

// List is the listing the manager and the model-facing tool share: every entry
// of cfg's composed tree, with its supplying layer, its disabled and protected
// state, and the running descriptor of a plugin entry the host holds.
func List(cfg Config, running []plugin.Descriptor, required []string) []Info {
	byID := map[plugin.ID]plugin.Descriptor{}
	for _, d := range running {
		byID[d.ID] = d
	}
	var out []Info
	var walk func(prefix string, entries []loader.EntryOptions)
	walk = func(prefix string, entries []loader.EntryOptions) {
		for _, e := range entries {
			id := prefix + e.ID
			info := Info{ID: id, Name: e.Name, Group: e.Group, Disabled: e.Disabled,
				Protected: slices.Contains(required, id) || slices.Contains(management, e.Name)}
			info.Layer, _ = cfg.Owner(id)
			if d, ok := byID[plugin.ID(e.ID)]; ok && e.Name == EntryName {
				info.Plugin = &d
			}
			if e.Name == EntryName {
				var rec plugin.Entry
				if json.Unmarshal(e.Config, &rec) == nil {
					info.Record = &rec
				}
			}
			out = append(out, info)
			walk(id+loader.Separator, e.Children)
		}
	}
	walk("", cfg.Desired().Report.Tree)
	return out
}

// Live is the running host's profile configuration, which boot provides at the
// root as LiveKey once its reload starts, so the model-facing tool lists through
// the same composed tree as the manager.
type Live struct {
	Config   Config
	Required []string
}

// LiveKey is the service key of Live.
var LiveKey = cordis.NewServiceKey[Live]("boot.plugins.live")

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
		entries := []loader.EntryOptions{{ID: id, Name: EntryName, Config: raw}}
		var ops []loader.Op
		hostAt, hosted := locate(snap.Report.Tree, "", HostName)
		_, tooled := locate(snap.Report.Tree, "", ToolComponent)
		switch {
		case !hosted:
			// The entry's process runs under plugin.host's plugin.Service, which
			// base mounts (P-25) but a stack without base does not: the first
			// installation there mounts it, and the tool that reads it, beside
			// the entry, so the next launch's reconciliation starts the plugin.
			entries = append([]loader.EntryOptions{{ID: HostID, Name: HostName}, {ID: ToolComponent, Name: ToolComponent}}, entries...)
		case !tooled:
			// A profile that mounts plugin.host itself still gets plugin_manager,
			// beside the host so it sees the host's plugin.Service.
			tool := loader.EntryOptions{ID: ToolComponent, Name: ToolComponent}
			if parent := parentOf(hostAt); parent == Group && ok {
				entries = append([]loader.EntryOptions{tool}, entries...)
			} else {
				ops = append(ops, loader.Op{Kind: loader.OpInsert, ID: parent, Entries: []loader.EntryOptions{tool}})
			}
		}
		op := loader.Op{Kind: loader.OpInsert, ID: Group, Entries: entries}
		if !ok {
			op = loader.Op{Kind: loader.OpInsert, Entries: []loader.EntryOptions{{ID: Group, Group: true, Children: entries}}}
		}
		return m.apply(ctx, snap, append(ops, op)...)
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

// Restart asks for a fresh start of the plugin entry id: through the running
// plugin.Service when this process hosts one, otherwise (ErrNoHost) by bumping
// the record's generation in one write, which the running host's reload
// reconciles into an unload and a fresh start of the entry.
func (m *Manager) Restart(ctx context.Context, id string) (Result, error) {
	return m.operate("restart", id, func() (Result, error) {
		snap := m.cfg.Desired()
		e, rec, err := m.record(snap, id)
		if err != nil {
			return Result{}, err
		}
		err = m.host.Restart(ctx, plugin.ID(e.ID))
		if !errors.Is(err, ErrNoHost) {
			return Result{Revision: snap.Revision}, err
		}
		rec.Generation++
		return m.write(ctx, snap, id, rec)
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
		if err := m.purge(plugin.ID(e.ID)); err != nil {
			return res, fmt.Errorf("entry removed, purge failed (retry with dsh plugin purge %s once no host runs it): %w", e.ID, err)
		}
		return res, nil
	})
}

// Purge deletes the approved copy and state a plugin named name left behind
// when no entry of the profile installs it any more: the retry of a remove
// whose purge a running owner refused. It writes no config and is refused
// while the profile installs the plugin or any process owns it.
func (m *Manager) Purge(ctx context.Context, name string) (Result, error) {
	return m.operate("purge", name, func() (Result, error) {
		snap := m.cfg.Desired()
		if at, ok := installed(snap.Report.Tree, "", name); ok {
			return Result{}, herr.Newf(ReasonExists, "plugin %s is installed as %s: remove it first", name, at)
		}
		if err := m.purge(plugin.ID(name)); err != nil {
			return Result{}, err
		}
		return Result{Revision: snap.Revision}, nil
	})
}

// Grant approves grants for the plugin entry id at digest, the one dsh plugin
// inspect printed for the entry's directory. At the recorded digest it widens
// the record; at a new digest it is the replacement approval: the new bytes
// get their approved copy, and the entry, recorded at the new digest and
// version, runs them once it restarts. Every grant kept or added is checked
// against the manifest at digest; one override writes the record.
func (m *Manager) Grant(ctx context.Context, id, digest string, grants []plugin.Capability) (Result, error) {
	return m.GrantWith(ctx, id, digest, grants, nil)
}

// GrantWith is Grant that also maps credentials, each a manifest credential
// entry to the operator's credential reference: a credential.use granted here
// for a credential the record does not map yet needs its reference, and a
// mapping given for one already mapped replaces it. The record is refused
// unless every granted credential is mapped and every mapping is granted.
func (m *Manager) GrantWith(ctx context.Context, id, digest string, grants []plugin.Capability, credentials map[string]string) (Result, error) {
	return m.operate("grant", id, func() (Result, error) {
		snap := m.cfg.Desired()
		e, rec, err := m.record(snap, id)
		if err != nil {
			return Result{}, err
		}
		rep := m.host.Approved(plugin.ID(e.ID), digest)
		if digest != rec.Digest {
			rep = m.host.Inspect(rec.Dir)
			if !rep.OK() {
				return Result{}, herr.Wrap(ReasonInvalid, rep.Err(), "inspection refused the directory")
			}
			if rep.Digest != digest {
				return Result{}, herr.Newf(ReasonInvalid, "the directory changed since it was inspected: approved %s, it is now %s", digest, rep.Digest)
			}
		} else if !rep.OK() || rep.Digest != digest {
			return Result{}, herr.Wrap(ReasonInvalid, errors.Join(rep.Err(), fmt.Errorf("approved copy at %s", digest)), "the approved copy")
		}
		if string(rep.Manifest.Name) != e.ID {
			return Result{}, herr.Newf(ReasonInvalid, "the directory now holds plugin %s, not %s", rep.Manifest.Name, e.ID)
		}
		replace := digest != rec.Digest
		rec.Digest, rec.Version = digest, rep.Manifest.Version
		rec.Grants = slices.Clone(rec.Grants)
		for _, g := range grants {
			if g.Parameters != nil {
				rec.Grants = widen(rec.Grants, g)
				continue
			}
			// A bare name grants the capability as the manifest requests it:
			// every request of that name (credential.use once per credential).
			bare := true
			for _, c := range rep.Manifest.Capabilities {
				if c.Name == g.Name {
					rec.Grants, bare = widen(rec.Grants, c), false
				}
			}
			if bare {
				rec.Grants = widen(rec.Grants, g)
			}
		}
		if len(credentials) > 0 {
			rec.Credentials = maps.Clone(rec.Credentials)
			if rec.Credentials == nil {
				rec.Credentials = map[string]string{}
			}
			maps.Copy(rec.Credentials, credentials)
		}
		if err := rec.Validate(rep.Manifest, digest); err != nil {
			return Result{}, herr.Wrap(ReasonInvalid, err, "grant record refused")
		}
		if replace {
			if err := m.host.Approve(rec.Dir, digest); err != nil {
				return Result{}, err
			}
		}
		return m.write(ctx, snap, id, rec)
	})
}

// Revoke withdraws the grants named names (with the credential mapping a
// withdrawn credential.use carried) from the plugin entry id. The narrower
// record is checked against the approved copy it is bound to; a name the
// record does not grant is refused.
func (m *Manager) Revoke(ctx context.Context, id string, names []string) (Result, error) {
	return m.operate("revoke", id, func() (Result, error) {
		snap := m.cfg.Desired()
		e, rec, err := m.record(snap, id)
		if err != nil {
			return Result{}, err
		}
		for _, name := range names {
			if !slices.ContainsFunc(rec.Grants, func(c plugin.Capability) bool { return c.Name == name }) {
				return Result{}, herr.Newf(ReasonInvalid, "%s does not grant %s", id, name)
			}
		}
		rec.Grants = slices.DeleteFunc(slices.Clone(rec.Grants), func(c plugin.Capability) bool {
			if !slices.Contains(names, c.Name) {
				return false
			}
			if c.Name == plugin.CapCredentialUse && c.Parameters != nil {
				delete(rec.Credentials, c.Parameters.Name)
			}
			return true
		})
		rep := m.host.Approved(plugin.ID(e.ID), rec.Digest)
		if !rep.OK() || rep.Digest != rec.Digest {
			return Result{}, herr.Wrap(ReasonInvalid, errors.Join(rep.Err(), fmt.Errorf("approved copy at %s", rec.Digest)), "the approved copy")
		}
		if err := rec.Validate(rep.Manifest, rep.Digest); err != nil {
			return Result{}, herr.Wrap(ReasonInvalid, err, "grant record refused")
		}
		return m.write(ctx, snap, id, rec)
	})
}

// record returns the plugin entry id and its grant record.
func (m *Manager) record(snap *config.Snapshot, id string) (loader.EntryOptions, plugin.Entry, error) {
	var rec plugin.Entry
	e, err := m.target(snap, id, false)
	if err != nil {
		return e, rec, err
	}
	if e.Name != EntryName {
		return e, rec, herr.Newf(ReasonInvalid, "%s is not a plugin entry", id)
	}
	if err := json.Unmarshal(e.Config, &rec); err != nil {
		return e, rec, herr.Wrap(ReasonInvalid, err, "the entry's grant record")
	}
	return e, rec, nil
}

// write replaces the config of the entry id with rec in one override.
func (m *Manager) write(ctx context.Context, snap *config.Snapshot, id string, rec plugin.Entry) (Result, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return Result{}, err
	}
	return m.apply(ctx, snap, loader.Op{Kind: loader.OpOverride, ID: id, Set: map[string]json.RawMessage{"config": raw}})
}

// widen adds g to grants: a grant of the same logical capability
// (plugin.GrantKey) takes the union of both parameter lists, so the record
// keeps one grant per key; any other is appended. Validate still bounds the
// result by the manifest's request.
func widen(grants []plugin.Capability, g plugin.Capability) []plugin.Capability {
	i := slices.IndexFunc(grants, func(c plugin.Capability) bool { return plugin.GrantKey(c) == plugin.GrantKey(g) })
	if i < 0 {
		return append(grants, g)
	}
	if g.Parameters == nil {
		return grants
	}
	p := plugin.Parameters{Name: g.Parameters.Name}
	if old := grants[i].Parameters; old != nil {
		p = *old
	}
	p.Tools = union(p.Tools, g.Parameters.Tools)
	p.Types = union(p.Types, g.Parameters.Types)
	grants[i].Parameters = &p
	return grants
}

func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// locate returns the tree id of the first entry of component name in entries.
func locate(entries []loader.EntryOptions, prefix, name string) (string, bool) {
	for _, e := range entries {
		if e.Name == name {
			return prefix + e.ID, true
		}
		if at, ok := locate(e.Children, prefix+e.ID+loader.Separator, name); ok {
			return at, true
		}
	}
	return "", false
}

// parentOf is the tree id of id's group; "" for a top-level entry.
func parentOf(id string) string {
	if i := strings.LastIndex(id, loader.Separator); i >= 0 {
		return id[:i]
	}
	return ""
}

// installed finds a plugin entry for plugin name anywhere in entries.
func installed(entries []loader.EntryOptions, prefix, name string) (string, bool) {
	for _, e := range entries {
		if e.Name == EntryName && e.ID == name {
			return prefix + e.ID, true
		}
		if at, ok := installed(e.Children, prefix+e.ID+loader.Separator, name); ok {
			return at, true
		}
	}
	return "", false
}

func (m *Manager) apply(ctx context.Context, snap *config.Snapshot, ops ...loader.Op) (Result, error) {
	rev, err := m.cfg.Apply(ctx, config.Edit{Revision: snap.Revision, Ops: ops})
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
