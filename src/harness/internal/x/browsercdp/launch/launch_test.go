package launch

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// Chrome's exact arguments: a pipe and a private profile, and no flag that
// opens a port or drops its sandbox.
func TestArgs(t *testing.T) {
	base := []string{"--user-data-dir=PROFILE", "--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-breakpad",
		"--disable-component-update", "--disable-default-apps", "--disable-extensions", "--disable-sync", "--password-store=basic", "--use-mock-keychain"}
	headless := []string{"--headless=new", "--hide-scrollbars", "--mute-audio"}
	for _, c := range []struct {
		name string
		got  []string
		want [][]string
	}{
		{"linux", Args(Options{}, "PROFILE", ""), [][]string{{"--remote-debugging-pipe"}, base, headless, {"about:blank"}}},
		{"windows", Args(Options{}, "PROFILE", "12,16"), [][]string{{"--remote-debugging-pipe", "--remote-debugging-io-pipes=12,16"}, base, headless, {"about:blank"}}},
		{"headed", Args(Options{Headed: true}, "PROFILE", ""), [][]string{{"--remote-debugging-pipe"}, base, {"about:blank"}}},
	} {
		if want := slices.Concat(c.want...); !slices.Equal(c.got, want) {
			t.Errorf("%s: args\n%q\nwant\n%q", c.name, c.got, want)
		}
	}
}

// Each system's stable Chrome, and nothing of another browser or channel.
func TestPlaces(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	chrome := filepath.Join("Google", "Chrome", "Application", "chrome.exe")
	for _, c := range []struct {
		goos string
		env  map[string]string
		want []string
	}{
		{"windows", map[string]string{"ProgramFiles": "P", "ProgramFiles(x86)": "P86", "LocalAppData": "L"},
			[]string{filepath.Join("P", chrome), filepath.Join("P86", chrome), filepath.Join("L", chrome)}},
		{"windows", map[string]string{"ProgramFiles": "P"}, []string{filepath.Join("P", chrome)}},
		{"darwin", nil, []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}},
		{"linux", nil, []string{"/opt/google/chrome/chrome", "/usr/bin/google-chrome-stable", "/usr/bin/google-chrome"}},
	} {
		if got := places(c.goos, env(c.env)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.goos, got, c.want)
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
