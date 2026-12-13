// Package identity is the installation's anonymous identifier (DH-D-HUMAN-9,
// DH-ADR-HUMAN-12): one random UUID per home, kept in the kv namespace
// "identity" of the home database.
//
// A fresh home has none. Current reads it without creating it. Ensure creates it,
// in one kv transaction, only for a purpose whose setting the user turned on and
// while the sharing off-switch is not set; otherwise it fails with
// identity/not-enabled. Reset deletes it for every process on the home at once,
// so records sent before and after a reset cannot be joined. Recording feedback
// neither creates nor prints it.
package identity

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Namespace is the kv namespace that holds the identifier.
const Namespace = "identity"

// recordKey is the one key of the namespace.
const recordKey = "anonymous-user-id"

// ReasonNotEnabled is Ensure's refusal for a purpose that is off.
const ReasonNotEnabled herr.Reason = "identity/not-enabled"

// Key is the service key of the identity service (human.identity).
var Key = cordis.NewServiceKey[*Service]("human.identity")

// Purpose is a setting that may need the identifier.
type Purpose string

// The purposes that may create the identifier.
const (
	// PurposeSessionUpload is an authorised session upload (A06).
	PurposeSessionUpload Purpose = "session-upload"
	// PurposeInstallation is a route's Installation switch (DH-ADR-LLM-7).
	PurposeInstallation Purpose = "installation"
	// PurposeTelemetry is telemetry (A18).
	PurposeTelemetry Purpose = "telemetry"
	// PurposeAnalytics is product analytics (DH-D-HOST-6).
	PurposeAnalytics Purpose = "analytics"
)

// Gate says whether a purpose may create the identifier.
type Gate interface {
	// Enabled reports whether the user turned the purpose's setting on.
	Enabled(p Purpose) bool
	// Off reports whether the sharing off-switch is set.
	Off() bool
}

// record is the stored identifier.
type record struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
}

// Options configure a Service; zero fields take defaults.
type Options struct {
	Gate Gate             // nil refuses every Ensure
	Rand io.Reader        // nil is crypto/rand
	Now  func() time.Time // nil is time.Now
}

// Service is identity.Service over one home database.
type Service struct {
	ns   *kv.Namespace[record]
	gate Gate
	rand io.Reader
	now  func() time.Time
}

// Open opens the identity namespace of db.
func Open(ctx context.Context, db kv.DB, o Options) (*Service, error) {
	if o.Rand == nil {
		o.Rand = rand.Reader
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	ns, err := kv.Open(ctx, db, kv.Spec[record]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative, Now: o.Now})
	if err != nil {
		return nil, err
	}
	return &Service{ns: ns, gate: o.Gate, rand: o.Rand, now: o.Now}, nil
}

// Current is the identifier, reloaded from the database first so a reset by
// another process is seen; ok is false when the home has none. It never creates.
func (s *Service) Current(ctx context.Context) (id string, ok bool, err error) {
	if err := s.ns.Fresh(ctx); err != nil {
		return "", false, err
	}
	r, ok, err := s.ns.Get(recordKey)
	return r.ID, ok, err
}

// Ensure is the identifier, created for purpose p when the home has none. A
// purpose that is off, or the off-switch, fails with identity/not-enabled and
// creates nothing. Concurrent calls on one database return one value.
func (s *Service) Ensure(ctx context.Context, p Purpose) (string, error) {
	if s.gate == nil || s.gate.Off() {
		return "", herr.Newf(ReasonNotEnabled, "the installation identifier is not created for %s: sharing is off", p)
	}
	if !s.gate.Enabled(p) {
		return "", herr.Newf(ReasonNotEnabled, "the installation identifier is not created for %s: its setting is off", p)
	}
	var id string
	err := s.ns.Update(ctx, func(tx *kv.Txn[record]) error {
		r, ok, err := tx.Get(recordKey)
		if err != nil || ok {
			id = r.ID
			return err
		}
		if id, err = newUUID(s.rand); err != nil {
			return err
		}
		return tx.Put(recordKey, record{ID: id, Created: s.now().UTC()})
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// Reset deletes the identifier; the next Ensure mints a new one.
func (s *Service) Reset(ctx context.Context) error {
	return s.ns.Update(ctx, func(tx *kv.Txn[record]) error { return tx.Delete(recordKey) })
}

// newUUID is a random (version 4) UUID.
func newUUID(r io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", fmt.Errorf("identity: mint: %w", err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// SharingGate is the Gate over the sharing gate g: session upload, telemetry
// and analytics follow their sharing kinds, the Installation purpose follows installation (a
// route's switch; nil is off), and the off-switch is g's.
func SharingGate(g *sharing.Gate, installation func() bool) Gate {
	return sharingGate{g: g, installation: installation}
}

type sharingGate struct {
	g            *sharing.Gate
	installation func() bool
}

func (s sharingGate) Off() bool {
	off, _ := s.g.Off()
	return off
}

func (s sharingGate) Enabled(p Purpose) bool {
	var k sharing.Kind
	switch p {
	case PurposeInstallation:
		return s.installation != nil && s.installation()
	case PurposeSessionUpload:
		k = sharing.SessionUpload
	case PurposeTelemetry:
		k = sharing.Telemetry
	case PurposeAnalytics:
		k = sharing.Analytics
	default:
		return false
	}
	for _, st := range s.g.Senders() {
		if st.Kind == k {
			return st.State == sharing.StateOn
		}
	}
	return false
}
