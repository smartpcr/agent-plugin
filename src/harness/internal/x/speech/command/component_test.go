package command_test

import (
	"os"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

// unused is a sandbox seam no test here confines anything with.
type unused struct{ sandbox.Service }

// Mounted, the entry registers its provider and records in a directory of its
// own, which goes with the entry; a refused entry leaves neither.
func TestMountedEntryRemovesItsRecordingDirectory(t *testing.T) {
	tmp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, tmp)
	}
	dirs := func() int {
		t.Helper()
		es, err := os.ReadDir(tmp)
		if err != nil {
			t.Fatal(err)
		}
		return len(es)
	}
	reg, err := core.New(core.Config{DefaultProvider: command.DefaultID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := testkit.Tree(t)
	deps, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := speech.Key.Provide(ctx, speech.Service(reg)); err != nil {
			return err
		}
		if _, err := sandbox.ResolverKey.Provide(ctx, sandbox.Resolver(&sandboxtest.Resolver{})); err != nil {
			return err
		}
		_, err := sandbox.ServiceKey.Provide(ctx, sandbox.Service(unused{}))
		return err
	})
	if err != nil || deps.Wait() != nil {
		t.Fatal(err, deps.Wait())
	}
	if f, err := root.Use(command.Component, command.Config{}); err == nil && f.Wait() == nil {
		t.Error("an entry with no command mounted")
	}
	if n := dirs(); n != 0 || len(reg.Catalog().Providers) != 0 {
		t.Fatalf("a refused entry left %d directories and %d providers", n, len(reg.Catalog().Providers))
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(command.Component, command.Config{Command: self, Args: []string{command.PlaceholderWAV}})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if n := dirs(); n != 1 || !reg.Catalog().Usable() {
		t.Fatalf("mounted: %d directories, catalogue %+v", n, reg.Catalog())
	}
	f.Dispose()
	if n := dirs(); n != 0 {
		t.Errorf("the removed entry left %d directories", n)
	}
	if _, err := reg.Transcribe(t.Context(), speech.Request{WAV: wave.Silence(time.Second)}); !herr.Has(err, speech.ReasonUnknownProvider) {
		t.Errorf("after the entry is removed: %v", err)
	}
}
