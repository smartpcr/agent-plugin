package storetest

import (
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// testRequests is DH-D-STORE-11 against a store with a request table: filing is
// deduplicated by id and kept in filing order, and a batch marks its requests
// applied in its own transaction, at most once: a second apply, or a batch
// applying a settled or unknown row, commits nothing.
func testRequests(t *testing.T, s store.Store) {
	rq, ok := s.(store.Requests)
	if !ok {
		t.Skipf("%T has no request table", s)
	}
	w := create(t, s, "s1", calls(t, 0, 2)...)
	defer closeOK(t, w)
	wantErr(t, "unknown session", rq.FileRequest(bg, store.Request{ID: "x", Session: "nope", Records: calls(t, 0, 1)}), store.ErrNotFound)
	for _, id := range []string{"r1", "r2", "r3"} {
		if err := rq.FileRequest(bg, store.Request{ID: id, Session: "s1", Kind: "tool/call", Requester: "b", Records: calls(t, 0, 2)}); err != nil {
			t.Fatalf("FileRequest(%s): %v", id, err)
		}
	}
	wantErr(t, "a second filing of r2", rq.FileRequest(bg, store.Request{ID: "r2", Session: "s1", Records: calls(t, 0, 1)}), store.ErrExists)
	pending := requests(t, rq, store.RequestPending)
	if len(pending) != 3 || pending[0].ID != "r1" || pending[2].ID != "r3" || len(pending[1].Records) != 2 || pending[1].Requester != "b" {
		t.Fatalf("pending requests = %+v", pending)
	}

	appendApply := func(first store.Seq, ids ...string) error {
		b := store.Batch{First: first, Records: calls(t, first, 2*len(ids))}
		for i, id := range ids {
			b.Applies = append(b.Applies, store.Apply{Request: id, Seq: first + store.Seq(2*i)})
		}
		return w.Append(bg, b)
	}
	if err := appendApply(2, "r1"); err != nil {
		t.Fatalf("applying r1: %v", err)
	}
	wantErr(t, "applying r1 again", appendApply(4, "r1"), store.ErrRequestSettled)
	wantErr(t, "applying r2 and r1 again", appendApply(4, "r2", "r1"), store.ErrRequestSettled)
	wantErr(t, "applying an unknown request", appendApply(4, "zz"), store.ErrRequestSettled)
	err := w.Append(bg, store.Batch{First: 4, Records: calls(t, 4, 1), Applies: []store.Apply{{Request: "r2", Seq: 9}}})
	wantErr(t, "an apply outside its batch", err, store.ErrInvalidBatch)
	if sum := stat(t, s, "s1"); sum.NextSeq != 4 {
		t.Fatalf("a refused apply wrote: NextSeq = %d", sum.NextSeq)
	}
	if err := rq.SettleRequest(bg, "r3", store.RequestExpired, "too old"); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "settling an applied request", rq.SettleRequest(bg, "r1", store.RequestRefused, "x"), store.ErrRequestSettled)
	wantErr(t, "applying an expired request", appendApply(4, "r3"), store.ErrRequestSettled)

	all := requests(t, rq, "")
	if len(all) != 3 {
		t.Fatalf("all requests = %+v", all)
	}
	if r := all[0]; r.State != store.RequestApplied || r.Seq != 2 || r.SettledAt.IsZero() {
		t.Fatalf("r1 = %+v, want applied at seq 2", r)
	}
	if r := all[1]; r.State != store.RequestPending {
		t.Fatalf("r2 = %+v, want pending: a refused batch must not mark it", r)
	}
	if r := all[2]; r.State != store.RequestExpired || r.Error != "too old" {
		t.Fatalf("r3 = %+v, want expired", r)
	}
	if err := appendApply(4, "r2"); err != nil {
		t.Fatalf("applying r2: %v", err)
	}
	if got := requests(t, rq, store.RequestApplied); len(got) != 2 || got[1].ID != "r2" || got[1].Seq != 4 {
		t.Fatalf("applied requests = %+v", got)
	}
	if r, err := rq.Request(bg, "r2"); err != nil || r.Session != "s1" || r.State != store.RequestApplied || r.Seq != 4 || len(r.Records) != 2 {
		t.Fatalf("Request(r2) = %+v, %v", r, err)
	}
	_, err = rq.Request(bg, "zz")
	wantErr(t, "an unknown request", err, store.ErrNotFound)

	// A deleted session's rows go with it: a session created again under its
	// id sees none of them, and the id can be filed again.
	w2 := create(t, s, "s2", calls(t, 0, 1)...)
	if err := rq.FileRequest(bg, store.Request{ID: "q1", Session: "s2", Records: calls(t, 0, 1)}); err != nil {
		t.Fatal(err)
	}
	// IfHeld files only while a live instance holds the session.
	if err := rq.FileRequest(bg, store.Request{ID: "q2", Session: "s2", Records: calls(t, 0, 1), IfHeld: true}); err != nil {
		t.Fatalf("an IfHeld filing on a held session: %v", err)
	}
	closeOK(t, w2)
	wantErr(t, "an IfHeld filing on a free session", rq.FileRequest(bg, store.Request{ID: "q3", Session: "s2", Records: calls(t, 0, 1), IfHeld: true}), store.ErrNotHeld)
	if _, err := rq.Request(bg, "q3"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a refused IfHeld filing left a row: %v", err)
	}
	if err := s.Delete(bg, "s2", store.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err = rq.Request(bg, "q1")
	wantErr(t, "a deleted session's request", err, store.ErrNotFound)
	w2 = create(t, s, "s2", calls(t, 0, 1)...)
	defer closeOK(t, w2)
	if got, err := rq.Requests(bg, "s2", ""); err != nil || len(got) != 0 {
		t.Fatalf("the recreated session has requests %+v, %v", got, err)
	}
	if err := rq.FileRequest(bg, store.Request{ID: "q1", Session: "s2", Records: calls(t, 0, 1)}); err != nil {
		t.Fatalf("filing q1 again after its session was deleted: %v", err)
	}
}

func requests(t *testing.T, rq store.Requests, state store.RequestState) []store.Request {
	t.Helper()
	out, err := rq.Requests(bg, "s1", state)
	if err != nil {
		t.Fatalf("Requests(%q): %v", state, err)
	}
	return out
}
