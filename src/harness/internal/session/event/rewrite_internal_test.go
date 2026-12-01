package event

import "testing"

// DH-T-SESSION-15: a surface type cannot declare a rewrite.
func TestSurfaceTypeDeclaresNoRewrite(t *testing.T) {
	fn := func(Event, HistoryView, func(NodeRewrite) error) error { return nil }
	if err := checkRewrites(map[int]RewriteFunc{1: fn}, 1, true); err == nil {
		t.Fatal("a surface type declared a rewrite")
	}
	if err := checkRewrites(map[int]RewriteFunc{1: fn}, 1, false); err != nil {
		t.Fatalf("a log-only type's rewrite was refused: %v", err)
	}
}
