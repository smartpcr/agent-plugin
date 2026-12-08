package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// tagOnlyClient is a release host on which every tag points at commit and nothing
// else may be called.
type tagOnlyClient struct {
	publish.Client
	commit string
}

func (c tagOnlyClient) TagCommit(context.Context, string) (string, bool, error) {
	return c.commit, true, nil
}

// The publish and retire-draft commands refuse a usage error with exit 2 and a refused
// release with exit 1 naming why, before any build or release-host call.
func TestPublishCommands(t *testing.T) {
	sha := strings.Repeat("a", 40)
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	for _, tc := range []struct {
		name string
		args []string
		sign bool
		code int
		want string
	}{
		{"no version", []string{"publish", "--commit", sha, "--out", t.TempDir()}, true, 2, "are required"},
		{"short commit", []string{"publish", "--version", "1.2.3", "--commit", "abc", "--out", t.TempDir()}, true, 2, "are required"},
		{"no certificate", []string{"publish", "--version", "1.2.3", "--commit", sha, "--out", t.TempDir()}, false, 2, "DSH_SIGN_THUMBPRINT"},
		{"not a release checkout", []string{"publish", "--root", t.TempDir(), "--version", "1.2.3", "--commit", sha, "--out", t.TempDir(), "--dist", t.TempDir()}, true, 1, "FAILED"},
		{"retire usage", []string{"retire-draft", "--version", "1.2.3"}, false, 2, "are required"},
		{"retire outside a checkout", []string{"retire-draft", "--root", t.TempDir(), "--version", "1.2.3", "--draft", "dsh-acceptance-v1.2.3"}, false, 1, "retire-draft: FAILED"},
	} {
		if tc.sign {
			t.Setenv(signThumbprintEnv, strings.Repeat("0", 40))
			t.Setenv(signTimestampEnv, "https://timestamp.example.com")
		} else {
			t.Setenv(signThumbprintEnv, "")
		}
		var out, errOut strings.Builder
		if code := run(t.Context(), tc.args, &out, &errOut); code != tc.code || !strings.Contains(out.String()+errOut.String(), tc.want) {
			t.Errorf("%s: exit %d, want %d naming %q:\n%s%s", tc.name, code, tc.code, tc.want, out.String(), errOut.String())
		}
	}

	// A clean checkout of the tagged release commit whose DH-S-39 record does not
	// admit the wheels is refused before the GoReleaser build runs.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "LICENSE"), []byte("MIT License\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "LICENSE")
	git("commit", "-q", "-m", "LICENSE")
	head := git("rev-parse", "HEAD")
	built := false
	client, build := publishClient, publishBuild
	t.Cleanup(func() { publishClient, publishBuild = client, build })
	publishClient = func(string) publish.Client { return tagOnlyClient{commit: head} }
	publishBuild = func(context.Context, io.Writer, string, string, string) error {
		built = true
		return nil
	}
	t.Setenv(signThumbprintEnv, strings.Repeat("0", 40))
	t.Setenv(signTimestampEnv, "https://timestamp.example.com")
	outDir := filepath.Join(t.TempDir(), "out")
	var out, errOut strings.Builder
	code := run(t.Context(), []string{"publish", "--root", dir, "--version", "1.2.3", "--commit", head, "--out", outDir}, &out, &errOut)
	if code != 1 || !strings.Contains(out.String(), "FAILED: v1.2.3 not built") {
		t.Errorf("refused provenance: exit %d:\n%s%s", code, out.String(), errOut.String())
	}
	if built {
		t.Error("the GoReleaser build ran for a release whose provenance is refused")
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Errorf("a refused release wrote %s: %v", outDir, err)
	}
}

// releaseClient is a release host on which only the release tag exists; it records
// the releases created.
type releaseClient struct {
	publish.Client
	commit   string
	releases []publish.Release
}

func (c *releaseClient) ReleaseExists(context.Context, string) (bool, error) { return false, nil }
func (c *releaseClient) TagCommit(_ context.Context, tag string) (string, bool, error) {
	return c.commit, tag == "v1.2.3", nil
}
func (c *releaseClient) CreateTag(context.Context, string, string) error { return nil }
func (c *releaseClient) CreateRelease(_ context.Context, r publish.Release) error {
	c.releases = append(c.releases, r)
	return nil
}

// markSigner appends a mark to the executable; Verify accepts only a marked file.
type markSigner struct{}

const signMark = "\x00AUTHENTICODE-FIXTURE"

func (markSigner) Sign(_ context.Context, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, signMark...), 0o644)
}

func (markSigner) Verify(_ context.Context, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(string(b), signMark) {
		return "", errors.New("no Authenticode signature")
	}
	return "CN=Fixture Code Signing", nil
}

// releaseCheckout is a clean checkout of a release commit whose DH-S-39 record admits
// the wheels; it returns the checkout and its HEAD.
func releaseCheckout(t *testing.T) (string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	fixture, err := os.ReadFile(filepath.Join("closure", "testdata", "dhs39_closure", "closed", "DH-S-39.md"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(path, text string) string {
		p := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "--", path)
		git("commit", "-q", "-m", path)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q")
	closedAt := commit("LICENSE", "MIT License\n")
	commit("src/harness/THIRD_PARTY_NOTICES.md", "# Third-party notices\n")
	var wheels strings.Builder
	wheels.WriteString(publish.AcceptanceWheelsHeading + "\n\n| Platform | Wheel | SHA-256 |\n| --- | --- | --- |\n")
	for i, w := range [][2]string{
		{"linux/amd64", "manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64"},
		{"linux/arm64", "manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64"},
		{"windows/amd64", "win_amd64"}, {"windows/arm64", "win_arm64"}, {"any", "any"},
	} {
		fmt.Fprintf(&wheels, "| %s | `dsh_sdk-1.2.3rc1-py3-none-%s.whl` | `%s` |\n", w[0], w[1], strings.Repeat(fmt.Sprintf("%x", i+10), 64))
	}
	commit(closure.RecordPath(publish.Story, publish.S46Stage), "# DH-S-46\n\n## Steps\n\n| Step | Commit |\n| --- | --- |\n| 46.4 |  |\n\n"+publish.ReleaseWheelsHeading+"\n\nNot yet published.\n")
	head := commit(closure.RecordPath(publish.Story, acceptance.S39Stage), strings.ReplaceAll(string(fixture), "0123abcd", closedAt[:8])+"\n"+wheels.String())
	return dir, head
}

// releaseWheels stands in for the step-37.5 tool: one stored zip per binary directory
// carrying that binary, plus the pure wheel.
func releaseWheels(string) func(context.Context, string, string, string) ([]string, error) {
	return func(_ context.Context, version, binDir, outDir string) ([]string, error) {
		var out []string
		write := func(tag string, files ...string) error {
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			for i := 0; i < len(files); i += 2 {
				w, err := zw.CreateHeader(&zip.FileHeader{Name: files[i], Method: zip.Store, Modified: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
				if err != nil {
					return err
				}
				w.Write([]byte(files[i+1]))
			}
			if err := zw.Close(); err != nil {
				return err
			}
			p := filepath.Join(outDir, "dsh_sdk-"+version+"-py3-none-"+tag+".whl")
			out = append(out, p)
			return os.WriteFile(p, buf.Bytes(), 0o644)
		}
		for target, tag := range map[string]string{
			"linux_amd64":   "manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64",
			"linux_arm64":   "manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64",
			"windows_amd64": "win_amd64", "windows_arm64": "win_arm64",
		} {
			exe := "dsh"
			if strings.HasPrefix(target, "windows") {
				exe = "dsh.exe"
			}
			b, err := os.ReadFile(filepath.Join(binDir, target, exe))
			if err != nil {
				return nil, err
			}
			if err := write(tag, publish.WheelBinaryDir+exe, string(b)); err != nil {
				return nil, err
			}
		}
		return out, write("any", "dsh_sdk/__init__.py", "")
	}
}

// Scenario: Public M5 release succeeds without update metadata (D-M5-6, M5-I-14): with
// release kind public and no update key, publish exits 0, never calls the
// update-metadata step, writes and attaches none of the four files, and records
// "update metadata: none (D-M5-6)" in the release evidence. Invoked for a test-key
// release without a key it fails closed, and the test key is refused for a public
// release, both before anything is written.
func TestPublishReleaseKind(t *testing.T) {
	dir, head := releaseCheckout(t)
	client := &releaseClient{commit: head}
	calls := 0
	saved := []any{publishClient, publishSigner, publishWheels, publishVuln, publishUpdateMetadata}
	t.Cleanup(func() {
		publishClient = saved[0].(func(string) publish.Client)
		publishSigner = saved[1].(func() (publish.Signer, error))
		publishWheels = saved[2].(func(string) func(context.Context, string, string, string) ([]string, error))
		publishVuln = saved[3].(func(string) func(context.Context) publish.VulnResult)
		publishUpdateMetadata = saved[4].(func(publish.UpdateMetadata) func(context.Context, string, *publish.Candidate) ([]publish.Asset, error))
	})
	publishClient = func(string) publish.Client { return client }
	publishSigner = func() (publish.Signer, error) { return markSigner{}, nil }
	publishWheels = releaseWheels
	publishVuln = func(string) func(context.Context) publish.VulnResult {
		return func(context.Context) publish.VulnResult {
			return publish.VulnResult{Passed: true, Summary: "govulncheck: No vulnerabilities found.", Report: "No vulnerabilities found.\n"}
		}
	}
	publishUpdateMetadata = func(u publish.UpdateMetadata) func(context.Context, string, *publish.Candidate) ([]publish.Asset, error) {
		return func(ctx context.Context, d string, c *publish.Candidate) ([]publish.Asset, error) {
			calls++
			return u.Write(ctx, d, c)
		}
	}
	dist, err := filepath.Abs(filepath.Join("publish", "testdata", "candidate"))
	if err != nil {
		t.Fatal(err)
	}
	testKey, err := os.ReadFile(filepath.Join("publish", "testdata", "updatekey", "test.key"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	args := func(out, evidence string, extra ...string) []string {
		return append([]string{"publish", "--root", dir, "--version", "1.2.3", "--commit", head, "--dist", dist, "--out", out, "--evidence", evidence}, extra...)
	}
	updateFiles := func(root string) []string {
		var found []string
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && slices.Contains(publish.UpdateMetadataFiles, d.Name()) {
				found = append(found, p)
			}
			return nil
		})
		return found
	}

	// Refused before anything is written: a test-key release without its key, and the
	// test key on a public release.
	refusals := []struct {
		name, key string
		extra     []string
		want      []string
	}{
		{"test-key without a key", "", []string{"--release-kind", "test-key", "--channel", "stable"}, []string{publish.CodeUpdateKeyMissing, publish.UpdateKeyEnv}},
		{"test key on a public release", strings.TrimSpace(string(testKey)), []string{"--release-kind", "public"}, []string{publish.CodeTestKeyPublic}},
	}
	// Scenario: Untagged build refuses the test key (P-15). The default go test build,
	// like release.yml's harness-gate, lacks dsh_testupdatekey, so a test-key release
	// signed with the committed test key is refused before any file is written.
	if !publish.TestUpdateKeyBuild {
		refusals = append(refusals, struct {
			name, key string
			extra     []string
			want      []string
		}{"test key in an untagged build", string(testKey), []string{"--release-kind", "test-key", "--channel", "stable"}, []string{publish.CodeTestKeyUntagged}})
	}
	for _, tc := range refusals {
		t.Setenv(publish.UpdateKeyEnv, tc.key)
		out, evidence := filepath.Join(t.TempDir(), "out"), filepath.Join(t.TempDir(), "evidence")
		var stdout, stderr strings.Builder
		code := run(t.Context(), args(out, evidence, tc.extra...), &stdout, &stderr)
		for _, w := range tc.want {
			if code != 1 || !strings.Contains(stdout.String(), w) {
				t.Errorf("%s: exit %d, want 1 naming %q:\n%s%s", tc.name, code, w, stdout.String(), stderr.String())
			}
		}
		if f := updateFiles(filepath.Dir(out)); len(f) != 0 {
			t.Errorf("%s: wrote update metadata: %q", tc.name, f)
		}
		for _, d := range []string{out, evidence} {
			if _, err := os.Stat(d); !os.IsNotExist(err) {
				t.Errorf("%s: wrote %s: %v", tc.name, d, err)
			}
		}
	}
	if calls != 0 || len(client.releases) != 0 {
		t.Fatalf("a refused release called the step %d times and created %d releases", calls, len(client.releases))
	}

	// The public release.
	t.Setenv(publish.UpdateKeyEnv, "")
	out, evidence := filepath.Join(t.TempDir(), "out"), filepath.Join(t.TempDir(), "evidence")
	var stdout, stderr strings.Builder
	if code := run(t.Context(), args(out, evidence, "--release-kind", "public"), &stdout, &stderr); code != 0 {
		t.Fatalf("public release: exit %d:\n%s%s", code, stdout.String(), stderr.String())
	}
	if calls != 0 {
		t.Errorf("the update-metadata step was called %d times for a public release", calls)
	}
	if f := updateFiles(out); len(f) != 0 {
		t.Errorf("a public release wrote update metadata: %q", f)
	}
	if len(client.releases) != 1 {
		t.Fatalf("%d releases created, want 1", len(client.releases))
	}
	for _, a := range client.releases[0].Assets {
		if a.Kind == publish.KindUpdateMetadata || slices.Contains(publish.UpdateMetadataFiles, a.Name) {
			t.Errorf("a public release attached %s", a.Name)
		}
	}
	manifest := ""
	for _, a := range client.releases[0].Assets {
		if a.Name == publish.ManifestFile {
			b, err := os.ReadFile(a.Path)
			if err != nil {
				t.Fatal(err)
			}
			manifest = string(b)
		}
	}
	if manifest == "" {
		t.Fatalf("the public release attaches no %s", publish.ManifestFile)
	}
	for _, n := range publish.UpdateMetadataFiles {
		if strings.Contains(manifest, n) {
			t.Errorf("the public release's attached-asset manifest lists %s", n)
		}
	}
	ev, err := os.ReadFile(filepath.Join(evidence, publish.ReleaseEvidenceFile))
	if err != nil || !strings.Contains(string(ev), publish.NoUpdateMetadata) {
		t.Errorf("release evidence (%v):\n%s", err, ev)
	}
}
