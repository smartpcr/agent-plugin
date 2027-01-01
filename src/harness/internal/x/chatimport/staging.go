package chatimport

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	// StagingDir is the folder under the home that holds the uploaded export of a
	// form import while it runs.
	StagingDir = "chat-import-staging"
	// guardSuffix names the guard file beside the folder; it is never removed.
	guardSuffix = ".lock"

	guardWait   = 10 * time.Second
	removeWait  = 5 * time.Second
	removePause = 20 * time.Millisecond
)

var errGuardHeld = errors.New("another process is using the staging folder")

// staging keeps the uploaded exports (P-284 (3)). Each file has a random name and
// is locked from its creation until just before its removal, so a lock that is
// free marks the file of an import that is over or whose host died. Creating and
// locking a file is one hold of the guard, and a sweep is another, so that no
// sweep meets a file that is not locked yet. Nothing logged or returned here names
// a path.
type staging struct {
	dir string
	log func(format string, args ...any)
	// remove is os.Remove, and the times are the limits above, except in tests.
	remove                func(path string) error
	guardWait, removeWait time.Duration
}

func newStaging(l home.Layout, log func(format string, args ...any)) *staging {
	return &staging{dir: filepath.Join(l.Root(), StagingDir), log: log, remove: os.Remove, guardWait: guardWait, removeWait: removeWait}
}

// hold makes the folder and takes the guard, waiting at most guardWait for it.
func (s *staging) hold(ctx context.Context) (release func(), err error) {
	if err := home.EnsurePrivateDir(s.dir); err != nil {
		return nil, fmt.Errorf("the staging folder: %w", pathless(err))
	}
	ctx, cancel := context.WithTimeoutCause(ctx, s.guardWait, errGuardHeld)
	defer cancel()
	guard, err := fsx.Lock(ctx, s.dir+guardSuffix)
	if err != nil {
		return nil, fmt.Errorf("the guard of the staging folder: %w", pathless(err))
	}
	return func() {
		if err := guard.Unlock(); err != nil {
			s.log("chat import: releasing the guard of the staging folder: %v", pathless(err))
		}
	}, nil
}

// sweep removes the files no import holds. What it cannot do it logs and leaves
// to the next sweep.
func (s *staging) sweep(ctx context.Context) {
	release, err := s.hold(ctx)
	if err != nil {
		s.log("chat import: old uploads were not removed: %v", err)
		return
	}
	defer release()
	s.sweepHeld()
}

// sweepHeld is sweep under a guard the caller holds.
func (s *staging) sweepHeld() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		s.log("chat import: old uploads were not removed: %v", pathless(err))
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		path := filepath.Join(s.dir, e.Name())
		lock, err := fsx.TryLockBeyondEnd(path)
		if errors.Is(err, fsx.ErrLocked) {
			continue
		}
		if err == nil {
			err = errors.Join(lock.Unlock(), ignoreGone(s.remove(path)))
		}
		if err == nil {
			continue
		}
		// Its owner may have removed it meanwhile, without the guard.
		if _, gone := os.Lstat(path); !errors.Is(gone, fs.ErrNotExist) {
			s.log("chat import: an old upload was not removed: %v", pathless(err))
		}
	}
}

// staged is the upload of one import. lock must stay referenced: one that is
// collected frees the file to every sweep.
type staged struct {
	in   *staging
	path string
	lock *fsx.FileLock
}

// create sweeps the folder and adds an empty, locked file to it, all in one hold
// of the guard. When it fails it leaves no file.
func (s *staging) create(ctx context.Context) (*staged, error) {
	release, err := s.hold(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	s.sweepHeld()
	f := &staged{in: s, path: filepath.Join(s.dir, strings.ToLower(rand.Text())+".zip")}
	made, err := home.CreatePrivateFile(f.path)
	if err != nil {
		return nil, fmt.Errorf("create the staging file: %w", pathless(err))
	}
	// On Windows the handle that creates the file refuses every other writer, so
	// it is closed before the lock opens the file.
	if err = made.Close(); err == nil {
		f.lock, err = fsx.TryLockBeyondEnd(f.path)
	}
	if err != nil {
		f.discard()
		return nil, fmt.Errorf("lock the staging file: %w", pathless(err))
	}
	return f, nil
}

// uploadError is a failure to read the upload, not to store it.
type uploadError struct{ err error }

func (e *uploadError) Error() string { return e.err.Error() }
func (e *uploadError) Unwrap() error { return e.err }

// write stores src, of which it keeps at most limit bytes: a longer one is
// ReasonArchiveTooLarge. A failure of src is an *uploadError.
func (f *staged) write(src io.Reader, limit int64) (err error) {
	w, err := os.OpenFile(f.path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return fmt.Errorf("open the staging file: %w", pathless(err))
	}
	defer func() {
		if cerr := w.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("close the staging file: %w", pathless(cerr))
		}
	}()
	in := &uploadReader{r: src}
	_, err = io.Copy(w, io.LimitReader(in, limit))
	if err == nil {
		var n int64
		if n, err = io.CopyN(io.Discard, in, 1); n > 0 {
			return herr.Newf(ReasonArchiveTooLarge, "the export is larger than %d bytes", limit)
		}
		if errors.Is(err, io.EOF) {
			err = nil
		}
	}
	switch {
	case in.err != nil:
		return &uploadError{in.err}
	case err != nil:
		return fmt.Errorf("write the staging file: %w", pathless(err))
	}
	return nil
}

// uploadReader remembers how reading r failed.
type uploadReader struct {
	r   io.Reader
	err error
}

func (u *uploadReader) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		u.err = err
	}
	return n, err
}

// open is the stored export.
func (f *staged) open() (*zip.ReadCloser, error) {
	z, err := zip.OpenReader(f.path)
	if err != nil && z != nil { // zip.ErrInsecurePath comes with an open reader
		_ = z.Close()
	}
	if _, disk := errors.AsType[*fs.PathError](err); disk {
		return nil, fmt.Errorf("open the staging file: %w", pathless(err))
	}
	if err != nil {
		return nil, herr.Newf(ReasonBadArchive, "the file is not a readable ZIP: %v", err)
	}
	return z, nil
}

// discard frees the lock and removes the file, whose readers and writers are
// closed. It does not take the guard, so no other host can hold it up: once the
// lock is free a sweep wants only the same removal. On Windows a sweep that has
// the file open can refuse it for a moment, so it tries again for a while. It
// reports whether the file is gone; one that is not is logged and left to a sweep.
func (f *staged) discard() bool {
	if f.lock != nil {
		if err := f.lock.Unlock(); err != nil {
			f.in.log("chat import: unlocking the staging file: %v", pathless(err))
		}
	}
	for deadline := time.Now().Add(f.in.removeWait); ; time.Sleep(removePause) {
		err := ignoreGone(f.in.remove(f.path))
		if err == nil {
			return true
		}
		if !time.Now().Before(deadline) {
			f.in.log("chat import: the staging file was not removed: %v", pathless(err))
			return false
		}
	}
}

func ignoreGone(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// pathless is the cause of err without the paths a file error carries.
func pathless(err error) error {
	if p, ok := errors.AsType[*fs.PathError](err); ok {
		return p.Err
	}
	if l, ok := errors.AsType[*os.LinkError](err); ok {
		return l.Err
	}
	return err
}
