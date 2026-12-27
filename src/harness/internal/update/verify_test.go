package update_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// feedKeys are updatefeed's committed signing keys; only test files name them.
func feedKeys(t testing.TB) updatefeed.Keys {
	t.Helper()
	dir := filepath.Join("..", "testkit", "updatefeed", "testdata")
	return updatefeed.LoadKeys(t, filepath.Join(dir, "test.key"), filepath.Join(dir, "foreign.key"))
}

// source is f's channel behind an egress client under an update-check permit.
func source(t *testing.T, f *updatefeed.Feed) update.Source {
	t.Helper()
	svc := egresstest.New(t, f.Origin()).Service()
	c, err := svc.Client("update-check", permit.New(t, "update-check", f.Origin()), egress.Options{Label: "update test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Release(c) })
	return update.Source{Base: f.URL(), Client: c}
}

func wantReason(t *testing.T, err error, r herr.Reason) {
	t.Helper()
	if got := herr.Kind(err); got != r {
		t.Fatalf("error = %v (%q), want %q", err, got, r)
	}
}

var verifier = update.Verifier{Root: updatefeed.TrustRoot()}

func TestTheSignatureIsCheckedBeforeTheManifestIsParsed(t *testing.T) {
	garbage := []byte("{not json")
	_, err := verifier.Manifest(garbage, []byte("bm90IGEgc2lnbmF0dXJl"))
	wantReason(t, err, update.ReasonSignature)
	_, err = verifier.Manifest(garbage, updatefeed.Sign(feedKeys(t).Test, garbage))
	wantReason(t, err, update.ReasonManifest)
	_, err = verifier.Manifest(garbage, updatefeed.Sign(feedKeys(t).Foreign, garbage))
	wantReason(t, err, update.ReasonSignature)
}

func TestAnEmptyTrustRootHasNoSourceAndSendsNothing(t *testing.T) {
	f := updatefeed.New(t, feedKeys(t), updatefeed.Options{})
	_, err := source(t, f).Manifest(context.Background(), update.Verifier{})
	wantReason(t, err, update.ReasonNoSource)
	if got := f.Requests(); len(got) != 0 {
		t.Fatalf("requests = %q, want none", got)
	}
}

// Each manifest is the valid one with one fault, and is refused for that fault.
func TestManifestFieldsAreChecked(t *testing.T) {
	const (
		head     = `{"channel":"stable","version":"1.0.0"`
		when     = `,"publishedAt":"2026-11-18T00:00:00Z"`
		platform = `{"os":"linux","arch":"amd64","file":"a.tar.gz","size":1,"sha256":"` + zeros + `"}`
		archives = `,"platforms":[` + platform + `]`
		valid    = head + when + archives + `}`
	)
	if m, err := update.ParseManifest([]byte(valid + "\n")); err != nil || m.Version != "1.0.0" {
		t.Fatalf("the valid manifest: %+v, %v", m, err)
	}
	for name, tc := range map[string]struct{ raw, says string }{
		"no channel":           {`{"version":"1.0.0"` + when + archives + `}`, "names no channel"},
		"bad version":          {`{"channel":"stable","version":"v1"` + when + archives + `}`, "version"},
		"rollout":              {head + when + archives + `,"rollout":101}`, "rollout 101"},
		"no publishedAt":       {head + archives + `}`, "publishedAt"},
		"null publishedAt":     {head + `,"publishedAt":null` + archives + `}`, "publishedAt"},
		"bad publishedAt":      {head + `,"publishedAt":"today"` + archives + `}`, "does not parse"},
		"no platforms":         {head + when + `}`, "no platforms"},
		"empty platforms":      {head + when + `,"platforms":[]}`, "no platforms"},
		"path in file":         {strings.Replace(valid, "a.tar.gz", "../dsh", 1), "names a path"},
		"short digest":         {strings.Replace(valid, zeros, "00", 1), "SHA-256"},
		"two values":           {valid + ` {}`, "more than one value"},
		"trailing brace":       {valid + `}`, "more than one value"},
		"trailing bracket":     {valid + `]`, "more than one value"},
		"trailing non-JSON":    {valid + ` x`, "more than one value"},
		"nothing but a prefix": {head, "does not parse"},
	} {
		if _, err := update.ParseManifest([]byte(tc.raw)); herr.Kind(err) != update.ReasonManifest || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: err = %v, want %s saying %q", name, err, update.ReasonManifest, tc.says)
		}
	}
}

const zeros = "0000000000000000000000000000000000000000000000000000000000000000"

func TestNewerRefusesTheSameOrALowerVersion(t *testing.T) {
	m := update.Manifest{Version: "1.4.0"}
	for running, newer := range map[string]bool{"1.3.9": true, "1.4.0": false, "1.5.0": false, "dev": true, "": true} {
		err := m.Newer(running)
		if (err == nil) != newer {
			t.Errorf("running %q: err = %v, want newer %v", running, err, newer)
		}
		if err != nil {
			wantReason(t, err, update.ReasonNotNewer)
		}
	}
	_, err := m.For("plan9", "386")
	wantReason(t, err, update.ReasonNoPlatform)
}

func TestArchiveIsCheckedAgainstTheManifestAndTheSignedChecksums(t *testing.T) {
	archive := []byte("a release archive of some length")
	for _, tc := range []struct {
		variant updatefeed.Variant
		reason  herr.Reason
	}{
		{updatefeed.Valid, ""},
		{updatefeed.AlteredArchive, update.ReasonDigest},
	} {
		t.Run(tc.variant.String(), func(t *testing.T) {
			f := updatefeed.New(t, feedKeys(t), updatefeed.Options{Variant: tc.variant, Archives: map[string][]byte{"linux/amd64": archive}})
			src := source(t, f)
			m, err := src.Manifest(context.Background(), verifier)
			if err != nil {
				t.Fatal(err)
			}
			p, err := m.For("linux", "amd64")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			path, err := src.Archive(context.Background(), verifier, p, dir)
			if tc.reason != "" {
				wantReason(t, err, tc.reason)
				if left, _ := os.ReadDir(dir); len(left) != 0 {
					t.Fatalf("a refused archive was left in %s", dir)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(path)
			if string(got) != string(archive) || filepath.Dir(path) != dir {
				t.Fatalf("archive at %s = %q", path, got)
			}
		})
	}
}

func TestAForeignSignedFeedRefusesTheManifestAndTheChecksums(t *testing.T) {
	f := updatefeed.New(t, feedKeys(t), updatefeed.Options{Variant: updatefeed.ForeignKey})
	src := source(t, f)
	_, err := src.Manifest(context.Background(), verifier)
	wantReason(t, err, update.ReasonSignature)
	m, _ := update.ParseManifest(f.File(update.ManifestFile))
	_, err = src.Archive(context.Background(), verifier, m.Platforms[0], t.TempDir())
	wantReason(t, err, update.ReasonSignature)
	if n := f.Count(m.Platforms[0].File); n != 0 {
		t.Fatalf("the archive was requested %d times after the checksums failed", n)
	}
}

func TestChecksumLinesAreReadStrictly(t *testing.T) {
	upper := strings.Repeat("AB", 32)
	got, err := update.ParseSums([]byte(zeros + "  a.zip\r\n\r\n" + upper + " *b.tar.gz\r\n"))
	if err != nil || len(got) != 2 || got["a.zip"] != zeros || got["b.tar.gz"] != strings.ToLower(upper) {
		t.Fatalf("sums = %v, %v", got, err)
	}
	for name, line := range map[string]string{
		"a short digest": "00  a.zip", "a digest that is not hex": strings.Repeat("z", 64) + "  a.zip",
		"no name": zeros + "  ", "no separator": zeros,
	} {
		if _, err := update.ParseSums([]byte(zeros + "  ok.zip\n" + line + "\n")); herr.Kind(err) != update.ReasonManifest || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%s: err = %v, want %s naming line 2", name, err, update.ReasonManifest)
		}
	}
}

// The archive must be the one both signed files name: its size and digest the
// manifest's, and its digest the checksums' too.
func TestAnArchiveMustMatchBothSignedFiles(t *testing.T) {
	other := strings.Repeat("ab", 32)
	p := update.Platform{File: "a.zip", Size: 3, SHA256: zeros}
	if err := update.CheckArchive(p, map[string]string{"a.zip": zeros}, zeros, 3); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, listed, sum, says string
		size                    int64
	}{
		{"another size", zeros, zeros, "is 2 bytes, the manifest says 3", 2},
		{"another digest", other, other, "is not the manifest's", 3},
		{"checksums disagree with the manifest", other, zeros, "is not the one SHA256SUMS lists", 3},
	} {
		if err := update.CheckArchive(p, map[string]string{"a.zip": tc.listed}, tc.sum, tc.size); herr.Kind(err) != update.ReasonDigest || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: err = %v, want %s saying %q", tc.name, err, update.ReasonDigest, tc.says)
		}
	}
}
