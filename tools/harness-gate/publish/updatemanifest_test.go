package publish

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The committed fixed candidate (testdata/candidate: the four public archives and
// their checksums.txt) and the committed test update key pair (testdata/updatekey).
const candidateDir = "testdata/candidate"

var updateGolden = filepath.Join("testdata", "update.json.golden")

func testUpdateKey(t *testing.T) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	seed, err := os.ReadFile(filepath.Join("testdata", "updatekey", "test.key"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseUpdateKey(string(seed))
	if err != nil {
		t.Fatal(err)
	}
	pubText, err := os.ReadFile(filepath.Join("testdata", "updatekey", "test.pub"))
	if err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(pubText)))
	if err != nil {
		t.Fatal(err)
	}
	if !key.Public().(ed25519.PublicKey).Equal(ed25519.PublicKey(pub)) || strings.TrimSpace(string(pubText)) != TestUpdatePublicKey {
		t.Fatalf("testdata/updatekey: test.key, test.pub and TestUpdatePublicKey are not one key pair")
	}
	return key, pub
}

// fixedCandidate is the committed candidate as Prepare describes it.
func fixedCandidate(t *testing.T) *Candidate {
	t.Helper()
	sums, err := readChecksums(filepath.Join(candidateDir, ChecksumFile))
	if err != nil {
		t.Fatal(err)
	}
	c := &Candidate{Tag: Tag(testVersion), Version: testVersion, Commit: testCommit}
	for _, plat := range PublicTargets {
		name := archiveName(testVersion, plat)
		c.Assets = append(c.Assets, Asset{Name: name, Path: filepath.Join(candidateDir, name), Kind: KindArchive, Platform: plat, SHA256: sums[name]})
	}
	return c
}

var fixedPublishedAt = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func testKeyStep(key ed25519.PrivateKey) UpdateMetadata {
	return UpdateMetadata{Kind: ReleaseTestKey, Key: key, Channel: DefaultUpdateChannel, PublishedAt: fixedPublishedAt, TestKeyBuild: true}
}

// Scenario: Manifest rendered and verifiable (M5-TC-12; golden testdata/update.json.golden).
func TestUpdateManifestRenderedAndVerifiable(t *testing.T) {
	key, pub := testUpdateKey(t)
	dir := t.TempDir()
	assets, err := testKeyStep(key).Write(t.Context(), dir, fixedCandidate(t))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range assets {
		names = append(names, a.Name)
	}
	if !slices.Equal(names, UpdateMetadataFiles) {
		t.Fatalf("assets %q, want %q", names, UpdateMetadataFiles)
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	manifest := read(UpdateManifestFile)
	if *update {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI")
		}
		if err := os.WriteFile(updateGolden, manifest, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(updateGolden)
	if err != nil {
		t.Fatal(err)
	}
	if string(manifest) != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("%s differs from %s:\n%s", UpdateManifestFile, updateGolden, manifest)
	}
	sums := read(UpdateSumsFile)
	if dist, _ := os.ReadFile(filepath.Join(candidateDir, ChecksumFile)); string(sums) != strings.ReplaceAll(string(dist), "\r\n", "\n") {
		t.Errorf("%s lists other archives than the candidate's %s:\n%s", UpdateSumsFile, ChecksumFile, sums)
	}
	for data, sig := range map[string]string{UpdateManifestFile: UpdateManifestSigFile, UpdateSumsFile: UpdateSumsSigFile} {
		if err := VerifyUpdateSignature(pub, read(data), read(sig)); err != nil {
			t.Errorf("%s under the test public key: %v", sig, err)
		}
		if err := VerifyUpdateSignature(pub, append(read(data), ' '), read(sig)); err == nil {
			t.Errorf("%s verifies a changed %s", sig, data)
		}
	}
	other := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	if err := VerifyUpdateSignature(other, manifest, read(UpdateManifestSigFile)); err == nil {
		t.Error("update.json.sig verifies under a foreign key")
	}
}

// updateFilesIn lists the update-metadata files anywhere under dir.
func updateFilesIn(t *testing.T, dir string) []string {
	t.Helper()
	var found []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && slices.Contains(UpdateMetadataFiles, d.Name()) {
			found = append(found, p)
		}
		return nil
	})
	return found
}

// Scenario: Invoked metadata step without a key fails closed (service:tempfs).
func TestUpdateMetadataWithoutKeyFailsClosed(t *testing.T) {
	dir := t.TempDir()
	if _, err := testKeyStep(nil).Write(t.Context(), dir, fixedCandidate(t)); err == nil || !strings.Contains(err.Error(), CodeUpdateKeyMissing) || !strings.Contains(err.Error(), UpdateKeyEnv) {
		t.Errorf("err %v, want %s naming %s", err, CodeUpdateKeyMissing, UpdateKeyEnv)
	}
	if f := updateFilesIn(t, dir); len(f) != 0 {
		t.Errorf("wrote %q", f)
	}

	// Through the publish step for channel stable: nothing is published either.
	c := &recordingClient{tags: map[string]string{}}
	s := step(c, fakeSigner{})
	s.Kind, s.UpdateMetadata = ReleaseTestKey, testKeyStep(nil).Write
	p := dryRun(t)
	if _, err := s.Run(t.Context(), p); err == nil || !strings.Contains(err.Error(), CodeUpdateKeyMissing) {
		t.Errorf("publish step: err %v, want %s", err, CodeUpdateKeyMissing)
	}
	if f := updateFilesIn(t, p.Out); len(f) != 0 {
		t.Errorf("publish step wrote %q", f)
	}
	c.assertNoCreate(t)
	s.UpdateMetadata = nil
	if _, err := s.Run(t.Context(), dryRun(t)); err == nil || !strings.Contains(err.Error(), CodeUpdateKeyMissing) {
		t.Errorf("no step: err %v, want %s", err, CodeUpdateKeyMissing)
	}
	c.assertNoCreate(t)
}

// Scenario: Test key refused for a public release (in-process), and the other
// release-kind checks: the test key only with dsh_testupdatekey, a test-key release
// only with the test key, and a public release never runs the step.
func TestReleaseKindCheck(t *testing.T) {
	key, _ := testUpdateKey(t)
	foreign := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	for _, tc := range []struct {
		name   string
		kind   ReleaseKind
		key    ed25519.PrivateKey
		tagged bool
		want   string
	}{
		{"test key, public", ReleasePublic, key, true, CodeTestKeyPublic},
		{"test key, public, untagged", ReleasePublic, key, false, CodeTestKeyPublic},
		{"test key, no kind", "", key, true, CodeTestKeyPublic},
		{"public without a key", ReleasePublic, nil, false, ""},
		{"test-key without a key", ReleaseTestKey, nil, true, CodeUpdateKeyMissing},
		{"test-key, untagged", ReleaseTestKey, key, false, CodeTestKeyUntagged},
		{"test-key, foreign key", ReleaseTestKey, foreign, true, CodeUpdateKeyNotTest},
		{"test-key, tagged", ReleaseTestKey, key, true, ""},
		{"unknown kind", "nightly", key, true, "neither"},
	} {
		err := CheckReleaseKind(tc.kind, tc.key, tc.tagged)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.want)
		}
	}
	u := testKeyStep(key)
	u.Kind = ReleasePublic
	dir := t.TempDir()
	if _, err := u.Write(t.Context(), dir, fixedCandidate(t)); err == nil || !strings.Contains(err.Error(), CodeUpdateMetaPublic) {
		t.Errorf("public Write: err %v, want %s", err, CodeUpdateMetaPublic)
	}
	if f := updateFilesIn(t, dir); len(f) != 0 {
		t.Errorf("public Write wrote %q", f)
	}
	for _, s := range []string{"", "  "} {
		if k, err := ParseUpdateKey(s); k != nil || err != nil {
			t.Errorf("ParseUpdateKey(%q) = %v, %v; want no key", s, k, err)
		}
	}
	if _, err := ParseUpdateKey(base64.StdEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Error("a 5-byte key parsed")
	}
	if k, err := ParseUpdateKey(base64.StdEncoding.EncodeToString(key)); err != nil || !IsTestUpdateKey(k) {
		t.Errorf("the 64-byte test key: %v", err)
	}
}

// A test-key release attaches the four files, lists them in its manifest and evidence,
// and Publish rechecks their bytes; a public release attaches none, records
// NoUpdateMetadata, never calls the step, and refuses an update-metadata asset.
func TestReleaseKindPublishes(t *testing.T) {
	key, _ := testUpdateKey(t)
	c := &recordingClient{tags: map[string]string{}}
	s := step(c, fakeSigner{})
	s.Kind, s.UpdateMetadata = ReleaseTestKey, testKeyStep(key).Write
	cand, err := s.Run(t.Context(), dryRun(t))
	if err != nil {
		t.Fatal(err)
	}
	var attached []string
	for _, a := range c.releases[0].Assets {
		if a.Kind == KindUpdateMetadata {
			attached = append(attached, a.Name)
		}
	}
	if !slices.Equal(attached, UpdateMetadataFiles) {
		t.Errorf("attached update metadata %q, want %q", attached, UpdateMetadataFiles)
	}
	for _, n := range UpdateMetadataFiles {
		if !strings.Contains(cand.Manifest, "\n  "+n+" sha256:") || !strings.Contains(cand.ReleaseEvidence(), "\n  "+n+" sha256:") {
			t.Errorf("%s is not listed in the manifest and the evidence", n)
		}
	}
	if strings.Contains(cand.ReleaseEvidence(), NoUpdateMetadata) {
		t.Error("a test-key release records no update metadata")
	}

	calls := 0
	c = &recordingClient{tags: map[string]string{}}
	s = step(c, fakeSigner{})
	s.Kind = ReleasePublic
	s.UpdateMetadata = func(ctx context.Context, dir string, c *Candidate) ([]Asset, error) {
		calls++
		return testKeyStep(key).Write(ctx, dir, c)
	}
	p := dryRun(t)
	cand, err = s.Run(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || len(updateFilesIn(t, p.Out)) != 0 || !strings.HasSuffix(cand.ReleaseEvidence(), "\n"+NoUpdateMetadata+"\n") {
		t.Errorf("public release: %d step calls, files %q, evidence:\n%s", calls, updateFilesIn(t, p.Out), cand.ReleaseEvidence())
	}
	for _, a := range c.releases[0].Assets {
		if slices.Contains(UpdateMetadataFiles, a.Name) {
			t.Errorf("public release attached %s", a.Name)
		}
	}

	c = &recordingClient{tags: map[string]string{}}
	s = step(c, fakeSigner{})
	cand, err = s.Prepare(t.Context(), dryRun(t))
	if err != nil {
		t.Fatal(err)
	}
	extra, err := put(t.TempDir(), UpdateManifestFile, []byte("{}\n"), KindManifest, "")
	if err != nil {
		t.Fatal(err)
	}
	cand.Assets = append(cand.Assets, extra)
	if err := s.Publish(t.Context(), cand); err == nil || !strings.Contains(err.Error(), "a public release attaches no update metadata") {
		t.Errorf("public candidate with update.json: err %v", err)
	}
	c.assertNoCreate(t)
}

// A test-key re-run against an existing release attaches nothing: its evidence says so,
// lists the published manifest's wheels, and lists none of its own rebuilt assets
// (re-signed wheels, a new update.json and .sig) as attached.
func TestRepublishedEvidenceListsNothingAttached(t *testing.T) {
	key, _ := testUpdateKey(t)
	s := step(&recordingClient{tags: map[string]string{}}, stampedSigner{stamp: " ts1"})
	s.Kind, s.UpdateMetadata = ReleaseTestKey, testKeyStep(key).Write
	first, err := s.Run(t.Context(), dryRun(t))
	if err != nil {
		t.Fatal(err)
	}
	c := &recordingClient{exists: true, manifest: first.Manifest, tags: map[string]string{}}
	s = step(c, stampedSigner{stamp: " ts2"})
	s.Kind, s.UpdateMetadata = ReleaseTestKey, testKeyStep(key).Write
	again, err := s.Run(t.Context(), dryRun(t))
	if err != nil {
		t.Fatal(err)
	}
	c.assertNoCreate(t)
	ev := again.ReleaseEvidence()
	if !again.Republished || !strings.Contains(ev, "\n"+RepublishedAssets+"\n") || strings.Contains(ev, "\nattached assets:\n") {
		t.Fatalf("republished %v, evidence:\n%s", again.Republished, ev)
	}
	published := map[string]bool{}
	for _, p := range first.WheelPairs {
		line := "\n  " + p.Release.Name + " sha256:" + p.Release.SHA256 + "\n"
		published[line] = true
		if !strings.Contains(ev, line) {
			t.Errorf("published wheel %s is not in the evidence:\n%s", p.Release.Name, ev)
		}
	}
	for _, a := range again.Assets {
		if line := "\n  " + a.Name + " sha256:" + a.SHA256 + "\n"; !published[line] && strings.Contains(ev, line) {
			t.Errorf("the re-run's own %s is listed in the evidence:\n%s", a.Name, ev)
		}
	}
	for _, n := range UpdateMetadataFiles {
		if strings.Contains(ev, " "+n+" sha256:") {
			t.Errorf("the re-run's %s is listed as attached:\n%s", n, ev)
		}
	}
}
