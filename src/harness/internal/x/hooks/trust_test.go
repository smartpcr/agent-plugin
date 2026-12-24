package hooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// An approval while the file is removed and replaced is stored for the asked
// digest or refused; it never fails in another way.
func TestTrustWhileTheFileChanges(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	good := []byte(`{"hooks":{}}`)
	sum := sha256.Sum256(good)
	digest := Digest(hex.EncodeToString(sum[:]))
	stored := 0
	s := &service{sources: newSources(Config{DiscoverProject: true}, nil), store: func(_ context.Context, all []Trusted) error {
		stored++
		if len(all) != 1 || all[0] != (Trusted{Path: path, SHA256: digest}) {
			t.Errorf("stored %+v", all)
		}
		return nil
	}}
	s.roots[root] = true

	if err := s.Trust(t.Context(), path, digest); !herr.Has(err, CodeTrust) {
		t.Errorf("a missing file: %v", err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			// A failed step (the file is open, or already gone) leaves the last state.
			if i%2 == 0 {
				_ = os.WriteFile(path, [][]byte{good, []byte("{}")}[i/2%2], 0o600)
			} else {
				_ = os.Remove(path)
			}
		}
	})
	for range 2000 {
		if err := s.Trust(t.Context(), path, digest); err != nil && !herr.Has(err, CodeTrust) {
			t.Errorf("%v", err)
		}
	}
	close(stop)
	wg.Wait()
	if err := os.WriteFile(path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	stored = 0
	if err := s.Trust(t.Context(), path, digest); err != nil || stored != 1 {
		t.Errorf("the approved bytes: %v, stored %d times", err, stored)
	}
}
