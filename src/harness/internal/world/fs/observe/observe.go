// Package observe is read-before-edit (C97, DH-D-FS-5, filesystem.md
// DH-ADR-FS-5): every observation the operation service reports (fs.Observed:
// a read, a write, a delete, both ends of a move, a read that found nothing) is
// appended to its session as the durable, log-only fs/observed event, and the
// fs.observations fold keeps, per file, the last of them. The optional policy,
// the operation service's ops.Precondition, answers from that fold: an edit, patch, delete
// or move of a file the session never saw is refused with fs/not-observed, one
// whose bytes changed since it was seen with fs/stale-version
// ("changed-since-read"), and a write over an existing file nobody read with
// fs/already-exists. An approved write without a guard of its own is handed
// the guard the provider enforces at publication (fs.CreateIfAbsent for an
// absent target, fs.ReplaceIfVersion of the observed version otherwise), so an
// outside writer racing the check is not overwritten. The policy ships off; the events are written either way,
// so turning it on mid-session works, and since the evidence is in the log it
// survives a restart and is inherited by a fork, where an inherited
// observation of a file that changed since is simply stale.
//
// An edit's or patch's own read (ops.Call.Intent) is not an observation: it is
// the tool's check, not the model having seen the file.
package observe

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// FoldKey is the key of the observations fold.
const FoldKey = "fs.observations"

// ObservedPayload is fs/observed: what one call saw of one file.
type ObservedPayload struct {
	// Key is the file's fs.TargetKey; Path its display path.
	Key  string `json:"key"`
	Path string `json:"path"`
	Op   fs.Op  `json:"op"`
	// Call is the tool call that made the observation; "" for a direct caller.
	Call string `json:"call,omitempty"`
	// Present is false when the file was absent.
	Present bool `json:"present"`
	// Meta is the provider's metadata token; Digest the hex SHA-256 of the
	// content when it was read or written whole.
	Meta   string `json:"meta,omitempty"`
	Digest string `json:"digest,omitempty"`
}

func validObserved(p ObservedPayload) error {
	switch {
	case p.Key == "" || p.Path == "":
		return fmt.Errorf("fs/observed: key and path are required")
	case p.Op == fs.OpEdit || p.Op == fs.OpPatch || p.Op == "":
		return fmt.Errorf("fs/observed: op %q is not an observation", p.Op)
	case !p.Present && (p.Meta != "" || p.Digest != ""):
		return fmt.Errorf("fs/observed: an absent file carries no version")
	}
	if p.Digest != "" {
		if b, err := hex.DecodeString(p.Digest); err != nil || len(b) != 32 {
			return fmt.Errorf("fs/observed: digest %q is not a hex SHA-256", p.Digest)
		}
	}
	return nil
}

// ObservedType is the durable, log-only event of one observation.
var ObservedType = event.MustDefine(event.Default(), event.Spec[ObservedPayload]{Name: "fs/observed", Version: 1, Validate: validObserved})

// Seen is the last observation of one file.
type Seen struct {
	Path    string `json:"path"`
	Present bool   `json:"present"`
	Meta    string `json:"meta,omitempty"`
	Digest  string `json:"digest,omitempty"`
}

// Version is the observed version.
func (s Seen) Version() fs.Version {
	v := fs.Version{Meta: s.Meta}
	if b, err := hex.DecodeString(s.Digest); err == nil && len(b) == 32 {
		copy(v.Digest[:], b)
		v.HasDigest = true
	}
	return v
}

// Observations is the fold's state: the last observation per fs.TargetKey.
type Observations struct {
	Files map[string]Seen `json:"files,omitempty"`
}

// FoldView is the fs.observations fold over fs/observed: each event replaces
// its file's entry. It is stored periodically, since it changes with every read.
func FoldView() views.Definition[Observations] {
	return views.Definition[Observations]{
		Key: FoldKey, Version: 1, Stored: true, Cadence: views.Periodic,
		Types: []string{ObservedType.Name()},
		Init:  func(session.Header) Observations { return Observations{} },
		Apply: func(o Observations, ev event.Event) (Observations, bool) {
			p, err := ObservedType.As(ev)
			if err != nil {
				return o, false
			}
			files := maps.Clone(o.Files)
			if files == nil {
				files = map[string]Seen{}
			}
			files[p.Key] = Seen{Path: p.Path, Present: p.Present, Meta: p.Meta, Digest: p.Digest}
			return Observations{Files: files}, true
		},
	}
}

// Sessions finds the live session a call names; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Reader is what the policy reads of the disk: the provider ops calls.
type Reader interface {
	Stat(ctx context.Context, r fs.Ref) (fs.Info, error)
	Open(ctx context.Context, r fs.Ref) (io.ReadCloser, fs.Info, error)
}

// Config configures the policy.
type Config struct {
	// Enabled turns the read-before-edit policy on (DH-ADR-FS-5: off by default).
	Enabled bool `json:"enabled,omitempty"`
}

// Service records observations and, when enabled, applies the policy.
type Service struct {
	reg      *views.Registry
	h        views.Handle[Observations]
	sessions Sessions
	seam     Reader
	enabled  atomic.Bool
}

// New registers the fold on reg. seam is the provider the policy compares the
// disk with: the one ops calls.
func New(reg *views.Registry, sessions Sessions, seam Reader, cfg Config) (*Service, error) {
	h, err := views.Ensure(reg, FoldView())
	if err != nil {
		return nil, err
	}
	s := &Service{reg: reg, h: h, sessions: sessions, seam: seam}
	s.enabled.Store(cfg.Enabled)
	return s, nil
}

// SetEnabled turns the policy on or off; observations are recorded either way.
func (s *Service) SetEnabled(on bool) { s.enabled.Store(on) }

// Enabled reports whether the policy is on.
func (s *Service) Enabled() bool { return s.enabled.Load() }

// Mount registers the recorder (fs.Observed) and provides the policy as the
// operation service's Precondition (ops.PreconditionKey), both effects of ctx.
func (s *Service) Mount(ctx *cordis.Context) error {
	if _, err := fs.Observed.On(ctx, func(_ *cordis.Context, o fs.Observation) error {
		return s.record(context.Background(), o)
	}); err != nil {
		return err
	}
	_, err := ops.PreconditionKey.Provide(ctx, ops.Precondition(s))
	return err
}

// Observations is the fold of the live session id as of its committed log.
func (s *Service) Observations(ctx context.Context, id session.ID) (Observations, error) {
	sess, ok := s.sessions.Get(id)
	if !ok {
		return Observations{}, fmt.Errorf("observe: session %s is not live", id)
	}
	return s.read(ctx, sess)
}

func (s *Service) read(ctx context.Context, sess session.Session) (Observations, error) {
	snap, err := s.reg.Read(ctx, sess, FoldKey)
	if err != nil {
		return Observations{}, err
	}
	return s.h.Get(snap)
}

func (s *Service) record(ctx context.Context, o fs.Observation) error {
	if o.Op == fs.OpEdit || o.Op == fs.OpPatch || o.Target.Key == "" {
		return nil
	}
	sess, ok := s.sessions.Get(o.Session)
	if !ok {
		return nil
	}
	p := ObservedPayload{Key: string(o.Target.Key), Path: o.Target.Display, Op: o.Op, Call: o.CallID, Present: o.Present}
	if o.Present {
		p.Meta = o.Version.Meta
		if o.Version.HasDigest {
			p.Digest = hex.EncodeToString(o.Version.Digest[:])
		}
	}
	d, err := ObservedType.Draft(p)
	if err != nil {
		return err
	}
	_, err = sess.Append(ctx, d)
	return err
}

// Guard is the policy (upstream's table, filesystem.md DH-D-FS-5) as the
// operation service's Precondition. A direct caller (no CallID) is the host,
// not the model, and is not judged; neither is a call of a session that is not
// live here. A mutation it admits publishes under a guard that holds what it
// checked: the caller's own guard when it has one (edit and apply_patch guard
// with the version they read), otherwise CreateIfAbsent for a file that was
// absent and ReplaceIfVersion with the observed version for one that was there.
// An outside writer after the check is then refused by the provider.
func (s *Service) Guard(ctx context.Context, m fs.Mutation, g fs.Guard) (fs.Guard, error) {
	if !s.enabled.Load() || m.CallID == "" {
		return g, nil
	}
	sess, live := s.sessions.Get(m.Session)
	if !live {
		return g, nil
	}
	judged, exists, seen, err := s.check(ctx, sess, m)
	if err != nil || !judged || (g != nil && g != fs.NoGuard) {
		return g, err
	}
	if !exists {
		return fs.CreateIfAbsent, nil
	}
	return fs.ReplaceIfVersion{Version: seen.Version()}, nil
}

// check judges m against the session's observations: judged is false for an
// op the table does not cover; exists is whether the target is there now.
func (s *Service) check(ctx context.Context, sess session.Session, m fs.Mutation) (judged, exists bool, seen Seen, err error) {
	obs, err := s.read(ctx, sess)
	if err != nil {
		return false, false, Seen{}, err
	}
	seen, ok := obs.Files[string(m.Target.Key)]
	cur, err := s.seam.Stat(ctx, fs.Ref{Path: m.Target.Display, NoFollowFinal: true})
	if err != nil {
		return false, false, Seen{}, err
	}
	path := m.Target.Display
	switch m.Op {
	case fs.OpEdit, fs.OpPatch, fs.OpDelete, fs.OpMoveSource:
		switch {
		case !ok:
			return true, cur.Exists, seen, herr.Newf(fs.CodeNotObserved, "%s was not read in this session; read it before you %s it", path, verb(m.Op))
		case !seen.Present && !cur.Exists:
			return true, false, seen, herr.Newf(fs.CodeNotFound, "%s did not exist when it was last read", path)
		}
	case fs.OpWrite, fs.OpMoveDestination:
		if !cur.Exists {
			return true, false, seen, nil
		}
		if !ok || !seen.Present {
			return true, true, seen, herr.Newf(fs.CodeAlreadyExists, "%s exists and was not read in this session; read it before you overwrite it", path)
		}
	default:
		return false, cur.Exists, seen, nil
	}
	fresh, err := s.fresh(ctx, seen, cur)
	if err != nil {
		return true, cur.Exists, seen, err
	}
	if !fresh {
		return true, cur.Exists, seen, herr.Newf(fs.CodeStaleVersion, "changed-since-read: %s changed since it was last read; read it again before you %s it", path, verb(m.Op))
	}
	return true, cur.Exists, seen, nil
}

// fresh reports whether the file as it is now is what was seen: equal metadata
// suffices; otherwise the content's digest decides, so a rewrite with the same
// bytes is not stale.
func (s *Service) fresh(ctx context.Context, seen Seen, cur fs.Info) (bool, error) {
	if !seen.Present || !cur.Exists {
		return seen.Present == cur.Exists, nil
	}
	v := seen.Version()
	if v.Meta != "" && v.Meta == cur.Version.Meta {
		return true, nil
	}
	if !v.HasDigest || cur.Type != fs.TypeFile {
		return false, nil
	}
	rc, in, err := s.seam.Open(ctx, fs.Ref{Path: cur.Target.Display, NoFollowFinal: true})
	if err != nil {
		return false, err
	}
	_, cerr := io.Copy(io.Discard, rc)
	_ = rc.Close()
	if cerr != nil {
		return false, cerr
	}
	return in.Version.HasDigest && in.Version.Digest == v.Digest, nil
}

func verb(op fs.Op) string {
	switch op {
	case fs.OpDelete:
		return "delete"
	case fs.OpMoveSource:
		return "move"
	case fs.OpWrite, fs.OpMoveDestination:
		return "overwrite"
	}
	return "edit"
}
