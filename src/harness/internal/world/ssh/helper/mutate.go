package helper

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// The mutations (fs.write, fs.delete, fs.move) are the remote half of the
// sandbox seam (DH-D-SANDBOX-9): whatever the host's fence decided, the helper
// applies each through the local provider (world/fs/local) under its own
// policy (world/sandbox/remote): workspace-write on the call's write roots as
// the host resolved them, narrowed to the workspace it resolved when it started. So the helper inherits that provider's guarantees:
// the root is opened component by component without following a link and with
// its identity checked, and is never resolved again (local.Options.FixedRoots),
// so a workspace, or a directory above it, swapped for a link later leaves the
// fence where it was; the guard is checked under the target's lock, shared by
// every helper of the install through the lock directory beside it
// (the account's default, or ssh.Config.Locks), a create never replaces and a replace re-checks the version just
// before it publishes. A helper started without a workspace refuses every
// mutation.

// pinWorkspace resolves the workspace once, when the helper starts, and issues
// the policy every mutation runs under; the zero Policy (and the reason) when
// there is none.
func pinWorkspace(ws string) (sandbox.Policy, error) {
	if ws == "" {
		return sandbox.Policy{}, herr.New(wfs.CodeSandboxDenied, "the helper has no workspace to confine changes to")
	}
	abs, err := filepath.Abs(ws)
	if err != nil {
		return sandbox.Policy{}, herr.Wrap(wfs.CodeSandboxDenied, err, "the remote workspace "+ws)
	}
	c, err := local.Canon(abs)
	if err != nil {
		return sandbox.Policy{}, herr.Wrap(wfs.CodeSandboxDenied, err, "the remote workspace "+ws+" cannot be resolved")
	}
	return remote.Workspace(filepath.Clean(c))
}

// newFiles is the provider the helper stats and changes files with, its locks
// in locks (ssh.Config.Locks; empty is the per-user default).
func newFiles(locks string) *local.FS {
	return local.NewWithOptions(local.Options{FixedRoots: true, LockDir: locks})
}

// policy is the policy of a mutation, or the reason the helper makes none.
func (s *server) policy() (sandbox.Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wsErr != nil {
		return sandbox.Policy{}, s.wsErr
	}
	return s.wsPol, nil
}

// policyFor is the policy of a mutation the host fenced with the write roots
// roots (canonical, as resolved on this machine): the workspace narrowed to
// them, each root inside the workspace kept, one containing it cut down to it,
// others dropped. So the helper never writes more widely than the call was
// granted: with fixed roots, a granted directory (existing or not) swapped for
// a link afterwards is refused rather than followed. Only an unbounded call
// (danger-full-access) gets the whole workspace; no roots otherwise refuse.
func (s *server) policyFor(roots []string, unbounded bool) (sandbox.Policy, error) {
	pol, err := s.policy()
	if err != nil || unbounded {
		return pol, err
	}
	keep, err := narrow(pol.WriteRoots()[0].Path, roots)
	if err != nil {
		return sandbox.Policy{}, err
	}
	return remote.Roots(keep...)
}

// narrow is roots inside the workspace ws: each root inside it kept, one
// containing it cut down to it, others dropped; none left is refused.
func narrow(ws string, roots []string) ([]string, error) {
	var keep []string
	for _, r := range roots {
		if !filepath.IsAbs(r) {
			continue
		}
		r = filepath.Clean(r)
		switch {
		case wfs.Within(ws, r):
		case wfs.Within(r, ws):
			r = ws
		default:
			continue
		}
		if !slices.Contains(keep, r) {
			keep = append(keep, r)
		}
	}
	if len(keep) == 0 {
		return nil, herr.Newf(wfs.CodeSandboxDenied, "none of the call's write roots is inside the remote workspace %s", ws)
	}
	return keep, nil
}

// pinned refuses a write root of a confined program that is, or sits below, a
// link inside the workspace ws: the backend grants a root by path, so a granted
// ws/allowed swapped for a link to ws/private or to a directory outside ws
// would otherwise move the grant there. Each component from ws down to the
// root must be a real directory; a missing tail is fine (nothing to follow,
// and the backend grants only what exists).
func pinned(ws string, roots []string) error {
	for _, r := range roots {
		rel, err := filepath.Rel(ws, r)
		if err != nil || rel == "." {
			continue
		}
		p := ws
		for _, c := range strings.Split(rel, string(filepath.Separator)) {
			p = filepath.Join(p, c)
			fi, err := os.Lstat(p)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return herr.Wrap(wfs.CodeIO, err, "check write root "+r)
			}
			if !fi.IsDir() {
				return herr.Newf(wfs.CodeSandboxDenied, "write root %s: %s is not a directory (a link or file in its place is refused)", r, p)
			}
		}
	}
	return nil
}

// ref is the remote path p (absolute, or relative to the workspace) as a Ref.
func (s *server) ref(p string, noFollow bool) (wfs.Ref, error) {
	q := s.path(p)
	if !filepath.IsAbs(q) {
		return wfs.Ref{}, herr.Newf(wfs.CodeInvalidPath, "%q is not an absolute remote path", p)
	}
	return wfs.Ref{Path: q, NoFollowFinal: noFollow}, nil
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

func (s *server) write(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.WriteParams](raw)
	if err != nil {
		return nil, err
	}
	pol, err := s.policyFor(p.Roots, p.Unbounded)
	if err != nil {
		return nil, err
	}
	r, err := s.ref(p.Path, false)
	if err != nil {
		return nil, err
	}
	g, err := fsGuard(p.Guard)
	if err != nil {
		return nil, err
	}
	out, err := s.files.Write(ctx, r, p.Data, g, pol)
	if err != nil {
		return nil, err
	}
	res := ssh.WriteResult{Path: out.Target.Display, Created: out.Created, Meta: out.Version.Meta, Digest: hex.EncodeToString(out.Version.Digest[:])}
	if out.DurabilityUnknown != nil {
		res.DurabilityUnknown = out.DurabilityUnknown.Error()
	}
	return res, nil
}

func (s *server) delete(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.DeleteParams](raw)
	if err != nil {
		return nil, err
	}
	pol, err := s.policyFor(p.Roots, p.Unbounded)
	if err != nil {
		return nil, err
	}
	r, err := s.ref(p.Path, true)
	if err != nil {
		return nil, err
	}
	g, err := fsGuard(p.Guard)
	if err != nil {
		return nil, err
	}
	out, err := s.files.Delete(ctx, r, g, pol)
	if err != nil {
		return nil, err
	}
	return ssh.DeleteResult{Path: out.Target.Display, Existed: out.Existed}, nil
}

func (s *server) move(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.MoveParams](raw)
	if err != nil {
		return nil, err
	}
	pol, err := s.policyFor(p.Roots, p.Unbounded)
	if err != nil {
		return nil, err
	}
	from, err := s.ref(p.From, true)
	if err != nil {
		return nil, err
	}
	to, err := s.ref(p.To, true)
	if err != nil {
		return nil, err
	}
	fg, err := fsGuard(p.FromGuard)
	if err != nil {
		return nil, err
	}
	tg, err := fsGuard(p.ToGuard)
	if err != nil {
		return nil, err
	}
	out, err := s.files.Move(ctx, from, to, wfs.MoveOptions{Overwrite: p.Overwrite, SourceGuard: fg, DestinationGuard: tg}, pol)
	if err != nil {
		return nil, err
	}
	return ssh.MoveResult{From: out.Source.Display, To: out.Destination.Display, Replaced: out.Replaced}, nil
}
