package sqlite_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// SeedAll stores what a Seed and an UpsertDerived of each session store, in
// one transaction: every session and its rows, or, when one session is
// refused, nothing at all.
func TestSeedAllStoresEverySessionOrNone(t *testing.T) {
	s := open(t, dbPath(t))
	recs := []store.Record{call(t, 0), call(t, 1)}
	rows := []store.Checkpoint{{Key: "view/x", StateVersion: 1, Seq: 1, State: `{"n":1}`}}
	seed := func(id string) sqlite.Seeded {
		return sqlite.Seeded{Header: store.Header{ID: id}, Records: recs, Rows: rows}
	}
	if err := s.SeedAll(bg, []sqlite.Seeded{seed("a"), seed("b")}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		r, err := s.OpenRead(bg, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		got, err := r.Read(bg, 0, 0, store.ReadOptions{})
		if err != nil || len(got) != len(recs) {
			t.Fatalf("%s: read %d records, %v; want %d", id, len(got), err, len(recs))
		}
		cps, err := r.Checkpoints(bg)
		if err != nil || len(cps) != 1 || cps[0].Key != "view/x" || cps[0].Seq != 1 || cps[0].State != `{"n":1}` {
			t.Fatalf("%s: rows %+v, %v; want %+v", id, cps, err, rows)
		}
		_ = r.Close(bg)
	}

	// "b" exists, so the batch is refused and "c" is not stored either.
	err := s.SeedAll(bg, []sqlite.Seeded{seed("c"), seed("b")})
	if codeOf(err) != store.CodeExists {
		t.Fatalf("seeding an existing session = %v, want %s", err, store.CodeExists)
	}
	if _, err := s.Stat(bg, "c"); codeOf(err) != store.CodeNotFound {
		t.Fatalf("a refused batch stored c: %v", err)
	}
	if err := s.SeedAll(bg, []sqlite.Seeded{{Header: store.Header{ID: "d"}, Rows: []store.Checkpoint{{Seq: 0}}}}); codeOf(err) != store.CodeInvalidBatch {
		t.Fatalf("a row without a key = %v, want %s", err, store.CodeInvalidBatch)
	}
}
