// Package query is how the UI, the SDK and tools read sessions
// (docs/harness/areas/session-views.md DH-D-VIEW-5): one interface that lists
// sessions (grouped by project), observes one through a bounded window and a
// snapshot of its built-in views, traces it across its forks with a bounded
// lineage, and follows it as it grows. It reads the store only; it never writes.
package query

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// Bounds of the reads.
const (
	// DefaultWindow is an Observe or Trace window with no limit.
	DefaultWindow = 100
	// MaxWindow clamps every window.
	MaxWindow = 500
	// DefaultLimit is a List page with no limit; MaxLimit clamps every page
	// (query.Config of docs/harness/areas/session-views.md §6.2).
	DefaultLimit = 20
	MaxLimit     = 100
	// MaxListed bounds the store candidates ListByProject and Lineage's fork
	// search examine (WithMaxListed lowers it).
	MaxListed = 10_000
	// listPage is the page those walks ask the store for.
	listPage = 100
	// MaxLineage bounds the fork chain a lineage or trace walks.
	MaxLineage = 32
	// MaxCreators bounds the walk from a subagent's session to the session that
	// created it, the one a workspace holds (WithCreators).
	MaxCreators = 16
	// ReadWindowMax clamps Event's neighbours on each side, and
	// LineageMaxNodes the forks Descendants returns.
	ReadWindowMax   = 50
	LineageMaxNodes = 500
	// DefaultFollowInterval is how often a follower polls the store.
	DefaultFollowInterval = 100 * time.Millisecond
)

// Caller is what a reader may see (DH-D-VIEW-5: "within what the caller may
// see"). Every method applies the same rule: List and ListByProject leave out
// what the caller may not see, and Observe, Lineage, Trace and Follow answer
// for such a session exactly as for a missing one (session/not-found), so a
// caller cannot tell a session it may not see from one that does not exist.
type Caller struct {
	// AllProjects sees the sessions of every project.
	AllProjects bool
	// Projects are the workspace ids whose sessions it sees otherwise.
	Projects []string
	// Ungrouped sees the sessions attached to no project.
	Ungrouped bool
	// Hidden sees pending and archived sessions.
	Hidden bool
}

// Viewer sees every session that is not hidden: the default caller.
func Viewer() Caller { return Caller{AllProjects: true, Ungrouped: true} }

// Operator sees every session, hidden ones too.
func Operator() Caller { return Caller{AllProjects: true, Ungrouped: true, Hidden: true} }

// Sees reports whether c may see a session attached to workspace ws ("" when
// ungrouped) with flags f.
func (c Caller) Sees(ws string, f workspace.Flags) bool {
	if f.Archive.Hidden() && !c.Hidden {
		return false
	}
	if ws == "" {
		return c.Ungrouped
	}
	return c.AllProjects || slices.Contains(c.Projects, ws)
}

func (c Caller) seesProject(ws string) bool { return c.AllProjects || slices.Contains(c.Projects, ws) }

// Service reads sessions from one store for one caller. Membership and flags
// come from the workspace registry when one is given; without it every session
// is ungrouped and unflagged (or flagged by WithMarks).
type Service struct {
	st         store.Store
	ws         *workspace.Registry
	marks      workspace.Marks
	caller     Caller
	creators   bool
	interval   time.Duration
	maxListed  int
	maxCatchUp int
}

// Option configures New.
type Option func(*Service)

// WithWorkspaces groups by r's projects and reads flags from it.
func WithWorkspaces(r *workspace.Registry) Option {
	return func(s *Service) {
		s.ws = r
		if r != nil {
			s.marks = r
		}
	}
}

// WithMarks reads archive marks from m (a store without machine-state tables).
func WithMarks(m workspace.Marks) Option { return func(s *Service) { s.marks = m } }

// WithCaller reads as c; the default is Viewer.
func WithCaller(c Caller) Option { return func(s *Service) { s.caller = c } }

// WithCreators counts a session no workspace holds, as a subagent's is, to the
// workspace of the nearest session that created it: only a caller that may see
// that one sees it, and one below a hidden creator is hidden with it. When the
// creators cannot be followed to an end (one is gone, or MaxCreators passes)
// only an AllProjects caller sees it, since nothing says whose it is.
func WithCreators() Option { return func(s *Service) { s.creators = true } }

// WithFollowInterval sets the follower's poll interval.
func WithFollowInterval(d time.Duration) Option {
	return func(s *Service) {
		if d > 0 {
			s.interval = d
		}
	}
}

// WithMaxListed lowers the candidate bound of the walks below MaxListed.
func WithMaxListed(n int) Option {
	return func(s *Service) {
		if n > 0 && n < MaxListed {
			s.maxListed = n
		}
	}
}

// WithMaxCatchUp sets how many log events past the stored rows an Observe
// (an Exact read) folds before it fails with view/behind; the default is
// views.DefaultMaxCatchUpEvents.
func WithMaxCatchUp(n int) Option {
	return func(s *Service) {
		if n > 0 {
			s.maxCatchUp = n
		}
	}
}

// New is a Service over st.
func New(st store.Store, opts ...Option) *Service {
	s := &Service{st: st, caller: Viewer(), interval: DefaultFollowInterval, maxListed: MaxListed, maxCatchUp: views.DefaultMaxCatchUpEvents}
	for _, o := range opts {
		o(s)
	}
	return s
}

// As is a copy of s reading as c.
func (s *Service) As(c Caller) *Service {
	cp := *s
	cp.caller = c
	return &cp
}

// Entry is one listed session: its header, store summary, list summary view and
// flags. The summary is read at Stored freshness (its row, never the log):
// SummaryState says whether it is current, behind the log (AsOfSeq is then the
// next seq it reflects) or pending (no usable row: Summary is the zero value
// and means nothing).
type Entry struct {
	ID           session.ID
	Header       store.Header
	Events       event.Seq
	LastEventAt  time.Time
	Summary      views.ListSummary
	SummaryState views.ValueState
	// AsOfSeq is the next seq the summary reflects; zero when pending.
	AsOfSeq event.Seq
	Flags   workspace.Flags
	// Workspace is the project the session is attached to, or counted to under
	// WithCreators; "" when ungrouped.
	Workspace string
}

// ListOptions filters List and ListByProject. What the caller may not see is
// never listed (Caller); hidden sessions are listed only to a Hidden caller.
type ListOptions struct {
	Cwd, Creator string
	// IncludeBlank lists sessions with no prompt; by default they are hidden.
	// A session whose summary is pending is listed either way: whether it is
	// blank is not known.
	IncludeBlank bool
	// Limit and Cursor page List (the store's keyset); ListByProject walks all.
	// Limit 0 (or less) is DefaultLimit, more than MaxLimit is MaxLimit.
	Limit  int
	Cursor string
	// AsOf is the cut of List's first page (zero: now); later pages keep the
	// cut their cursor carries.
	AsOf time.Time
}

// Page is one page of List.
type Page struct {
	Entries []Entry
	Next    string
}

// List is one page of sessions by their last prompt (a blank session by its
// creation), newest first, then id, as of the first page's cut
// (store.OrderPrompt on the store's last_prompt_at index, DH-D-VIEW-5): an
// assistant's activity never reorders it, and a session prompted while the
// caller pages keeps its place, so no session is skipped or listed twice; a
// session created after the cut is left to a new listing. Each entry has its
// summary and flags; blank sessions and those the caller may not see are
// filtered out, so a page may hold fewer than Limit.
func (s *Service) List(ctx context.Context, o ListOptions) (Page, error) {
	p, _, err := s.page(ctx, store.Query{Cwd: o.Cwd, Creator: o.Creator, Limit: pageLimit(o.Limit), Cursor: o.Cursor,
		Order: store.OrderPrompt, AsOf: o.AsOf}, o)
	return p, err
}

// pageLimit is the store page List asks for: n within (0, MaxLimit].
func pageLimit(n int) int {
	switch {
	case n <= 0:
		return DefaultLimit
	case n > MaxLimit:
		return MaxLimit
	}
	return n
}

// page is one filtered store page and how many candidates it examined.
func (s *Service) page(ctx context.Context, q store.Query, o ListOptions) (Page, int, error) {
	p, err := s.st.List(ctx, q)
	if err != nil {
		return Page{}, 0, err
	}
	out := Page{Next: p.Next}
	for _, sum := range p.Summaries {
		e, seen, err := s.entry(ctx, sum)
		if err != nil {
			return Page{}, 0, err
		}
		if seen && (o.IncludeBlank || e.SummaryState == views.Pending || !e.Summary.Blank) {
			out.Entries = append(out.Entries, e)
		}
	}
	return out, len(p.Summaries), nil
}

// entry is sum's entry; seen is false, and the summary not read, when the
// caller may not see it.
func (s *Service) entry(ctx context.Context, sum store.Summary) (e Entry, seen bool, err error) {
	id := session.ID(sum.Header.ID)
	a, err := s.access(ctx, id)
	if err != nil || !s.sees(a) {
		return Entry{}, false, err
	}
	e = Entry{ID: id, Header: sum.Header, Events: sum.NextSeq, LastEventAt: sum.LastEventAt, Workspace: a.ws, Flags: a.flags}
	var v views.Value
	if e.Summary, v, err = s.summary(ctx, sum); err != nil {
		return Entry{}, false, err
	}
	e.SummaryState, e.AsOfSeq = v.State, v.AsOfSeq
	return e, true, nil
}

// standing is what decides who may see a session.
type standing struct {
	ws    string
	flags workspace.Flags
	// hidden says the session, or a creator it is counted through, is hidden, and
	// lost that its creators could not be followed to an end (WithCreators).
	hidden, lost bool
}

func (s *Service) sees(a standing) bool {
	if a.lost && !s.caller.AllProjects || a.hidden && !s.caller.Hidden {
		return false
	}
	return s.caller.Sees(a.ws, a.flags)
}

// access is session id's standing: its project and flags, and under
// WithCreators those of the creators it is counted through.
func (s *Service) access(ctx context.Context, id session.ID) (standing, error) {
	var a standing
	for n := 0; n <= MaxCreators; n++ {
		ws, f, err := s.held(ctx, id)
		if err != nil {
			return standing{}, err
		}
		if n == 0 {
			a.flags = f
		}
		a.hidden = a.hidden || f.Archive.Hidden()
		if ws != "" || !s.creators {
			a.ws = ws
			return a, nil
		}
		sum, err := s.st.Stat(ctx, string(id))
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
			break
		}
		if err != nil {
			return standing{}, err
		}
		if id = session.ID(sum.Header.Creator); id == "" {
			return a, nil
		}
	}
	a.lost = true
	return a, nil
}

// held is the project session id is itself attached to, and its flags.
func (s *Service) held(ctx context.Context, id session.ID) (ws string, f workspace.Flags, err error) {
	if s.marks != nil {
		if f, err = s.marks.Flags(ctx, id); err != nil {
			return "", f, err
		}
	}
	if s.ws != nil {
		if ws, _, err = s.ws.WorkspaceOf(ctx, id); err != nil {
			return "", f, err
		}
	}
	return ws, f, nil
}

// notFound is what a caller learns of a session that is missing, deleted or
// that it may not see: the same error for all three.
func notFound(id session.ID) error {
	return store.Errorf(store.CodeNotFound, "no session %s", id)
}

// WorkspaceOf is the workspace session id belongs to, "" for none; a session
// the caller may not see is notFound. The workspace is the one the visibility
// check read, so a concurrent move cannot answer one it did not check.
func (s *Service) WorkspaceOf(ctx context.Context, id session.ID) (string, error) {
	_, ws, err := s.visible(ctx, id)
	return ws, err
}

// check is session id's summary when the caller may see it, notFound otherwise.
func (s *Service) check(ctx context.Context, id session.ID) (store.Summary, error) {
	sum, _, err := s.visible(ctx, id)
	return sum, err
}

// visible is check with the workspace its one read of the membership and flags
// decided on.
func (s *Service) visible(ctx context.Context, id session.ID) (store.Summary, string, error) {
	sum, err := s.st.Stat(ctx, string(id))
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
		return store.Summary{}, "", notFound(id)
	}
	if err != nil {
		return store.Summary{}, "", err
	}
	a, err := s.access(ctx, id)
	if err != nil {
		return store.Summary{}, "", err
	}
	if !s.sees(a) {
		return store.Summary{}, "", notFound(id)
	}
	return sum, a.ws, nil
}

// summary is the session's list summary at Stored freshness against the head
// sum reports (M1-G-STORE-12): its stored row as it is, never a fold of the log,
// so one page costs one checkpoint read per session however long its logs.
func (s *Service) summary(ctx context.Context, sum store.Summary) (views.ListSummary, views.Value, error) {
	d := views.ListSummaryView()
	if sum.NextSeq == 0 {
		st, v := views.StoredState(d, sum.Header, nil, 0)
		return st, v, nil
	}
	r, err := s.st.OpenRead(ctx, sum.Header.ID)
	if err != nil {
		return views.ListSummary{}, views.Value{}, err
	}
	defer func() { _ = r.Close(ctx) }()
	cps, err := r.Checkpoints(ctx)
	if err != nil {
		return views.ListSummary{}, views.Value{}, err
	}
	st, v := views.StoredState(d, r.Header(), cps, sum.NextSeq)
	return st, v, nil
}

// cut is one committed cut of a log: everything below head and nothing past
// it. Its checkpoints are read once and only those below head are kept; its
// records are read once, from the earliest position any fold needs.
type cut struct {
	head event.Seq
	hdr  store.Header
	cps  []store.Checkpoint
	from event.Seq
	evs  []event.Event
}

func readCut(ctx context.Context, r store.Reader, head event.Seq) (*cut, error) {
	cps, err := r.Checkpoints(ctx)
	if err != nil {
		return nil, err
	}
	c := &cut{head: head, hdr: r.Header()}
	for _, cp := range cps {
		if cp.Seq < head {
			c.cps = append(c.cps, cp)
		}
	}
	return c, nil
}

// start is d's state from its stored row in c when one is usable (a row
// records the seq it reflects), else d's initial state; from is where the log
// takes it up.
func start[S any](c *cut, d views.Definition[S]) (S, event.Seq) {
	state, v := views.StoredState(d, c.hdr, c.cps, c.head)
	if v.State == views.Pending {
		return d.Init(c.hdr), 0
	}
	return state, v.AsOfSeq
}

// load reads c's records [from, head) in one read.
func (c *cut) load(ctx context.Context, r store.Reader, from event.Seq) error {
	c.from = from
	n := int(c.head) - int(from)
	if n <= 0 {
		return nil
	}
	recs, err := r.Read(ctx, from, n, store.ReadOptions{})
	if err != nil {
		return err
	}
	if len(recs) != n {
		return store.Errorf(store.CodeNotFound, "session %s: %d of the %d records below its head %d", c.hdr.ID, len(recs), n, c.head)
	}
	c.evs = events(recs)
	return nil
}

// finish is d folded from state over c's records from from up to the head.
func finish[S any](c *cut, d views.Definition[S], state S, from event.Seq) S {
	if from >= c.head {
		return state
	}
	return views.FoldFrom(d, state, c.evs[from-c.from:])
}

func events(recs []store.Record) []event.Event {
	out := make([]event.Event, len(recs))
	for i, r := range recs {
		out[i] = event.Of(r)
	}
	return out
}

// Group is one project of ListByProject and its sessions. The ungrouped group
// has no workspace.
type Group struct {
	Workspace workspace.Workspace
	Ungrouped bool
	Sessions  []Entry
}

// Listing is ListByProject's result.
type Listing struct {
	Groups []Group
	// Examined is how many store candidates the walk read.
	Examined int
	// Truncated is set when the walk stopped at its candidate bound before the
	// store's last page: Groups then hold only what the examined candidates
	// gave, not every session.
	Truncated bool
}

// ListByProject is every listed session grouped by project: the projects the
// caller may see in the registry's order, each with its sessions pinned first,
// then in the workspace's set order, then by the last prompt (newest first),
// then by id; the ungrouped sessions come last, and a project with no listed
// session is still shown. It examines
// at most MaxListed store candidates (filtered ones count) and reports
// Truncated when that bound cut the walk.
func (s *Service) ListByProject(ctx context.Context, o ListOptions) (Listing, error) {
	var projects []workspace.Workspace
	if s.ws != nil {
		all, err := s.ws.List(ctx)
		if err != nil {
			return Listing{}, err
		}
		for _, w := range all {
			if s.caller.seesProject(w.ID) {
				projects = append(projects, w)
			}
		}
	}
	groups := make([]Group, len(projects), len(projects)+1)
	at := map[string]int{}
	for i, w := range projects {
		groups[i] = Group{Workspace: w}
		at[w.ID] = i
	}
	ungrouped := Group{Ungrouped: true}
	var out Listing
	q := store.Query{Cwd: o.Cwd, Creator: o.Creator, Order: store.OrderPrompt}
	complete := false
	for out.Examined < s.maxListed {
		q.Limit = min(listPage, s.maxListed-out.Examined)
		p, n, err := s.page(ctx, q, o)
		if err != nil {
			return Listing{}, err
		}
		out.Examined += n
		for _, e := range p.Entries {
			if i, ok := at[e.Workspace]; ok {
				groups[i].Sessions = append(groups[i].Sessions, e)
			} else {
				ungrouped.Sessions = append(ungrouped.Sessions, e)
			}
		}
		if p.Next == "" {
			complete = true
			break
		}
		if n == 0 {
			break
		}
		q.Cursor = p.Next
	}
	out.Truncated = !complete
	if len(ungrouped.Sessions) > 0 {
		groups = append(groups, ungrouped)
	}
	var pos map[session.ID]int
	if s.ws != nil {
		p, err := s.ws.Positions(ctx)
		if err != nil {
			return Listing{}, err
		}
		pos = p
	}
	for i := range groups {
		slices.SortFunc(groups[i].Sessions, func(a, b Entry) int { return bySidebar(pos, a, b) })
	}
	out.Groups = groups
	return out, nil
}

// bySidebar orders a project's sessions: pinned first, then those with a set
// position (the workspace's order, OrderSessions) by it, then the last prompt
// (newest first; a blank session by its creation), then id.
func bySidebar(pos map[session.ID]int, a, b Entry) int {
	if a.Flags.Pinned != b.Flags.Pinned {
		if a.Flags.Pinned {
			return -1
		}
		return 1
	}
	pa, oka := pos[a.ID]
	pb, okb := pos[b.ID]
	switch {
	case oka && okb && pa != pb:
		return cmp.Compare(pa, pb)
	case oka != okb:
		if oka {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(lastPrompt(b), lastPrompt(a)); c != 0 {
		return c
	}
	return strings.Compare(string(a.ID), string(b.ID))
}

func sortIDs(ids []session.ID) { slices.Sort(ids) }

func lastPrompt(e Entry) int64 {
	if e.Summary.LastPromptAt != 0 {
		return e.Summary.LastPromptAt
	}
	return e.Header.CreatedAt.UnixMilli()
}
