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
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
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
	sumpFeature   = "senders_uploads_importer_and_updater_signed_update_manifest_publisher.feature"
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

	// P-16
	repo     string
	prHead   string
	row      string
	pr       sumpPR
	verdict  sumpReview
	reviewed string
	worktree string
	passed   map[string]bool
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
// fails exits 1. The direct zero-call spy assertion is publishStepSpyNeverCalled.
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

// publishStepSpyNeverCalled runs in-process the publish.Step that runPublish builds for
// the scenario's release kind with no DSH_UPDATE_KEY, its UpdateMetadata (the seam
// runPublish fills from publishUpdateMetadata) a counting spy around the real step, and
// asserts the spy recorded zero calls while the release was still published.
func (w *sumpWorld) publishStepSpyNeverCalled(kind string) error {
	k, err := publish.ParseReleaseKind(kind)
	if err != nil {
		return err
	}
	if k != w.kind {
		return fmt.Errorf("the scenario's release kind is %q, not %q", w.kind, k)
	}
	key, err := publish.ParseUpdateKey(os.Getenv(publish.UpdateKeyEnv))
	if err != nil {
		return err
	}
	if key != nil {
		return fmt.Errorf("%s is set; the scenario configures no update key", publish.UpdateKeyEnv)
	}
	out, client := w.out, w.client
	defer func() { w.out, w.client = out, client }()
	p, err := w.plan("public-in-process")
	if err != nil {
		return err
	}
	w.calls = 0
	c, err := w.step(key, "stable").Run(context.Background(), p)
	if err != nil {
		return fmt.Errorf("the in-process %s release failed: %w", k, err)
	}
	if w.calls != 0 {
		return fmt.Errorf("the update-metadata spy recorded %d calls for a %s release, want 0", w.calls, k)
	}
	if len(w.client.releases) != 1 {
		return fmt.Errorf("the in-process %s release created %d releases, want 1", k, len(w.client.releases))
	}
	for _, a := range w.client.releases[0].Assets {
		if slices.Contains(publish.UpdateMetadataFiles, a.Name) {
			return fmt.Errorf("the in-process %s release attaches %s", k, a.Name)
		}
	}
	if f := sumpUpdateFiles(w.out); len(f) != 0 {
		return fmt.Errorf("the in-process %s release wrote update-metadata files: %q", k, f)
	}
	if c.UpdateMetadata != publish.NoUpdateMetadata {
		return fmt.Errorf("the in-process %s release records %q, want %q", k, c.UpdateMetadata, publish.NoUpdateMetadata)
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

// ---------------------------------------------------------------------------
// Scenario: Review-crew outcome recorded against the merged files (P-16, P-131).

const (
	sumpEvidenceRel = "docs/stories/harness-DSH-M5/evidence/DH-S-50.md"
	sumpReviewRel   = "docs/stories/harness-DSH-M5/reviews/P-16.md"
	sumpRowHeading  = "### P-16 review outcome (P-131 (4))"
	sumpReviewTest  = "tools/harness-gate/publish/updatekey_review_test.go"
	sumpT0          = "bfca331bc9ad8bd632641e9f352726c82a9625b1" // P-131 (2)'s <t0>, superseded by <t>
	sumpR0          = "f7939e1cabce2d6f5bf15c4a2fe02eef65837c0f" // P-131 (2)'s <r0>, superseded by <r>
	sumpRepoSlug    = "smartpcr/agent-plugin"
	sumpGateRel     = "tools/harness-gate/"
	sumpKeyDirRel   = "tools/harness-gate/publish/testdata/updatekey/"
	sumpFeedRel     = "src/harness/internal/testkit/updatefeed/testdata/"
	sumpReviewer    = "independent reviewer agent that wrote none of the P-16 files, started on the operator's approval of 2026-12-22 and accepted by the operator on 2026-12-23 (COMMENT review 6475331302 on #818); supporting evidence by Stage 3.20's implementation agent in " + sumpReviewRel
	sumpAcceptedBy  = "the operator answered yes on 2026-12-23 at 02:22 PT, so it counts as the crew's verdict review (P-131 (7), plan revision #900)"
	sumpGitHubFail  = "fail (preflight: service:github-test-repo)"
)

// sumpP16Files are the files P-16's review covers; a name ending in "/" is a directory.
var sumpP16Files = []string{
	"tools/harness-gate/publish/updatemanifest.go",
	"tools/harness-gate/publish/testupdatekey_on.go",
	"tools/harness-gate/publish/testupdatekey_off.go",
	sumpKeyDirRel,
	"tools/harness-gate/publishcmd.go",
	".github/workflows/release.yml",
}

// sumpItemFiles is P-131 (2)'s item-file pathspec.
var sumpItemFiles = append(slices.Clone(sumpP16Files),
	"tools/harness-gate/publish/updatemanifest_test.go",
	"tools/harness-gate/publishcmd_untagged_test.go",
	sumpReviewTest,
	sumpFeedRel,
)

// sumpP16Items is P-131 (2)'s file map and P-131 (4)'s item tests, by item number.
var sumpP16Items = []struct{ files, tests []string }{
	{append(slices.Clone(sumpP16Files[:5]), sumpItemFiles[6], sumpItemFiles[7]), []string{"TestReleaseKindCheck", "TestPublishUntaggedRefusesTestKey"}},
	{append(slices.Clone(sumpP16Files[:5]), sumpItemFiles[6]), []string{"TestUpdateMetadataWithoutKeyFailsClosed"}},
	{[]string{sumpP16Files[5], sumpP16Files[4], sumpP16Files[0], sumpItemFiles[8]}, []string{"TestReleaseWorkflowScopesUpdateKey"}},
	{append(slices.Clone(sumpP16Files[:5]), sumpItemFiles[8], sumpFeedRel), []string{"TestCommittedUpdateKeyIsTestOnly"}},
}

type sumpComment struct {
	ID       int64  `json:"id"`
	Body     string `json:"body"`
	Path     string `json:"path"`
	ReviewID int64  `json:"pull_request_review_id"`
	Created  string `json:"created_at"`
	User     struct {
		Login string `json:"login"`
	} `json:"user"`
}

type sumpReview struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	State     string `json:"state"`
	CommitID  string `json:"commit_id"`
	Submitted string `json:"submitted_at"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
}

type sumpPR struct {
	number         int
	State          string `json:"state"`
	HeadRefOid     string `json:"headRefOid"`
	MergeCommit    struct{ Oid string }
	commits        []string
	reviews        []sumpReview
	reviewComments []sumpComment
	issueComments  []sumpComment
}

var (
	sumpFindingRe = regexp.MustCompile("^`([^`]+):\\d+` \u2014 ")
	sumpListedRe  = regexp.MustCompile("(?m)^  - id `(\\d+)`.*$")
)

func sumpGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func sumpGh(dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GH_PROMPT_DISABLED=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: gh %s: %v: %s", sumpGitHubFail, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// sumpGhList reads every page of a list endpoint; gh may print one array per page.
func sumpGhList[T any](dir, path string) ([]T, error) {
	out, err := sumpGh(dir, "api", "--paginate", "repos/"+sumpRepoSlug+"/"+path)
	if err != nil {
		return nil, err
	}
	var all []T
	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var page []T
		if err := dec.Decode(&page); err != nil {
			return nil, fmt.Errorf("decode %s: %w", path, err)
		}
		all = append(all, page...)
	}
	return all, nil
}

// diffFiles is git diff --name-only a b over the given files.
func (w *sumpWorld) diffFiles(a, b string, files []string) (string, error) {
	return sumpGit(w.repo, append([]string{"diff", "--name-only", a, b, "--"}, files...)...)
}

// rowHas checks that the row holds each text as a whole line, or as the start of one
// followed by a space.
func (w *sumpWorld) rowHas(lines ...string) error {
	var errs []error
	for _, l := range lines {
		if !strings.Contains(w.row+"\n", "\n"+l+"\n") && !strings.Contains(w.row, "\n"+l+" ") {
			errs = append(errs, fmt.Errorf("the P-16 row has no line %q", l))
		}
	}
	return errors.Join(errs...)
}

// rowBlock is the row's text from the line start marks up to the next line that begins
// with one of ends.
func (w *sumpWorld) rowBlock(start string, ends ...string) (string, error) {
	_, rest, ok := strings.Cut(w.row, "\n"+start)
	if !ok {
		return "", fmt.Errorf("the P-16 row has no %q", start)
	}
	stop := len(rest)
	for _, e := range ends {
		if i := strings.Index(rest, "\n"+e); i >= 0 {
			stop = min(stop, i)
		}
	}
	return rest[:stop], nil
}

func (w *sumpWorld) p16PRHead(mainRef string) error {
	root, err := sumpModuleRoot()
	if err != nil {
		return err
	}
	if w.repo, err = sumpGit(root, "rev-parse", "--show-toplevel"); err != nil {
		return err
	}
	if shallow, err := sumpGit(w.repo, "rev-parse", "--is-shallow-repository"); err != nil {
		return err
	} else if shallow != "false" {
		return errors.New("the checkout is shallow; P-16 needs its full history (fetch-depth: 0)")
	}
	if err := w.needCommit(mainRef, "main"); err != nil {
		return err
	}
	if w.prHead, err = sumpGit(w.repo, "rev-parse", "HEAD"); err != nil {
		return err
	}
	doc, err := sumpGit(w.repo, "show", "HEAD:"+sumpEvidenceRel)
	if err != nil {
		return err
	}
	if n := strings.Count(doc, "\n"+sumpRowHeading+"\n"); n != 1 {
		return fmt.Errorf("%s at HEAD %s holds %d P-16 rows (%q), want 1", sumpEvidenceRel, w.prHead, n, sumpRowHeading)
	}
	w.row = sumpRowOf(doc)
	return nil
}

// sumpRowOf is the P-16 row of an evidence file, without its heading.
func sumpRowOf(doc string) string {
	_, row, _ := strings.Cut(doc, "\n"+sumpRowHeading)
	row, _, _ = strings.Cut(row, "\n## ")
	return row
}

// needCommit makes rev resolve in the checkout, fetching ref from origin when it does not.
func (w *sumpWorld) needCommit(rev, ref string) error {
	if _, err := sumpGit(w.repo, "cat-file", "-e", rev+"^{commit}"); err == nil {
		return nil
	}
	if _, err := sumpGit(w.repo, "fetch", "--quiet", "origin", ref); err != nil {
		return err
	}
	_, err := sumpGit(w.repo, "cat-file", "-e", rev+"^{commit}")
	return err
}

func (w *sumpWorld) p16ReadPR(number int) error {
	if _, err := sumpGh(w.repo, "auth", "status"); err != nil {
		return err
	}
	out, err := sumpGh(w.repo, "pr", "view", strconv.Itoa(number), "--repo", sumpRepoSlug, "--json", "headRefOid,mergeCommit,state")
	if err != nil {
		return err
	}
	w.pr = sumpPR{number: number}
	if err := json.Unmarshal(out, &w.pr); err != nil {
		return err
	}
	pulls := fmt.Sprintf("pulls/%d/", number)
	commits, err := sumpGhList[struct{ Sha string }](w.repo, pulls+"commits")
	if err != nil {
		return err
	}
	for _, c := range commits {
		w.pr.commits = append(w.pr.commits, c.Sha)
	}
	if w.pr.reviews, err = sumpGhList[sumpReview](w.repo, pulls+"reviews"); err != nil {
		return err
	}
	if w.pr.reviewComments, err = sumpGhList[sumpComment](w.repo, pulls+"comments"); err != nil {
		return err
	}
	w.pr.issueComments, err = sumpGhList[sumpComment](w.repo, fmt.Sprintf("issues/%d/comments", number))
	return err
}

func sumpVerdictLines(body string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "P-16 item (") {
			out = append(out, strings.TrimRight(l, " \t"))
		}
	}
	return out
}

func (w *sumpWorld) p16ReadRow() error {
	m := regexp.MustCompile("(?m)^- Reviewed commit: `([0-9a-f]{40})`").FindStringSubmatch(w.row)
	if m == nil {
		return errors.New("the P-16 row names no reviewed commit as a full hash")
	}
	w.reviewed = m[1]
	if err := w.needCommit(w.reviewed, fmt.Sprintf("refs/pull/%d/head", w.pr.number)); err != nil {
		return err
	}
	verdicts := slices.DeleteFunc(slices.Clone(w.pr.reviews), func(r sumpReview) bool { return len(sumpVerdictLines(r.Body)) == 0 })
	if len(verdicts) != 1 {
		return fmt.Errorf("PR %d has %d reviews with P-16 verdict lines, want exactly 1 (P-131 (4) (e))", w.pr.number, len(verdicts))
	}
	w.verdict = verdicts[0]
	return nil
}

// p16ItemTests runs P-131 (4)'s two item-test commands in a worktree of the reviewed
// commit; a test passed only with a pass event, no skip or fail event and exit code 0.
func (w *sumpWorld) p16ItemTests() error {
	dir, err := w.mkdir("reviewed")
	if err != nil {
		return err
	}
	if _, err := sumpGit(w.repo, "worktree", "add", "--quiet", "--detach", filepath.Join(dir, "wt"), w.reviewed); err != nil {
		return err
	}
	w.worktree = filepath.Join(dir, "wt")
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(k, publish.UpdateKeyEnv) || strings.EqualFold(k, "GOWORK")
	})
	w.passed = map[string]bool{}
	for _, c := range []struct{ run, dir, pkg string }{
		{"^(TestReleaseKindCheck|TestUpdateMetadataWithoutKeyFailsClosed|TestReleaseWorkflowScopesUpdateKey|TestCommittedUpdateKeyIsTestOnly)$", "./publish", sumpModule + "/publish"},
		{"^TestPublishUntaggedRefusesTestKey$", ".", sumpModule},
	} {
		cmd := exec.Command("go", "-C", filepath.Join(w.worktree, "tools", "harness-gate"), "test", "-json", "-count=1", "-run", c.run, c.dir)
		cmd.Env = append(slices.Clone(env), "GOWORK=off")
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("the item tests in %s at %s failed: %v\n%s", c.dir, w.reviewed, err, out)
		}
		bad := map[string]bool{}
		for _, line := range bytes.Split(out, []byte("\n")) {
			var e struct{ Action, Package, Test string }
			if json.Unmarshal(line, &e) != nil || e.Package != c.pkg || e.Test == "" {
				continue
			}
			switch e.Action {
			case "pass":
				w.passed[e.Test] = true
			case "skip", "fail":
				bad[e.Test] = true
			}
		}
		for name := range bad {
			delete(w.passed, name)
		}
	}
	return nil
}

func (w *sumpWorld) p16Merged(number int, state string) error {
	if number != w.pr.number || w.pr.State != state {
		return fmt.Errorf("PR %d is %q, want PR %d %q", w.pr.number, w.pr.State, number, state)
	}
	if w.reviewed != w.pr.HeadRefOid {
		return fmt.Errorf("the row's reviewed commit is %s, the PR's headRefOid %s", w.reviewed, w.pr.HeadRefOid)
	}
	return w.rowHas(
		fmt.Sprintf("- Stage 3.20's PR: #%d (https://github.com/%s/pull/%d), state `%s`", number, sumpRepoSlug, number, state),
		"- Squash commit on main: `"+w.pr.MergeCommit.Oid+"`")
}

// p16SquashHeld proves that HEAD descends from the reviewed content. PR 818 was squash-merged,
// so its reviewed head is never itself an ancestor of HEAD; the squash commit with the same
// tree is.
func (w *sumpWorld) p16SquashHeld() error {
	if _, err := sumpGit(w.repo, "merge-base", "--is-ancestor", w.pr.MergeCommit.Oid, "HEAD"); err != nil {
		return fmt.Errorf("squash commit %s is not an ancestor of HEAD %s: %w", w.pr.MergeCommit.Oid, w.prHead, err)
	}
	reviewed, err := sumpGit(w.repo, "rev-parse", "--verify", w.reviewed+"^{tree}")
	if err != nil {
		return err
	}
	squash, err := sumpGit(w.repo, "rev-parse", "--verify", w.pr.MergeCommit.Oid+"^{tree}")
	if err != nil {
		return err
	}
	if squash != reviewed {
		return fmt.Errorf("squash commit %s has tree %s, reviewed commit %s has tree %s", w.pr.MergeCommit.Oid, squash, w.reviewed, reviewed)
	}
	return nil
}

func (w *sumpWorld) p16VerdictReview(id int64, commit, verdict string) error {
	v := w.verdict
	if v.ID != id || v.CommitID != commit {
		return fmt.Errorf("the verdict review is %d at %s, the operator accepted %d at %s", v.ID, v.CommitID, id, commit)
	}
	var want []string
	for k := range sumpP16Items {
		want = append(want, fmt.Sprintf("P-16 item (%d): %s", k+1, verdict))
	}
	got := sumpVerdictLines(v.Body)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return fmt.Errorf("verdict review %d holds the lines %q, want %q", v.ID, got, want)
	}
	if v.User.Login != "xiaodoli" || v.State != "COMMENTED" {
		return fmt.Errorf("verdict review %d is by %q in state %q, want xiaodoli, COMMENTED", v.ID, v.User.Login, v.State)
	}
	if !slices.Contains(w.pr.commits, v.CommitID) {
		return fmt.Errorf("verdict review %d is of %s, not one of the PR's commits", v.ID, v.CommitID)
	}
	if d, err := w.diffFiles(v.CommitID, w.reviewed, sumpItemFiles); err != nil || d != "" {
		return fmt.Errorf("item files changed between the verdict's commit %s and the reviewed commit: %q %v", v.CommitID, d, err)
	}
	if err := w.rowHas("  " + strings.Join(want, "\n  ")); err != nil {
		return err
	}
	line := fmt.Sprintf("- Verdict review: id `%d` (https://github.com/%s/pull/%d#pullrequestreview-%d), user `%s`, state `%s`, commit_id `%s`, submitted_at `%s`.",
		v.ID, sumpRepoSlug, w.pr.number, v.ID, v.User.Login, v.State, v.CommitID, v.Submitted)
	return w.rowHas(line)
}

func (w *sumpWorld) p16Reviewer() error {
	if err := w.rowHas("- Reviewer: `" + sumpReviewer + "`."); err != nil {
		return err
	}
	for _, l := range strings.Split(strings.ReplaceAll(w.verdict.Body, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "Who reviewed:") {
			if err := w.rowHas("  " + strings.TrimSpace(l)); err != nil {
				return err
			}
			provenance, err := w.rowBlock("- Provenance: ", "")
			if err == nil && !strings.Contains(provenance, sumpAcceptedBy) {
				err = fmt.Errorf("the row's Provenance line does not cite the operator's acceptance: %q", provenance)
			}
			return err
		}
	}
	return fmt.Errorf("verdict review %d does not say who reviewed", w.verdict.ID)
}

// sumpItemsOf are the items a finding on path belongs to by P-131 (2)'s file map.
func sumpItemsOf(path string) string {
	path = strings.TrimPrefix(path, "./")
	matches := func(files []string) bool {
		return slices.ContainsFunc(files, func(f string) bool {
			if dir, ok := strings.CutSuffix(f, "/"); ok {
				return strings.Contains("/"+path+"/", "/"+strings.TrimPrefix(dir, sumpGateRel)+"/")
			}
			return f == path || strings.HasSuffix(f, "/"+path)
		})
	}
	var in []string
	for k, it := range sumpP16Items {
		if matches(it.files) || matches([]string{sumpReviewRel}) {
			in = append(in, fmt.Sprintf("(%d)", k+1))
		}
	}
	switch len(in) {
	case 0:
		return "finding of no P-16 item"
	case 1:
		return "finding of item " + in[0]
	}
	return "finding of items " + strings.Join(in[:len(in)-1], ", ") + " and " + in[len(in)-1]
}

// p16Comments rebuilds the row's lists from the live PR: the issue crew comments and the
// excluded ones partition its issue comments by P-131 (4) (a) to (d). GitHub's
// timestamps are UTC in one fixed layout, so they compare as text.
func (w *sumpWorld) p16Comments() error {
	var crew, excluded, open []string
	var errs []error
	for _, c := range w.pr.issueComments {
		first, _, _ := strings.Cut(strings.ReplaceAll(c.Body, "\r\n", "\n"), "\n")
		finding := sumpFindingRe.FindStringSubmatch(first)
		rule := ""
		switch {
		case c.User.Login != "xiaodoli":
			rule = "(a)"
		case strings.HasPrefix(first, "#"), strings.HasPrefix(first, "*"), strings.HasPrefix(first, "Evidence comment"):
			rule = "(b)"
		case strings.HasPrefix(c.Body, "> Re: "):
			rule = "(c)"
		case finding == nil:
			rule = "(d)"
		}
		if rule != "" {
			excluded = append(excluded, fmt.Sprintf("  - id `%d`, excluded by rule %s", c.ID, rule))
			continue
		}
		if c.Created >= w.verdict.Submitted {
			open = append(open, fmt.Sprintf("issue comment %d", c.ID))
		}
		crew = append(crew, fmt.Sprintf("  - id `%d`, created_at `%s`, %s, class `before the verdict review`", c.ID, c.Created, sumpItemsOf(finding[1])))
		errs = append(errs, w.rowHas("    "+strings.TrimSpace(first)))
	}
	for _, c := range w.pr.reviewComments {
		if c.ReviewID != w.verdict.ID && c.Created >= w.verdict.Submitted {
			open = append(open, fmt.Sprintf("review comment %d", c.ID))
		}
	}
	if len(open) > 0 {
		errs = append(errs, fmt.Errorf("open findings, made at or after the verdict review: %q", open))
	}
	for _, l := range []struct {
		start, end string
		want       []string
	}{
		{"- Issue crew comments:", "- Excluded issue comments:", crew},
		{"- Excluded issue comments:", "- Other reviews:", excluded},
	} {
		block, err := w.rowBlock(l.start, l.end)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		got := sumpListedRe.FindAllString(block, -1)
		if !slices.EqualFunc(got, l.want, strings.HasPrefix) {
			errs = append(errs, fmt.Errorf("the row's %q list is %q, the PR gives %q", l.start, got, l.want))
		}
	}
	// The recorded row lists neither kind, so a later entry on the PR must fail here.
	if n := len(w.pr.reviews) - 1; n != 0 {
		errs = append(errs, fmt.Errorf("the PR has %d other reviews, the row lists none", n))
	}
	if n := len(w.pr.reviewComments); n != 0 {
		errs = append(errs, fmt.Errorf("the PR has %d review comments, the row lists none", n))
	}
	errs = append(errs, w.rowHas("- Other reviews: `none`", "- Review comments: `none`", "- Review-derived crew comments: `none`"))
	return errors.Join(errs...)
}

// p16TestAndReviewCommits derives <t> and <r> as P-131 (2a) does, the first commit after
// <t0> that changes the test file and the first after <r0> that changes the review file,
// so a later review-fix commit is never taken for either.
func (w *sumpWorld) p16TestAndReviewCommits(verdict string) error {
	var errs []error
	derive := func(name, after, file string) (string, error) {
		log, err := sumpGit(w.repo, "log", "--reverse", "--format=%H", after+".."+w.reviewed, "--", file)
		if err != nil {
			return "", err
		}
		c, _, _ := strings.Cut(log, "\n")
		if c == "" {
			return "", fmt.Errorf("no commit after %s changes %s, so there is no %s", after, file, name)
		}
		if !slices.Contains(w.pr.commits, c) {
			errs = append(errs, fmt.Errorf("%s %s is not one of the PR's commits", name, c))
		}
		if st, err := sumpGit(w.repo, "diff", "--name-status", c+"^", c); err != nil || st != "M\t"+file {
			errs = append(errs, fmt.Errorf("%s %s changes %q, want only %s: %v", name, c, st, file, err))
		}
		return c, nil
	}
	t, err := derive("<t>", sumpT0, sumpReviewTest)
	if err != nil {
		return err
	}
	r, err := derive("<r>", sumpR0, sumpReviewRel)
	if err != nil {
		return err
	}
	errs = append(errs,
		w.rowHas("- Test commit `<t>`: `"+t+"`", "- Review commit `<r>`: `"+r+"`"),
		w.onlyCleanMainMerges(sumpR0, t+"^"),
		w.onlyCleanMainMerges(t, r+"^"))
	if d, err := w.diffFiles(t, r+"^", sumpItemFiles); err != nil || d != "" {
		errs = append(errs, fmt.Errorf("item files changed between <t> %s and <r>'s parent: %q %v", t, d, err))
	}
	doc, err := sumpGit(w.repo, "show", r+":"+sumpReviewRel)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	var want []string
	for k := range sumpP16Items {
		want = append(want, fmt.Sprintf("P-16 item (%d): %s at %s", k+1, verdict, t))
	}
	if got := sumpVerdictLines(doc); !slices.Equal(got, want) {
		errs = append(errs, fmt.Errorf("the review file at <r> %s holds the lines %q, want %q", r, got, want))
	}
	return errors.Join(errs...)
}

// onlyCleanMainMerges checks that every first-parent commit of from..to is Forge's clean
// merge of main (P-131 (2) Intervening merges).
func (w *sumpWorld) onlyCleanMainMerges(from, to string) error {
	list, err := sumpGit(w.repo, "rev-list", "--first-parent", from+".."+to)
	if err != nil {
		return err
	}
	for _, m := range strings.Fields(list) {
		info, err := sumpGit(w.repo, "log", "-1", "--format=%ae %T %P", m)
		if err != nil {
			return err
		}
		p := strings.Fields(info)
		if len(p) != 4 || p[0] != "forge-merger@local" {
			return fmt.Errorf("%s in %s..%s is not a Forge merge of two parents: %q", m, from, to, info)
		}
		if tree, err := sumpGit(w.repo, "merge-tree", "--write-tree", p[2], p[3]); err != nil || tree != p[1] {
			return fmt.Errorf("merge %s has tree %s, a clean merge of its parents gives %q %v", m, p[1], tree, err)
		}
	}
	return nil
}

func (w *sumpWorld) p16RepairDiff(baseline string) error {
	d, err := w.diffFiles(baseline, w.reviewed, sumpP16Files)
	if err != nil {
		return err
	}
	if d != "" {
		return fmt.Errorf("the repair diff is %q, the row records it empty", d)
	}
	block, err := w.rowBlock("- P-16 file list:", "- ")
	if err != nil {
		return err
	}
	if want := "\n  - `" + strings.Join(sumpP16Files, "`\n  - `") + "`"; block != want {
		return fmt.Errorf("the row's P-16 file list is %q, want %q", block, want)
	}
	return w.rowHas("- Baseline: `"+baseline+"`", "- Repair diff: `empty`;")
}

func (w *sumpWorld) p16Items(state string) error {
	log, err := sumpGit(w.repo, "log", "--format=%H", w.reviewed, "--", sumpReviewRel)
	if err != nil {
		return err
	}
	// The reviewed commit is fixed, and its first `current` check already fails: a
	// review-fix commit follows <r>. Every section is therefore stale for that reason.
	hashes := strings.Fields(log)
	if len(hashes) != 3 {
		return fmt.Errorf("git log of %s at %s prints %d hashes, the row's stale reading rests on 3", sumpReviewRel, w.reviewed, len(hashes))
	}
	stale := fmt.Sprintf("- Review-file section, supporting evidence, read stale: `git log --format=%%H <reviewed commit> -- %s` prints three hashes, not two (review-fix commit `%s` follows `<r>`).", sumpReviewRel, hashes[0])
	doc, err := sumpGit(w.repo, "show", w.reviewed+":"+sumpReviewRel)
	if err != nil {
		return err
	}
	var errs []error
	for k, it := range sumpP16Items {
		n := fmt.Sprintf("(%d)", k+1)
		block, err := w.rowBlock("#### P-16 item "+n, "#### ")
		if err != nil {
			errs = append(errs, err)
			continue
		}
		_, sec, _ := strings.Cut(doc, "\n## Item "+n+"\n")
		sec, _, _ = strings.Cut(sec, "\n## ")
		var evidence []string
		for i, l := range strings.Split(sec, "\n") {
			if i == 0 || regexp.MustCompile("^\\d+\\. `").MatchString(l) {
				evidence = append(evidence, "  "+strings.TrimRight(l, " \r"))
			}
		}
		for _, want := range []string{"\n- Crew verdict line: `P-16 item " + n + ": pass`\n", "\n" + stale, "\n" + strings.Join(evidence, "\n") + "\n", "\n- State: `" + state + "`"} {
			if !strings.Contains(block+"\n", want) {
				errs = append(errs, fmt.Errorf("item %s of the row lacks %q", n, want))
			}
		}
		for _, name := range it.tests {
			if !w.passed[name] {
				errs = append(errs, fmt.Errorf("item %s: %s has no clean pass event at %s", n, name, w.reviewed))
			}
			if !regexp.MustCompile(`"Action":"pass","Package":"[^"]*","Test":"` + name + `"`).MatchString(block) {
				errs = append(errs, fmt.Errorf("item %s of the row copies no pass event of %s", n, name))
			}
		}
	}
	return errors.Join(errs...)
}

func (w *sumpWorld) p16Overall(outcome, blocking string) error {
	for _, r := range w.pr.reviews {
		if r.State == blocking {
			return fmt.Errorf("review %d has state %s", r.ID, blocking)
		}
	}
	return w.rowHas("Overall: `"+outcome+"`.", "- Reviews with state "+blocking+": `none`")
}

// p16RowCommit checks the evidence-only first commit. Once a squash merge has put the row
// on main the branch's order is gone, so there it checks only that the commit adds the row.
func (w *sumpWorld) p16RowCommit() error {
	added, err := sumpGit(w.repo, "log", "--reverse", "--format=%H", "-S"+sumpRowHeading, "HEAD", "--", sumpEvidenceRel)
	if err != nil {
		return err
	}
	c, _, _ := strings.Cut(added, "\n")
	if c == "" {
		return errors.New("no commit adds the P-16 row")
	}
	if _, err := sumpGit(w.repo, "merge-base", "--is-ancestor", c, "origin/main"); err == nil {
		fmt.Printf("    (%s holds the row on origin/main; its branch order is not checked)\n", c)
		return nil
	}
	own, err := sumpGit(w.repo, "rev-list", "--reverse", "--no-merges", "origin/main..HEAD")
	if err != nil {
		return err
	}
	if first, _, _ := strings.Cut(own, "\n"); first != c {
		return fmt.Errorf("the row is added by %s, the branch's first own commit is %s", c, first)
	}
	st, err := sumpGit(w.repo, "diff", "--name-status", c+"^", c)
	if err != nil {
		return err
	}
	if want := "M\t" + sumpEvidenceRel; st != want {
		return fmt.Errorf("the row's commit %s changes %q, want %q", c, st, want)
	}
	doc, err := sumpGit(w.repo, "show", c+":"+sumpEvidenceRel)
	if err != nil {
		return err
	}
	if sumpUncorrected(sumpRowOf(doc)) != sumpUncorrected(w.row) {
		return fmt.Errorf("the row changed since %s outside its Reviewer and Provenance lines", c)
	}
	return nil
}

// sumpUncorrected is the row without the text of the two lines P-131 (7) corrects.
func sumpUncorrected(row string) string {
	return strings.TrimSpace(regexp.MustCompile("(?m)^- (Reviewer|Provenance): .*$").ReplaceAllString(row, "- $1:"))
}

func (w *sumpWorld) p16DiffClean() error {
	if d, err := w.diffFiles(w.reviewed, "HEAD", sumpP16Files); err != nil || d != "" {
		return fmt.Errorf("P-16 files changed after reviewed commit %s: %q %v", w.reviewed, d, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Step trace (Forge's QA / E2E tab) and its check in the driver.

type sumpTraceStep struct {
	line   string // "<Keyword> <text>"
	status string // "done", "error", "skipped" or "" when it printed nothing
}

type sumpTraceScenario struct {
	title string
	steps []sumpTraceStep
}

type sumpFeatureScenario struct {
	title string
	steps []string // "<Keyword> <text>", in order
}

var (
	sumpTraceMu  sync.Mutex
	sumpTraceLog []*sumpTraceScenario
)

func sumpReadFeature() ([]sumpFeatureScenario, error) {
	data, err := os.ReadFile(sumpFeature)
	if err != nil {
		return nil, err
	}
	var out []sumpFeatureScenario
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "Scenario:"); ok {
			out = append(out, sumpFeatureScenario{title: strings.TrimSpace(title)})
			continue
		}
		for _, kw := range []string{"Given", "When", "Then", "And", "But"} {
			if _, ok := strings.CutPrefix(line, kw+" "); ok && len(out) > 0 {
				out[len(out)-1].steps = append(out[len(out)-1].steps, line)
			}
		}
	}
	return out, nil
}

// sumpTracer prints each step and its outcome, taking the keyword from the step's
// position in the feature; after a failed step the later steps print nothing.
type sumpTracer struct {
	feature []sumpFeatureScenario
	want    []string
	current *sumpTraceScenario
	start   time.Time
	failed  bool
}

func (tr *sumpTracer) beforeScenario(sc *godog.Scenario) {
	tr.current = &sumpTraceScenario{title: sc.Name}
	tr.failed = false
	tr.want = nil
	if i := slices.IndexFunc(tr.feature, func(f sumpFeatureScenario) bool { return f.title == sc.Name }); i >= 0 {
		tr.want = tr.feature[i].steps
	}
	sumpTraceMu.Lock()
	sumpTraceLog = append(sumpTraceLog, tr.current)
	sumpTraceMu.Unlock()
	fmt.Printf("Scenario: %s\n", sc.Name)
}

func (tr *sumpTracer) beforeStep(st *godog.Step) {
	if tr.failed || tr.current == nil {
		return
	}
	line := "Step " + st.Text
	if i := len(tr.current.steps); i < len(tr.want) {
		if kw, text, _ := strings.Cut(tr.want[i], " "); text == st.Text {
			line = kw + " " + text
		}
	}
	tr.current.steps = append(tr.current.steps, sumpTraceStep{line: line})
	fmt.Printf("  %s\n", line)
	tr.start = time.Now()
}

func (tr *sumpTracer) afterStep(status godog.StepResultStatus, err error) {
	if tr.failed || tr.current == nil || len(tr.current.steps) == 0 {
		return
	}
	last := &tr.current.steps[len(tr.current.steps)-1]
	secs := strconv.FormatFloat(time.Since(tr.start).Seconds(), 'f', 3, 64) + "s"
	switch {
	case err == nil && status == godog.StepPassed:
		last.status = "done"
		fmt.Printf("  -> done. (%s)\n", secs)
	case status == godog.StepSkipped:
		last.status = "skipped"
		fmt.Printf("  -> skipped: %v (%s)\n", err, secs)
		tr.failed = true
	default:
		msg := fmt.Sprintf("step %s", status)
		if err != nil {
			msg, _, _ = strings.Cut(err.Error(), "\n")
		}
		last.status = "error"
		fmt.Printf("  -> error: %s (%s)\n", msg, secs)
		tr.failed = true
	}
}

// sumpCheckTrace checks that every wanted scenario ran and traced every one of its
// steps, in order, each done.
func sumpCheckTrace(want []sumpFeatureScenario) error {
	sumpTraceMu.Lock()
	defer sumpTraceMu.Unlock()
	var errs []error
	for _, sc := range want {
		i := slices.IndexFunc(sumpTraceLog, func(t *sumpTraceScenario) bool { return t.title == sc.title })
		if i < 0 {
			errs = append(errs, fmt.Errorf("scenario %q did not run", sc.title))
			continue
		}
		got := sumpTraceLog[i].steps
		for j, line := range sc.steps {
			switch {
			case j >= len(got):
				errs = append(errs, fmt.Errorf("scenario %q: step %q printed nothing", sc.title, line))
			case got[j].line != line:
				errs = append(errs, fmt.Errorf("scenario %q: step %d traced as %q, want %q", sc.title, j+1, got[j].line, line))
			case got[j].status != "done":
				errs = append(errs, fmt.Errorf("scenario %q: step %q ended %q, want done", sc.title, line, got[j].status))
			}
		}
		if len(got) > len(sc.steps) {
			errs = append(errs, fmt.Errorf("scenario %q traced %d steps, the feature has %d", sc.title, len(got), len(sc.steps)))
		}
	}
	return errors.Join(errs...)
}

// sumpSelectsScenario reports whether go test's -run filter selects the subtest of
// the scenario titled title.
func sumpSelectsScenario(title string) bool {
	f := flag.Lookup("test.run")
	if f == nil {
		return true
	}
	parts := strings.SplitN(f.Value.String(), "/", 2)
	if len(parts) < 2 {
		return true
	}
	re, err := regexp.Compile(parts[1])
	if err != nil {
		return true
	}
	return re.MatchString(strings.ReplaceAll(title, " ", "_"))
}

func sumpStep(text string) string { return "^" + regexp.QuoteMeta(text) + "$" }

func InitializeScenario_senders_uploads_importer_and_updater_signed_update_manifest_publisher(ctx *godog.ScenarioContext) {
	w := &sumpWorld{}
	feature, _ := sumpReadFeature()
	tr := &sumpTracer{feature: feature}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*w = sumpWorld{}
		tr.beforeScenario(sc)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		tr.beforeStep(st)
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, _ *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		tr.afterStep(status, err)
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
		if w.worktree != "" {
			if _, rerr := sumpGit(w.repo, "worktree", "remove", "--force", w.worktree); rerr != nil {
				err = errors.Join(err, rerr)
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
	ctx.Step(`^the publish step run in-process for release kind "([^"]*)" with no update key publishes the release while its update-metadata spy records zero calls$`, w.publishStepSpyNeverCalled)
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

	ctx.Step(`^this stage's PR head with full history and "([^"]*)" fetched, and the P-16 row in docs/stories/harness-DSH-M5/evidence/DH-S-50\.md$`, w.p16PRHead)
	ctx.Step(`^Stage 3\.20's PR (\d+) read through gh with its commits, reviews, review comments and issue comments$`, w.p16ReadPR)
	ctx.Step(sumpStep("the row is read against the PR and git"), w.p16ReadRow)
	ctx.Step(sumpStep("the P-131 item tests run with go test -json in a worktree of the reviewed commit"), w.p16ItemTests)
	ctx.Step(`^PR (\d+) is "([^"]*)" and the row's reviewed commit and squash commit are its headRefOid and mergeCommit$`, w.p16Merged)
	ctx.Step(sumpStep("the squash commit is an ancestor of HEAD and its tree is the reviewed commit's own tree"), w.p16SquashHeld)
	ctx.Step(`^the row copies the PR's one verdict review, (\d+) at "([0-9a-f]{40})" as P-131 \(7\) accepts it, which counts by P-131 \(4\) \(e\) with "([^"]*)" for each of the four items$`, w.p16VerdictReview)
	ctx.Step(sumpStep("the row names the reviewer as P-131 (4) gives it, cites the operator's acceptance and quotes who the verdict review says reviewed"), w.p16Reviewer)
	ctx.Step(sumpStep("the row's lists of issue comments, other reviews and review comments are exactly the PR's, with no open finding"), w.p16Comments)
	ctx.Step(`^the row's test commit <t> and review commit <r> are the ones P-131 \(2a\) takes from git, and <r>'s review file gives "([^"]*)" at <t> for each item$`, w.p16TestAndReviewCommits)
	ctx.Step(`^the row records baseline "([^"]*)", the P-16 file list and the repair diff as recomputed$`, w.p16RepairDiff)
	ctx.Step(`^the row gives each of the four items state "([^"]*)", its review-file evidence as recomputed and its tests' pass events$`, w.p16Items)
	ctx.Step(`^the row's overall outcome is "([^"]*)" and no review has state "([^"]*)"$`, w.p16Overall)
	ctx.Step(sumpStep("the commit that adds the row is the branch's first own commit, changes only the evidence file, and only the row's Reviewer and Provenance lines changed since"), w.p16RowCommit)
	ctx.Step(sumpStep("git diff from the reviewed commit to HEAD lists none of the P-16 files"), w.p16DiffClean)
}

func TestE2E_senders_uploads_importer_and_updater_signed_update_manifest_publisher(t *testing.T) {
	want, err := sumpReadFeature()
	if err != nil {
		t.Fatal(err)
	}
	sumpTraceMu.Lock()
	sumpTraceLog = nil
	sumpTraceMu.Unlock()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_signed_update_manifest_publisher,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{sumpFeature},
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
	// Only a scenario a subtest filter (-run '^TestE2E_...$/<row>') deselects is left out.
	want = slices.DeleteFunc(want, func(sc sumpFeatureScenario) bool { return !sumpSelectsScenario(sc.title) })
	if len(want) == 0 {
		t.Fatal("the -run filter selects no scenario of the feature")
	}
	if err := sumpCheckTrace(want); err != nil {
		t.Fatalf("step trace: %v", err)
	}
}
