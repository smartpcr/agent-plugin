package hooks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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

// A project file that can no longer be read keeps guarding if it was approved, and
// is logged once if it was not.
func TestUnreadableProjectFile(t *testing.T) {
	for name, spoil := range map[string]func(path string) error{
		"not a regular file": func(path string) error { return os.Mkdir(path, 0o700) },
		"too large":          func(path string) error { return os.WriteFile(path, make([]byte, maxFile+1), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".codex", "hooks.json")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := spoil(path); err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			s := newSources(Config{DiscoverProject: true}, func(context.Context, Event) (facts, error) {
				return facts{cwd: root, root: root}, nil
			})
			ev := Event{Point: UserPromptSubmit, Session: "s"}

			for range 2 {
				if got := s.hooks(t.Context(), ev); len(got) != 0 {
					t.Errorf("never approved: hooks %+v", got)
				}
			}
			if n := strings.Count(log.String(), "could not be read"); n != 1 {
				t.Errorf("logged %d times, want 1: %s", n, log.String())
			}

			s.configure(Config{DiscoverProject: true, Trusted: []Trusted{{Path: path, SHA256: Digest(strings.Repeat("a", 64))}}})
			if got := s.hooks(t.Context(), ev); len(got) != 1 || got[0].Source != path || got[0].Broken == "" {
				t.Errorf("approved: hooks %+v, want one that cannot start", got)
			}
		})
	}
}
