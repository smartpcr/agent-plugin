// Package complete is ui.complete's registry (DH-D-UICHAT-3, docs/harness/areas/ui-chat.md
// DH-ADR-UICHAT-3): it turns a trigger and the text typed after it into one
// menu. Sources register per trigger; the registry asks every source of a
// trigger under one deadline, orders the groups (files, then subagents, then
// sessions for "@"; Add, then Commands for "/"), cuts each group to MaxRows and
// shows a source that failed or ran out of time as a named, empty group.
// Ranking is the source's own; Rank is the shared rule sources use. Completion
// keeps no state about what it offered and never wakes a session.
package complete

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// The triggers.
const (
	Command rune = '/'
	Mention rune = '@'
)

// Kind is what a candidate names.
type Kind string

// The kinds.
const (
	KindCommand  Kind = "command"
	KindSkill    Kind = "skill"
	KindFile     Kind = "file"
	KindSubagent Kind = "subagent"
	KindSession  Kind = "session"
)

// The groups, in menu order per trigger.
const (
	GroupFiles     = "Files"
	GroupSubagents = "Subagents"
	GroupSessions  = "Sessions"
	GroupAdd       = "Add"
	GroupCommands  = "Commands"
)

// order is each trigger's group order; a group not listed follows them, by name.
var order = map[rune][]string{
	Mention: {GroupFiles, GroupSubagents, GroupSessions},
	Command: {GroupAdd, GroupCommands},
}

// Query is what the caller typed after a trigger: Text, and Drill, the token of
// the candidate whose children are asked for ("" at the top level). Limit, when
// positive and below Config.MaxRows, cuts every group shorter.
type Query struct {
	Principal access.Principal
	Session   session.ID
	Text      string
	Drill     string
	Limit     int
	// Sessions is what sessions the principal may list; a source of other
	// sessions offers only those it allows.
	Sessions access.Filter
}

// Candidate is one menu row. Token is the canonical text the composer inserts
// as a chip; Label what the row shows; Drill marks a row whose choice opens its
// children; Open is a fragment URL or a named client action.
type Candidate struct {
	Kind   Kind
	Token  string
	Label  string
	Detail string
	Group  string
	Icon   string
	Drill  bool
	Open   string
}

// Source answers one trigger. Group names the group its failure is shown under;
// its candidates name their own groups, so one source may fill more than one.
type Source interface {
	Trigger() rune
	Group() string
	Candidates(ctx context.Context, q Query) ([]Candidate, error)
}

// Group is one section of a menu. Failed is set when its source failed or ran
// out of time; the group is then empty and the menu offers a retry.
type Group struct {
	Name       string
	Candidates []Candidate
	Failed     bool
}

// Menu is the answer to one query, groups in menu order, empty ones left out
// unless they failed.
type Menu struct {
	Trigger rune
	Query   Query
	Groups  []Group
}

// Candidates is every row of the menu in display order.
func (m Menu) Candidates() []Candidate {
	var out []Candidate
	for _, g := range m.Groups {
		out = append(out, g.Candidates...)
	}
	return out
}

// Config bounds a menu.
type Config struct {
	MaxRows int           // per group
	Timeout time.Duration // per source
}

// DefaultConfig is ui-chat.md's complete.Config.
var DefaultConfig = Config{MaxRows: 20, Timeout: 2 * time.Second}

// Key is the registry.
var Key = cordis.NewServiceKey[*Registry]("ui.complete")

// Registry holds the sources per trigger.
type Registry struct {
	cfg     Config
	mu      sync.Mutex
	sources []*entry
}

type entry struct{ Source }

// New is an empty registry; a zero field of cfg takes DefaultConfig's.
func New(cfg Config) *Registry {
	if cfg.MaxRows <= 0 {
		cfg.MaxRows = DefaultConfig.MaxRows
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultConfig.Timeout
	}
	return &Registry{cfg: cfg}
}

// ErrInvalid is a source or trigger the registry refuses.
var ErrInvalid = errors.New("complete: invalid source or trigger")

// Register adds s as an effect of owner's fiber: unloading owner removes it.
func (r *Registry) Register(owner *cordis.Context, s Source) error {
	if owner == nil || s == nil || (s.Trigger() != Command && s.Trigger() != Mention) || s.Group() == "" {
		return ErrInvalid
	}
	_, err := owner.Effect("complete source "+s.Group(), func() (cordis.Disposer, error) {
		e := &entry{s}
		r.mu.Lock()
		r.sources = append(r.sources, e)
		r.mu.Unlock()
		return func() error {
			r.mu.Lock()
			r.sources = slices.DeleteFunc(r.sources, func(x *entry) bool { return x == e })
			r.mu.Unlock()
			return nil
		}, nil
	})
	return err
}

type answer struct {
	src   Source
	cands []Candidate
	err   error
}

// Menu asks every source of trigger at once, each under Config.Timeout, and
// composes their answers. It does not fail for a source: that source's group is
// present, empty and Failed. It fails only for an unknown trigger or a ctx that
// is already done.
func (r *Registry) Menu(ctx context.Context, trigger rune, q Query) (Menu, error) {
	if _, ok := order[trigger]; !ok {
		return Menu{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return Menu{}, err
	}
	r.mu.Lock()
	var srcs []Source
	for _, e := range r.sources {
		if e.Trigger() == trigger {
			srcs = append(srcs, e.Source)
		}
	}
	r.mu.Unlock()

	answers := make([]answer, len(srcs))
	var wg sync.WaitGroup
	for i, s := range srcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i] = r.ask(ctx, s, q)
		}()
	}
	wg.Wait()

	limit := r.cfg.MaxRows
	if q.Limit > 0 && q.Limit < limit {
		limit = q.Limit
	}
	groups := map[string]*Group{}
	var names []string
	get := func(name string) *Group {
		g, ok := groups[name]
		if !ok {
			g = &Group{Name: name}
			groups[name] = g
			names = append(names, name)
		}
		return g
	}
	for _, a := range answers {
		if a.err != nil {
			get(a.src.Group()).Failed = true
			continue
		}
		for _, c := range a.cands {
			if c.Group == "" {
				c.Group = a.src.Group()
			}
			g := get(c.Group)
			if len(g.Candidates) < limit {
				g.Candidates = append(g.Candidates, c)
			}
		}
	}
	for _, g := range groups {
		if g.Failed {
			g.Candidates = nil
		}
	}
	rank := func(name string) int {
		if i := slices.Index(order[trigger], name); i >= 0 {
			return i
		}
		return len(order[trigger])
	}
	slices.SortStableFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a, b))
	})
	m := Menu{Trigger: trigger, Query: q}
	for _, n := range names {
		if g := groups[n]; g.Failed || len(g.Candidates) > 0 {
			m.Groups = append(m.Groups, *g)
		}
	}
	return m, nil
}

// ask runs one source under the per-source deadline; a source that ignores its
// context is abandoned at the deadline, its late answer dropped.
func (r *Registry) ask(ctx context.Context, s Source, q Query) answer {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	done := make(chan answer, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- answer{src: s, err: errors.New("complete: source panicked")}
			}
		}()
		c, err := s.Candidates(ctx, q)
		done <- answer{src: s, cands: c, err: err}
	}()
	select {
	case a := <-done:
		return a
	case <-ctx.Done():
		return answer{src: s, err: ctx.Err()}
	}
}

// Rank is the shared ranking rule: it keeps the candidates whose key (key(c),
// usually the label or a path) contains text, case-insensitively, and orders
// them prefix matches first, then matches at a word or path boundary, then any
// other substring, each tier by key. An empty text keeps all, by key.
func Rank(cands []Candidate, text string, key func(Candidate) string) []Candidate {
	needle := strings.ToLower(text)
	type ranked struct {
		c    Candidate
		k    string
		tier int
	}
	var keep []ranked
	for _, c := range cands {
		k := strings.ToLower(key(c))
		if tier := matchTier(k, needle); tier >= 0 {
			keep = append(keep, ranked{c, k, tier})
		}
	}
	slices.SortStableFunc(keep, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(a.tier, b.tier), cmp.Compare(a.k, b.k))
	})
	out := make([]Candidate, len(keep))
	for i, r := range keep {
		out[i] = r.c
	}
	return out
}

func matchTier(k, needle string) int {
	switch {
	case needle == "" || strings.HasPrefix(k, needle):
		return 0
	case boundary(k, needle):
		return 1
	case strings.Contains(k, needle):
		return 2
	}
	return -1
}

// boundary reports whether needle starts right after a separator in k.
func boundary(k, needle string) bool {
	for i := 0; i < len(k); i++ {
		if strings.IndexByte("/._- :", k[i]) >= 0 && strings.HasPrefix(k[i+1:], needle) {
			return true
		}
	}
	return false
}
