package publish

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// writeRelease writes archive (named for version and platform) and a
// dsh_checksums.txt listing digest for it into a temp dir, as `gh release download`
// leaves them.
func writeRelease(t *testing.T, platform string, archive []byte, digest string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	name := CandidateArchive("1.2.3", platform)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	sums := filepath.Join(dir, ReleaseChecksumFile)
	list := strings.Repeat("0", 64) + "  dsh_1.2.3_other.zip\n" + digest + "  *" + name + "\r\n"
	if err := os.WriteFile(sums, []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, sums
}

// TestInstallCandidateChecksumMatches is "Candidate checksum matches" (Stage 10.1):
// the archive's SHA-256 equals the release checksum file's line, and the dsh it
// carries is installed.
func TestInstallCandidateChecksumMatches(t *testing.T) {
	for _, platform := range []string{"linux/amd64", "windows/amd64"} {
		t.Run(platform, func(t *testing.T) {
			bin := CandidateBinary(platform)
			archive := tarGzBytes(t, "LICENSE", "license", bin, "dsh-bytes")
			if strings.HasPrefix(platform, "windows/") {
				archive = zipBytes(t, "LICENSE", "license", bin, "dsh-bytes")
			}
			path, sums := writeRelease(t, platform, archive, strings.ToUpper(sum(archive)))
			dir := filepath.Join(t.TempDir(), "bin")
			got, err := InstallCandidate(path, sums, platform, dir)
			if err != nil {
				t.Fatal(err)
			}
			if got.SHA256 != sum(archive) || got.Archive != filepath.Base(path) || got.Binary != filepath.Join(dir, bin) {
				t.Fatalf("installed %+v", got)
			}
			if b, err := os.ReadFile(got.Binary); err != nil || string(b) != "dsh-bytes" {
				t.Fatalf("installed dsh = %q, %v", b, err)
			}
		})
	}
}

// TestInstallCandidateReplacesExisting installs into a dir that already holds a
// non-executable dsh: the result is the new candidate, and executable.
func TestInstallCandidateReplacesExisting(t *testing.T) {
	archive := tarGzBytes(t, "dsh", "new-dsh")
	path, sums := writeRelease(t, "linux/amd64", archive, sum(archive))
	dir := t.TempDir()
	old := filepath.Join(dir, "dsh")
	if err := os.WriteFile(old, []byte("old-dsh-that-is-longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := InstallCandidate(path, sums, "linux/amd64", dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(got.Binary); err != nil || string(b) != "new-dsh" {
		t.Fatalf("installed dsh = %q, %v", b, err)
	}
	info, err := os.Stat(got.Binary)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 != 0o111 {
		t.Fatalf("installed dsh mode = %v, want executable", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("dir holds %v (%v), want only dsh", entries, err)
	}
}

func TestInstallCandidateRefuses(t *testing.T) {
	archive := tarGzBytes(t, "dsh", "dsh-bytes")
	cases := []struct {
		name, want string
		setup      func(t *testing.T) (string, string)
	}{
		{"digest mismatch", "lists " + strings.Repeat("a", 64), func(t *testing.T) (string, string) {
			return writeRelease(t, "linux/amd64", archive, strings.Repeat("a", 64))
		}},
		{"archive not listed", "dsh_checksums.txt does not list dsh_1.2.3_linux_arm64.tar.gz", func(t *testing.T) (string, string) {
			_, sums := writeRelease(t, "linux/amd64", archive, sum(archive))
			other := filepath.Join(filepath.Dir(sums), CandidateArchive("1.2.3", "linux/arm64"))
			if err := os.WriteFile(other, archive, 0o644); err != nil {
				t.Fatal(err)
			}
			return other, sums
		}},
		{"malformed checksum line", `is not "<sha256>  <file>"`, func(t *testing.T) (string, string) {
			path, sums := writeRelease(t, "linux/amd64", archive, sum(archive))
			if err := os.WriteFile(sums, []byte("abc dsh.tar.gz\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return path, sums
		}},
		{"archive without dsh", "holds no dsh", func(t *testing.T) (string, string) {
			bare := tarGzBytes(t, "LICENSE", "license")
			return writeRelease(t, "linux/amd64", bare, sum(bare))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, sums := c.setup(t)
			dir := filepath.Join(t.TempDir(), "bin")
			_, err := InstallCandidate(path, sums, "linux/amd64", dir)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "dsh")); !os.IsNotExist(statErr) {
				t.Fatalf("a refused candidate installed dsh (stat: %v)", statErr)
			}
		})
	}
}
