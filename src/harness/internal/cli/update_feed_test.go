package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

func releaseFeed(t *testing.T, v updatefeed.Variant, version string) *updatefeed.Feed {
	t.Helper()
	archive, err := updatefeed.Archive(runtime.GOOS, []byte("new program"))
	if err != nil {
		t.Fatal(err)
	}
	return updatefeed.New(t, feedKeys(t), updatefeed.Options{Version: version, Variant: v,
		Archives: map[string][]byte{runtime.GOOS + "/" + runtime.GOARCH: archive}})
}

// The feed is named before the first request, and a verified release replaces
// the one program file.
func TestUpdateNamesTheFeedThenSwapsTheProgram(t *testing.T) {
	f := releaseFeed(t, updatefeed.Valid, "2.0.0")
	r := dispatchUpdate(t, f.Origin(), "--yes")
	if r.status != output.OK {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	if !strings.HasPrefix(r.stderr, "dsh update: reading "+f.URL()+"\n") {
		t.Fatalf("stderr = %q; want the feed named first", r.stderr)
	}
	if got, _ := os.ReadFile(r.exe); string(got) != "new program" {
		t.Fatalf("program = %q", got)
	}
	if got, _ := os.ReadFile(r.exe + ".previous"); string(got) != "old program" {
		t.Fatalf("previous = %q", got)
	}
	if !strings.Contains(r.stdout, "keeps 1.0.0 until it is restarted") {
		t.Fatalf("stdout = %q", r.stdout)
	}
}

// Scenario "Tampered or foreign-key manifests refused" (in process; the built
// binary's run is TestTheBuiltProgramRefusesAnUnverifiedRelease): each exits
// non-zero naming the failed check, and the program is unchanged.
func TestUpdateRefusesAnUnverifiedRelease(t *testing.T) {
	for _, tc := range []struct {
		v      updatefeed.Variant
		reason string
	}{
		{updatefeed.Tampered, string(update.ReasonSignature)},
		{updatefeed.ForeignKey, string(update.ReasonSignature)},
		{updatefeed.AlteredArchive, string(update.ReasonDigest)},
	} {
		t.Run(tc.v.String(), func(t *testing.T) {
			r := dispatchUpdate(t, releaseFeed(t, tc.v, "2.0.0").Origin(), "--yes", "--json")
			if r.status != output.Failed || !strings.Contains(r.stdout, tc.reason) {
				t.Fatalf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
			}
			if fileSum(t, r.exe) != oldProgramSum {
				t.Fatal("the program changed")
			}
		})
	}
}

func TestUpdateCheckOnlyReadsTheManifest(t *testing.T) {
	f := releaseFeed(t, updatefeed.Valid, "2.0.0")
	r := dispatchUpdate(t, f.Origin(), "--check")
	if r.status != output.OK || !strings.Contains(r.stdout, "dsh 2.0.0 is available") || fileSum(t, r.exe) != oldProgramSum {
		t.Fatalf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
	}
	if got := f.Requests(); !slices.Equal(got, []string{update.ManifestFile, update.ManifestSigFile}) {
		t.Fatalf("requests = %q", got)
	}
}

func TestUpdateWhenCurrentChangesNothing(t *testing.T) {
	r := dispatchUpdate(t, releaseFeed(t, updatefeed.Valid, "1.0.0").Origin(), "--yes")
	if r.status != output.OK || !strings.Contains(r.stdout, "up to date") || fileSum(t, r.exe) != oldProgramSum {
		t.Fatalf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
	}
}

// Without --yes and without a terminal nobody can say yes: nothing is
// downloaded and nothing changes.
func TestUpdateWithoutATerminalOrYesIsDeclined(t *testing.T) {
	f := releaseFeed(t, updatefeed.Valid, "2.0.0")
	r := dispatchUpdate(t, f.Origin())
	if r.status != output.Cancelled || !strings.Contains(r.stderr, "pass --yes") || fileSum(t, r.exe) != oldProgramSum {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	if f.Count(update.SumsFile) != 0 {
		t.Fatalf("requests = %q; want no archive", f.Requests())
	}
}

func TestUpdateWithoutAFeedHasNoSource(t *testing.T) {
	r := dispatchUpdate(t, "")
	if r.status != output.Unavailable || !strings.Contains(r.stderr, "no update source") {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
}

// --yes does not get past a missing or unusable feed, and the refusal says
// which of the two it is.
func TestUpdateYesNamesWhatIsWrongWithTheFeed(t *testing.T) {
	for feed, want := range map[string]string{
		"":                    FeedEnv + " is not set",
		"file:///srv/updates": `update source "file:///srv/updates/stable" is not an http(s) address`,
	} {
		r := dispatchUpdate(t, feed, "--yes")
		if r.status != output.Unavailable || !strings.Contains(r.stderr, want) || fileSum(t, r.exe) != oldProgramSum {
			t.Fatalf("feed %q: status %d, stderr %q", feed, r.status, r.stderr)
		}
	}
}

// A channel the feed does not have, and a release with no build for this
// platform, are refused before an archive is asked for.
func TestUpdateRefusesAFeedWithNothingForThisProgram(t *testing.T) {
	stable := releaseFeed(t, updatefeed.Valid, "2.0.0")
	if r := dispatchUpdate(t, stable.Origin(), "--channel", "nightly", "--yes"); r.status == output.OK || fileSum(t, r.exe) != oldProgramSum {
		t.Errorf("no such channel: status %d, stderr %q", r.status, r.stderr)
	}
	other := updatefeed.New(t, feedKeys(t), updatefeed.Options{Version: "2.0.0", Archives: map[string][]byte{"plan9/mips": []byte("archive")}})
	r := dispatchUpdate(t, other.Origin(), "--yes")
	if r.status == output.OK || !strings.Contains(r.stderr, runtime.GOOS+"/"+runtime.GOARCH) || fileSum(t, r.exe) != oldProgramSum {
		t.Errorf("no build for this platform: status %d, stderr %q", r.status, r.stderr)
	}
	if stable.Count(update.SumsFile)+other.Count(update.SumsFile) != 0 {
		t.Errorf("requests = %q and %q; want no archive", stable.Requests(), other.Requests())
	}
}

// A program a package manager installed is left to it: nothing is downloaded.
func TestUpdateRefusesAProgramAPackageManagerOwns(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "Cellar", "dsh")
	if err := os.Mkdir(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("old program"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := releaseFeed(t, updatefeed.Valid, "2.0.0")
	r := dispatchUpdateOf(t, exe, feedRoot(), reportsVersion("2.0.0"), f.Origin(), "--yes", "--json")
	if r.status == output.OK || !strings.Contains(r.stdout, string(update.ReasonNotOwned)) || fileSum(t, exe) != oldProgramSum {
		t.Fatalf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
	}
	if f.Count(update.SumsFile) != 0 {
		t.Fatalf("requests = %q; want no archive", f.Requests())
	}
}

// The program file is the running one unless the environment names another.
func TestUpdateCheckNamesTheRunningProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := dispatchUpdateOf(t, "", feedRoot(), nil, releaseFeed(t, updatefeed.Valid, "2.0.0").Origin(), "--check", "--json")
	var doc updateDoc
	if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil || r.status != output.OK || doc.Program != self || doc.Result != "available" {
		t.Fatalf("status %d, %v, stdout %q; want program %q", r.status, err, r.stdout, self)
	}
}

// The new program runs before it replaces the old one: a file that does not
// run, or reports another version than the release, is refused and the old
// program stays.
func TestUpdateRefusesANewProgramThatFailsItsProbe(t *testing.T) {
	for name, probe := range map[string]func(context.Context, string) (string, error){
		"not a program": nil,
		"wrong version": reportsVersion("1.9.0"),
	} {
		t.Run(name, func(t *testing.T) {
			r := dispatchUpdateProbed(t, probe, releaseFeed(t, updatefeed.Valid, "2.0.0").Origin(), "--yes", "--json")
			if r.status == output.OK || !strings.Contains(r.stdout, string(update.ReasonSwap)) {
				t.Fatalf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
			}
			if fileSum(t, r.exe) != oldProgramSum {
				t.Fatal("the program changed")
			}
			if _, err := os.Stat(r.exe + ".previous"); !os.IsNotExist(err) {
				t.Fatalf("previous left: %v", err)
			}
		})
	}
}

// --channel chooses the feed's channel directory, and the hint names it.
func TestUpdateReadsTheChannelAskedFor(t *testing.T) {
	f := updatefeed.New(t, feedKeys(t), updatefeed.Options{Channel: "nightly", Version: "2.0.0"})
	r := dispatchUpdate(t, f.Origin(), "--channel", "nightly", "--check")
	if r.status != output.OK || !strings.Contains(r.stdout, "run `dsh update --channel nightly` to install it") {
		t.Fatalf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
	}
	if !strings.HasPrefix(r.stderr, "dsh update: reading "+f.URL()+"\n") {
		t.Fatalf("stderr = %q; want the nightly feed named", r.stderr)
	}
	if got := f.Requests(); !slices.Equal(got, []string{update.ManifestFile, update.ManifestSigFile}) {
		t.Fatalf("requests = %q", got)
	}
	if r := dispatchUpdate(t, f.Origin(), "--channel", "beta", "--check"); r.status != output.Usage {
		t.Fatalf("--channel beta: status %d, stderr %q; want a usage error", r.status, r.stderr)
	}
}

// A release signed for one channel and served as another is refused before it
// is offered or its archive is read.
func TestUpdateRefusesAReleaseOfAnotherChannel(t *testing.T) {
	for _, tc := range []struct{ asked, named string }{{"stable", "nightly"}, {"nightly", "stable"}} {
		for _, mode := range []string{"--check", "--yes"} {
			t.Run(tc.asked+" "+mode, func(t *testing.T) {
				f := updatefeed.New(t, feedKeys(t), updatefeed.Options{Channel: tc.asked, ManifestChannel: tc.named, Version: "2.0.0"})
				r := dispatchUpdate(t, f.Origin(), "--channel", tc.asked, mode, "--json")
				if r.status != output.Failed || !strings.Contains(r.stdout, string(update.ReasonManifest)) || strings.Contains(r.stdout, `"available"`) {
					t.Fatalf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
				}
				if fileSum(t, r.exe) != oldProgramSum || f.Count(update.SumsFile) != 0 {
					t.Fatalf("requests = %q; want no archive and the program unchanged", f.Requests())
				}
			})
		}
	}
}
