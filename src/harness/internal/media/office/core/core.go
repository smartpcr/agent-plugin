// Package core is office.service (DH-D-MEDIA-1, C142): bounded, shared, cached
// document operations over an office.Engine. It admits a call against the
// reader, queue and source-byte bounds before the source is opened, streams the
// source into a scratch directory while hashing it, checks its signature and
// archive limits, joins an identical running job or answers from the cache, and
// checks the engine's output before it is kept. These bounds are harness code
// and hold whatever engine is installed (DH-ADR-LIBREOFFICEKIT-2).
package core

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// Config is office.service's configuration (document-browser-computer.md §6.2);
// a zero field is its default.
type Config struct {
	MaxConcurrent int           `json:"maxConcurrent,omitempty"`
	MaxQueued     int           `json:"maxQueued,omitempty"`
	MaxReaders    int           `json:"maxReaders,omitempty"`
	QueueWait     time.Duration `json:"queueWait,omitempty"`
	// Timeout bounds each engine run of a job; zero is the engine's default (60 s).
	Timeout              time.Duration `json:"timeout,omitempty"`
	MaxInputBytes        int64         `json:"maxInputBytes,omitempty"`
	MaxOutputBytes       int64         `json:"maxOutputBytes,omitempty"`
	MaxSourceBytes       int64         `json:"maxSourceBytes,omitempty"`
	MaxCachedEntries     int           `json:"maxCachedEntries,omitempty"`
	MaxCachedBytes       int64         `json:"maxCachedBytes,omitempty"`
	MaxSourceEntries     int           `json:"maxSourceEntries,omitempty"`
	MaxArchiveEntries    int           `json:"maxArchiveEntries,omitempty"`
	MaxUncompressedBytes int64         `json:"maxUncompressedBytes,omitempty"`
	// FontDirs are the directories the missing-font report reads installed fonts
	// from; nil is the platform's system and per-user font directories.
	FontDirs []string `json:"fontDirs,omitempty"`
}

// configJSON is Config without its methods, so its encoding is the fields'.
type configJSON Config

// MarshalJSON writes each duration as its text, "60s" (schema.Marshal).
func (c Config) MarshalJSON() ([]byte, error) { return schema.Marshal(configJSON(c)) }

// UnmarshalJSON reads each duration from its text, as a layer writes it
// (queueWait: 2m, timeout: 5s); a number there is refused.
func (c *Config) UnmarshalJSON(b []byte) error { return schema.Unmarshal(b, (*configJSON)(c)) }

const mib = 1 << 20

func (c Config) withDefaults() Config {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	def64 := func(v *int64, d int64) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.MaxConcurrent, 2)
	def(&c.MaxQueued, 8)
	def(&c.MaxReaders, 32)
	if c.QueueWait <= 0 {
		c.QueueWait = 120 * time.Second
	}
	def64(&c.MaxInputBytes, 50*mib)
	def64(&c.MaxOutputBytes, 100*mib)
	def64(&c.MaxSourceBytes, 100*mib)
	c.MaxSourceBytes = max(c.MaxSourceBytes, c.MaxInputBytes)
	def(&c.MaxCachedEntries, 8)
	def64(&c.MaxCachedBytes, 128*mib)
	def(&c.MaxSourceEntries, 64)
	def(&c.MaxArchiveEntries, 10_000)
	def64(&c.MaxUncompressedBytes, 250*mib)
	if c.FontDirs == nil {
		c.FontDirs = defaultFontDirs()
	}
	return c
}

// Options are what a Service is built over.
type Options struct {
	Config Config
	// Engine is the LibreOffice engine; nil answers office/unavailable for every
	// operation that needs one.
	Engine office.Engine
	// Engines, when set, is read at each call instead of Engine: the engine
	// currently bound (nil when none is), so an engine loaded after the service,
	// or replaced or unloaded while it runs, is what the next call sees. A call
	// keeps the engine it started with until it is answered.
	Engines func() office.Engine
	// Dir is the process's run directory: job scratch directories and the cache
	// live under it.
	Dir string
	// Log receives the reasons a missing-font report is incomplete; nil discards.
	Log *slog.Logger
	// Rasterizer makes page images (office/raster); nil answers office/unavailable
	// for Images.
	Rasterizer office.Rasterizer
}

// Service is the office.Service.
type Service struct {
	cfg     Config
	eng     office.Engine
	engines func() office.Engine
	rast    office.Rasterizer
	dir     string
	ctx     context.Context // the service's fiber; every job derives from it
	stop    context.CancelCauseFunc
	runs    chan struct{} // MaxConcurrent run tokens
	// wg counts admitted callers and running jobs; Close waits for both.
	wg    sync.WaitGroup
	fonts *fonts
	log   *slog.Logger
	seq   atomic.Uint64 // names each kept file uniquely

	mu     sync.Mutex
	gen    string
	jobs   map[string]*job
	lru    *list.List // of *entry, most recent first
	cached map[string]*list.Element
	bytes  int64
	index  map[indexKey]string // (source key, version) -> digest
	order  []indexKey
	// Admission: callers between admission and answer, jobs waiting for a run
	// token, and the declared bytes of the admitted callers' sources.
	readers, queued int
	sourceBytes     int64
	closed          bool
}

var _ office.Service = (*Service)(nil)

type indexKey struct {
	key string
	v   fs.Version
}

// New returns a Service over o.
func New(o Options) (*Service, error) {
	if o.Dir == "" || !filepath.IsAbs(o.Dir) {
		return nil, fmt.Errorf("office.service: run directory %q is not absolute", o.Dir)
	}
	if err := os.MkdirAll(filepath.Join(o.Dir, "cache"), 0o700); err != nil {
		return nil, fmt.Errorf("office.service: %w", err)
	}
	cfg := o.Config.withDefaults()
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	ctx, stop := context.WithCancelCause(context.Background())
	return &Service{cfg: cfg, eng: o.Engine, engines: o.Engines, rast: o.Rasterizer, dir: o.Dir, ctx: ctx, stop: stop,
		runs: make(chan struct{}, cfg.MaxConcurrent), jobs: map[string]*job{},
		lru: list.New(), cached: map[string]*list.Element{}, index: map[indexKey]string{},
		fonts: &fonts{dirs: cfg.FontDirs}, log: log}, nil
}

// Close refuses new calls, cancels every admitted call and job, waits for them
// and drops the cache; a result still held is removed when it is released.
func (s *Service) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop(errors.New("office.service is closing"))
	s.wg.Wait()
	s.mu.Lock()
	s.purge()
	s.mu.Unlock()
	return nil
}

// Status is the engine's status; missing when no engine is loaded.
func (s *Service) Status() office.Status {
	return statusOf(s.engine())
}

// Current is the engine's status, probed first when the last probe is older
// than the engine's reprobe interval (or none ran), as `dsh status` shows it.
func (s *Service) Current(ctx context.Context) office.Status {
	return current(ctx, s.engine())
}

func statusOf(eng office.Engine) office.Status {
	if eng == nil {
		return office.Status{State: office.StateMissing, Reason: "is not configured: no office.libreoffice component is loaded"}
	}
	return eng.Status()
}

// engine is the engine bound now: Engines' answer when it is set, else Engine.
func (s *Service) engine() office.Engine {
	if s.engines != nil {
		return s.engines()
	}
	return s.eng
}

// PDF renders src to PDF; a PDF source is returned as checked, with no engine.
func (s *Service) PDF(ctx context.Context, src office.Source) (office.Result, error) {
	return s.do(ctx, "render", src, office.Target{Format: office.FormatPDF})
}

// Convert converts src to t.
func (s *Service) Convert(ctx context.Context, src office.Source, t office.Target) (office.Result, error) {
	return s.do(ctx, "convert", src, t)
}

// Recalculate refreshes every formula of the workbook src and saves it as f.
func (s *Service) Recalculate(ctx context.Context, src office.Source, f office.Format) (office.Result, error) {
	return s.do(ctx, "recalculate", src, office.Target{Format: f})
}

// Range renders the worksheet range r of the xlsx workbook src to one image
// (DH-D-MEDIA-7). The sheet and cells are checked against a bounded copy of the
// source before the engine is probed or started; the engine prints a scratch
// copy fit to one page to PDF, that page is rasterised under the DH-D-MEDIA-3
// limits, which are checked before any image is allocated, and its blank paper
// is trimmed so the image is the range. A print of more than one page is
// refused as office/range. The caller's source is only read.
func (s *Service) Range(ctx context.Context, src office.Source, r office.Range, dpi int, dir string, lim office.ImageLimits) ([]office.Image, office.Result, error) {
	name := filepath.Base(src.Key)
	if src.Ext != office.FormatXLSX {
		return nil, nil, herr.Newf(office.ReasonUnsupportedFormat, "cannot render a range of %q: a range image is made from an xlsx workbook", name)
	}
	if _, _, _, _, err := r.Bounds(); err != nil {
		return nil, nil, err
	}
	if s.rast == nil {
		return nil, nil, office.Unavailable("range", name, office.Status{Reason: "is not configured to make page images: no office.Rasterizer is loaded"})
	}
	if err := s.checkRange(ctx, src, r); err != nil {
		return nil, nil, err
	}
	res, err := s.do(ctx, "range", src, office.Target{Format: office.FormatPDF, Range: r})
	if err != nil {
		return nil, nil, err
	}
	if n := res.Pages(); n != 1 {
		res.Release()
		return nil, nil, herr.Newf(office.ReasonRange, "cannot render %s of %q: it printed on %d pages, not one", r, name, n)
	}
	//lint:ignore typeassert do answers only *result values
	pdf := res.(*result).e.path
	imgs, err := s.rasterize(ctx, name, pdf, []int{1}, dpi, dir, lim)
	if err == nil && len(imgs) != 1 {
		err = herr.Newf(office.ReasonInvalidOutput, "cannot render %s of %q: rasterising its page gave %d images", r, name, len(imgs))
	}
	if err == nil {
		err = trimPage(ctx, &imgs[0])
	}
	if err != nil {
		res.Release()
		return nil, nil, err
	}
	return imgs, res, nil
}

// checkRange checks r against a bounded copy of src, so a missing sheet or a
// range outside it fails before the engine is probed or started.
func (s *Service) checkRange(ctx context.Context, src office.Source, r office.Range) error {
	name := filepath.Base(src.Key)
	if src.Open == nil {
		return herr.Newf(office.ReasonInvalidRequest, "cannot render a range of %q: the source cannot be opened", name)
	}
	if src.Size > s.cfg.MaxInputBytes {
		return herr.Newf(office.ReasonInputTooLarge, "cannot render a range of %q: %d bytes is over the %d-byte input limit", name, src.Size, s.cfg.MaxInputBytes)
	}
	if err := s.admit("range", name, src.Size); err != nil {
		return err
	}
	defer s.leave(src.Size)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(s.ctx, func() { cancel(context.Cause(s.ctx)) })()
	scratch, err := os.MkdirTemp(s.dir, "check-")
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "preparing a scratch directory")
	}
	defer os.RemoveAll(scratch)
	rc, ver, err := src.Open(ctx)
	if err != nil {
		return err
	}
	if !src.Version.IsZero() && !ver.Same(src.Version) {
		rc.Close()
		return herr.Newf(office.ReasonSourceChanged, "cannot render a range of %q: it changed after it was resolved", name)
	}
	in := filepath.Join(scratch, "source.xlsx")
	_, err = s.copyIn(rc, in, "range", name)
	rc.Close()
	if err != nil {
		return err
	}
	_, _, err = office.CheckRange(in, r)
	return err
}

// Images renders src to PDF (a PDF source as is, with no engine) and
// rasterises pages of it into a fresh directory under dir. The rasterising
// holds a run token, like a job, and Close cancels and waits for it.
func (s *Service) Images(ctx context.Context, src office.Source, pages []int, dpi int, dir string, lim office.ImageLimits) ([]office.Image, office.Result, error) {
	name := filepath.Base(src.Key)
	if s.rast == nil {
		return nil, nil, office.Unavailable("render", name, office.Status{Reason: "is not configured to make page images: no office.Rasterizer is loaded"})
	}
	r, err := s.PDF(ctx, src)
	if err != nil {
		return nil, nil, err
	}
	//lint:ignore typeassert do answers only *result values
	pdf := r.(*result).e.path
	imgs, err := s.rasterize(ctx, name, pdf, pages, dpi, dir, lim)
	if err != nil {
		r.Release()
		return nil, nil, err
	}
	return imgs, r, nil
}

func (s *Service) rasterize(ctx context.Context, name, pdf string, pages []int, dpi int, dir string, lim office.ImageLimits) ([]office.Image, error) {
	if err := s.admit("render", name, 0); err != nil {
		return nil, err
	}
	defer s.leave(0)
	// Waiting for a run token is a queued job: MaxQueued bounds it as well.
	s.mu.Lock()
	if s.queued >= s.cfg.MaxQueued {
		n := s.queued
		s.mu.Unlock()
		return nil, herr.Newf(office.ReasonBusy, "cannot render %q: %d office jobs are already queued; try again later", name, n)
	}
	s.queued++
	s.mu.Unlock()
	dequeue := sync.OnceFunc(func() { s.mu.Lock(); s.queued--; s.mu.Unlock() })
	defer dequeue()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(s.ctx, func() { cancel(context.Cause(s.ctx)) })()
	timer := time.NewTimer(s.cfg.QueueWait)
	defer timer.Stop()
	select {
	case s.runs <- struct{}{}:
	case <-timer.C:
		return nil, herr.Newf(office.ReasonBusy, "cannot render %q: no office slot came free within %v; try again later", name, s.cfg.QueueWait)
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	dequeue()
	defer func() { <-s.runs }()
	return s.rast.Images(ctx, pdf, dir, pages, dpi, lim)
}

// do is one call: authorise was the caller's; admit, read and identify, share,
// run, check and keep (document-browser-computer.md §6.1).
func (s *Service) do(ctx context.Context, op string, src office.Source, t office.Target) (office.Result, error) {
	name := filepath.Base(src.Key)
	if office.FamilyOf(src.Ext) == office.FamilyNone && src.Ext != office.FormatPDF {
		return nil, herr.Newf(office.ReasonUnsupportedFormat, "cannot %s %q: %q is not an office document format", op, name, src.Ext)
	}
	if src.Open == nil {
		return nil, herr.Newf(office.ReasonInvalidRequest, "cannot %s %q: the source cannot be opened", op, name)
	}
	noEngine := op == "render" && src.Ext == office.FormatPDF
	eng := s.engine()
	if !noEngine && eng == nil {
		return nil, office.Unavailable(op, name, statusOf(nil))
	}
	if src.Size > s.cfg.MaxInputBytes {
		return nil, herr.Newf(office.ReasonInputTooLarge, "cannot %s %q: %d bytes is over the %d-byte input limit", op, name, src.Size, s.cfg.MaxInputBytes)
	}
	if err := s.admit(op, name, src.Size); err != nil {
		return nil, err
	}
	defer s.leave(src.Size)
	// Close cancels a call still probing the engine or preparing its source as
	// well as its job, and waits for it: the freshness probe runs only after
	// admission, under this context.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(s.ctx, func() { cancel(context.Cause(s.ctx)) })()
	st := current(ctx, eng)
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	if !noEngine && !st.Available() {
		return nil, office.Unavailable(op, name, st)
	}

	gen := s.generation(st)
	work := fmt.Sprintf("%s|%s|%s|%s|%s|%q", gen, src.Ext, op, t.Format, t.Sheet, t.Range.String())
	rc, ver, err := src.Open(ctx)
	if err != nil {
		return nil, err
	}
	if !src.Version.IsZero() && !ver.Same(src.Version) {
		rc.Close()
		return nil, herr.Newf(office.ReasonSourceChanged, "cannot %s %q: it changed after it was resolved", op, name)
	}
	// A known version of known content answers from the cache without a read;
	// the source was still opened, so the caller's access was proven.
	if d, ok := s.known(src.Key, ver); ok {
		if r := s.hit(work + "|" + d); r != nil {
			rc.Close()
			return r, nil
		}
	}
	scratch, err := os.MkdirTemp(s.dir, "job-")
	if err != nil {
		rc.Close()
		return nil, herr.Wrap(office.ReasonFailed, err, "preparing a scratch directory")
	}
	in := filepath.Join(scratch, "source."+string(src.Ext))
	digest, err := s.copyIn(rc, in, op, name)
	rc.Close()
	if err == nil {
		err = s.checkInput(in, src.Ext, op, name)
	}
	if err != nil {
		os.RemoveAll(scratch)
		return nil, err
	}
	if !ver.IsZero() {
		s.remember(src.Key, ver, digest)
	}
	key := work + "|" + digest

	s.mu.Lock()
	if r := s.hitLocked(key); r != nil {
		s.mu.Unlock()
		os.RemoveAll(scratch)
		return r, nil
	}
	if err := s.ctx.Err(); err != nil {
		s.mu.Unlock()
		os.RemoveAll(scratch)
		return nil, context.Cause(s.ctx)
	}
	// An abandoned job is no longer registered, so it is never joined.
	j, joined := s.jobs[key]
	if joined {
		j.readers++
		s.mu.Unlock()
		os.RemoveAll(scratch)
	} else {
		// admit checked the queue before the source was read; concurrent
		// callers with distinct content may have passed it together, so the
		// bound is enforced again where a new job is counted.
		if s.queued >= s.cfg.MaxQueued {
			queued := s.queued
			s.mu.Unlock()
			os.RemoveAll(scratch)
			return nil, herr.Newf(office.ReasonBusy, "cannot %s %q: %d office jobs are already queued; try again later", op, name, queued)
		}
		run := eng
		if noEngine {
			run = nil
		}
		j = s.start(key, op, name, scratch, in, src.Ext, t, run)
		s.mu.Unlock()
	}
	return s.wait(ctx, j)
}

// admit refuses a call the reader, queue or source-byte bounds cannot take,
// before its source is opened.
func (s *Service) admit(op, name string, size int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return herr.Newf(office.ReasonFailed, "cannot %s %q: the office service is shut down", op, name)
	case s.readers >= s.cfg.MaxReaders:
		return herr.Newf(office.ReasonBusy, "cannot %s %q: %d office calls are already waiting; try again later", op, name, s.readers)
	case s.queued >= s.cfg.MaxQueued:
		return herr.Newf(office.ReasonBusy, "cannot %s %q: %d office jobs are already queued; try again later", op, name, s.queued)
	case s.sourceBytes+size > s.cfg.MaxSourceBytes:
		return herr.Newf(office.ReasonBusy, "cannot %s %q: the office service is holding %d source bytes; try again later", op, name, s.sourceBytes)
	}
	s.readers++
	s.sourceBytes += size
	s.wg.Add(1)
	return nil
}

func (s *Service) leave(size int64) {
	s.mu.Lock()
	s.readers--
	s.sourceBytes -= size
	s.mu.Unlock()
	s.wg.Done()
}

// current is the engine's status, probed again when the engine's last probe is
// older than its reprobe interval, so a cache hit sees an upgrade or removal.
func current(ctx context.Context, eng office.Engine) office.Status {
	if eng == nil {
		return statusOf(nil)
	}
	return eng.Current(ctx)
}

// generation names the engine a result is made by; a change drops the cache
// (DH-LIB-LIBREOFFICEKIT-R12).
func (s *Service) generation(st office.Status) string {
	g := fmt.Sprintf("%s|%s|%s|%d", st.Engine.Provider, st.Engine.Path, st.Engine.Version, st.Generation)
	s.mu.Lock()
	if g != s.gen {
		s.purge()
		s.gen = g
	}
	s.mu.Unlock()
	return g
}

func (s *Service) known(key string, v fs.Version) (string, bool) {
	if v.IsZero() {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.index[indexKey{key, v}]
	return d, ok
}

func (s *Service) remember(key string, v fs.Version, digest string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := indexKey{key, v}
	if _, ok := s.index[k]; ok {
		return
	}
	s.index[k] = digest
	s.order = append(s.order, k)
	for len(s.order) > s.cfg.MaxSourceEntries {
		delete(s.index, s.order[0])
		s.order = s.order[1:]
	}
}

// copyIn streams the source to in, hashing it, and refuses more than
// MaxInputBytes whatever size the caller declared.
func (s *Service) copyIn(r io.Reader, in, op, name string) (string, error) {
	f, err := os.OpenFile(in, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", herr.Wrap(office.ReasonFailed, err, "preparing the scratch copy")
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, s.cfg.MaxInputBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return "", herr.Wrap(office.ReasonFailed, err, "reading the source")
	case n > s.cfg.MaxInputBytes:
		return "", herr.Newf(office.ReasonInputTooLarge, "cannot %s %q: it is over the %d-byte input limit", op, name, s.cfg.MaxInputBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
