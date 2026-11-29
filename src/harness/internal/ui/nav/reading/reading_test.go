package reading_test

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav/reading"
)

// open is the reading store over the home's database, closed with the test.
func open(t *testing.T, path string) (*reading.Store, func()) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := reading.Open(ctx, db)
	if err != nil {
		_ = db.Close(ctx)
		t.Fatal(err)
	}
	return st, func() {
		if err := db.Close(ctx); err != nil {
			t.Error(err)
		}
	}
}

// Opening a session at seq 12 survives a reopen of the store; the session reads
// Unread once its log gains seq 13, and opening it again clears that (TC-13s).
func TestRecordsPersist(t *testing.T) {
	ctx := context.Background()
	path := temphome.New(t).DB()
	who := reading.Principal("owner", "")

	st, closeDB := open(t, path)
	if !st.Unread(who, "S", 13) {
		t.Error("a session never opened reads read")
	}
	if st.Unread(who, "S", 0) {
		t.Error("an empty session reads unread")
	}
	if err := st.Opened(ctx, who, "S", 12); err != nil {
		t.Fatal(err)
	}
	if st.Unread(who, "S", 13) {
		t.Error("head 13 (last seq 12) reads unread right after opening at 12")
	}
	closeDB()

	st, closeDB = open(t, path)
	defer closeDB()
	r, ok := st.Get(who, "S")
	if !ok || r != (reading.Record{Principal: who, Session: "S", Seq: 12}) {
		t.Fatalf("after reopen: %+v %v", r, ok)
	}
	if !st.Unread(who, "S", 14) {
		t.Error("S gained seq 13 but reads read")
	}
	if st.Unread(reading.Principal("guest", "g"), "S", 0) {
		t.Error("an empty session reads unread to another principal")
	}
	if err := st.Opened(ctx, who, "S", 13); err != nil {
		t.Fatal(err)
	}
	if st.Unread(who, "S", 14) {
		t.Error("S reads unread after opening it at 13")
	}
	// A record only moves forward.
	if err := st.Opened(ctx, who, "S", 5); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.Get(who, "S"); r.Seq != 13 {
		t.Errorf("an older open moved the record back to %d", r.Seq)
	}
}
