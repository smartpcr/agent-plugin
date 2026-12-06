//go:build e2e

package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// The fixture release of tools/harness-gate/publish (publish_test.go): the golden
// manifest and wheel table are byte-for-byte what these inputs produce.
const (
	srlSignerIdentity = "CN=Fixture Code Signing, O=smartpcr (thumbprint 00FF)"
	srlSignedMark     = "\x00AUTHENTICODE-FIXTURE"
	// srlPin is the SHA-1 thumbprint the lifecycle pins (DSH_RELEASE_THUMBPRINT).
	srlPin = "0F1E2D3C4B5A69788796A5B4C3D2E1F00F1E2D3C"
	// srlDBName is the store's session database in the harness home (home.DBName).
	srlDBName = "dsh.db"
)

var srlFixtureTime = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

var srlWheelTags = map[string]string{
	"linux_amd64":   "manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64",
	"linux_arm64":   "manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64",
	"windows_amd64": "win_amd64", "windows_arm64": "win_arm64",
}

// srlSigner appends a mark to dsh.exe and verifies only a marked file; err makes
// Sign fail and noop makes it sign nothing.
type srlSigner struct {
	err  error
	noop bool
}

func (s srlSigner) Sign(_ context.Context, path string) error {
	if s.err != nil {
		return s.err
	}
	if s.noop {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, srlSignedMark...), 0o644)
}

func (srlSigner) Verify(_ context.Context, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !bytes.HasSuffix(b, []byte(srlSignedMark)) {
		return "", errors.New("no Authenticode signature")
	}
	return srlSignerIdentity, nil
}

// srlClient records every call of the release host.
type srlClient struct {
	created  []string
	releases []publish.Release
	deleted  []string
}

func (c *srlClient) ReleaseExists(context.Context, string) (bool, error) { return false, nil }
func (c *srlClient) TagCommit(context.Context, string) (string, bool, error) {
	return "", false, nil
}
func (c *srlClient) CreateTag(_ context.Context, tag, commit string) error {
	c.created = append(c.created, tag+" "+commit)
	return nil
}
func (c *srlClient) CreateRelease(_ context.Context, r publish.Release) error {
	c.releases = append(c.releases, r)
	return nil
}
func (c *srlClient) PublishedManifest(context.Context, string) (string, error) { return "", nil }
func (c *srlClient) DeleteDraftRelease(_ context.Context, tag string) error {
	c.deleted = append(c.deleted, tag)
	return nil
}

func (c *srlClient) noCreate() error {
	if len(c.created)+len(c.releases)+len(c.deleted) != 0 {
		return fmt.Errorf("the release client recorded tags %q, %d releases and deletions %q; want no create call", c.created, len(c.releases), c.deleted)
	}
	return nil
}

func srlSum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func srlFileSum(path string) (string, error) {
	b, err := os.ReadFile(path)
	return srlSum(b), err
}

func srlWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func srlZip(files ...string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i < len(files); i += 2 {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: files[i], Method: zip.Store, Modified: srlFixtureTime})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(files[i+1])); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func srlTarGz(files ...string) ([]byte, error) {
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.NoCompression)
	tw := tar.NewWriter(gz)
	for i := 0; i < len(files); i += 2 {
		if err := tw.WriteHeader(&tar.Header{Name: files[i], Mode: 0o755, Size: int64(len(files[i+1])), ModTime: srlFixtureTime, Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write([]byte(files[i+1])); err != nil {
			return nil, err
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func srlArchiveName(version, platform string) string {
	goos, goarch, _ := strings.Cut(platform, "/")
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return "dsh_" + version + "_" + goos + "_" + goarch + ext
}

// srlExe is the fixture binary of one target; extra distinguishes releases.
func srlExe(platform, extra string) string {
	if strings.HasPrefix(platform, "windows/") {
		return "MZ dsh " + extra + platform
	}
	return "ELF dsh " + extra + platform
}

// srlAcceptance are fixture 39.20 acceptance wheels, one per wheel platform.
func srlAcceptance() []publish.WheelRecord {
	var out []publish.WheelRecord
	for i, plat := range append(slices.Clone(publish.PublicTargets), "any") {
		tag := "any"
		if plat != "any" {
			tag = srlWheelTags[strings.Replace(plat, "/", "_", 1)]
		}
		out = append(out, publish.WheelRecord{Platform: plat, Name: "dsh_sdk-1.2.3rc1-py3-none-" + tag + ".whl", SHA256: strings.Repeat(fmt.Sprintf("%x", i+10), 64)})
	}
	return out
}

// srlDryRun is a GoReleaser dry run as the release job finds it under root: the
// six archives of the rehearsal (darwin included), checksums.txt and the notices.
// winExe, when set, is the windows/amd64 archive's dsh.exe (a real dsh build).
func srlDryRun(root, version, commit, extra string, winExe []byte) (publish.Plan, error) {
	dist := filepath.Join(root, "dist")
	var sums strings.Builder
	for _, plat := range []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"} {
		name := srlArchiveName(version, plat)
		var data []byte
		var err error
		if strings.HasPrefix(plat, "windows/") {
			exe := srlExe(plat, extra)
			if winExe != nil && plat == "windows/amd64" {
				exe = string(winExe)
			}
			data, err = srlZip("LICENSE", "MIT\n", "dsh.exe", exe)
		} else {
			data, err = srlTarGz("LICENSE", "MIT\n", "dsh", srlExe(plat, extra))
		}
		if err == nil {
			err = srlWrite(filepath.Join(dist, name), data)
		}
		if err != nil {
			return publish.Plan{}, err
		}
		fmt.Fprintf(&sums, "%s  %s\n", srlSum(data), name)
	}
	if err := srlWrite(filepath.Join(dist, publish.ChecksumFile), []byte(sums.String())); err != nil {
		return publish.Plan{}, err
	}
	var notices []string
	for _, n := range []struct{ name, text string }{{"LICENSE", "MIT License\n"}, {"THIRD_PARTY_NOTICES.md", "# Third-party notices: dsh\n"}} {
		p := filepath.Join(root, "notices", n.name)
		if err := srlWrite(p, []byte(n.text)); err != nil {
			return publish.Plan{}, err
		}
		notices = append(notices, p)
	}
	return publish.Plan{Version: version, Commit: commit, Dist: dist, Out: filepath.Join(root, "out"), Notices: notices,
		Vuln:       publish.VulnResult{Passed: true, Summary: "govulncheck: No vulnerabilities found.", Report: "No vulnerabilities found.\n"},
		Acceptance: srlAcceptance()}, nil
}

// srlWheels stands in for the step-37.5 wheel tool: one stored zip per binary
// directory carrying that binary, plus the pure wheel.
func srlWheels(_ context.Context, version, binDir, outDir string) ([]string, error) {
	var out []string
	write := func(tag string, files ...string) error {
		data, err := srlZip(files...)
		if err != nil {
			return err
		}
		p := filepath.Join(outDir, "dsh_sdk-"+version+"-py3-none-"+tag+".whl")
		out = append(out, p)
		return os.WriteFile(p, data, 0o644)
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
		if err := write(srlWheelTags[target], publish.WheelBinaryDir+exe, string(b)); err != nil {
			return nil, err
		}
	}
	return out, write("any", "dsh_sdk/__init__.py", "")
}

func srlStep(c *srlClient, s publish.Signer) publish.Step {
	return publish.Step{Signer: s, Client: c, Wheels: srlWheels, Provenance: func(context.Context) error { return nil }}
}

// srlExit is the publish command's exit status for the step's result.
func srlExit(err error) int {
	if err != nil {
		return 1
	}
	return 0
}

func srlRepoRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "harness-gate", "publish", "publish.go")); err != nil {
		return "", fmt.Errorf("repository root %s: %w", root, err)
	}
	return root, nil
}

func srlPublishTestdata(name string) (string, error) {
	root, err := srlRepoRoot()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(root, "tools", "harness-gate", "publish", filepath.FromSlash(name)))
	return strings.ReplaceAll(string(b), "\r\n", "\n"), err
}

func srlGitShow(root, rel string) (string, error) {
	cmd := exec.Command("git", "-C", root, "show", "HEAD:"+rel)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git show HEAD:%s: %w", rel, err)
	}
	return strings.ReplaceAll(string(out), "\r\n", "\n"), nil
}

// srlSplitSection returns text before the heading line, the section (the heading
// up to the next "## " line) and the rest.
func srlSplitSection(text, heading string) (before, section, after string, err error) {
	lines := strings.SplitAfter(text, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == heading })
	if start < 0 {
		return "", "", "", fmt.Errorf("no %q section", heading)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	return strings.Join(lines[:start], ""), strings.Join(lines[start:end], ""), strings.Join(lines[end:], ""), nil
}

// srlTableRows puts rows into the table of the heading's section: after its
// existing rows, or in place of them when replace is set.
func srlTableRows(text, heading string, rows []string, replace bool) (string, error) {
	before, section, after, err := srlSplitSection(text, heading)
	if err != nil {
		return "", err
	}
	lines := strings.SplitAfter(section, "\n")
	sep := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "| --- |") })
	if sep < 0 {
		return "", fmt.Errorf("the %q section has no table", heading)
	}
	end := sep + 1
	for end < len(lines) && strings.HasPrefix(lines[end], "|") {
		end++
	}
	keep := lines[sep+1 : end]
	if replace {
		keep = nil
	}
	out := slices.Concat(lines[:sep+1], keep, rows, lines[end:])
	return before + strings.Join(out, "") + after, nil
}

// srlFillAcceptance makes ws the only rows of the DH-S-39 Acceptance wheels
// table, as step 39.20 records them.
func srlFillAcceptance(text string, ws []publish.WheelRecord) (string, error) {
	var rows []string
	for _, w := range ws {
		rows = append(rows, fmt.Sprintf("| %s | `%s` | `%s` |\n", w.Platform, w.Name, w.SHA256))
	}
	return srlTableRows(text, publish.AcceptanceWheelsHeading, rows, true)
}

// srlRelease is one signed release built by the release step, as gh release
// download leaves it: dsh_checksums.txt and the windows/amd64 archive.
type srlRelease struct {
	Tag, Dir, Archive string
	SignedExe         string
	Identity          string
}

// srlLifecycleSpec is the input of the lifecycle driver (srlDriverSource).
type srlLifecycleSpec struct {
	Pin              string
	Releases         []srlRelease
	Tampered         srlRelease
	Signed           map[string]srlSignature
	Venue            bool
	RealAuthenticode bool
	InstallDir       string
	PathDirs         []string
	Home             string
	Seed             string
	Report           string
}

type srlSignature struct {
	Status      string `json:"Status"`
	Thumbprint  string `json:"Thumbprint"`
	Subject     string `json:"Subject"`
	Timestamped bool   `json:"Timestamped"`
}

// srlRun is one dsh command the driver ran.
type srlRun struct {
	Args           []string
	Code           int
	Stdout, Stderr string
}

type srlLifecycleReport struct {
	SessionID   string
	SignedBy    string
	Import      srlRun
	SeedExport  string
	AfterExport string
	Staged      []struct {
		Tag, ArchiveSHA256, ExeSHA256 string
		Signature                     srlSignature
	}
	Installs []struct {
		Step, Tag, ExeSHA256, CheckErr string
		Signature                      srlSignature
		OnPath                         []string
		Version, List                  srlRun
		ExportEqual                    bool
		KeepsEvents                    string
	}
	StatusBeforeUpgrade, StoreCheck, AfterList srlRun
	UninstallOnPath                            []string
	ExeLeft, DirLeft                           bool
	Before, Upgraded, After                    map[string]string
	Change                                     struct{ Added, Removed, Changed []string }
	UnchangedErr, SinceSeedErr, KeepsErr       string
	AfterKeepsEvents                           string
	TamperedErr                                string
	TamperedLeft, TamperedReal                 bool
}

// srlDriverSource is added to src/harness/internal/release/lifecycle with
// go test -overlay (nothing is written into the tree): the internal package is
// out of this module's reach. It is DH-E-ELECTRONBUILDER-2 on the scratch
// machine the spec names: stage each release with the real lifecycle library
// (checksum and Authenticode pin), seed the home with the older dsh.exe, install
// and upgrade by copying dsh.exe into the install folder and running the
// installed copy against the home, uninstall, and list the home throughout.
const srlDriverSource = `package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type e2eRelease struct{ Tag, Dir, Archive, SignedExe, Identity string }

type e2eSpec struct {
	Pin              string
	Releases         []e2eRelease
	Tampered         e2eRelease
	Signed           map[string]Signature
	Venue            bool
	RealAuthenticode bool
	InstallDir       string
	PathDirs         []string
	Home             string
	Seed             string
	Report           string
}

type e2eRun struct {
	Args           []string
	Code           int
	Stdout, Stderr string
}

type e2eStaged struct {
	Tag, ArchiveSHA256, ExeSHA256 string
	Signature                     Signature
}

type e2eInstall struct {
	Step, Tag, ExeSHA256, CheckErr string
	Signature                      Signature
	OnPath                         []string
	Version, List                  e2eRun
	ExportEqual                    bool
	KeepsEvents                    string
}

type e2eReport struct {
	SessionID, SignedBy                        string
	Import                                     e2eRun
	SeedExport, AfterExport                    string
	Staged                                     []e2eStaged
	Installs                                   []e2eInstall
	StatusBeforeUpgrade, StoreCheck, AfterList e2eRun
	UninstallOnPath                            []string
	ExeLeft, DirLeft                           bool
	Before, Upgraded, After                    map[string]string
	Change                                     Change
	UnchangedErr, SinceSeedErr, KeepsErr       string
	AfterKeepsEvents                           string
	TamperedErr                                string
	TamperedLeft, TamperedReal                 bool
}

func TestE2ELifecycleDriver(t *testing.T) {
	raw, err := os.ReadFile(os.Getenv("DSH_E2E_LIFECYCLE_SPEC"))
	if err != nil {
		t.Fatal(err)
	}
	var spec e2eSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var rep e2eReport
	defer func() {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(spec.Report, b, 0o644); err != nil {
			t.Error(err)
		}
	}()
	// fixture is Get-AuthenticodeSignature under the fixture signing identity:
	// the release step's signed dsh.exe is Valid under the pinned certificate,
	// any other file NotSigned; its JSON goes through ParseSignature.
	fixture := func(p string) (Signature, error) {
		sum, err := FileSHA256(p)
		if err != nil {
			return Signature{}, err
		}
		s, ok := spec.Signed[sum]
		if !ok {
			s = Signature{Status: "NotSigned"}
		}
		out, err := json.Marshal(s)
		if err != nil {
			return Signature{}, err
		}
		return ParseSignature(out)
	}
	// authenticode runs the real Get-AuthenticodeSignature (SignatureScript).
	authenticode := func(p string) (Signature, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", SignatureScript)
		// A PSModulePath inherited from PowerShell 7 stops Windows PowerShell
		// loading Microsoft.PowerShell.Security; let it use its own.
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(kv), "PSMODULEPATH=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "DSH_SIGNED_FILE="+p)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return Signature{}, fmt.Errorf("%v\n%s", err, out)
		}
		return ParseSignature(out)
	}
	stage := func(r e2eRelease, dest string, sign func(string) (Signature, error)) (Staged, error) {
		list, err := os.ReadFile(filepath.Join(r.Dir, ChecksumFile))
		if err != nil {
			return Staged{}, err
		}
		sums, err := ParseChecksums(string(list))
		if err != nil {
			return Staged{}, err
		}
		return Stage(filepath.Join(r.Dir, r.Archive), sums, dest, spec.Pin, sign)
	}
	installed := filepath.Join(spec.InstallDir, "dsh.exe")
	path := strings.Join(append([]string{spec.InstallDir}, spec.PathDirs...), string(os.PathListSeparator))
	// dsh runs bin --home <home> args with the install folder first on PATH.
	dsh := func(bin string, args ...string) e2eRun {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append([]string{"--home", spec.Home}, args...)...)
		cmd.Env = append(os.Environ(), "DSH_HOME="+spec.Home, "PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"))
		var so, se bytes.Buffer
		cmd.Stdout, cmd.Stderr = &so, &se
		err := cmd.Run()
		r := e2eRun{Args: args, Stdout: so.String(), Stderr: se.String()}
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			r.Code = ee.ExitCode()
		case err != nil:
			r.Code, r.Stderr = -1, r.Stderr+err.Error()
		}
		return r
	}
	export := func(bin, step string) []byte {
		r := dsh(bin, "session", "export", rep.SessionID, "--out", "-")
		if r.Code != 0 {
			t.Fatalf("%s: dsh session export exited %d: %s", step, r.Code, r.Stderr)
		}
		return []byte(r.Stdout)
	}

	// sign checks a dsh.exe: the real Get-AuthenticodeSignature on the venue,
	// the fixture signing identity in the stand-in.
	sign := fixture
	rep.SignedBy = "fixture"
	if spec.Venue {
		sign, rep.SignedBy = authenticode, "Get-AuthenticodeSignature"
	}

	// (1) Stage both releases before any dsh runs.
	staged := make([]string, len(spec.Releases))
	for i, r := range spec.Releases {
		st, err := stage(r, filepath.Join(filepath.Dir(r.Dir), "staged-"+Version(r.Tag), "dsh.exe"), sign)
		if err != nil {
			t.Fatalf("(1) %s: %v", r.Tag, err)
		}
		staged[i] = st.Path
		rep.Staged = append(rep.Staged, e2eStaged{r.Tag, st.ArchiveSHA256, st.ExeSHA256, st.Signature})
	}

	// (2) The older dsh.exe seeds the home with one session; export and list it.
	rep.Import = dsh(staged[0], "session", "import", spec.Seed, "--json")
	var seeded struct {
		ID string ` + "`json:\"id\"`" + `
	}
	if rep.Import.Code != 0 || json.Unmarshal([]byte(rep.Import.Stdout), &seeded) != nil || seeded.ID == "" {
		t.Fatalf("(2) dsh session import exited %d:\n%s%s", rep.Import.Code, rep.Import.Stdout, rep.Import.Stderr)
	}
	rep.SessionID = seeded.ID
	seedExport := export(staged[0], "(2)")
	rep.SeedExport = string(seedExport)
	if rep.Before, err = Listing(spec.Home); err != nil {
		t.Fatal(err)
	}

	// (3) install and (4) upgrade: copy dsh.exe into the install folder on PATH,
	// check the installed copy and run it against the home.
	for i, r := range spec.Releases {
		in := e2eInstall{Step: []string{"(3) install", "(4) upgrade"}[i], Tag: r.Tag}
		if i == 1 {
			rep.StatusBeforeUpgrade = dsh(installed, "status")
		}
		data, err := os.ReadFile(staged[i])
		if err == nil {
			err = os.MkdirAll(spec.InstallDir, 0o700)
		}
		if err == nil {
			err = os.WriteFile(installed, data, 0o755)
		}
		if err != nil {
			t.Fatalf("%s: %v", in.Step, err)
		}
		in.ExeSHA256, _ = FileSHA256(installed)
		if in.Signature, err = sign(installed); err == nil {
			err = in.Signature.Check(spec.Pin)
		}
		if err != nil {
			in.CheckErr = err.Error()
		}
		in.OnPath = OnPath("dsh.exe", path, IsFile)
		in.Version = dsh(installed, "version")
		in.List = dsh(installed, "session", "list")
		after := export(installed, in.Step)
		in.ExportEqual = bytes.Equal(after, seedExport)
		if err := KeepsEvents(seedExport, after); err != nil {
			in.KeepsEvents = err.Error()
		}
		rep.Installs = append(rep.Installs, in)
	}
	rep.StoreCheck = dsh(installed, "store", "check")
	if rep.Upgraded, err = Listing(spec.Home); err != nil {
		t.Fatal(err)
	}

	// (5) Uninstall: delete the binary and its folder; the home stays.
	if err := os.RemoveAll(spec.InstallDir); err != nil {
		t.Fatalf("(5) %v", err)
	}
	rep.UninstallOnPath = OnPath("dsh.exe", path, IsFile)
	rep.ExeLeft = IsFile(installed)
	_, serr := os.Stat(spec.InstallDir)
	rep.DirLeft = serr == nil
	if rep.After, err = Listing(spec.Home); err != nil {
		t.Fatal(err)
	}
	if err := Compare(rep.Upgraded, rep.After).Unchanged(); err != nil {
		rep.UnchangedErr = err.Error()
	}
	rep.Change = Compare(rep.Before, rep.After)
	if err := rep.Change.Unchanged(); err != nil {
		rep.SinceSeedErr = err.Error()
	}
	if err := rep.Change.Keeps(); err != nil {
		rep.KeepsErr = err.Error()
	}
	rep.AfterList = dsh(staged[1], "session", "list")
	after := export(staged[1], "(5)")
	rep.AfterExport = string(after)
	if err := KeepsEvents(seedExport, after); err != nil {
		rep.AfterKeepsEvents = err.Error()
	}

	// A release whose dsh.exe is unsigned is refused and leaves no binary; on
	// Windows the real Get-AuthenticodeSignature reads it.
	tsign := sign
	if spec.RealAuthenticode {
		tsign, rep.TamperedReal = authenticode, true
	}
	dest := filepath.Join(filepath.Dir(spec.Tampered.Dir), "staged-tampered", "dsh.exe")
	if _, err := stage(spec.Tampered, dest, tsign); err != nil {
		rep.TamperedErr = err.Error()
	}
	rep.TamperedLeft = IsFile(dest)
}
`

// srlWorld is the state of one scenario.
type srlWorld struct {
	tmp string

	plan   publish.Plan
	client *srlClient
	signer publish.Signer
	cand   *publish.Candidate
	runErr error

	prov    publish.Provenance
	provErr error

	s39Text, s46Text string
	s39Copy, s46Copy string
	s39, s46         *closure.Record
	blockers         []string
	s39Filled        *closure.Record
	paired           []string
	recorded46       string

	machine      string
	localAppData string
	homeDir      string
	pathDirs     []string
	seed         string
	seedID       string
	releases     []srlRelease
	unsigned     []byte
	pin          string
	report       srlLifecycleReport
	venue        bool
}

func (w *srlWorld) dir(name string) (string, error) {
	if w.tmp == "" {
		d, err := os.MkdirTemp("", "dsh-e2e-srl-")
		if err != nil {
			return "", err
		}
		w.tmp = d
	}
	d := filepath.Join(w.tmp, name)
	return d, os.MkdirAll(d, 0o755)
}

// --- Release manifest complete / Unsigned Windows build cannot publish ---

func (w *srlWorld) aDryRunReleaseBuild(version, commit string) error {
	root, err := w.dir("release")
	if err != nil {
		return err
	}
	if w.plan, err = srlDryRun(root, version, commit, "", nil); err != nil {
		return err
	}
	list, err := os.ReadFile(filepath.Join(w.plan.Dist, publish.ChecksumFile))
	if err != nil {
		return err
	}
	if !strings.Contains(string(list), "darwin") {
		return errors.New("the dry run has no darwin archive; the no-macOS assertion would prove nothing")
	}
	w.client, w.signer = &srlClient{}, srlSigner{}
	return nil
}

func (w *srlWorld) thePublishStepRuns() error {
	w.cand, w.runErr = srlStep(w.client, w.signer).Run(context.Background(), w.plan)
	if w.runErr != nil {
		return fmt.Errorf("the publish step failed: %w", w.runErr)
	}
	if len(w.client.releases) != 1 {
		return fmt.Errorf("the client recorded %d releases, want 1", len(w.client.releases))
	}
	return nil
}

func (w *srlWorld) manifestEqualsGolden(name string) error {
	want, err := srlPublishTestdata(name)
	if err != nil {
		return err
	}
	if w.cand.Manifest != want {
		return fmt.Errorf("the manifest differs from %s:\n%s", name, w.cand.Manifest)
	}
	var published string
	for _, a := range w.client.releases[0].Assets {
		if a.Name == publish.ManifestFile {
			b, err := os.ReadFile(a.Path)
			if err != nil {
				return err
			}
			published = string(b)
		}
	}
	if published != w.cand.Manifest {
		return fmt.Errorf("the published %s is not the candidate's manifest:\n%s", publish.ManifestFile, published)
	}
	return nil
}

// assetsHashTo fails unless every published asset hashes, on disk, to its recorded SHA-256.
func (w *srlWorld) assetsHashTo() error {
	for _, a := range w.client.releases[0].Assets {
		got, err := srlFileSum(a.Path)
		if err != nil {
			return err
		}
		if got != a.SHA256 {
			return fmt.Errorf("%s hashes to %s but is recorded as %s", a.Name, got, a.SHA256)
		}
	}
	return nil
}

func (w *srlWorld) manifestListsBinaries() error {
	if err := w.assetsHashTo(); err != nil {
		return err
	}
	for _, plat := range publish.PublicTargets {
		i := slices.IndexFunc(w.cand.Assets, func(a publish.Asset) bool { return a.Kind == publish.KindArchive && a.Platform == plat })
		if i < 0 {
			return fmt.Errorf("no archive for %s", plat)
		}
		a := w.cand.Assets[i]
		line := "\n  " + plat + " " + a.Name + " sha256:" + a.SHA256
		if strings.HasPrefix(plat, "windows/") {
			line += ` dsh.exe signed by "` + srlSignerIdentity + `"`
		}
		if !strings.Contains(w.cand.Manifest, line+"\n") {
			return fmt.Errorf("the manifest has no line %q", strings.TrimSpace(line))
		}
	}
	return nil
}

func (w *srlWorld) manifestListsModuleTags() error {
	var want []string
	for _, tag := range publish.ModuleTags(w.plan.Version) {
		want = append(want, tag+" "+w.plan.Commit)
		if !strings.Contains(w.cand.Manifest, "\n  "+tag+" "+w.plan.Commit+"\n") {
			return fmt.Errorf("the manifest does not list %s on %s", tag, w.plan.Commit)
		}
	}
	if !slices.Equal(w.client.created, want) {
		return fmt.Errorf("the client created tags %q, want %q", w.client.created, want)
	}
	if r := w.client.releases[0]; r.Commit != w.plan.Commit || r.Tag != publish.Tag(w.plan.Version) {
		return fmt.Errorf("release %s on %s, want %s on %s", r.Tag, r.Commit, publish.Tag(w.plan.Version), w.plan.Commit)
	}
	return nil
}

func (w *srlWorld) manifestListsNoticesVulnWheels() error {
	m := w.cand.Manifest
	for _, a := range w.cand.Assets {
		switch a.Kind {
		case publish.KindNotices, publish.KindVuln:
			if !strings.Contains(m, "\n  "+a.Name+" sha256:"+a.SHA256+"\n") {
				return fmt.Errorf("the manifest does not list %s %s", a.Name, a.SHA256)
			}
		}
	}
	for _, n := range publish.RequiredNotices {
		if !slices.ContainsFunc(w.cand.Assets, func(a publish.Asset) bool { return a.Kind == publish.KindNotices && a.Name == n }) {
			return fmt.Errorf("the release has no %s notice", n)
		}
	}
	if !strings.Contains(m, "\nvulnerability check: pass ("+w.plan.Vuln.Summary+")\n") {
		return errors.New("the manifest does not record the vulnerability-check result")
	}
	if len(w.cand.WheelPairs) != len(publish.PublicTargets)+1 {
		return fmt.Errorf("%d wheels, want one per public target and the pure wheel", len(w.cand.WheelPairs))
	}
	for _, p := range w.cand.WheelPairs {
		line := fmt.Sprintf("\n  %s %s sha256:%s acceptance: %s sha256:%s\n", p.Platform, p.Release.Name, p.Release.SHA256, p.Acceptance.Name, p.Acceptance.SHA256)
		if !strings.Contains(m, line) || p.Acceptance.SHA256 == "" {
			return fmt.Errorf("the manifest has no wheel line %q", strings.TrimSpace(line))
		}
	}
	return nil
}

func (w *srlWorld) noMacOSAsset() error {
	for _, a := range append(slices.Clone(w.cand.Assets), w.client.releases[0].Assets...) {
		if s := strings.ToLower(a.Name + " " + a.Platform); strings.Contains(s, "darwin") || strings.Contains(s, "macos") {
			return fmt.Errorf("the release carries the macOS asset %s", a.Name)
		}
	}
	const none = "\nmacOS assets: none "
	i := strings.Index(w.cand.Manifest, none)
	if i < 0 {
		return errors.New("the manifest does not say the release has no macOS asset")
	}
	if strings.Contains(strings.ToLower(w.cand.Manifest[:i]), "darwin") {
		return errors.New("the manifest names a darwin asset")
	}
	return nil
}

func (w *srlWorld) aSignerThat(fault string) error {
	switch fault {
	case "returns an error":
		w.signer = srlSigner{err: errors.New("certificate not available")}
	case "leaves dsh.exe unsigned":
		w.signer = srlSigner{noop: true}
	default:
		return fmt.Errorf("unknown signer fault %q", fault)
	}
	return nil
}

func (w *srlWorld) thePublishStepEvaluates() error {
	w.cand, w.runErr = srlStep(w.client, w.signer).Run(context.Background(), w.plan)
	return nil
}

func (w *srlWorld) returnsNonZeroNamingUnsigned() error {
	if srlExit(w.runErr) == 0 {
		return errors.New("the publish step returned zero with an unsigned Windows build")
	}
	if !strings.Contains(w.runErr.Error(), "unsigned Windows build never publishes") {
		return fmt.Errorf("the refusal does not name the unsigned Windows build: %v", w.runErr)
	}
	if w.cand != nil {
		return errors.New("a refused step returned a candidate")
	}
	return nil
}

func (w *srlWorld) clientRecordsNoCreate() error { return w.client.noCreate() }

// --- Python change after S39 blocks publication ---

func (w *srlWorld) theClosureCommit(closed string) error {
	w.prov = publish.Provenance{ClosureCommit: closed, WheelRuns: []string{closed}}
	return nil
}

func (w *srlWorld) aCommitListTouching(commit, path string) error {
	w.prov.After = []publish.Commit{{SHA: commit, Paths: []string{path}}}
	return nil
}

func (w *srlWorld) aCommitListTouchingOnly(commit string, table *godog.Table) error {
	var paths []string
	for i, r := range table.Rows {
		if i > 0 {
			paths = append(paths, r.Cells[0].Value)
		}
	}
	if len(paths) == 0 {
		return errors.New("no path")
	}
	w.prov.After = []publish.Commit{{SHA: commit, Paths: paths}}
	return nil
}

func (w *srlWorld) theProvenanceCheckRuns() error {
	w.provErr = w.prov.Check()
	return nil
}

func (w *srlWorld) itFailsNaming(step, commit, path string) error {
	if w.provErr == nil {
		return errors.New("the provenance check passed")
	}
	msg := w.provErr.Error()
	for _, want := range []string{"step " + step + " must be rerun", commit, path + " (37.4)"} {
		if !strings.Contains(msg, want) {
			return fmt.Errorf("the refusal %q does not name %q", msg, want)
		}
	}
	return nil
}

func (w *srlWorld) gatedPublish() (*srlClient, error) {
	root, err := w.dir(fmt.Sprintf("gated-%d", time.Now().UnixNano()))
	if err != nil {
		return nil, err
	}
	plan, err := srlDryRun(root, "1.2.3", "0123456789abcdef0123456789abcdef01234567", "", nil)
	if err != nil {
		return nil, err
	}
	c := &srlClient{}
	s := srlStep(c, srlSigner{})
	p := w.prov
	s.Provenance = func(context.Context) error { return p.Check() }
	_, err = s.Run(context.Background(), plan)
	return c, err
}

func (w *srlWorld) gatedPublishRefused() error {
	c, err := w.gatedPublish()
	if srlExit(err) == 0 {
		return errors.New("a publish step gated by the failing check published")
	}
	if !strings.Contains(err.Error(), closure.S39WheelStep) {
		return fmt.Errorf("the refusal does not name step %s: %v", closure.S39WheelStep, err)
	}
	return c.noCreate()
}

func (w *srlWorld) itPasses() error {
	if w.provErr != nil {
		return fmt.Errorf("the provenance check refused: %v", w.provErr)
	}
	c, err := w.gatedPublish()
	if err != nil {
		return fmt.Errorf("a publish step gated by the passing check failed: %v", err)
	}
	if len(c.releases) != 1 {
		return fmt.Errorf("the gated publish recorded %d releases, want 1", len(c.releases))
	}
	return nil
}

// --- Wheel provenance recorded ---

func (w *srlWorld) theCommittedRecords() error {
	root, err := srlRepoRoot()
	if err != nil {
		return err
	}
	if w.s39Text, err = srlGitShow(root, closure.RecordPath(publish.Story, acceptance.S39Stage)); err != nil {
		return err
	}
	w.s46Text, err = srlGitShow(root, closure.RecordPath(publish.Story, publish.S46Stage))
	return err
}

func (w *srlWorld) theProvenanceCheckReadsThem() error {
	root, err := srlRepoRoot()
	if err != nil {
		return err
	}
	if w.s39, err = publish.ReadRecordAt(root, "HEAD", acceptance.S39Stage, publish.AcceptanceWheelsHeading); err != nil {
		return err
	}
	if w.s46, err = publish.ReadRecordAt(root, "HEAD", publish.S46Stage, publish.ReleaseWheelsHeading); err != nil {
		return err
	}
	w.blockers = publish.CheckWheelRecords(w.s39, w.s46)
	return nil
}

var srlMissingWheel = regexp.MustCompile(`: no (acceptance|release) wheel for (\S+)$`)

// srlWheelPlatforms are the platforms a release wheel is published for.
func srlWheelPlatforms() []string { return append(slices.Clone(publish.PublicTargets), "any") }

// committedPairsAgree holds for whatever rows the committed records carry today:
// each listed release wheel sits beside the acceptance wheel DH-S-39 records for
// its platform, with both SHA-256 digests.
func (w *srlWorld) committedPairsAgree() error {
	for _, t := range []struct {
		rec     *closure.Record
		heading string
	}{{w.s39, publish.AcceptanceWheelsHeading}, {w.s46, publish.ReleaseWheelsHeading}} {
		if tb := t.rec.Extra[t.heading]; tb == nil || !tb.Present {
			return fmt.Errorf("%s has no %q table", t.rec.Path, t.heading)
		}
	}
	acc, bad := publish.AcceptanceWheels(w.s39)
	if len(bad) != 0 {
		return fmt.Errorf("malformed acceptance wheel rows: %q", bad)
	}
	for _, b := range w.blockers {
		if !srlMissingWheel.MatchString(b) {
			return fmt.Errorf("a committed release wheel disagrees with its acceptance wheel: %s", b)
		}
	}
	for _, r := range w.s46.Extra[publish.ReleaseWheelsHeading].Rows {
		plat := r.Get("platform")
		i := slices.IndexFunc(acc, func(a publish.WheelRecord) bool { return a.Platform == plat })
		if i < 0 {
			continue // named as a blocker; committedGapsAreBlockers checks it
		}
		if r.Get("acceptance sha-256") != acc[i].SHA256 || len(r.Get("release sha-256")) != 64 {
			return fmt.Errorf("%s release wheel %s (%s) is beside %s; DH-S-39 records %s", plat, r.Get("release wheel"), r.Get("release sha-256"), r.Get("acceptance sha-256"), acc[i].SHA256)
		}
		w.paired = append(w.paired, plat)
	}
	return nil
}

// committedGapsAreBlockers: a platform the committed records do not pair is a
// blocker that names it, so no unpaired wheel can pass the check.
func (w *srlWorld) committedGapsAreBlockers() error {
	for _, plat := range srlWheelPlatforms() {
		if slices.Contains(w.paired, plat) {
			continue
		}
		if !slices.ContainsFunc(w.blockers, func(b string) bool { return strings.HasSuffix(b, " wheel for "+plat) }) {
			return fmt.Errorf("the committed records pair no wheel for %s and the check does not say so: %q", plat, w.blockers)
		}
	}
	if len(w.paired)+len(w.blockers) == 0 {
		return errors.New("the check read no wheel row and named no blocker")
	}
	return nil
}

// committedDraftKept: RetireAcceptanceDraft, the release job's use of the check,
// keeps the acceptance draft while any committed blocker remains.
func (w *srlWorld) committedDraftKept() error {
	if len(w.blockers) == 0 {
		return nil // nothing to keep the draft for
	}
	c := &srlClient{}
	err := srlStep(c, srlSigner{}).RetireAcceptanceDraft(context.Background(), "v1.2.3", "dsh-acceptance-v1.2.3-rc1", w.s39, w.s46)
	if len(c.deleted) != 0 {
		return fmt.Errorf("the draft was deleted with blockers %q", w.blockers)
	}
	if err == nil || !strings.Contains(err.Error(), "kept") {
		return fmt.Errorf("RetireAcceptanceDraft did not keep the draft: %v", err)
	}
	for _, b := range w.blockers {
		if !strings.Contains(err.Error(), b) {
			return fmt.Errorf("the kept draft's reason %q does not name %q", err, b)
		}
	}
	return nil
}

// theCopies are the fixture records: copies of the committed DH-S-39 and
// DH-S-46, as committed or with wheel rows an earlier 39.20 run and release
// left in them, so the fixture holds whatever the committed tables come to hold.
func (w *srlWorld) theCopies(state string) error {
	w.s39Copy, w.s46Copy = w.s39Text, w.s46Text
	if state == "are as committed" {
		return nil
	}
	old := "`dsh_sdk-1.2.2rc1-py3-none-win_amd64.whl`"
	var err error
	if w.s39Copy, err = srlTableRows(w.s39Copy, publish.AcceptanceWheelsHeading, []string{
		"| windows/amd64 | " + old + " | `" + strings.Repeat("1", 64) + "` |\n",
		"| any | `dsh_sdk-1.2.2rc1-py3-none-any.whl` | `" + strings.Repeat("2", 64) + "` |\n",
	}, false); err != nil {
		return err
	}
	w.s46Copy, err = srlTableRows(w.s46Copy, publish.ReleaseWheelsHeading, []string{
		"| windows/amd64 | `dsh_sdk-1.2.2-py3-none-win_amd64.whl` | `" + strings.Repeat("3", 64) + "` | " + old + " | `" + strings.Repeat("1", 64) + "` |\n",
	}, false)
	return err
}

func (w *srlWorld) wheelsAreRecorded() error {
	filled, err := srlFillAcceptance(w.s39Copy, srlAcceptance())
	if err != nil {
		return err
	}
	rel39 := closure.RecordPath(publish.Story, acceptance.S39Stage)
	if w.s39Filled, err = closure.ParseDocument(rel39, strings.NewReader(filled), publish.AcceptanceWheelsHeading); err != nil {
		return err
	}
	acc, bad := publish.AcceptanceWheels(w.s39Filled)
	if len(bad) != 0 || !slices.Equal(acc, srlAcceptance()) {
		return fmt.Errorf("DH-S-39 acceptance wheels %v, malformed %q", acc, bad)
	}
	root, err := w.dir("wheels")
	if err != nil {
		return err
	}
	if w.plan, err = srlDryRun(root, "1.2.3", "0123456789abcdef0123456789abcdef01234567", "", nil); err != nil {
		return err
	}
	w.plan.Acceptance = acc
	w.client = &srlClient{}
	if w.cand, err = srlStep(w.client, srlSigner{}).Run(context.Background(), w.plan); err != nil {
		return err
	}
	path := filepath.Join(root, "DH-S-46.md")
	if err := os.WriteFile(path, []byte(w.s46Copy), 0o644); err != nil {
		return err
	}
	if err := publish.RecordWheels(path, w.cand.WheelPairs); err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	w.recorded46 = string(b)
	return err
}

func (w *srlWorld) sectionEqualsGolden(heading, name string) error {
	want, err := srlPublishTestdata(name)
	if err != nil {
		return err
	}
	_, wantSec, _, err := srlSplitSection(want, heading)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	_, got, _, err := srlSplitSection(w.recorded46, heading)
	if err != nil {
		return err
	}
	if got != wantSec {
		return fmt.Errorf("the recorded %q section differs from %s:\n%s", heading, name, got)
	}
	return nil
}

func (w *srlWorld) everyReleaseWheelBesideAcceptance() error {
	rel46 := closure.RecordPath(publish.Story, publish.S46Stage)
	s46, err := closure.ParseDocument(rel46, strings.NewReader(w.recorded46), publish.ReleaseWheelsHeading)
	if err != nil {
		return err
	}
	if b := publish.CheckWheelRecords(w.s39Filled, s46); len(b) != 0 {
		return fmt.Errorf("the provenance check refuses the recorded wheels: %q", b)
	}
	acc, _ := publish.AcceptanceWheels(w.s39Filled)
	rows := s46.Extra[publish.ReleaseWheelsHeading].Rows
	if len(rows) != len(acc) {
		return fmt.Errorf("%d release wheel rows, want %d", len(rows), len(acc))
	}
	for _, r := range rows {
		plat := r.Get("platform")
		i := slices.IndexFunc(w.cand.Assets, func(a publish.Asset) bool { return a.Kind == publish.KindWheel && a.Platform == plat })
		j := slices.IndexFunc(acc, func(a publish.WheelRecord) bool { return a.Platform == plat })
		if i < 0 || j < 0 {
			return fmt.Errorf("row %s has no release wheel or acceptance wheel", plat)
		}
		onDisk, err := srlFileSum(w.cand.Assets[i].Path)
		if err != nil {
			return err
		}
		if r.Get("release sha-256") != onDisk || r.Get("acceptance sha-256") != acc[j].SHA256 || r.Get("release wheel") != w.cand.Assets[i].Name {
			return fmt.Errorf("row %s lists %s %s beside %s; the wheel %s hashes to %s and DH-S-39 records %s",
				plat, r.Get("release wheel"), r.Get("release sha-256"), r.Get("acceptance sha-256"), w.cand.Assets[i].Name, onDisk, acc[j].SHA256)
		}
	}
	return nil
}

func (w *srlWorld) restOfRecordUnchanged() error {
	b0, _, a0, err := srlSplitSection(w.s46Text, publish.ReleaseWheelsHeading)
	if err != nil {
		return err
	}
	b1, _, a1, err := srlSplitSection(w.recorded46, publish.ReleaseWheelsHeading)
	if err != nil {
		return err
	}
	if b0 != b1 || a0 != a1 {
		return errors.New("RecordWheels changed DH-S-46 outside its Release wheels section")
	}
	return nil
}

// --- Signed binary lifecycle keeps the home ---

const srlStandardUserGroups = `GROUP INFORMATION
-----------------
Group Name                             Type             SID          Attributes
====================================== ================ ============ ==================================================
Everyone                               Well-known group S-1-1-0      Mandatory group, Enabled by default, Enabled group
BUILTIN\Users                          Alias            S-1-5-32-545 Mandatory group, Enabled by default, Enabled group
NT AUTHORITY\INTERACTIVE               Well-known group S-1-5-4      Mandatory group, Enabled by default, Enabled group
Mandatory Label\Medium Mandatory Level Label            S-1-16-8192
`

func srlExists(p string) bool { _, err := os.Stat(p); return err == nil }

// srlBatch checks that guarded batch step is DH-E-ELECTRONBUILDER-2 on the
// Windows lane as a non-elevated standard user on a clean machine.
func srlBatch(step string) error {
	b, ok := guarded.Batches[step]
	if !ok {
		return fmt.Errorf("no guarded batch %s", step)
	}
	if b.Stage != "DH-S-46" || !slices.Equal(b.IDs, []string{"DH-E-ELECTRONBUILDER-2"}) || !slices.Equal(b.Lanes, []guarded.Lane{guarded.Windows}) ||
		!b.StandardUser || !b.NonElevated || !b.CleanMachine {
		return fmt.Errorf("batch %s is %+v; want DH-E-ELECTRONBUILDER-2 on the Windows lane, standard user, non-elevated, clean machine", step, b)
	}
	return nil
}

func (w *srlWorld) aScratchMachine(step string) error {
	if err := srlBatch(step); err != nil {
		return err
	}
	if guarded.Administrator(srlStandardUserGroups) {
		return errors.New("a standard user's token reads as an administrator")
	}
	if sid, elevated := guarded.Elevated(srlStandardUserGroups); elevated {
		return fmt.Errorf("a standard user's token reads as elevated (%s)", sid)
	}
	if !guarded.Administrator(srlStandardUserGroups + "BUILTIN\\Administrators Alias S-1-5-32-544 Group used for deny only\n") {
		return errors.New("an administrator's deny-only membership is not refused")
	}
	var err error
	if w.machine, err = w.dir("machine"); err != nil {
		return err
	}
	w.localAppData = filepath.Join(w.machine, "Users", "standard", "AppData", "Local")
	w.homeDir = filepath.Join(w.machine, "Users", "standard", ".dsh")
	w.pathDirs = []string{filepath.Join(w.machine, "Windows", "System32"), filepath.Join(w.machine, "Users", "standard", "bin")}
	for _, d := range append([]string{w.localAppData}, w.pathDirs...) {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	pathList := strings.Join(w.pathDirs, string(os.PathListSeparator))
	if err := guarded.CleanMachine(pathList, w.localAppData, srlExists); err != nil {
		return fmt.Errorf("the scratch machine is refused: %v", err)
	}
	if err := guarded.CleanMachine(pathList, w.localAppData, func(p string) bool { return p == guarded.InstallDir(w.localAppData) }); err == nil {
		return errors.New("an existing install folder is not refused")
	}
	w.pin = srlPin
	return nil
}

// srlVenueEnv are the inputs the guarded 46.7 venue declares.
var srlVenueEnv = []string{"DSH_RELEASE_THUMBPRINT", "DSH_UPGRADE_FROM_TAG", "DSH_RELEASE_TAG", "DSH_SCENARIO_ELECTRONBUILDER2_SEED"}

// srlLabTag classifies the acceptance lifecycle scenario as a lab setup: it is
// selected only on the guarded 46.7 venue (service:clean-vm with
// service:signing-identity).
const srlLabTag = "@setup-lab-clean-vm"

// srlVenueMissing names what this machine lacks to be the 46.7 venue; empty
// selects the @setup-lab-clean-vm scenario.
func srlVenueMissing() []string {
	var missing []string
	if runtime.GOOS != "windows" {
		missing = append(missing, "a Windows machine (GOOS is "+runtime.GOOS+")")
	}
	for _, k := range srlVenueEnv {
		if os.Getenv(k) == "" {
			missing = append(missing, k)
		}
	}
	return missing
}

// theGuardedVenue admits the machine this suite runs on as the 46.7 venue: the
// real token is a standard user's and not elevated, and dsh is neither on the
// real PATH nor under the real %LOCALAPPDATA%. The scenario is only selected
// on the venue, so a missing input here fails rather than skips.
func (w *srlWorld) theGuardedVenue(step string) error {
	if err := srlBatch(step); err != nil {
		return err
	}
	if missing := srlVenueMissing(); len(missing) != 0 {
		return fmt.Errorf("the 46.7 venue lacks %s", strings.Join(missing, ", "))
	}
	w.venue = true
	out, err := exec.Command("whoami", "/groups").Output()
	if err != nil {
		return fmt.Errorf("whoami /groups: %w", err)
	}
	if guarded.Administrator(string(out)) {
		return errors.New("the venue runs as an administrator; batch 46.7 needs a standard user")
	}
	if sid, elevated := guarded.Elevated(string(out)); elevated {
		return fmt.Errorf("the venue token is elevated (%s)", sid)
	}
	w.localAppData = os.Getenv("LOCALAPPDATA")
	w.pathDirs = filepath.SplitList(os.Getenv("PATH"))
	if err := guarded.CleanMachine(os.Getenv("PATH"), w.localAppData, srlExists); err != nil {
		return fmt.Errorf("the venue is not a clean machine: %v", err)
	}
	w.pin = os.Getenv("DSH_RELEASE_THUMBPRINT")
	tmp, err := w.dir("venue")
	w.homeDir = filepath.Join(tmp, ".dsh")
	return err
}

func (w *srlWorld) aSeededHome() error {
	root, err := srlRepoRoot()
	if err != nil {
		return err
	}
	w.seed = filepath.Join(root, "src", "harness", "internal", "session", "store", "sqlite", "testdata", "export.golden")
	if w.venue {
		w.seed = os.Getenv("DSH_SCENARIO_ELECTRONBUILDER2_SEED")
	}
	b, err := os.ReadFile(w.seed)
	if err != nil {
		return err
	}
	var head struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	first, _, _ := strings.Cut(string(b), "\n")
	if err := json.Unmarshal([]byte(first), &head); err != nil || head.Session.ID == "" {
		return fmt.Errorf("the seed %s has no session header: %v", w.seed, err)
	}
	w.seedID = head.Session.ID
	if srlExists(w.homeDir) {
		return fmt.Errorf("the harness home %s exists before the seed", w.homeDir)
	}
	return nil
}

// srlBuildDsh builds the real dsh (src/harness/cmd/dsh) for this machine with
// the version stamped as .goreleaser.dsh.yaml does.
func srlBuildDsh(version, out string) ([]byte, error) {
	root, err := srlRepoRoot()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-ldflags", "-X main.version="+version, "-o", out, "./cmd/dsh")
	cmd.Dir = filepath.Join(root, "src", "harness")
	if b, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("building dsh %s: %v\n%s", version, err, b)
	}
	return os.ReadFile(out)
}

func (w *srlWorld) theSignedReleases(older, newer string) error {
	for i, tag := range []string{older, newer} {
		version := strings.TrimPrefix(tag, "v")
		root, err := w.dir("build-" + version)
		if err != nil {
			return err
		}
		exe, err := srlBuildDsh(version, filepath.Join(root, "bin", "dsh.exe"))
		if err != nil {
			return err
		}
		w.unsigned = exe
		plan, err := srlDryRun(root, version, fmt.Sprintf("%040x", i+1), version+" ", exe)
		if err != nil {
			return err
		}
		c := &srlClient{}
		cand, err := srlStep(c, srlSigner{}).Run(context.Background(), plan)
		if err != nil {
			return fmt.Errorf("the release step refused %s: %w", tag, err)
		}
		if len(c.releases) != 1 || c.releases[0].Tag != tag {
			return fmt.Errorf("%s: the client recorded releases %+v", tag, c.releases)
		}
		// gh release download --pattern dsh_checksums.txt --pattern <windows_amd64 archive>
		archive := srlArchiveName(version, "windows/amd64")
		dir, err := w.dir(filepath.Join("downloads", version))
		if err != nil {
			return err
		}
		for _, name := range []string{publish.ReleaseChecksumFile, archive} {
			i := slices.IndexFunc(c.releases[0].Assets, func(a publish.Asset) bool { return a.Name == name })
			if i < 0 {
				return fmt.Errorf("%s publishes no %s", tag, name)
			}
			b, err := os.ReadFile(c.releases[0].Assets[i].Path)
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, name), b, 0o644)
			}
			if err != nil {
				return err
			}
		}
		w.releases = append(w.releases, srlRelease{Tag: tag, Dir: dir, Archive: archive,
			SignedExe: cand.SignedExe["windows/amd64"], Identity: cand.Signatures["windows/amd64"]})
		if w.releases[i].SignedExe == "" || w.releases[i].Identity != srlSignerIdentity {
			return fmt.Errorf("%s: no signed windows/amd64 dsh.exe recorded (%+v)", tag, w.releases[i])
		}
	}
	if w.releases[0].SignedExe == w.releases[1].SignedExe {
		return errors.New("both releases carry the same dsh.exe; the upgrade would prove nothing")
	}
	return nil
}

// thePublishedReleases downloads both tags' dsh_checksums.txt and Windows
// archive as the operator guide says, and builds the newer version unsigned
// from this tree for the refused release.
func (w *srlWorld) thePublishedReleases() error {
	tags := []string{os.Getenv("DSH_UPGRADE_FROM_TAG"), os.Getenv("DSH_RELEASE_TAG")}
	if strings.TrimPrefix(tags[0], "v") == strings.TrimPrefix(tags[1], "v") {
		return fmt.Errorf("DSH_UPGRADE_FROM_TAG and DSH_RELEASE_TAG both name %s; the upgrade needs two releases", tags[0])
	}
	for _, tag := range tags {
		version := strings.TrimPrefix(tag, "v")
		archive := srlArchiveName(version, "windows/amd64")
		dir, err := w.dir(filepath.Join("downloads", version))
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		out, err := exec.CommandContext(ctx, "gh", "release", "download", tag, "--repo", "smartpcr/agent-plugin", "--dir", dir,
			"--pattern", publish.ReleaseChecksumFile, "--pattern", archive).CombinedOutput()
		cancel()
		if err != nil {
			return fmt.Errorf("gh release download %s: %v\n%s", tag, err, out)
		}
		w.releases = append(w.releases, srlRelease{Tag: tag, Dir: dir, Archive: archive})
	}
	root, err := w.dir("build-unsigned")
	if err != nil {
		return err
	}
	w.unsigned, err = srlBuildDsh(strings.TrimPrefix(tags[1], "v"), filepath.Join(root, "dsh.exe"))
	return err
}

// tampered is the newer release with its dsh.exe replaced by the unsigned dsh build
// and dsh_checksums.txt rewritten to match, so only the signature can refuse it.
func (w *srlWorld) tampered() (srlRelease, error) {
	src := w.releases[1]
	dir, err := w.dir(filepath.Join("downloads", "tampered"))
	if err != nil {
		return srlRelease{}, err
	}
	data, err := srlZip("LICENSE", "MIT\n", "dsh.exe", string(w.unsigned))
	if err != nil {
		return srlRelease{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, src.Archive), data, 0o644); err != nil {
		return srlRelease{}, err
	}
	list, err := os.ReadFile(filepath.Join(src.Dir, publish.ReleaseChecksumFile))
	if err != nil {
		return srlRelease{}, err
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSuffix(string(list), "\n"), "\n") {
		if strings.HasSuffix(l, "  "+src.Archive) {
			l = srlSum(data) + "  " + src.Archive
		}
		out = append(out, l)
	}
	if err := os.WriteFile(filepath.Join(dir, publish.ReleaseChecksumFile), []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		return srlRelease{}, err
	}
	return srlRelease{Tag: src.Tag, Dir: dir, Archive: src.Archive}, nil
}

func (w *srlWorld) theLifecycleRuns() error {
	root, err := srlRepoRoot()
	if err != nil {
		return err
	}
	work, err := w.dir("driver")
	if err != nil {
		return err
	}
	tampered, err := w.tampered()
	if err != nil {
		return err
	}
	signed := map[string]srlSignature{}
	for _, r := range w.releases {
		if r.SignedExe == "" {
			continue // a published release: the real Get-AuthenticodeSignature reads it
		}
		signed[r.SignedExe] = srlSignature{Status: "Valid", Thumbprint: srlPin, Subject: r.Identity, Timestamped: true}
	}
	installDir := guarded.InstallDir(w.localAppData)
	if w.venue {
		// The venue's real install folder: admitted absent, so nothing else is removed.
		defer os.RemoveAll(installDir)
	}
	spec := srlLifecycleSpec{Pin: w.pin, Releases: w.releases, Tampered: tampered, Signed: signed, Venue: w.venue,
		RealAuthenticode: runtime.GOOS == "windows", InstallDir: installDir, PathDirs: w.pathDirs,
		Home: w.homeDir, Seed: w.seed, Report: filepath.Join(work, "report.json")}
	specPath := filepath.Join(work, "spec.json")
	b, _ := json.MarshalIndent(spec, "", "  ")
	if err := os.WriteFile(specPath, b, 0o644); err != nil {
		return err
	}
	driver := filepath.Join(work, "zz_e2e_lifecycle_driver_test.go")
	if err := os.WriteFile(driver, []byte(srlDriverSource), 0o644); err != nil {
		return err
	}
	pkg := filepath.Join(root, "src", "harness", "internal", "release", "lifecycle")
	overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(pkg, "zz_e2e_lifecycle_driver_test.go"): driver}})
	overlayPath := filepath.Join(work, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o644); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-overlay", overlayPath, "-count=1", "-run", "^TestE2ELifecycleDriver$", ".")
	cmd.Dir = pkg
	cmd.Env = append(os.Environ(), "DSH_E2E_LIFECYCLE_SPEC="+specPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("the lifecycle driver failed: %v\n%s", err, out)
	}
	rb, err := os.ReadFile(spec.Report)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(rb, &w.report); err != nil {
		return err
	}
	if w.report.SessionID != w.seedID {
		return fmt.Errorf("the home was seeded with session %q, want %q", w.report.SessionID, w.seedID)
	}
	return nil
}

// signaturesBy returns the step that every staged and installed dsh.exe was
// read by signer ("Get-AuthenticodeSignature" on the venue, "fixture" in the
// stand-in) as status, timestamped, under the pinned thumbprint, and that the
// installed copy is the staged one.
func (w *srlWorld) signaturesBy(signer string) func(string) error {
	return func(status string) error {
		r := w.report
		if r.SignedBy != signer {
			return fmt.Errorf("the signatures were read by %q, not %q", r.SignedBy, signer)
		}
		if len(r.Staged) != len(w.releases) || len(r.Installs) != len(w.releases) {
			return fmt.Errorf("%d staged and %d installed binaries, want %d each", len(r.Staged), len(r.Installs), len(w.releases))
		}
		for i, rel := range w.releases {
			s, in := r.Staged[i], r.Installs[i]
			if s.Signature.Status != status || !s.Signature.Timestamped || !strings.EqualFold(s.Signature.Thumbprint, w.pin) || s.Signature.Subject == "" {
				return fmt.Errorf("%s staged dsh.exe %s: %+v; want %s, timestamped, thumbprint %s", rel.Tag, s.ExeSHA256, s.Signature, status, w.pin)
			}
			if rel.SignedExe != "" && (s.ExeSHA256 != rel.SignedExe || s.Signature.Subject != rel.Identity) {
				return fmt.Errorf("%s staged dsh.exe %s by %q; the release step signed %s by %q", rel.Tag, s.ExeSHA256, s.Signature.Subject, rel.SignedExe, rel.Identity)
			}
			if in.Signature != s.Signature || in.CheckErr != "" || in.ExeSHA256 != s.ExeSHA256 {
				return fmt.Errorf("%s %s copy %s: %+v %s; staged %s %+v", in.Step, rel.Tag, in.ExeSHA256, in.Signature, in.CheckErr, s.ExeSHA256, s.Signature)
			}
		}
		if r.Staged[0].ExeSHA256 == r.Staged[1].ExeSHA256 {
			return errors.New("both releases carry the same dsh.exe; the upgrade would prove nothing")
		}
		return nil
	}
}

func (w *srlWorld) exactlyOneOnPath() error {
	want := filepath.Join(guarded.InstallDir(w.localAppData), "dsh.exe")
	for _, in := range w.report.Installs {
		if len(in.OnPath) != 1 || in.OnPath[0] != want {
			return fmt.Errorf("%s: dsh.exe on PATH %v, want exactly %s", in.Step, in.OnPath, want)
		}
	}
	return nil
}

func (w *srlWorld) goneAfterUninstall() error {
	r := w.report
	if len(r.UninstallOnPath) != 0 || r.ExeLeft || r.DirLeft || srlExists(guarded.InstallDir(w.localAppData)) {
		return fmt.Errorf("after uninstall dsh.exe on PATH %v, binary left %v, folder left %v", r.UninstallOnPath, r.ExeLeft, r.DirLeft)
	}
	if err := guarded.CleanMachine(strings.Join(w.pathDirs, string(os.PathListSeparator)), w.localAppData, srlExists); err != nil {
		return fmt.Errorf("the machine is not clean after uninstall: %v", err)
	}
	return nil
}

// installedRuns: each installed dsh.exe prints its own release's version and
// lists the seeded session with an export identical to the seed's; the older
// copy's host is not running before the upgrade replaces it; the upgraded copy
// passes dsh store check.
func (w *srlWorld) installedRuns() error {
	r := w.report
	for i, in := range r.Installs {
		v := strings.TrimPrefix(w.releases[i].Tag, "v")
		if in.Version.Code != 0 || !strings.Contains(in.Version.Stdout, "dsh "+v+" ") {
			return fmt.Errorf("%s: dsh version exited %d without %s: %s%s", in.Step, in.Version.Code, v, in.Version.Stdout, in.Version.Stderr)
		}
		if in.List.Code != 0 || !strings.Contains(in.List.Stdout, r.SessionID) {
			return fmt.Errorf("%s: dsh session list exited %d without %s: %s%s", in.Step, in.List.Code, r.SessionID, in.List.Stdout, in.List.Stderr)
		}
		if !in.ExportEqual {
			return fmt.Errorf("%s: the installed dsh.exe exports the seeded session differently from the seed", in.Step)
		}
	}
	if s := r.StatusBeforeUpgrade; s.Code == 0 || !strings.Contains(s.Stderr, "host/not-running") {
		return fmt.Errorf("dsh status before the upgrade exited %d: %s%s", s.Code, s.Stdout, s.Stderr)
	}
	if r.StoreCheck.Code != 0 {
		return fmt.Errorf("dsh store check exited %d: %s%s", r.StoreCheck.Code, r.StoreCheck.Stdout, r.StoreCheck.Stderr)
	}
	return nil
}

// homeUnchanged: the listing taken right after the seed equals the one after
// uninstall file for file and byte for byte, the session database included, and
// so does the listing after the upgrade.
func (w *srlWorld) homeUnchanged() error {
	r := w.report
	if r.Before[srlDBName] == "" {
		return fmt.Errorf("the seeded home has no session database %s: %v", srlDBName, r.Before)
	}
	if r.After[srlDBName] != r.Before[srlDBName] {
		return fmt.Errorf("the session database %s changed: sha256 %s after the seed, %s after uninstall", srlDBName, r.Before[srlDBName], r.After[srlDBName])
	}
	if r.SinceSeedErr != "" || r.KeepsErr != "" {
		return fmt.Errorf("the harness home changed between the seed and uninstall: %s %s", r.SinceSeedErr, r.KeepsErr)
	}
	if r.UnchangedErr != "" {
		return fmt.Errorf("the uninstall touched the harness home: %s", r.UnchangedErr)
	}
	if r.AfterExport != r.SeedExport {
		return fmt.Errorf("the seeded session's export changed after uninstall:\nbefore %s\nafter  %s", r.SeedExport, r.AfterExport)
	}
	return nil
}

func (w *srlWorld) seededSessionKept() error {
	r := w.report
	if r.SessionID != w.seedID {
		return fmt.Errorf("dsh session import seeded %q, want %q", r.SessionID, w.seedID)
	}
	for _, in := range r.Installs {
		if in.KeepsEvents != "" {
			return fmt.Errorf("%s: %s", in.Step, in.KeepsEvents)
		}
	}
	if r.AfterList.Code != 0 || !strings.Contains(r.AfterList.Stdout, r.SessionID) || r.AfterKeepsEvents != "" {
		return fmt.Errorf("after uninstall: dsh session list exited %d (%s): %s", r.AfterList.Code, r.AfterList.Stdout, r.AfterKeepsEvents)
	}
	return nil
}

func (w *srlWorld) tamperedRefused() error {
	r := w.report
	if r.TamperedErr == "" || !strings.Contains(r.TamperedErr, `"NotSigned"`) {
		return fmt.Errorf("the unsigned release was not refused by its signature: %q", r.TamperedErr)
	}
	if r.TamperedReal != (runtime.GOOS == "windows") {
		return fmt.Errorf("the real Get-AuthenticodeSignature read the unsigned dsh.exe: %v, want %v on %s", r.TamperedReal, runtime.GOOS == "windows", runtime.GOOS)
	}
	if r.TamperedLeft {
		return errors.New("the refused dsh.exe was left to run")
	}
	return nil
}
func InitializeScenario_signed_release_and_known_limits_signed_release_pipeline_and_operator_lifecycle(ctx *godog.ScenarioContext) {
	w := &srlWorld{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if w.venue && err == nil && w.report.SignedBy != "" {
			// The venue workflows require this line; it carries the evidence.
			b, _ := json.Marshal(struct{ Staged, Before, After any }{w.report.Staged, w.report.Before, w.report.After})
			fmt.Printf("evidence: DH-E-ELECTRONBUILDER-2 passed on the guarded venue (%s -> %s): %s\n", w.releases[0].Tag, w.releases[1].Tag, b)
		}
		if w.tmp != "" {
			_ = os.RemoveAll(w.tmp)
		}
		return c, err
	})

	ctx.Step(`^a dry-run release build of version "([^"]*)" at commit "([^"]*)"$`, w.aDryRunReleaseBuild)
	ctx.Step(`^the publish step runs with the fixture signer and a recording release client$`, w.thePublishStepRuns)
	ctx.Step(`^the release manifest equals the committed golden "([^"]*)"$`, w.manifestEqualsGolden)
	ctx.Step(`^the manifest lists each public binary per platform and architecture with its SHA-256$`, w.manifestListsBinaries)
	ctx.Step(`^the manifest lists the three module tags on the one release commit, as the client created them$`, w.manifestListsModuleTags)
	ctx.Step(`^the manifest lists the licence notices, the vulnerability-check result and each wheel beside its acceptance wheel$`, w.manifestListsNoticesVulnWheels)
	ctx.Step(`^the release has no macOS asset$`, w.noMacOSAsset)

	ctx.Step(`^a release step whose injected signer (returns an error|leaves dsh\.exe unsigned)$`, w.aSignerThat)
	ctx.Step(`^the publish step evaluates$`, w.thePublishStepEvaluates)
	ctx.Step(`^the publish step returns non-zero naming the unsigned Windows build$`, w.returnsNonZeroNamingUnsigned)
	ctx.Step(`^the injected release client records no create call$`, w.clientRecordsNoCreate)

	ctx.Step(`^the DH-S-39 closure commit "([^"]*)" whose only 39\.20 run is at that commit$`, w.theClosureCommit)
	ctx.Step(`^an injected commit list after it in which commit "([^"]*)" touches "([^"]*)"$`, w.aCommitListTouching)
	ctx.Step(`^an injected commit list after it in which commit "([^"]*)" touches only the Windows signing config:$`, w.aCommitListTouchingOnly)
	ctx.Step(`^the provenance check runs$`, w.theProvenanceCheckRuns)
	ctx.Step(`^it fails naming step "([^"]*)", commit "([^"]*)" and "([^"]*)"$`, w.itFailsNaming)
	ctx.Step(`^a publish step gated by that check returns non-zero and its release client records no create call$`, w.gatedPublishRefused)
	ctx.Step(`^it passes$`, w.itPasses)

	ctx.Step(`^the committed S39 and S46 evidence records$`, w.theCommittedRecords)
	ctx.Step(`^the provenance check reads them$`, w.theProvenanceCheckReadsThem)
	ctx.Step(`^every release wheel the committed DH-S-46 record lists has a SHA-256 beside the acceptance-wheel SHA-256 DH-S-39 records for the same platform$`, w.committedPairsAgree)
	ctx.Step(`^every wheel platform without that pair in the committed records is a blocker the check names$`, w.committedGapsAreBlockers)
	ctx.Step(`^while a committed blocker remains the acceptance draft is kept and the release client records no deletion$`, w.committedDraftKept)
	ctx.Step(`^copies of them whose wheel tables (are as committed|already hold rows from an earlier 39\.20 run and release)$`, w.theCopies)
	ctx.Step(`^the fixture 39\.20 acceptance wheels replace the acceptance wheel rows of the DH-S-39 copy and the release job records its wheels into the DH-S-46 copy$`, w.wheelsAreRecorded)
	ctx.Step(`^the DH-S-46 "([^"]*)" section equals the committed golden "([^"]*)"$`, func(section, golden string) error {
		return w.sectionEqualsGolden("## "+section, golden)
	})
	ctx.Step(`^every recorded release wheel has a SHA-256 listed beside the acceptance-wheel SHA-256 for the same platform$`, w.everyReleaseWheelBesideAcceptance)
	ctx.Step(`^the rest of the committed DH-S-46 record is unchanged$`, w.restOfRecordUnchanged)

	ctx.Step(`^the guarded venue that batch "([^"]*)" admits: a fresh Windows VM, a standard user and the signing identity's pinned thumbprint$`, w.theGuardedVenue)
	ctx.Step(`^a scratch Windows machine that guarded batch "([^"]*)" admits as a standard user$`, w.aScratchMachine)
	ctx.Step(`^a harness home seeded with one session$`, w.aSeededHome)
	ctx.Step(`^the published signed releases DSH_UPGRADE_FROM_TAG and DSH_RELEASE_TAG$`, w.thePublishedReleases)
	ctx.Step(`^the releases "([^"]*)" and "([^"]*)" built from this tree and signed by the release step with the fixture signing identity$`, w.theSignedReleases)
	ctx.Step(`^DH-E-ELECTRONBUILDER-2 installs, upgrades and uninstalls as the standard user$`, w.theLifecycleRuns)
	ctx.Step(`^Get-AuthenticodeSignature reports "([^"]*)" for every staged and installed dsh\.exe under the pinned thumbprint$`, w.signaturesBy("Get-AuthenticodeSignature"))
	ctx.Step(`^the fixture signing identity, not Get-AuthenticodeSignature, reports "([^"]*)" for every staged and installed dsh\.exe under its pinned thumbprint$`, w.signaturesBy("fixture"))
	ctx.Step(`^exactly one dsh\.exe is on PATH after install and after upgrade$`, w.exactlyOneOnPath)
	ctx.Step(`^the installed dsh\.exe prints its release's version, lists the seeded session and passes dsh store check$`, w.installedRuns)
	ctx.Step(`^dsh\.exe is gone after uninstall$`, w.goneAfterUninstall)
	ctx.Step(`^the before-and-after listing shows the harness home and its session database unchanged$`, w.homeUnchanged)
	ctx.Step(`^the seeded session keeps every seeded event after install, upgrade and uninstall$`, w.seededSessionKept)
	ctx.Step(`^a release whose dsh\.exe is unsigned is refused before it runs and leaves no binary$`, w.tamperedRefused)
}

func TestE2E_signed_release_and_known_limits_signed_release_pipeline_and_operator_lifecycle(t *testing.T) {
	// Off the venue the @setup-lab-clean-vm scenario is not selected, so it is
	// never reported as passed with its steps skipped. The venue pipelines fail
	// on this line and require the scenario's evidence line.
	tags := "~" + srlLabTag
	if missing := srlVenueMissing(); len(missing) == 0 {
		tags = ""
	} else {
		msg := "DH-E-ELECTRONBUILDER-2 skipped: " + srlLabTag + " runs only on the guarded 46.7 venue (service:clean-vm, service:signing-identity); missing " + strings.Join(missing, ", ")
		t.Log(msg)
		fmt.Println(msg)
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_signed_release_and_known_limits_signed_release_pipeline_and_operator_lifecycle,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"signed_release_and_known_limits_signed_release_pipeline_and_operator_lifecycle.feature"},
			TestingT: t,
			Tags:     tags,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
