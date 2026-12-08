package updatefeed_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// The committed key files are pairs, and the public test key is the one the
// dsh_testupdatekey build compiles in (read as source, so the check runs in an
// untagged test run too).
func TestKeyPairsMatchAndTheTaggedBuildTrustsTheTestKey(t *testing.T) {
	if !bytes.Equal(updatefeed.TestPrivate().Public().(ed25519.PublicKey), updatefeed.TestPublic()) {
		t.Fatal("testdata/test.key and test.pub are not a pair")
	}
	if !bytes.Equal(updatefeed.ForeignPrivate().Public().(ed25519.PublicKey), updatefeed.ForeignPublic()) {
		t.Fatal("testdata/foreign.key and foreign.pub are not a pair")
	}
	if bytes.Equal(updatefeed.TestPublic(), updatefeed.ForeignPublic()) {
		t.Fatal("the foreign key is the test key")
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "update", "key_testupdatekey.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `"`+hex.EncodeToString(updatefeed.TestPublic())+`"`) {
		t.Fatal("internal/update/key_testupdatekey.go does not compile in testdata/test.pub")
	}
	// DH-E-ELECTRONUPDATER-1 restates the key and the file names (a scenario
	// imports only the standard library and the scenario helpers).
	scn, err := os.ReadFile(filepath.Join("..", "scenarios", "updater_check_scenario_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`"` + hex.EncodeToString(updatefeed.TestPublic()) + `"`, `"` + update.ManifestFile + `"`, `"` + update.ManifestSigFile + `"`} {
		if !strings.Contains(string(scn), w) {
			t.Errorf("the updater scenario does not restate %s", w)
		}
	}
}

func TestVariantsVerifyOnlyWhenValid(t *testing.T) {
	v := update.Verifier{Root: updatefeed.TrustRoot()}
	for _, tc := range []struct {
		variant  updatefeed.Variant
		manifest bool
		sums     bool
	}{
		{updatefeed.Valid, true, true},
		{updatefeed.Tampered, false, true},
		{updatefeed.ForeignKey, false, false},
		{updatefeed.AlteredArchive, true, true},
	} {
		t.Run(tc.variant.String(), func(t *testing.T) {
			files, err := updatefeed.Build(updatefeed.Options{Channel: "stable", Version: "2.0.0", Variant: tc.variant,
				Archives: map[string][]byte{"linux/amd64": []byte("archive bytes")}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := update.ParseManifest(files[update.ManifestFile]); err != nil {
				t.Fatalf("the served manifest must still parse: %v", err)
			}
			_, err = v.Manifest(files[update.ManifestFile], files[update.ManifestSigFile])
			if (err == nil) != tc.manifest {
				t.Fatalf("manifest verifies = %v, want %v", err, tc.manifest)
			}
			_, err = v.Sums(files[update.SumsFile], files[update.SumsSigFile])
			if (err == nil) != tc.sums {
				t.Fatalf("SHA256SUMS verifies = %v, want %v", err, tc.sums)
			}
			name := updatefeed.ArchiveName("2.0.0", "linux", "amd64")
			if altered := !bytes.Equal(files[name], []byte("archive bytes")); altered != (tc.variant == updatefeed.AlteredArchive) {
				t.Fatalf("archive altered = %v", altered)
			}
		})
	}
}

func TestFeedServesItsFilesAndRecordsRequests(t *testing.T) {
	f := updatefeed.New(t, updatefeed.Options{})
	for _, name := range []string{update.ManifestFile, update.ManifestSigFile, "nothing-here"} {
		resp, err := http.Get(f.URL() + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if want := name != "nothing-here"; (resp.StatusCode == http.StatusOK) != want {
			t.Fatalf("%s: %s", name, resp.Status)
		}
		if resp.StatusCode == http.StatusOK && !bytes.Equal(body, f.File(name)) {
			t.Fatalf("%s served other bytes", name)
		}
	}
	if got := f.Requests(); len(got) != 3 || got[0] != update.ManifestFile || f.Count(update.ManifestSigFile) != 1 {
		t.Fatalf("requests = %q", got)
	}
	if !strings.HasPrefix(f.URL(), f.Origin()) {
		t.Fatalf("URL %s is not under origin %s", f.URL(), f.Origin())
	}
	m, err := update.ParseManifest(f.File(update.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.For(runtime.GOOS, runtime.GOARCH); err != nil {
		t.Fatalf("the default feed offers the running platform: %v", err)
	}
}

func TestArchiveIsZipOnWindowsAndTarGzElsewhere(t *testing.T) {
	zip, err := updatefeed.Archive("windows", []byte("exe"))
	if err != nil || !bytes.HasPrefix(zip, []byte("PK")) {
		t.Fatalf("windows archive = %q, %v", zip[:min(4, len(zip))], err)
	}
	tgz, err := updatefeed.Archive("linux", []byte("elf"))
	if err != nil || !bytes.HasPrefix(tgz, []byte{0x1f, 0x8b}) {
		t.Fatalf("linux archive = %v", err)
	}
	if updatefeed.ArchiveName("1.2.3", "windows", "amd64") != "dsh_1.2.3_windows_amd64.zip" ||
		updatefeed.ArchiveName("1.2.3", "linux", "arm64") != "dsh_1.2.3_linux_arm64.tar.gz" {
		t.Fatal("archive names differ from publish/candidate.go")
	}
}
