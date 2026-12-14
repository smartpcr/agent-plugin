package translate

import (
	"context"
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

var errUnreadable = errors.New("the log cannot be read")

// unreadable is a session log whose reads fail; it counts what it appends.
type unreadable struct {
	session.ReadSession
	appended int
}

// Len claims one event, so a fold must read the log.
func (u *unreadable) Len() session.Offset { return 1 }

func (u *unreadable) Read(context.Context, session.Offset, int, ...session.ReadOption) ([]event.Event, error) {
	return nil, errUnreadable
}

func (u *unreadable) record(ctx context.Context, guard func(context.Context, session.ReadSession) error, ds ...event.Draft) (event.Seq, bool, error) {
	if guard != nil {
		if err := guard(ctx, u); err != nil {
			return 0, false, err
		}
	}
	u.appended += len(ds)
	return 1, true, nil
}

func (u *unreadable) requestFrom(event.Seq) (session.Request, error) {
	return session.Request{}, errUnreadable
}

func (u *unreadable) refresh(context.Context) error { return nil }

// A session that cannot be read before settling is not settled blind: settle
// returns the read failure and appends nothing.
//
//dsh:test DH-T-XMISC-2
func TestSettleSurfacesAFailedRead(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	s, err := New(reg, Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h, err := session.NewService(root, memstore.New(), session.Config{Folder: reg}).Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	u := &unreadable{ReadSession: h}
	err = s.settle(ctx, u, OutcomePayload{RequestSeq: 1, Outcome: OutcomeOK, Text: "x"})
	if !errors.Is(err, errUnreadable) {
		t.Fatalf("settle = %v, want the read failure", err)
	}
	if u.appended != 0 {
		t.Fatalf("settle appended %d events after a failed read", u.appended)
	}
}
