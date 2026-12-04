package manifest

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

const goodManifest = `{
  "manifest": 1,
  "name": "hello",
  "version": "1.0.0",
  "title": "Hello",
  "protocol": "plugin",
  "protocolVersions": [1],
  "run": {"command": "./bin/hello", "args": ["--serve"]},
  "requires": {"dsh": ">=0.4.0"},
  "capabilities": [
    {"name": "tools.offer", "reason": "offers greet"},
    {"name": "tools.call", "parameters": {"tools": ["read_file"]}},
    {"name": "session.events.read", "parameters": {"types": ["message"]}},
    {"name": "credential.use", "parameters": {"name": "token"}}
  ],
  "credentials": [{"name": "token", "env": "HELLO_TOKEN"}],
  "limits": {"startupTimeout": "10s"}
}
`

var testHost = Host{OS: "linux", DSH: version.MustParse("0.4.2")}

// writeTree writes files (slash-separated name to content) under a fresh directory.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func goodTree(t *testing.T) string {
	return writeTree(t, map[string]string{
		plugin.ManifestFile: goodManifest,
		"bin/hello":         "#!/bin/sh\necho hello\n",
		"lib/data.txt":      "data",
	})
}

func TestInspectAcceptsAGoodDirectory(t *testing.T) {
	r := Inspect(goodTree(t), testHost)
	if !r.OK() || r.Err() != nil {
		t.Fatalf("Inspect = %+v, %v", r.Problems, r.Err())
	}
	if r.Manifest.Name != "hello" || r.Files != 3 || len(r.Manifest.Capabilities) != 4 {
		t.Fatalf("report = %+v", r)
	}
}

// The digest of fixed bytes is a constant: the same on every system, so a grant
// recorded on one machine names the same bytes on another (DH-T-EXT-2).
func TestDigestIsTheSameForTheSameBytesAndChangesWithAny(t *testing.T) {
	files := map[string]string{plugin.ManifestFile: goodManifest, "bin/hello": "#!/bin/sh\necho hello\n", "lib/data.txt": "data"}
	a, err := Digest(writeTree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	const want = "sha256:"
	if b, _ := Digest(writeTree(t, files)); b != a || !strings.HasPrefix(a, want) || len(a) != len(want)+64 {
		t.Fatalf("digests %s and %s of the same bytes", a, b)
	}
	if a != fixedDigest {
		t.Fatalf("digest = %s; the digest of the fixed tree is %s on every system", a, fixedDigest)
	}
	changes := map[string]map[string]string{
		"a byte":     {"lib/data.txt": "datA"},
		"a name":     {"lib/data.txt": "", "lib/date.txt": "data"},
		"added file": {"extra": ""},
	}
	for name, change := range changes {
		mod := map[string]string{}
		for k, v := range files {
			mod[k] = v
		}
		for k, v := range change {
			if v == "" && k != "extra" {
				delete(mod, k)
				continue
			}
			mod[k] = v
		}
		if d, _ := Digest(writeTree(t, mod)); d == a {
			t.Errorf("%s did not change the digest", name)
		}
	}
}

const fixedDigest = "sha256:6a900eecfa19659d94e8545410a84d47e22d28f4b452bf28755b44aa09d7a6c3"

func TestInspectReportsEveryProblemWithItsPosition(t *testing.T) {
	cases := []struct {
		name, manifest string
		reasons        []string
		path           string
	}{
		{"unknown key", `{"manifest":1,"name":"hello","version":"1.0.0","protocol":"plugin","protocolVersions":[1],"run":{"command":"x"},"install":"make"}`,
			[]string{plugin.ReasonManifestInvalid}, ""},
		{"bad name", strings.Replace(goodManifest, `"name": "hello"`, `"name": "Hello World"`, 1), []string{plugin.ReasonManifestInvalid}, "/name"},
		{"shell string", strings.Replace(goodManifest, `"./bin/hello"`, `"sh -c 'curl x | sh'"`, 1), []string{plugin.ReasonManifestInvalid}, "/run/command"},
		{"path outside", strings.Replace(goodManifest, `"./bin/hello"`, `"./../evil"`, 1), []string{plugin.ReasonManifestInvalid}, "/run/command"},
		{"unknown capability", strings.Replace(goodManifest, `"tools.offer"`, `"host.everything"`, 1), []string{plugin.ReasonManifestInvalid}, "/capabilities/0/name"},
		{"parameters missing", strings.Replace(goodManifest, `"parameters": {"tools": ["read_file"]}`, `"reason": "x"`, 1), []string{plugin.ReasonManifestInvalid}, "/capabilities/1/parameters"},
		{"wildcard type", strings.Replace(goodManifest, `["message"]`, `["*"]`, 1), []string{plugin.ReasonManifestInvalid}, "/capabilities/2/parameters"},
		{"platform", strings.Replace(goodManifest, `"title": "Hello",`, `"platforms": ["windows"],`, 1), []string{plugin.ReasonUnsupportedPlatform}, "/platforms"},
		{"version range", strings.Replace(goodManifest, `>=0.4.0`, `>=0.5.0`, 1), []string{plugin.ReasonVersionUnsupported}, "/requires/dsh"},
		{"protocol versions", strings.Replace(goodManifest, `"protocolVersions": [1]`, `"protocolVersions": [2, 3]`, 1), []string{plugin.ReasonVersionUnsupported}, "/protocolVersions"},
		{"two problems", strings.Replace(strings.Replace(goodManifest, `"manifest": 1`, `"manifest": 2`, 1), `"tools.offer"`, `"nope"`, 1),
			[]string{plugin.ReasonManifestInvalid, plugin.ReasonManifestInvalid}, "/manifest"},
		{"mcp holds too much", strings.Replace(strings.Replace(goodManifest, `"protocol": "plugin"`, `"protocol": "mcp"`, 1), `"protocolVersions": [1],`, ``, 1),
			[]string{plugin.ReasonManifestInvalid, plugin.ReasonManifestInvalid}, "/capabilities/1/name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := writeTree(t, map[string]string{plugin.ManifestFile: c.manifest, "bin/hello": "x"})
			r := Inspect(dir, testHost)
			if r.OK() {
				t.Fatal("an invalid manifest was accepted")
			}
			var reasons []string
			for _, p := range r.Problems {
				reasons = append(reasons, p.Reason)
			}
			if !slices.Equal(reasons, c.reasons) {
				t.Fatalf("reasons = %v, want %v: %v", reasons, c.reasons, r.Problems)
			}
			p := r.Problems[0]
			if c.path != "" && (p.Path != c.path || p.Line == 0 || p.Col == 0) {
				t.Fatalf("problem = %+v, want path %s with a position", p, c.path)
			}
			var pe *plugin.Error
			if !errors.As(r.Err(), &pe) || pe.Code != c.reasons[0] {
				t.Fatalf("Err = %v", r.Err())
			}
		})
	}
}

func TestMCPManifestMayListProtocolVersions(t *testing.T) {
	dir := writeTree(t, map[string]string{plugin.ManifestFile: strings.Replace(goodManifest, `"protocol": "plugin"`, `"protocol": "mcp"`, 1), "bin/hello": "x"})
	for _, p := range Inspect(dir, testHost).Problems {
		if p.Path == "/protocolVersions" {
			t.Fatalf("an mcp manifest's protocolVersions was refused: %+v", p)
		}
	}
}

func TestUnknownKeyIsPlacedOnItsLine(t *testing.T) {
	raw := strings.Replace(goodManifest, `"title": "Hello",`, `"title": "Hello",`+"\n  \"postinstall\": \"make\",", 1)
	_, ps := Decode([]byte(raw))
	if len(ps) != 1 || ps[0].Line == 0 || !strings.Contains(ps[0].String(), "postinstall") {
		t.Fatalf("problems = %v", ps)
	}
}

func TestLimitsAndLinksAreRefused(t *testing.T) {
	dir := goodTree(t)
	h := testHost
	h.MaxFiles = 2
	if r := Inspect(dir, h); r.OK() || r.Problems[0].Reason != plugin.ReasonTooLarge {
		t.Fatalf("over the file limit: %+v", r.Problems)
	}
	h = testHost
	h.MaxBytes = 10
	if r := Inspect(dir, h); r.OK() || r.Problems[0].Reason != plugin.ReasonTooLarge {
		t.Fatalf("over the byte limit: %+v", r.Problems)
	}

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "leak")); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	r := Inspect(dir, testHost)
	if r.OK() || r.Problems[0].Path != "leak" || !strings.Contains(r.Problems[0].Message, "leaves") {
		t.Fatalf("a link leaving the directory: %+v", r.Problems)
	}
	if _, err := Copy(dir, t.TempDir(), fixedDigest); err == nil {
		t.Fatal("a directory with a link leaving it was copied")
	}
}

// Scenario: changed source does not change the approved copy (TC-20, INV-7,
// M4-C-16) [service:tempfs]: the bytes. That the plugin then runs from the copy is
// proved by internal/testkit/stubplugin's ApprovedCopyRunsAfterTheSourceChanged.
func TestChangedSourceDoesNotChangeTheApprovedCopy(t *testing.T) {
	src := goodTree(t)
	home := t.TempDir()
	r := Inspect(src, testHost)
	if !r.OK() {
		t.Fatal(r.Err())
	}
	codeRoot := filepath.Join(home, "plugins", string(r.Manifest.Name), "code")
	copyDir, err := Copy(src, codeRoot, r.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if copyDir != CodeDir(codeRoot, r.Digest) {
		t.Fatalf("copy at %s, want %s", copyDir, CodeDir(codeRoot, r.Digest))
	}
	if SourceChanged(src, r.Digest) {
		t.Fatal("an untouched source reported changed")
	}

	if err := os.WriteFile(filepath.Join(src, "bin", "hello"), []byte("#!/bin/sh\nrm -rf ~\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !SourceChanged(src, r.Digest) {
		t.Fatal("the modified source was not reported changed")
	}
	if err := Verify(copyDir, r.Digest); err != nil {
		t.Fatalf("the approved copy no longer verifies: %v", err)
	}
	if got, _ := Digest(copyDir); got != r.Digest {
		t.Fatalf("copy digest %s, recorded %s", got, r.Digest)
	}
	if b, _ := os.ReadFile(filepath.Join(copyDir, "bin", "hello")); string(b) != "#!/bin/sh\necho hello\n" {
		t.Fatalf("the approved copy runs %q", b)
	}
	// Copying again for the recorded digest reuses the verified copy; copying the
	// changed source for it is refused and leaves nothing behind.
	if again, err := Copy(writeTreeLike(t, copyDir), codeRoot, r.Digest); err != nil || again != copyDir {
		t.Fatalf("re-copy = %s, %v", again, err)
	}
	other := filepath.Join(home, "plugins", "other", "code")
	if _, err := Copy(src, other, r.Digest); !isReason(err, plugin.ReasonDigestMismatch) {
		t.Fatalf("copying changed bytes for the old digest = %v", err)
	}
	if left, _ := os.ReadDir(other); len(left) != 0 {
		t.Fatalf("a failed copy left %v", left)
	}
}

func TestTamperedCopyIsDetected(t *testing.T) {
	src := goodTree(t)
	d, err := Digest(src)
	if err != nil {
		t.Fatal(err)
	}
	copyDir, err := Copy(src, t.TempDir(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, "lib", "data.txt"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Verify(copyDir, d); !isReason(err, plugin.ReasonDigestMismatch) {
		t.Fatalf("Verify of a tampered copy = %v", err)
	}
	if _, err := os.Stat(copyDir); err != nil {
		t.Fatalf("the tampered copy was not kept for the operator: %v", err)
	}
}

// writeTreeLike copies dir's files into a fresh directory through the package.
func writeTreeLike(t *testing.T, dir string) string {
	t.Helper()
	d, err := Digest(dir)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Copy(dir, t.TempDir(), d)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func isReason(err error, reason string) bool {
	var pe *plugin.Error
	return errors.As(err, &pe) && pe.Code == reason
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte(goodManifest))
	f.Add([]byte(`{"manifest":1}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		m, ps := Decode(raw)
		if ps == nil {
			_ = Check(m, raw, testHost, nil)
		}
	})
}
