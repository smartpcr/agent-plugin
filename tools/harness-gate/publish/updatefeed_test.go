package publish

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// WriteFeed lists the archives the directory holds, by the digest of their own bytes;
// the tampered copy keeps valid signatures over a digest its archive no longer has, and
// the foreign copy keeps every byte but the signatures, which the test key refuses.
func TestWriteFeedAndItsRefusedCopies(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "updatekey", "test.key"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseUpdateKey(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	pub := key.Public().(ed25519.PublicKey)
	root := t.TempDir()
	dir, tampered, foreign := filepath.Join(root, "good"), filepath.Join(root, "tampered"), filepath.Join(root, "foreign")
	name := CandidateArchive("1.2.4", "windows/amd64")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for n, data := range map[string]string{name: "signed bytes", CandidateArchive("1.2.3", "windows/amd64"): "another version"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	u := UpdateMetadata{Kind: ReleaseTestKey, Key: key, Channel: "stable", PublishedAt: time.Unix(1, 0), TestKeyBuild: true}
	files, err := u.WriteFeed(t.Context(), dir, "1.2.4")
	if err != nil {
		t.Fatal(err)
	}
	if err := CopyTampered(files, tampered); err != nil {
		t.Fatal(err)
	}
	if err := CopyForeign(files, foreign); err != nil {
		t.Fatal(err)
	}
	read := func(dir, name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, tc := range []struct {
		dir             string
		signed, archive bool
	}{{dir, true, true}, {tampered, true, false}, {foreign, false, true}} {
		manifest := read(tc.dir, UpdateManifestFile)
		for _, f := range []string{UpdateManifestFile, UpdateSumsFile} {
			if err := VerifyUpdateSignature(pub, read(tc.dir, f), read(tc.dir, f+".sig")); (err == nil) != tc.signed {
				t.Errorf("%s/%s: verifies under the test key: %v, want %v", filepath.Base(tc.dir), f, err, tc.signed)
			}
		}
		var m UpdateManifest
		if err := json.Unmarshal(manifest, &m); err != nil {
			t.Fatal(err)
		}
		if len(m.Platforms) != 1 || m.Version != "1.2.4" || m.Platforms[0].File != name {
			t.Fatalf("%s lists %+v, want only %s", filepath.Base(tc.dir), m, name)
		}
		archive := read(tc.dir, name)
		if got := sum(archive) == m.Platforms[0].SHA256; got != tc.archive || int64(len(archive)) != m.Platforms[0].Size {
			t.Errorf("%s: the archive matches its digest: %v, want %v", filepath.Base(tc.dir), got, tc.archive)
		}
	}
	if sig, err := base64.StdEncoding.DecodeString(string(read(foreign, UpdateManifestSigFile))); err != nil || len(sig) != ed25519.SignatureSize {
		t.Errorf("the foreign signature is not an Ed25519 signature: %v", err)
	}
	if !bytes.Equal(read(foreign, UpdateSumsFile), read(dir, UpdateSumsFile)) {
		t.Error("the foreign copy changed SHA256SUMS")
	}
}

// A feed with no archive of the version, and one asked for without the test key's
// build, write nothing.
func TestWriteFeedRefusals(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "updatekey", "test.key"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseUpdateKey(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, archive string
		tagged        bool
		want          string
	}{
		{"no archive", "", true, "has no archive to list"},
		{"untagged build", CandidateArchive("1.2.4", "linux/amd64"), false, CodeTestKeyUntagged},
	} {
		dir := t.TempDir()
		var before []string
		if tc.archive != "" {
			before = []string{tc.archive}
			if err := os.WriteFile(filepath.Join(dir, tc.archive), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		u := UpdateMetadata{Kind: ReleaseTestKey, Key: key, Channel: "stable", PublishedAt: time.Unix(1, 0), TestKeyBuild: tc.tagged}
		if _, err := u.WriteFeed(t.Context(), dir, "1.2.4"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error naming %q", tc.name, err, tc.want)
		}
		entries, _ := os.ReadDir(dir)
		var after []string
		for _, e := range entries {
			after = append(after, e.Name())
		}
		if !slices.Equal(after, before) {
			t.Errorf("%s left %v", tc.name, after)
		}
	}
}
