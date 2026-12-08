package publish

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite testdata/release/manifest.golden and testdata/update.json.golden from their fixtures")

const (
	testVersion = "1.2.3"
	testCommit  = "0123456789abcdef0123456789abcdef01234567"
	testSigner  = "CN=Fixture Code Signing, O=smartpcr (thumbprint 00FF)"
	signedMark  = "\x00AUTHENTICODE-FIXTURE"
)

var fixtureTime = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// fakeSigner appends a mark to the executable; Verify accepts only a marked file.
type fakeSigner struct{ signErr error }

func (f fakeSigner) Sign(_ context.Context, path string) error {
	if f.signErr != nil {
		return f.signErr
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, signedMark...), 0o644)
}

func (fakeSigner) Verify(_ context.Context, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !bytes.HasSuffix(b, []byte(signedMark)) {
		return "", errors.New("no Authenticode signature")
	}
	return testSigner, nil
}

// recordingClient records every call; tags maps an existing tag to its commit, and
// fail makes the named method return an error.
type recordingClient struct {
	exists   bool
	manifest string // the published release's ManifestFile
	tags     map[string]string
	fail     string
	created  []string // CreateTag calls, "tag commit"
	releases []Release
	deleted  []string
}

func (c *recordingClient) err(method string) error {
	if c.fail == method {
		return errors.New(method + " failed")
	}
	return nil
}

func (c *recordingClient) ReleaseExists(context.Context, string) (bool, error) {
	return c.exists, c.err("ReleaseExists")
}
func (c *recordingClient) TagCommit(_ context.Context, t string) (string, bool, error) {
	at, ok := c.tags[t]
	return at, ok, c.err("TagCommit")
}
func (c *recordingClient) CreateTag(_ context.Context, t, commit string) error {
	if err := c.err("CreateTag"); err != nil {
		return err
	}
	c.created = append(c.created, t+" "+commit)
	return nil
}
func (c *recordingClient) CreateRelease(_ context.Context, r Release) error {
	if err := c.err("CreateRelease"); err != nil {
		return err
	}
	c.releases = append(c.releases, r)
	return nil
}
func (c *recordingClient) PublishedManifest(context.Context, string) (string, error) {
	return c.manifest, c.err("PublishedManifest")
}
func (c *recordingClient) DeleteDraftRelease(_ context.Context, tag string) error {
	if err := c.err("DeleteDraftRelease"); err != nil {
		return err
	}
	c.deleted = append(c.deleted, tag)
	return nil
}

func (c *recordingClient) assertNoCreate(t *testing.T) {
	t.Helper()
	if len(c.created) != 0 || len(c.releases) != 0 || len(c.deleted) != 0 {
		t.Errorf("the client recorded tags %q, %d releases and deletions %q; want no create or delete call", c.created, len(c.releases), c.deleted)
	}
}

func zipBytes(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i < len(files); i += 2 {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: files[i], Method: zip.Store, Modified: fixtureTime})
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(files[i+1]))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tarGzBytes(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.NoCompression)
	tw := tar.NewWriter(gz)
	for i := 0; i < len(files); i += 2 {
		tw.WriteHeader(&tar.Header{Name: files[i], Mode: 0o755, Size: int64(len(files[i+1])), ModTime: fixtureTime, Typeflag: tar.TypeReg})
		tw.Write([]byte(files[i+1]))
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// dryRun is a dry-run release build as GoReleaser leaves it: the six archives of the
// rehearsal (darwin included) and checksums.txt; plus the notice files.
func dryRun(t *testing.T) Plan {
	t.Helper()
	root := t.TempDir()
	dist := filepath.Join(root, "dist")
	var sums strings.Builder
	for _, plat := range []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"} {
		name := archiveName(testVersion, plat)
		var data []byte
		if strings.HasPrefix(plat, "windows/") {
			data = zipBytes(t, "LICENSE", "MIT\n", "dsh.exe", "MZ dsh "+plat)
		} else {
			data = tarGzBytes(t, "LICENSE", "MIT\n", "dsh", "ELF dsh "+plat)
		}
		if err := writeFile(filepath.Join(dist, name), data); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%s  %s\n", sum(data), name)
	}
	if err := writeFile(filepath.Join(dist, ChecksumFile), []byte(sums.String())); err != nil {
		t.Fatal(err)
	}
	var notices []string
	for name, text := range map[string]string{"LICENSE": "MIT License\n", "THIRD_PARTY_NOTICES.md": "# Third-party notices: dsh\n"} {
		p := filepath.Join(root, "notices", name)
		if err := writeFile(p, []byte(text)); err != nil {
			t.Fatal(err)
		}
		notices = append(notices, p)
	}
	return Plan{Version: testVersion, Commit: testCommit, Dist: dist, Out: filepath.Join(root, "out"), Notices: notices,
		Vuln:       VulnResult{Passed: true, Summary: "govulncheck: No vulnerabilities found.", Report: "No vulnerabilities found.\n"},
		Acceptance: acceptanceWheels()}
}

// acceptanceWheels are fixture 39.20 acceptance wheels, one per wheel platform.
func acceptanceWheels() []WheelRecord {
	var out []WheelRecord
	for i, plat := range wheelPlatforms() {
		tag := wheelTags[strings.Replace(plat, "/", "_", 1)]
		if plat == "any" {
			tag = "any"
		}
		out = append(out, WheelRecord{plat, "dsh_sdk-1.2.3rc1-py3-none-" + tag + ".whl", strings.Repeat(fmt.Sprintf("%x", i+10), 64)})
	}
	return out
}

var wheelTags = map[string]string{"linux_amd64": "manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64",
	"linux_arm64": "manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64", "windows_amd64": "win_amd64", "windows_arm64": "win_arm64"}

// fakeWheels stands in for the step-37.5 tool: one stored zip per binary directory,
// carrying that binary, plus the pure wheel.
func fakeWheels(_ context.Context, version, binDir, outDir string) ([]string, error) {
	var out []string
	write := func(tag string, files ...string) error {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for i := 0; i < len(files); i += 2 {
			w, _ := zw.CreateHeader(&zip.FileHeader{Name: files[i], Method: zip.Store, Modified: fixtureTime})
			w.Write([]byte(files[i+1]))
		}
		zw.Close()
		p := filepath.Join(outDir, "dsh_sdk-"+version+"-py3-none-"+tag+".whl")
		out = append(out, p)
		return os.WriteFile(p, buf.Bytes(), 0o644)
	}
	for _, target := range []string{"linux_amd64", "linux_arm64", "windows_amd64", "windows_arm64"} {
		exe := "dsh"
		if strings.HasPrefix(target, "windows") {
			exe = "dsh.exe"
		}
		b, err := os.ReadFile(filepath.Join(binDir, target, exe))
		if err != nil {
			return nil, err
		}
		if err := write(wheelTags[target], WheelBinaryDir+exe, string(b)); err != nil {
			return nil, err
		}
	}
	return out, write("any", "dsh_sdk/__init__.py", "")
}

func step(c *recordingClient, s Signer) Step {
	return Step{Signer: s, Client: c, Wheels: fakeWheels, Provenance: func(context.Context) error { return nil }}
}

// Scenario: Release manifest complete (TC-37; golden testdata/release/manifest.golden).
func TestReleaseManifestComplete(t *testing.T) {
	c := &recordingClient{tags: map[string]string{}}
	cand, err := step(c, fakeSigner{}).Run(t.Context(), dryRun(t))
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "release", "manifest.golden")
	if *update {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI")
		}
		if err := os.WriteFile(golden, []byte(cand.Manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got := cand.Manifest; got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("manifest differs from %s:\n%s", golden, got)
	}
	if strings.Contains(strings.ToLower(strings.TrimSuffix(cand.Manifest, "macOS assets: none (D-4, M4-C-11; 46.5 not run (macos-return-stage))\n")), "darwin") {
		t.Error("the manifest names a darwin asset")
	}
	if len(c.releases) != 1 || len(c.releases[0].Assets) != len(cand.Assets) || c.releases[0].Commit != testCommit {
		t.Fatalf("releases %+v", c.releases)
	}
	wantTags := []string{"src/go/v1.2.3 " + testCommit, "src/harness/v1.2.3 " + testCommit, "src/sdk/v1.2.3 " + testCommit}
	if fmt.Sprint(c.created) != fmt.Sprint(wantTags) {
		t.Errorf("tags %q, want %q", c.created, wantTags)
	}
	own, err := readChecksums(cand.Assets[len(cand.Assets)-1].Path)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range cand.Assets[:len(cand.Assets)-1] {
		if own[a.Name] != a.SHA256 {
			t.Errorf("%s: dsh_checksums.txt records %q, the asset is %s", a.Name, own[a.Name], a.SHA256)
		}
	}
}

// Scenario: Unsigned Windows build cannot publish (in-process; 46.6, M4-C-16).
func TestUnsignedWindowsBuildCannotPublish(t *testing.T) {
	for name, s := range map[string]Signer{
		"signer fails":       fakeSigner{signErr: errors.New("certificate not available")},
		"signature unproved": noopSigner{},
	} {
		c := &recordingClient{tags: map[string]string{}}
		_, err := step(c, s).Run(t.Context(), dryRun(t))
		if err == nil || !strings.Contains(err.Error(), "unsigned Windows build never publishes") {
			t.Errorf("%s: err %v, want a refusal naming the unsigned Windows build", name, err)
		}
		c.assertNoCreate(t)
	}
}

// noopSigner "signs" nothing; Verify then finds no signature.
type noopSigner struct{}

func (noopSigner) Sign(context.Context, string) error { return nil }
func (noopSigner) Verify(ctx context.Context, p string) (string, error) {
	return fakeSigner{}.Verify(ctx, p)
}

// Scenario: A darwin asset in the publish list blocks publication; so do an unsigned
// Windows archive, a failed vulnerability check and a missing provenance check.
func TestPublishRefusesBeforeAnyCreate(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		edit       func(*Candidate, *Step)
	}{
		{"darwin asset", "dsh_1.2.3_darwin_arm64.tar.gz is a macOS asset", func(c *Candidate, _ *Step) {
			c.Assets = append(c.Assets, Asset{Name: "dsh_1.2.3_darwin_arm64.tar.gz", Kind: KindArchive, Platform: "darwin/arm64"})
		}},
		{"windows signature dropped", "dsh_1.2.3_windows_arm64.zip: its dsh.exe has no verified signature", func(c *Candidate, _ *Step) {
			delete(c.Signatures, "windows/arm64")
		}},
		{"vulnerability check failed", "the vulnerability check did not pass", func(c *Candidate, _ *Step) { c.Vuln.Passed = false }},
		{"no provenance check", "no wheel provenance check", func(_ *Candidate, s *Step) { s.Provenance = nil }},
		{"provenance fails", "step 39.20", func(_ *Candidate, s *Step) {
			s.Provenance = func(context.Context) error { return errors.New("step 39.20 must be rerun") }
		}},
	} {
		c := &recordingClient{tags: map[string]string{}}
		s := step(c, fakeSigner{})
		cand, err := s.Prepare(t.Context(), dryRun(t))
		if err != nil {
			t.Fatal(err)
		}
		tc.edit(cand, &s)
		if err := s.Publish(t.Context(), cand); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.want)
		}
		c.assertNoCreate(t)
	}
}

// A Windows wheel must carry the signed dsh.exe, not the unsigned build (M4-C-16).
func TestWindowsWheelCarriesSignedBinary(t *testing.T) {
	c := &recordingClient{tags: map[string]string{}}
	s := step(c, fakeSigner{})
	p := dryRun(t)
	s.Wheels = func(ctx context.Context, v, bin, out string) ([]string, error) {
		exe := filepath.Join(bin, "windows_amd64", "dsh.exe")
		if err := os.WriteFile(exe, []byte("MZ dsh windows/amd64"), 0o644); err != nil { // the unsigned build
			return nil, err
		}
		return fakeWheels(ctx, v, bin, out)
	}
	if _, err := s.Run(t.Context(), p); err == nil || !strings.Contains(err.Error(), "does not carry the signed dsh.exe of windows/amd64") {
		t.Errorf("err %v", err)
	}
	c.assertNoCreate(t)
}

// stampedSigner signs like fakeSigner but with its own timestamp, so two signing runs
// of one binary give different bytes, as a new Authenticode timestamp does.
type stampedSigner struct {
	fakeSigner
	stamp string
}

func (s stampedSigner) Sign(_ context.Context, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(append(b, s.stamp...), signedMark...), 0o644)
}

// A re-run against an existing release creates nothing twice and carries the wheels of
// the published manifest, not its own re-signed ones; a module tag on another commit is
// refused (DH-ADR-TOOLCHAIN-13).
func TestRerunCreatesNothingTwice(t *testing.T) {
	first, err := step(&recordingClient{tags: map[string]string{}}, stampedSigner{stamp: " ts1"}).Run(t.Context(), dryRun(t))
	if err != nil {
		t.Fatal(err)
	}
	c := &recordingClient{exists: true, manifest: first.Manifest, tags: map[string]string{}}
	again, err := step(c, stampedSigner{stamp: " ts2"}).Run(t.Context(), dryRun(t))
	if err != nil {
		t.Fatal(err)
	}
	c.assertNoCreate(t)
	if !again.Republished || !slices.Equal(again.WheelPairs, first.WheelPairs) {
		t.Errorf("re-run wheels %+v (republished %v), want the published %+v", again.WheelPairs, again.Republished, first.WheelPairs)
	}
	var rebuilt string
	for _, a := range again.Assets {
		if a.Kind == KindWheel && a.Platform == "windows/amd64" {
			rebuilt = a.SHA256
		}
	}
	if rebuilt == "" || slices.ContainsFunc(first.WheelPairs, func(p WheelPair) bool { return p.Release.SHA256 == rebuilt }) {
		t.Fatalf("the re-signed windows/amd64 wheel %q should differ from every published wheel", rebuilt)
	}
	for _, tc := range []struct{ name, manifest, fail, want string }{
		{"unreadable", "", "PublishedManifest", "cannot be read"},
		{"other commit", strings.Replace(first.Manifest, "commit: "+testCommit, "commit: "+strings.Repeat("f", 40), 1), "", "does not name release"},
		{"no wheels", first.Manifest[:strings.Index(first.Manifest, "python wheels")], "", "lists no wheel"},
		{"no acceptance", strings.Replace(first.Manifest, " acceptance: dsh_sdk-1.2.3rc1-py3-none-win_arm64.whl", " acceptance: none recorded", 1), "", "is not a release wheel beside"},
		{"other acceptance", strings.Replace(first.Manifest, "rc1-py3-none-win_arm64.whl", "rc2-py3-none-win_arm64.whl", 1), "", "not the DH-S-39 record's"},
	} {
		c := &recordingClient{exists: true, manifest: tc.manifest, fail: tc.fail, tags: map[string]string{}}
		if _, err := step(c, fakeSigner{}).Run(t.Context(), dryRun(t)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.want)
		}
		c.assertNoCreate(t)
	}
	c = &recordingClient{tags: map[string]string{"src/harness/v1.2.3": "fedcba9876543210fedcba9876543210fedcba98"}}
	if _, err := step(c, fakeSigner{}).Run(t.Context(), dryRun(t)); err == nil || !strings.Contains(err.Error(), "must be on one commit") {
		t.Errorf("err %v", err)
	}
	c.assertNoCreate(t)
}

// Scenario: Python change after S39 blocks publication (the outline of e2e-scenarios
// Phase 14, "Wheel provenance gates publication").
func TestWheelProvenance(t *testing.T) {
	const closed, change, later = "c1050000000000000000000000000000000000c1", "a1000000000000000000000000000000000000a1", "b2000000000000000000000000000000000000b2"
	for _, tc := range []struct {
		name    string
		changed string
		runs    []string
		want    string // "" when allowed
	}{
		{"python client", "src/sdk/python/harness/session.py", []string{closed}, "step 39.20 must be rerun"},
		{"wheel tool", "src/harness/internal/release/pywheel/pywheel.go", []string{closed}, "(37.5)"},
		{"binary lookup", "src/sdk/python/dsh_sdk/runtime.py", []string{closed}, "(37.6)"},
		{"binary lookup, rerun after", "src/sdk/python/dsh_sdk/runtime.py", []string{later, later[:7]}, ""},
		{"binary lookup, one lane rerun", "src/sdk/python/dsh_sdk/runtime.py", []string{later, closed}, "step 39.20 must be rerun"},
		{"windows signing only", "tools/harness-gate/publish/signtool.go", []string{closed}, ""},
	} {
		p := Provenance{ClosureCommit: closed, WheelRuns: tc.runs,
			After: []Commit{{SHA: change, Paths: []string{tc.changed}}, {SHA: later, Paths: []string{"docs/operator/guide.md"}}}}
		err := p.Check()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v, want allowed", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "39.20")):
			t.Errorf("%s: %v, want blocked naming %q and step 39.20", tc.name, err, tc.want)
		}
		if tc.want == "" {
			continue
		}
		c := &recordingClient{tags: map[string]string{}}
		s := step(c, fakeSigner{})
		s.Provenance = func(context.Context) error { return p.Check() }
		if _, err := s.Run(t.Context(), dryRun(t)); err == nil {
			t.Errorf("%s: published", tc.name)
		}
		c.assertNoCreate(t)
	}
	if err := (Provenance{}).Check(); err == nil || !strings.Contains(err.Error(), "no closure commit") {
		t.Errorf("open DH-S-39: %v", err)
	}
}

// The re-signed Windows archive keeps each entry's name, method and time, and every
// entry carries the extended-timestamp extra (0x5455) at most once (46.7).
func TestReplaceZipEntryKeepsCanonicalHeaders(t *testing.T) {
	data, err := replaceZipEntry(zipBytes(t, "LICENSE", "MIT\n", "dsh.exe", "MZ dsh"), "dsh.exe", []byte("MZ dsh signed"))
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"LICENSE": "MIT\n", "dsh.exe": "MZ dsh signed"}
	for _, e := range zr.File {
		if n := extraFieldCount(t, e.Extra, 0x5455); n > 1 {
			t.Errorf("%s: extra holds the 0x5455 timestamp field %d times, want at most once", e.Name, n)
		}
		if e.Method != zip.Store || !e.Modified.Equal(fixtureTime) {
			t.Errorf("%s: method %d, modified %v; want stored at %v", e.Name, e.Method, e.Modified, fixtureTime)
		}
		rc, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != want[e.Name] {
			t.Errorf("%s: content %q, want %q", e.Name, b, want[e.Name])
		}
		delete(want, e.Name)
	}
	if len(want) != 0 {
		t.Errorf("rewritten archive lacks %v", want)
	}
}

// extraFieldCount counts the zip extra fields with header ID id.
func extraFieldCount(t *testing.T, extra []byte, id uint16) int {
	t.Helper()
	n := 0
	for len(extra) > 0 {
		if len(extra) < 4 {
			t.Fatalf("truncated extra field header % x", extra)
		}
		size := int(binary.LittleEndian.Uint16(extra[2:4]))
		if len(extra) < 4+size {
			t.Fatalf("truncated extra field % x", extra)
		}
		if binary.LittleEndian.Uint16(extra[:2]) == id {
			n++
		}
		extra = extra[4+size:]
	}
	return n
}
