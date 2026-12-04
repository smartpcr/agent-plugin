// Package pywheel writes the wheels of the Python client (DH-D-PYSDK-3, C145,
// python-sdk.md sec. 6.4): one platform wheel per release target carrying the dsh
// binary as package data, and one pure wheel without it.
//
// The bytes depend only on the inputs: entries are sorted, every timestamp is fixed
// and every file mode is set, so the same binary, sources and version give the same
// SHA-256. The writer refuses a binary whose header names another operating system
// or CPU than its target, a dynamically linked Linux binary, a binary built with
// the testhook tag (or whose build information cannot be read), a macOS tag older than the minimum the binary declares, a
// wheel over the index's size limit and a version that is not valid in Python's
// scheme; it reads its output back and checks RECORD before it returns.
package pywheel

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Distribution is the distribution and import name (D-5: never published to an index).
const Distribution = "dsh_sdk"

// MaxBytes is the index's per-file limit a wheel must stay under (DH-LIB-PYSDK-R8).
var MaxBytes = 100 << 20

// Target is one row of the target table.
type Target struct {
	Name   string   // GOOS_GOARCH, or "any" for the pure wheel
	GOOS   string   // empty for the pure wheel
	GOARCH string   // empty for the pure wheel
	Tags   []string // platform tags, compressed into the file name with "."
	MacMin [2]int   // the macOS minimum the tags promise (darwin only)
}

// Binary is the file name of dsh for the target.
func (t Target) Binary() string {
	if t.GOOS == "windows" {
		return "dsh.exe"
	}
	return "dsh"
}

// Pure reports whether the target is the pure wheel.
func (t Target) Pure() bool { return t.GOOS == "" }

// Targets is the target table: the release targets of DH-ADR-TOOLCHAIN-13 and the
// pure wheel. A Go binary built without cgo needs no C library, so one Linux binary
// carries both the glibc and the musl tags.
var Targets = []Target{
	{Name: "linux_amd64", GOOS: "linux", GOARCH: "amd64", Tags: []string{"manylinux_2_17_x86_64", "manylinux2014_x86_64", "musllinux_1_1_x86_64"}},
	{Name: "linux_arm64", GOOS: "linux", GOARCH: "arm64", Tags: []string{"manylinux_2_17_aarch64", "manylinux2014_aarch64", "musllinux_1_1_aarch64"}},
	{Name: "darwin_amd64", GOOS: "darwin", GOARCH: "amd64", Tags: []string{"macosx_13_0_x86_64"}, MacMin: [2]int{13, 0}},
	{Name: "darwin_arm64", GOOS: "darwin", GOARCH: "arm64", Tags: []string{"macosx_13_0_arm64"}, MacMin: [2]int{13, 0}},
	{Name: "windows_amd64", GOOS: "windows", GOARCH: "amd64", Tags: []string{"win_amd64"}},
	{Name: "windows_arm64", GOOS: "windows", GOARCH: "arm64", Tags: []string{"win_arm64"}},
	{Name: "any", Tags: []string{"any"}},
}

// Lookup returns the row named name.
func Lookup(name string) (Target, error) {
	for _, t := range Targets {
		if t.Name == name {
			return t, nil
		}
	}
	return Target{}, fmt.Errorf("pywheel: no target %q in the table", name)
}

// Options are the inputs of one wheel.
type Options struct {
	Target  Target
	Version string // the release version, e.g. v1.2.3 or 1.2.3-rc.1
	Binary  string // path of the built dsh; empty for the pure wheel
	Sources string // the dsh_sdk package directory
	License string // optional licence file copied into the metadata folder
	OutDir  string
}

var (
	semver = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-(alpha|beta|rc|dev)\.?(\d+))?$`)
	pep440 = regexp.MustCompile(`^\d+(\.\d+)*((a|b|rc)\d+)?(\.post\d+)?(\.dev\d+)?$`)
)

// PythonVersion spells a release version in Python's scheme (DH-LIB-PYSDK-R7).
func PythonVersion(v string) (string, error) {
	if m := semver.FindStringSubmatch(v); m != nil {
		out := m[1] + "." + m[2] + "." + m[3]
		switch m[4] {
		case "alpha":
			out += "a" + m[5]
		case "beta":
			out += "b" + m[5]
		case "rc":
			out += "rc" + m[5]
		case "dev":
			out += ".dev" + m[5]
		}
		return out, nil
	}
	if pep440.MatchString(v) {
		return v, nil
	}
	return "", fmt.Errorf("pywheel: version %q is not valid in Python's scheme (want X.Y.Z[-alpha|beta|rc|dev.N])", v)
}

// FileName is the wheel's file name for the target and Python version.
func FileName(t Target, pyVersion string) string {
	return fmt.Sprintf("%s-%s-py3-none-%s.whl", Distribution, pyVersion, strings.Join(t.Tags, "."))
}

// CheckBinary refuses a binary whose header names another operating system or CPU
// than t, (Linux) is dynamically linked and so cannot honour the manylinux and
// musllinux tags, or (macOS) declares a newer minimum system than t's tags promise.
func CheckBinary(t Target, data []byte) error {
	r := bytes.NewReader(data)
	switch t.GOOS {
	case "linux":
		f, err := elf.NewFile(r)
		if err != nil {
			return fmt.Errorf("pywheel: %s wants an ELF binary: %v", t.Name, err)
		}
		want := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[t.GOARCH]
		if f.Machine != want {
			return fmt.Errorf("pywheel: %s wants an ELF binary for %v, the header says %v", t.Name, want, f.Machine)
		}
		// The manylinux and musllinux tags hold only for a static binary: one that
		// names no program interpreter and needs no shared library.
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP {
				return fmt.Errorf("pywheel: %s wants a static ELF binary (build with CGO_ENABLED=0), the header names a program interpreter", t.Name)
			}
		}
		libs, err := f.ImportedLibraries()
		if err != nil {
			return fmt.Errorf("pywheel: %s: reading the ELF dynamic section: %v", t.Name, err)
		}
		if len(libs) > 0 {
			return fmt.Errorf("pywheel: %s wants a static ELF binary (build with CGO_ENABLED=0), the header needs %s", t.Name, strings.Join(libs, ", "))
		}
	case "windows":
		f, err := pe.NewFile(r)
		if err != nil {
			return fmt.Errorf("pywheel: %s wants a PE binary: %v", t.Name, err)
		}
		want := map[string]uint16{"amd64": pe.IMAGE_FILE_MACHINE_AMD64, "arm64": pe.IMAGE_FILE_MACHINE_ARM64}[t.GOARCH]
		if f.Machine != want {
			return fmt.Errorf("pywheel: %s wants a PE binary for machine %#x, the header says %#x", t.Name, want, f.Machine)
		}
	case "darwin":
		f, err := macho.NewFile(r)
		if err != nil {
			return fmt.Errorf("pywheel: %s wants a Mach-O binary: %v", t.Name, err)
		}
		want := map[string]macho.Cpu{"amd64": macho.CpuAmd64, "arm64": macho.CpuArm64}[t.GOARCH]
		if f.Cpu != want {
			return fmt.Errorf("pywheel: %s wants a Mach-O binary for %v, the header says %v", t.Name, want, f.Cpu)
		}
		if minos, ok := machoMinOS(f); ok && (minos[0] > t.MacMin[0] || minos[0] == t.MacMin[0] && minos[1] > t.MacMin[1]) {
			return fmt.Errorf("pywheel: %s promises macOS %d.%d but the binary declares %d.%d", t.Name, t.MacMin[0], t.MacMin[1], minos[0], minos[1])
		}
	default:
		return fmt.Errorf("pywheel: %s carries no binary", t.Name)
	}
	return checkReleaseTags(t, data)
}

// TestOnlyTag is the build tag of the test hooks (internal/boot/builtin
// testhook*.go: stand-in model routes, the telemetry test sender, the crash
// component); a binary built with it is never a release artifact.
const TestOnlyTag = "testhook"

// checkReleaseTags refuses a binary whose embedded build information cannot be
// read or records the build tag TestOnlyTag.
func checkReleaseTags(t Target, data []byte) error {
	info, err := buildinfo.Read(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("pywheel: %s: reading the binary's build information: %v", t.Name, err)
	}
	for _, s := range info.Settings {
		if s.Key == "-tags" && slices.Contains(strings.Split(s.Value, ","), TestOnlyTag) {
			return fmt.Errorf("pywheel: %s: the binary is built with the %s tag (-tags=%s), which no release carries", t.Name, TestOnlyTag, s.Value)
		}
	}
	return nil
}

// machoMinOS reads LC_BUILD_VERSION (or LC_VERSION_MIN_MACOSX) for the minimum system.
func machoMinOS(f *macho.File) ([2]int, bool) {
	for _, l := range f.Loads {
		raw := l.Raw()
		if len(raw) < 12 {
			continue
		}
		var v uint32
		switch f.ByteOrder.Uint32(raw) {
		case 0x32: // LC_BUILD_VERSION: cmd, cmdsize, platform, minos
			if len(raw) < 16 {
				continue
			}
			v = f.ByteOrder.Uint32(raw[12:])
		case 0x24: // LC_VERSION_MIN_MACOSX: cmd, cmdsize, version
			v = f.ByteOrder.Uint32(raw[8:])
		default:
			continue
		}
		return [2]int{int(v >> 16), int(v >> 8 & 0xff)}, true
	}
	return [2]int{}, false
}

// Epoch is the timestamp of every entry; zip cannot store a time before 1980.
var Epoch = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// Manifest is dsh_sdk/_bin/manifest.json, read by dsh_sdk.runtime.
type Manifest struct {
	Binary  string `json:"binary"`
	Version string `json:"version"`
	Target  string `json:"target"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
}

// Result names a written wheel.
type Result struct {
	Path   string
	SHA256 string
}

type entry struct {
	name string
	data []byte
	mode fs.FileMode
}

// Write writes the wheel for o.Target into o.OutDir and checks it by reading it back.
func Write(o Options) (Result, error) {
	pyv, err := PythonVersion(o.Version)
	if err != nil {
		return Result{}, err
	}
	files, err := sources(o.Sources)
	if err != nil {
		return Result{}, err
	}
	t := o.Target
	switch {
	case t.Pure() && o.Binary != "":
		return Result{}, fmt.Errorf("pywheel: the pure wheel carries no binary, got %s", o.Binary)
	case !t.Pure() && o.Binary == "":
		return Result{}, fmt.Errorf("pywheel: %s needs the dsh binary", t.Name)
	case !t.Pure():
		bin, err := os.ReadFile(o.Binary)
		if err != nil {
			return Result{}, err
		}
		if err := CheckBinary(t, bin); err != nil {
			return Result{}, err
		}
		sum := sha256.Sum256(bin)
		m, _ := json.MarshalIndent(Manifest{t.Binary(), strings.TrimPrefix(o.Version, "v"), t.Name, int64(len(bin)), hex.EncodeToString(sum[:])}, "", "  ")
		files = append(files,
			entry{Distribution + "/_bin/" + t.Binary(), bin, 0o755},
			entry{Distribution + "/_bin/manifest.json", append(m, '\n'), 0o644})
	}
	dist := Distribution + "-" + pyv + ".dist-info"
	var wheel strings.Builder
	fmt.Fprintf(&wheel, "Wheel-Version: 1.0\nGenerator: dsh-pywheel\nRoot-Is-Purelib: %t\n", t.Pure())
	for _, tag := range t.Tags {
		fmt.Fprintf(&wheel, "Tag: py3-none-%s\n", tag)
	}
	summary := "The Python client of dsh, with the dsh binary for this platform"
	if t.Pure() {
		summary = "The Python client of dsh, without a bundled dsh binary (install dsh separately)"
	}
	files = append(files,
		entry{dist + "/METADATA", []byte("Metadata-Version: 2.1\nName: " + Distribution + "\nVersion: " + pyv +
			"\nSummary: " + summary + "\nRequires-Python: >=3.10\n"), 0o644},
		entry{dist + "/WHEEL", []byte(wheel.String()), 0o644})
	// The pure wheel installs no dsh console script: with no bundled binary the shim
	// could only fail, and it would shadow a working dsh already on PATH.
	if !t.Pure() {
		files = append(files, entry{dist + "/entry_points.txt", []byte("[console_scripts]\ndsh = dsh_sdk.launcher:main\n"), 0o644})
	}
	if o.License != "" {
		lic, err := os.ReadFile(o.License)
		if err != nil {
			return Result{}, err
		}
		files = append(files, entry{dist + "/LICENSE", lic, 0o644})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	var record strings.Builder
	for _, f := range files {
		fmt.Fprintf(&record, "%s,%s,%d\n", f.name, recordHash(f.data), len(f.data))
	}
	fmt.Fprintf(&record, "%s/RECORD,,\n", dist)
	files = append(files, entry{dist + "/RECORD", []byte(record.String()), 0o644})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		h := &zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: Epoch}
		h.SetMode(f.mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return Result{}, err
		}
		if _, err := w.Write(f.data); err != nil {
			return Result{}, err
		}
	}
	if err := zw.Close(); err != nil {
		return Result{}, err
	}
	if buf.Len() > MaxBytes {
		return Result{}, fmt.Errorf("pywheel: the %s wheel has %d bytes, over the index limit of %d", t.Name, buf.Len(), MaxBytes)
	}
	out := filepath.Join(o.OutDir, FileName(t, pyv))
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		return Result{}, err
	}
	if err := Verify(out, t); err != nil {
		return Result{}, err
	}
	sum := sha256.Sum256(buf.Bytes())
	return Result{out, hex.EncodeToString(sum[:])}, nil
}

// sources reads the .py files of the package directory, skipping caches and tests.
func sources(dir string) ([]entry, error) {
	var files []entry
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "__pycache__" || d.Name() == "_bin") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".py") {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files = append(files, entry{path.Join(Distribution, filepath.ToSlash(rel)), data, 0o644})
		return nil
	})
	if err == nil && len(files) == 0 {
		err = fmt.Errorf("pywheel: no Python sources in %s", dir)
	}
	return files, err
}

func recordHash(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256=" + base64.RawURLEncoding.EncodeToString(sum[:])
}

// Verify reads a wheel back: RECORD lists every other entry with its hash and size,
// a platform wheel has exactly one binary with its executable bit and a manifest
// that matches it, and the pure wheel has nothing but Python files and metadata.
func Verify(file string, t Target) error {
	zr, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer zr.Close()
	contents := map[string][]byte{}
	modes := map[string]fs.FileMode{}
	var record string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return err
		}
		if strings.HasSuffix(f.Name, ".dist-info/RECORD") {
			record = string(data)
			continue
		}
		contents[f.Name], modes[f.Name] = data, f.Mode()
	}
	if record == "" {
		return fmt.Errorf("pywheel: %s has no RECORD", file)
	}
	listed := 0
	for _, line := range strings.Split(strings.TrimSpace(record), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) != 3 || strings.HasSuffix(parts[0], "/RECORD") {
			continue
		}
		data, ok := contents[parts[0]]
		if !ok {
			return fmt.Errorf("pywheel: RECORD lists %s, which the wheel lacks", parts[0])
		}
		if parts[1] != recordHash(data) || parts[2] != fmt.Sprint(len(data)) {
			return fmt.Errorf("pywheel: RECORD hash or size of %s does not match the file", parts[0])
		}
		listed++
	}
	if listed != len(contents) {
		return fmt.Errorf("pywheel: RECORD lists %d files, the wheel has %d", listed, len(contents))
	}
	var bins []string
	for name := range contents {
		switch {
		case strings.HasPrefix(name, Distribution+"/_bin/") && !strings.HasSuffix(name, "/manifest.json"):
			bins = append(bins, name)
		case strings.Contains(name, ".dist-info/") || strings.HasSuffix(name, ".py") || strings.HasSuffix(name, "/manifest.json"):
		default:
			return fmt.Errorf("pywheel: unexpected file %s in %s", name, file)
		}
	}
	if t.Pure() {
		if len(bins) != 0 || contents[Distribution+"/_bin/manifest.json"] != nil {
			return fmt.Errorf("pywheel: the pure wheel carries %v", bins)
		}
		return nil
	}
	want := Distribution + "/_bin/" + t.Binary()
	if len(bins) != 1 || bins[0] != want {
		return fmt.Errorf("pywheel: %s must carry exactly %s, has %v", t.Name, want, bins)
	}
	if modes[want]&0o111 == 0 {
		return fmt.Errorf("pywheel: %s lacks its executable bit", want)
	}
	var m Manifest
	if err := json.Unmarshal(contents[Distribution+"/_bin/manifest.json"], &m); err != nil {
		return fmt.Errorf("pywheel: manifest: %v", err)
	}
	sum := sha256.Sum256(contents[want])
	if m.Binary != t.Binary() || m.Target != t.Name || m.Size != int64(len(contents[want])) || m.SHA256 != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("pywheel: manifest %+v does not describe %s", m, want)
	}
	return nil
}
