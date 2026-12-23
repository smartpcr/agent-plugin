// Package updatefeed is a loopback update feed for tests (architecture.md
// C241): it serves update.json, SHA256SUMS, their .sig files and release
// archives, signed at test time with the Ed25519 keys its caller loads, and the variants a verifier must refuse: a tampered manifest, a
// feed signed with a foreign key, and an archive that is not the one the
// signed files name. It records every request so a test can assert that a
// check fetched only the manifest and its signature.
package updatefeed

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// Only the public halves are embedded: the private ones are read by test files
// (LoadKeys), so no source outside a test holds or names them.
//
//go:embed testdata/*.pub
var publicKeys embed.FS

// Keys are the private halves a feed signs with: Test is the key every
// dsh_testupdatekey build trusts, Foreign one that no build does.
type Keys struct{ Test, Foreign ed25519.PrivateKey }

// LoadKeys reads the base64 seed files at test and foreign, which the calling
// test file names, and requires them to be the pairs of TestPublic and
// ForeignPublic.
func LoadKeys(t testing.TB, test, foreign string) Keys {
	t.Helper()
	load := func(path string, public ed25519.PublicKey) ed25519.PrivateKey {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("updatefeed: %v", err)
		}
		seed, err := decodeKey(raw)
		if err != nil {
			t.Fatalf("updatefeed: %s: %v", path, err)
		}
		key := ed25519.NewKeyFromSeed(seed)
		if !public.Equal(key.Public()) {
			t.Fatalf("updatefeed: %s is not the private half of the committed public key", path)
		}
		return key
	}
	return Keys{Test: load(test, TestPublic()), Foreign: load(foreign, ForeignPublic())}
}

// Variant chooses what the feed serves.
type Variant int

const (
	// Valid: every file signed with the test key and matching its archive.
	Valid Variant = iota
	// Tampered: update.json changed by one byte after it was signed.
	Tampered
	// ForeignKey: update.json and SHA256SUMS signed with a key no build trusts.
	ForeignKey
	// AlteredArchive: the signed files are valid; the archive served is not the
	// one they name (same size, one byte changed).
	AlteredArchive
)

func (v Variant) String() string {
	return [...]string{"valid", "tampered", "foreign-key", "altered-archive"}[v]
}

// Options describe the release the feed offers.
type Options struct {
	// Channel defaults to "stable"; the feed's base URL ends in it.
	Channel string
	// ManifestChannel is the channel update.json names; it defaults to Channel.
	// Another value is a signed release published under the wrong channel.
	ManifestChannel string
	// Version defaults to "99.0.0", newer than any build a test runs.
	Version string
	// Archives maps "goos/goarch" to archive bytes (see Archive). Nil offers one
	// placeholder archive for the running platform.
	Archives       map[string][]byte
	Variant        Variant
	Rollout        *int
	MinimumVersion string
}

// Feed is a running feed.
type Feed struct {
	srv     *httptest.Server
	channel string
	files   map[string][]byte

	mu   sync.Mutex
	reqs []string
}

// New starts a feed for o signed with keys; it stops when t ends.
func New(t testing.TB, keys Keys, o Options) *Feed {
	t.Helper()
	if o.Channel == "" {
		o.Channel = "stable"
	}
	if o.Version == "" {
		o.Version = "99.0.0"
	}
	if o.Archives == nil {
		o.Archives = map[string][]byte{runtime.GOOS + "/" + runtime.GOARCH: []byte("dsh updatefeed placeholder archive\n")}
	}
	files, err := Build(keys, o)
	if err != nil {
		t.Fatalf("updatefeed: %v", err)
	}
	f := &Feed{channel: o.Channel, files: files}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// Build signs the feed's files with keys and returns them by name, without
// serving them.
func Build(keys Keys, o Options) (map[string][]byte, error) {
	signer := keys.Test
	if o.Variant == ForeignKey {
		signer = keys.Foreign
	}
	if len(signer) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("the %s feed has no signing key: load it with LoadKeys", o.Variant)
	}
	named := o.ManifestChannel
	if named == "" {
		named = o.Channel
	}
	m := update.Manifest{
		Channel: named, Version: o.Version, Rollout: o.Rollout, MinimumVersion: o.MinimumVersion,
		PublishedAt: time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC),
	}
	files := map[string][]byte{}
	var sums strings.Builder
	for _, plat := range slices.Sorted(maps.Keys(o.Archives)) {
		goos, goarch, ok := strings.Cut(plat, "/")
		if !ok {
			return nil, fmt.Errorf("archive key %q is not goos/goarch", plat)
		}
		data := o.Archives[plat]
		sum := sha256.Sum256(data)
		name := ArchiveName(o.Version, goos, goarch)
		m.Platforms = append(m.Platforms, update.Platform{OS: goos, Arch: goarch, File: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
		fmt.Fprintf(&sums, "%x  %s\n", sum, name)
		served := bytes.Clone(data)
		if o.Variant == AlteredArchive && len(served) > 0 {
			served[len(served)/2] ^= 0xff
		}
		files[name] = served
	}
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	files[update.ManifestFile] = manifest
	files[update.ManifestSigFile] = Sign(signer, manifest)
	files[update.SumsFile] = []byte(sums.String())
	files[update.SumsSigFile] = Sign(signer, files[update.SumsFile])
	if o.Variant == Tampered {
		// Raise the version by one patch level after signing: the manifest still
		// parses, so only the signature check can refuse it.
		files[update.ManifestFile] = bytes.Replace(manifest, []byte(`"version": "`+o.Version+`"`), []byte(`"version": "`+bumped(o.Version)+`"`), 1)
		if bytes.Equal(files[update.ManifestFile], manifest) {
			return nil, fmt.Errorf("tampering left update.json unchanged")
		}
	}
	return files, nil
}

func (f *Feed) serve(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutPrefix(r.URL.Path, "/"+f.channel+"/")
	if !ok {
		name = r.URL.Path
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, name)
	f.mu.Unlock()
	data, ok := f.files[name]
	if !ok || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	w.Write(data)
}

// URL is the channel's base: update.json is URL()+"/update.json".
func (f *Feed) URL() string { return f.srv.URL + "/" + f.channel }

// Origin is the feed's scheme://host:port, the destination of a permit.
func (f *Feed) Origin() string { return f.srv.URL }

// Requests are the files requested so far, in order.
func (f *Feed) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

// Count is how many times file was requested.
func (f *Feed) Count(file string) int {
	n := 0
	for _, r := range f.Requests() {
		if r == file {
			n++
		}
	}
	return n
}

// File is what the feed serves as name.
func (f *Feed) File(name string) []byte { return bytes.Clone(f.files[name]) }

// Sign returns the base64 text of key's detached Ed25519 signature over data,
// the format of a .sig file.
func Sign(key ed25519.PrivateKey, data []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, data)) + "\n")
}

// TestPublic is Keys.Test's public half.
func TestPublic() ed25519.PublicKey { return readPublic("testdata/test.pub") }

// ForeignPublic is Keys.Foreign's public half.
func ForeignPublic() ed25519.PublicKey { return readPublic("testdata/foreign.pub") }

// TrustRoot trusts the test key, as a dsh_testupdatekey build does.
func TrustRoot() update.TrustRoot {
	return update.TrustRoot{Keys: []update.Key{{ID: "dsh-test-update-1", Public: TestPublic()}}}
}

// ArchiveName is the release archive's name (publish/candidate.go).
func ArchiveName(version, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("dsh_%s_%s_%s%s", version, goos, goarch, ext)
}

// Archive packs bin as a release archive for goos: a zip holding dsh.exe on
// Windows, else a tar.gz holding dsh.
func Archive(goos string, bin []byte) ([]byte, error) {
	var buf bytes.Buffer
	if goos == "windows" {
		zw := zip.NewWriter(&buf)
		w, err := zw.Create("dsh.exe")
		if err == nil {
			_, err = w.Write(bin)
		}
		if cerr := zw.Close(); err == nil {
			err = cerr
		}
		return buf.Bytes(), err
	}
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := tw.WriteHeader(&tar.Header{Name: "dsh", Mode: 0o755, Size: int64(len(bin)), Typeflag: tar.TypeReg})
	if err == nil {
		_, err = tw.Write(bin)
	}
	if cerr := tw.Close(); err == nil {
		err = cerr
	}
	if cerr := gz.Close(); err == nil {
		err = cerr
	}
	return buf.Bytes(), err
}

// readPublic decodes one embedded public key.
func readPublic(name string) ed25519.PublicKey {
	raw, err := publicKeys.ReadFile(name)
	if err != nil {
		panic(err)
	}
	b, err := decodeKey(raw)
	if err != nil {
		panic(fmt.Sprintf("updatefeed: %s: %v", name, err))
	}
	return ed25519.PublicKey(b)
}

// decodeKey decodes a base64 key file: a 32-byte seed or public key.
func decodeKey(raw []byte) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err == nil && len(b) != ed25519.SeedSize {
		err = fmt.Errorf("%d bytes, want %d", len(b), ed25519.SeedSize)
	}
	return b, err
}
func bumped(v string) string {
	i := strings.LastIndexByte(v, '.')
	var n int
	fmt.Sscanf(v[i+1:], "%d", &n)
	return fmt.Sprintf("%s.%d", v[:i], n+1)
}
