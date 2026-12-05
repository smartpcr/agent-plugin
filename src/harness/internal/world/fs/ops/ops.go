// Package ops is the operation service of the filesystem seam (C32, DH-D-FS-4,
// filesystem.md sec. 6): the one caller that combines an fs.FS provider with a
// sandbox.Policy. Every tool reaches project files through it.
//
// For each call it takes the session from the Call and refuses a call without
// one, builds the Ref against the session's working directory, resolves the
// policy afresh (a mode change between two calls applies to the second), fences
// each target, emits fs.BeforeMutation, calls the provider with that policy and
// notifies fs.Observed. A read skips the policy and BeforeMutation. The roots and
// the mode come only from the resolver; ops has no configuration of its own.
//
// A call may carry an Intent (edit, patch): its reads are the tool's own check
// before it writes, reported with that op, and its writes reach BeforeMutation
// with that op, so the read-before-edit policy (world/fs/observe, DH-D-FS-5)
// tells an edit from a write and does not count an edit's own read as the
// model having seen the file.
package ops

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Key is the service ops provides.
var Key = cordis.NewServiceKey[*Service]("fs.ops")

// Call is who makes a call.
type Call struct {
	// Session is required: a call without one is refused (sandbox/unavailable).
	Session session.ID
	// CallID is the tool call, carried on the events; "" for a direct caller.
	CallID string
	// Mode is an approved explicit mode for this call; "" uses the session's.
	Mode sandbox.Mode
	// Roots are directories approved as extra write roots of this one call.
	Roots []string
	// Intent is what a tool does to the file with this call: fs.OpEdit or
	// fs.OpPatch for a read-modify-write; "" is the method's own op. Open
	// reports Intent as the Observation's Op and Write emits it as the
	// Mutation's Op.
	Intent fs.Op
}

// op is the call's Intent, or def when it has none.
func (c Call) op(def fs.Op) fs.Op {
	if c.Intent != "" {
		return c.Intent
	}
	return def
}

// Options are the collaborators of a Service besides the provider and resolver.
type Options struct {
	// Workdir supplies a session's working directory, the Dir of a relative
	// path whose Ref has none. nil leaves relative paths without a Dir, which
	// the provider refuses.
	Workdir workdir.Lookup
}

// Service is the operation service.
type Service struct {
	ctx      *cordis.Context
	provider fs.FS
	resolver sandbox.Resolver
	workdir  workdir.Lookup
}

// New returns the service dispatching its events on ctx.
func New(ctx *cordis.Context, provider fs.FS, resolver sandbox.Resolver, o Options) *Service {
	return &Service{ctx: ctx, provider: provider, resolver: resolver, workdir: o.Workdir}
}

// ref checks the session and gives a relative Path the session's directory.
func (s *Service) ref(c Call, r fs.Ref) (fs.Ref, error) {
	if c.Session == "" {
		return fs.Ref{}, herr.New(sandbox.CodeUnavailable, "a filesystem call needs a session")
	}
	if r.Dir != "" || filepath.IsAbs(r.Path) || s.workdir == nil {
		return r, nil
	}
	a, err := s.workdir.Access(c.Session)
	if err != nil {
		return fs.Ref{}, err
	}
	dir, err := a.Path()
	if err != nil {
		return fs.Ref{}, err
	}
	r.Dir = dir
	return r, nil
}

// policy resolves the policy of this one call.
func (s *Service) policy(ctx context.Context, c Call) (sandbox.Policy, error) {
	if s.resolver == nil {
		return sandbox.Policy{}, herr.New(sandbox.CodeUnavailable, "no policy resolver")
	}
	p, err := s.resolver.Resolve(ctx, sandbox.Request{Session: c.Session, Mode: c.Mode, Roots: c.Roots})
	if err != nil {
		return sandbox.Policy{}, err
	}
	return p, p.Validate()
}

// Outside is the directory a person would approve as an extra write root of the
// call when the session's policy is workspace-write and a write of r is outside
// its write roots. A write creates missing parents, so this is the nearest
// existing ancestor of r, and only when that is a real directory (not a
// symbolic link), as the resolver's root check demands of every root. It is ""
// when the write is allowed, refused for another reason, the mode is not
// workspace-write, or no ancestor qualifies (the call stays sandbox-denied).
func (s *Service) Outside(ctx context.Context, c Call, r fs.Ref) (string, error) {
	r, err := s.ref(c, r)
	if err != nil {
		return "", err
	}
	r.NoFollowFinal = false
	p, err := s.policy(ctx, c)
	if err != nil {
		return "", err
	}
	if p.Mode() != sandbox.WorkspaceWrite {
		return "", nil
	}
	if _, err := s.target(ctx, p, fs.OpWrite, r); herr.Kind(err) != fs.CodeSandboxDenied {
		return "", nil
	}
	in, err := s.provider.Stat(ctx, r)
	if err != nil {
		return "", err
	}
	return s.existingDir(ctx, filepath.Dir(in.Target.Display))
}

// existingDir walks up from dir to the nearest path that exists and returns it
// when it is a directory that is not a symbolic link, else "".
func (s *Service) existingDir(ctx context.Context, dir string) (string, error) {
	for {
		in, err := s.provider.Stat(ctx, fs.Ref{Path: dir, NoFollowFinal: true})
		if err != nil {
			return "", err
		}
		if in.Exists {
			if in.Type != fs.TypeDir {
				return "", nil
			}
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil
		}
		dir = parent
	}
}

// target resolves r through the provider; for a mutation the fence then judges
// the resolved path, each root resolved by the same provider, so a refused call
// emits nothing.
func (s *Service) target(ctx context.Context, p sandbox.Policy, op fs.Op, r fs.Ref) (fs.Target, error) {
	in, err := s.provider.Stat(ctx, r)
	if err != nil {
		return fs.Target{}, err
	}
	canon := func(root string) (string, error) {
		ri, err := s.provider.Stat(ctx, fs.Ref{Path: root})
		if err != nil {
			return "", err
		}
		return ri.Target.Display, nil
	}
	if err := fs.FenceCanon(p, op, in.Target.Display, canon); err != nil {
		return fs.Target{}, err
	}
	return in.Target, nil
}

// Precondition decides the guard a model call's mutation publishes under: given
// the mutation and the caller's guard it returns the guard the provider
// enforces when it publishes, or an error that refuses the mutation before
// BeforeMutation. The read-before-edit policy (world/fs/observe) is one: what it
// checked stays checked at publication, so an outside writer between the check
// and the write is caught by the provider, not lost.
type Precondition interface {
	Guard(ctx context.Context, m fs.Mutation, g fs.Guard) (fs.Guard, error)
}

// PreconditionKey is the Precondition ops consults, looked up at each call so
// the component that provides it may mount after fs.ops. None mounted: the
// caller's guard is used as it is.
var PreconditionKey = cordis.NewServiceKey[Precondition]("fs.ops.precondition")

// guard is g after the mounted Precondition, if any.
func (s *Service) guard(ctx context.Context, c Call, op fs.Op, t fs.Target, g fs.Guard) (fs.Guard, error) {
	pc, ok := PreconditionKey.Lookup(s.ctx)
	if !ok || pc == nil {
		return g, nil
	}
	return pc.Guard(ctx, fs.Mutation{Session: c.Session, CallID: c.CallID, Op: op, Target: t}, g)
}

// before emits BeforeMutation; a listener's error or panic stops the mutation.
func (s *Service) before(c Call, op fs.Op, t fs.Target) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = herr.Newf(fs.CodeAborted, "a %s listener panicked: %v", fs.BeforeMutation.Name(), v)
		}
	}()
	if err := fs.BeforeMutation.Emit(s.ctx, fs.Mutation{Session: c.Session, CallID: c.CallID, Op: op, Target: t}); err != nil {
		if herr.Kind(err) == "" {
			return herr.Wrap(fs.CodeAborted, err, fmt.Sprintf("%s refused the %s of %s", fs.BeforeMutation.Name(), op, t.Display))
		}
		return err
	}
	return nil
}

func (s *Service) observed(c Call, op fs.Op, t fs.Target, present bool, v fs.Version) {
	fs.Observed.Notify(s.ctx, fs.Observation{Session: c.Session, CallID: c.CallID, Op: op, Target: t, Present: present, Version: v})
}

// Stat resolves r for the session.
func (s *Service) Stat(ctx context.Context, c Call, r fs.Ref) (fs.Info, error) {
	r, err := s.ref(c, r)
	if err != nil {
		return fs.Info{}, err
	}
	return s.provider.Stat(ctx, r)
}

// Open opens r for reading and notifies Observed with the version read (or the
// absence of a missing file).
func (s *Service) Open(ctx context.Context, c Call, r fs.Ref) (io.ReadCloser, fs.Info, error) {
	r, err := s.ref(c, r)
	if err != nil {
		return nil, fs.Info{}, err
	}
	rc, in, err := s.provider.Open(ctx, r)
	if err != nil {
		if herr.Kind(err) == fs.CodeNotFound {
			if mi, serr := s.provider.Stat(ctx, r); serr == nil && !mi.Exists {
				s.observed(c, c.op(fs.OpRead), mi.Target, false, fs.Version{})
			}
		}
		return nil, fs.Info{}, err
	}
	s.observed(c, c.op(fs.OpRead), in.Target, true, in.Version)
	return rc, in, nil
}

// Peek opens r for reading as Open does but notifies nothing: a person's
// viewer reading a file must not count as the model having read it, so a
// later write's staleness check still asks the model to read it first. At most
// limit bytes are read when the provider can bound a read (fs.BoundedOpener);
// the Info's Size is the whole file's and its digest is set only when the
// whole file was read.
func (s *Service) Peek(ctx context.Context, c Call, r fs.Ref, limit int64) (io.ReadCloser, fs.Info, error) {
	r, err := s.ref(c, r)
	if err != nil {
		return nil, fs.Info{}, err
	}
	if b, ok := s.provider.(fs.BoundedOpener); ok {
		return b.OpenBounded(ctx, r, "", limit)
	}
	return s.provider.Open(ctx, r)
}

// ReadDir lists the directory r.
func (s *Service) ReadDir(ctx context.Context, c Call, r fs.Ref, limit int) ([]fs.DirEntry, bool, error) {
	r, err := s.ref(c, r)
	if err != nil {
		return nil, false, err
	}
	return s.provider.ReadDir(ctx, r, limit)
}

// Write replaces or creates r with data under the call's policy. A write always
// follows the final link, so the pre-fence and BeforeMutation see the file the
// provider changes, never the link naming it.
func (s *Service) Write(ctx context.Context, c Call, r fs.Ref, data []byte, g fs.Guard) (fs.WriteOutcome, error) {
	r, err := s.ref(c, r)
	if err != nil {
		return fs.WriteOutcome{}, err
	}
	r.NoFollowFinal = false
	p, err := s.policy(ctx, c)
	if err != nil {
		return fs.WriteOutcome{}, err
	}
	t, err := s.target(ctx, p, fs.OpWrite, r)
	if err != nil {
		return fs.WriteOutcome{}, err
	}
	if g, err = s.guard(ctx, c, c.op(fs.OpWrite), t, g); err != nil {
		return fs.WriteOutcome{}, err
	}
	if err := s.before(c, c.op(fs.OpWrite), t); err != nil {
		return fs.WriteOutcome{}, err
	}
	out, err := s.provider.Write(ctx, r, data, g, p)
	if err != nil {
		return fs.WriteOutcome{}, err
	}
	s.observed(c, fs.OpWrite, out.Target, true, out.Version)
	return out, nil
}

// Delete removes the file r (the final link itself, never its target).
func (s *Service) Delete(ctx context.Context, c Call, r fs.Ref, g fs.Guard) (fs.DeleteOutcome, error) {
	r, err := s.ref(c, r)
	if err != nil {
		return fs.DeleteOutcome{}, err
	}
	r.NoFollowFinal = true
	p, err := s.policy(ctx, c)
	if err != nil {
		return fs.DeleteOutcome{}, err
	}
	t, err := s.target(ctx, p, fs.OpDelete, r)
	if err != nil {
		return fs.DeleteOutcome{}, err
	}
	if g, err = s.guard(ctx, c, fs.OpDelete, t, g); err != nil {
		return fs.DeleteOutcome{}, err
	}
	if err := s.before(c, fs.OpDelete, t); err != nil {
		return fs.DeleteOutcome{}, err
	}
	out, err := s.provider.Delete(ctx, r, g, p)
	if err != nil {
		return fs.DeleteOutcome{}, err
	}
	s.observed(c, fs.OpDelete, out.Target, false, fs.Version{})
	return out, nil
}

// Move renames src to dst; both ends are fenced before either event is emitted.
func (s *Service) Move(ctx context.Context, c Call, src, dst fs.Ref, o fs.MoveOptions) (fs.MoveOutcome, error) {
	src, err := s.ref(c, src)
	if err != nil {
		return fs.MoveOutcome{}, err
	}
	if dst, err = s.ref(c, dst); err != nil {
		return fs.MoveOutcome{}, err
	}
	src.NoFollowFinal, dst.NoFollowFinal = true, true
	p, err := s.policy(ctx, c)
	if err != nil {
		return fs.MoveOutcome{}, err
	}
	st, err := s.target(ctx, p, fs.OpMoveSource, src)
	if err != nil {
		return fs.MoveOutcome{}, err
	}
	dt, err := s.target(ctx, p, fs.OpMoveDestination, dst)
	if err != nil {
		return fs.MoveOutcome{}, err
	}
	// The Precondition judges both ends; the guards it returns go to the
	// provider, which checks them under its lock just before the rename.
	if o.SourceGuard, err = s.guard(ctx, c, fs.OpMoveSource, st, o.SourceGuard); err != nil {
		return fs.MoveOutcome{}, err
	}
	if o.DestinationGuard, err = s.guard(ctx, c, fs.OpMoveDestination, dt, o.DestinationGuard); err != nil {
		return fs.MoveOutcome{}, err
	}
	if err := s.before(c, fs.OpMoveSource, st); err != nil {
		return fs.MoveOutcome{}, err
	}
	if err := s.before(c, fs.OpMoveDestination, dt); err != nil {
		return fs.MoveOutcome{}, err
	}
	out, err := s.provider.Move(ctx, src, dst, o, p)
	if err != nil {
		return fs.MoveOutcome{}, err
	}
	s.observed(c, fs.OpMoveSource, out.Source, false, fs.Version{})
	if in, err := s.provider.Stat(ctx, fs.Ref{Path: out.Destination.Display, NoFollowFinal: true}); err == nil && in.Exists {
		s.observed(c, fs.OpMoveDestination, out.Destination, true, in.Version)
	}
	return out, nil
}
