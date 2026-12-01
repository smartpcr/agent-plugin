// Package retention is the home's collector (DH-D-STORAGE-9, storage.md
// §6.1): it bounds disk use by removing what nothing references any more and
// what has expired, and never what a live session still needs.
//
// One Run, in order: walk the blob objects and, per batch under the exclusive
// gc.lock, delete those older than the grace period that no reference source
// names, with the attachment name links to them; delete spill files past
// SpillMaxAge, or unreferenced past the grace period, and empty spill
// directories past it; delete staging files past it; then run the steps other
// areas registered. A reference source answers for every reference kind it
// holds: the session store answers for blob_refs rows (spill files, objects
// tool results cite, the rows a fork copied from its parent, so a retired
// parent's objects live on in its forks) and for the attachments messages name;
// another area registers its own (task lists, drafts). The walk never follows a
// symbolic link and skips anything that is not a file the stores create. The
// caller runs Run under the duty lease, after the session store retired the
// expired sessions.
package retention

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
)

// Config is the retention configuration (storage.md §4, retention.Config).
type Config struct {
	// Interval is how often the duty runs; the carrier's timer reads it.
	Interval time.Duration
	// UnreferencedGrace is the least age of an unreferenced object, spill
	// file or staging file before it is removed; at least MinGrace.
	UnreferencedGrace time.Duration
	// SpillMaxAge removes a spill file this old even while referenced; 0
	// keeps a referenced file.
	SpillMaxAge time.Duration
	// Batch is the number of objects judged under one hold of gc.lock.
	Batch int
}

// MinGrace is the least grace period: an object is stored before the event
// that cites it, so a young unreferenced object is normal, not garbage.
const MinGrace = time.Hour

// DefaultConfig is the shipped configuration.
func DefaultConfig() Config {
	return Config{Interval: 6 * time.Hour, UnreferencedGrace: 24 * time.Hour, SpillMaxAge: 720 * time.Hour, Batch: 64}
}

// Validate refuses a grace below MinGrace, a negative age or interval and a
// batch below one.
func (c Config) Validate() error {
	switch {
	case c.UnreferencedGrace < MinGrace:
		return fmt.Errorf("retention: grace %s is below %s", c.UnreferencedGrace, MinGrace)
	case c.SpillMaxAge < 0 || c.Interval < 0:
		return errors.New("retention: a negative age or interval")
	case c.Batch < 1:
		return fmt.Errorf("retention: batch %d is below 1", c.Batch)
	}
	return nil
}

// Source answers whether anything it holds cites ref, "<kind>:<id>": an object
// as blob.Ref.String, a spill file as "spill:<dir>/<name>". An error stops the
// run and keeps the item.
type Source interface {
	Referenced(ctx context.Context, ref string) (bool, error)
}

// SourceFunc is a Source from a function.
type SourceFunc func(ctx context.Context, ref string) (bool, error)

// Referenced calls f.
func (f SourceFunc) Referenced(ctx context.Context, ref string) (bool, error) { return f(ctx, ref) }

// Step is a sweep another area registers; it runs after the collection.
type Step func(ctx context.Context) error

// Report counts what a run removed.
type Report struct {
	Objects, Spill, Dirs, Staging int
	Bytes                         int64
	// Steps names the registered steps that ran, in order.
	Steps []string
}

// Collector is the collector of one home.
type Collector struct {
	layout  home.Layout
	blobs   *blob.Store
	cfg     Config
	sources []Source
	steps   []named
	now     func() time.Time
}

type named struct {
	name string
	step Step
}

// Option configures a Collector.
type Option func(*Collector)

// WithClock is the collector's clock; ages are judged against it.
func WithClock(now func() time.Time) Option { return func(c *Collector) { c.now = now } }

// New is the collector of home l over its blob store, judging references by
// sources. With no source nothing counts as unreferenced: only spill files
// past SpillMaxAge and staging files go.
func New(l home.Layout, blobs *blob.Store, cfg Config, sources []Source, opts ...Option) (*Collector, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if blobs == nil {
		return nil, errors.New("retention: no blob store")
	}
	c := &Collector{layout: l, blobs: blobs, cfg: cfg, sources: sources, now: time.Now}
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

// Register adds a step that runs after the collection, in registration order.
func (c *Collector) Register(name string, step Step) error {
	if name == "" || step == nil {
		return errors.New("retention: a step needs a name and a function")
	}
	for _, n := range c.steps {
		if n.name == name {
			return fmt.Errorf("retention: step %q is registered twice", name)
		}
	}
	c.steps = append(c.steps, named{name, step})
	return nil
}

// Run is one collection. It stops at the first error, having removed only
// what it judged.
func (c *Collector) Run(ctx context.Context) (Report, error) {
	var r Report
	if len(c.sources) > 0 {
		if err := c.objects(ctx, &r); err != nil {
			return r, err
		}
	}
	if err := c.spill(ctx, &r); err != nil {
		return r, err
	}
	if err := c.staging(ctx, &r); err != nil {
		return r, err
	}
	for _, n := range c.steps {
		if err := n.step(ctx); err != nil {
			return r, fmt.Errorf("retention: step %q: %w", n.name, err)
		}
		r.Steps = append(r.Steps, n.name)
	}
	return r, nil
}

// referenced asks every source; the first that cites ref keeps it.
func (c *Collector) referenced(ctx context.Context, ref string) (bool, error) {
	if len(c.sources) == 0 {
		return true, nil
	}
	for _, s := range c.sources {
		ok, err := s.Referenced(ctx, ref)
		if err != nil || ok {
			return true, err
		}
	}
	return false, nil
}

// old reports whether info is a regular file (with dir, a real directory)
// whose modification time is at least age before now. A link is never old.
func (c *Collector) old(info fs.FileInfo, age time.Duration, dir bool) bool {
	m := info.Mode()
	if m&fs.ModeSymlink != 0 || (dir && !m.IsDir()) || (!dir && !m.IsRegular()) {
		return false
	}
	return !info.ModTime().After(c.now().Add(-age))
}

// entries lists dir without following links; a missing dir has none.
func entries(dir string) ([]fs.DirEntry, error) {
	es, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return es, err
}

// realDirs is the entries of dir that are directories, not links to one.
func realDirs(dir string) ([]string, error) {
	es, err := entries(dir)
	var out []string
	for _, e := range es {
		if e.Type().IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, err
}

// objects collects the blob objects, <blobs>/v1/<kind>/<2 hex>/<digest>.
func (c *Collector) objects(ctx context.Context, r *Report) error {
	var batch []blob.Ref
	for _, kind := range []blob.Kind{blob.KindImage, blob.KindFile, blob.KindData} {
		kdir := filepath.Join(c.blobs.Dir(), string(kind))
		prefixes, err := realDirs(kdir)
		if err != nil {
			return err
		}
		for _, p := range prefixes {
			if err := ctx.Err(); err != nil {
				return err
			}
			es, err := entries(filepath.Join(kdir, p))
			if err != nil {
				return err
			}
			for _, e := range es {
				ref := blob.Ref{Kind: kind, Digest: e.Name()}
				if !ref.Valid() || !strings.HasPrefix(e.Name(), p) {
					continue
				}
				info, err := e.Info()
				if err != nil || !c.old(info, c.cfg.UnreferencedGrace, false) {
					continue
				}
				if batch = append(batch, ref); len(batch) == c.cfg.Batch {
					if err := c.collect(ctx, batch, r); err != nil {
						return err
					}
					batch = batch[:0]
				}
			}
		}
	}
	return c.collect(ctx, batch, r)
}

// collect judges a batch again under the exclusive gc.lock, so no saver
// publishes or touches one of them in between, and removes the unreferenced.
func (c *Collector) collect(ctx context.Context, batch []blob.Ref, r *Report) error {
	if len(batch) == 0 {
		return nil
	}
	lock, err := c.blobs.LockCollection(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Unlock() }()
	for _, ref := range batch {
		path, ok := c.blobs.Path(ref)
		if !ok {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil || !c.old(info, c.cfg.UnreferencedGrace, false) {
			continue // touched since the walk, or gone
		}
		cited, err := c.referenced(ctx, ref.String())
		if err != nil {
			return err
		}
		if cited {
			continue
		}
		// The name links are hard links to the object: they go first, or
		// they would keep its bytes on disk.
		names := filepath.Join(c.blobs.Dir(), attachments.NamesDir, ref.Digest[:2], ref.Digest)
		if err := removeNames(names); err != nil {
			return err
		}
		if err := remove(path); err != nil {
			return err
		}
		r.Objects++
		r.Bytes += info.Size()
	}
	return nil
}

// removeNames removes an object's name links, the regular files directly in
// dir, and dir once empty. A link or anything else there stays.
func removeNames(dir string) error {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil
	}
	es, err := entries(dir)
	if err != nil {
		return err
	}
	for _, e := range es {
		if e.Type().IsRegular() {
			if err := remove(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	_ = os.Remove(dir) // fails, harmlessly, when something was left
	return nil
}

// remove deletes a file the stores made read-only (Windows refuses to delete
// a read-only file).
func remove(path string) error {
	_ = os.Chmod(path, 0o600)
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// spill collects <home>/spill/<dir>/<name>: past SpillMaxAge, or unreferenced
// past the grace period; then each directory left empty past the grace period.
func (c *Collector) spill(ctx context.Context, r *Report) error {
	root := c.layout.Spill()
	dirs, err := realDirs(root)
	if err != nil {
		return err
	}
	for _, d := range dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir := filepath.Join(root, d)
		es, err := entries(dir)
		if err != nil {
			return err
		}
		for _, e := range es {
			info, err := e.Info()
			if err != nil || !c.old(info, c.cfg.UnreferencedGrace, false) {
				continue
			}
			expired := c.cfg.SpillMaxAge > 0 && c.old(info, c.cfg.SpillMaxAge, false)
			if !expired {
				cited, err := c.referenced(ctx, "spill:"+d+"/"+e.Name())
				if err != nil {
					return err
				}
				if cited {
					continue
				}
			}
			if err := remove(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
			r.Spill++
			r.Bytes += info.Size()
		}
		if info, err := os.Lstat(dir); err == nil && c.old(info, c.cfg.UnreferencedGrace, true) {
			if left, err := entries(dir); err == nil && len(left) == 0 && os.Remove(dir) == nil {
				r.Dirs++
			}
		}
	}
	return nil
}

// staging removes the blob store's staging files past the grace period, saves
// that died before publishing; only names the store stages under.
func (c *Collector) staging(ctx context.Context, r *Report) error {
	dir := filepath.Join(c.layout.Blobs(), blob.TmpDir)
	es, err := entries(dir)
	if err != nil {
		return err
	}
	for _, e := range es {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !strings.HasPrefix(e.Name(), fsx.StagePrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || !c.old(info, c.cfg.UnreferencedGrace, false) {
			continue
		}
		if err := remove(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
		r.Staging++
		r.Bytes += info.Size()
	}
	return nil
}
