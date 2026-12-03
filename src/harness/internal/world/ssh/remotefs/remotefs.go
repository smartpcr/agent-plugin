// Package remotefs is the filesystem provider of the ssh world (DH-S-28.2): it
// answers the fs.FS seam from the helper on the remote host, so the file tools
// read the remote tree, never the local one. Targets are keyed by host, so a
// remote file and a local file of the same path are never the same target.
//
// Reads are served now. Mutations are refused with fs/sandbox-denied until the
// remote sandbox policy is prepared on the host (DH-S-28.2, next step): a
// remote write is never made under a policy resolved locally.
package remotefs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
)

// FS is the remote filesystem of one connection.
type FS struct {
	c *ssh.Connection
}

var _ wfs.FS = (*FS)(nil)

// New is the provider over c.
func New(c *ssh.Connection) *FS { return &FS{c: c} }

// remotePath is r's path on the host: joined to r.Dir when relative and
// lexically cleaned, so ".." is resolved before the helper sees it.
func remotePath(r wfs.Ref) (string, error) {
	p := r.Path
	if p == "" {
		return "", herr.New(wfs.CodeInvalidPath, "empty path")
	}
	if !isAbs(p) && r.Dir != "" {
		p = r.Dir + "/" + p
	}
	return path.Clean(p), nil
}

// isAbs accepts the remote's POSIX form and, for a helper on the local
// machine (the fake host of the tests), the local form.
func isAbs(p string) bool { return path.IsAbs(p) || filepath.IsAbs(p) }

func (f *FS) target(canonical string) wfs.Target {
	return wfs.Target{Key: wfs.TargetKey("ssh://" + f.c.Config().Host + "/" + canonical), Display: canonical}
}

// Stat describes r on the host.
func (f *FS) Stat(ctx context.Context, r wfs.Ref) (wfs.Info, error) {
	p, err := remotePath(r)
	if err != nil {
		return wfs.Info{}, err
	}
	s, err := f.c.Stat(ctx, ssh.StatParams{Path: p, NoFollow: r.NoFollowFinal})
	if err != nil {
		return wfs.Info{}, err
	}
	in := wfs.Info{Target: f.target(s.Path)}
	if s.Exists {
		in.Exists, in.Type, in.Size, in.Version = true, wfs.FileType(s.Type), s.Size, wfs.Version{Meta: s.Meta}
	}
	return in, nil
}

// Open reads r's content from the host whole, as fs/local does, and returns
// it with an Info whose Version carries the SHA-256 of exactly those bytes
// (the fs.FS contract). The connection has checked the size and digest the
// helper reported against what arrived. The metadata token is kept only when
// a stat after the read matches the one before, so it never describes other
// content than the digest.
func (f *FS) Open(ctx context.Context, r wfs.Ref) (io.ReadCloser, wfs.Info, error) {
	in, err := f.Stat(ctx, r)
	if err != nil {
		return nil, wfs.Info{}, err
	}
	if !in.Exists {
		return nil, wfs.Info{}, herr.Newf(wfs.CodeNotFound, "%s does not exist", in.Target.Display)
	}
	if in.Type != wfs.TypeFile {
		return nil, wfs.Info{}, herr.Newf(wfs.CodeNotRegularFile, "%s is not a regular file", in.Target.Display)
	}
	var buf bytes.Buffer
	res, err := f.c.ReadFile(ctx, in.Target.Display, &buf)
	if err != nil {
		return nil, wfs.Info{}, err
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != res.Digest {
		return nil, wfs.Info{}, herr.Newf(ssh.ReasonProtocol, "read %s: the helper's digest does not match the bytes", in.Target.Display)
	}
	meta := in.Version.Meta
	if after, err := f.Stat(ctx, r); err != nil || after.Version.Meta != meta || after.Target.Key != in.Target.Key {
		meta = ""
	}
	in.Size, in.Version = int64(len(data)), wfs.Version{Meta: meta, Digest: sum, HasDigest: true}
	return io.NopCloser(bytes.NewReader(data)), in, nil
}

// ReadDir lists r on the host, at most limit entries (0 is no limit).
func (f *FS) ReadDir(ctx context.Context, r wfs.Ref, limit int) ([]wfs.DirEntry, bool, error) {
	p, err := remotePath(r)
	if err != nil {
		return nil, false, err
	}
	l, err := f.c.List(ctx, ssh.ListParams{Path: p, Limit: limit})
	if err != nil {
		return nil, false, err
	}
	out := make([]wfs.DirEntry, 0, len(l.Entries))
	for _, e := range l.Entries {
		out = append(out, wfs.DirEntry{Name: e.Name, Type: wfs.FileType(e.Type), Size: e.Size, ModTime: e.ModTime})
	}
	return out, l.Truncated, nil
}

func refused(op string) error {
	return herr.Newf(wfs.CodeSandboxDenied, "%s on the ssh world is refused until the remote sandbox policy is prepared on the host", op)
}

// Write is refused: see the package comment.
func (f *FS) Write(context.Context, wfs.Ref, []byte, wfs.Guard, sandbox.Policy) (wfs.WriteOutcome, error) {
	return wfs.WriteOutcome{}, refused("write")
}

// Delete is refused: see the package comment.
func (f *FS) Delete(context.Context, wfs.Ref, wfs.Guard, sandbox.Policy) (wfs.DeleteOutcome, error) {
	return wfs.DeleteOutcome{}, refused("delete")
}

// Move is refused: see the package comment.
func (f *FS) Move(context.Context, wfs.Ref, wfs.Ref, wfs.MoveOptions, sandbox.Policy) (wfs.MoveOutcome, error) {
	return wfs.MoveOutcome{}, refused("move")
}
