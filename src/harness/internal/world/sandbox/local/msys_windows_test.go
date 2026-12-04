//go:build windows

package local

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

// fakeInstall lays out an msys installation like Git for Windows': a launcher in
// bin, the runtime and its programs in usr\bin (with a directory of its own),
// and etc, usr\share and ucrt64\bin beside them.
func fakeInstall(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Git")
	for _, d := range []string{`bin`, `usr\bin\core_perl`, `usr\share\misc`, `etc`, `ucrt64\bin`} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{`bin\bash.exe`, `bin\git.exe`, `usr\bin\msys-2.0.dll`, `usr\bin\bash.exe`, `usr\bin\ls.exe`,
		`usr\bin\core_perl\x.pl`, `usr\share\misc\magic`, `etc\fstab`, `ucrt64\bin\git.exe`, `git-bash.exe`} {
		if err := os.WriteFile(filepath.Join(root, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestMsysProgramFindsTheRuntime: a program beside an msys runtime is one, a Git
// for Windows launcher in bin starts usr\bin's program of its name, and any other
// program (a native one beside the launcher, one with no runtime) is not.
func TestMsysProgramFindsTheRuntime(t *testing.T) {
	root := fakeInstall(t)
	usrBin := filepath.Join(root, "usr", "bin")
	for _, row := range []struct {
		argv0, program string
	}{
		{filepath.Join(usrBin, "bash.exe"), filepath.Join(usrBin, "bash.exe")},
		{filepath.Join(usrBin, "ls.exe"), filepath.Join(usrBin, "ls.exe")},
		{filepath.Join(root, "bin", "bash.exe"), filepath.Join(usrBin, "bash.exe")},
		{filepath.Join(root, "bin", "git.exe"), ""},
		{filepath.Join(root, "ucrt64", "bin", "git.exe"), ""},
		{filepath.Join(root, "git-bash.exe"), ""},
		{filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), ""},
	} {
		prog, bin, r, ok := msysProgram(row.argv0)
		if ok != (row.program != "") || prog != row.program {
			t.Errorf("msysProgram(%s) = %q, %v; want %q", row.argv0, prog, ok, row.program)
			continue
		}
		if ok && (bin != usrBin || r != root) {
			t.Errorf("msysProgram(%s): bin %s, root %s; want %s, %s", row.argv0, bin, r, usrBin, root)
		}
	}
}

// TestMsysRuntimeIsAPrivateCopy: the private runtime holds a copy of bin's files
// at bin's place and junctions to the installation's other directories; asking
// again returns the same copy, a changed bin a new one, and removing a copy
// leaves the installation as it was. A build a crashed start left is removed
// once it is stale.
func TestMsysRuntimeIsAPrivateCopy(t *testing.T) {
	root := fakeInstall(t)
	bin := filepath.Join(root, "usr", "bin")
	base := filepath.Join(t.TempDir(), "msys")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(base, "0123456789abcdef.build-1")
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleBuild)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	private, err := msysRuntime(base, root, bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the stale build is still there: %v", err)
	}
	for f, want := range map[string]string{
		`usr\bin\msys-2.0.dll`:   `usr\bin\msys-2.0.dll`,
		`usr\bin\bash.exe`:       `usr\bin\bash.exe`,
		`usr\bin\core_perl\x.pl`: `usr\bin\core_perl\x.pl`,
		`usr\share\misc\magic`:   `usr\share\misc\magic`,
		`etc\fstab`:              `etc\fstab`,
		`ucrt64\bin\git.exe`:     `ucrt64\bin\git.exe`,
	} {
		b, err := os.ReadFile(filepath.Join(private, f))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", f, b, err, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(private, "git-bash.exe")); !os.IsNotExist(err) {
		t.Errorf("the installation's own files are in the private runtime: %v", err)
	}
	// The DLL is a copy in a plain directory, so the runtime hashes the private
	// directory; everything else is the installation's, through a junction.
	for d, link := range map[string]bool{`usr`: false, `usr\bin`: false, `bin`: true, `etc`: true,
		`ucrt64`: true, `usr\share`: true, `usr\bin\core_perl`: true} {
		if got := isJunction(t, filepath.Join(private, d)); got != link {
			t.Errorf("%s: junction %v; want %v", d, got, link)
		}
	}
	again, err := msysRuntime(base, root, bin)
	if err != nil || again != private {
		t.Errorf("again = %s, %v; want %s", again, err, private)
	}

	if err := os.WriteFile(filepath.Join(bin, "bash.exe"), []byte("updated"), 0o644); err != nil {
		t.Fatal(err)
	}
	updated, err := msysRuntime(base, root, bin)
	if err != nil || updated == private {
		t.Fatalf("after an update = %s, %v; want a new copy beside %s", updated, err, private)
	}
	if b, _ := os.ReadFile(filepath.Join(updated, `usr\bin\bash.exe`)); string(b) != "updated" {
		t.Errorf("the new copy's bash.exe = %q", b)
	}

	if err := os.RemoveAll(base); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{`etc\fstab`, `usr\share\misc\magic`, `usr\bin\core_perl\x.pl`, `ucrt64\bin\git.exe`} {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("removing the private runtime removed the installation's %s: %v", f, err)
		}
	}
}

// TestMsysStartPutsTheRuntimeFirst: a start of a Git for Windows launcher runs
// the private copy's program, with the private environment's bin and usr\bin
// first on PATH; a start of any other program is left alone.
func TestMsysStartPutsTheRuntimeFirst(t *testing.T) {
	root := fakeInstall(t)
	h := Host{Home: t.TempDir()}
	prog, first, ok, err := msysStart(h, []string{filepath.Join(root, "bin", "bash.exe"), "-c", "true"})
	if err != nil || !ok {
		t.Fatalf("msysStart = %v, %v", ok, err)
	}
	private := filepath.Dir(filepath.Dir(filepath.Dir(prog)))
	if filepath.Dir(private) != filepath.Join(h.Home, "cache", "msys") || filepath.Base(prog) != "bash.exe" {
		t.Errorf("program = %s; want bash.exe of a copy in the home's cache", prog)
	}
	want := []string{filepath.Join(private, "ucrt64", "bin"), filepath.Join(private, "usr", "bin")}
	if len(first) != 2 || first[0] != want[0] || first[1] != want[1] {
		t.Errorf("PATH first = %q; want %q", first, want)
	}
	if _, _, ok, err := msysStart(h, []string{filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")}); ok || err != nil {
		t.Errorf("cmd.exe: msysStart = %v, %v; want left alone", ok, err)
	}
}

// isJunction is whether path is a link to another directory: its final path is
// not itself.
func isJunction(t *testing.T, path string) bool {
	t.Helper()
	target, err := winacl.System{}.Canonical(path)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := winacl.System{}.Canonical(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	return !strings.EqualFold(target, filepath.Join(parent, filepath.Base(path)))
}

// TestRenameBusyWaitsForTheScanner: a copy whose file is still open (as an
// antivirus scanner holds a program it is reading) cannot be renamed; the
// rename is retried until the file is closed, and gives up after its wait.
func TestRenameBusyWaitsForTheScanner(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "build"), filepath.Join(dir, "final")
	if err := os.Mkdir(from, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(from, "bash.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if err := renameBusy(from, to, 200*time.Millisecond); err == nil || !busy(err) {
		_ = f.Close()
		t.Fatalf("renameBusy with the file held = %v; want it refused as busy", err)
	}
	time.AfterFunc(300*time.Millisecond, func() { _ = f.Close() })
	if err := renameBusy(from, to, 10*time.Second); err != nil {
		t.Fatalf("renameBusy once the file closes = %v", err)
	}
	if !isFile(filepath.Join(to, "bash.exe")) {
		t.Fatal("the renamed copy has no bash.exe")
	}
}
