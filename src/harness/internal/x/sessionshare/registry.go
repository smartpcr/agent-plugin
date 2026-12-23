package sessionshare

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Shares is the registry of live shares (architecture.md §5.1, C228). Only an owner
// peer creates or stops a share.
type Shares interface {
	// Create starts a share of one session and returns its invitation, whose link
	// is shown once.
	Create(ctx context.Context, by listen.Peer, rq CreateRequest) (Share, Invitation, error)
	// List is the live shares of one session; the zero id lists every live share
	// of this host.
	List(id session.ID) []Share
	// Stop ends one share; stopping an ended or unknown share does nothing.
	Stop(ctx context.Context, by listen.Peer, id ID) error
	// StopAll ends every live share and returns how many it ended.
	StopAll(ctx context.Context, by listen.Peer) (int, error)
}

// ErrInvite is every failed redemption: an unknown, used or lapsed invitation, or
// one whose share ended. The cases are not told apart.
var ErrInvite = herr.New(ReasonInvite, "the invitation is not valid")

// Transport is what Create asks of the listener: whether it is reachable from
// other machines, and whether it speaks TLS. *listen.Server is one.
type Transport interface {
	Mode() listen.Mode
	Secure() bool
}

// Options are what New needs besides the database.
type Options struct {
	Config Config
	// Origin is the listener's origin: the invitation link's base and the audit
	// rows' listener.
	Origin string
	// Transport is the listener's mode and TLS state; nil is a local listener.
	Transport Transport
	// OnEnd is told of each share that ended, after its audit row is closed (or
	// its close is queued for retry); nil is nothing.
	OnEnd func(Share)
	// OnError is told of an error no caller receives: a timer's end whose audit
	// close failed; nil is nothing.
	OnError func(error)
}

// Registry implements Shares and is the share-viewer access policy. Live shares
// are held in memory only.
type Registry struct {
	cfg   Config
	opts  Options
	audit *audit

	mu       sync.Mutex
	live     map[ID]*entry
	requests map[string]ID
	unclosed []AuditRow // ends whose audit close failed, retried at the next end
	closed   bool
}

type entry struct {
	share     Share
	invite    [sha256.Size]byte // SHA-256 of the invitation token
	spent     bool
	inviteEnd time.Time
	timers    []*time.Timer
	done      chan struct{}
	requestID string
}

var _ Shares = (*Registry)(nil)
var _ access.Policy = (*Registry)(nil)

// New opens the audit table in db, closes the rows this listener left open as
// HostStopped and trims the table to Config.AuditKept.
func New(ctx context.Context, db kv.DB, o Options) (*Registry, error) {
	cfg, err := o.Config.withDefaults()
	if err != nil {
		return nil, err
	}
	if o.Origin == "" {
		return nil, herr.New(ReasonConfig, "the listener's origin is required")
	}
	a, err := openAudit(ctx, db, cfg.AuditKept)
	if err != nil {
		return nil, err
	}
	if err := a.start(ctx, o.Origin, time.Now()); err != nil {
		return nil, err
	}
	o.Config = cfg
	return &Registry{cfg: cfg, opts: o, audit: a, live: map[ID]*entry{}, requests: map[string]ID{}}, nil
}

// Config is the registry's config with its defaults filled.
func (r *Registry) Config() Config { return r.cfg }

// local reports a listener only this machine reaches, so an invitation link works
// elsewhere only through a forward the operator set up.
func (r *Registry) local() bool {
	return r.opts.Transport == nil || r.opts.Transport.Mode() == listen.Local
}

func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return b, err
}

func owner(by listen.Peer) error {
	if by == nil || !by.Principal().IsOwner() {
		return herr.New(ReasonNotOwner, "only an owner peer creates or stops a share")
	}
	return nil
}

// Create implements Shares. It refuses a peer that is not the owner, a request
// without the acknowledgement or a session, a lifetime that is not positive or is
// beyond MaxLifetime, a share beyond MaxShares and a remote listener without TLS;
// a repeated RequestID answers the first share with the zero Invitation. The audit
// row is written before the share exists: a share that cannot be audited is not
// created.
func (r *Registry) Create(ctx context.Context, by listen.Peer, rq CreateRequest) (Share, Invitation, error) {
	if err := owner(by); err != nil {
		return Share{}, Invitation{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return Share{}, Invitation{}, herr.New(ReasonClosed, "sharing is unloading")
	}
	if rq.RequestID != "" {
		if id, ok := r.requests[rq.RequestID]; ok {
			if e := r.live[id]; e != nil {
				return e.share, Invitation{}, nil
			}
		}
	}
	switch {
	case !rq.Acknowledged:
		return Share{}, Invitation{}, herr.New(ReasonNotAcknowledged, "the exposure statement was not acknowledged")
	case rq.Session == "":
		return Share{}, Invitation{}, herr.New(ReasonNoSession, "a share names one session")
	case rq.Lifetime <= 0 || rq.Lifetime > r.cfg.MaxLifetime:
		return Share{}, Invitation{}, herr.Newf(ReasonInvalidLifetime, "lifetime %s is not within (0, %s]", rq.Lifetime, r.cfg.MaxLifetime)
	case len(r.live) >= r.cfg.MaxShares:
		return Share{}, Invitation{}, herr.Newf(ReasonLimit, "%d shares are live, the most this host allows", len(r.live))
	case r.opts.Transport != nil && r.opts.Transport.Mode() == listen.Remote && !r.opts.Transport.Secure():
		return Share{}, Invitation{}, herr.New(ReasonInsecureListener, "the listener is reachable from other machines without TLS")
	}
	idb, err := randomBytes(16)
	if err != nil {
		return Share{}, Invitation{}, err
	}
	tok, err := randomBytes(32)
	if err != nil {
		return Share{}, Invitation{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(tok)
	now := time.Now()
	sh := Share{ID: ID(hex.EncodeToString(idb)), Session: rq.Session, Label: rq.Label, Creator: by.ID(),
		Created: now, Until: now.Add(rq.Lifetime), State: Invited}
	row := AuditRow{Share: sh.ID, Session: sh.Session, Label: sh.Label, Creator: sh.Creator, Listener: r.opts.Origin,
		Created: sh.Created, Until: sh.Until}
	if err := r.audit.put(ctx, row); err != nil {
		return Share{}, Invitation{}, err
	}
	e := &entry{share: sh, invite: sha256.Sum256([]byte(token)), inviteEnd: now.Add(r.cfg.InviteTTL),
		done: make(chan struct{}), requestID: rq.RequestID}
	e.timers = append(e.timers, time.AfterFunc(rq.Lifetime, func() { r.timerEnd(sh.ID, Expired) }))
	if r.cfg.InviteTTL < rq.Lifetime {
		e.timers = append(e.timers, time.AfterFunc(r.cfg.InviteTTL, func() { r.lapse(sh.ID) }))
	}
	r.live[sh.ID] = e
	if rq.RequestID != "" {
		r.requests[rq.RequestID] = sh.ID
	}
	return sh, Invitation{url: r.opts.Origin + JoinPath + "?invite=" + url.QueryEscape(token)}, nil
}

// timerEnd ends id from a timer, reporting an audit failure to OnError.
func (r *Registry) timerEnd(id ID, reason EndReason) {
	if _, err := r.end(context.Background(), id, reason, ""); err != nil && r.opts.OnError != nil {
		r.opts.OnError(err)
	}
}

// lapse ends id as InviteLapsed when its invitation was never redeemed.
func (r *Registry) lapse(id ID) {
	r.mu.Lock()
	e := r.live[id]
	unjoined := e != nil && e.share.State == Invited
	r.mu.Unlock()
	if unjoined {
		r.timerEnd(id, InviteLapsed)
	}
}

// Redeem spends an invitation and returns its share, now joined. The token is
// compared in constant time and is spent whether or not it was still valid, so it
// works once; every failure is ErrInvite.
func (r *Registry) Redeem(ctx context.Context, token string) (Share, error) {
	h := sha256.Sum256([]byte(token))
	now := time.Now()
	r.mu.Lock()
	var hit *entry
	for _, e := range r.live {
		if subtle.ConstantTimeCompare(e.invite[:], h[:]) == 1 {
			hit = e
		}
	}
	if hit == nil || hit.spent {
		r.mu.Unlock()
		return Share{}, ErrInvite
	}
	hit.spent = true
	if hit.share.State != Invited || !now.Before(hit.inviteEnd) || !now.Before(hit.share.Until) {
		r.mu.Unlock()
		return Share{}, ErrInvite
	}
	hit.share.State, hit.share.Joined = Joined, now
	sh := hit.share
	r.mu.Unlock()
	if err := r.audit.edit(ctx, auditOf(sh, r.opts.Origin), func(a *AuditRow) { a.Joined = now }); err != nil {
		r.end(context.Background(), sh.ID, Stopped, "")
		return Share{}, err
	}
	return sh, nil
}

func auditOf(sh Share, listener string) AuditRow {
	return AuditRow{Share: sh.ID, Session: sh.Session, Label: sh.Label, Creator: sh.Creator, Listener: listener,
		Created: sh.Created, Until: sh.Until, Joined: sh.Joined}
}

// Bindings implements access.Policy: a share-viewer principal holds the viewer
// role on its one shared session, until the share ends, once it joined.
func (r *Registry) Bindings(p access.Principal) []access.Binding {
	if p.Kind != PrincipalKind {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.live[ID(p.ID)]
	if e == nil || e.share.State != Joined {
		return nil
	}
	return []access.Binding{{Role: ViewerRole(), Resource: access.Resource{Kind: access.ResourceSession, ID: string(e.share.Session)}, Until: e.share.Until}}
}

// List implements Shares, oldest first.
func (r *Registry) List(id session.ID) []Share {
	r.mu.Lock()
	out := make([]Share, 0, len(r.live))
	for _, e := range r.live {
		if id == "" || e.share.Session == id {
			out = append(out, e.share)
		}
	}
	r.mu.Unlock()
	slices.SortFunc(out, func(x, y Share) int { return cmp.Or(x.Created.Compare(y.Created), cmp.Compare(x.ID, y.ID)) })
	return out
}

// Done is closed when the share ends; for an unknown or ended share it is closed
// already.
func (r *Registry) Done(id ID) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.live[id]; e != nil {
		return e.done
	}
	c := make(chan struct{})
	close(c)
	return c
}

// Stop implements Shares.
func (r *Registry) Stop(ctx context.Context, by listen.Peer, id ID) error {
	if err := owner(by); err != nil {
		return err
	}
	_, err := r.end(ctx, id, Stopped, by.ID())
	return err
}

// StopAll implements Shares.
func (r *Registry) StopAll(ctx context.Context, by listen.Peer) (int, error) {
	if err := owner(by); err != nil {
		return 0, err
	}
	n, err := r.endAll(ctx, Stopped, by.ID())
	return n, errors.Join(err, r.Flush(ctx))
}

// Close ends every live share as Unloaded, writes every queued audit close and
// refuses later creates.
func (r *Registry) Close(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	_, err := r.endAll(ctx, Unloaded, "")
	return errors.Join(err, r.Flush(ctx))
}

func (r *Registry) endAll(ctx context.Context, reason EndReason, actor string) (int, error) {
	r.mu.Lock()
	ids := make([]ID, 0, len(r.live))
	for id := range r.live {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	slices.Sort(ids)
	n := 0
	var errs []error
	for _, id := range ids {
		ok, err := r.end(ctx, id, reason, actor)
		if ok {
			n++
		}
		errs = append(errs, err)
	}
	return n, errors.Join(errs...)
}

// end ends id for reason: it leaves the registry at once (so every later decision
// denies), its timers stop, Done closes, the audit row closes and OnEnd is told.
// An audit close that fails is queued and retried at the next end; the share has
// ended in memory either way. It reports whether id was live.
func (r *Registry) end(ctx context.Context, id ID, reason EndReason, actor string) (bool, error) {
	now := time.Now()
	r.mu.Lock()
	e := r.live[id]
	if e == nil {
		r.mu.Unlock()
		return false, nil
	}
	delete(r.live, id)
	if e.requestID != "" && r.requests[e.requestID] == id {
		delete(r.requests, e.requestID)
	}
	for _, t := range e.timers {
		t.Stop()
	}
	close(e.done)
	e.share.State, e.share.Ended = Ended, reason
	sh := e.share
	r.unclosed = append(r.unclosed, AuditRow{Share: sh.ID, Session: sh.Session, Label: sh.Label, Creator: sh.Creator,
		Listener: r.opts.Origin, Created: sh.Created, Until: sh.Until, Joined: sh.Joined, Ended: now, Reason: reason, StoppedBy: actor})
	r.mu.Unlock()

	err := r.Flush(ctx)
	if r.opts.OnEnd != nil {
		r.opts.OnEnd(sh)
	}
	return true, err
}

// Flush writes every queued audit close: the ends whose close failed before. A
// close that fails again stays queued, and Flush returns its error. Each end and
// Close flush; the owner's stop-all flushes even with no share live.
func (r *Registry) Flush(ctx context.Context) error {
	r.mu.Lock()
	pending := r.unclosed
	r.unclosed = nil
	r.mu.Unlock()
	var failed []AuditRow
	var errs []error
	for _, row := range pending {
		err := r.audit.edit(ctx, row, func(a *AuditRow) {
			if a.Open() {
				a.Joined, a.Ended, a.Reason, a.StoppedBy = row.Joined, row.Ended, row.Reason, row.StoppedBy
			}
		})
		if err != nil {
			failed = append(failed, row)
			errs = append(errs, err)
		}
	}
	if len(failed) > 0 {
		r.mu.Lock()
		r.unclosed = append(failed, r.unclosed...)
		r.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Unflushed is the number of ended shares whose audit close is still queued.
func (r *Registry) Unflushed() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.unclosed)
}

// Audit is every audit row, newest first, read fresh from the database.
func (r *Registry) Audit(ctx context.Context) ([]AuditRow, error) { return r.audit.rows(ctx) }

// Elsewhere are id's shares another host process on the same home holds: audit
// rows of another listener that record no end and whose Until has not passed.
// This process cannot stop them; the owner sees them read-only. An empty id is
// every session.
func (r *Registry) Elsewhere(ctx context.Context, id session.ID) ([]AuditRow, error) {
	rows, err := r.audit.rows(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var out []AuditRow
	for _, a := range rows {
		if (id == "" || a.Session == id) && a.Open() && a.Listener != r.opts.Origin && now.Before(a.Until) {
			out = append(out, a)
		}
	}
	return out, nil
}
