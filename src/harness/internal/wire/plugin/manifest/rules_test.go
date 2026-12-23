package manifest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// Each rule Check applies past the strict decode names the field it refuses:
// the version, the start command and its environment, the platform list, the
// version range, the protocol versions, the credentials, the capability
// parameters and the limits.
func TestCheckNamesTheFieldOfEachRule(t *testing.T) {
	cases := []struct {
		name, from, to, path, reason string
	}{
		{"bad version", `"version": "1.0.0"`, `"version": "one"`, "/version", plugin.ReasonManifestInvalid},
		{"unknown platform", `"title": "Hello",`, `"platforms": ["linux", "plan9"],`, "/platforms/1", plugin.ReasonManifestInvalid},
		{"bad range", `>=0.4.0`, `>=>=`, "/requires/dsh", plugin.ReasonManifestInvalid},
		{"no protocol versions", `"protocolVersions": [1],`, ``, "/protocolVersions", plugin.ReasonManifestInvalid},
		{"empty command", `"./bin/hello"`, `""`, "/run/command", plugin.ReasonManifestInvalid},
		{"command not in the directory", `"./bin/hello"`, `"./bin/missing"`, "/run/command", plugin.ReasonManifestInvalid},
		{"reserved env", `"args": ["--serve"]`, `"args": ["--serve"], "env": {"DSH_HOME": "x"}`, "/run/env/DSH_HOME", plugin.ReasonManifestInvalid},
		{"credential twice", `[{"name": "token", "env": "HELLO_TOKEN"}]`, `[{"name": "token", "env": "HELLO_TOKEN"}, {"name": "token", "env": "OTHER_TOKEN"}]`, "/credentials/1/name", plugin.ReasonManifestInvalid},
		{"credential env twice", `[{"name": "token", "env": "HELLO_TOKEN"}]`, `[{"name": "token", "env": "HELLO_TOKEN"}, {"name": "other", "env": "HELLO_TOKEN"}]`, "/credentials/1/env", plugin.ReasonManifestInvalid},
		{"capability twice", `{"name": "tools.offer", "reason": "offers greet"},`, `{"name": "tools.offer", "reason": "offers greet"}, {"name": "tools.offer"},`, "/capabilities/1", plugin.ReasonManifestInvalid},
		{"parameters on none", `{"name": "tools.offer", "reason": "offers greet"}`, `{"name": "tools.offer", "parameters": {"name": "token"}}`, "/capabilities/0/parameters", plugin.ReasonManifestInvalid},
		{"types on tools", `{"tools": ["read_file"]}`, `{"tools": ["read_file"], "types": ["message"]}`, "/capabilities/1/parameters", plugin.ReasonManifestInvalid},
		{"tool twice", `{"tools": ["read_file"]}`, `{"tools": ["read_file", "read_file"]}`, "/capabilities/1/parameters", plugin.ReasonManifestInvalid},
		{"tools on types", `{"types": ["message"]}`, `{"types": ["message"], "tools": ["read_file"]}`, "/capabilities/2/parameters", plugin.ReasonManifestInvalid},
		{"tools on name", `{"name": "token"}}`, `{"name": "token", "tools": ["read_file"]}}`, "/capabilities/3/parameters", plugin.ReasonManifestInvalid},
		{"no credential named", `{"name": "token"}}`, `{"types": []}}`, "/capabilities/3/parameters", plugin.ReasonManifestInvalid},
		{"credential not listed", `{"name": "token"}}`, `{"name": "other"}}`, "/capabilities/3/parameters", plugin.ReasonManifestInvalid},
		{"negative startup timeout", `"startupTimeout": "10s"`, `"startupTimeout": "-10s"`, "/limits/startupTimeout", plugin.ReasonManifestInvalid},
		{"negative call timeout", `"startupTimeout": "10s"`, `"startupTimeout": "10s", "callTimeout": "-1s"`, "/limits/callTimeout", plugin.ReasonManifestInvalid},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(goodManifest, c.from) {
				t.Fatalf("the good manifest has no %s", c.from)
			}
			dir := writeTree(t, map[string]string{plugin.ManifestFile: strings.Replace(goodManifest, c.from, c.to, 1), "bin/hello": "x"})
			r := Inspect(dir, testHost)
			if r.OK() || len(r.Problems) == 0 {
				t.Fatalf("accepted: %+v", r)
			}
			if p := r.Problems[0]; p.Path != c.path || p.Reason != c.reason {
				t.Fatalf("problems = %v, want %s at %s", r.Problems, c.reason, c.path)
			}
		})
	}
}

// A directory whose manifest is missing, not a regular file or over its size
// bound is refused at the manifest's path, and neither Inspect nor Copy reads
// further.
func TestTheManifestFileItselfIsChecked(t *testing.T) {
	missing := writeTree(t, map[string]string{"bin/hello": "x"})
	asDir := writeTree(t, map[string]string{filepath.ToSlash(filepath.Join(plugin.ManifestFile, "inner")): "x"})
	big := writeTree(t, map[string]string{plugin.ManifestFile: strings.Repeat(" ", plugin.MaxManifestBytes+1)})
	for name, c := range map[string]struct{ dir, reason, msg string }{
		"missing":     {missing, plugin.ReasonManifestInvalid, "no manifest"},
		"a directory": {asDir, plugin.ReasonManifestInvalid, "not a regular file"},
		"too large":   {big, plugin.ReasonTooLarge, "at most"},
	} {
		r := Inspect(c.dir, testHost)
		if r.Manifest != nil || len(r.Problems) != 1 || r.Problems[0].Reason != c.reason || r.Problems[0].Path != plugin.ManifestFile || !strings.Contains(r.Problems[0].Message, c.msg) {
			t.Errorf("%s: problems = %+v", name, r.Problems)
		}
	}
	if _, ps := Decode([]byte(strings.Repeat(" ", plugin.MaxManifestBytes+1))); len(ps) != 1 || ps[0].Reason != plugin.ReasonTooLarge {
		t.Errorf("Decode of an oversized manifest: %+v", ps)
	}
	if len(Schema()) == 0 {
		t.Error("the manifest schema is empty")
	}
	file := filepath.Join(missing, "bin", "hello")
	if r := Inspect(file, testHost); r.OK() || len(r.Problems) == 0 || !strings.Contains(r.Problems[0].Message, "not a directory") {
		t.Errorf("a file as the plugin path: %+v", r.Problems)
	}
	if err := (Report{Dir: missing}).Err(); err == nil || !strings.Contains(err.Error(), "not inspected") {
		t.Errorf("an empty report's error: %v", err)
	}
}

// Copy refuses a digest that is not one, and a source its walk refuses, before
// it writes anything under the code root.
func TestCopyRefusesBeforeWriting(t *testing.T) {
	codeRoot := filepath.Join(t.TempDir(), "code")
	if _, err := Copy(goodTree(t), codeRoot, "sha256:short"); err == nil || !strings.Contains(err.Error(), "is not a digest") {
		t.Fatalf("a malformed digest: %v", err)
	}
	if _, err := Copy(filepath.Join(t.TempDir(), "absent"), codeRoot, fixedDigest); err == nil {
		t.Fatal("a missing source was copied")
	}
	if _, err := os.Stat(codeRoot); !os.IsNotExist(err) {
		t.Fatalf("the code root was written: %v", err)
	}
	blocked := filepath.Join(goodTree(t), "lib", "data.txt", "code")
	if _, err := Copy(goodTree(t), blocked, fixedDigest); err == nil {
		t.Fatal("a code root under a file was used")
	}
}

// Copy stages the bytes and removes the staging directory when their digest is
// not the approved one; an approved copy already in place that no longer
// verifies is refused, not reused; Verify refuses a copy that is gone.
func TestCopyAndVerifyRefuseOtherBytes(t *testing.T) {
	codeRoot := filepath.Join(t.TempDir(), "code")
	other := DigestPrefix + strings.Repeat("0", 64)
	if _, err := Copy(goodTree(t), codeRoot, other); err == nil || !strings.Contains(err.Error(), "not the approved") {
		t.Fatalf("bytes of another digest: %v", err)
	}
	if ents, err := os.ReadDir(codeRoot); err != nil || len(ents) != 0 {
		t.Fatalf("the code root keeps %v (%v)", ents, err)
	}
	damaged := CodeDir(codeRoot, fixedDigest)
	if err := os.MkdirAll(damaged, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(damaged, "planted"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var pe *plugin.Error
	if _, err := Copy(goodTree(t), codeRoot, fixedDigest); !errors.As(err, &pe) || pe.Code != plugin.ReasonDigestMismatch {
		t.Fatalf("a damaged approved copy was reused: %v", err)
	}
	if err := Verify(filepath.Join(codeRoot, "gone"), fixedDigest); !errors.As(err, &pe) || pe.Code != plugin.ReasonDigestMismatch {
		t.Fatalf("Verify of a missing copy: %v", err)
	}
}

// The copy makes no file executable when the approved bytes name none: a bare
// program name runs from PATH, and a missing or invalid manifest names no
// command. Verify, which checks the mode policy where there is an exec bit,
// accepts each copy.
func TestCopyMakesNothingExecutableWithoutALocalCommand(t *testing.T) {
	for name, m := range map[string]string{
		"bare command":     strings.Replace(goodManifest, `"./bin/hello"`, `"hello"`, 1),
		"no manifest":      "",
		"invalid manifest": "{",
	} {
		files := map[string]string{"bin/hello": "#!/bin/sh\necho hello\n"}
		if m != "" {
			files[plugin.ManifestFile] = m
		}
		src := writeTree(t, files)
		d, err := Digest(src)
		if err != nil {
			t.Fatal(err)
		}
		dir, err := Copy(src, filepath.Join(t.TempDir(), "code"), d)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := Verify(dir, d); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
