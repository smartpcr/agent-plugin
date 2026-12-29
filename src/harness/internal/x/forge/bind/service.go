package bind

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
)

// Name is the component's catalogue name.
const Name = "x.forge.bind"

// ReasonNotBound: Dismiss was asked for a change request the session does not
// list. ReasonAddress: no provider reads the address or remote given.
const (
	ReasonNotBound herr.Reason = "forge/not-bound"
	ReasonAddress  herr.Reason = "forge/address-unknown"
)

// Config is the component's configuration; a zero field takes its default.
type Config struct {
	// DiscoveryTimeout (30s) bounds one branch lookup.
	DiscoveryTimeout time.Duration `json:"discoveryTimeout,omitempty"`
	// MaxScanBytes (1 MiB) bounds what is read of the output of one call or job,
	// over its streams and saved outputs together: what the result holds comes
	// first, then each saved output from its start.
	MaxScanBytes int64 `json:"maxScanBytes,omitempty"`
}

// Item is one change request a session lists.
type Item struct {
	Binding
	// Session is the session that bound it: the one asked for, or a subagent of
	// it.
	Session session.ID
	// Ref and Update are its status; Known is false while no provider reads it.
	Ref    forge.Ref
	Known  bool
	Update forge.Update
}

// LookupFailure is a branch lookup that failed and has not succeeded since.
type LookupFailure struct {
	Repository forge.Repository
	Branch     string
	Err        error
}

// List is what a session works on, its own change requests first.
type List struct {
	Items    []Item
	Failures []LookupFailure
}

// Service is the bindings of this process's sessions, under Key.
type Service struct {
	ctx      *cordis.Context
	cfg      Config
	forge    forge.Service
	sessions session.Service
	folds    *views.Registry
	fold     views.Handle[Bindings]

	// writing makes "is it bound already" and the append one step.
	writing sync.Mutex
	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
	failed  map[session.ID]map[push]error
	lookups chan struct{} // one is held by each lookup of a pushed branch
	family  family
}

// maxLookups bounds the lookups of pushed branches open at once, over all
// sessions. It is below a provider's own bound on its requests, so a push of
// many branches leaves room for status reads.
const maxLookups = 2

// Key is the service's key.
var Key = cordis.NewServiceKey[*Service]("forge.bind")

// LookupsChanged is notified with the session whose List.Failures changed.
var LookupsChanged = cordis.NewEvent[session.ID]("forge/lookups-changed")

// Component is x.forge.bind. Unloading it ends its lookups before the fiber is
// gone; what is bound stays in each session's log.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if cfg.DiscoveryTimeout < 0 || cfg.MaxScanBytes < 0 {
		return errors.New("x.forge.bind: a limit is negative")
	}
	cfg.DiscoveryTimeout = cmp.Or(cfg.DiscoveryTimeout, 30*time.Second)
	cfg.MaxScanBytes = cmp.Or(cfg.MaxScanBytes, 1<<20)
	s := &Service{ctx: ctx, cfg: cfg, failed: map[session.ID]map[push]error{}, lookups: make(chan struct{}, maxLookups)}
	var err error
	if s.forge, err = forge.Key.Get(ctx); err != nil {
		return err
	}
	if s.sessions, err = session.Key.Get(ctx); err != nil {
		return err
	}
	if s.folds, err = views.Key.Get(ctx); err != nil {
		return err
	}
	if s.fold, err = views.Ensure(s.folds, Fold()); err != nil {
		return err
	}
	if _, err := ctx.Effect("forge.bind.close", func() (cordis.Disposer, error) {
		return func() error {
			s.mu.Lock()
			s.closed = true
			s.mu.Unlock()
			s.running.Wait()
			return nil
		}, nil
	}); err != nil {
		return err
	}
	if _, err := tools.Settled.On(ctx, func(_ *cordis.Context, t tools.Settlement) error { return s.settled(t) }); err != nil {
		return err
	}
	if _, err := session.Committed.On(ctx, func(_ *cordis.Context, a session.CommittedArgs) error {
		if job, err := jobs.SettledType.As(a.Event); err == nil {
			s.start(func(ctx context.Context) { s.jobSettled(ctx, a.Session, job) })
		}
		return nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(forge.Key.Name(), session.Key.Name(), views.Key.Name()))

// start runs fn in the background until the component unloads.
func (s *Service) start(fn func(context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.running.Go(func() { fn(s.ctx.Lifetime()) })
}

// settled reads one settled shell call, the model's or a script's.
func (s *Service) settled(t tools.Settlement) error {
	c := t.Call()
	id := c.Agent().Session
	var line, shell string
	var ok bool
	out := output{left: s.cfg.MaxScanBytes}
	switch r := t.Result().Value.(type) {
	case shelltools.Result:
		line, shell, ok = r.Command, r.Shell, r.Outcome == "exited" && r.ExitCode == 0
		out.add(r.Stdout.Tail)
		out.add(r.Stderr.Tail)
		for _, st := range []shelltools.Stream{r.Stdout, r.Stderr} {
			if st.Truncated && st.Spill != nil {
				s.saved(s.ctx.Lifetime(), id, st.Spill.ID, &out)
			}
		}
	case shelltools.PersistentResult:
		line, shell, ok = r.Command, r.Shell, r.Outcome == "exited" && r.ExitCode == 0
		out.add(r.Output)
	default:
		return nil
	}
	return s.scan(s.ctx.Lifetime(), id, c.ID(), line, shell, ok, out)
}

// saved adds a saved output to out. One that cannot be read counts as cut: what
// the result itself holds is read in any case.
func (s *Service) saved(ctx context.Context, id session.ID, ref string, out *output) {
	st, ok := spill.Key.Lookup(s.ctx)
	if !ok || out.left == 0 {
		out.cut = true
		return
	}
	r, err := st.Open(ctx, string(id), ref)
	if err == nil {
		defer func() { _ = r.Close() }()
		var b []byte
		if b, err = io.ReadAll(io.LimitReader(r, out.left+1)); err == nil {
			out.add(string(b))
			return
		}
	}
	out.cut = true
	s.ctx.Logger().Warnf("x.forge.bind: saved output of session %s: %v", id, err)
}

// scan binds what one call's command and output are evidence of, and then looks
// up the branches it pushed in the background: a lookup may find the change
// request the call created, and the first evidence is the one kept.
func (s *Service) scan(ctx context.Context, id session.ID, call, line, shell string, ok bool, out output) error {
	cmds, readable := parse(line, shell == shelltools.PwshName)
	if !readable {
		return nil
	}
	named, pushed := read(s.forge, cmds, ok, out)
	if err := s.bind(ctx, id, call, named); err != nil {
		return err
	}
	slices.SortFunc(pushed, func(a, b push) int { return cmp.Compare(a.repo.Path+" "+a.branch, b.repo.Path+" "+b.branch) })
	for _, p := range slices.Compact(pushed) {
		s.start(func(ctx context.Context) {
			select { // before discover, whose time limit is for the lookup alone
			case s.lookups <- struct{}{}:
				defer func() { <-s.lookups }()
				_ = s.discover(ctx, id, p, call) // kept in failed
			case <-ctx.Done():
			}
		})
	}
	return nil
}

// bind appends an event for each of named that the session does not list yet.
func (s *Service) bind(ctx context.Context, id session.ID, call string, named []found) error {
	if len(named) == 0 {
		return nil
	}
	s.writing.Lock()
	defer s.writing.Unlock()
	have, err := s.bindings(ctx, id)
	if err != nil {
		return err
	}
	var ds []event.Draft
	for _, n := range named {
		if have.index(n.url) >= 0 {
			continue
		}
		d, err := Type.Draft(Payload{Action: n.action, URL: n.url, CallID: call})
		if err != nil {
			return err
		}
		ds = append(ds, d)
		have = append(have, Binding{URL: n.url})
	}
	return s.append(ctx, id, ds)
}

func (s *Service) append(ctx context.Context, id session.ID, ds []event.Draft) error {
	if len(ds) == 0 {
		return nil
	}
	if live, ok := s.sessions.Get(id); ok {
		_, err := live.AppendGroup(ctx, ds)
		return err
	}
	_, err := s.sessions.RecordLogOnly(ctx, id, ds, session.LogOnlyOptions{})
	return err
}

// bindings is the fold of a live or stored session.
func (s *Service) bindings(ctx context.Context, id session.ID) (Bindings, error) {
	var from session.ReadSession
	if live, ok := s.sessions.Get(id); ok {
		from = live
	} else {
		stored, release, err := s.sessions.OpenRead(ctx, id)
		if err != nil {
			return nil, err
		}
		defer release()
		from = stored
	}
	snap, err := s.folds.Read(ctx, from, FoldKey)
	if err != nil {
		return nil, err
	}
	b, err := s.fold.Get(snap)
	return slices.Clip(b), err
}

// discover binds the change requests that p heads. A failure is kept for List
// until a lookup of p succeeds.
func (s *Service) discover(ctx context.Context, id session.ID, p push, call string) error {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.DiscoveryTimeout)
	defer cancel()
	refs, err := s.forge.FindByHead(ctx, p.repo, p.branch)
	if err == nil {
		var named []found
		for _, r := range refs {
			if u, ok := s.forge.URL(r); ok {
				named = append(named, found{Discovered, u})
			}
		}
		err = s.bind(ctx, id, call, named)
	}
	s.mu.Lock()
	_, failed := s.failed[id][p]
	if err != nil && s.failed[id] == nil {
		s.failed[id] = map[push]error{}
	}
	if err != nil {
		s.failed[id][p] = err
	} else {
		delete(s.failed[id], p)
	}
	s.mu.Unlock()
	if failed || err != nil {
		LookupsChanged.Notify(s.ctx, id)
	}
	return err
}

// jobSettled reads the output of a background job that a shell call started
// (U-K2-12): the call's own result had none. Without the call, its command or
// the output nothing is bound.
func (s *Service) jobSettled(ctx context.Context, log session.ReadSession, end jobs.Settled) {
	reg, ok := jobs.Key.Lookup(s.ctx)
	if !ok {
		return
	}
	events, err := log.Read(ctx, 0, 0)
	if err != nil {
		s.ctx.Logger().Warnf("x.forge.bind: job %s: %v", end.JobID, err)
		return
	}
	var call string
	var made event.ToolCallPayload
	for _, ev := range slices.Backward(events) {
		if r, err := jobs.RegisteredType.As(ev); err == nil && r.JobID == end.JobID {
			call = r.ToolCall.CallID
		}
		if c, err := event.ToolCall.As(ev); err == nil && call != "" && c.CallID == call {
			made = c
			break
		}
	}
	var in struct{ Command string }
	if made.Name != shelltools.BashName && made.Name != shelltools.PwshName || json.Unmarshal([]byte(made.Arguments), &in) != nil {
		return
	}
	out, err := reg.ReadAt(end.JobID, 0, jobs.Caller{Session: log.ID()})
	if err != nil {
		return // forgotten: branch discovery and Track remain
	}
	texts := output{left: s.cfg.MaxScanBytes}
	texts.add(string(out.Text))
	if out.Lossy {
		for _, ref := range out.Spills {
			s.saved(ctx, log.ID(), ref, &texts)
		}
	}
	if err := s.scan(ctx, log.ID(), call, in.Command, made.Name, end.ExitCode != nil && *end.ExitCode == 0, texts); err != nil {
		s.ctx.Logger().Warnf("x.forge.bind: job %s: %v", end.JobID, err)
	}
}

// DiscoverBranch looks up the change requests branch heads in the repository of
// a Git remote, and binds them to the session.
func (s *Service) DiscoverBranch(ctx context.Context, id session.ID, remote, branch string) error {
	repo, ok := s.forge.Repository(remote)
	if !ok {
		return herr.New(ReasonAddress, "no provider reads that remote")
	}
	return s.discover(ctx, id, push{repo, branch}, "")
}

// Track lists the change request at url, also when it was dismissed.
func (s *Service) Track(ctx context.Context, id session.ID, url string) error {
	return s.act(ctx, id, url, Tracked)
}

// Dismiss hides the change request at url until it is tracked.
func (s *Service) Dismiss(ctx context.Context, id session.ID, url string) error {
	return s.act(ctx, id, url, Dismissed)
}

func (s *Service) act(ctx context.Context, id session.ID, url string, a Action) error {
	s.writing.Lock()
	defer s.writing.Unlock()
	have, err := s.bindings(ctx, id)
	if err != nil {
		return err
	}
	// An address listed needs no provider, so it can be dismissed without one.
	i := have.index(url)
	if i < 0 {
		r, ok := s.forge.Resolve(url)
		if ok {
			url, ok = s.forge.URL(r)
		}
		if !ok {
			return herr.New(ReasonAddress, "that is no change request a provider reads")
		}
		i = have.index(url)
	}
	switch {
	case i < 0 && a == Dismissed:
		return herr.New(ReasonNotBound, "the session does not list that change request")
	case i >= 0 && have[i].Dismissed == (a == Dismissed):
		return nil
	}
	d, err := Type.Draft(Payload{Action: a, URL: url})
	if err != nil {
		return err
	}
	return s.append(ctx, id, []event.Draft{d})
}

// ChangeRequests lists what the session and its direct subagents work on,
// without what was dismissed. What the session itself dismissed is hidden for
// its subagents' bindings too; a subagent's dismissal hides only its own.
func (s *Service) ChangeRequests(ctx context.Context, id session.ID) (List, error) {
	var l List
	children, err := s.children(ctx, id)
	if err != nil {
		return l, err
	}
	if l.Items, err = s.items(id, children, func(from session.ID) (Bindings, error) { return s.bindings(ctx, from) }); err != nil {
		return List{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for p, err := range s.failed[id] {
		l.Failures = append(l.Failures, LookupFailure{p.repo, p.branch, err})
	}
	slices.SortFunc(l.Failures, func(a, b LookupFailure) int {
		return cmp.Compare(a.Repository.Path+" "+a.Branch, b.Repository.Path+" "+b.Branch)
	})
	return l, nil
}

// items are the change requests id and its children work on, by the bindings
// read gives of each.
func (s *Service) items(id session.ID, children []session.ID, read func(session.ID) (Bindings, error)) ([]Item, error) {
	var out []Item
	var hidden []string // the addresses id dismissed; id is read first
	for _, from := range append([]session.ID{id}, children...) {
		bs, err := read(from)
		if err != nil {
			return nil, fmt.Errorf("bindings of session %s: %w", from, err)
		}
		for _, b := range bs {
			if b.Dismissed && from == id {
				hidden = append(hidden, b.URL)
			}
			if b.Dismissed || slices.Contains(hidden, b.URL) || slices.ContainsFunc(out, func(i Item) bool { return i.URL == b.URL }) {
				continue
			}
			it := Item{Binding: b, Session: from}
			if it.Ref, it.Known = s.forge.Resolve(b.URL); it.Known {
				it.Update, _ = s.forge.Latest(it.Ref)
			}
			out = append(out, it)
		}
	}
	return out, nil
}

// children are the subagent sessions id created: stored, or live and not stored
// yet.
func (s *Service) children(ctx context.Context, id session.ID) ([]session.ID, error) {
	var out []session.ID
	if err := s.stored(ctx, store.Query{Creator: string(id)}, func(h session.Header) { out = append(out, session.ID(h.ID)) }); err != nil {
		return nil, err
	}
	return s.withLive(id, out), nil
}

// stored gives fn the header of every stored session q matches.
func (s *Service) stored(ctx context.Context, q store.Query, fn func(session.Header)) error {
	st, ok := session.StoreKey.Lookup(s.ctx)
	if !ok {
		return nil
	}
	for q.Limit = store.MaxPage; ; {
		page, err := st.List(ctx, q)
		if err != nil {
			return err
		}
		for _, sum := range page.Summaries {
			fn(sum.Header)
		}
		if q.Cursor = page.Next; q.Cursor == "" {
			return nil
		}
	}
}

// withLive is the stored children of id and its live ones not among them.
func (s *Service) withLive(id session.ID, stored []session.ID) []session.ID {
	out := slices.Clone(stored)
	for _, live := range s.sessions.Live() {
		if live.Header().Creator == string(id) && !slices.Contains(out, live.ID()) {
			out = append(out, live.ID())
		}
	}
	return out
}

// Watch keeps the status of what the session lists fresh until owner unloads,
// and calls fn after the list or a status in it changed; ChangeRequests gives
// the present one. fn runs on the watch's own goroutine, one call at a time.
func (s *Service) Watch(owner *cordis.Context, id session.ID, fn func()) error {
	wake := make(chan struct{}, 1)
	poke := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	if _, err := session.Committed.On(owner, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == Type.Name() && (a.Session.ID() == id || a.Session.Header().Creator == string(id)) {
			poke()
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := forge.ProvidersChanged.On(owner, func(*cordis.Context, forge.Family) error { poke(); return nil }); err != nil {
		return err
	}
	if _, err := LookupsChanged.On(owner, func(_ *cordis.Context, of session.ID) error {
		if of == id {
			poke()
		}
		return nil
	}); err != nil {
		return err
	}
	watched := map[forge.RefKey]*cordis.Fiber{}
	update := func() {
		l, err := s.ChangeRequests(owner.Lifetime(), id)
		if err != nil {
			s.ctx.Logger().Warnf("x.forge.bind: watch of session %s: %v", id, err)
			return
		}
		gone := map[forge.RefKey]*cordis.Fiber{}
		for k, f := range watched {
			gone[k] = f
		}
		for _, it := range l.Items {
			k := it.Ref.Key()
			delete(gone, k)
			if !it.Known || watched[k] != nil {
				continue
			}
			f, err := owner.Apply("forge.watch", func(c *cordis.Context) error {
				return s.forge.Watch(c, it.Ref, func(forge.Update) { poke() })
			})
			if err == nil {
				watched[k] = f
			}
		}
		for k, f := range gone {
			f.Dispose()
			delete(watched, k)
		}
	}
	update()
	_, err := owner.Effect("forge.bind.watch", func() (cordis.Disposer, error) {
		stop, stopped := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(stopped)
			for {
				select {
				case <-stop:
					return
				case <-wake:
					update()
					fn()
				}
			}
		}()
		return func() error { close(stop); <-stopped; return nil }, nil
	})
	return err
}
