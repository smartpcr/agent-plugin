package update_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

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
	_, err = verifier.Manifest(garbage, updatefeed.Sign(updatefeed.TestPrivate(), garbage))
	wantReason(t, err, update.ReasonManifest)
	_, err = verifier.Manifest(garbage, updatefeed.Sign(updatefeed.ForeignPrivate(), garbage))
	wantReason(t, err, update.ReasonSignature)
}

func TestAnEmptyTrustRootHasNoSourceAndSendsNothing(t *testing.T) {
	f := updatefeed.New(t, updatefeed.Options{})
	_, err := source(t, f).Manifest(context.Background(), update.Verifier{})
	wantReason(t, err, update.ReasonNoSource)
	if got := f.Requests(); len(got) != 0 {
		t.Fatalf("requests = %q, want none", got)
	}
}

func TestManifestFieldsAreChecked(t *testing.T) {
	for name, raw := range map[string]string{
		"no channel":   `{"version":"1.0.0","platforms":[]}`,
		"bad version":  `{"channel":"stable","version":"v1","platforms":[]}`,
		"rollout":      `{"channel":"stable","version":"1.0.0","rollout":101}`,
		"path in file": `{"channel":"stable","version":"1.0.0","platforms":[{"os":"linux","arch":"amd64","file":"../dsh","size":1,"sha256":"` + zeros + `"}]}`,
		"short digest": `{"channel":"stable","version":"1.0.0","platforms":[{"os":"linux","arch":"amd64","file":"a.tar.gz","size":1,"sha256":"00"}]}`,
		"two values":   `{"channel":"stable","version":"1.0.0"} {}`,
	} {
		if _, err := update.ParseManifest([]byte(raw)); herr.Kind(err) != update.ReasonManifest {
			t.Errorf("%s: err = %v", name, err)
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
			f := updatefeed.New(t, updatefeed.Options{Variant: tc.variant, Archives: map[string][]byte{"linux/amd64": archive}})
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
	f := updatefeed.New(t, updatefeed.Options{Variant: updatefeed.ForeignKey})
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
