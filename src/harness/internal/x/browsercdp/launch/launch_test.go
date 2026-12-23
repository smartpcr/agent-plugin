package launch

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// died leaves a root under run as a host that died does: its lock free, one
// profile owned by pid.
func died(t *testing.T, run string, pid int, start string) string {
	t.Helper()
	r, err := OpenRoot(run)
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(r.Dir(), profilePrefix+"1")
	if err := home.EnsurePrivateDir(profile); err != nil {
		t.Fatal(err)
	}
	if err := writeOwner(profile, pid); err != nil {
		t.Fatal(err)
	}
	if start != "" {
		body := `{"pid":` + strconv.Itoa(pid) + `,"start":"` + start + `"}`
		if err := os.WriteFile(filepath.Join(profile, ownerFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	return r.Dir()
}

// A sweep clears what a host that died left, never kills a process that merely
// got the browser's old pid (this test's own, which would end here), and leaves
// a live host's root.
func TestSweep(t *testing.T) {
	run := filepath.Join(t.TempDir(), "run")
	reused := died(t, run, os.Getpid(), "another-process")
	live, err := OpenRoot(run)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := Sweep(t.Context(), run)
	if err != nil || !slices.Equal(removed, []string{reused}) {
		t.Fatalf("swept %q, %v; want %q", removed, err, reused)
	}
	if _, err := os.Stat(live.Dir()); err != nil {
		t.Fatalf("the live host's root: %v", err)
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(run); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

// Chrome gets a pipe and a private profile, and no flag opens a port.
func TestArgs(t *testing.T) {
	args := Args(Options{}, filepath.Join("p", "x"), "")
	if !slices.Contains(args, "--remote-debugging-pipe") || !slices.Contains(args, "--user-data-dir="+filepath.Join("p", "x")) {
		t.Fatalf("args %q", args)
	}
	for _, a := range args {
		if strings.HasPrefix(a, "--remote-debugging-port") || strings.HasPrefix(a, "--no-sandbox") {
			t.Errorf("args hold %s", a)
		}
	}
}

func TestFind(t *testing.T) {
	dir := t.TempDir()
	there, missing := filepath.Join(dir, "chrome"), filepath.Join(dir, "none")
	if err := os.WriteFile(there, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := find("", []string{missing, there}); err != nil || got != there {
		t.Errorf("an installed one: %q, %v", got, err)
	}
	if _, err := find(missing, []string{there}); err == nil {
		t.Error("a configured browser that is missing was replaced by another")
	}
	if _, err := find("", []string{missing}); err == nil {
		t.Error("found a browser where none is installed")
	}
}
