package update_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

// Every failure leaves the old program byte for byte, and no new file beside it.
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
