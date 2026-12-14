package core

import (
	"archive/zip"
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/raster"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// job is one engine run that every caller with the same work and content joins.
// Its context derives from the service's and is cancelled when its last reader
// leaves.
type job struct {
	key      string
	ctx      context.Context
	cancel   context.CancelCauseFunc
	readers  int // callers waiting; under Service.mu
	done     chan struct{}
	finished bool // under Service.mu
	entry    *entry
	err      error
}

// start registers and launches the job for key; s.mu is held. eng runs it; nil
// passes the source through as is (a PDF rendered to PDF).
func (s *Service) start(key, op, name, scratch, in string, ext office.Format, t office.Target, eng office.Engine) *job {
	ctx, cancel := context.WithCancelCause(s.ctx)
	j := &job{key: key, ctx: ctx, cancel: cancel, readers: 1, done: make(chan struct{})}
	s.jobs[key] = j
	s.queued++
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		e, err := s.execute(j.ctx, key, op, name, in, ext, t, eng)
		// The scratch directory is gone before any reader is answered.
		os.RemoveAll(scratch)
		s.mu.Lock()
		s.unregister(j)
		j.finished, j.err = true, err
		if err == nil {
			e.refs = j.readers
			j.entry = e
			s.put(e)
		}
		close(j.done)
		s.mu.Unlock()
		cancel(nil)
	}()
	return j
}

// unregister removes j from the running jobs unless a newer job holds its key;
// s.mu is held.
func (s *Service) unregister(j *job) {
	if s.jobs[j.key] == j {
		delete(s.jobs, j.key)
	}
}

// wait answers one reader of j. A reader that leaves early takes its share
// back; the last one to leave unregisters the job, so no new caller joins it,
// and cancels it.
func (s *Service) wait(ctx context.Context, j *job) (office.Result, error) {
	select {
	case <-j.done:
	case <-ctx.Done():
		s.mu.Lock()
		if !j.finished {
			j.readers--
			last := j.readers == 0
			if last {
				s.unregister(j)
			}
			s.mu.Unlock()
			if last {
				j.cancel(context.Cause(ctx))
			}
			return nil, context.Cause(ctx)
		}
		s.mu.Unlock()
		if j.entry != nil {
			s.release(j.entry)
		}
		return nil, context.Cause(ctx)
	}
	if j.err != nil {
		return nil, j.err
	}
	return &result{s: s, e: j.entry}, nil
}

// execute waits up to QueueWait for a run token, runs the operation and keeps
// its checked output.
func (s *Service) execute(ctx context.Context, key, op, name, in string, ext office.Format, t office.Target, eng office.Engine) (*entry, error) {
	timer := time.NewTimer(s.cfg.QueueWait)
	defer timer.Stop()
	var err error
	select {
	case s.runs <- struct{}{}:
	case <-timer.C:
		err = herr.Newf(office.ReasonBusy, "cannot %s %q: no office slot came free within %v; try again later", op, name, s.cfg.QueueWait)
	case <-ctx.Done():
		err = context.Cause(ctx)
	}
	s.mu.Lock()
	s.queued--
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	defer func() { <-s.runs }()

	out := filepath.Join(filepath.Dir(in), "result."+string(t.Format))
	if s.cfg.Timeout > 0 {
		ctx = office.WithRunTimeout(ctx, s.cfg.Timeout)
	}
	switch {
	case eng == nil:
		err = copyFile(in, out)
	case op == "render":
		err = eng.ToPDF(ctx, in, out)
	case op == "convert":
		err = eng.Convert(ctx, in, out, t.Format, t.Sheet)
	case op == "range":
		err = eng.RenderRange(ctx, in, out, t.Range)
	default:
		err = eng.Recalculate(ctx, in, out, t.Format)
	}
	if err != nil {
		return nil, err
	}
	e, err := s.keep(out, key, op, name, t.Format)
	if err != nil {
		return nil, err
	}
	if eng != nil {
		e.engine = eng.Info()
	}
	requested, rerr := requestedFonts(in, ext)
	missing, ferr := s.fonts.missing(requested)
	e.missing = missing
	if err := errors.Join(rerr, ferr); err != nil {
		// The report is still given; it says it is partial and the log says why.
		e.fontsIncomplete = true
		s.log.Warn("office: the missing-font report is incomplete", "document", name, "error", err)
	}
	return e, nil
}

// keep checks the output (one regular file, within MaxOutputBytes, with the
// format's signature) and moves it into the cache directory.
func (s *Service) keep(out, key, op, name string, f office.Format) (*entry, error) {
	fi, err := os.Lstat(out)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, herr.Newf(office.ReasonInvalidOutput, "cannot %s %q: the engine wrote no %s file", op, name, f)
	}
	if fi.Size() > s.cfg.MaxOutputBytes {
		return nil, herr.Newf(office.ReasonOutputTooLarge, "cannot %s %q: the %s is over the %d-byte output limit", op, name, f, s.cfg.MaxOutputBytes)
	}
	if !signed(out, f) {
		return nil, herr.Newf(office.ReasonInvalidOutput, "cannot %s %q: the engine's output is not a %s file", op, name, f)
	}
	e := &entry{key: key, size: fi.Size()}
	if f == office.FormatPDF {
		n, err := pages(out)
		if err != nil {
			// A PDF source passes through as is: then the document is at fault.
			reason := office.ReasonInvalidOutput
			if strings.EqualFold(filepath.Ext(name), ".pdf") {
				reason = office.ReasonInvalidDocument
			}
			return nil, herr.Newf(reason, "cannot %s %q: the page tree of the PDF cannot be read: %v", op, name, err)
		}
		e.pages = n
	}
	sum := sha256.Sum256([]byte(key))
	// Each kept file has its own name: an evicted entry still held must not share
	// its file with a later entry for the same key.
	e.path = filepath.Join(s.dir, "cache", fmt.Sprintf("%s-%d.%s", hex.EncodeToString(sum[:8]), s.seq.Add(1), f))
	if err := os.Rename(out, e.path); err != nil {
		return nil, herr.Wrap(office.ReasonFailed, err, "keeping the office output")
	}
	return e, nil
}

// checkInput checks the scratch copy before any engine sees it: the format's
// signature and, for a ZIP-based format, the entry count and the declared
// uncompressed size (DH-LIB-LIBREOFFICEKIT-R7).
func (s *Service) checkInput(in string, f office.Format, op, name string) error {
	if !signed(in, f) {
		return herr.Newf(office.ReasonInvalidDocument, "cannot %s %q: it is not a %s document", op, name, f)
	}
	if !bytes.Equal(signatures[f], zipSignature) {
		return nil
	}
	zr, err := zip.OpenReader(in)
	if err != nil {
		return herr.Newf(office.ReasonInvalidDocument, "cannot %s %q: it is not a readable %s archive", op, name, f)
	}
	defer zr.Close()
	if len(zr.File) > s.cfg.MaxArchiveEntries {
		return herr.Newf(office.ReasonInputTooLarge, "cannot %s %q: %d archive entries is over the limit of %d", op, name, len(zr.File), s.cfg.MaxArchiveEntries)
	}
	var total uint64
	for _, zf := range zr.File {
		total += zf.UncompressedSize64
		if zf.UncompressedSize64 > uint64(s.cfg.MaxUncompressedBytes) || total > uint64(s.cfg.MaxUncompressedBytes) {
			return herr.Newf(office.ReasonInputTooLarge, "cannot %s %q: it declares more than %d uncompressed bytes", op, name, s.cfg.MaxUncompressedBytes)
		}
	}
	return nil
}

var zipSignature = []byte("PK\x03\x04")

// signatures are the leading bytes of each format; CSV has none.
var signatures = map[office.Format][]byte{
	office.FormatDOCX: zipSignature, office.FormatXLSX: zipSignature, office.FormatPPTX: zipSignature,
	office.FormatODT: zipSignature, office.FormatODS: zipSignature, office.FormatODP: zipSignature,
	office.FormatDOC: []byte("\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1"), office.FormatXLS: []byte("\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1"),
	office.FormatPPT: []byte("\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1"),
	office.FormatRTF: []byte(`{\rtf`),
	office.FormatPDF: []byte("%PDF-"),
	office.FormatPNG: []byte("\x89PNG\r\n\x1a\n"),
}

func signed(path string, f office.Format) bool {
	sig, ok := signatures[f]
	if !ok {
		return true
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, len(sig))
	if _, err := io.ReadFull(file, head); err != nil {
		return false
	}
	return bytes.Equal(head, sig)
}

// pages counts the pages of a PDF's page tree; the file is within
// MaxOutputBytes.
func pages(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	sizes, err := raster.PageSizes(b)
	return len(sizes), err
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// entry is one kept output. refs counts the Results handed out and not yet
// released; an entry the cache dropped is removed at its last release.
type entry struct {
	key    string
	path   string
	size   int64
	pages  int
	engine office.EngineInfo
	// missing are the font families the source requests that no installed font
	// supplies; empty for a format that names none.
	missing []string
	// fontsIncomplete says missing was made from a partial read of the document
	// or of the installed fonts.
	fontsIncomplete bool
	refs            int  // under Service.mu
	cached          bool // under Service.mu
}

func (s *Service) hit(key string) office.Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hitLocked(key)
}

func (s *Service) hitLocked(key string) office.Result {
	el, ok := s.cached[key]
	if !ok {
		return nil
	}
	s.lru.MoveToFront(el)
	//lint:ignore typeassert s.lru holds only *entry values; put is its only writer
	e := el.Value.(*entry)
	e.refs++
	return &result{s: s, e: e}
}

// put caches e, replacing an entry for the same key, and drops the least
// recently used entries over the bounds.
func (s *Service) put(e *entry) {
	if old, ok := s.cached[e.key]; ok {
		s.evict(old)
	}
	e.cached = true
	s.cached[e.key] = s.lru.PushFront(e)
	s.bytes += e.size
	for s.lru.Len() > s.cfg.MaxCachedEntries || s.bytes > s.cfg.MaxCachedBytes {
		s.evict(s.lru.Back())
	}
}

func (s *Service) evict(el *list.Element) {
	//lint:ignore typeassert s.lru holds only *entry values; put is its only writer
	e := s.lru.Remove(el).(*entry)
	delete(s.cached, e.key)
	s.bytes -= e.size
	e.cached = false
	if e.refs == 0 {
		os.Remove(e.path)
	}
}

// purge drops every cached entry; s.mu is held.
func (s *Service) purge() {
	for s.lru.Len() > 0 {
		s.evict(s.lru.Back())
	}
}

func (s *Service) release(e *entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.refs--
	if e.refs == 0 && !e.cached {
		os.Remove(e.path)
	}
}

// result is a reader's hold on an entry.
type result struct {
	s    *Service
	e    *entry
	once sync.Once
}

func (r *result) Open() (io.ReadCloser, error) { return os.Open(r.e.path) }
func (r *result) Size() int64                  { return r.e.size }
func (r *result) Pages() int                   { return r.e.pages }
func (r *result) Engine() office.EngineInfo    { return r.e.engine }
func (r *result) Release()                     { r.once.Do(func() { r.s.release(r.e) }) }

// MissingFonts is the report of DH-ADR-LIBREOFFICEKIT-2: families the source's
// OOXML or ODF parts name that no font in Config.FontDirs supplies.
func (r *result) MissingFonts() []string { return slices.Clone(r.e.missing) }

// FontsIncomplete says MissingFonts may leave families out.
func (r *result) FontsIncomplete() bool { return r.e.fontsIncomplete }
