//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// harness:DSH-M5 Stage 3.7 (C243, D-M5-6, P-15): the signed update manifest publisher.
// The publish package is driven in-process over the committed fixed candidate
// (publish/testdata/candidate) with a fake signer, release host and wheel builder; the
// release-kind gate of "harness-gate publish" is driven through the real binary, built
// once without dsh_testupdatekey as release.yml builds it.

const (
	sumpModule    = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	sumpVersion   = "1.2.3"
	sumpChannel   = "stable"
	sumpSignMark  = "\x00SUMP-AUTHENTICODE-FIXTURE"
	sumpSignIdent = "CN=SUMP Fixture Code Signing"
)

var (
	sumpCommit      = strings.Repeat("c", 40)
	sumpPublishedAt = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	sumpBuildOnce sync.Once
	sumpGateBin   string
	sumpBuildInfo string
	sumpBuildErr  error
)

// sumpModuleRoot is the tools/harness-gate module directory above the working directory.
func sumpModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(b), "module "+sumpModule+"\n") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod of " + sumpModule + " above the working directory")
		}
		dir = parent
	}
}

// sumpTestdata is a path under the publish package's committed testdata.
func sumpTestdata(parts ...string) (string, error) {
	root, err := sumpModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(append([]string{root, "publish", "testdata"}, parts...)...), nil
}

func sumpReadText(parts ...string) (string, error) {
	p, err := sumpTestdata(parts...)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	return strings.ReplaceAll(string(b), "\r\n", "\n"), err
}

// sumpEnviron is the environment with no update key, no signing certificate and no
// repository, so each run sets exactly what its scenario configures.
func sumpEnviron(extra ...string) []string {
	drop := []string{publish.UpdateKeyEnv, "DSH_SIGN_THUMBPRINT", "DSH_SIGN_TIMESTAMP_URL", "DSH_SIGNTOOL", "GITHUB_REPOSITORY", "GOWORK", "GOFLAGS"}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(k, d) })
	})
	return append(env, extra...)
}

// sumpBuildGate builds harness-gate once with no build tag (the default build that
// release.yml runs), and records its embedded build settings.
func sumpBuildGate() (string, string, error) {
	sumpBuildOnce.Do(func() {
		root, err := sumpModuleRoot()
		if err != nil {
			sumpBuildErr = err
			return
		}
		dir, err := os.MkdirTemp("", "harness-gate-sump-e2e-")
		if err != nil {
			sumpBuildErr = err
			return
		}
		name := "harness-gate"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		sumpGateBin = filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-tags=", "-o", sumpGateBin, ".")
		cmd.Dir = root
		cmd.Env = sumpEnviron("GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			sumpBuildErr = fmt.Errorf("build harness-gate: %v\n%s", err, out)
			return
		}
		info, err := exec.Command("go", "version", "-m", sumpGateBin).CombinedOutput()
		if err != nil {
			sumpBuildErr = fmt.Errorf("go version -m %s: %v\n%s", sumpGateBin, err, info)
			return
		}
		sumpBuildInfo = string(info)
	})
	return sumpGateBin, sumpBuildInfo, sumpBuildErr
}

type sumpRun struct {
	out  string
	code int
}

func sumpExec(env []string, args ...string) (sumpRun, error) {
	bin, _, err := sumpBuildGate()
	if err != nil {
		return sumpRun{}, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return sumpRun{}, fmt.Errorf("run harness-gate %v: %w", args, err)
		}
		code = exit.ExitCode()
	}
	return sumpRun{out: strings.ReplaceAll(out.String(), "\r\n", "\n"), code: code}, nil
}

// sumpPublishArgs are the publish flags of a release into out over the committed candidate.
func sumpPublishArgs(out string, extra ...string) ([]string, error) {
	dist, err := sumpTestdata("candidate")
	if err != nil {
		return nil, err
	}
	return append([]string{"publish", "--root", filepath.Dir(out), "--version", sumpVersion, "--commit", sumpCommit, "--dist", dist, "--out", out, "--repo", "o/r"}, extra...), nil
}

// sumpUpdateFiles lists the four update-metadata files anywhere under dir.
func sumpUpdateFiles(dir string) []string {
	var found []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && slices.Contains(publish.UpdateMetadataFiles, d.Name()) {
			found = append(found, p)
		}
		return nil
	})
	return found
}

// sumpSigner appends a mark to the executable; Verify accepts only a marked file.
type sumpSigner struct{}

func (sumpSigner) Sign(_ context.Context, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, sumpSignMark...), 0o644)
}

func (sumpSigner) Verify(_ context.Context, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !bytes.HasSuffix(b, []byte(sumpSignMark)) {
		return "", errors.New("no Authenticode signature")
	}
	return sumpSignIdent, nil
}

// sumpClient is a release host on which no release and no tag exist yet; it records
// every tag and release created.
type sumpClient struct {
	tags     []string
	releases []publish.Release
}

func (c *sumpClient) ReleaseExists(context.Context, string) (bool, error) { return false, nil }
func (c *sumpClient) TagCommit(context.Context, string) (string, bool, error) {
	return "", false, nil
}
func (c *sumpClient) CreateTag(_ context.Context, tag, _ string) error {
	c.tags = append(c.tags, tag)
	return nil
}
func (c *sumpClient) CreateRelease(_ context.Context, r publish.Release) error {
	c.releases = append(c.releases, r)
	return nil
}
func (c *sumpClient) PublishedManifest(context.Context, string) (string, error) {
	return "", errors.New("no release is published")
}
func (c *sumpClient) DeleteDraftRelease(context.Context, string) error {
	return errors.New("no draft release exists")
}

// sumpWheelTags are the wheel platform tags of each binary directory.
var sumpWheelTags = map[string]string{
	"linux_amd64":   "manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64",
	"linux_arm64":   "manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64",
	"windows_amd64": "win_amd64",
	"windows_arm64": "win_arm64",
}

// sumpWheels stands in for the step-37.5 wheel tool: one zip per binary directory
// carrying that binary, plus the pure wheel.
func sumpWheels(_ context.Context, version, binDir, outDir string) ([]string, error) {
	var out []string
	write := func(tag, entry string, data []byte) error {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.CreateHeader(&zip.FileHeader{Name: entry, Method: zip.Store, Modified: sumpPublishedAt})
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		if err := zw.Close(); err != nil {
			return err
		}
		p := filepath.Join(outDir, "dsh_sdk-"+version+"-py3-none-"+tag+".whl")
		out = append(out, p)
		return os.WriteFile(p, buf.Bytes(), 0o644)
	}
	for _, target := range slices.Sorted(maps.Keys(sumpWheelTags)) {

		exe := "dsh"
		if strings.HasPrefix(target, "windows") {
			exe = "dsh.exe"
		}
		b, err := os.ReadFile(filepath.Join(binDir, target, exe))
		if err != nil {
			return nil, err
		}
		if err := write(sumpWheelTags[target], publish.WheelBinaryDir+exe, b); err != nil {
			return nil, err
		}
	}
	return out, write("any", "dsh_sdk/__init__.py", nil)
}

// sumpAcceptance are 39.20 acceptance wheels for every wheel platform.
func sumpAcceptance() []publish.WheelRecord {
	var out []publish.WheelRecord
	for i, p := range append(slices.Clone(publish.PublicTargets), "any") {
		tag := "any"
		if p != "any" {
			tag = sumpWheelTags[strings.Replace(p, "/", "_", 1)]
		}
		out = append(out, publish.WheelRecord{Platform: p, Name: "dsh_sdk-" + sumpVersion + "rc1-py3-none-" + tag + ".whl", SHA256: strings.Repeat(fmt.Sprintf("%x", i+10), 64)})
	}
	return out
}

// sumpWorld is the state of one scenario of the Stage 3.7 suite.
type sumpWorld struct {
	tmp        string
	savedKey   *string
	kind       publish.ReleaseKind
	key        ed25519.PrivateKey
	pub        ed25519.PublicKey
	candidate  *publish.Candidate
	updateDir  string
	assets     []publish.Asset
	client     *sumpClient
	calls      int
	out        string
	evidence   string
	stepErr    error
	checkout   string
	head       string
	fakeCalls  [][]string
	checkErrs  map[bool]error
	gateRun    sumpRun
	releaseDir string
	keyText    string
}

func (w *sumpWorld) mkdir(name string) (string, error) {
	if w.tmp == "" {
		d, err := os.MkdirTemp("", "sump-e2e-")
		if err != nil {
			return "", err
		}
		w.tmp = d
	}
	d := filepath.Join(w.tmp, name)
	return d, os.MkdirAll(d, 0o755)
}

// unsetUpdateKey clears DSH_UPDATE_KEY for this scenario; After restores it.
func (w *sumpWorld) unsetUpdateKey() error {
	if w.savedKey == nil {
		v, ok := os.LookupEnv(publish.UpdateKeyEnv)
		if !ok {
			v = "\x00unset"
		}
		w.savedKey = &v
	}
	return os.Unsetenv(publish.UpdateKeyEnv)
}

func (w *sumpWorld) loadTestKey() error {
	text, err := sumpReadText("updatekey", "test.key")
	if err != nil {
		return err
	}
	key, err := publish.ParseUpdateKey(text)
	if err != nil {
		return fmt.Errorf("testdata/updatekey/test.key: %w", err)
	}
	pubText, err := sumpReadText("updatekey", "test.pub")
	if err != nil {
		return err
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pubText))
	if err != nil {
		return fmt.Errorf("testdata/updatekey/test.pub: %w", err)
	}
	if !key.Public().(ed25519.PublicKey).Equal(ed25519.PublicKey(pub)) {
		return errors.New("testdata/updatekey: test.key and test.pub are not one key pair")
	}
	if !publish.IsTestUpdateKey(key) {
		return errors.New("the committed test.key is not recognised as the test update key")
	}
	w.key, w.pub, w.keyText = key, pub, strings.TrimSpace(text)
	return nil
}

// fixedCandidate is the committed candidate as Prepare describes it: its four public
// archives with the SHA-256 its checksums.txt records.
func (w *sumpWorld) fixedCandidate() error {
	dir, err := sumpTestdata("candidate")
	if err != nil {
		return err
	}
	sums, err := sumpReadText("candidate", publish.ChecksumFile)
	if err != nil {
		return err
	}
	recorded := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(sums), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			recorded[f[1]] = f[0]
		}
	}
	c := &publish.Candidate{Tag: publish.Tag(sumpVersion), Version: sumpVersion, Commit: sumpCommit}
	for _, plat := range publish.PublicTargets {
		name := publish.CandidateArchive(sumpVersion, plat)
		if recorded[name] == "" {
			return fmt.Errorf("the committed %s records no %s", publish.ChecksumFile, name)
		}
		c.Assets = append(c.Assets, publish.Asset{Name: name, Path: filepath.Join(dir, name), Kind: publish.KindArchive, Platform: plat, SHA256: recorded[name]})
	}
	w.candidate = c
	return nil
}

// --- Scenario: Manifest rendered and verifiable ---

func (w *sumpWorld) fixedCandidateAndKeyPair() error {
	if err := w.fixedCandidate(); err != nil {
		return err
	}
	return w.loadTestKey()
}

func (w *sumpWorld) runUpdateMetadata(channel string) error {
	dir, err := w.mkdir("update")
	if err != nil {
		return err
	}
	w.updateDir = dir
	u := publish.UpdateMetadata{Kind: publish.ReleaseTestKey, Key: w.key, Channel: channel, PublishedAt: sumpPublishedAt, TestKeyBuild: true}
	w.assets, err = u.Write(context.Background(), dir, w.candidate)
	if err != nil {
		return fmt.Errorf("the update-metadata step: %w", err)
	}
	var names []string
	for _, a := range w.assets {
		names = append(names, a.Name)
	}
	if !slices.Equal(names, publish.UpdateMetadataFiles) {
		return fmt.Errorf("the step returned assets %q, want %q", names, publish.UpdateMetadataFiles)
	}
	return nil
}

func (w *sumpWorld) written(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(w.updateDir, name))
}

func (w *sumpWorld) manifestEqualsGolden() error {
	got, err := w.written(publish.UpdateManifestFile)
	if err != nil {
		return err
	}
	want, err := sumpReadText("update.json.golden")
	if err != nil {
		return err
	}
	if string(got) != want {
		return fmt.Errorf("update.json differs from testdata/update.json.golden:\n--- got ---\n%s--- want ---\n%s", got, want)
	}
	return nil
}

func (w *sumpWorld) sumsListCandidate() error {
	got, err := w.written(publish.UpdateSumsFile)
	if err != nil {
		return err
	}
	want, err := sumpReadText("candidate", publish.ChecksumFile)
	if err != nil {
		return err
	}
	if string(got) != want {
		return fmt.Errorf("SHA256SUMS lists other archives than checksums.txt:\n--- got ---\n%s--- want ---\n%s", got, want)
	}
	return nil
}

var sumpSigned = [][2]string{
	{publish.UpdateManifestFile, publish.UpdateManifestSigFile},
	{publish.UpdateSumsFile, publish.UpdateSumsSigFile},
}

func (w *sumpWorld) signaturesVerify() error {
	for _, p := range sumpSigned {
		data, err := w.written(p[0])
		if err != nil {
			return err
		}
		sig, err := w.written(p[1])
		if err != nil {
			return err
		}
		if err := publish.VerifyUpdateSignature(w.pub, data, sig); err != nil {
			return fmt.Errorf("%s under the test public key: %w", p[1], err)
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
		if err != nil || !ed25519.Verify(w.pub, data, raw) {
			return fmt.Errorf("%s is not a base64 Ed25519 signature of %s under test.pub (%v)", p[1], p[0], err)
		}
	}
	return nil
}

func (w *sumpWorld) signaturesRefuseTampering() error {
	foreign := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	for _, p := range sumpSigned {
		data, err := w.written(p[0])
		if err != nil {
			return err
		}
		sig, err := w.written(p[1])
		if err != nil {
			return err
		}
		if publish.VerifyUpdateSignature(w.pub, append(slices.Clone(data), ' '), sig) == nil {
			return fmt.Errorf("%s verifies a changed %s", p[1], p[0])
		}
		if publish.VerifyUpdateSignature(foreign, data, sig) == nil {
			return fmt.Errorf("%s verifies under a foreign public key", p[1])
		}
	}
	return nil
}

// --- The publish step and command over the committed candidate ---

func (w *sumpWorld) candidateKindNoKey(kind string) error {
	k, err := publish.ParseReleaseKind(kind)
	if err != nil {
		return err
	}
	w.kind = k
	return w.unsetUpdateKey()
}

// plan is a release plan of the committed candidate into a fresh output directory.
func (w *sumpWorld) plan(outName string) (publish.Plan, error) {
	dist, err := sumpTestdata("candidate")
	if err != nil {
		return publish.Plan{}, err
	}
	notices, err := w.mkdir("notices")
	if err != nil {
		return publish.Plan{}, err
	}
	var paths []string
	for _, n := range publish.RequiredNotices {
		p := filepath.Join(notices, n)
		if err := os.WriteFile(p, []byte("# "+n+" of the fixture release\n"), 0o644); err != nil {
			return publish.Plan{}, err
		}
		paths = append(paths, p)
	}
	if w.out, err = w.mkdir(outName); err != nil {
		return publish.Plan{}, err
	}
	return publish.Plan{
		Version: sumpVersion, Commit: sumpCommit, Dist: dist, Out: w.out, Notices: paths,
		Vuln:       publish.VulnResult{Passed: true, Summary: "govulncheck: No vulnerabilities found.", Report: "No vulnerabilities found.\n"},
		Acceptance: sumpAcceptance(),
	}, nil
}

// step is the publish step of kind with a spy on its update-metadata step, which
// delegates to the real step with the key in DSH_UPDATE_KEY, as runPublish wires it.
func (w *sumpWorld) step(key ed25519.PrivateKey, channel string) publish.Step {
	w.client = &sumpClient{}
	um := publish.UpdateMetadata{Kind: w.kind, Key: key, Channel: channel, PublishedAt: sumpPublishedAt, TestKeyBuild: publish.TestUpdateKeyBuild}
	return publish.Step{
		Signer: sumpSigner{}, Client: w.client, Wheels: sumpWheels,
		Provenance: func(context.Context) error { return nil },
		Kind:       w.kind,
		UpdateMetadata: func(ctx context.Context, dir string, c *publish.Candidate) ([]publish.Asset, error) {
			w.calls++
			return um.Write(ctx, dir, c)
		},
	}
}

func (w *sumpWorld) publishStepRuns(channel string) error {
	p, err := w.plan("out")
	if err != nil {
		return err
	}
	key, err := publish.ParseUpdateKey(os.Getenv(publish.UpdateKeyEnv))
	if err != nil {
		return err
	}
	_, w.stepErr = w.step(key, channel).Run(context.Background(), p)
	return nil
}

func (w *sumpWorld) stepFailsNaming(a, b string) error {
	if w.stepErr == nil {
		return errors.New("the publish step succeeded without an update key")
	}
	for _, s := range []string{a, b} {
		if !strings.Contains(w.stepErr.Error(), s) {
			return fmt.Errorf("the publish step failed with %q, which does not name %q", w.stepErr, s)
		}
	}
	if w.calls != 1 {
		return fmt.Errorf("the update-metadata step was called %d times, want the one invocation that failed closed", w.calls)
	}
	return nil
}

func (w *sumpWorld) noUpdateFilesUnderOut() error {
	if f := sumpUpdateFiles(w.out); len(f) != 0 {
		return fmt.Errorf("update-metadata files were written: %q", f)
	}
	return nil
}

func (w *sumpWorld) nothingCreated() error {
	if len(w.client.tags) != 0 || len(w.client.releases) != 0 {
		return fmt.Errorf("created tags %q and %d releases", w.client.tags, len(w.client.releases))
	}
	return nil
}

// releaseDir is a fresh, existing release directory under the scenario's temp dir.
func (w *sumpWorld) releaseDirFor(name string) (string, error) {
	d, err := w.mkdir(name)
	if err != nil {
		return "", err
	}
	w.releaseDir = filepath.Join(d, "release")
	return w.releaseDir, nil
}

func (w *sumpWorld) gateNoKeyExits(kind string, code int, naming string) error {
	out, err := w.releaseDirFor("gate-" + kind)
	if err != nil {
		return err
	}
	args, err := sumpPublishArgs(out, "--release-kind", kind, "--channel", sumpChannel)
	if err != nil {
		return err
	}
	r, err := sumpExec(sumpEnviron(), args...)
	if err != nil {
		return err
	}
	if r.code != code || !strings.Contains(r.out, naming) || !strings.Contains(r.out, publish.UpdateKeyEnv) {
		return fmt.Errorf("harness-gate publish --release-kind %s: exit %d, want %d naming %q and %s:\n%s", kind, r.code, code, naming, publish.UpdateKeyEnv, r.out)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		return fmt.Errorf("the refused release wrote %s (%v)", out, err)
	}
	return nil
}

// --- Scenario: Public M5 release succeeds without update metadata ---
//
// The public release runs the real "harness-gate publish" binary to exit 0. Its
// external tools are fixtures: one program (sumpFakeSource), built once and installed
// as gh (the release host, which logs every call), go (the step-37.5 wheel tool and
// govulncheck), signtool (DSH_SIGNTOOL) and powershell (the Authenticode check). The
// release checkout is a clean git repository whose DH-S-39 record admits the wheels.

const sumpFakeSource = `package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const mark = "\x00SUMP-FIXTURE-AUTHENTICODE"

var wheelTags = map[string]string{
	"linux_amd64":   "manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64",
	"linux_arm64":   "manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64",
	"windows_amd64": "win_amd64",
	"windows_arm64": "win_arm64",
	"any":           "any",
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(1)
}

func main() {
	tool := strings.TrimSuffix(strings.ToLower(filepath.Base(os.Args[0])), ".exe")
	args := os.Args[1:]
	if f, err := os.OpenFile(os.Getenv("SUMP_FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		json.NewEncoder(f).Encode(append([]string{tool}, args...))
		f.Close()
	}
	switch tool {
	case "gh":
		gh(args)
	case "go":
		goTool(args)
	case "signtool":
		signtool(args)
	case "powershell":
		powershell()
	default:
		fail("unknown fixture tool " + tool)
	}
}

func gh(args []string) {
	tag := os.Getenv("SUMP_FAKE_TAG")
	switch {
	case len(args) >= 2 && args[0] == "api" && strings.HasSuffix(args[1], "/git/ref/tags/"+tag):
		fmt.Println("commit " + os.Getenv("SUMP_FAKE_COMMIT"))
	case len(args) >= 2 && args[0] == "api" && (strings.Contains(args[1], "/git/ref/tags/") || strings.Contains(args[1], "/releases/tags/")):
		fail("gh: HTTP 404: Not Found")
	case len(args) >= 3 && args[0] == "api" && args[1] == "-X" && args[2] == "POST":
		fmt.Println("{}")
	case len(args) >= 2 && args[0] == "release" && args[1] == "view":
		fail("release not found")
	case len(args) >= 2 && args[0] == "release" && (args[1] == "create" || args[1] == "edit"):
	default:
		fail("gh: unexpected call")
	}
}

func goTool(args []string) {
	if slices.Contains(args, "govulncheck") {
		fmt.Println("No vulnerabilities found.")
		return
	}
	if !slices.ContainsFunc(args, func(a string) bool { return strings.HasSuffix(a, "/pywheel") }) {
		fail("go: unexpected call")
	}
	flag := func(name string) string {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == name {
				return args[i+1]
			}
		}
		return ""
	}
	version, target, out, bin := flag("--version"), flag("--target"), flag("--out"), flag("--binary")
	tag, ok := wheelTags[target]
	if !ok {
		fail("pywheel: unknown target " + target)
	}
	entry, data := "dsh_sdk/__init__.py", []byte{}
	if bin != "" {
		b, err := os.ReadFile(bin)
		if err != nil {
			fail(err.Error())
		}
		entry, data = "dsh_sdk/_bin/"+filepath.Base(bin), b
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: entry, Method: zip.Store, Modified: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
	if err == nil {
		_, err = w.Write(data)
	}
	if err == nil {
		err = zw.Close()
	}
	name := "dsh_sdk-" + version + "-py3-none-" + tag + ".whl"
	if err == nil {
		err = os.WriteFile(filepath.Join(out, name), buf.Bytes(), 0o644)
	}
	if err != nil {
		fail(err.Error())
	}
	sum := sha256.Sum256(buf.Bytes())
	fmt.Println(name + " " + hex.EncodeToString(sum[:]))
}

func signtool(args []string) {
	if len(args) < 2 {
		fail("signtool: unexpected call")
	}
	path := args[len(args)-1]
	b, err := os.ReadFile(path)
	if err != nil {
		fail(err.Error())
	}
	switch args[0] {
	case "sign":
		if err := os.WriteFile(path, append(b, mark...), 0o644); err != nil {
			fail(err.Error())
		}
	case "verify":
		if !bytes.HasSuffix(b, []byte(mark)) {
			fail("SignTool Error: No signature found.")
		}
	default:
		fail("signtool: unexpected call")
	}
}

func powershell() {
	b, err := os.ReadFile(os.Getenv("DSH_SIGNED_FILE"))
	if err != nil {
		fail(err.Error())
	}
	if !bytes.HasSuffix(b, []byte(mark)) {
		fmt.Println("NotSigned||")
		return
	}
	fmt.Println("Valid|CN=SUMP Fixture Code Signing|" + os.Getenv("DSH_SIGN_THUMBPRINT"))
}
`

var (
	sumpFakesOnce sync.Once
	sumpFakesDir  string
	sumpFakesRoot string
	sumpFakesErr  error
)

func sumpExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// sumpBuildFakes builds the fixture tool once and installs it as gh, go, signtool and
// powershell in one directory, which the run puts first on PATH.
func sumpBuildFakes() (string, error) {
	sumpFakesOnce.Do(func() {
		src, err := os.MkdirTemp("", "sump-fakes-")
		if err != nil {
			sumpFakesErr = err
			return
		}
		sumpFakesRoot = src
		for name, text := range map[string]string{"go.mod": "module sumpfake\n\ngo 1.22\n", "main.go": sumpFakeSource} {
			if err := os.WriteFile(filepath.Join(src, name), []byte(text), 0o644); err != nil {
				sumpFakesErr = err
				return
			}
		}
		built := filepath.Join(src, sumpExe("sumpfake"))
		cmd := exec.Command("go", "build", "-o", built, ".")
		cmd.Dir = src
		cmd.Env = sumpEnviron("GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			sumpFakesErr = fmt.Errorf("build the fixture tools: %v\n%s", err, out)
			return
		}
		b, err := os.ReadFile(built)
		if err != nil {
			sumpFakesErr = err
			return
		}
		sumpFakesDir = filepath.Join(src, "bin")
		if err := os.MkdirAll(sumpFakesDir, 0o755); err != nil {
			sumpFakesErr = err
			return
		}
		for _, tool := range []string{"gh", "go", "signtool", "powershell"} {
			if err := os.WriteFile(filepath.Join(sumpFakesDir, sumpExe(tool)), b, 0o755); err != nil {
				sumpFakesErr = err
				return
			}
		}
	})
	return sumpFakesDir, sumpFakesErr
}

// sumpWithPath puts dir first on the PATH of env.
func sumpWithPath(env []string, dir string) []string {
	path := ""
	env = slices.DeleteFunc(env, func(kv string) bool {
		k, v, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, "PATH") {
			path = v
			return true
		}
		return false
	})
	return append(env, "PATH="+dir+string(os.PathListSeparator)+path)
}

// releaseCheckout is a clean git checkout of a release commit whose DH-S-39 record
// admits the wheels and lists the acceptance wheels, and whose DH-S-46 record awaits
// the release wheels (as the impl's publishcmd_test.go builds it).
func (w *sumpWorld) releaseCheckout() error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("the release checkout needs git: %w", err)
	}
	root, err := sumpModuleRoot()
	if err != nil {
		return err
	}
	fixture, err := os.ReadFile(filepath.Join(root, "closure", "testdata", "dhs39_closure", "closed", "DH-S-39.md"))
	if err != nil {
		return err
	}
	dir, err := w.mkdir("checkout")
	if err != nil {
		return err
	}
	var gitErr error
	git := func(args ...string) string {
		if gitErr != nil {
			return ""
		}
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			gitErr = fmt.Errorf("git %q: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(path, text string) string {
		p := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil && gitErr == nil {
			gitErr = err
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil && gitErr == nil {
			gitErr = err
		}
		git("add", "--", path)
		git("commit", "-q", "-m", path)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q")
	git("config", "core.autocrlf", "false")
	closedAt := commit("LICENSE", "MIT License\n")
	commit("src/harness/THIRD_PARTY_NOTICES.md", "# Third-party notices\n")
	var wheels strings.Builder
	wheels.WriteString(publish.AcceptanceWheelsHeading + "\n\n| Platform | Wheel | SHA-256 |\n| --- | --- | --- |\n")
	for _, a := range sumpAcceptance() {
		fmt.Fprintf(&wheels, "| %s | `%s` | `%s` |\n", a.Platform, a.Name, a.SHA256)
	}
	commit(closure.RecordPath(publish.Story, publish.S46Stage), "# DH-S-46\n\n## Steps\n\n| Step | Commit |\n| --- | --- |\n| 46.4 |  |\n\n"+publish.ReleaseWheelsHeading+"\n\nNot yet published.\n")
	if gitErr != nil {
		return gitErr
	}
	head := commit(closure.RecordPath(publish.Story, acceptance.S39Stage), strings.ReplaceAll(string(fixture), "0123abcd", closedAt[:8])+"\n"+wheels.String())
	if gitErr != nil {
		return gitErr
	}
	w.checkout, w.head = dir, head
	_, err = sumpBuildFakes()
	return err
}

// gatePublicRelease runs "harness-gate publish --release-kind public" with no
// DSH_UPDATE_KEY into a release and an evidence directory the test creates.
func (w *sumpWorld) gatePublicRelease() error {
	fakes, err := sumpBuildFakes()
	if err != nil {
		return err
	}
	run, err := w.mkdir("public-run")
	if err != nil {
		return err
	}
	w.out, w.evidence = filepath.Join(run, "release"), filepath.Join(run, "evidence")
	for _, d := range []string{w.out, w.evidence} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	dist, err := sumpTestdata("candidate")
	if err != nil {
		return err
	}
	logPath := filepath.Join(run, "fake-tools.log")
	env := sumpWithPath(sumpEnviron(
		"DSH_SIGN_THUMBPRINT="+strings.Repeat("AB", 20),
		"DSH_SIGN_TIMESTAMP_URL=https://timestamp.example.com",
		"DSH_SIGNTOOL="+filepath.Join(fakes, sumpExe("signtool")),
		"SUMP_FAKE_LOG="+logPath,
		"SUMP_FAKE_TAG="+publish.Tag(sumpVersion),
		"SUMP_FAKE_COMMIT="+w.head,
	), fakes)
	w.gateRun, err = sumpExec(env, "publish", "--root", w.checkout, "--version", sumpVersion, "--commit", w.head,
		"--dist", dist, "--out", w.out, "--evidence", w.evidence, "--repo", "o/r", "--release-kind", string(w.kind))
	if err != nil {
		return err
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		return fmt.Errorf("the fixture tools logged nothing (%w):\n%s", err, w.gateRun.out)
	}
	w.fakeCalls = nil
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var call []string
		if err := json.Unmarshal([]byte(l), &call); err != nil {
			return fmt.Errorf("fixture log line %q: %w", l, err)
		}
		w.fakeCalls = append(w.fakeCalls, call)
	}
	return nil
}

func (w *sumpWorld) gateExitsReporting(code int, line string) error {
	if w.gateRun.code != code || !strings.Contains(w.gateRun.out, "harness-gate publish: "+publish.Tag(sumpVersion)+" at "+w.head) || !strings.Contains(w.gateRun.out, line) {
		return fmt.Errorf("harness-gate publish: exit %d, want %d reporting the published %s and %q:\n%s", w.gateRun.code, code, publish.Tag(sumpVersion), line, w.gateRun.out)
	}
	return nil
}

// updateStepNeverRan reads only the harness-gate run under test, which carries no spy.
// The step writes only under <out>/update, the directory Step.Release hands it, and the
// command's summary carries the candidate's update-metadata line: Step.updateMetadata
// records publish.NoUpdateMetadata only on the branch that returns before calling the
// step, while a call that succeeds records its four files "(test-key, C243)" and one that
// fails exits 1. The in-process spy on runPublish is TestPublishReleaseKind
// (publishcmd_test.go).
func (w *sumpWorld) updateStepNeverRan(line string) error {
	if line != publish.NoUpdateMetadata {
		return fmt.Errorf("the scenario expects %q, but a release that skips the step records %q", line, publish.NoUpdateMetadata)
	}
	if _, err := os.Stat(filepath.Join(w.out, "update")); !os.IsNotExist(err) {
		return fmt.Errorf("the public release made the update-metadata directory (%v)", err)
	}
	prefix := "harness-gate publish: " + publish.Tag(sumpVersion) + " at " + w.head + ", "
	summaries := 0
	for _, l := range strings.Split(w.gateRun.out, "\n") {
		if strings.HasPrefix(l, prefix) {
			summaries++
			if !strings.Contains(l, " assets, "+line+"; ") {
				return fmt.Errorf("the summary of harness-gate publish does not record %q as its update-metadata line: %q", line, l)
			}
		}
	}
	if summaries != 1 {
		return fmt.Errorf("harness-gate publish printed %d summaries, want 1:\n%s", summaries, w.gateRun.out)
	}
	rest := w.gateRun.out
	for {
		i := strings.Index(rest, "update metadata: ")
		if i < 0 {
			break
		}
		if !strings.HasPrefix(rest[i:], line) {
			return fmt.Errorf("harness-gate publish printed an update-metadata line other than %q:\n%s", line, w.gateRun.out)
		}
		rest = rest[i+len(line):]
	}
	if strings.Contains(w.gateRun.out, "("+string(publish.ReleaseTestKey)+", C243)") {
		return fmt.Errorf("harness-gate publish reports update-metadata assets:\n%s", w.gateRun.out)
	}
	return nil
}

func (w *sumpWorld) noneAttached() error {
	var create []string
	edited := false
	for _, c := range w.fakeCalls {
		if len(c) >= 3 && c[0] == "gh" && c[1] == "release" && c[2] == "create" {
			create = c
		}
		if len(c) >= 3 && c[0] == "gh" && c[1] == "release" && c[2] == "edit" && slices.Contains(c, "--draft=false") {
			edited = true
		}
	}
	i := slices.Index(create, "--notes")
	if i < 0 || i+2 >= len(create) || !edited {
		return fmt.Errorf("the release was not created and published through gh: %q", w.fakeCalls)
	}
	files := create[i+2:]
	archives := 0
	for _, f := range files {
		name := filepath.Base(f)
		if slices.Contains(publish.UpdateMetadataFiles, name) {
			return fmt.Errorf("the public release attaches %s", name)
		}
		if strings.HasPrefix(name, "dsh_"+sumpVersion+"_") {
			archives++
		}
	}
	if archives != len(publish.PublicTargets) {
		return fmt.Errorf("the release attaches %d archives, want %d: %q", archives, len(publish.PublicTargets), files)
	}
	manifest := files[len(files)-1]
	if filepath.Base(manifest) != publish.ManifestFile {
		return fmt.Errorf("the last attached asset is %s, not %s", manifest, publish.ManifestFile)
	}
	b, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	for _, n := range publish.UpdateMetadataFiles {
		if strings.Contains(string(b), n) {
			return fmt.Errorf("the attached-asset manifest lists %s:\n%s", n, b)
		}
	}
	if strings.Contains(string(b), "update metadata (C243") {
		return fmt.Errorf("the attached-asset manifest has an update-metadata section:\n%s", b)
	}
	return nil
}

func (w *sumpWorld) evidenceContains(want string) error {
	b, err := os.ReadFile(filepath.Join(w.evidence, publish.ReleaseEvidenceFile))
	if err != nil {
		return fmt.Errorf("the release evidence file: %w", err)
	}
	ev := strings.ReplaceAll(string(b), "\r\n", "\n")
	if !strings.Contains(ev, "\n"+want+"\n") {
		return fmt.Errorf("the release evidence does not contain %q:\n%s", want, ev)
	}
	for _, n := range publish.UpdateMetadataFiles {
		if strings.Contains(ev, " "+n+" sha256:") {
			return fmt.Errorf("the release evidence lists %s as attached:\n%s", n, ev)
		}
	}
	return nil
}

// --- Scenario: Test key refused for a public release ---

func (w *sumpWorld) testKeyPublicRelease(kind string) error {
	k, err := publish.ParseReleaseKind(kind)
	if err != nil {
		return err
	}
	w.kind = k
	if err := w.fixedCandidate(); err != nil {
		return err
	}
	return w.loadTestKey()
}

func (w *sumpWorld) checkReleaseKind() error {
	w.checkErrs = map[bool]error{}
	for _, tagged := range []bool{publish.TestUpdateKeyBuild, true, false} {
		w.checkErrs[tagged] = publish.CheckReleaseKind(w.kind, w.key, tagged)
	}
	return nil
}

func (w *sumpWorld) refusedWith(code string) error {
	for tagged, err := range w.checkErrs {
		if err == nil || !strings.HasPrefix(err.Error(), code+":") {
			return fmt.Errorf("release kind %s with the test key (dsh_testupdatekey %t): err %v, want %s", w.kind, tagged, err, code)
		}
	}
	return nil
}

func (w *sumpWorld) writeRefusesPublic(kind, code string) error {
	dir, err := w.mkdir("public-update")
	if err != nil {
		return err
	}
	u := publish.UpdateMetadata{Kind: publish.ReleaseKind(kind), Key: w.key, Channel: sumpChannel, PublishedAt: sumpPublishedAt, TestKeyBuild: true}
	if _, err := u.Write(context.Background(), dir, w.candidate); err == nil || !strings.Contains(err.Error(), code) {
		return fmt.Errorf("the update-metadata step on a %s release: err %v, want %s", kind, err, code)
	}
	if f := sumpUpdateFiles(dir); len(f) != 0 {
		return fmt.Errorf("the refused step wrote %q", f)
	}
	return nil
}

func (w *sumpWorld) gateTestKeyExits(kind, code string) error {
	out, err := w.releaseDirFor("gate-key-" + kind)
	if err != nil {
		return err
	}
	args, err := sumpPublishArgs(out, "--release-kind", kind)
	if err != nil {
		return err
	}
	r, err := sumpExec(sumpEnviron(publish.UpdateKeyEnv+"="+w.keyText), args...)
	if err != nil {
		return err
	}
	if r.code != 1 || !strings.Contains(r.out, code) {
		return fmt.Errorf("harness-gate publish --release-kind %s with the test key: exit %d, want 1 naming %s:\n%s", kind, r.code, code, r.out)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		return fmt.Errorf("the refused release wrote %s (%v)", out, err)
	}
	return nil
}

// --- Scenario: Untagged build refuses the test key (P-15) ---

func (w *sumpWorld) untaggedGate() error {
	if publish.TestUpdateKeyBuild {
		return errors.New("this e2e binary was built with dsh_testupdatekey; the scenario needs the default build")
	}
	_, info, err := sumpBuildGate()
	if err != nil {
		return err
	}
	if strings.Contains(info, "dsh_testupdatekey") {
		return fmt.Errorf("the harness-gate under test carries dsh_testupdatekey:\n%s", info)
	}
	return nil
}

func (w *sumpWorld) testKeyReleaseWithKey(kind string) error {
	k, err := publish.ParseReleaseKind(kind)
	if err != nil {
		return err
	}
	w.kind = k
	return w.loadTestKey()
}

func (w *sumpWorld) gatePublishRuns() error {
	parent, err := w.mkdir("untagged")
	if err != nil {
		return err
	}
	w.releaseDir = filepath.Join(parent, "release")
	if err := os.MkdirAll(w.releaseDir, 0o755); err != nil {
		return err
	}
	args, err := sumpPublishArgs(w.releaseDir, "--release-kind", string(w.kind), "--channel", sumpChannel)
	if err != nil {
		return err
	}
	// With a signing certificate configured, only the release-kind gate stands between
	// this run and the release step.
	w.gateRun, err = sumpExec(sumpEnviron(
		publish.UpdateKeyEnv+"="+w.keyText,
		"DSH_SIGN_THUMBPRINT="+strings.Repeat("0", 40),
		"DSH_SIGN_TIMESTAMP_URL=https://timestamp.example.com",
	), args...)
	return err
}

func (w *sumpWorld) gateExitsNaming(code string) error {
	if w.gateRun.code == 0 || !strings.Contains(w.gateRun.out, code) {
		return fmt.Errorf("harness-gate publish: exit %d, want non-zero naming %s:\n%s", w.gateRun.code, code, w.gateRun.out)
	}
	return nil
}

func (w *sumpWorld) noUpdateFilesInRelease() error {
	for _, n := range publish.UpdateMetadataFiles {
		if _, err := os.Stat(filepath.Join(w.releaseDir, n)); !os.IsNotExist(err) {
			return fmt.Errorf("%s exists in the release directory (%v)", n, err)
		}
	}
	if f := sumpUpdateFiles(w.releaseDir); len(f) != 0 {
		return fmt.Errorf("update-metadata files were written under the release directory: %q", f)
	}
	return nil
}

func InitializeScenario_senders_uploads_importer_and_updater_signed_update_manifest_publisher(ctx *godog.ScenarioContext) {
	w := &sumpWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = sumpWorld{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if w.savedKey != nil {
			if *w.savedKey == "\x00unset" {
				os.Unsetenv(publish.UpdateKeyEnv)
			} else {
				os.Setenv(publish.UpdateKeyEnv, *w.savedKey)
			}
		}
		if w.tmp != "" {
			os.RemoveAll(w.tmp)
		}
		return c, err
	})

	ctx.Step(`^the committed fixed candidate and the committed test key pair$`, w.fixedCandidateAndKeyPair)
	ctx.Step(`^the publisher runs the update-metadata step for channel "([^"]*)" into a temp directory$`, w.runUpdateMetadata)
	ctx.Step(`^update\.json equals testdata/update\.json\.golden$`, w.manifestEqualsGolden)
	ctx.Step(`^SHA256SUMS lists exactly the archives of the candidate's checksums\.txt$`, w.sumsListCandidate)
	ctx.Step(`^update\.json\.sig and SHA256SUMS\.sig both verify under the test public key$`, w.signaturesVerify)
	ctx.Step(`^neither signature verifies a changed file or under a foreign public key$`, w.signaturesRefuseTampering)

	ctx.Step(`^a candidate, release kind "([^"]*)" and no update key configured$`, w.candidateKindNoKey)
	ctx.Step(`^the publish step runs for channel "([^"]*)" into a temp output directory$`, w.publishStepRuns)
	ctx.Step(`^the publish step fails naming "([^"]*)" and "([^"]*)"$`, w.stepFailsNaming)
	ctx.Step(`^none of the four update-metadata files is written under the output directory$`, w.noUpdateFilesUnderOut)
	ctx.Step(`^no tag and no release was created$`, w.nothingCreated)
	ctx.Step(`^harness-gate publish with release kind "([^"]*)" and no key exits (\d+) naming "([^"]*)" and writes no release directory$`, w.gateNoKeyExits)

	ctx.Step(`^a clean release checkout whose DH-S-39 record admits the wheels, with fixture gh, go, signtool and powershell tools$`, w.releaseCheckout)
	ctx.Step(`^harness-gate publish runs the release into a temp release directory and a temp evidence directory$`, w.gatePublicRelease)
	ctx.Step(`^harness-gate publish exits (\d+) and reports "([^"]*)"$`, w.gateExitsReporting)
	ctx.Step(`^that run never ran the update-metadata step: it made no update directory and every update-metadata line it printed is "([^"]*)"$`, w.updateStepNeverRan)
	ctx.Step(`^none of the four update-metadata files is written under the release directory$`, w.noUpdateFilesUnderOut)
	ctx.Step(`^none of the four update-metadata files is attached to the release or listed in its attached-asset manifest$`, w.noneAttached)
	ctx.Step(`^the release evidence file contains "([^"]*)"$`, w.evidenceContains)

	ctx.Step(`^the committed test update key and a release marked "([^"]*)"$`, w.testKeyPublicRelease)
	ctx.Step(`^the publisher checks the release kind$`, w.checkReleaseKind)
	ctx.Step(`^it refuses with "([^"]*)" whether or not harness-gate carries dsh_testupdatekey$`, w.refusedWith)
	ctx.Step(`^the update-metadata step refuses a "([^"]*)" release with "([^"]*)" and writes none of the four files$`, w.writeRefusesPublic)
	ctx.Step(`^harness-gate publish with the test key and release kind "([^"]*)" exits 1 naming "([^"]*)"$`, w.gateTestKeyExits)

	ctx.Step(`^harness-gate built without the dsh_testupdatekey tag, as release\.yml builds it$`, w.untaggedGate)
	ctx.Step(`^release kind "([^"]*)" and DSH_UPDATE_KEY set to the committed testdata/updatekey/test\.key$`, w.testKeyReleaseWithKey)
	ctx.Step(`^harness-gate publish runs into a temp release directory$`, w.gatePublishRuns)
	ctx.Step(`^it exits non-zero naming "([^"]*)"$`, w.gateExitsNaming)
	ctx.Step(`^none of update\.json, update\.json\.sig, SHA256SUMS, SHA256SUMS\.sig exists in the release directory$`, w.noUpdateFilesInRelease)
}

func TestE2E_senders_uploads_importer_and_updater_signed_update_manifest_publisher(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_signed_update_manifest_publisher,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"senders_uploads_importer_and_updater_signed_update_manifest_publisher.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	// Remove the built harness-gate and fixture-tool directories whatever the result;
	// t.Fatal below would otherwise skip any cleanup placed after it.
	t.Cleanup(func() {
		if sumpGateBin != "" {
			os.RemoveAll(filepath.Dir(sumpGateBin))
		}
		if sumpFakesRoot != "" {
			os.RemoveAll(sumpFakesRoot)
		}
	})
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
