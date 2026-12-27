// Package update is the updater of DH-D-CLI-8 (architecture.md C180,
// libs/electron-updater.md sec. 6): the signed update manifest, its verifier
// under the trust root compiled into the binary, the source that fetches the
// manifest, the checksums and an archive, the optional check that only
// notifies, and the status the web page reads (DH-D-WEBAPP-10).
//
// Nothing here trusts the server, TLS alone or a key a manifest names: a
// manifest counts only once its detached Ed25519 signature verifies under
// TrustRoot (DH-ADR-ELECTRONUPDATER-1). A build without a compiled-in key has
// no update source (D-M5-6).
package update

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
)

// The files of one channel's feed, beside the release archives (architecture.md
// sec. 4.3).
const (
	ManifestFile    = "update.json"
	ManifestSigFile = "update.json.sig"
	SumsFile        = "SHA256SUMS"
	SumsSigFile     = "SHA256SUMS.sig"
)

// Reasons an update or a check is refused; each names the failed check.
const (
	ReasonNoSource   herr.Reason = "update/no-source"
	ReasonFetch      herr.Reason = "update/fetch"
	ReasonSignature  herr.Reason = "update/signature"
	ReasonManifest   herr.Reason = "update/manifest"
	ReasonNotNewer   herr.Reason = "update/not-newer"
	ReasonNoPlatform herr.Reason = "update/no-platform"
	ReasonDigest     herr.Reason = "update/digest"
)

// Platform is one archive of a release.
type Platform struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest is update.json: one channel's newest release. Rollout and
// MinimumVersion are the advisory fields of DH-ADR-ELECTRONUPDATER-4.
type Manifest struct {
	Channel        string     `json:"channel"`
	Version        string     `json:"version"`
	PublishedAt    time.Time  `json:"publishedAt"`
	Platforms      []Platform `json:"platforms"`
	Rollout        *int       `json:"rollout,omitempty"`
	MinimumVersion string     `json:"minimumVersion,omitempty"`
}

func malformed(msg string, cause error) error {
	if cause == nil {
		return herr.New(ReasonManifest, msg)
	}
	return herr.New(ReasonManifest, msg+": "+cause.Error())
}

// ParseManifest reads raw as a manifest and checks every required field. It
// does not verify a signature: Verifier.Manifest does, before it parses.
func ParseManifest(raw []byte) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, malformed("update.json does not parse", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Manifest{}, malformed("update.json holds more than one value", nil)
	}
	if m.Channel == "" {
		return Manifest{}, malformed("update.json names no channel", nil)
	}
	if _, err := version.Parse(m.Version); err != nil {
		return Manifest{}, malformed("update.json's version", err)
	}
	if m.Rollout != nil && (*m.Rollout < 0 || *m.Rollout > 100) {
		return Manifest{}, malformed(fmt.Sprintf("update.json's rollout %d is not 0 to 100", *m.Rollout), nil)
	}
	if m.PublishedAt.IsZero() {
		return Manifest{}, malformed("update.json has no publishedAt", nil)
	}
	if len(m.Platforms) == 0 {
		return Manifest{}, malformed("update.json names no platforms", nil)
	}
	for i, p := range m.Platforms {
		if p.OS == "" || p.Arch == "" || p.File == "" || p.Size <= 0 || strings.ContainsAny(p.File, `/\`) || p.File == ".." {
			return Manifest{}, malformed(fmt.Sprintf("update.json's platform %d is incomplete or names a path", i), nil)
		}
		if b, err := hex.DecodeString(p.SHA256); err != nil || len(b) != 32 {
			return Manifest{}, malformed(fmt.Sprintf("update.json's platform %s/%s has no SHA-256", p.OS, p.Arch), nil)
		}
	}
	return m, nil
}

// For is the archive of goos/goarch, or ReasonNoPlatform.
func (m Manifest) For(goos, goarch string) (Platform, error) {
	for _, p := range m.Platforms {
		if p.OS == goos && p.Arch == goarch {
			return p, nil
		}
	}
	return Platform{}, herr.Newf(ReasonNoPlatform, "release %s has no archive for %s/%s", m.Version, goos, goarch)
}

// Newer is nil when m's version is higher than running, else ReasonNotNewer.
// A running version that does not parse (a development build) is older than
// every release.
func (m Manifest) Newer(running string) error {
	avail, err := version.Parse(m.Version)
	if err != nil {
		return malformed("update.json's version", err)
	}
	cur, _ := version.Parse(running)
	if avail.Compare(cur) <= 0 {
		return herr.Newf(ReasonNotNewer, "release %s is not newer than the running %s", m.Version, running)
	}
	return nil
}

// ParseSums reads a SHA256SUMS file: one "<hex>  <name>" line per file.
func ParseSums(raw []byte) (map[string]string, error) {
	out := map[string]string{}
	for n, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		sum, name, ok := strings.Cut(line, " ")
		name = strings.TrimPrefix(strings.TrimLeft(name, " "), "*")
		if b, err := hex.DecodeString(sum); !ok || err != nil || len(b) != 32 || name == "" {
			return nil, malformed(fmt.Sprintf("SHA256SUMS line %d is not \"<sha256>  <name>\"", n+1), nil)
		}
		out[name] = strings.ToLower(sum)
	}
	return out, nil
}

// String names the release and its channel.
func (m Manifest) String() string { return fmt.Sprintf("%s (%s)", m.Version, m.Channel) }
