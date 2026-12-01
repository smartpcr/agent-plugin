package transcript

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// The stage of a spill refuses a node named twice, applies nothing until
// Commit, and Discard drops what it holds.
func TestSpillStagesRewrites(t *testing.T) {
	ctx := context.Background()
	sc, err := sqlite.OpenScratch(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	s, err := newSpill(ctx, sc.DB(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for seq := range 3 {
		if err := s.Put(ctx, surface.Row{Ord: event.Seq(seq), Seq: event.Seq(seq), Type: "user/message", Role: "user"}); err != nil {
			t.Fatal(err)
		}
	}
	stage := func(seq event.Seq, msg string) bool {
		t.Helper()
		ok, err := s.Stage(ctx, seq, msg)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	rows := func() []surface.Row {
		t.Helper()
		rs, err := s.Rows(ctx, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	if !stage(1, "a") || stage(1, "b") {
		t.Fatal("a node staged twice was accepted")
	}
	if rs := rows(); rs[1].Msg != "" || rs[1].Rev != 0 {
		t.Fatalf("staged content applied before Commit: %+v", rs[1])
	}
	if err := s.Discard(ctx); err != nil {
		t.Fatal(err)
	}
	if !stage(1, "c") || !stage(2, "d") {
		t.Fatal("Discard kept what was staged")
	}
	if err := s.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rs := rows()
	if rs[0].Msg != "" || rs[0].Rev != 0 || rs[1].Msg != "c" || rs[1].Rev != 1 || rs[2].Msg != "d" || rs[2].Rev != 1 {
		t.Fatalf("after Commit: %+v", rs)
	}
	if !stage(1, "e") {
		t.Fatal("Commit kept what was staged")
	}
	if err := s.drop(ctx); err != nil {
		t.Fatal(err)
	}
}
