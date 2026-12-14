// Package skillset installs pinned skill sets from local sources only
// (DH-D-CONNECT-9, DH-ADR-CONNECT-10). A set's source is a local directory or
// a local .tar.gz archive; a URL is refused with connector/remote-skillset, so
// turning a set on never makes a request. An archive is read as a stream and
// checked as docs/harness/libs/tar.md requires (R1-R3): one top-level
// directory, safe relative paths, regular files only, no repeated path, a size
// cap, and a SHA-256 digest over the sorted files that must equal the pin.
// Nothing is written until the whole set is read and its digest matches; the
// set is then written beside its destination with a manifest and renamed
// into place. Each pinned version has its own directory, <root>/<name>/<hex>,
// so sessions on one home that pin one name differently never replace each
// other's copy.
package skillset

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Error codes.
const (
	// ReasonRemoteSkillset: the source is a URL; only a local directory or
	// archive is accepted.
	ReasonRemoteSkillset herr.Reason = "connector/remote-skillset"
	// ReasonBadSkillset: the name, source or pin of a set is invalid, or the
	// set is not registered or not installed.
	ReasonBadSkillset herr.Reason = "connector/bad-skillset"
	// ReasonBadArchive: an entry is unsafe or unexpected, or the set is over
	// its size cap.
	ReasonBadArchive herr.Reason = "connector/bad-archive"
	// ReasonDigestMismatch: the files' digest is not the pinned one.
	ReasonDigestMismatch herr.Reason = "connector/digest-mismatch"
)

// DefaultMaxBytes caps the bytes of a set's files.
const DefaultMaxBytes = 64 << 20

// ManifestName is the manifest file in an installed set's directory.
const ManifestName = ".skillset.json"

// Set is one pinned skill set.
type Set struct {
	Name string
	// Source is the absolute path of a local directory or .tar.gz archive.
	Source string
	// Digest is the pin, "sha256:<hex>".
	Digest   string
	MaxBytes int64
}

// File is one file of a set.
type File struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	Executable bool   `json:"executable,omitempty"`
	data       []byte
}

// Manifest describes an installed set.
type Manifest struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Digest string `json:"digest"`
	Files  []File `json:"files"`
}

var setName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var pin = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Service is skillset.Key: the registered sets, installed under root.
type Service struct {
	root string
	mu   sync.Mutex
	sets map[string]Set
	// pub orders a publication and a sweep, so a sweep never takes the
	// previous copy a publication is about to restore.
	pub sync.Mutex
	// heal makes one Load reinstall a removed copy.
	heal sync.Mutex
	// refs are the shared locks this service holds, one per version it
	// installed, by refKey, under mu.
	refs map[string]*fsx.FileLock
}

// New is a Service that installs sets under root.
func New(root string) *Service {
	return &Service{root: root, sets: map[string]Set{}, refs: map[string]*fsx.FileLock{}}
}

// refsDir, under root, holds one lock file per installed version. Sessions on
// one home share root, so a version one of them no longer configures may be
// another's: a live Service holds a shared lock on each version it installed
// until it installs another pin of that name or closes (the kernel drops it
// when the process ends), and Sweep removes an installed version only while
// it holds that lock exclusively.
const refsDir = ".refs"

// hexOf is the directory of pin "sha256:<hex>" under its set's.
func hexOf(digest string) string { return strings.TrimPrefix(digest, "sha256:") }

// dir is where the version digest of set name is installed.
func (s *Service) dir(name, digest string) string { return filepath.Join(s.root, name, hexOf(digest)) }

func refKey(name, digest string) string { return name + "@" + hexOf(digest) }

func (s *Service) refPath(key string) string { return filepath.Join(s.root, refsDir, key+".lock") }

// reference holds the shared lock of version digest of set name, waiting
// while a sweep holds it.
func (s *Service) reference(ctx context.Context, name, digest string) error {
	key := refKey(name, digest)
	s.mu.Lock()
	_, held := s.refs[key]
	s.mu.Unlock()
	if held {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(s.root, refsDir), 0o700); err != nil {
		return err
	}
	l, err := fsx.LockShared(ctx, s.refPath(key))
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := s.refs[key]; held {
		return l.Unlock()
	}
	s.refs[key] = l
	return nil
}

// release drops the service's references to the versions of set name other
// than digest: the service no longer loads them.
func (s *Service) release(name, digest string) error {
	keep := refKey(name, digest)
	s.mu.Lock()
	var drop []*fsx.FileLock
	for k, l := range s.refs {
		if k != keep && strings.HasPrefix(k, name+"@") {
			drop = append(drop, l)
			delete(s.refs, k)
		}
	}
	s.mu.Unlock()
	var errs []error
	for _, l := range drop {
		errs = append(errs, l.Unlock())
	}
	return errors.Join(errs...)
}

// Close releases the service's references to the sets it installed; a later
// Install takes them again.
func (s *Service) Close() error {
	s.mu.Lock()
	refs := s.refs
	s.refs = map[string]*fsx.FileLock{}
	s.mu.Unlock()
	var errs []error
	for _, l := range refs {
		errs = append(errs, l.Unlock())
	}
	return errors.Join(errs...)
}

// Register turns set on; it reads nothing.
func (s *Service) Register(set Set) error {
	if err := local(set.Source); err != nil {
		return err
	}
	if !setName.MatchString(set.Name) {
		return herr.Newf(ReasonBadSkillset, "skill set name %q is not lower-case letters, digits and -", set.Name)
	}
	if !pin.MatchString(set.Digest) {
		return herr.Newf(ReasonBadSkillset, "skill set %s: digest %q is not sha256:<64 hex>", set.Name, set.Digest)
	}
	set.MaxBytes = cmp.Or(set.MaxBytes, DefaultMaxBytes)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sets[set.Name] = set
	return nil
}

// local refuses a source that is a URL or not an absolute path.
func local(src string) error {
	if u, err := url.Parse(src); strings.Contains(src, "://") || err == nil && len(u.Scheme) > 1 {
		return herr.Newf(ReasonRemoteSkillset, "skill set source %q is a URL; only a local directory or archive is accepted", src)
	}
	if !filepath.IsAbs(src) {
		return herr.Newf(ReasonBadSkillset, "skill set source %q is not an absolute path", src)
	}
	return nil
}

func (s *Service) get(name string) (Set, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	set, ok := s.sets[name]
	if !ok {
		return Set{}, herr.Newf(ReasonBadSkillset, "no skill set is registered as %q", name)
	}
	return set, nil
}

// Inspect reads and checks source without writing anything, and returns what
// installing it would write; its Digest is the value to pin.
func Inspect(ctx context.Context, source string, maxBytes int64) (Manifest, error) {
	if err := local(source); err != nil {
		return Manifest{}, err
	}
	files, err := read(ctx, source, cmp.Or(maxBytes, DefaultMaxBytes))
	if err != nil {
		return Manifest{}, err
	}
	return Manifest{Source: source, Digest: digest(files), Files: files}, nil
}

// Install reads the registered set name, checks it against its pin, and
// installs it as that version's directory under root, unless an intact copy
// of the version is there already. No other version is touched.
func (s *Service) Install(ctx context.Context, name string) (Manifest, error) {
	set, err := s.get(name)
	if err != nil {
		return Manifest{}, err
	}
	m, err := Inspect(ctx, set.Source, set.MaxBytes)
	if err != nil {
		return Manifest{}, err
	}
	if m.Digest != set.Digest {
		return Manifest{}, herr.Newf(ReasonDigestMismatch, "skill set %s: digest %s is not the pinned %s", name, m.Digest, set.Digest)
	}
	m.Name = name
	if err := s.reference(ctx, name, m.Digest); err != nil {
		return Manifest{}, err
	}
	if err := s.publish(ctx, m, set.MaxBytes); err != nil {
		return Manifest{}, err
	}
	return m, s.release(name, m.Digest)
}

// publish writes m's files into a new directory beside the version's
// destination and renames it into place. An intact copy there (another
// session's install of the same pin) is kept as it is; only a damaged one is
// replaced, and a failure leaves it as it was.
func (s *Service) publish(ctx context.Context, m Manifest, max int64) (err error) {
	s.pub.Lock()
	defer s.pub.Unlock()
	dest := s.dir(m.Name, m.Digest)
	if _, err := s.intact(ctx, dest, m.Name, m.Digest, max); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dest), "."+hexOf(m.Digest)+"-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(tmp)
		}
	}()
	// The manifest goes first, so every staging copy that holds anything
	// names its set, and Sweep can tell it from a directory it did not write.
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(tmp, ManifestName), b, 0o644); err != nil {
		return err
	}
	for _, f := range m.Files {
		p := filepath.Join(tmp, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if f.Executable {
			mode = 0o755
		}
		if err := os.WriteFile(p, f.data, mode); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, dest); err == nil {
		return nil
	}
	// The destination exists: another process published this version since
	// the check above, or it is damaged.
	if _, err := s.intact(ctx, dest, m.Name, m.Digest, max); err == nil {
		return os.RemoveAll(tmp)
	}
	old := tmp + ".old"
	// A rename keeps the time, so the copy being replaced is touched first: a
	// sweep in another process then judges .old by this publication.
	now := time.Now()
	_ = os.Chtimes(dest, now, now)
	if err := os.Rename(dest, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Rename(old, dest)
		return err
	}
	return os.RemoveAll(old)
}

// version matches an installed version's directory under its set's, and
// staging what publish leaves there when it is interrupted: a new copy being
// written (.<hex>-<n>) and a damaged copy being replaced (.old).
var (
	version = regexp.MustCompile(`^[0-9a-f]{64}$`)
	staging = regexp.MustCompile(`^\.([0-9a-f]{64})-[0-9]+(\.old)?$`)
)

// Sweep is the retention step: under each set's directory it removes each
// directory last changed before cutoff that publish wrote (its manifest names
// the set and version; an empty staging copy too) and that is either an
// abandoned staging copy or an installed version no service on the home
// still references: not the pin registered here, and its reference lock free
// (see refsDir). Anything else is left alone. It returns the number removed.
func (s *Service) Sweep(ctx context.Context, cutoff time.Time) (int, error) {
	s.pub.Lock()
	defer s.pub.Unlock()
	ents, err := os.ReadDir(s.root)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Join(s.root, refsDir), 0o700); err != nil {
		return 0, err
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() || !setName.MatchString(e.Name()) {
			continue
		}
		set := e.Name()
		vers, err := os.ReadDir(filepath.Join(s.root, set))
		if err != nil {
			continue
		}
		for _, v := range vers {
			if err := ctx.Err(); err != nil {
				return n, err
			}
			digest, staged := owner(v.Name())
			if !v.IsDir() || digest == "" {
				continue
			}
			if r, err := s.get(set); err == nil && r.Digest == digest && !staged {
				continue
			}
			dir := filepath.Join(s.root, set, v.Name())
			if info, err := v.Info(); err != nil || !info.ModTime().Before(cutoff) || !written(dir, set, digest, staged) {
				continue
			}
			var held *fsx.FileLock
			if !staged {
				l, err := fsx.TryLock(s.refPath(refKey(set, digest)))
				if errors.Is(err, fsx.ErrLocked) {
					continue
				}
				if err != nil {
					return n, err
				}
				held = l
			}
			err := os.RemoveAll(dir)
			if held != nil {
				err = errors.Join(err, held.Unlock())
			}
			if err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// owner is the version an entry of a set's directory holds, and whether it is
// a staging copy; "" for an entry publish never names.
func owner(name string) (string, bool) {
	if m := staging.FindStringSubmatch(name); m != nil {
		return "sha256:" + m[1], true
	}
	if version.MatchString(name) {
		return "sha256:" + name, false
	}
	return "", false
}

// written reports whether publish wrote dir for version digest of set: its
// manifest names both, or it is a staging copy still empty.
func written(dir, set, digest string, staged bool) bool {
	b, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if errors.Is(err, fs.ErrNotExist) && staged {
		ents, err := os.ReadDir(dir)
		return err == nil && len(ents) == 0
	}
	var m Manifest
	return err == nil && json.Unmarshal(b, &m) == nil && m.Name == set && m.Digest == digest
}

// Load verifies the installed set name and returns its directory, for the
// skills registry. It reads only the local disk. A copy that is gone (an
// interrupted publication, say) is reinstalled from the pinned source first.
func (s *Service) Load(ctx context.Context, name string) (string, Manifest, error) {
	set, err := s.get(name)
	if err != nil {
		return "", Manifest{}, err
	}
	dir := s.dir(name, set.Digest)
	if _, err := os.Stat(filepath.Join(dir, ManifestName)); errors.Is(err, fs.ErrNotExist) {
		if err := s.reinstall(ctx, set); err != nil {
			return dir, Manifest{}, err
		}
	}
	m, err := s.intact(ctx, dir, name, set.Digest, set.MaxBytes)
	return dir, m, err
}

// reinstall installs set unless a concurrent Load already has.
func (s *Service) reinstall(ctx context.Context, set Set) error {
	s.heal.Lock()
	defer s.heal.Unlock()
	if _, err := os.Stat(filepath.Join(s.dir(set.Name, set.Digest), ManifestName)); !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	_, err := s.Install(ctx, set.Name)
	return err
}

// Verify checks that the installed copy of set name's pin still has that
// digest and its manifest's files.
func (s *Service) Verify(ctx context.Context, name string) (Manifest, error) {
	set, err := s.get(name)
	if err != nil {
		return Manifest{}, err
	}
	return s.intact(ctx, s.dir(name, set.Digest), name, set.Digest, set.MaxBytes)
}

// intact checks that dir holds version want of set name: its files have that
// digest and its manifest names the set and describes them.
func (s *Service) intact(ctx context.Context, dir, name, want string, max int64) (Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return Manifest{}, herr.Newf(ReasonBadSkillset, "skill set %s is not installed", name)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, herr.Newf(ReasonBadSkillset, "skill set %s has an unreadable manifest", name)
	}
	files, err := readDir(ctx, dir, max, true)
	if err != nil {
		return Manifest{}, err
	}
	got := digest(files)
	if got != want || m.Digest != want {
		return Manifest{}, herr.Newf(ReasonDigestMismatch, "installed skill set %s has digest %s, not the pinned %s", name, got, want)
	}
	if p, ok := sameFiles(m, files); m.Name != name || !ok {
		return Manifest{}, herr.Newf(ReasonDigestMismatch, "the manifest of installed skill set %s does not describe its files (%s)", name, p)
	}
	return m, nil
}

// sameFiles reports whether m lists exactly files, each path once with its
// size; else the first path that differs.
func sameFiles(m Manifest, files []File) (string, bool) {
	if len(m.Files) != len(files) {
		return "file count", false
	}
	size := make(map[string]int64, len(files))
	for _, f := range files {
		size[f.Path] = f.Size
	}
	for _, f := range m.Files {
		n, ok := size[f.Path]
		if !ok || n != f.Size {
			return f.Path, false
		}
		delete(size, f.Path)
	}
	return "", true
}

// Accounts is one view per registered set: Connected when its installed copy
// verifies, else Off (not installed) or Failed.
func (s *Service) Accounts(ctx context.Context) []connector.AccountView {
	s.mu.Lock()
	names := slices.Sorted(maps.Keys(s.sets))
	pins := maps.Clone(s.sets)
	s.mu.Unlock()
	var out []connector.AccountView
	for _, n := range names {
		v := connector.AccountView{Connector: n, Kind: connector.SkillSet, Phase: connector.Connected,
			Actions: []connector.Action{connector.Install, connector.Verify}}
		if _, err := os.Stat(filepath.Join(s.dir(n, pins[n].Digest), ManifestName)); err != nil {
			v.Phase, v.Actions = connector.Off, []connector.Action{connector.Install}
		} else if _, err := s.Verify(ctx, n); err != nil {
			v.Phase, v.Problem = connector.Failed, string(herr.Kind(err))
		}
		out = append(out, v)
	}
	return out
}

// read reads a directory or a .tar.gz archive.
func read(ctx context.Context, src string, max int64) ([]File, error) {
	st, err := os.Stat(src)
	if err != nil {
		return nil, herr.Newf(ReasonBadSkillset, "skill set source %s: %v", src, errors.Unwrap(err))
	}
	if st.IsDir() {
		return readDir(ctx, src, max, false)
	}
	if !strings.HasSuffix(src, ".tar.gz") && !strings.HasSuffix(src, ".tgz") {
		return nil, herr.Newf(ReasonBadSkillset, "skill set source %s is neither a directory nor a .tar.gz archive", src)
	}
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readArchive(ctx, f, max)
}

// readArchive streams a gzip tarball, refusing it at its first bad entry.
// Paths are kept relative to the one top-level directory.
func readArchive(ctx context.Context, r io.Reader, max int64) ([]File, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, herr.New(ReasonBadArchive, "the archive is not gzip")
	}
	tr := tar.NewReader(zr)
	var files []File
	seen := map[string]bool{}
	top, total := "", int64(0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, herr.Newf(ReasonBadArchive, "the archive is unreadable: %v", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // archive-wide metadata, as GitHub writes; holds no file
		}
		name := strings.TrimSuffix(h.Name, "/")
		segs := strings.Split(name, "/")
		for _, s := range segs {
			if s == "" || s == "." || s == ".." || strings.Contains(s, `\`) {
				return nil, herr.Newf(ReasonBadArchive, "archive entry %q has an unsafe path", h.Name)
			}
		}
		if top == "" {
			top = segs[0]
		}
		if segs[0] != top || len(segs) == 1 && h.Typeflag != tar.TypeDir {
			return nil, herr.Newf(ReasonBadArchive, "archive entry %q is outside the one top-level directory %s", h.Name, top)
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		rel := path.Join(segs[1:]...)
		if h.Typeflag != tar.TypeReg {
			return nil, herr.Newf(ReasonBadArchive, "archive entry %q is not a regular file", h.Name)
		}
		if !filepath.IsLocal(filepath.FromSlash(rel)) || seen[rel] {
			return nil, herr.Newf(ReasonBadArchive, "archive entry %q is not local or is repeated", h.Name)
		}
		if strings.EqualFold(rel, ManifestName) {
			return nil, herr.Newf(ReasonBadArchive, "archive entry %q would overwrite the installed manifest %s", h.Name, ManifestName)
		}
		seen[rel] = true
		if total += h.Size; total > max {
			return nil, herr.Newf(ReasonBadArchive, "the archive holds more than %d bytes", max)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, herr.Newf(ReasonBadArchive, "archive entry %q is unreadable: %v", h.Name, err)
		}
		files = append(files, File{Path: rel, Size: h.Size, Executable: h.Mode&0o111 != 0, data: data})
	}
	if len(files) == 0 {
		return nil, herr.New(ReasonBadArchive, "the archive holds no file")
	}
	return files, nil
}

// readDir reads the regular files under dir, refusing any other kind of
// entry. A top-level ManifestName is left out of an installed copy and
// refused in a source, where installing would overwrite the manifest.
func readDir(ctx context.Context, dir string, max int64, installed bool) ([]File, error) {
	var files []File
	total := int64(0)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			return nil
		}
		if installed && rel == ManifestName {
			return nil
		}
		if !installed && strings.EqualFold(rel, ManifestName) {
			return herr.Newf(ReasonBadArchive, "%s would overwrite the installed manifest %s", filepath.ToSlash(rel), ManifestName)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return herr.Newf(ReasonBadArchive, "%s is not a regular file", filepath.ToSlash(rel))
		}
		if total += info.Size(); total > max {
			return herr.Newf(ReasonBadArchive, "the set holds more than %d bytes", max)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files = append(files, File{Path: filepath.ToSlash(rel), Size: int64(len(data)), Executable: info.Mode()&0o111 != 0, data: data})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, herr.Newf(ReasonBadArchive, "%s holds no file", dir)
	}
	return files, nil
}

// digest is SHA-256 over the files sorted by path: each path, size and
// content. The executable bit is not in it: Windows does not keep it.
func digest(files []File) string {
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%d\x00", f.Path, len(f.data))
		_, _ = io.Copy(h, bytes.NewReader(f.data))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
