// Package attachments keeps the files a person attaches, durably and read back
// verified (DH-D-STORAGE-3, storage.md §6.1), on top of the blob store: a file is
// one object of kind file plus a read-only named link to it,
//
//	<home>/blobs/v1/names/<2 hex>/<sha256>/<name>
//
// so a file tool sees it under its own name. The size limit is enforced while
// streaming. A read streams through blob's verifier, so a changed, truncated or
// missing object fails with attachment/corrupt or attachment/not-found and is
// never served.
//
// CopyRequestImages copies the images a model request carries to
// <home>/cache/request-images/, one private file per object. AdmitImage and
// SaveImage (image.go) admit an untrusted image under fixed limits and store its
// one form, downscaled when it is larger than the normalized size
// (DH-D-STORAGE-4); this package is the only decoder of untrusted images. Not
// yet here: EXIF orientation, metadata stripping, colour conversion and Crop
// (DH-D-STORAGE-4) and the draft record. Sub-package quarantine sets aside an
// image of a session's history that can no longer be read (DH-D-STORAGE-10).
package attachments

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// NamesDir is the directory below <home>/blobs/v1 that holds the named links.
const NamesDir = "names"

// MaxNameLen bounds a stored file's display name.
const MaxNameLen = 120

// DefaultName replaces a suggested name with nothing usable left in it.
const DefaultName = "file"

// Config is the part of attachments.Config (storage.md §6.2) this package uses.
type Config struct {
	// MaxFileBytes bounds one file.
	MaxFileBytes int64
}

// DefaultConfig is the documented default: 512 MiB per file.
var DefaultConfig = Config{MaxFileBytes: 512 << 20}

// FileRef is a stored file: the object and its display name.
type FileRef struct {
	blob.Ref
	Name string `json:"name"`
}

// Key is the attachment store a session's items share, provided by the
// storage.attachments item.
var Key = cordis.NewServiceKey[*Store]("storage.attachments")

// Store is the attachment store of one home.
type Store struct {
	blobs     *blob.Store
	cfg       Config
	published atomic.Pointer[PublishedFunc]
}

// PublishedFunc is told of each image SaveAdmitted stored, with the path of its
// object, once the object and its named link are durable and gc.lock is
// released, before SaveAdmitted returns to the caller that records it. An error
// fails the save; the object stays published, unreferenced, for the collector.
type PublishedFunc func(ctx context.Context, ref ImageRef, object string) error

// OnImagePublished sets the hook SaveAdmitted calls, replacing any; nil removes
// it. Only testhook builds set one: to hold an upload between its publish and
// its record (DH-E-STORAGE-2).
func (s *Store) OnImagePublished(f PublishedFunc) {
	if f == nil {
		s.published.Store(nil)
		return
	}
	s.published.Store(&f)
}

// New is the attachment store over blobs. A zero MaxFileBytes is the default.
func New(blobs *blob.Store, cfg Config) (*Store, error) {
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = DefaultConfig.MaxFileBytes
	}
	if err := home.EnsurePrivateDir(filepath.Join(blobs.Dir(), NamesDir)); err != nil {
		return nil, fmt.Errorf("attachments: %w", err)
	}
	return &Store{blobs: blobs, cfg: cfg}, nil
}

// SaveFile stores the bytes of r verbatim as a file named name (sanitised to one
// safe segment). Equal bytes are one object; each distinct name gets its link.
// gc.lock is held shared across both Put and the link, so the collector cannot
// remove the object between its publish and its named link.
func (s *Store) SaveFile(ctx context.Context, name string, r io.Reader) (FileRef, error) {
	lock, err := s.lockShared(ctx)
	if err != nil {
		return FileRef{}, err
	}
	defer lock.Unlock()
	ref, err := s.blobs.Put(ctx, blob.KindFile, r, s.cfg.MaxFileBytes)
	if err != nil {
		return FileRef{}, err
	}
	fr := FileRef{Ref: ref, Name: home.SafeSegment(name, MaxNameLen, DefaultName)}
	if err := s.link(fr); err != nil {
		return FileRef{}, err
	}
	return fr, nil
}

// lockShared takes <home>/blobs/gc.lock shared, as blob.Put does. Put's own
// shared lock nests on a separate handle; shared locks are compatible and fsx
// polls non-blocking, so a waiting collector cannot deadlock the nesting.
func (s *Store) lockShared(ctx context.Context) (*fsx.FileLock, error) {
	l, err := fsx.LockShared(ctx, filepath.Join(filepath.Dir(s.blobs.Dir()), blob.GCLock))
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, herr.Wrap(home.ReasonIO, err, "attachments: take "+blob.GCLock+" shared")
	}
	return l, nil
}

// link makes the read-only named link of a stored file and syncs its directory;
// an existing link to the same object is success once that directory is synced
// (a prior link may have failed before its sync).
func (s *Store) link(fr FileRef) error {
	object, _ := s.blobs.Path(fr.Ref)
	dir := s.nameDir(fr.Ref)
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := home.EnsurePrivateDir(d); err != nil {
			return fmt.Errorf("attachments: %w", err)
		}
	}
	path := filepath.Join(dir, fr.Name)
	err := os.Link(object, path)
	if errors.Is(err, fs.ErrExist) {
		a, aerr := os.Lstat(object)
		b, berr := os.Lstat(path)
		if aerr != nil || berr != nil || !os.SameFile(a, b) {
			return herr.Newf(blob.ReasonCorrupt, "attachments: %s is not a link to %s", fr.Name, fr.Ref)
		}
	} else if err != nil {
		return herr.Wrap(home.ReasonIO, err, "attachments: link "+fr.Name)
	}
	if err := syncDir(dir); err != nil {
		return herr.Wrap(home.ReasonIO, err, "attachments: sync the link "+fr.Name)
	}
	return nil
}

// syncDir makes a directory entry durable; tests replace it.
var syncDir = fsx.SyncDir

func (s *Store) nameDir(ref blob.Ref) string {
	return filepath.Join(s.blobs.Dir(), NamesDir, ref.Digest[:2], ref.Digest)
}

// Open reads a stored file, verified against its reference.
func (s *Store) Open(ctx context.Context, ref blob.Ref) (io.ReadCloser, error) {
	return s.blobs.Open(ctx, ref)
}

// OpenRef opens the object a reference string names (kind:digest, the form a
// message carries, which has no size): the object's own size is taken from the
// store and its bytes are still checked against the digest while read. Only a
// missing object is attachment/not-found; a failed metadata read is
// attachment/read-failed.
func (s *Store) OpenRef(ctx context.Context, r string) (io.ReadCloser, error) {
	ref, ok := ParseRef(r)
	if !ok {
		return nil, herr.Newf(blob.ReasonCorrupt, "attachments: %q is not a stored reference", r)
	}
	ref, err := s.blobs.Stat(ref)
	if err != nil {
		return nil, fmt.Errorf("attachments: %s: %w", r, err)
	}
	return s.blobs.Open(ctx, ref)
}

// DisplayName is the name a stored file was saved under, from its named link;
// empty when it has none.
func (s *Store) DisplayName(ref blob.Ref) string {
	if !ref.Valid() {
		return ""
	}
	ents, err := os.ReadDir(s.nameDir(ref))
	if err != nil {
		return ""
	}
	for _, e := range ents {
		if home.SafeSegment(e.Name(), MaxNameLen, DefaultName) == e.Name() {
			return e.Name()
		}
	}
	return ""
}

// HostPath is the path a file tool reads a stored file by: its named link when
// present, else the object. It is given only to the filesystem seam.
func (s *Store) HostPath(fr FileRef) (string, bool) {
	if !fr.Valid() {
		return "", false
	}
	if fr.Kind == blob.KindFile && fr.Name != "" && home.SafeSegment(fr.Name, MaxNameLen, DefaultName) == fr.Name {
		path := filepath.Join(s.nameDir(fr.Ref), fr.Name)
		if _, err := os.Lstat(path); err == nil {
			return path, true
		}
	}
	return s.blobs.Path(fr.Ref)
}

// LookupPath tells a file tool that hostPath is already a stored object (an
// object's own path or a named link), so it is not admitted twice.
func (s *Store) LookupPath(hostPath string) (blob.Ref, bool) {
	if ref, ok := s.blobs.Lookup(hostPath); ok {
		return ref, true
	}
	rel, err := filepath.Rel(filepath.Join(s.blobs.Dir(), NamesDir), filepath.Clean(hostPath))
	if err != nil {
		return blob.Ref{}, false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 3 || len(parts[1]) < 2 || parts[0] != parts[1][:2] {
		return blob.Ref{}, false
	}
	object, ok := s.blobs.Path(blob.Ref{Kind: blob.KindFile, Digest: parts[1]})
	if !ok {
		return blob.Ref{}, false
	}
	ref, ok := s.blobs.Lookup(object)
	if !ok {
		return blob.Ref{}, false
	}
	a, aerr := os.Lstat(object)
	b, berr := os.Lstat(hostPath)
	if aerr != nil || berr != nil || !os.SameFile(a, b) {
		return blob.Ref{}, false
	}
	return ref, true
}

// ParseRef reads the "kind:digest" form of an image or file reference.
func ParseRef(s string) (blob.Ref, bool) {
	kind, digest, ok := strings.Cut(s, ":")
	ref := blob.Ref{Kind: blob.Kind(kind), Digest: digest}
	return ref, ok && ref.Valid()
}

// CopyRequestImages copies every image of msgs (image blocks and tool-result
// image parts) into dir, named by its digest and private to the current user,
// and returns how many it wrote. An image already in dir is kept only when it
// is private and its bytes match its digest; otherwise it is rebuilt (copyTo).
// A reference that does not parse or does not verify fails.
func (s *Store) CopyRequestImages(ctx context.Context, dir string, msgs []vocab.Message) (int, error) {
	var refs []string
	for _, m := range msgs {
		for _, b := range m.Blocks() {
			switch {
			case b.Image != nil:
				refs = append(refs, b.Image.Ref)
			case b.ToolResult != nil:
				for _, p := range b.ToolResult.Parts {
					if p.Image != nil {
						refs = append(refs, p.Image.Ref)
					}
				}
			}
		}
	}
	wrote := 0
	for _, r := range refs {
		ref, ok := ParseRef(r)
		if !ok {
			return wrote, herr.Newf(blob.ReasonCorrupt, "attachments: request image %q is not a stored reference", r)
		}
		// The reference form carries no size; the object's own is checked
		// against its digest while it is copied.
		ref, err := s.blobs.Stat(ref)
		if err != nil {
			return wrote, fmt.Errorf("attachments: request image %s: %w", r, err)
		}
		done, err := s.copyTo(ctx, ref, filepath.Join(dir, ref.Digest))
		if err != nil {
			return wrote, err
		}
		if done {
			wrote++
		}
	}
	return wrote, nil
}

// copyTo publishes the verified bytes of ref at path, private, and reports
// whether it wrote them. A private regular file there with ref's size and
// digest is kept; any other file or link is derived corruption and is rebuilt;
// a directory is refused. The bytes are staged in a private temporary file in
// the same directory, verified and synced, then renamed over path, so a
// concurrent request sees no file or a whole one, and a failure removes only
// its own temporary file.
func (s *Store) copyTo(ctx context.Context, ref blob.Ref, path string) (bool, error) {
	if ok, err := cached(ref, path); err != nil || ok {
		return false, err
	}
	src, err := s.Open(ctx, ref)
	if err != nil {
		return false, err
	}
	defer src.Close()
	dir := filepath.Dir(path)
	tmp, f, err := createTemp(dir, ref.Digest)
	if err != nil {
		return false, herr.Wrap(home.ReasonIO, err, "attachments: create the request image "+ref.Digest)
	}
	_, err = io.Copy(f, src)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = beforePublish(tmp)
	}
	if err == nil {
		err = os.Rename(tmp, path)
		// A concurrent request may have published the same bytes first (and
		// hold them open, which refuses the rename on Windows).
		if err != nil {
			if ok, _ := cached(ref, path); ok {
				_ = os.Remove(tmp)
				return false, nil
			}
		}
	}
	if err != nil {
		_ = os.Remove(tmp)
		if herr.Has(err, blob.ReasonCorrupt) || herr.Has(err, blob.ReasonNotFound) {
			return false, err
		}
		return false, herr.Wrap(home.ReasonIO, err, "attachments: write the request image "+ref.Digest)
	}
	if err := syncDir(dir); err != nil {
		return true, herr.Wrap(home.ReasonIO, err, "attachments: sync the request image "+ref.Digest)
	}
	return true, nil
}

// beforePublish runs between staging and publishing a request image; a test
// replaces it to act while the staged file is not yet visible.
var beforePublish = func(string) error { return nil }

// cached reports whether path already holds ref: a private regular file of
// ref's size whose sha256 is ref's digest. Absent, or any other file or link,
// is false; a directory is an error, never replaced.
func cached(ref blob.Ref, path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, herr.Wrap(home.ReasonIO, err, "attachments: read the request image "+ref.Digest)
	}
	if info.IsDir() {
		return false, herr.Newf(blob.ReasonCorrupt, "attachments: the request image %s is a directory", ref.Digest)
	}
	if !info.Mode().IsRegular() || info.Size() != ref.Size {
		return false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return false, nil
	}
	defer f.Close()
	if home.CheckPrivateFile(f) != nil {
		return false, nil
	}
	if same, err := f.Stat(); err != nil || !os.SameFile(info, same) {
		return false, nil
	}
	h := sha256.New()
	if n, err := io.Copy(h, f); err != nil || n != ref.Size {
		return false, nil
	}
	return hex.EncodeToString(h.Sum(nil)) == ref.Digest, nil
}

// createTemp creates a private, uniquely named temporary file in dir for the
// object digest; the leading dot keeps it apart from published digests.
func createTemp(dir, digest string) (string, *os.File, error) {
	for range 16 {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", nil, err
		}
		path := filepath.Join(dir, "."+digest+"."+hex.EncodeToString(b[:])+".tmp")
		f, err := home.CreatePrivateFile(path)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return path, f, err
	}
	return "", nil, fmt.Errorf("no free temporary name for %s", digest)
}
