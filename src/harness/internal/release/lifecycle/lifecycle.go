// Package lifecycle holds the checks of DH-E-ELECTRONBUILDER-2 (harness:DSH-M4
// step 46.7, docs/harness/libs/electron-builder.md): a downloaded release asset
// matches the release's checksum list, dsh.exe carries a valid, timestamped
// Authenticode signature from the pinned certificate, and installing, upgrading
// and uninstalling the binary as the operator guide says leaves the harness
// home in place.
package lifecycle

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ChecksumFile is the release's checksum asset (tools/harness-gate/publish
// ReleaseChecksumFile).
const ChecksumFile = "dsh_checksums.txt"

// SessionDB is the session database at the root of the harness home.
const SessionDB = "sessions.db"

// Version is the release version a tag names: "v1.2.3" is "1.2.3".
func Version(tag string) string { return strings.TrimPrefix(strings.TrimSpace(tag), "v") }

// ArchiveName is the release archive of one target (.goreleaser.dsh.yaml
// name_template; Windows archives are zip).
func ArchiveName(version, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return "dsh_" + version + "_" + goos + "_" + goarch + ext
}

var sumLine = regexp.MustCompile(`^([0-9a-f]{64})  (\S+)$`)

// ParseChecksums reads a checksum list, one "<sha256>  <name>" line per asset;
// a malformed line or a name listed twice is an error.
func ParseChecksums(text string) (map[string]string, error) {
	sums := map[string]string{}
	for i, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if l == "" {
			continue
		}
		m := sumLine.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("%s line %d is not \"<sha256>  <name>\": %q", ChecksumFile, i+1, l)
		}
		if _, dup := sums[m[2]]; dup {
			return nil, fmt.Errorf("%s lists %s twice", ChecksumFile, m[2])
		}
		sums[m[2]] = m[1]
	}
	if len(sums) == 0 {
		return nil, fmt.Errorf("%s lists no asset", ChecksumFile)
	}
	return sums, nil
}

// FileSHA256 is the hex SHA-256 of a file's bytes.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Verify checks that the file at path, the asset name, hashes to what sums
// lists for name, and returns that hash.
func Verify(path, name string, sums map[string]string) (string, error) {
	want, ok := sums[name]
	if !ok {
		return "", fmt.Errorf("%s does not list %s", ChecksumFile, name)
	}
	got, err := FileSHA256(path)
	if err != nil {
		return "", err
	}
	if got != want {
		return "", fmt.Errorf("%s hashes to %s, but %s lists %s", name, got, ChecksumFile, want)
	}
	return got, nil
}

// Extract writes the archive's one entry whose base name is file (dsh.exe) to
// dest and returns its SHA-256; an archive with none, or more than one, fails.
func Extract(archive, file, dest string) (string, error) {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return "", err
	}
	defer r.Close()
	var found *zip.File
	for _, f := range r.File {
		if !f.FileInfo().IsDir() && strings.EqualFold(pathBase(f.Name), file) {
			if found != nil {
				return "", fmt.Errorf("%s holds %s twice (%s, %s)", archive, file, found.Name, f.Name)
			}
			found = f
		}
	}
	if found == nil {
		return "", fmt.Errorf("%s holds no %s", archive, file)
	}
	src, err := found.Open()
	if err != nil {
		return "", err
	}
	defer src.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return "", err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), src)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func pathBase(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	return name[strings.LastIndex(name, "/")+1:]
}

// SignatureScript prints Get-AuthenticodeSignature of the file named by
// $env:DSH_SIGNED_FILE as one JSON object: the status, the signer's thumbprint
// and subject, and whether a timestamp countersigns it.
const SignatureScript = `$s = Get-AuthenticodeSignature -LiteralPath $env:DSH_SIGNED_FILE; ` +
	`[pscustomobject]@{Status=[string]$s.Status; Thumbprint=[string]$s.SignerCertificate.Thumbprint; ` +
	`Subject=[string]$s.SignerCertificate.Subject; Timestamped=($null -ne $s.TimeStamperCertificate)} | ConvertTo-Json -Compress`

// Signature is what SignatureScript prints.
type Signature struct {
	Status      string `json:"Status"`
	Thumbprint  string `json:"Thumbprint"`
	Subject     string `json:"Subject"`
	Timestamped bool   `json:"Timestamped"`
}

// ParseSignature reads SignatureScript's output.
func ParseSignature(out []byte) (Signature, error) {
	var s Signature
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &s); err != nil {
		return Signature{}, fmt.Errorf("Get-AuthenticodeSignature printed %q: %v", strings.TrimSpace(string(out)), err)
	}
	return s, nil
}

// Check fails unless the signature is Valid, timestamped and made by the
// certificate whose SHA-1 thumbprint is the pinned one (case and spaces ignored).
func (s Signature) Check(thumbprint string) error {
	norm := func(v string) string { return strings.ToUpper(strings.ReplaceAll(v, " ", "")) }
	var errs []error
	if s.Status != "Valid" {
		errs = append(errs, fmt.Errorf("status %q, want Valid", s.Status))
	}
	if norm(thumbprint) == "" || norm(s.Thumbprint) != norm(thumbprint) {
		errs = append(errs, fmt.Errorf("signer thumbprint %q, want the pinned %q", s.Thumbprint, thumbprint))
	}
	if !s.Timestamped {
		errs = append(errs, errors.New("no timestamp countersignature"))
	}
	return errors.Join(errs...)
}

// Listing maps every regular file under root, by slash path relative to root,
// to its SHA-256: the harness home's listing taken before install and after
// uninstall.
func Listing(root string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		sum, err := FileSHA256(p)
		out[filepath.ToSlash(rel)] = sum
		return err
	})
	return out, err
}

// Change is how a listing after differs from the one before.
type Change struct{ Added, Removed, Changed []string }

// Compare returns the files added, removed and changed between two listings,
// each sorted.
func Compare(before, after map[string]string) Change {
	var c Change
	for p, sum := range before {
		switch a, ok := after[p]; {
		case !ok:
			c.Removed = append(c.Removed, p)
		case a != sum:
			c.Changed = append(c.Changed, p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			c.Added = append(c.Added, p)
		}
	}
	slices.Sort(c.Added)
	slices.Sort(c.Removed)
	slices.Sort(c.Changed)
	return c
}

// Keeps fails when the home lost a file, or a file other than the session
// database (sessions.db and its -wal and -shm, which take the seeded session's
// new rows from the upgrade run) changed. Added files are the run's own (logs,
// the host's lock) and are recorded, not refused.
func (c Change) Keeps() error {
	var errs []error
	if len(c.Removed) > 0 {
		errs = append(errs, fmt.Errorf("files removed from the harness home: %s", strings.Join(c.Removed, ", ")))
	}
	for _, p := range c.Changed {
		if !strings.HasPrefix(p, SessionDB) || strings.Contains(p, "/") {
			errs = append(errs, fmt.Errorf("%s changed outside the session database", p))
		}
	}
	return errors.Join(errs...)
}

// OnPath lists every file named name in the PATH list path, in order, each once.
func OnPath(name, path string, exists func(string) bool) []string {
	var found []string
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		if p := filepath.Join(dir, name); exists(p) && !slices.ContainsFunc(found, func(f string) bool { return strings.EqualFold(f, p) }) {
			found = append(found, p)
		}
	}
	return found
}

// IsFile reports whether path names a regular file.
func IsFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}
