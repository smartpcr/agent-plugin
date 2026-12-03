package fileref

import (
	"context"
	"errors"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// Provider is the file-reference index of one workspace root, kept current
// from fs.Observed (DH-ADR-CONTEXT-9). An observation under the root that
// deletes or moves a path, writes an ignore file, sees an indexed path absent
// or an unindexed one present marks the index stale; the next Index call
// rebuilds it. A read or an edit of an indexed file changes nothing.
//
// Changes made outside the seam (a shell tool's git checkout or npm install,
// an edit in the user's editor) are never observed, so an index also goes
// stale once it is older than its maximum age (DefaultMaxAge unless
// WithMaxAge says otherwise); the next Index call then rebuilds it.
type Provider struct {
	seam   fs.FS
	root   string
	cfg    Config
	maxAge time.Duration
	now    func() time.Time

	mu    sync.Mutex
	ix    *Index
	stale bool
	// built is when the current index's walk started.
	built time.Time
	// gen counts the changes observed, so a build that raced one is not kept
	// as current.
	gen uint64
}

// DefaultMaxAge bounds how long an index is reused without a rebuild, so a
// change made outside the seam appears within it.
const DefaultMaxAge = 30 * time.Second

// Option adjusts a Provider.
type Option func(*Provider)

// WithMaxAge sets the age after which an index is rebuilt on its next use; a
// zero or negative age rebuilds on every use.
func WithMaxAge(d time.Duration) Option { return func(p *Provider) { p.maxAge = d } }

// WithClock sets the clock the index age is measured by.
func WithClock(now func() time.Time) Option {
	return func(p *Provider) {
		if now != nil {
			p.now = now
		}
	}
}

// NewProvider is the provider of the workspace root through seam; root is
// absolute.
func NewProvider(seam fs.FS, root string, cfg Config, opts ...Option) (*Provider, error) {
	if seam == nil || !filepath.IsAbs(root) {
		return nil, errors.New("fileref: the provider needs the filesystem seam and an absolute root")
	}
	p := &Provider{seam: seam, root: filepath.Clean(root), cfg: cfg, maxAge: DefaultMaxAge, now: time.Now}
	for _, o := range opts {
		o(p)
	}
	return p, nil
}

// Mount follows fs.Observed in ctx for as long as ctx's fiber lives.
func (p *Provider) Mount(ctx *cordis.Context) error {
	_, err := fs.Observed.On(ctx, func(_ *cordis.Context, o fs.Observation) error {
		p.Observe(o)
		return nil
	})
	return err
}

// Index is the current index, built on first use and rebuilt after a change
// was observed or once it is older than the maximum age. The walk runs
// outside the provider's lock.
func (p *Provider) Index(ctx context.Context) (*Index, error) {
	p.mu.Lock()
	if p.ix != nil && !p.stale && p.now().Sub(p.built) < p.maxAge {
		ix := p.ix
		p.mu.Unlock()
		return ix, nil
	}
	gen := p.gen
	p.mu.Unlock()
	started := p.now()
	ix, err := Build(ctx, p.seam, p.root, p.cfg)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.gen == gen {
		p.ix, p.stale, p.built = ix, false, started
	}
	p.mu.Unlock()
	return ix, nil
}

// Observe applies one observation of the seam.
func (p *Provider) Observe(o fs.Observation) {
	rel, ok := p.relative(o.Target.Display)
	if !ok {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ix != nil && !p.stale && !p.changes(o, rel) {
		return
	}
	p.stale = true
	p.gen++
}

// changes reports whether o, at the slash path rel, changes what the current
// index lists.
func (p *Provider) changes(o fs.Observation, rel string) bool {
	switch o.Op {
	case fs.OpDelete, fs.OpMoveSource, fs.OpMoveDestination:
		return true
	}
	if o.Op != fs.OpRead && slices.Contains(p.cfg.IgnoreFiles, path.Base(rel)) {
		return true
	}
	return p.ix.has(rel) != o.Present
}

// relative is the slash path of abs under the root; ok is false outside it.
func (p *Provider) relative(abs string) (string, bool) {
	if abs == "" {
		return "", false
	}
	rel, err := filepath.Rel(p.root, filepath.Clean(abs))
	if err != nil || rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
