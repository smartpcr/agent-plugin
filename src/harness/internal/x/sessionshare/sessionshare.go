// Package sessionshare is x.session-share (C228, DH-D-XSHARE-1..3,
// docs/harness/areas/x-liveshare-webworker.md §6): an owner lets one invited
// browser watch one session, read-only, until a stated time.
//
// There is no relay (DH-ADR-37, DH-ADR-XSHARE-2): the viewer's browser is a client
// of the owner's own listener and the host opens no outbound connection for a
// share. A share is created only by an owner peer, for one session; its invitation
// is 32 random bytes, valid once and for InviteTTL. Redeeming it makes the viewer a
// peer of principal kind "share-viewer" whose only role is ViewerRole on the shared
// session, until the share ends. Live shares are held in memory only; each share
// has one audit row in the storage/kv namespace "session-share", which never holds
// the invitation or a cookie.
package sessionshare

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the catalogue name of the component.
const Name = "x.session-share"

// PrincipalKind is the kind of a viewer's principal; its ID is the share's ID.
const PrincipalKind = access.KindShareViewer

// RoleName is the name of the one role a viewer holds.
const RoleName = "share-viewer"

// Namespace is the audit table's storage/kv namespace.
const Namespace = "session-share"

// The viewer operations (architecture.md §3.4 rule 6, C242 rule 6): the named set
// a share-viewer principal may perform, on its one shared session, and nothing
// else. "session.attachment" serves a principal other than the owner only an
// upload a message of the shared session carried (sessions.Referenced); a
// staged upload never sent stays the owner's.
const (
	OpSessionOpen       = "session.open"
	OpSessionHistory    = "session.history"
	OpSessionFollow     = "session.follow"
	OpSessionAttachment = "session.attachment"
	OpShareStatus       = "share.status"
)

var viewerActions = []string{OpSessionOpen, OpSessionHistory, OpSessionFollow, OpSessionAttachment, OpShareStatus}

// ViewerRole is the share-viewer role: exactly the viewer operations on one
// session, a copy the caller may keep. No setting adds an action to it.
func ViewerRole() access.Role {
	return access.Role{Name: RoleName, ResourceKind: access.ResourceSession, Actions: slices.Clone(viewerActions)}
}

// Config is x.session-share's entry config, strictly decoded.
type Config struct {
	// DefaultLifetime is a share's lifetime when the owner chooses none.
	DefaultLifetime time.Duration `json:"defaultLifetime,omitempty"`
	// MaxLifetime caps every share's lifetime; at most MaxLifetimeCeiling.
	MaxLifetime time.Duration `json:"maxLifetime,omitempty"`
	// InviteTTL is how long an unredeemed invitation stays valid.
	InviteTTL time.Duration `json:"inviteTTL,omitempty"`
	// MaxShares is how many shares may be live on this host at once.
	MaxShares int `json:"maxShares,omitempty"`
	// AuditKept is how many audit rows are kept.
	AuditKept int `json:"auditKept,omitempty"`
}

// Defaults for the zero fields of Config, and the ceiling of MaxLifetime.
const (
	DefaultLifetime    = time.Hour
	DefaultMaxLifetime = 24 * time.Hour
	DefaultInviteTTL   = 15 * time.Minute
	DefaultMaxShares   = 8
	DefaultAuditKept   = 200
	MaxLifetimeCeiling = 7 * 24 * time.Hour
)

// withDefaults fills the zero fields of c and checks the result.
func (c Config) withDefaults() (Config, error) {
	if c.DefaultLifetime == 0 {
		c.DefaultLifetime = DefaultLifetime
	}
	if c.MaxLifetime == 0 {
		c.MaxLifetime = DefaultMaxLifetime
	}
	if c.InviteTTL == 0 {
		c.InviteTTL = DefaultInviteTTL
	}
	if c.MaxShares == 0 {
		c.MaxShares = DefaultMaxShares
	}
	if c.AuditKept == 0 {
		c.AuditKept = DefaultAuditKept
	}
	if c.MaxLifetime < 0 || c.MaxLifetime > MaxLifetimeCeiling || c.DefaultLifetime < 0 || c.DefaultLifetime > c.MaxLifetime ||
		c.InviteTTL < 0 || c.MaxShares < 0 || c.AuditKept < 0 {
		return Config{}, herr.Newf(ReasonConfig, "defaultLifetime %s, maxLifetime %s (at most %s), inviteTTL %s, maxShares %d and auditKept %d must be positive, with defaultLifetime within maxLifetime",
			c.DefaultLifetime, c.MaxLifetime, MaxLifetimeCeiling, c.InviteTTL, c.MaxShares, c.AuditKept)
	}
	return c, nil
}

// Reasons this package raises.
const (
	ReasonConfig           herr.Reason = "share/config"
	ReasonNotOwner         herr.Reason = "share/not-owner"
	ReasonNotAcknowledged  herr.Reason = "share/not-acknowledged"
	ReasonInvalidLifetime  herr.Reason = "share/invalid-lifetime"
	ReasonLimit            herr.Reason = "share/limit"
	ReasonInsecureListener herr.Reason = "share/insecure-listener"
	ReasonNoSession        herr.Reason = "share/no-session"
	ReasonInvite           herr.Reason = "share/invite"
	ReasonClosed           herr.Reason = "share/closed"
	ReasonElsewhere        herr.Reason = "share/elsewhere"
)

// ID names one share. It is the ID of the viewer's principal.
type ID string

// State is where a share is in its life.
type State string

// The states.
const (
	Invited State = "invited"
	Joined  State = "joined"
	Ended   State = "ended"
)

// EndReason is why a share ended.
type EndReason string

// The end reasons; each is recorded in the share's audit row.
const (
	Stopped      EndReason = "stopped"
	Expired      EndReason = "expired"
	InviteLapsed EndReason = "invite-lapsed"
	HostStopped  EndReason = "host-stopped"
	Unloaded     EndReason = "unloaded"
)

// Share is one share, a copy.
type Share struct {
	ID      ID         `json:"id"`
	Session session.ID `json:"session"`
	// Label is the owner's note of who was invited; shown, never verified.
	Label   string    `json:"label,omitempty"`
	Creator string    `json:"creator"`
	Created time.Time `json:"created"`
	// Until is when the share ends; always set.
	Until  time.Time `json:"until"`
	Joined time.Time `json:"joined,omitzero"`
	State  State     `json:"state"`
	Ended  EndReason `json:"ended,omitempty"`
}

// Principal is the viewer principal of s.
func (s Share) Principal() access.Principal {
	return access.Principal{Kind: PrincipalKind, ID: string(s.ID)}
}

// CreateRequest is the owner's create form.
type CreateRequest struct {
	Session session.ID
	Label   string
	// Lifetime is the share's lifetime, more than zero and at most
	// Config.MaxLifetime. There is no default here: zero is refused as
	// ReasonInvalidLifetime. Config.DefaultLifetime is only what the owner's form
	// starts with.
	Lifetime time.Duration
	// Acknowledged is the ticked acknowledgement under the exposure statement.
	Acknowledged bool
	// RequestID makes a repeated post answer the first share.
	RequestID string
}

// Invitation is the one-use link of a share. It prints "[redacted]" in every text,
// JSON and log form; URL is called once, by the create view. The zero Invitation
// is the answer to a repeated create: its link is not shown again.
type Invitation struct {
	url string
}

// URL is the invitation link, or "" for the zero Invitation.
func (i Invitation) URL() string { return i.url }

// IsZero reports whether i carries no link.
func (i Invitation) IsZero() bool { return i.url == "" }

// String implements fmt.Stringer.
func (Invitation) String() string { return herr.Redacted }

// GoString implements fmt.GoStringer.
func (Invitation) GoString() string { return herr.Redacted }

// Format implements fmt.Formatter for every verb.
func (Invitation) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, herr.Redacted) }

// MarshalText implements encoding.TextMarshaler.
func (Invitation) MarshalText() ([]byte, error) { return []byte(herr.Redacted), nil }

// MarshalJSON implements json.Marshaler.
func (Invitation) MarshalJSON() ([]byte, error) { return json.Marshal(herr.Redacted) }

// LogValue implements slog.LogValuer.
func (Invitation) LogValue() slog.Value { return slog.StringValue(herr.Redacted) }

// JoinPath is the exchange route's path; the invitation is its "invite" query
// parameter.
const JoinPath = "/share/join"
