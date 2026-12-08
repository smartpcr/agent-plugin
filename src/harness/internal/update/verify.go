package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Key is one Ed25519 public key of the trust root.
type Key struct {
	ID     string
	Public ed25519.PublicKey
}

// TrustRoot is the set of keys a signature must verify under
// (architecture.md sec. 4.3 update.TrustRoot). It is a value, so a test passes
// the key pair of testkit/updatefeed; the binary's own is Compiled.
type TrustRoot struct{ Keys []Key }

// Empty reports whether the root holds no usable key: such a build has no
// update source.
func (r TrustRoot) Empty() bool {
	for _, k := range r.Keys {
		if len(k.Public) == ed25519.PublicKeySize {
			return false
		}
	}
	return true
}

// compiled is the trust root of this build: empty, unless a build tag supplies
// a key (key_testupdatekey.go). No production key exists in M5 (D-M5-6).
var compiled TrustRoot

// Compiled is the trust root compiled into this binary.
func Compiled() TrustRoot { return compiled }

// MaxSignatureBytes bounds a .sig file: base64 of 64 bytes and a line end.
const MaxSignatureBytes = 256

// Verify checks sig, the base64 text of a raw 64-byte Ed25519 signature, over
// data under one of r's keys. An empty root is ReasonNoSource; anything else
// that fails is ReasonSignature naming the file.
func (r TrustRoot) Verify(file string, data, sig []byte) error {
	if r.Empty() {
		return herr.New(ReasonNoSource, "no update source: this build has no update key")
	}
	raw, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(sig)))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return herr.Newf(ReasonSignature, "%s's signature is not base64 of %d bytes", file, ed25519.SignatureSize)
	}
	for _, k := range r.Keys {
		if len(k.Public) == ed25519.PublicKeySize && ed25519.Verify(k.Public, data, raw) {
			return nil
		}
	}
	return herr.Newf(ReasonSignature, "%s's signature does not verify under the update key", file)
}

// Verifier checks feed files under Root.
type Verifier struct{ Root TrustRoot }

// Manifest verifies sig over raw first, and only then parses it.
func (v Verifier) Manifest(raw, sig []byte) (Manifest, error) {
	if err := v.Root.Verify(ManifestFile, raw, sig); err != nil {
		return Manifest{}, err
	}
	return ParseManifest(raw)
}

// Sums verifies sig over raw first, and only then parses it.
func (v Verifier) Sums(raw, sig []byte) (map[string]string, error) {
	if err := v.Root.Verify(SumsFile, raw, sig); err != nil {
		return nil, err
	}
	return ParseSums(raw)
}

// Digest is the lower-case hex SHA-256 of r and the number of bytes read.
func Digest(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// CheckArchive is nil when an archive of size bytes with digest sum is the one
// p names and the one sums lists, else ReasonDigest.
func CheckArchive(p Platform, sums map[string]string, sum string, size int64) error {
	switch {
	case size != p.Size:
		return herr.Newf(ReasonDigest, "%s is %d bytes, the manifest says %d", p.File, size, p.Size)
	case sum != p.SHA256:
		return herr.Newf(ReasonDigest, "%s's SHA-256 %s is not the manifest's %s", p.File, sum, p.SHA256)
	case sums[p.File] != sum:
		return herr.Newf(ReasonDigest, "%s's SHA-256 is not the one SHA256SUMS lists", p.File)
	}
	return nil
}

func mustKey(id, b64Key string) Key {
	b, err := base64.StdEncoding.DecodeString(b64Key)
	if err != nil || len(b) != ed25519.PublicKeySize {
		panic(fmt.Sprintf("update: key %s is not a base64 Ed25519 public key", id))
	}
	return Key{ID: id, Public: ed25519.PublicKey(b)}
}
