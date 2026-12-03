// Package remotefs is the filesystem provider of the ssh world (DH-S-28.2): it
// answers the fs.FS seam from the helper on the remote host, so the file tools
// read the remote tree, never the local one. Targets are keyed by host, so a
// remote file and a local file of the same path are never the same target.
//
// Mutations are confined twice. The host fences the resolved remote path with
// the call's policy, its write roots resolved on the host (fs.FenceCanon), so
// a zero policy is sandbox/unavailable and read-only refuses every change. The
// helper then makes the change through world/fs/local under its own policy:
// the call's roots (sent canonical, missing ones as the path they would have),
// narrowed to its workspace pinned when it started, never followed through a
// link swapped in later. Empty roots are refused unless the call is unbounded
// (danger-full-access), which the workspace alone bounds. A link lost while a
// change is in flight is ssh/outcome-unknown and is never retried.
package remotefs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"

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
// lexically cleaned, so ".." is resolved before the helper sees it. A relative
// path needs an absolute Dir, as for every provider (fs/invalid-path).
func remotePath(r wfs.Ref) (string, error) {
	p := r.Path
	if p == "" {
		return "", herr.New(wfs.CodeInvalidPath, "empty path")
	}
	if !isAbs(p) {
		if !isAbs(r.Dir) {
			return "", herr.Newf(wfs.CodeInvalidPath, "relative path %q needs an absolute directory", p)
		}
		p = r.Dir + "/" + p
	}
	return path.Clean(p), nil
}

// ended is fs/aborted or fs/timeout when ctx ended before the call was sent,
// so nothing was asked of the host.
func ended(ctx context.Context) error {
	switch err := ctx.Err(); {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		return herr.Wrap(wfs.CodeTimeout, err, "filesystem call timed out")
	default:
		return herr.Wrap(wfs.CodeAborted, err, "filesystem call aborted")
	}
}

// isAbs accepts the remote's POSIX form and, for a helper on the local
// machine (the fake host of the tests), the local form.
func isAbs(p string) bool { return path.IsAbs(p) || filepath.IsAbs(p) }

func (f *FS) target(canonical string) wfs.Target {
	return wfs.Target{Key: wfs.TargetKey("ssh://" + f.c.Config().Host + "/" + canonical), Display: canonical}
}

// Stat describes r on the host.
func (f *FS) Stat(ctx context.Context, r wfs.Ref) (wfs.Info, error) {
	if err := ended(ctx); err != nil {
		return wfs.Info{}, err
	}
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
	if err := ended(ctx); err != nil {
		return nil, false, err
	}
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

// roots resolves pol's write roots on the host, as the paths fenced with them
// are: each root to its canonical path, or the canonical path it would have when
// it does not exist yet (a change may create it). They are fenced with and sent
// along, so the helper confines the change to them and not just its workspace.
func (f *FS) roots(ctx context.Context, pol sandbox.Policy) (map[string]string, error) {
	out := map[string]string{}
	for _, r := range pol.WriteRoots() {
		s, err := f.c.Stat(ctx, ssh.StatParams{Path: r.Path})
		if err != nil {
			return nil, err
		}
		if s.Path != "" {
			out[r.Path] = s.Path
		}
	}
	return out, nil
}

// fence decides op on the canonical remote path p under pol, its write roots
// resolved by roots.
func fence(pol sandbox.Policy, roots map[string]string, op wfs.Op, p string) error {
	return wfs.FenceCanon(pol, op, p, func(root string) (string, error) {
		if c, ok := roots[root]; ok {
			return c, nil
		}
		return "", fmt.Errorf("%s cannot be resolved on the host", root)
	})
}

// unbounded reports whether pol names no write roots because it needs none.
func unbounded(pol sandbox.Policy) bool { return pol.Mode() == sandbox.DangerFullAccess }

// wireRoots is the resolved roots as WriteParams.Roots carries them.
func wireRoots(roots map[string]string) []string {
	out := make([]string, 0, len(roots))
	for _, c := range roots {
		out = append(out, c)
	}
	slices.Sort(out)
	return out
}

// wireGuard is g on the wire.
func wireGuard(g wfs.Guard) (ssh.Guard, error) {
	switch g := g.(type) {
	case nil:
		return ssh.Guard{}, nil
	case wfs.ReplaceIfVersion:
		w := ssh.Guard{Kind: ssh.GuardVersion, Meta: g.Version.Meta}
		if g.Version.HasDigest {
			w.Digest = hex.EncodeToString(g.Version.Digest[:])
		}
		return w, nil
	}
	switch g {
	case wfs.NoGuard:
		return ssh.Guard{}, nil
	case wfs.CreateIfAbsent:
		return ssh.Guard{Kind: ssh.GuardAbsent}, nil
	}
	return ssh.Guard{}, herr.Newf(wfs.CodeIO, "unknown guard %T", g)
}

// resolve stats r and fences op on its canonical path with roots.
func (f *FS) resolve(ctx context.Context, r wfs.Ref, op wfs.Op, pol sandbox.Policy, roots map[string]string) (wfs.Info, error) {
	in, err := f.Stat(ctx, r)
	if err != nil {
		return wfs.Info{}, err
	}
	return in, fence(pol, roots, op, in.Target.Display)
}

// policyRoots validates pol and resolves its write roots.
func (f *FS) policyRoots(ctx context.Context, pol sandbox.Policy) (map[string]string, error) {
	if err := ended(ctx); err != nil {
		return nil, err
	}
	if err := pol.Validate(); err != nil {
		return nil, err
	}
	return f.roots(ctx, pol)
}

// Write replaces or creates r on the host; the final link is followed.
func (f *FS) Write(ctx context.Context, r wfs.Ref, data []byte, g wfs.Guard, pol sandbox.Policy) (wfs.WriteOutcome, error) {
	r.NoFollowFinal = false
	roots, err := f.policyRoots(ctx, pol)
	if err != nil {
		return wfs.WriteOutcome{}, err
	}
	in, err := f.resolve(ctx, r, wfs.OpWrite, pol, roots)
	if err != nil {
		return wfs.WriteOutcome{}, err
	}
	// Data travels base64 in one message of at most MaxMessageBytes.
	if limit := f.c.Config().MaxMessageBytes/4*3 - 4096; len(data) > limit {
		return wfs.WriteOutcome{}, herr.Newf(wfs.CodeTooLarge, "%s: %d bytes is more than a remote write carries (%d)", in.Target.Display, len(data), limit)
	}
	wg, err := wireGuard(g)
	if err != nil {
		return wfs.WriteOutcome{}, err
	}
	res, err := f.c.Write(ctx, ssh.WriteParams{Path: in.Target.Display, Data: data, Guard: wg, Roots: wireRoots(roots), Unbounded: unbounded(pol)})
	if err != nil {
		return wfs.WriteOutcome{}, err
	}
	out := wfs.WriteOutcome{Target: f.target(res.Path), Created: res.Created, Version: wfs.Version{Meta: res.Meta, HasDigest: true}}
	out.Version.Digest = sha256.Sum256(data)
	if res.DurabilityUnknown != "" {
		out.DurabilityUnknown = herr.Newf(wfs.CodeIO, "write %s: %s", res.Path, res.DurabilityUnknown)
	}
	if res.Digest != hex.EncodeToString(out.Version.Digest[:]) {
		return out, herr.Newf(ssh.ReasonProtocol, "write %s: the helper's digest does not match the bytes sent", res.Path)
	}
	return out, nil
}

// Delete removes the file r on the host; a final link is removed, not followed.
func (f *FS) Delete(ctx context.Context, r wfs.Ref, g wfs.Guard, pol sandbox.Policy) (wfs.DeleteOutcome, error) {
	r.NoFollowFinal = true
	roots, err := f.policyRoots(ctx, pol)
	if err != nil {
		return wfs.DeleteOutcome{}, err
	}
	in, err := f.resolve(ctx, r, wfs.OpDelete, pol, roots)
	if err != nil {
		return wfs.DeleteOutcome{}, err
	}
	wg, err := wireGuard(g)
	if err != nil {
		return wfs.DeleteOutcome{}, err
	}
	res, err := f.c.Delete(ctx, ssh.DeleteParams{Path: in.Target.Display, Guard: wg, Roots: wireRoots(roots), Unbounded: unbounded(pol)})
	if err != nil {
		return wfs.DeleteOutcome{}, err
	}
	return wfs.DeleteOutcome{Target: f.target(res.Path), Existed: res.Existed}, nil
}

// Move renames src to dst on the host; both ends are fenced first.
func (f *FS) Move(ctx context.Context, src, dst wfs.Ref, o wfs.MoveOptions, pol sandbox.Policy) (wfs.MoveOutcome, error) {
	src.NoFollowFinal, dst.NoFollowFinal = true, true
	roots, err := f.policyRoots(ctx, pol)
	if err != nil {
		return wfs.MoveOutcome{}, err
	}
	from, err := f.resolve(ctx, src, wfs.OpMoveSource, pol, roots)
	if err != nil {
		return wfs.MoveOutcome{}, err
	}
	to, err := f.resolve(ctx, dst, wfs.OpMoveDestination, pol, roots)
	if err != nil {
		return wfs.MoveOutcome{}, err
	}
	fg, err := wireGuard(o.SourceGuard)
	if err != nil {
		return wfs.MoveOutcome{}, err
	}
	tg, err := wireGuard(o.DestinationGuard)
	if err != nil {
		return wfs.MoveOutcome{}, err
	}
	res, err := f.c.Move(ctx, ssh.MoveParams{From: from.Target.Display, To: to.Target.Display, Overwrite: o.Overwrite, FromGuard: fg, ToGuard: tg, Roots: wireRoots(roots), Unbounded: unbounded(pol)})
	if err != nil {
		return wfs.MoveOutcome{}, err
	}
	return wfs.MoveOutcome{Source: f.target(res.From), Destination: f.target(res.To), Replaced: res.Replaced}, nil
}
