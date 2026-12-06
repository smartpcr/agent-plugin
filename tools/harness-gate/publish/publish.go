// Package publish is the step that publishes a dsh release (harness:DSH-M4 Stage 9.2;
// impl.md 46.4 DH-D-TOOLCHAIN-6, 46.6 DH-ADR-ELECTRONBUILDER-3, M4-C-12, M4-C-16).
//
// Prepare turns GoReleaser's dist directory into a release candidate: it keeps the
// Linux and Windows archives (D-4, M4-C-11: no macOS asset), signs dsh.exe inside each
// Windows archive and verifies the signature, builds the Python wheels from those
// binaries (D-5), and writes the licence notices, the vulnerability-check report, the
// manifest and checksums.txt. Publish then refuses a candidate with a macOS asset, an
// unsigned Windows binary, a failed vulnerability check or a wheel input changed after
// the DH-S-39 closure without a 39.20 rerun, and only then creates the three module
// tags on the release commit and the GitHub Release. A release that already exists is
// left alone, so a re-run creates nothing twice (DH-ADR-TOOLCHAIN-13).
package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Asset kinds.
const (
	KindArchive   = "archive"
	KindWheel     = "wheel"
	KindNotices   = "notices"
	KindVuln      = "vulncheck"
	KindManifest  = "manifest"
	KindChecksums = "checksums"
)

// Asset is one file of the release.
type Asset struct {
	Name     string // the asset's file name on the release
	Path     string // where it is on disk
	Kind     string
	Platform string // goos/goarch of an archive or wheel ("any" for the pure wheel); empty otherwise
	SHA256   string
}

// Signer signs and verifies the Windows dsh.exe (46.6). The release workflow's
// implementation runs in the protected environment that holds the certificate.
type Signer interface {
	// Sign signs the executable at path in place.
	Sign(ctx context.Context, path string) error
	// Verify checks path's Authenticode signature and returns the signing identity.
	Verify(ctx context.Context, path string) (identity string, err error)
}

// Client is the release host: GitHub Releases and the repository's tags.
type Client interface {
	ReleaseExists(ctx context.Context, tag string) (bool, error)
	// TagCommit returns the commit tag points at, and whether it exists.
	TagCommit(ctx context.Context, tag string) (commit string, exists bool, err error)
	CreateTag(ctx context.Context, tag, commit string) error
	CreateRelease(ctx context.Context, r Release) error
}

// Release is what CreateRelease publishes.
type Release struct {
	Tag, Commit, Name string
	Assets            []Asset
}

// VulnResult is the vulnerability check run on the release commit before publishing.
type VulnResult struct {
	Passed  bool
	Summary string // one line, e.g. "govulncheck: No vulnerabilities found."
	Report  string // the full report, published as an asset
}

// Plan is the input of one release.
type Plan struct {
	Version string   // X.Y.Z[-pre], without the v
	Commit  string   // the release commit, the one the tag vX.Y.Z points at
	Dist    string   // GoReleaser's dist directory: the archives and checksums.txt
	Out     string   // the directory Prepare writes the candidate into
	Notices []string // the licence notice files, published as assets
	Vuln    VulnResult
}

// Tag is the release tag of version.
func Tag(version string) string { return "v" + version }

// ModuleTagPrefixes are the three product modules tagged on the release commit
// (DH-D-TOOLCHAIN-1, DH-D-TOOLCHAIN-6).
var ModuleTagPrefixes = []string{"src/go/", "src/harness/", "src/sdk/"}

// ModuleTags are the three module tags of version.
func ModuleTags(version string) []string {
	var out []string
	for _, p := range ModuleTagPrefixes {
		out = append(out, p+Tag(version))
	}
	return out
}

// Step is the publish step with its injected dependencies.
type Step struct {
	Signer Signer
	Client Client
	// Wheels builds the wheels of version from binDir/<goos>_<goarch>/dsh[.exe] into
	// outDir with the step-37.5 tool and returns their paths.
	Wheels func(ctx context.Context, version, binDir, outDir string) ([]string, error)
	// Provenance is the M4-C-12 check (Provenance.Check); nil refuses to publish.
	Provenance func(ctx context.Context) error
	Log        io.Writer
}

func (s Step) logf(format string, args ...any) {
	if s.Log != nil {
		fmt.Fprintf(s.Log, "publish: "+format+"\n", args...)
	}
}

// Run is Prepare then Publish.
func (s Step) Run(ctx context.Context, p Plan) (*Candidate, error) {
	c, err := s.Prepare(ctx, p)
	if err != nil {
		return nil, err
	}
	return c, s.Publish(ctx, c)
}

// isMacOS reports an asset built for or named after macOS (D-4, M4-C-11).
func isMacOS(a Asset) bool {
	n := strings.ToLower(a.Name + " " + a.Platform)
	return strings.Contains(n, "darwin") || strings.Contains(n, "macos")
}

// Publish checks c and publishes it. Every refusal happens before the client is asked
// to create anything.
func (s Step) Publish(ctx context.Context, c *Candidate) error {
	var errs []error
	for _, a := range c.Assets {
		if isMacOS(a) {
			errs = append(errs, fmt.Errorf("%s is a macOS asset; the release carries none (D-4, M4-C-11; 46.5 is not run (macos-return-stage))", a.Name))
		}
		if a.Kind == KindArchive && strings.HasPrefix(a.Platform, "windows/") && c.Signatures[a.Platform] == "" {
			errs = append(errs, fmt.Errorf("%s: its dsh.exe has no verified signature; an unsigned Windows build never publishes (46.6, M4-C-16)", a.Name))
		}
	}
	if !c.Vuln.Passed {
		errs = append(errs, fmt.Errorf("the vulnerability check did not pass: %s", c.Vuln.Summary))
	}
	if s.Provenance == nil {
		errs = append(errs, errors.New("no wheel provenance check: step 39.20 cannot be shown current, so nothing publishes (M4-C-12)"))
	} else if err := s.Provenance(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s not published: %w", c.Tag, err)
	}

	exists, err := s.Client.ReleaseExists(ctx, c.Tag)
	if err != nil {
		return fmt.Errorf("%s: %w", c.Tag, err)
	}
	if exists {
		s.logf("release %s already exists; nothing is created twice", c.Tag)
		return nil
	}
	var create []string
	for _, t := range ModuleTags(c.Version) {
		at, ok, err := s.Client.TagCommit(ctx, t)
		switch {
		case err != nil:
			return fmt.Errorf("module tag %s: %w", t, err)
		case ok && at != c.Commit:
			return fmt.Errorf("module tag %s points at %s, not the release commit %s; the three module tags must be on one commit", t, at, c.Commit)
		case !ok:
			create = append(create, t)
		}
	}
	for _, t := range create {
		if err := s.Client.CreateTag(ctx, t, c.Commit); err != nil {
			return fmt.Errorf("module tag %s: %w", t, err)
		}
		s.logf("tagged %s at %s", t, c.Commit)
	}
	if err := s.Client.CreateRelease(ctx, Release{Tag: c.Tag, Commit: c.Commit, Name: "dsh " + c.Tag, Assets: slices.Clone(c.Assets)}); err != nil {
		return fmt.Errorf("release %s: %w", c.Tag, err)
	}
	s.logf("published %s with %d assets", c.Tag, len(c.Assets))
	return nil
}
