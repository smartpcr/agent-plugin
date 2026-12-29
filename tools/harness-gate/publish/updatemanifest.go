package publish

// The update-metadata step (C243; harness:DSH-M5 Stage 3.7; architecture.md sec. 4.3,
// DH-ADR-ELECTRONUPDATER-1). For one channel it writes update.json from the candidate's
// archives and SHA256SUMS over those archives, signs both with the Ed25519 update key
// into the detached update.json.sig and SHA256SUMS.sig (the raw 64-byte signature,
// base64), and returns the four files as release assets.
//
// D-M5-6 defers the production update key beyond M5 (tech-spec M5-C-5, M5-I-14): a
// public release never runs the step, attaches none of the four files and records
// NoUpdateMetadata in its evidence. Only a test-key release (the private feed of the
// guarded runs) runs it, and only with the committed test key on a harness-gate built
// with the dsh_testupdatekey tag. Once the step runs it fails closed without a key; it
// never falls back to the test key, and the test key is refused for a public release
// (R-10).

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ReleaseKind says whether a release carries update metadata.
type ReleaseKind string

const (
	// ReleasePublic is every public M5 release: no update metadata (D-M5-6). It is
	// also what a Step with no Kind does.
	ReleasePublic ReleaseKind = "public"
	// ReleaseTestKey is a private-feed release signed with the test update key.
	ReleaseTestKey ReleaseKind = "test-key"
)

// ParseReleaseKind reads a --release-kind value.
func ParseReleaseKind(s string) (ReleaseKind, error) {
	switch k := ReleaseKind(s); k {
	case ReleasePublic, ReleaseTestKey:
		return k, nil
	}
	return "", fmt.Errorf("release kind %q is neither %q nor %q", s, ReleasePublic, ReleaseTestKey)
}

// The four update-metadata files, in the order they are attached.
const (
	UpdateManifestFile    = "update.json"
	UpdateManifestSigFile = "update.json.sig"
	UpdateSumsFile        = "SHA256SUMS"
	UpdateSumsSigFile     = "SHA256SUMS.sig"
	KindUpdateMetadata    = "update-metadata"
	DefaultUpdateChannel  = "stable"
	// NoUpdateMetadata is the release-evidence line of a public M5 release.
	NoUpdateMetadata = "update metadata: none (D-M5-6)"
	// UpdateKeyEnv holds the Ed25519 update key, base64: its 32-byte seed or its
	// 64-byte private key. It is a secret of its own, never DSH_SIGN_PFX.
	UpdateKeyEnv = "DSH_UPDATE_KEY"
)

// UpdateMetadataFiles are the four files the step writes and attaches.
var UpdateMetadataFiles = []string{UpdateManifestFile, UpdateManifestSigFile, UpdateSumsFile, UpdateSumsSigFile}

// Refusal codes of the update-metadata step.
const (
	CodeTestKeyPublic     = "publish/test-key-public"
	CodeUpdateKeyMissing  = "publish/update-key-missing"
	CodeTestKeyUntagged   = "publish/test-key-untagged"
	CodeUpdateKeyNotTest  = "publish/update-key-not-test"
	CodeUpdateMetaPublic  = "publish/update-metadata-public"
	CodeUpdateChannelName = "publish/update-channel"
)

// TestUpdatePublicKey is the public half of the committed test update key
// (testdata/updatekey/test.pub). It is always compiled in, so that the test key can be
// recognised and refused; the key is accepted only when TestUpdateKeyBuild is set.
const TestUpdatePublicKey = "k+26pFmLVqX/W0Va8detKGfYX09FTS7WtiIbvcPbRRI="

// UpdateManifest is update.json (architecture.md sec. 4.3). It carries no installation
// id and no running version: the fetch that reads it sends neither.
type UpdateManifest struct {
	Channel     string           `json:"channel"`
	Version     string           `json:"version"`
	PublishedAt string           `json:"publishedAt"`
	Platforms   []UpdatePlatform `json:"platforms"`
}

// UpdatePlatform is one archive of the release.
type UpdatePlatform struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

var channelName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// ParseUpdateKey reads the base64 value of UpdateKeyEnv; empty is no key (nil, nil).
func ParseUpdateKey(s string) (ed25519.PrivateKey, error) {
	if s = strings.TrimSpace(s); s == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("%s is not base64: %w", UpdateKeyEnv, err)
	}
	switch len(b) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(b), nil
	case ed25519.PrivateKeySize:
		k := ed25519.PrivateKey(b)
		if !bytes.Equal(ed25519.NewKeyFromSeed(k.Seed()), k) {
			return nil, fmt.Errorf("%s: the 64-byte private key's public half does not match its seed", UpdateKeyEnv)
		}
		return k, nil
	}
	return nil, fmt.Errorf("%s holds %d bytes, not an Ed25519 seed (%d) or private key (%d)", UpdateKeyEnv, len(b), ed25519.SeedSize, ed25519.PrivateKeySize)
}

// IsTestUpdateKey reports whether k is the committed test update key.
func IsTestUpdateKey(k ed25519.PrivateKey) bool {
	if len(k) != ed25519.PrivateKeySize {
		return false
	}
	return base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey)) == TestUpdatePublicKey
}

// CheckReleaseKind is the release-kind check, run before any file is opened. A public
// release refuses the test key (publish/test-key-public) and otherwise needs no key,
// since it never runs the step. A test-key release needs a key (fails closed), the key
// must be the test key, and the test key is accepted only when testKeyBuild is set.
func CheckReleaseKind(kind ReleaseKind, key ed25519.PrivateKey, testKeyBuild bool) error {
	switch kind {
	case ReleasePublic, "":
		if key != nil && IsTestUpdateKey(key) {
			return fmt.Errorf("%s: the test update key is refused for a public release (D-M5-6, R-10)", CodeTestKeyPublic)
		}
		return nil
	case ReleaseTestKey:
		switch {
		case key == nil:
			return fmt.Errorf("%s: no update key: %s is not set, so the update-metadata step fails closed and writes nothing (M5-C-5); it never falls back to the test key", CodeUpdateKeyMissing, UpdateKeyEnv)
		case !IsTestUpdateKey(key):
			return fmt.Errorf("%s: a %s release is signed with the committed test update key only; no production update key exists in M5 (D-M5-6)", CodeUpdateKeyNotTest, ReleaseTestKey)
		case !testKeyBuild:
			return fmt.Errorf("%s: the test update key is accepted only by a harness-gate built with -tags dsh_testupdatekey (D-M5-6)", CodeTestKeyUntagged)
		}
		return nil
	}
	_, err := ParseReleaseKind(string(kind))
	return err
}

// UpdateMetadata is the update-metadata step of one channel.
type UpdateMetadata struct {
	Kind         ReleaseKind
	Key          ed25519.PrivateKey
	Channel      string
	PublishedAt  time.Time
	TestKeyBuild bool // TestUpdateKeyBuild in the publish command
}

// Write writes the four files for c's archives into dir and returns them as assets.
// Every check comes before the first write; a failed write removes what it wrote.
func (u UpdateMetadata) Write(_ context.Context, dir string, c *Candidate) ([]Asset, error) {
	if u.Kind != ReleaseTestKey {
		return nil, fmt.Errorf("%s: a %q release never runs the update-metadata step (D-M5-6)", CodeUpdateMetaPublic, u.Kind)
	}
	if err := CheckReleaseKind(u.Kind, u.Key, u.TestKeyBuild); err != nil {
		return nil, err
	}
	if !channelName.MatchString(u.Channel) {
		return nil, fmt.Errorf("%s: channel %q is not a lower-case name", CodeUpdateChannelName, u.Channel)
	}
	if u.PublishedAt.IsZero() {
		return nil, errors.New("the update manifest has no publication time")
	}
	m, sums, err := renderUpdate(c, u.Channel, u.PublishedAt)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{
		UpdateManifestFile:    m,
		UpdateManifestSigFile: detachedSig(u.Key, m),
		UpdateSumsFile:        sums,
		UpdateSumsSigFile:     detachedSig(u.Key, sums),
	}
	var assets []Asset
	for _, name := range UpdateMetadataFiles {
		a, err := put(dir, name, files[name], KindUpdateMetadata, "")
		if err != nil {
			for _, w := range append(assets, a) {
				os.Remove(w.Path)
			}
			return nil, fmt.Errorf("writing %s: %w", name, err)
		}
		assets = append(assets, a)
	}
	return assets, nil
}

// detachedSig is the .sig file of data: base64 of its raw 64-byte signature.
func detachedSig(k ed25519.PrivateKey, data []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(k, data)))
}

// renderUpdate is update.json and SHA256SUMS of c's archives, each reread from disk
// and checked against the SHA-256 the candidate recorded.
func renderUpdate(c *Candidate, channel string, at time.Time) (manifest, sums []byte, err error) {
	var archives []Asset
	for _, a := range c.Assets {
		if a.Kind == KindArchive {
			archives = append(archives, a)
		}
	}
	if len(archives) == 0 {
		return nil, nil, fmt.Errorf("%s has no archive to list in %s", c.Tag, UpdateManifestFile)
	}
	slices.SortFunc(archives, func(x, y Asset) int { return strings.Compare(x.Platform, y.Platform) })
	m := UpdateManifest{Channel: channel, Version: c.Version, PublishedAt: at.UTC().Format(time.RFC3339)}
	var list strings.Builder
	for _, a := range archives {
		if isMacOS(a) {
			return nil, nil, fmt.Errorf("%s is a macOS asset; no update metadata lists one (D-4, M4-C-11)", a.Name)
		}
		data, err := os.ReadFile(a.Path)
		if err != nil {
			return nil, nil, err
		}
		if got := sum(data); got != a.SHA256 {
			return nil, nil, fmt.Errorf("%s: SHA-256 %s, but the candidate recorded %s", a.Name, got, a.SHA256)
		}
		goos, goarch, ok := strings.Cut(a.Platform, "/")
		if !ok {
			return nil, nil, fmt.Errorf("%s: platform %q is not goos/goarch", a.Name, a.Platform)
		}
		m.Platforms = append(m.Platforms, UpdatePlatform{OS: goos, Arch: goarch, File: a.Name, Size: int64(len(data)), SHA256: a.SHA256})
		fmt.Fprintf(&list, "%s  %s\n", a.SHA256, a.Name)
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return append(out, '\n'), []byte(list.String()), nil
}

// VerifyUpdateSignature checks a detached .sig (base64 of the raw 64-byte signature)
// of data under pub.
func VerifyUpdateSignature(pub ed25519.PublicKey, data, sig []byte) error {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil {
		return fmt.Errorf("the signature is not base64: %w", err)
	}
	if len(raw) != ed25519.SignatureSize || !ed25519.Verify(pub, data, raw) {
		return errors.New("the Ed25519 signature does not verify")
	}
	return nil
}

// updateMetadata runs the step for a test-key release and appends its four assets to
// c; any other release records NoUpdateMetadata and never calls it.
func (s Step) updateMetadata(ctx context.Context, dir string, c *Candidate) error {
	c.Kind = s.Kind
	if c.Kind == "" {
		c.Kind = ReleasePublic
	}
	if c.Kind != ReleaseTestKey {
		c.UpdateMetadata = NoUpdateMetadata
		return nil
	}
	if s.UpdateMetadata == nil {
		return fmt.Errorf("%s: a %s release has no update-metadata step, so nothing is built (M5-C-5)", CodeUpdateKeyMissing, ReleaseTestKey)
	}
	assets, err := s.UpdateMetadata(ctx, dir, c)
	if err != nil {
		return fmt.Errorf("update metadata: %w", err)
	}
	var names []string
	for _, a := range assets {
		if a.Kind != KindUpdateMetadata {
			return fmt.Errorf("update metadata: %s is not an update-metadata asset", a.Name)
		}
		names = append(names, a.Name)
	}
	if !slices.Equal(names, UpdateMetadataFiles) {
		return fmt.Errorf("update metadata: wrote %q, want %q", names, UpdateMetadataFiles)
	}
	c.Assets = append(c.Assets, assets...)
	c.UpdateMetadata = fmt.Sprintf("update metadata: %s (%s, C243)", strings.Join(names, ", "), ReleaseTestKey)
	return nil
}

// ReleaseEvidenceFile is the release evidence the publish command writes.
const ReleaseEvidenceFile = "release-evidence.md"

// RepublishedAssets is the attached-assets line of a re-run against an existing release.
const RepublishedAssets = "attached assets: none (the release already existed; nothing was attached by this run, and its published " + ManifestFile + " is the evidence)"

// ReleaseEvidence is the release evidence of a published candidate: its kind, every
// attached asset and the update-metadata line (NoUpdateMetadata on a public release).
// A republished candidate attached nothing, and its rebuilt assets are not on the
// release: it records RepublishedAssets and the wheels of the published manifest.
func (c *Candidate) ReleaseEvidence() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# dsh release evidence (impl.md 46.4; C243, M5-C-5)\n\nrelease: %s\ncommit: %s\nrelease kind: %s\n", c.Tag, c.Commit, c.Kind)
	if c.Republished {
		b.WriteString(RepublishedAssets + "\npublished wheels (" + ManifestFile + "):\n")
		for _, p := range c.WheelPairs {
			fmt.Fprintf(&b, "  %s sha256:%s\n", p.Release.Name, p.Release.SHA256)
		}
	} else {
		b.WriteString("attached assets:\n")
		for _, a := range c.Assets {
			fmt.Fprintf(&b, "  %s sha256:%s\n", a.Name, a.SHA256)
		}
	}
	b.WriteString(c.UpdateMetadata + "\n")
	return b.String()
}
