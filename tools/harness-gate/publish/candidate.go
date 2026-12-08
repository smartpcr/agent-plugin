package publish

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// PublicTargets are the platforms whose archives and wheels the release carries: the
// rehearsal also compiles darwin (TC-39), but no macOS asset is published (D-4).
var PublicTargets = []string{"linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"}

// Files of the candidate.
const (
	ChecksumFile = "checksums.txt"
	// ReleaseChecksumFile is the release's checksum asset; the Go sample's GoReleaser
	// job uploads its own checksums.txt to the same vX.Y.Z release.
	ReleaseChecksumFile = "dsh_checksums.txt"
	ManifestFile        = "manifest.txt"
	VulnFile            = "govulncheck.txt"
	// WheelBinaryDir is where a wheel carries dsh (pywheel: dsh_sdk/_bin/).
	WheelBinaryDir = "dsh_sdk/_bin/"
)

// Candidate is a prepared release: every asset on disk under Plan.Out/assets.
type Candidate struct {
	Tag, Version, Commit string
	Assets               []Asset
	Signatures           map[string]string // windows/<arch> -> the identity that signed its dsh.exe
	SignedExe            map[string]string // windows/<arch> -> SHA-256 of its signed dsh.exe
	WheelPairs           []WheelPair       // each release wheel beside its acceptance wheel
	Vuln                 VulnResult
	Manifest             string
	// Republished is set when the release already existed: WheelPairs are then the
	// published manifest's, not this run's (Publish).
	Republished bool
	// Kind is the release kind, and UpdateMetadata the release-evidence line of the
	// update-metadata step: NoUpdateMetadata unless the step ran (C243, D-M5-6).
	Kind           ReleaseKind
	UpdateMetadata string
}

// RequiredNotices are the licence notice files every release carries (DH-D-TOOLCHAIN-6):
// the repository licence and the third-party notices of the dsh binary.
var RequiredNotices = []string{"LICENSE", "THIRD_PARTY_NOTICES.md"}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func archiveName(version, platform string) string {
	goos, goarch, _ := strings.Cut(platform, "/")
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return "dsh_" + version + "_" + goos + "_" + goarch + ext
}

// Prepare builds the candidate of p into p.Out. A Windows binary whose signing or
// verification fails stops it: nothing after that is built (M4-C-16).
func (s Step) Prepare(ctx context.Context, p Plan) (*Candidate, error) {
	if !p.Vuln.Passed {
		return nil, fmt.Errorf("the vulnerability check did not pass, so no candidate is built: %s", p.Vuln.Summary)
	}
	if err := checkNotices(p.Notices); err != nil {
		return nil, err
	}
	sums, err := readChecksums(filepath.Join(p.Dist, ChecksumFile))
	if err != nil {
		return nil, err
	}
	assets, bins := filepath.Join(p.Out, "assets"), filepath.Join(p.Out, "bin")
	for _, d := range []string{assets, bins} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	c := &Candidate{Tag: Tag(p.Version), Version: p.Version, Commit: p.Commit, Signatures: map[string]string{}, SignedExe: map[string]string{}, Vuln: p.Vuln}
	signed := c.SignedExe
	for _, plat := range PublicTargets {
		name := archiveName(p.Version, plat)
		data, err := os.ReadFile(filepath.Join(p.Dist, name))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", plat, err)
		}
		if want, got := sums[name], sum(data); want != got {
			return nil, fmt.Errorf("%s: SHA-256 %s, %s records %q", name, got, ChecksumFile, want)
		}
		exe := "dsh"
		if strings.HasPrefix(plat, "windows/") {
			exe = "dsh.exe"
		}
		bin, err := archiveEntry(name, data, exe)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		binPath := filepath.Join(bins, strings.Replace(plat, "/", "_", 1), exe)
		if err := writeFile(binPath, bin); err != nil {
			return nil, err
		}
		if exe == "dsh.exe" {
			id, err := s.sign(ctx, binPath)
			if err != nil {
				return nil, fmt.Errorf("%s: %w; an unsigned Windows build never publishes (46.6, M4-C-16)", name, err)
			}
			if bin, err = os.ReadFile(binPath); err != nil {
				return nil, err
			}
			if data, err = replaceZipEntry(data, exe, bin); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			c.Signatures[plat], signed[plat] = id, sum(bin)
		}
		a, err := put(assets, name, data, KindArchive, plat)
		if err != nil {
			return nil, err
		}
		c.Assets = append(c.Assets, a)
	}
	if err := s.updateMetadata(ctx, filepath.Join(p.Out, "update"), c); err != nil {
		return nil, err
	}

	wheels, err := s.wheels(ctx, p.Version, bins, filepath.Join(p.Out, "wheels"), signed)
	if err != nil {
		return nil, err
	}
	c.Assets = append(c.Assets, wheels...)
	c.WheelPairs = pairWheels(wheels, p.Acceptance)
	for _, n := range p.Notices {
		data, err := os.ReadFile(n)
		if err != nil {
			return nil, fmt.Errorf("licence notice: %w", err)
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return nil, fmt.Errorf("licence notice %s is empty", n)
		}
		a, err := put(assets, filepath.Base(n), data, KindNotices, "")
		if err != nil {
			return nil, err
		}
		c.Assets = append(c.Assets, a)
	}
	a, err := put(assets, VulnFile, []byte(p.Vuln.Report), KindVuln, "")
	if err != nil {
		return nil, err
	}
	c.Assets = append(c.Assets, a)

	c.Manifest = c.render()
	if a, err = put(assets, ManifestFile, []byte(c.Manifest), KindManifest, ""); err != nil {
		return nil, err
	}
	c.Assets = append(c.Assets, a)
	var list strings.Builder
	for _, a := range slices.SortedFunc(slices.Values(c.Assets), func(x, y Asset) int { return strings.Compare(x.Name, y.Name) }) {
		fmt.Fprintf(&list, "%s  %s\n", a.SHA256, a.Name)
	}
	if a, err = put(assets, ReleaseChecksumFile, []byte(list.String()), KindChecksums, ""); err != nil {
		return nil, err
	}
	c.Assets = append(c.Assets, a)
	return c, nil
}

// checkNotices requires exactly the RequiredNotices, by file name.
func checkNotices(paths []string) error {
	var names []string
	for _, p := range paths {
		names = append(names, filepath.Base(p))
	}
	slices.Sort(names)
	if want := slices.Sorted(slices.Values(RequiredNotices)); !slices.Equal(names, want) {
		return fmt.Errorf("licence notices %q: the release carries exactly %q (DH-D-TOOLCHAIN-6)", names, want)
	}
	return nil
}

// sign signs the executable at path and verifies the signature.
func (s Step) sign(ctx context.Context, path string) (string, error) {
	if s.Signer == nil {
		return "", errors.New("no signer")
	}
	if err := s.Signer.Sign(ctx, path); err != nil {
		return "", fmt.Errorf("signing dsh.exe: %w", err)
	}
	id, err := s.Signer.Verify(ctx, path)
	if err == nil && id == "" {
		err = errors.New("the signature names no identity")
	}
	if err != nil {
		return "", fmt.Errorf("verifying the signature of dsh.exe: %w", err)
	}
	return id, nil
}

// wheels builds the wheels and checks them: one per public target plus the pure
// wheel, none for macOS, and each Windows wheel carrying the signed dsh.exe.
func (s Step) wheels(ctx context.Context, version, bins, out string, signed map[string]string) ([]Asset, error) {
	if s.Wheels == nil {
		return nil, errors.New("no wheel builder: the release carries the Python wheels of the release commit (D-5)")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	paths, err := s.Wheels(ctx, version, bins, out)
	if err != nil {
		return nil, fmt.Errorf("building the wheels: %w", err)
	}
	var assets []Asset
	seen := map[string]string{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		a := Asset{Name: filepath.Base(p), Path: p, Kind: KindWheel, Platform: WheelPlatform(filepath.Base(p)), SHA256: sum(data)}
		switch {
		case a.Platform == "" || isMacOS(a):
			return nil, fmt.Errorf("wheel %s is not for a released platform (%s or any)", a.Name, strings.Join(PublicTargets, ", "))
		case seen[a.Platform] != "":
			return nil, fmt.Errorf("two wheels for %s: %s and %s", a.Platform, seen[a.Platform], a.Name)
		}
		seen[a.Platform] = a.Name
		if want, ok := signed[a.Platform]; ok {
			exe, err := zipEntry(data, WheelBinaryDir+"dsh.exe")
			if err != nil || sum(exe) != want {
				return nil, fmt.Errorf("wheel %s does not carry the signed dsh.exe of %s; an unsigned Windows build never publishes (M4-C-16)", a.Name, a.Platform)
			}
		}
		assets = append(assets, a)
	}
	for _, plat := range append(slices.Clone(PublicTargets), "any") {
		if seen[plat] == "" {
			return nil, fmt.Errorf("no wheel for %s", plat)
		}
	}
	return assets, nil
}

// WheelPlatform is the platform of a wheel file name from its platform tag: linux/...,
// windows/..., darwin/... or any; empty when it names none of them.
func WheelPlatform(name string) string {
	if !strings.HasSuffix(name, ".whl") {
		return ""
	}
	tags := strings.TrimSuffix(name[strings.LastIndex(name, "-")+1:], ".whl")
	arch := ""
	switch {
	case strings.Contains(tags, "x86_64") || strings.HasSuffix(tags, "amd64"):
		arch = "amd64"
	case strings.Contains(tags, "aarch64") || strings.HasSuffix(tags, "arm64"):
		arch = "arm64"
	}
	switch {
	case tags == "any":
		return "any"
	case arch == "":
		return ""
	case strings.HasPrefix(tags, "win_"):
		return "windows/" + arch
	case strings.HasPrefix(tags, "macosx_"):
		return "darwin/" + arch
	case strings.Contains(tags, "linux"):
		return "linux/" + arch
	}
	return ""
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// put writes an asset into dir and describes it.
func put(dir, name string, data []byte, kind, platform string) (Asset, error) {
	p := filepath.Join(dir, name)
	return Asset{Name: name, Path: p, Kind: kind, Platform: platform, SHA256: sum(data)}, writeFile(p, data)
}

// readChecksums parses a sha256sum-format file into name -> lowercase digest.
func readChecksums(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the dist checksum file: %w", err)
	}
	out := map[string]string{}
	for i, l := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 || len(f[0]) != 64 {
			return nil, fmt.Errorf("%s:%d: %q is not \"<sha256>  <file>\"", path, i+1, l)
		}
		out[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
	}
	return out, nil
}

// archiveEntry returns the top-level file name of a .zip or .tar.gz archive.
func archiveEntry(archive string, data []byte, name string) ([]byte, error) {
	if strings.HasSuffix(archive, ".zip") {
		return zipEntry(data, name)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("holds no %s", name)
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && h.Name == name {
			return io.ReadAll(tr)
		}
	}
}

func zipEntry(data []byte, name string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	f, err := zr.Open(name)
	if err != nil {
		return nil, fmt.Errorf("holds no %s", name)
	}
	defer f.Close()
	return io.ReadAll(f)
}

// replaceZipEntry rewrites a zip with entry name's content replaced, keeping every
// other entry, the order and each header's name, method, time and mode.
func replaceZipEntry(data []byte, name string, content []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	found := false
	for _, e := range zr.File {
		rc, err := e.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		if e.Name == name {
			b, found = content, true
		}
		h := e.FileHeader
		h.CRC32, h.CompressedSize64, h.UncompressedSize64, h.CompressedSize, h.UncompressedSize = 0, 0, 0, 0, 0
		// CreateHeader re-adds the extended-timestamp extra (0x5455) from h.Modified;
		// keeping the source extra would write that field twice.
		h.Extra = nil
		w, err := zw.CreateHeader(&h)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(b); err != nil {
			return nil, err
		}
	}
	if !found {
		return nil, fmt.Errorf("holds no %s", name)
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
