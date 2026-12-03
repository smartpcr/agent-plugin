package helper

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// The mutations (fs.write, fs.delete, fs.move) are the remote half of the
// sandbox seam (DH-D-SANDBOX-9): whatever the host's fence decided, the helper
// changes nothing outside its workspace. Each runs through an os.Root opened
// on the workspace, so a path outside it, or a link on the path leading out of
// it, is refused by the kernel walk with fs/sandbox-denied; a helper started
// without a workspace refuses every mutation. The guard is checked under the
// helper's mutation lock, just before the change.

// newFilePerm is the mode of a file a write creates; a replaced file keeps its own.
const newFilePerm = 0o644

// rooted opens the workspace as a root and returns the path of each p (an
// absolute remote path, or one relative to the workspace) inside it.
func (s *server) rooted(ps ...string) (*os.Root, []string, error) {
	if s.o.Workspace == "" {
		return nil, nil, herr.New(wfs.CodeSandboxDenied, "the helper has no workspace to confine changes to")
	}
	ws := canonical(s.o.Workspace, false)
	rels := make([]string, len(ps))
	for i, p := range ps {
		abs := filepath.Clean(s.path(p))
		if !filepath.IsAbs(abs) {
			return nil, nil, herr.Newf(wfs.CodeInvalidPath, "%q is not an absolute remote path", p)
		}
		rel, err := filepath.Rel(ws, canonical(abs, true))
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return nil, nil, herr.Newf(wfs.CodeSandboxDenied, "%s is outside the remote workspace %s", p, ws)
		}
		rels[i] = rel
	}
	root, err := os.OpenRoot(ws)
	if err != nil {
		return nil, nil, herr.Wrap(wfs.CodeIO, err, "open the remote workspace "+ws)
	}
	return root, rels, nil
}

// rootErr maps an error of a rooted step: leaving the root is a sandbox denial.
func rootErr(p string, err error) error {
	if err != nil && (strings.Contains(err.Error(), "path escapes from parent") || errors.Is(err, syscall.ELOOP)) {
		return herr.Wrap(wfs.CodeSandboxDenied, err, p+" leaves the remote workspace")
	}
	if herr.Kind(err) != "" {
		return err
	}
	return fsError(p, err)
}

// fsGuard is the fs.Guard of the wire guard g.
func fsGuard(g ssh.Guard) (wfs.Guard, error) {
	switch g.Kind {
	case "":
		return wfs.NoGuard, nil
	case ssh.GuardAbsent:
		return wfs.CreateIfAbsent, nil
	case ssh.GuardVersion:
		v := wfs.Version{Meta: g.Meta}
		if g.Digest != "" {
			b, err := hex.DecodeString(g.Digest)
			if err != nil || len(b) != len(v.Digest) {
				return nil, herr.Newf(jsonrpc.ReasonInvalidParams, "guard digest %q is not a SHA-256", g.Digest)
			}
			copy(v.Digest[:], b)
			v.HasDigest = true
		}
		return wfs.ReplaceIfVersion{Version: v}, nil
	}
	return nil, herr.Newf(jsonrpc.ReasonInvalidParams, "unknown guard kind %q", g.Kind)
}

func metaOf(fi fs.FileInfo) string { return fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano()) }

// versionIn is the version of rel in root, following a final link when follow,
// with the content's digest when hash and it is a regular file.
func versionIn(root *os.Root, rel string, follow, hash bool) (v wfs.Version, fi fs.FileInfo, err error) {
	st := root.Lstat
	if follow {
		st = root.Stat
	}
	if fi, err = st(rel); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return wfs.Version{}, nil, err
	}
	v.Meta = metaOf(fi)
	if hash && fi.Mode().IsRegular() {
		f, err := root.Open(rel)
		if err != nil {
			return v, fi, err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return v, fi, err
		}
		copy(v.Digest[:], h.Sum(nil))
		v.HasDigest = true
	}
	return v, fi, nil
}

// checked applies guard g to rel and returns its info (nil when missing).
func checked(root *os.Root, p, rel string, g ssh.Guard, follow bool) (fs.FileInfo, error) {
	fg, err := fsGuard(g)
	if err != nil {
		return nil, err
	}
	cur, fi, err := versionIn(root, rel, follow, g.Digest != "")
	if err != nil {
		return nil, rootErr(p, err)
	}
	if err := wfs.CheckGuard(fg, fi != nil, cur); err != nil {
		return nil, herr.Wrap(herr.Kind(err), err, p)
	}
	return fi, nil
}

func (s *server) write(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.WriteParams](raw)
	if err != nil {
		return nil, err
	}
	root, rels, err := s.rooted(p.Path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	rel := rels[0]
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	fi, err := checked(root, p.Path, rel, p.Guard, true)
	if err != nil {
		return nil, err
	}
	perm := fs.FileMode(newFilePerm)
	if fi != nil {
		if !fi.Mode().IsRegular() {
			return nil, herr.Newf(wfs.CodeNotRegularFile, "%s is not a regular file", p.Path)
		}
		perm = fi.Mode().Perm()
	}
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		return nil, rootErr(p.Path, err)
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	tmp := rel + ".dsh-write-" + hex.EncodeToString(b[:])
	if err := publish(root, tmp, rel, p.Data, perm); err != nil {
		_ = root.Remove(tmp)
		return nil, rootErr(p.Path, err)
	}
	after, err := root.Stat(rel)
	if err != nil {
		return nil, rootErr(p.Path, err)
	}
	sum := sha256.Sum256(p.Data)
	return ssh.WriteResult{Path: canonical(s.path(p.Path), false), Created: fi == nil, Meta: metaOf(after), Digest: hex.EncodeToString(sum[:])}, nil
}

// publish writes data to tmp, syncs it and renames it over rel.
func publish(root *os.Root, tmp, rel string, data []byte, perm fs.FileMode) error {
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(perm)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, rel)
}

func (s *server) delete(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.DeleteParams](raw)
	if err != nil {
		return nil, err
	}
	root, rels, err := s.rooted(p.Path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	fi, err := checked(root, p.Path, rels[0], p.Guard, false)
	if err != nil {
		return nil, err
	}
	res := ssh.DeleteResult{Path: canonical(s.path(p.Path), true)}
	if fi == nil {
		return res, nil
	}
	if fi.IsDir() {
		return nil, herr.Newf(wfs.CodeNotRegularFile, "%s is a directory", p.Path)
	}
	if err := root.Remove(rels[0]); err != nil {
		return nil, rootErr(p.Path, err)
	}
	res.Existed = true
	return res, nil
}

func (s *server) move(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.MoveParams](raw)
	if err != nil {
		return nil, err
	}
	root, rels, err := s.rooted(p.From, p.To)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	from, to := rels[0], rels[1]
	if from == to {
		return nil, herr.Newf(wfs.CodeSameTarget, "%s and %s are the same file", p.From, p.To)
	}
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	src, err := checked(root, p.From, from, p.FromGuard, false)
	if err != nil {
		return nil, err
	}
	if src == nil {
		return nil, herr.Newf(wfs.CodeNotFound, "%s does not exist", p.From)
	}
	dst, err := checked(root, p.To, to, p.ToGuard, false)
	if err != nil {
		return nil, err
	}
	if dst != nil && (!p.Overwrite || dst.IsDir()) {
		return nil, herr.Newf(wfs.CodeAlreadyExists, "%s already exists", p.To)
	}
	if err := root.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return nil, rootErr(p.To, err)
	}
	if err := root.Rename(from, to); err != nil {
		return nil, rootErr(p.To, err)
	}
	return ssh.MoveResult{From: canonical(s.path(p.From), true), To: canonical(s.path(p.To), true), Replaced: dst != nil}, nil
}
