package search

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/corpus"
)

// The generated deepseek-harness tree (K18) is written once per test binary and
// shared by the budget and differential tests: writing and first-reading
// 22,247 files takes about a minute on a Windows host.
var generated struct {
	once  sync.Once
	dir   string
	shape *corpus.TreeShape
	stats corpus.TreeStats
	err   error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if generated.dir != "" {
		os.RemoveAll(generated.dir)
	}
	os.Exit(code)
}

// generatedTree returns the directory holding the generated tree, its shape and
// what the generator wrote.
func generatedTree(t *testing.T) (string, *corpus.TreeShape, corpus.TreeStats) {
	t.Helper()
	generated.once.Do(func() {
		g := &generated
		if g.shape, g.err = corpus.DeepseekHarness(); g.err != nil {
			return
		}
		if g.dir, g.err = os.MkdirTemp("", "search-corpus-"); g.err != nil {
			return
		}
		start := time.Now()
		if g.stats, g.err = corpus.WriteTree(g.dir, g.shape); g.err != nil {
			return
		}
		t.Logf("tree: %d files (%d hidden), %d dirs, %d lines, %d bytes, written in %v",
			g.stats.Files, g.stats.HiddenFiles, g.stats.Dirs, g.stats.Lines, g.stats.Bytes, time.Since(start))
		start = time.Now()
		g.err = warmTree(g.dir)
		t.Logf("tree read once in %v", time.Since(start))
	})
	if generated.err != nil {
		t.Fatal(generated.err)
	}
	return generated.dir, generated.shape, generated.stats
}
