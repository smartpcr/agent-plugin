package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// The real-process installer proofs (P-27): the built dsh_testupdatekey binary,
// a temp-dir copy of it, the updatefeed feed, and a web host started from that
// copy. The host prints its launch link only on a terminal (host.launch), so
// the Linux proof starts it on a pseudo-terminal and reads its /about page; the
// Windows refusal proof observes it through `dsh status --json`.

// Releases N and N+1 of the process proofs.
const (
	procN    = "0.50.7"
	procNext = "0.50.8"
)

// procBuild is the dsh_testupdatekey build of ./cmd/dsh reporting version v
// (-X main.version, as a release is built); dshbin builds it once per test
// binary for each v.
func procBuild(t *testing.T, v string) string {
	t.Helper()
	flags := strings.TrimSpace(os.Getenv("GOFLAGS") + " -ldflags=-X=main.version=" + v)
	t.Setenv("GOFLAGS", flags)
	return dshbin.Path(t, "dsh_testupdatekey")
}

// procCopy copies the program at src into a temp dir of its own, as an
// installed dsh, and returns the copy's path.
func procCopy(t *testing.T, src string) string {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), filepath.Base(src))
	if err := os.WriteFile(exe, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

// procFeed serves release next, whose archive holds the program at bin.
func procFeed(t *testing.T, v updatefeed.Variant, next, bin string) *updatefeed.Feed {
	t.Helper()
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := updatefeed.Archive(runtime.GOOS, b)
	if err != nil {
		t.Fatal(err)
	}
	return updatefeed.New(t, updatefeed.Options{Version: next, Variant: v,
		Archives: map[string][]byte{runtime.GOOS + "/" + runtime.GOARCH: archive}})
}

// procUpdate runs `<exe> update --yes --json` against feed and returns its exit
// code and standard output.
func procUpdate(t *testing.T, exe string, feed *updatefeed.Feed) (int, string) {
	t.Helper()
	h, err := launcher.Run(t, 3*time.Minute, launcher.Program{
		Argv: []string{exe, "--home", t.TempDir(), "update", "--yes", "--json"},
		Env:  []string{FeedEnv + "=" + feed.Origin()},
	})
	if err != nil {
		t.Fatalf("dsh update: %v\nstderr:\n%s", err, h.Stderr.String())
	}
	return h.Process.ExitCode(), h.Stdout.String() + h.Stderr.String()
}

// procHome is a host home with a short path: the host's control socket lives
// under it, and a Unix socket path (Windows too) is limited to about 100 bytes,
// which a t.TempDir named after a long test exceeds. It is registered before
// the host, so it is removed after the host's tree stopped.
func procHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dshp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := procwait.Poll(ctx, func() bool { return os.RemoveAll(dir) == nil }); err != nil {
			t.Errorf("removing the host home %s: %v", dir, err)
		}
	})
	return dir
}

// Scenario "Tampered or foreign-key manifests refused": the built program,
// copied into a temp dir, refuses each release naming the failed check and
// leaves its own file unchanged.
func TestTheBuiltProgramRefusesAnUnverifiedRelease(t *testing.T) {
	n, next := procBuild(t, procN), procBuild(t, procNext)
	for _, v := range []updatefeed.Variant{updatefeed.Tampered, updatefeed.ForeignKey} {
		t.Run(v.String(), func(t *testing.T) {
			exe := procCopy(t, n)
			before := fileSum(t, exe)
			code, out := procUpdate(t, exe, procFeed(t, v, procNext, next))
			if code == 0 || !strings.Contains(out, string(update.ReasonSignature)) {
				t.Fatalf("exit %d, want a refusal naming %s:\n%s", code, update.ReasonSignature, out)
			}
			if fileSum(t, exe) != before {
				t.Fatal("the program file changed")
			}
			if _, err := os.Stat(exe + ".previous"); !os.IsNotExist(err) {
				t.Fatalf("a .previous file was left: %v", err)
			}
		})
	}
}
