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

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// ChecksumFile is the release's checksum asset (tools/harness-gate/publish
// ReleaseChecksumFile).
const ChecksumFile = "dsh_checksums.txt"

// SessionDB is the session database at the root of the harness home (the
// store's home.DBName).
const SessionDB = home.DBName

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

// Staged is a release's dsh.exe that Stage verified.
type Staged struct {
	Path, ArchiveSHA256, ExeSHA256 string
	Signature                      Signature
}

// Stage verifies a downloaded release archive before anything in it runs: the
// archive must hash to its sums line, and the dsh.exe extracted to dest must
// carry a signature (read by sign) that Check accepts for the pinned thumbprint.
// On any failure dest is removed and the error returned, so no unverified
// binary is left to run.
func Stage(archive string, sums map[string]string, dest, pin string, sign func(path string) (Signature, error)) (Staged, error) {
	name := filepath.Base(archive)
	a, err := Verify(archive, name, sums)
	if err != nil {
		return Staged{}, err
	}
	exe, err := Extract(archive, "dsh.exe", dest)
	if err == nil {
		var s Signature
		if s, err = sign(dest); err == nil {
			if err = s.Check(pin); err == nil {
				return Staged{dest, a, exe, s}, nil
			}
		}
		err = fmt.Errorf("%s dsh.exe: Get-AuthenticodeSignature: %w", name, err)
	}
	if rerr := os.Remove(dest); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		err = errors.Join(err, rerr)
	}
	return Staged{}, err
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
// database (dsh.db and its -wal and -shm, which take the seeded session's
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

// Unchanged fails unless the listings are equal: removing the program must not
// touch the harness home at all.
func (c Change) Unchanged() error {
	if len(c.Added)+len(c.Removed)+len(c.Changed) == 0 {
		return nil
	}
	return fmt.Errorf("the harness home changed: added %v, removed %v, changed %v", c.Added, c.Removed, c.Changed)
}

// ExportEvents splits a session export (sqlite export.go: a header line, one
// line per event, a trailer line) into its event lines; anything else fails.
func ExportEvents(export []byte) ([]string, error) {
	lines := strings.Split(strings.TrimSuffix(string(export), "\n"), "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[0], `{"dsh_export":`) || !strings.HasPrefix(lines[len(lines)-1], `{"dsh_export_end":`) {
		return nil, errors.New("not a session export: no dsh_export header and trailer")
	}
	return lines[1 : len(lines)-1], nil
}

// KeepsEvents fails unless every event of the export before is in the export
// after, byte for byte and in order, at its start: the seeded session still
// holds its earlier messages unaltered. Events after them are the session's own
// new rows and are allowed.
func KeepsEvents(before, after []byte) error {
	b, err := ExportEvents(before)
	if err != nil {
		return fmt.Errorf("before: %w", err)
	}
	a, err := ExportEvents(after)
	if err != nil {
		return fmt.Errorf("after: %w", err)
	}
	if len(b) == 0 {
		return errors.New("the seeded session has no event to keep")
	}
	for i, e := range b {
		if i >= len(a) {
			return fmt.Errorf("the session lost its events from event %d of %d", i+1, len(b))
		}
		if a[i] != e {
			return fmt.Errorf("the session's event %d of %d changed:\nbefore %s\nafter  %s", i+1, len(b), e, a[i])
		}
	}
	return nil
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
