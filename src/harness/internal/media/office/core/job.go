package core

import (
	"archive/zip"
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// job is one engine run that every caller with the same work and content joins.
// Its context derives from the service's and is cancelled when its last reader
// leaves.
type job struct {
	ctx      context.Context
	cancel   context.CancelCauseFunc
	readers  int // callers waiting; under Service.mu
	done     chan struct{}
	finished bool // under Service.mu
	entry    *entry
	err      error
}

// start registers and launches the job for key; s.mu is held.
func (s *Service) start(key, op, name, scratch, in string, ext office.Format, t office.Target, noEngine bool) *job {
	ctx, cancel := context.WithCancelCause(s.ctx)
	j := &job{ctx: ctx, cancel: cancel, readers: 1, done: make(chan struct{})}
	s.jobs[key] = j
	s.queued++
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		e, err := s.execute(j.ctx, key, op, name, in, ext, t, noEngine)
		// The scratch directory is gone before any reader is answered.
		os.RemoveAll(scratch)
		s.mu.Lock()
		delete(s.jobs, key)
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

// wait answers one reader of j. A reader that leaves early takes its share
// back; the last one to leave cancels the job.
func (s *Service) wait(ctx context.Context, j *job) (office.Result, error) {
	select {
	case <-j.done:
	case <-ctx.Done():
		s.mu.Lock()
		if !j.finished {
			j.readers--
			last := j.readers == 0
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
func (s *Service) execute(ctx context.Context, key, op, name, in string, ext office.Format, t office.Target, noEngine bool) (*entry, error) {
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
	switch {
	case noEngine:
		err = copyFile(in, out)
	case op == "render":
		err = s.eng.ToPDF(ctx, in, out)
	case op == "convert":
		err = s.eng.Convert(ctx, in, out, t.Format, t.Sheet)
	default:
		err = s.eng.Recalculate(ctx, in, out, t.Format)
	}
	if err != nil {
		return nil, err
	}
	return s.keep(out, key, op, name, t.Format)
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
		e.pages = pages(out)
	}
	if s.eng != nil {
		e.engine = s.eng.Info()
	}
	sum := sha256.Sum256([]byte(key))
	e.path = filepath.Join(s.dir, "cache", hex.EncodeToString(sum[:16])+"."+string(f))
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

var pageObject = regexp.MustCompile(`/Type\s*/Page(?:[^s]|$)`)

// pages counts a PDF's page objects; the file is within MaxOutputBytes.
func pages(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return len(pageObject.FindAllIndex(b, -1))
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
	refs   int  // under Service.mu
	cached bool // under Service.mu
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

// put caches e and drops the least recently used entries over the bounds.
func (s *Service) put(e *entry) {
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

// MissingFonts is not reported yet: the font scan of DH-ADR-LIBREOFFICEKIT-2
// is a later step, so the list is empty.
func (r *result) MissingFonts() []string { return nil }
