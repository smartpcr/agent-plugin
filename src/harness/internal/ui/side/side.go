// Package side is the side panel (C154, DH-D-UISIDE-4; ui-sidebar-workspace.md
// §6.2 "The side panel"): features register tab kinds, and a person opens
// tabs beside the conversation of a session. The URL names the selected tab
// (?side=<tab>), and without side= the panel is collapsed.
//
// Which tabs a person has open in a session is the State kept per principal
// and session in the authoritative kv namespace ui-side of the home database,
// so a reload, a second browser tab and a second dsh process on the same home
// show the same strip. A tab's id is a slot t1..tMaxTabs, the key of the
// shell.aside contribution that draws it; a closed tab's slot is reused.
//
// A kind with Tabs, the terminal kind (ui/term), stores none: its tabs exist
// while host state does (the terminal roster), each id its address
// ("term:<id>"), drawn through the kind's own prefix aside (Surface.Aside).
// Closing such a tab ends the terminal (Kind.Close), asking first when the
// kind says it is Busy.
//
// A state is released when its session is deleted (Store.Release), in this
// process or, found by Sweep, in another.
package side

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

const (
	// Namespace is the kv namespace the tab states are kept in.
	Namespace = "ui-side"
	// MaxTabs is the most tabs one person has open in one session
	// (side.Config.MaxTabs).
	MaxTabs = 32
)

// Kind is one sort of side tab a feature registers: Claim says whether an
// address is the kind's (a file path, a terminal id), Body draws a tab of it.
// A Fallback kind claims only what no other kind claims. New, optional, is
// the path a "new" button posts to in the panel (labelled NewLabel); Close,
// optional, runs before a tab of the kind is closed, and a failure keeps the
// tab so the close can be retried. Tabs, optional, are the kind's tabs that
// host state makes (never stored), each with its address as id; Busy,
// optional, says a close must be confirmed first.
type Kind struct {
	Name     string
	Title    msg.Key
	Claim    func(addr string) bool
	Body     func(ctx context.Context, rq ui.Req, sid session.ID, addr string) (ui.SafeHTML, error)
	Fallback bool
	New      func(sid string) string
	NewLabel msg.Key
	Close    func(ctx context.Context, who access.Principal, sid session.ID, addr string) error
	Tabs     func(ctx context.Context, who access.Principal, sid session.ID) []Tab
	Busy     func(ctx context.Context, who access.Principal, sid session.ID, addr string) bool
}

// Registry holds the registered kinds, in registration order.
type Registry struct {
	mu    sync.Mutex
	kinds []Kind
}

// Key is the side panel ui.side provides: its kind registry, where a feature
// registers its kind, and its tab store, where a feature's route opens a tab.
var Key = cordis.NewServiceKey[*Surface]("ui.side")

// All is every registered kind, in registration order.
func (r *Registry) All() []Kind {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.kinds)
}

// Add registers k until remove is called; a kind's name is unique.
func (r *Registry) Add(k Kind) (remove func(), err error) {
	if k.Name == "" || k.Claim == nil || k.Body == nil {
		return nil, fmt.Errorf("side: kind %q needs a name, Claim and Body", k.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.ContainsFunc(r.kinds, func(x Kind) bool { return x.Name == k.Name }) {
		return nil, fmt.Errorf("side: kind %q is registered", k.Name)
	}
	r.kinds = append(r.kinds, k)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.kinds = slices.DeleteFunc(r.kinds, func(x Kind) bool { return x.Name == k.Name })
	}, nil
}

// Register adds k as an effect of owner: unloading owner removes the kind
// (stored tabs of it stay, drawn as gone until it returns).
func (r *Registry) Register(owner *cordis.Context, k Kind) error {
	_, err := owner.Effect("side kind "+k.Name, func() (cordis.Disposer, error) {
		remove, err := r.Add(k)
		if err != nil {
			return nil, err
		}
		return func() error { remove(); return nil }, nil
	})
	return err
}

// Kind is the registered kind name.
func (r *Registry) Kind(name string) (Kind, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.kinds, func(x Kind) bool { return x.Name == name })
	if i < 0 {
		return Kind{}, false
	}
	return r.kinds[i], true
}

// Claim is the first registered kind that claims addr, a Fallback kind only
// when no other does.
func (r *Registry) Claim(addr string) (Kind, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, fallback := range []bool{false, true} {
		for _, k := range r.kinds {
			if k.Fallback == fallback && k.Claim(addr) {
				return k, true
			}
		}
	}
	return Kind{}, false
}

// Tab is one open side tab: its slot id, its kind and the address it shows.
// Pane is 1 for a tab in the second pane, set on a drawn State from Layout.
type Tab struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Addr string `json:"addr,omitempty"`
	Pane int    `json:"pane,omitempty"`
	// Mark is set by a kind's Tabs on a tab the side panel's toggle points
	// at (an agent's terminal, DH-ADR-UISIDE-7); it is never stored.
	Mark bool `json:"-"`
	// Rev is set by a kind's Tabs on a tab whose body changes while it is
	// shown (an agent's terminal screen): a new Rev draws the body again
	// (live.go). It is never stored.
	Rev string `json:"-"`
}

// Place is one tab's place in the layout: its pane, 0 or 1.
type Place struct {
	ID   string `json:"id"`
	Pane int    `json:"pane,omitempty"`
}

// State is the tabs one person has open in one session, in strip order, and
// their layout (ui-sidebar-workspace.md §6.2): Split shows the second pane,
// Layout orders the tabs and names each one's pane. Layout also places tabs
// that are not stored (a terminal's tab is host state).
type State struct {
	Tabs   []Tab   `json:"tabs,omitempty"`
	Split  bool    `json:"split,omitempty"`
	Layout []Place `json:"layout,omitempty"`
}

func (s State) clone() State {
	return State{Tabs: slices.Clone(s.Tabs), Split: s.Split, Layout: slices.Clone(s.Layout)}
}

func (s State) empty() bool { return len(s.Tabs) == 0 && len(s.Layout) == 0 && !s.Split }

// Tab is the open tab id.
func (s State) Tab(id string) (Tab, bool) {
	i := slices.IndexFunc(s.Tabs, func(t Tab) bool { return t.ID == id })
	if i < 0 {
		return Tab{}, false
	}
	return s.Tabs[i], true
}

// ErrFull is an open past MaxTabs.
var ErrFull = errors.New("side: every tab slot is in use")

// TabID is the id of slot n, 1..MaxTabs.
func TabID(n int) string { return "t" + strconv.Itoa(n) }

// Store keeps the states. Over storage.db each change runs in one write
// transaction that first reads what other processes committed.
type Store struct {
	ns *kv.Namespace[State] // nil for a memory store

	mu  sync.Mutex
	mem map[string]State

	sigMu sync.Mutex
	sig   chan struct{} // closed and replaced at each change this process makes
}

// Changed is closed at the next change this process makes to any state
// (another process's changes are found by reading, side.Poll).
func (s *Store) Changed() <-chan struct{} {
	s.sigMu.Lock()
	defer s.sigMu.Unlock()
	if s.sig == nil {
		s.sig = make(chan struct{})
	}
	return s.sig
}

func (s *Store) notify() {
	s.sigMu.Lock()
	defer s.sigMu.Unlock()
	if s.sig != nil {
		close(s.sig)
		s.sig = nil
	}
}

// Open opens the store over the home database db: the namespace ui-side,
// created on first use.
func Open(ctx context.Context, db kv.DB) (*Store, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[State]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	return &Store{ns: ns}, nil
}

// NewMemory is a store that keeps its states in memory only.
func NewMemory() *Store { return &Store{mem: map[string]State{}} }

// rowKey is the state's row: principal kind, principal id and session, each
// path-escaped so no part runs into the next.
func rowKey(who access.Principal, sid session.ID) string {
	return url.PathEscape(who.Kind) + "/" + url.PathEscape(who.ID) + "/" + url.PathEscape(string(sid))
}

// Get is who's state in sid, as committed by any process.
func (s *Store) Get(ctx context.Context, who access.Principal, sid session.ID) (State, error) {
	key := rowKey(who, sid)
	if s.ns == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.mem[key].clone(), nil
	}
	if err := s.ns.Fresh(ctx); err != nil {
		return State{}, err
	}
	st, _, err := s.ns.Get(key)
	return st, err
}

// change applies fn to who's state in sid in one transaction; fn reports
// whether to write.
func (s *Store) change(ctx context.Context, who access.Principal, sid session.ID, fn func(*State) (bool, error)) error {
	defer s.notify()
	key := rowKey(who, sid)
	if s.ns == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		st := s.mem[key].clone()
		put, err := fn(&st)
		if put && err == nil {
			if st.empty() {
				delete(s.mem, key)
			} else {
				s.mem[key] = st
			}
		}
		return err
	}
	return s.ns.Update(ctx, func(tx *kv.Txn[State]) error {
		st, _, err := tx.Get(key)
		if err != nil {
			return err
		}
		put, err := fn(&st)
		if err != nil || !put {
			return err
		}
		if st.empty() {
			return tx.Delete(key)
		}
		return tx.Put(key, st)
	})
}

// Open reveals the tab of kind showing addr, or adds one in the lowest free
// slot at the end of the strip.
func (s *Store) Open(ctx context.Context, who access.Principal, sid session.ID, kind, addr string) (Tab, error) {
	var out Tab
	err := s.change(ctx, who, sid, func(st *State) (bool, error) {
		if i := slices.IndexFunc(st.Tabs, func(t Tab) bool { return t.Kind == kind && t.Addr == addr }); i >= 0 {
			out = st.Tabs[i]
			return false, nil
		}
		for n := 1; n <= MaxTabs; n++ {
			if _, used := st.Tab(TabID(n)); !used {
				out = Tab{ID: TabID(n), Kind: kind, Addr: addr}
				st.Tabs = append(st.Tabs, out)
				return true, nil
			}
		}
		return false, ErrFull
	})
	return out, err
}

// sidOf is the session of a row key; "" for a malformed key.
func sidOf(key string) session.ID {
	parts := strings.Split(key, "/")
	if len(parts) != 3 {
		return ""
	}
	sid, err := url.PathUnescape(parts[2])
	if err != nil {
		return ""
	}
	return session.ID(sid)
}

// Sessions are the sessions some principal has a state in.
func (s *Store) Sessions(ctx context.Context) ([]session.ID, error) {
	var keys []string
	if s.ns == nil {
		s.mu.Lock()
		for k := range s.mem {
			keys = append(keys, k)
		}
		s.mu.Unlock()
	} else {
		if err := s.ns.Fresh(ctx); err != nil {
			return nil, err
		}
		keys = s.ns.Keys()
	}
	var out []session.ID
	for _, k := range keys {
		if sid := sidOf(k); sid != "" && !slices.Contains(out, sid) {
			out = append(out, sid)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Release deletes every principal's state in the sessions sids: they were
// deleted (ui-sidebar-workspace.md §6.3).
func (s *Store) Release(ctx context.Context, sids ...session.ID) error {
	if len(sids) == 0 {
		return nil
	}
	defer s.notify()
	if s.ns == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		for k := range s.mem {
			if slices.Contains(sids, sidOf(k)) {
				delete(s.mem, k)
			}
		}
		return nil
	}
	return s.ns.Update(ctx, func(tx *kv.Txn[State]) error {
		for _, k := range tx.Keys() {
			if slices.Contains(sids, sidOf(k)) {
				if err := tx.Delete(k); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// Sweep releases the states of every session gone reports deleted, as a
// session deleted by another process is found, and answers them.
func (s *Store) Sweep(ctx context.Context, gone func(context.Context, session.ID) bool) ([]session.ID, error) {
	sids, err := s.Sessions(ctx)
	if err != nil {
		return nil, err
	}
	sids = slices.DeleteFunc(sids, func(sid session.ID) bool { return !gone(ctx, sid) })
	return sids, s.Release(ctx, sids...)
}

// Close removes tab id, and its place in the layout, and answers the state
// left and whether a stored tab id was open. Closing the last tab of the
// second pane unsplits the panel.
func (s *Store) Close(ctx context.Context, who access.Principal, sid session.ID, id string) (State, bool, error) {
	var out State
	var found bool
	err := s.change(ctx, who, sid, func(st *State) (bool, error) {
		n, m := len(st.Tabs), len(st.Layout)
		st.Tabs = slices.DeleteFunc(st.Tabs, func(t Tab) bool { return t.ID == id })
		st.Layout = slices.DeleteFunc(st.Layout, func(p Place) bool { return p.ID == id })
		found = len(st.Tabs) != n
		split := st.Split
		if split && m != len(st.Layout) && !slices.ContainsFunc(st.Layout, func(p Place) bool { return p.Pane == 1 }) {
			st.Split = false
		}
		out = st.clone()
		return found || m != len(st.Layout) || split != st.Split, nil
	})
	return out, found, err
}

// SetLayout replaces who's layout in sid: split and the tabs' order and
// panes. The caller checks that every place names an open tab once.
func (s *Store) SetLayout(ctx context.Context, who access.Principal, sid session.ID, split bool, places []Place) error {
	return s.change(ctx, who, sid, func(st *State) (bool, error) {
		st.Split, st.Layout = split, slices.Clone(places)
		return true, nil
	})
}
