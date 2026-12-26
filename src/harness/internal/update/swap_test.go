package update_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func sum(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// installFixture writes an old program file and an archive holding newBin.
func installFixture(t *testing.T, dir string, newBin []byte) (exe, archive string) {
	t.Helper()
	return installFixtureFor(t, dir, runtime.GOOS, newBin)
}

// installFixtureFor is installFixture with a release archive for goos.
func installFixtureFor(t *testing.T, dir, goos string, newBin []byte) (exe, archive string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(dir, "dsh")
	if err := os.WriteFile(exe, []byte("old program"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := updatefeed.Archive(goos, newBin)
	if err != nil {
		t.Fatal(err)
	}
	archive = filepath.Join(t.TempDir(), updatefeed.ArchiveName("2.0.0", goos, runtime.GOARCH))
	if err := os.WriteFile(archive, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return exe, archive
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func reportsVersion(v string) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) { return v, nil }
}

// unsigned is a publisher reader that finds no signature on either file.
func unsigned(string) (string, error) { return "", nil }

// sameSigner stands in for the platform's publisher: the fixtures are text,
// which cannot hold an Authenticode signature, so both files name one signer.
func sameSigner(string) (string, error) { return "CN=dsh", nil }

// signedBy names the publisher of the old program and of the new one.
func signedBy(old, fresh string, err error) func(string) (string, error) {
	return func(path string) (string, error) {
		if filepath.Base(path) == "dsh" {
			return old, nil
		}
		return fresh, err
	}
}

// The swap renames the old file aside and the new one into place; a process
// holding the old image sees "restart pending".
func TestInstallSwapsOneFile(t *testing.T) {
	dir := t.TempDir()
	exe, archive := installFixture(t, dir, []byte("new program"))
	img, err := update.OpenImage(exe)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := update.Install{Exe: exe, Archive: archive, GOOS: runtime.GOOS, Version: "2.0.0", Probe: reportsVersion("2.0.0"), Publisher: sameSigner}.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "new program" {
		t.Fatalf("program file = %q", got)
	}
	if got, _ := os.ReadFile(previous); string(got) != "old program" {
		t.Fatalf("previous = %q", got)
	}
	if info, _ := os.Stat(exe); runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("new program mode = %v", info.Mode())
	}
	if !img.Changed() {
		t.Fatal("swap is not restart pending")
	}
	if got := entries(t, dir); !slices.Equal(got, []string{"dsh", "dsh.previous"}) {
		t.Fatalf("directory = %q", got)
	}
}

// A failed install leaves the old program byte for byte, and no new file beside
// it. TestAFailedPutBackSaysWhereTheOldProgramIs has the one exception.
func TestAFailedInstallLeavesTheOldProgram(t *testing.T) {
	failRenameIn := func(exe string) func(string, string) error {
		return func(oldpath, newpath string) error {
			if newpath == exe && filepath.Base(oldpath) != "dsh.previous" {
				return errors.New("disk full")
			}
			return os.Rename(oldpath, newpath)
		}
	}
	ok := reportsVersion("2.0.0")
	cases := []struct {
		name      string
		bin       []byte
		probe     func(context.Context, string) (string, error)
		publisher func(string) (string, error)
		fail      bool
		reason    herr.Reason
	}{
		{name: "empty entry", bin: nil, probe: ok},
		{name: "no probe", bin: []byte("new program")},
		{name: "probe reports another version", bin: []byte("new program"), probe: reportsVersion("1.9.0")},
		{name: "probe cannot run it", bin: []byte("new program"),
			probe: func(context.Context, string) (string, error) { return "", errors.New("exec format error") }},
		{name: "rename into place fails", bin: []byte("new program"), probe: ok, fail: true},
		{name: "another publisher", bin: []byte("new program"), probe: ok,
			publisher: signedBy("CN=dsh", "CN=someone else", nil), reason: update.ReasonSignature},
		{name: "unsigned where the old one is signed", bin: []byte("new program"), probe: ok,
			publisher: signedBy("CN=dsh", "", nil), reason: update.ReasonSignature},
		{name: "signature does not verify", bin: []byte("new program"), probe: ok,
			publisher: signedBy("CN=dsh", "", errors.New("TRUST_E_BAD_DIGEST")), reason: update.ReasonSignature},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe, archive := installFixture(t, dir, tc.bin)
			before := sum(t, exe)
			publisher, reason := tc.publisher, tc.reason
			if publisher == nil {
				publisher = sameSigner
			}
			if reason == "" {
				reason = update.ReasonSwap
			}
			in := update.Install{Exe: exe, Archive: archive, GOOS: runtime.GOOS, Version: "2.0.0", Probe: tc.probe, Publisher: publisher}
			if tc.fail {
				real, _ := filepath.EvalSymlinks(exe)
				in = in.WithRename(failRenameIn(real))
			}
			_, err := in.Run(context.Background())
			wantReason(t, err, reason)
			if sum(t, exe) != before {
				t.Fatal("the old program changed")
			}
			if got := entries(t, dir); !slices.Equal(got, []string{"dsh"}) {
				t.Fatalf("directory = %q", got)
			}
		})
	}
}

// A program file a package manager installed is refused before anything is
// written.
func TestInstallRefusesAPackageManagersProgram(t *testing.T) {
	for _, sub := range []string{filepath.Join("Cellar", "dsh", "1.0.0", "bin"), filepath.Join("nix", "store", "abc-dsh", "bin")} {
		dir := filepath.Join(t.TempDir(), sub)
		exe, archive := installFixture(t, dir, []byte("new program"))
		before := sum(t, exe)
		_, err := update.Install{Exe: exe, Archive: archive, GOOS: runtime.GOOS, Version: "2.0.0"}.Run(context.Background())
		wantReason(t, err, update.ReasonNotOwned)
		if sum(t, exe) != before || !slices.Equal(entries(t, dir), []string{"dsh"}) {
			t.Fatalf("%s: refused install touched the directory", sub)
		}
	}
}

// On Windows the swap needs a verified Authenticode signer on both files:
// unsigned for unsigned, or signed for unsigned, is refused before the new file
// runs and the old one stays byte for byte; one signer on both installs.
func TestWindowsInstallRequiresAVerifiedSigner(t *testing.T) {
	for _, tc := range []struct {
		name      string
		publisher func(string) (string, error)
		refused   bool
	}{
		{"unsigned replacing unsigned", unsigned, true},
		{"signed replacing unsigned", signedBy("", "CN=dsh", nil), true},
		{"the same signer", sameSigner, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe, archive := installFixtureFor(t, dir, "windows", []byte("new program"))
			before := sum(t, exe)
			probed := false
			probe := func(context.Context, string) (string, error) { probed = true; return "2.0.0", nil }
			_, err := update.Install{Exe: exe, Archive: archive, GOOS: "windows", Version: "2.0.0",
				Probe: probe, Publisher: tc.publisher}.Run(context.Background())
			if !tc.refused {
				if err != nil || sum(t, exe) == before {
					t.Fatalf("same signer: %v", err)
				}
				return
			}
			wantReason(t, err, update.ReasonSignature)
			if probed || sum(t, exe) != before || !slices.Equal(entries(t, dir), []string{"dsh"}) {
				t.Fatalf("refused install ran the new file (%v) or touched the directory %q", probed, entries(t, dir))
			}
		})
	}
}

// archiveOf is a release archive in goos's format whose one entry is name.
func archiveOf(t *testing.T, goos, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	var err error
	if goos == "windows" {
		zw := zip.NewWriter(&buf)
		w, cerr := zw.Create(name)
		if cerr != nil {
			t.Fatal(cerr)
		}
		_, err = w.Write(data)
		err = errors.Join(err, zw.Close())
	} else {
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		err = tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(data))})
		if err == nil {
			_, err = tw.Write(data)
		}
		err = errors.Join(err, tw.Close(), gz.Close())
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Each platform's archive format installs, and one that cannot be read or does
// not hold the program is refused with the old program untouched. Both formats
// are read on every host: the format follows Install.GOOS.
func TestInstallReadsEachPlatformsArchive(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		name := "dsh"
		if goos == "windows" {
			name = "dsh.exe"
		}
		good := archiveOf(t, goos, name, []byte("new program"))
		for _, tc := range []struct {
			name, says string
			archive    []byte
		}{
			{"the program", "", good},
			{"another file only", "the archive holds no " + name, archiveOf(t, goos, "README.md", []byte("read me"))},
			{"the program under a directory", "the archive holds no " + name, archiveOf(t, goos, "bin/"+name, []byte("new program"))},
			{"not an archive", "cannot read the archive", []byte("<html>not found</html>")},
			{"cut short", "cannot read the archive", good[:len(good)/2]},
			{"no file", "cannot read the archive", nil},
		} {
			t.Run(goos+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				exe, archive := installFixtureFor(t, dir, goos, []byte("unused"))
				if err := os.Remove(archive); err != nil {
					t.Fatal(err)
				}
				if tc.archive != nil {
					if err := os.WriteFile(archive, tc.archive, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				before := sum(t, exe)
				_, err := update.Install{Exe: exe, Archive: archive, GOOS: goos, Version: "2.0.0",
					Probe: reportsVersion("v2.0.0"), Publisher: sameSigner}.Run(context.Background())
				if tc.says == "" {
					if got, _ := os.ReadFile(exe); err != nil || string(got) != "new program" {
						t.Fatalf("program file = %q, %v", got, err)
					}
					return
				}
				wantReason(t, err, update.ReasonSwap)
				if !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("error = %v, want it to say %q", err, tc.says)
				}
				if sum(t, exe) != before || !slices.Equal(entries(t, dir), []string{"dsh"}) {
					t.Fatalf("a refused archive changed the program or its directory %q", entries(t, dir))
				}
			})
		}
	}
}

// An earlier update's .previous file is replaced; one that cannot be removed is
// left alone and the old program gets a numbered name beside it.
func TestThePreviousProgramNeverOverwritesOneThatIsKept(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		kept       bool
	}{{"a leftover file", "dsh.previous", false}, {"one that cannot be removed", "dsh.previous-1", true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe, archive := installFixture(t, dir, []byte("new program"))
			held := filepath.Join(dir, "dsh.previous")
			if tc.kept {
				// A directory with a file in it cannot be removed on any platform.
				if err := os.Mkdir(held, 0o755); err != nil {
					t.Fatal(err)
				}
				held = filepath.Join(held, "in-use")
			}
			if err := os.WriteFile(held, []byte("older program"), 0o644); err != nil {
				t.Fatal(err)
			}
			previous, err := update.Install{Exe: exe, Archive: archive, GOOS: runtime.GOOS, Version: "2.0.0",
				Probe: reportsVersion("2.0.0"), Publisher: sameSigner}.Run(context.Background())
			if err != nil || filepath.Base(previous) != tc.want {
				t.Fatalf("previous = %q, %v; want %s", previous, err, tc.want)
			}
			if got, _ := os.ReadFile(previous); string(got) != "old program" {
				t.Fatalf("previous holds %q", got)
			}
			if got, err := os.ReadFile(held); tc.kept && (err != nil || string(got) != "older program") {
				t.Fatalf("the kept file = %q, %v", got, err)
			}
		})
	}
}

// When the new file cannot be put in place and the old one cannot be put back,
// the error names where the old program is, and it is there.
func TestAFailedPutBackSaysWhereTheOldProgramIs(t *testing.T) {
	dir := t.TempDir()
	exe, archive := installFixture(t, dir, []byte("new program"))
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	in := update.Install{Exe: exe, Archive: archive, GOOS: runtime.GOOS, Version: "2.0.0",
		Probe: reportsVersion("2.0.0"), Publisher: sameSigner}.WithRename(func(oldpath, newpath string) error {
		if newpath == resolved {
			return errors.New("access denied")
		}
		return os.Rename(oldpath, newpath)
	})
	_, err = in.Run(context.Background())
	wantReason(t, err, update.ReasonSwap)
	if !strings.Contains(err.Error(), "the old one is left at "+resolved+".previous") {
		t.Fatalf("error = %v, want the old program's place", err)
	}
	if got, _ := os.ReadFile(resolved + ".previous"); string(got) != "old program" {
		t.Fatalf("the named file holds %q", got)
	}
	if got := entries(t, dir); !slices.Equal(got, []string{"dsh.previous"}) {
		t.Fatalf("directory = %q", got)
	}
}

func TestOnlyARegularProgramFileIsOwned(t *testing.T) {
	dir := t.TempDir()
	for name, path := range map[string]string{"a directory": dir, "a missing file": filepath.Join(dir, "gone")} {
		if err := update.Owned(path); herr.Kind(err) != update.ReasonNotOwned {
			t.Errorf("%s: err = %v, want %s", name, err, update.ReasonNotOwned)
		}
	}
}
