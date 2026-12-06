package publish

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CandidateArchive is the release archive of version for platform ("goos/goarch"):
// dsh_<version>_<goos>_<goarch>.tar.gz, or .zip on Windows (Stage 9.2's 46.4 release).
func CandidateArchive(version, platform string) string { return archiveName(version, platform) }

// CandidateBinary is the dsh executable an archive of platform carries.
func CandidateBinary(platform string) string {
	if strings.HasPrefix(platform, "windows/") {
		return "dsh.exe"
	}
	return "dsh"
}

// InstalledCandidate is a release archive whose SHA-256 matched the release's
// checksum file, and the dsh it installed.
type InstalledCandidate struct {
	Archive string // the archive's base name, as the checksum file lists it
	SHA256  string // its lowercase SHA-256, equal to the checksum file's
	Binary  string // the path dsh was written to
}

// VerifyCandidate compares the SHA-256 of archive with its line in checksums, the
// release's ReleaseChecksumFile (Stage 10.1, 48.3). It fails when the checksum file
// cannot be parsed, does not list the archive, or lists another digest.
func VerifyCandidate(archive, checksums string) (string, error) {
	_, digest, err := verifiedArchive(archive, checksums)
	return digest, err
}

// verifiedArchive reads archive once and returns those bytes with their digest
// when it matches the checksum file, so what is installed is what was verified.
func verifiedArchive(archive, checksums string) ([]byte, string, error) {
	want, err := readChecksums(checksums)
	if err != nil {
		return nil, "", err
	}
	name := filepath.Base(archive)
	digest, ok := want[name]
	if !ok {
		return nil, "", fmt.Errorf("%s does not list %s", filepath.Base(checksums), name)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		return nil, "", fmt.Errorf("the candidate archive: %w", err)
	}
	if got := sum(data); got != digest {
		return nil, "", fmt.Errorf("%s has SHA-256 %s; %s lists %s", name, got, filepath.Base(checksums), digest)
	}
	return data, digest, nil
}

// InstallCandidate verifies archive against checksums and only then writes the dsh
// it carries for platform into dir. A mismatch installs nothing.
func InstallCandidate(archive, checksums, platform, dir string) (InstalledCandidate, error) {
	data, digest, err := verifiedArchive(archive, checksums)
	if err != nil {
		return InstalledCandidate{}, err
	}
	bin := CandidateBinary(platform)
	exe, err := archiveEntry(archive, data, bin)
	if err != nil {
		return InstalledCandidate{}, fmt.Errorf("%s: %w", filepath.Base(archive), err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return InstalledCandidate{}, err
	}
	path := filepath.Join(dir, bin)
	if err := writeExecutable(path, exe); err != nil {
		return InstalledCandidate{}, err
	}
	return InstalledCandidate{Archive: filepath.Base(archive), SHA256: digest, Binary: path}, nil
}

// CandidateExecutable verifies archive against checksums, as InstallCandidate
// does, and returns the archive's SHA-256 and that of the dsh it carries for
// platform, installing nothing: what a binary must hash to to be the candidate.
func CandidateExecutable(archive, checksums, platform string) (archiveSHA, exeSHA string, err error) {
	data, digest, err := verifiedArchive(archive, checksums)
	if err != nil {
		return "", "", err
	}
	exe, err := archiveEntry(archive, data, CandidateBinary(platform))
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", filepath.Base(archive), err)
	}
	return digest, sum(exe), nil
}

// writeExecutable replaces path with an executable holding data. It writes a temp
// file beside path and renames it over path, so an existing dsh (whatever its mode)
// is either fully replaced by an 0755 file or left untouched.
func writeExecutable(path string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Chmod(0o755); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
