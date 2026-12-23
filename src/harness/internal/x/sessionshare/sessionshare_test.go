package sessionshare_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

var bg = context.Background()

const origin = "http://127.0.0.1:4100"

// openDB is the temp home's dsh.db, opened outside any bubble.
func openDB(t *testing.T) *sqlite.Store {
	t.Helper()
	s, err := sqlite.OpenHome(bg, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(bg) })
	return s
}

type peer struct {
	id string
	p  access.Principal
}

func (p peer) ID() string                  { return p.id }
func (p peer) Principal() access.Principal { return p.p }
func (p peer) Context() context.Context    { return bg }
func (p peer) FormToken() string           { return "" }

var (
	ownerPeer  = peer{id: "owner-1", p: access.OwnerPrincipal()}
	viewerPeer = peer{id: "viewer-1", p: access.Principal{Kind: sessionshare.PrincipalKind, ID: "x"}}
)

type transport struct {
	mode   listen.Mode
	secure bool
}

func (t transport) Mode() listen.Mode { return t.mode }
func (t transport) Secure() bool      { return t.secure }

func newRegistry(t *testing.T, db kv.DB, o sessionshare.Options) *sessionshare.Registry {
	t.Helper()
	if o.Origin == "" {
		o.Origin = origin
	}
	r, err := sessionshare.New(bg, db, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(bg) })
	return r
}

func create(t *testing.T, r *sessionshare.Registry, sid session.ID, lifetime time.Duration) (sessionshare.Share, string) {
	t.Helper()
	sh, inv, err := r.Create(bg, ownerPeer, sessionshare.CreateRequest{Session: sid, Label: "colleague", Lifetime: lifetime, Acknowledged: true})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(inv.URL())
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Scheme + "://" + u.Host + u.Path; got != origin+sessionshare.JoinPath {
		t.Fatalf("invitation link %q, want %q", got, origin+sessionshare.JoinPath)
	}
	return sh, u.Query().Get("invite")
}

func auditRow(t *testing.T, r *sessionshare.Registry, id sessionshare.ID) sessionshare.AuditRow {
	t.Helper()
	rows, err := r.Audit(bg)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Share == id {
			return row
		}
	}
	t.Fatalf("no audit row for share %s in %+v", id, rows)
	return sessionshare.AuditRow{}
}

func TestViewerRoleIsTheNamedOperationSet(t *testing.T) {
	role := sessionshare.ViewerRole()
	want := []string{"session.open", "session.history", "session.follow", "session.attachment", "share.status"}
	if role.Name != "share-viewer" || role.ResourceKind != access.ResourceSession || !slices.Equal(role.Actions, want) {
		t.Fatalf("ViewerRole() = %+v, want share-viewer on session with %v", role, want)
	}
	role.Actions[0] = "session.prompt"
	if got := sessionshare.ViewerRole().Actions[0]; got != "session.open" {
		t.Fatalf("ViewerRole shares its action slice: a caller's edit made it %q", got)
	}
	reader, _ := access.SessionRole("reader")
	for _, a := range want {
		if a != sessionshare.OpShareStatus && !slices.Contains(reader.Actions, a) {
			t.Errorf("viewer action %q is not a reader action", a)
		}
	}
}

// Scenario: Invite used once and expires.
func TestInviteUsedOnceAndExpires(t *testing.T) {
	db := openDB(t)
	clock.Run(t, func(t *testing.T) {
		r := newRegistry(t, db, sessionshare.Options{})
		sh, token := create(t, r, "s1", time.Hour)
		got, err := r.Redeem(bg, token)
		if err != nil {
			t.Fatalf("first redeem: %v", err)
		}
		if got.ID != sh.ID || got.State != sessionshare.Joined || got.Joined.IsZero() {
			t.Fatalf("first redeem answered %+v, want share %s joined", got, sh.ID)
		}
		if _, err := r.Redeem(bg, token); !errors.Is(err, sessionshare.ErrInvite) {
			t.Fatalf("second redeem: %v, want %v", err, sessionshare.ErrInvite)
		}
		if _, err := r.Redeem(bg, "not-a-token"); !errors.Is(err, sessionshare.ErrInvite) {
			t.Fatalf("unknown invitation: %v, want %v", err, sessionshare.ErrInvite)
		}
		if row := auditRow(t, r, sh.ID); row.Joined.IsZero() || !row.Open() {
			t.Fatalf("joined share's audit row %+v, want joined and open", row)
		}

		lapsing, late := create(t, r, "s2", time.Hour)
		done := r.Done(lapsing.ID)
		clock.Advance(15*time.Minute - time.Nanosecond)
		select {
		case <-done:
			t.Fatal("the share ended before its invitation lapsed")
		default:
		}
		clock.Advance(time.Nanosecond)
		if _, err := r.Redeem(bg, late); !errors.Is(err, sessionshare.ErrInvite) {
			t.Fatalf("redeem after 15 min: %v, want %v", err, sessionshare.ErrInvite)
		}
		<-done
		if row := auditRow(t, r, lapsing.ID); row.Reason != sessionshare.InviteLapsed || row.Open() || !row.Joined.IsZero() {
			t.Fatalf("lapsed share's audit row %+v, want ended %q and never joined", row, sessionshare.InviteLapsed)
		}
		if live := r.List(""); len(live) != 1 || live[0].ID != sh.ID {
			t.Fatalf("live shares %+v, want only the joined %s", live, sh.ID)
		}
	})
}

// Scenario: Share ends on time.
func TestShareEndsOnTime(t *testing.T) {
	db := openDB(t)
	clock.Run(t, func(t *testing.T) {
		var ended []sessionshare.Share
		r := newRegistry(t, db, sessionshare.Options{OnEnd: func(s sessionshare.Share) { ended = append(ended, s) }})
		svc := access.NewService(nil)
		if err := svc.RegisterPolicy(nil, sessionshare.PrincipalKind, r); err != nil {
			t.Fatal(err)
		}
		sh, token := create(t, r, "s1", r.Config().DefaultLifetime)
		if want := sh.Created.Add(time.Hour); !sh.Until.Equal(want) {
			t.Fatalf("Until %v, want the 1 h default %v", sh.Until, want)
		}
		viewer := sh.Principal()
		shared := access.Resource{Kind: access.ResourceSession, ID: "s1"}
		if svc.Allows(bg, viewer, "session.follow", shared) {
			t.Fatal("a viewer that has not joined is allowed to follow")
		}
		if _, err := r.Redeem(bg, token); err != nil {
			t.Fatal(err)
		}
		if !svc.Allows(bg, viewer, "session.follow", shared) {
			t.Fatal("the joined viewer may not follow the shared session")
		}
		stream := r.Done(sh.ID)

		clock.Advance(time.Hour - time.Nanosecond)
		select {
		case <-stream:
			t.Fatal("the viewer's stream closed before the share's hour")
		default:
		}
		clock.Advance(time.Nanosecond)
		select {
		case <-stream:
		default:
			t.Fatal("the viewer's stream is still open after 1 h")
		}
		if svc.Allows(bg, viewer, "session.follow", shared) {
			t.Fatal("the viewer may still follow after the share expired")
		}
		if len(ended) != 1 || ended[0].ID != sh.ID || ended[0].Ended != sessionshare.Expired {
			t.Fatalf("OnEnd saw %+v, want share %s ended %q", ended, sh.ID, sessionshare.Expired)
		}
		row := auditRow(t, r, sh.ID)
		if row.Reason != sessionshare.Expired || !row.Ended.Equal(sh.Until) || row.Label != "colleague" || row.Creator != ownerPeer.id {
			t.Fatalf("audit row %+v, want ended %q at %v by creator %q", row, sessionshare.Expired, sh.Until, ownerPeer.id)
		}
		if len(r.List("")) != 0 {
			t.Fatalf("live shares after expiry: %+v", r.List(""))
		}
	})
}

// sseWire is the page end of a viewer's event stream.
type sseWire struct{ testkit.Buffer }

func (*sseWire) Flush() error { return nil }

// At the cap of 8 a ninth share is refused by the cap and disturbs none of the 8
// viewers' open follow streams; each stream closes as revoked, and each share is
// recorded as expired, at the share's own end.
func TestShareCapLeavesTheLiveSharesAlone(t *testing.T) {
	db := openDB(t)
	clock.Run(t, func(t *testing.T) {
		svc := access.NewService(nil)
		// MaxAge is past the shares' hour, so nothing but a share's end closes a stream.
		hub := stream.New(stream.Options{Config: web.Config{MaxAge: 2 * time.Hour}, Access: svc})
		// The component's OnEnd: the hub rechecks a principal the access service invalidates.
		r := newRegistry(t, db, sessionshare.Options{OnEnd: func(sh sessionshare.Share) {
			p := sh.Principal()
			svc.Invalidate(&p)
			hub.Recheck(&p)
		}})
		if err := svc.RegisterPolicy(nil, sessionshare.PrincipalKind, r); err != nil {
			t.Fatal(err)
		}
		const limit = 8
		var streams []*stream.Connection
		var wires []*sseWire
		var shares []sessionshare.Share
		for range limit {
			sh, token := create(t, r, "s1", time.Hour)
			if _, err := r.Redeem(bg, token); err != nil {
				t.Fatal(err)
			}
			viewer, w := sh.Principal(), &sseWire{}
			c, err := hub.Connect(bg, stream.Request{Tab: hub.NewTab(viewer).ID(), Peer: string(sh.ID), Kind: stream.KindSession,
				Principal: viewer, Session: "s1", Access: access.On(access.Session("sid")), Action: "session.follow",
				Resources: []access.Resource{{Kind: access.ResourceSession, ID: "s1"}}, Writer: w})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(c.Close)
			shares, streams, wires = append(shares, sh), append(streams, c), append(wires, w)
		}
		live := r.List("")
		_, inv, err := r.Create(bg, ownerPeer, sessionshare.CreateRequest{Session: "s1", Lifetime: time.Hour, Acknowledged: true})
		if !herr.Has(err, sessionshare.ReasonLimit) || !inv.IsZero() || !strings.Contains(err.Error(), "8") {
			t.Fatalf("a ninth share: %v with a link %t, want %s naming the cap of 8", err, !inv.IsZero(), sessionshare.ReasonLimit)
		}
		if got := r.List(""); len(got) != limit || !reflect.DeepEqual(got, live) {
			t.Fatalf("live shares after the refusal: %+v, want them unchanged: %+v", got, live)
		}
		closed := func() (n int) {
			clock.Settle()
			for _, c := range streams {
				select {
				case <-c.Done():
					n++
				default:
				}
			}
			return n
		}
		if n := closed(); n != 0 {
			t.Fatalf("the refused ninth share closed %d of the viewers' streams", n)
		}
		wrote := make([]int, limit)
		for i, w := range wires {
			wrote[i] = len(w.String())
		}
		clock.Advance(time.Hour - time.Nanosecond)
		if n := closed(); n != 0 {
			t.Fatalf("%d viewers' streams closed before the hour", n)
		}
		for i, w := range wires {
			if len(w.String()) <= wrote[i] {
				t.Errorf("stream %d wrote nothing after the refusal, not even a heartbeat", i)
			}
		}
		clock.Advance(time.Nanosecond)
		if n := closed(); n != limit {
			t.Fatalf("%d of %d viewers' streams closed after the hour", n, limit)
		}
		for i, sh := range shares {
			if err := streams[i].Err(); !errors.Is(err, stream.ErrRevoked) || !strings.HasSuffix(wires[i].String(), "event: "+stream.EventRevoked+"\ndata: \n\n") {
				t.Errorf("stream %d ended with %v, want %v and the event %s last", i, err, stream.ErrRevoked, stream.EventRevoked)
			}
			if row := auditRow(t, r, sh.ID); row.Reason != sessionshare.Expired || !row.Ended.Equal(sh.Until) {
				t.Errorf("audit row %+v, want ended %q at %v", row, sessionshare.Expired, sh.Until)
			}
		}
	})
}

func TestCreateRefusals(t *testing.T) {
	db := openDB(t)
	clock.Run(t, func(t *testing.T) {
		r := newRegistry(t, db, sessionshare.Options{})
		ok := sessionshare.CreateRequest{Session: "s1", Lifetime: time.Hour, Acknowledged: true}
		cases := []struct {
			name string
			by   listen.Peer
			rq   func(sessionshare.CreateRequest) sessionshare.CreateRequest
			want herr.Reason
		}{
			{"non-owner peer", viewerPeer, nil, sessionshare.ReasonNotOwner},
			{"nil peer", nil, nil, sessionshare.ReasonNotOwner},
			{"no acknowledgement", ownerPeer, func(q sessionshare.CreateRequest) sessionshare.CreateRequest { q.Acknowledged = false; return q }, sessionshare.ReasonNotAcknowledged},
			{"no session", ownerPeer, func(q sessionshare.CreateRequest) sessionshare.CreateRequest { q.Session = ""; return q }, sessionshare.ReasonNoSession},
			{"zero lifetime", ownerPeer, func(q sessionshare.CreateRequest) sessionshare.CreateRequest { q.Lifetime = 0; return q }, sessionshare.ReasonInvalidLifetime},
			{"beyond 24 h", ownerPeer, func(q sessionshare.CreateRequest) sessionshare.CreateRequest {
				q.Lifetime = 24*time.Hour + time.Second
				return q
			}, sessionshare.ReasonInvalidLifetime},
		}
		for _, c := range cases {
			rq := ok
			if c.rq != nil {
				rq = c.rq(ok)
			}
			if _, inv, err := r.Create(bg, c.by, rq); !herr.Has(err, c.want) || !inv.IsZero() {
				t.Errorf("%s: %v with a link %t, want %s and no link", c.name, err, !inv.IsZero(), c.want)
			}
		}
		if _, _, err := r.Create(bg, ownerPeer, sessionshare.CreateRequest{Session: "s1", Lifetime: 24 * time.Hour, Acknowledged: true}); err != nil {
			t.Fatalf("a 24 h share: %v", err)
		}
		for i := 1; i < sessionshare.DefaultMaxShares; i++ {
			if _, _, err := r.Create(bg, ownerPeer, ok); err != nil {
				t.Fatalf("share %d of %d: %v", i+1, sessionshare.DefaultMaxShares, err)
			}
		}
		if _, _, err := r.Create(bg, ownerPeer, ok); !herr.Has(err, sessionshare.ReasonLimit) {
			t.Fatalf("share %d: %v, want %s", sessionshare.DefaultMaxShares+1, err, sessionshare.ReasonLimit)
		}
		if n, err := r.StopAll(bg, ownerPeer); err != nil || n != sessionshare.DefaultMaxShares {
			t.Fatalf("StopAll = %d, %v; want %d", n, err, sessionshare.DefaultMaxShares)
		}

		remote := newRegistry(t, db, sessionshare.Options{Origin: "http://10.0.0.5:4100", Transport: transport{mode: listen.Remote}})
		if _, _, err := remote.Create(bg, ownerPeer, ok); !herr.Has(err, sessionshare.ReasonInsecureListener) {
			t.Fatalf("remote listener without TLS: %v, want %s", err, sessionshare.ReasonInsecureListener)
		}
		tls := newRegistry(t, db, sessionshare.Options{Origin: "https://10.0.0.5:4100", Transport: transport{mode: listen.Remote, secure: true}})
		if _, _, err := tls.Create(bg, ownerPeer, ok); err != nil {
			t.Fatalf("remote listener with TLS: %v", err)
		}
	})
}

func TestRepeatedCreateAnswersTheFirstShare(t *testing.T) {
	db := openDB(t)
	clock.Run(t, func(t *testing.T) {
		r := newRegistry(t, db, sessionshare.Options{})
		rq := sessionshare.CreateRequest{Session: "s1", Lifetime: time.Hour, Acknowledged: true, RequestID: "rq-1"}
		first, inv, err := r.Create(bg, ownerPeer, rq)
		if err != nil || inv.IsZero() {
			t.Fatalf("first create: %v, link %t", err, !inv.IsZero())
		}
		again, inv2, err := r.Create(bg, ownerPeer, rq)
		if err != nil || again.ID != first.ID || !inv2.IsZero() {
			t.Fatalf("repeated create = %s, link %t, %v; want %s and no link", again.ID, !inv2.IsZero(), err, first.ID)
		}
		if n := len(r.List("s1")); n != 1 {
			t.Fatalf("%d shares of s1, want 1", n)
		}
	})
}

func TestInvitationPrintsRedacted(t *testing.T) {
	db := openDB(t)
	clock.Run(t, func(t *testing.T) {
		r := newRegistry(t, db, sessionshare.Options{})
		_, inv, err := r.Create(bg, ownerPeer, sessionshare.CreateRequest{Session: "s1", Lifetime: time.Hour, Acknowledged: true})
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(inv.URL())
		token := u.Query().Get("invite")
		if len(token) != 43 {
			t.Fatalf("invitation token of %d characters, want 32 bytes in raw URL base64 (43)", len(token))
		}
		js, _ := json.Marshal(struct{ I sessionshare.Invitation }{inv})
		var logged bytes.Buffer
		slog.New(slog.NewTextHandler(&logged, nil)).Info("created", "invite", inv)
		for _, s := range []string{fmt.Sprint(inv), fmt.Sprintf("%v %s %q %#v %+v", inv, inv, inv, inv, inv), string(js), logged.String()} {
			if strings.Contains(s, token) || !strings.Contains(s, herr.Redacted) {
				t.Errorf("%q shows the invitation or lacks %q", s, herr.Redacted)
			}
		}
		rows, err := r.Audit(bg)
		if err != nil {
			t.Fatal(err)
		}
		if raw, _ := json.Marshal(rows); strings.Contains(string(raw), token) {
			t.Fatalf("the audit table holds the invitation: %s", raw)
		}
	})
}

func TestViewerBindingIsOneSessionOnly(t *testing.T) {
	db := openDB(t)
	clock.Run(t, func(t *testing.T) {
		r := newRegistry(t, db, sessionshare.Options{})
		svc := access.NewService(nil)
		if err := svc.RegisterPolicy(nil, sessionshare.PrincipalKind, r); err != nil {
			t.Fatal(err)
		}
		sh, token := create(t, r, "s1", time.Hour)
		if _, err := r.Redeem(bg, token); err != nil {
			t.Fatal(err)
		}
		viewer := sh.Principal()
		shared := access.Resource{Kind: access.ResourceSession, ID: "s1"}
		other := access.Resource{Kind: access.ResourceSession, ID: "s2"}
		for _, a := range sessionshare.ViewerRole().Actions {
			if !svc.Allows(bg, viewer, a, shared) {
				t.Errorf("viewer refused %q on the shared session", a)
			}
			if svc.Allows(bg, viewer, a, other) {
				t.Errorf("viewer allowed %q on another session", a)
			}
		}
		for _, a := range []string{"session.prompt", "session.cancel", "session.upload", "session.complete", "session.rename", "file.list", "file.download", "stream.file"} {
			if svc.Allows(bg, viewer, a, shared) {
				t.Errorf("viewer allowed %q on the shared session", a)
			}
		}
		if svc.Allows(bg, access.Principal{Kind: sessionshare.PrincipalKind, ID: "unknown"}, "session.open", shared) {
			t.Error("a share-viewer of no live share is allowed")
		}
	})
}

func TestStopIsIdempotentAndRecordsTheActor(t *testing.T) {
	db := openDB(t)
	clock.Run(t, func(t *testing.T) {
		r := newRegistry(t, db, sessionshare.Options{})
		sh, token := create(t, r, "s1", time.Hour)
		if err := r.Stop(bg, viewerPeer, sh.ID); !herr.Has(err, sessionshare.ReasonNotOwner) {
			t.Fatalf("a viewer's stop: %v, want %s", err, sessionshare.ReasonNotOwner)
		}
		if err := r.Stop(bg, ownerPeer, sh.ID); err != nil {
			t.Fatal(err)
		}
		if err := r.Stop(bg, ownerPeer, sh.ID); err != nil {
			t.Fatalf("second stop: %v", err)
		}
		if _, err := r.Redeem(bg, token); !errors.Is(err, sessionshare.ErrInvite) {
			t.Fatalf("redeem of a stopped share: %v, want %v", err, sessionshare.ErrInvite)
		}
		if row := auditRow(t, r, sh.ID); row.Reason != sessionshare.Stopped || row.StoppedBy != ownerPeer.id {
			t.Fatalf("audit row %+v, want stopped by %q", row, ownerPeer.id)
		}
		if n, err := r.StopAll(bg, ownerPeer); err != nil || n != 0 {
			t.Fatalf("StopAll with none live = %d, %v", n, err)
		}
	})
}

func TestRestartClosesOpenRowsAsHostStopped(t *testing.T) {
	db := openDB(t)
	var id sessionshare.ID
	clock.Run(t, func(t *testing.T) {
		r, err := sessionshare.New(bg, db, sessionshare.Options{Origin: origin})
		if err != nil {
			t.Fatal(err)
		}
		sh, _ := create(t, r, "s1", time.Hour)
		id = sh.ID
		other, err := sessionshare.New(bg, db, sessionshare.Options{Origin: "http://127.0.0.1:4200"})
		if err != nil {
			t.Fatal(err)
		}
		if row := auditRow(t, other, id); !row.Open() {
			t.Fatalf("another listener closed this listener's row: %+v", row)
		}
		// The first registry is abandoned, as by a crash: its timers never fire
		// before the restart below.
		again := newRegistry(t, db, sessionshare.Options{Origin: origin})
		if row := auditRow(t, again, id); row.Reason != sessionshare.HostStopped || row.Open() {
			t.Fatalf("after restart the row is %+v, want ended %q", row, sessionshare.HostStopped)
		}
		if len(again.List("")) != 0 {
			t.Fatal("a share survived the restart")
		}
		_ = r.Close(bg)
		if row := auditRow(t, again, id); row.Reason != sessionshare.HostStopped {
			t.Fatalf("a late end rewrote the closed row: %+v", row)
		}
	})
}

func TestAuditTrimsOldestEndedRows(t *testing.T) {
	db := openDB(t)
	clock.Run(t, func(t *testing.T) {
		r := newRegistry(t, db, sessionshare.Options{Config: sessionshare.Config{AuditKept: 2}})
		var ids []sessionshare.ID
		for range 3 {
			sh, _ := create(t, r, "s1", time.Hour)
			ids = append(ids, sh.ID)
			if err := r.Stop(bg, ownerPeer, sh.ID); err != nil {
				t.Fatal(err)
			}
			clock.Advance(time.Second)
		}
		again := newRegistry(t, db, sessionshare.Options{Config: sessionshare.Config{AuditKept: 2}})
		rows, err := again.Audit(bg)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0].Share != ids[2] || rows[1].Share != ids[1] {
			t.Fatalf("rows after trim %+v, want the newest two of %v", rows, ids)
		}
	})
}

func TestConfigBounds(t *testing.T) {
	db := openDB(t)
	for _, c := range []sessionshare.Config{
		{MaxLifetime: 7*24*time.Hour + time.Second},
		{DefaultLifetime: 25 * time.Hour},
		{MaxShares: -1},
	} {
		if _, err := sessionshare.New(bg, db, sessionshare.Options{Origin: origin, Config: c}); !herr.Has(err, sessionshare.ReasonConfig) {
			t.Errorf("config %+v: %v, want %s", c, err, sessionshare.ReasonConfig)
		}
	}
	if _, err := sessionshare.New(bg, db, sessionshare.Options{}); !herr.Has(err, sessionshare.ReasonConfig) {
		t.Errorf("no origin: %v, want %s", err, sessionshare.ReasonConfig)
	}
	for _, r := range []herr.Reason{sessionshare.ReasonConfig, sessionshare.ReasonNotOwner, sessionshare.ReasonNotAcknowledged,
		sessionshare.ReasonInvalidLifetime, sessionshare.ReasonLimit, sessionshare.ReasonInsecureListener,
		sessionshare.ReasonNoSession, sessionshare.ReasonInvite, sessionshare.ReasonClosed} {
		if !r.Valid() {
			t.Errorf("reason %q is not <domain>/<reason>", r)
		}
	}
}

// faultDB fails every write while fail is set: the audit close of a share that
// ends then cannot be written.
type faultDB struct {
	kv.DB
	fail atomic.Bool
}

var errWrite = errors.New("injected write failure")

func (f *faultDB) WriteTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if f.fail.Load() {
		return errWrite
	}
	return f.DB.WriteTx(ctx, fn)
}

// The last share's audit close fails at expiry: the failure is reported, the
// close stays queued, and a stop-all with no share live writes it with the
// original reason; Close drains it too.
func TestFailedAuditCloseIsReportedAndRetried(t *testing.T) {
	db := &faultDB{DB: openDB(t)}
	clock.Run(t, func(t *testing.T) {
		var reported []error
		r := newRegistry(t, db, sessionshare.Options{OnError: func(err error) { reported = append(reported, err) }})
		sh, _ := create(t, r, "s1", time.Minute)
		db.fail.Store(true)
		clock.Advance(time.Minute)
		if len(reported) != 1 || !errors.Is(reported[0], errWrite) {
			t.Fatalf("OnError saw %v, want the injected write failure", reported)
		}
		if r.Unflushed() != 1 || !auditRow(t, r, sh.ID).Open() {
			t.Fatalf("after a failed close: %d queued, row %+v; want 1 queued and the row open", r.Unflushed(), auditRow(t, r, sh.ID))
		}
		if _, err := r.StopAll(bg, ownerPeer); !errors.Is(err, errWrite) {
			t.Fatalf("StopAll while writes fail = %v, want the injected failure", err)
		}
		db.fail.Store(false)
		if n, err := r.StopAll(bg, ownerPeer); n != 0 || err != nil {
			t.Fatalf("StopAll with no share live = %d, %v", n, err)
		}
		if row := auditRow(t, r, sh.ID); row.Reason != sessionshare.Expired || row.StoppedBy != "" || r.Unflushed() != 0 {
			t.Fatalf("after the retry: row %+v, %d queued; want ended %q, none queued", row, r.Unflushed(), sessionshare.Expired)
		}

		sh2, _ := create(t, r, "s2", time.Minute)
		db.fail.Store(true)
		if err := r.Stop(bg, ownerPeer, sh2.ID); !errors.Is(err, errWrite) {
			t.Fatalf("Stop while writes fail = %v", err)
		}
		db.fail.Store(false)
		if err := r.Close(bg); err != nil {
			t.Fatal(err)
		}
		if row := auditRow(t, r, sh2.ID); row.Reason != sessionshare.Stopped || row.StoppedBy != ownerPeer.id {
			t.Fatalf("Close did not write the queued stop: %+v", row)
		}
	})
}
