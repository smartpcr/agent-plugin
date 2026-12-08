//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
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
	cmdCode    int
	cmdOut     string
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

// publishCommandRuns is runPublish over the committed candidate with the fake release
// host: the release-kind check on DSH_UPDATE_KEY, the publish step, then the release
// evidence written into the evidence directory; exit 0 on success, 1 when refused.
func (w *sumpWorld) publishCommandRuns() error {
	p, err := w.plan("release")
	if err != nil {
		return err
	}
	if w.evidence, err = w.mkdir("evidence"); err != nil {
		return err
	}
	key, err := publish.ParseUpdateKey(os.Getenv(publish.UpdateKeyEnv))
	if err == nil {
		err = publish.CheckReleaseKind(w.kind, key, publish.TestUpdateKeyBuild)
	}
	var c *publish.Candidate
	if err == nil {
		c, err = w.step(key, publish.DefaultUpdateChannel).Run(context.Background(), p)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(w.evidence, publish.ReleaseEvidenceFile), []byte(c.ReleaseEvidence()), 0o644)
	}
	if err != nil {
		w.cmdCode, w.cmdOut = 1, "FAILED: "+err.Error()
		return nil
	}
	w.cmdCode, w.cmdOut = 0, c.UpdateMetadata
	return nil
}

func (w *sumpWorld) commandExits(code int) error {
	if w.cmdCode != code {
		return fmt.Errorf("the publish command exited %d, want %d: %s", w.cmdCode, code, w.cmdOut)
	}
	return nil
}

func (w *sumpWorld) spyCalls(n int) error {
	if w.calls != n {
		return fmt.Errorf("the update-metadata step spy recorded %d calls, want %d", w.calls, n)
	}
	return nil
}

func (w *sumpWorld) noneAttached() error {
	if len(w.client.releases) != 1 {
		return fmt.Errorf("%d releases created, want 1", len(w.client.releases))
	}
	manifest := ""
	for _, a := range w.client.releases[0].Assets {
		if a.Kind == publish.KindUpdateMetadata || slices.Contains(publish.UpdateMetadataFiles, a.Name) {
			return fmt.Errorf("the public release attaches %s (%s)", a.Name, a.Kind)
		}
		if a.Name == publish.ManifestFile {
			b, err := os.ReadFile(a.Path)
			if err != nil {
				return err
			}
			manifest = string(b)
		}
	}
	if manifest == "" {
		return fmt.Errorf("the public release attaches no %s", publish.ManifestFile)
	}
	for _, n := range publish.UpdateMetadataFiles {
		if strings.Contains(manifest, n) {
			return fmt.Errorf("the attached-asset manifest lists %s:\n%s", n, manifest)
		}
	}
	if strings.Contains(manifest, "update metadata (C243") {
		return fmt.Errorf("the attached-asset manifest has an update-metadata section:\n%s", manifest)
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

// gatePublicNoKey: the real command passes the release-kind check for a public release
// without a key and stops only at the next gate, the missing signing certificate.
func (w *sumpWorld) gatePublicNoKey(kind string) error {
	out, err := w.releaseDirFor("gate-" + kind)
	if err != nil {
		return err
	}
	args, err := sumpPublishArgs(out, "--release-kind", kind)
	if err != nil {
		return err
	}
	r, err := sumpExec(sumpEnviron(), args...)
	if err != nil {
		return err
	}
	for _, code := range []string{publish.CodeUpdateKeyMissing, publish.CodeTestKeyPublic, publish.CodeTestKeyUntagged, publish.CodeUpdateKeyNotTest} {
		if strings.Contains(r.out, code) {
			return fmt.Errorf("harness-gate publish --release-kind %s refused with %s:\n%s", kind, code, r.out)
		}
	}
	if r.code != 2 || !strings.Contains(r.out, "DSH_SIGN_THUMBPRINT") {
		return fmt.Errorf("harness-gate publish --release-kind %s with no key and no certificate: exit %d, want 2 naming DSH_SIGN_THUMBPRINT:\n%s", kind, r.code, r.out)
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

	ctx.Step(`^the publish command runs into a temp release directory and a temp evidence directory$`, w.publishCommandRuns)
	ctx.Step(`^the publish command exits (\d+)$`, w.commandExits)
	ctx.Step(`^the update-metadata step spy recorded (\d+) calls$`, w.spyCalls)
	ctx.Step(`^none of the four update-metadata files is written under the release directory$`, w.noUpdateFilesUnderOut)
	ctx.Step(`^none of the four update-metadata files is attached to the release or listed in its attached-asset manifest$`, w.noneAttached)
	ctx.Step(`^the release evidence file contains "([^"]*)"$`, w.evidenceContains)
	ctx.Step(`^harness-gate publish with release kind "([^"]*)" and no key is not refused for a missing update key$`, w.gatePublicNoKey)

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
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
	if sumpGateBin != "" {
		os.RemoveAll(filepath.Dir(sumpGateBin))
	}
}
