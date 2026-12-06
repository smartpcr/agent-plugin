package lifecycle

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func writeZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for name, body := range files {
		e, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNames(t *testing.T) {
	if got := ArchiveName(Version(" v1.2.3 "), "windows", "amd64"); got != "dsh_1.2.3_windows_amd64.zip" {
		t.Errorf("windows archive %q", got)
	}
	if got := ArchiveName("1.2.3", "linux", "arm64"); got != "dsh_1.2.3_linux_arm64.tar.gz" {
		t.Errorf("linux archive %q", got)
	}
}

// A downloaded asset passes only when the release's checksum list names it with
// the hash of its bytes; a malformed or duplicated list is refused.
func TestChecksums(t *testing.T) {
	dir := t.TempDir()
	asset := filepath.Join(dir, "dsh_1.2.3_windows_amd64.zip")
	if err := os.WriteFile(asset, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	sums, err := ParseChecksums(sum([]byte("archive")) + "  dsh_1.2.3_windows_amd64.zip\r\n" + sum([]byte("x")) + "  manifest.txt\n")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Verify(asset, "dsh_1.2.3_windows_amd64.zip", sums); err != nil || got != sum([]byte("archive")) {
		t.Errorf("Verify = %q, %v", got, err)
	}
	if _, err := Verify(asset, "dsh_1.2.3_windows_arm64.zip", sums); err == nil || !strings.Contains(err.Error(), "does not list") {
		t.Errorf("an unlisted asset: %v", err)
	}
	sums["dsh_1.2.3_windows_amd64.zip"] = sum([]byte("other"))
	if _, err := Verify(asset, "dsh_1.2.3_windows_amd64.zip", sums); err == nil || !strings.Contains(err.Error(), "hashes to") {
		t.Errorf("a tampered asset: %v", err)
	}
	for _, bad := range []string{"", "nothex  a\n", sum(nil) + " a\n", sum(nil) + "  a\n" + sum(nil) + "  a\n"} {
		if _, err := ParseChecksums(bad); err == nil {
			t.Errorf("ParseChecksums(%q) passed", bad)
		}
	}
}

func TestExtract(t *testing.T) {
	dir := t.TempDir()
	good, twice, none := filepath.Join(dir, "good.zip"), filepath.Join(dir, "twice.zip"), filepath.Join(dir, "none.zip")
	writeZip(t, good, map[string]string{"LICENSE": "l", "dsh_1.2.3_windows_amd64/dsh.exe": "exe"})
	writeZip(t, twice, map[string]string{"a/dsh.exe": "1", "b/DSH.EXE": "2"})
	writeZip(t, none, map[string]string{"LICENSE": "l"})
	dest := filepath.Join(dir, "install", "dsh.exe")
	if got, err := Extract(good, "dsh.exe", dest); err != nil || got != sum([]byte("exe")) {
		t.Fatalf("Extract = %q, %v", got, err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "exe" {
		t.Errorf("extracted %q", b)
	}
	for _, a := range []string{twice, none} {
		if _, err := Extract(a, "dsh.exe", dest); err == nil {
			t.Errorf("Extract(%s) passed", a)
		}
	}
}

// Only a Valid, timestamped signature by the pinned certificate passes.
func TestSignature(t *testing.T) {
	s, err := ParseSignature([]byte(`{"Status":"Valid","Thumbprint":"AB12CD","Subject":"CN=Owner","Timestamped":true}` + "\r\n"))
	if err != nil || s.Check("ab 12 cd") != nil {
		t.Fatalf("a valid signature: %+v %v %v", s, err, s.Check("ab 12 cd"))
	}
	for _, tc := range []struct {
		sig  Signature
		pin  string
		want string
	}{
		{Signature{Status: "NotSigned", Thumbprint: "AB12CD", Timestamped: true}, "AB12CD", "want Valid"},
		{Signature{Status: "Valid", Thumbprint: "FFFF", Timestamped: true}, "AB12CD", "pinned"},
		{Signature{Status: "Valid", Thumbprint: "", Timestamped: true}, "", "pinned"},
		{Signature{Status: "Valid", Thumbprint: "AB12CD"}, "AB12CD", "timestamp"},
	} {
		if err := tc.sig.Check(tc.pin); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.sig, err, tc.want)
		}
	}
	if _, err := ParseSignature([]byte("Get-AuthenticodeSignature: not found")); err == nil {
		t.Error("non-JSON output parsed")
	}
}

// Stage leaves no binary to run unless the archive matches its checksum line and
// the extracted dsh.exe is validly signed by the pinned certificate; the signer
// is never asked about an archive whose checksum fails.
func TestStageVerifiesBeforeAnythingRuns(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "dsh_1.2.3_windows_amd64.zip")
	writeZip(t, archive, map[string]string{"dsh_1.2.3_windows_amd64/dsh.exe": "exe"})
	body, _ := os.ReadFile(archive)
	sums := map[string]string{filepath.Base(archive): sum(body)}
	dest := filepath.Join(dir, "staged", "dsh.exe")
	good := Signature{Status: "Valid", Thumbprint: "AB12CD", Subject: "CN=Owner", Timestamped: true}
	sign := func(s Signature, err error) func(string) (Signature, error) {
		return func(p string) (Signature, error) {
			if b, rerr := os.ReadFile(p); rerr != nil || string(b) != "exe" {
				t.Errorf("signer read %s: %q %v", p, b, rerr)
			}
			return s, err
		}
	}
	st, err := Stage(archive, sums, dest, "AB12CD", sign(good, nil))
	if err != nil || st.Path != dest || st.ExeSHA256 != sum([]byte("exe")) || st.ArchiveSHA256 != sum(body) || st.Signature != good || !IsFile(dest) {
		t.Fatalf("Stage = %+v, %v", st, err)
	}
	for name, tc := range map[string]struct {
		sign func(string) (Signature, error)
		want string
	}{
		"unsigned":        {sign(Signature{Status: "NotSigned", Timestamped: true}, nil), "want Valid"},
		"wrong publisher": {sign(Signature{Status: "Valid", Thumbprint: "FFFF", Timestamped: true}, nil), "pinned"},
		"no timestamp":    {sign(Signature{Status: "Valid", Thumbprint: "AB12CD"}, nil), "timestamp"},
		"signer fails":    {sign(Signature{}, os.ErrPermission), "permission"},
	} {
		if st, err := Stage(archive, sums, dest, "AB12CD", tc.sign); err == nil || !strings.Contains(err.Error(), tc.want) || st.Path != "" {
			t.Errorf("%s: Stage = %+v, %v, want %q", name, st, err, tc.want)
		}
		if IsFile(dest) {
			t.Errorf("%s: the unverified dsh.exe was left at %s", name, dest)
		}
	}
	sums[filepath.Base(archive)] = sum([]byte("other"))
	never := func(string) (Signature, error) { t.Error("signer called for a checksum mismatch"); return good, nil }
	if _, err := Stage(archive, sums, dest, "AB12CD", never); err == nil || !strings.Contains(err.Error(), "hashes to") || IsFile(dest) {
		t.Errorf("checksum mismatch: %v", err)
	}
}

// The seeded session's events survive only when each is byte-for-byte unchanged
// and in order at the start of the later export; same session id with an
// altered or lost message is refused.
func TestKeepsEvents(t *testing.T) {
	export := func(events ...string) []byte {
		return []byte(`{"dsh_export":1,"session":{"id":"S1"},"inherited":0}` + "\n" + strings.Join(append(events, `{"dsh_export_end":{"events":0,"sha256":"x"}}`), "\n") + "\n")
	}
	m1, m2 := `{"seq":1,"kind":"user","data":"hello"}`, `{"seq":2,"kind":"assistant","data":"hi"}`
	seed := export(m1, m2)
	if err := KeepsEvents(seed, seed); err != nil {
		t.Errorf("unchanged: %v", err)
	}
	if err := KeepsEvents(seed, export(m1, m2, `{"seq":3,"kind":"user","data":"new"}`)); err != nil {
		t.Errorf("new rows after the seed: %v", err)
	}
	for name, tc := range map[string]struct {
		after []byte
		want  string
	}{
		"altered message": {export(m1, strings.Replace(m2, "hi", "replaced", 1)), "event 2 of 2 changed"},
		"lost message":    {export(m1), "lost its events from event 2"},
		"replaced":        {export(`{"seq":1,"kind":"user","data":"other"}`, m2), "event 1 of 2 changed"},
		"not an export":   {[]byte("S1  2 events\n"), "after: not a session export"},
	} {
		if err := KeepsEvents(seed, tc.after); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if err := KeepsEvents(export(), seed); err == nil || !strings.Contains(err.Error(), "no event") {
		t.Errorf("empty seed: %v", err)
	}
}

// The home listing after uninstall keeps every file; only the session database
// may change, and added files are recorded, not refused.
func TestListingKeepsTheHome(t *testing.T) {
	if SessionDB != "dsh.db" {
		t.Fatalf("SessionDB = %q, want the store's dsh.db", SessionDB)
	}
	home := t.TempDir()
	for name, body := range map[string]string{SessionDB: "1", "config/web.yml": "c", "secrets/key": "k"} {
		p := filepath.Join(home, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := Listing(home)
	if err != nil || len(before) != 3 || before["config/web.yml"] != sum([]byte("c")) {
		t.Fatalf("Listing = %v, %v", before, err)
	}
	if err := os.WriteFile(filepath.Join(home, SessionDB), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, SessionDB+"-wal"), []byte("w"), 0o600); err != nil {
		t.Fatal(err)
	}
	after, _ := Listing(home)
	c := Compare(before, after)
	if !slices.Equal(c.Changed, []string{SessionDB}) || !slices.Equal(c.Added, []string{SessionDB + "-wal"}) || len(c.Removed) != 0 || c.Keeps() != nil {
		t.Errorf("session rows only: %+v %v", c, c.Keeps())
	}
	delete(after, "secrets/key")
	after["config/web.yml"] = "x"
	if err := Compare(before, after).Keeps(); err == nil || !strings.Contains(err.Error(), "secrets/key") || !strings.Contains(err.Error(), "config/web.yml changed") {
		t.Errorf("a lost and a changed file: %v", err)
	}
	if err := Compare(before, before).Unchanged(); err != nil {
		t.Errorf("equal listings: %v", err)
	}
	if err := c.Unchanged(); err == nil || !strings.Contains(err.Error(), SessionDB) {
		t.Errorf("a changed session database passed Unchanged: %v", err)
	}
}

func TestOnPath(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, d := range []string{a, b} {
		if err := os.WriteFile(filepath.Join(d, "dsh.exe"), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	path := strings.Join([]string{a, "", t.TempDir(), b, a}, string(os.PathListSeparator))
	if got := OnPath("dsh.exe", path, IsFile); !slices.Equal(got, []string{filepath.Join(a, "dsh.exe"), filepath.Join(b, "dsh.exe")}) {
		t.Errorf("OnPath = %v", got)
	}
	if IsFile(a) {
		t.Error("a directory is a file")
	}
}
