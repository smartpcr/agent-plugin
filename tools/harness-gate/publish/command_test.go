package publish

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// scripted is a Runner answering each command line (joined by blanks) from replies;
// a reply starting with "!" is returned as the command's error.
type scripted struct {
	replies map[string]string
	calls   []string
}

func (s *scripted) run(_ context.Context, env []string, name string, args ...string) ([]byte, error) {
	line := strings.TrimSpace(strings.Join(env, " ") + " " + name + " " + strings.Join(args, " "))
	s.calls = append(s.calls, line)
	for prefix, reply := range s.replies {
		if strings.HasPrefix(line, prefix) {
			if e, ok := strings.CutPrefix(reply, "!"); ok {
				return []byte("partial"), errors.New(e)
			}
			return []byte(reply), nil
		}
	}
	return nil, nil
}

// GHClient drives gh: published-only release lookup, tags through annotated tag
// objects, a draft-then-publish release and a delete refused on a published release.
func TestGHClient(t *testing.T) {
	r := &scripted{replies: map[string]string{
		"gh api repos/o/r/releases/tags/v1.2.3 ":      "false true\n",
		"gh api repos/o/r/releases/tags/v1.0.0 ":      "false false\n",
		"gh api repos/o/r/releases/tags/v9.9.9 ":      "!gh: Not Found (HTTP 404)",
		"gh api repos/o/r/releases/tags/v5.0.0 ":      "!gh: HTTP 500",
		"gh api repos/o/r/git/ref/tags/v1.2.3 ":       "commit aaaa",
		"gh api repos/o/r/git/ref/tags/src/go/v1.2.3": "tag bbbb",
		"gh api repos/o/r/git/tags/bbbb ":             "cccc",
		"gh api repos/o/r/git/ref/tags/v9.9.9 ":       "!HTTP 404",
		"gh api repos/o/r/git/ref/tags/v7.0.0 ":       "tree dddd",
		"gh release view dsh-acceptance-v1.2.3 ":      "true",
		"gh release view v1.2.3 ":                     "false",
		"gh release view v3.0.0 ":                     "true",
		"gh release view v4.0.0 ":                     "maybe",
		"gh release view v9.9.9 ":                     "!release not found",
		"gh release view v5.0.0 ":                     "!HTTP 500",
		"gh release download v1.2.3 ":                 "release: v1.2.3\n",
	}}
	g := GHClient{Repo: "o/r", Run: r.run}
	ctx := t.Context()
	if ok, err := g.ReleaseExists(ctx, "v1.2.3"); !ok || err != nil {
		t.Errorf("v1.2.3: %v %v", ok, err)
	}
	for _, tag := range []string{"v1.0.0", "v9.9.9"} { // only the Go sample's release; none
		if ok, err := g.ReleaseExists(ctx, tag); ok || err != nil {
			t.Errorf("%s: %v %v", tag, ok, err)
		}
	}
	if _, err := g.ReleaseExists(ctx, "v5.0.0"); err == nil {
		t.Error("HTTP 500 is not an error")
	}
	for tag, want := range map[string]string{"v1.2.3": "aaaa", "src/go/v1.2.3": "cccc", "v9.9.9": ""} {
		if at, ok, err := g.TagCommit(ctx, tag); at != want || ok != (want != "") || err != nil {
			t.Errorf("TagCommit(%s) = %q %v %v", tag, at, ok, err)
		}
	}
	if _, _, err := g.TagCommit(ctx, "v7.0.0"); err == nil {
		t.Error("a tag on a tree is not an error")
	}
	if err := g.CreateTag(ctx, "src/go/v1.2.3", "aaaa"); err != nil {
		t.Fatal(err)
	}
	manifest, sums := filepath.Join("out", "assets", ManifestFile), filepath.Join("out", "assets", ReleaseChecksumFile)
	assets := []Asset{{Name: ManifestFile, Path: manifest}, {Name: ReleaseChecksumFile, Path: sums}}
	for _, tag := range []string{"v1.2.3", "v9.9.9", "v3.0.0"} { // onto the Go sample's release; a new one; a draft left by a failed run
		if err := g.CreateRelease(ctx, Release{Tag: tag, Name: "dsh " + tag, Assets: assets}); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []Release{
		{Tag: "v1.2.3", Assets: []Asset{{Name: "other.txt", Path: manifest}}},
		{Tag: "v1.2.3", Assets: assets[1:]},
		{Tag: "v5.0.0", Assets: assets},
		{Tag: "v4.0.0", Assets: assets},
	} {
		if err := g.CreateRelease(ctx, bad); err == nil {
			t.Errorf("CreateRelease(%+v): no error", bad)
		}
	}
	if err := g.DeleteDraftRelease(ctx, "dsh-acceptance-v1.2.3"); err != nil {
		t.Fatal(err)
	}
	if err := g.DeleteDraftRelease(ctx, "v1.2.3"); err == nil || !strings.Contains(err.Error(), "never deleted") {
		t.Errorf("deleting a published release: %v", err)
	}
	for _, want := range []string{
		"gh api -X POST repos/o/r/git/refs -f ref=refs/tags/src/go/v1.2.3 -f sha=aaaa",
		"gh release upload v1.2.3 --repo o/r --clobber " + sums,
		"gh release upload v1.2.3 --repo o/r --clobber " + manifest,
		"gh release create v9.9.9 --repo o/r --verify-tag --draft --title dsh v9.9.9 --notes dsh v9.9.9: the assets, their SHA-256 and signing identity are listed in manifest.txt. " + sums + " " + manifest,
		"gh release edit v9.9.9 --repo o/r --draft=false",
		"gh release upload v3.0.0 --repo o/r --clobber " + sums,
		"gh release upload v3.0.0 --repo o/r --clobber " + manifest,
		"gh release edit v3.0.0 --repo o/r --draft=false",
		"gh release delete dsh-acceptance-v1.2.3 --repo o/r --yes",
	} {
		if !slices.Contains(r.calls, want) {
			t.Errorf("no call %q in\n%s", want, strings.Join(r.calls, "\n"))
		}
	}
	if i, j := slices.Index(r.calls, "gh release upload v1.2.3 --repo o/r --clobber "+sums), slices.Index(r.calls, "gh release upload v1.2.3 --repo o/r --clobber "+manifest); i > j {
		t.Error("the manifest was uploaded before the other assets")
	}
	if slices.Contains(r.calls, "gh release delete v1.2.3 --repo o/r --yes") {
		t.Error("the published release was deleted")
	}
	for _, never := range []string{"gh release create v3.0.0", "gh release create v1.2.3", "gh release edit v1.2.3", "gh release upload v4.0.0"} {
		if slices.ContainsFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, never) }) {
			t.Errorf("called %q: a draft is resumed, never created twice; a published release is not edited; an unknown state uploads nothing", never)
		}
	}
	if got, err := g.PublishedManifest(ctx, "v1.2.3"); err != nil || got != "release: v1.2.3\n" ||
		!slices.Contains(r.calls, "gh release download v1.2.3 --repo o/r --pattern manifest.txt --output -") {
		t.Errorf("PublishedManifest = %q, %v", got, err)
	}
}

// PyWheels runs the step-37.5 tool once per public target and for the pure wheel,
// never for macOS, and refuses output that is not the target's wheel.
func TestPyWheels(t *testing.T) {
	root, bins, out := filepath.Join("r"), filepath.Join("b"), filepath.Join("w")
	r := &scripted{replies: map[string]string{}}
	for _, plat := range wheelPlatforms() {
		target := strings.Replace(plat, "/", "_", 1)
		tag := wheelTags[target]
		if plat == "any" {
			tag = "any"
		}
		r.replies["GOWORK=off GOFLAGS= go -C "+filepath.Join(root, "src", "harness")+" run ./internal/release/pywheel/cmd/pywheel --version 1.2.3 --target "+target+" "] = "dsh_sdk-1.2.3-py3-none-" + tag + ".whl " + strings.Repeat("a", 64) + "\n"
	}
	paths, err := PyWheels(root, r.run)(t.Context(), "1.2.3", bins, out)
	if err != nil || len(paths) != 5 {
		t.Fatalf("paths %q, %v", paths, err)
	}
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{"--binary " + filepath.Join(bins, "windows_arm64", "dsh.exe"), "--binary " + filepath.Join(bins, "linux_amd64", "dsh"), "--target any --out " + out} {
		if !strings.Contains(joined, want) {
			t.Errorf("calls lack %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "darwin") || strings.Contains(r.calls[4], "--binary") {
		t.Errorf("a macOS wheel or a binary for the pure wheel:\n%s", joined)
	}
	bad := &scripted{replies: map[string]string{"GOWORK=off": "dsh_sdk-1.2.3-py3-none-macosx_13_0_arm64.whl x\n"}}
	if _, err := PyWheels(root, bad.run)(t.Context(), "1.2.3", bins, out); err == nil || !strings.Contains(err.Error(), "not a linux/amd64 wheel") {
		t.Errorf("a wrong wheel: %v", err)
	}
	fail := &scripted{replies: map[string]string{"GOWORK=off": "!exit status 1"}}
	if _, err := PyWheels(root, fail.run)(t.Context(), "1.2.3", bins, out); err == nil {
		t.Error("a failed tool run is not an error")
	}
}

// GoVulncheck checks each module the release tags; one finding fails the release.
func TestGoVulncheck(t *testing.T) {
	ok := &scripted{replies: map[string]string{"GOWORK=off": "No vulnerabilities found."}}
	if v := GoVulncheck(t.Context(), "r", ok.run); !v.Passed || len(ok.calls) != 3 || strings.Count(v.Report, "No vulnerabilities found.") != 3 {
		t.Errorf("%+v, calls %q", v, ok.calls)
	}
	found := &scripted{replies: map[string]string{"GOWORK=off GOFLAGS= go -C " + filepath.Join("r", "tools", "harness-gate") + " tool govulncheck -C " + filepath.Join("r", "src", "harness"): "!exit status 3"}}
	if v := GoVulncheck(t.Context(), "r", found.run); v.Passed || !strings.Contains(v.Summary, "src/harness: exit status 3") {
		t.Errorf("%+v", v)
	}
}

// Scenario: the publish command in a release checkout (46.4, M4-C-12): admission is
// read from the repository at the release commit before anything is built, the
// release publishes with the DH-S-46 wheel record written, and the acceptance draft
// is retired only once that record is committed with 46.4 ticked.
func TestRunRelease(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	fixture, err := os.ReadFile(filepath.Join("..", "closure", "testdata", "dhs39_closure", "closed", "DH-S-39.md"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	testGit(t, dir, "init", "-q")
	closedAt := commitFile(t, dir, "LICENSE", "MIT License\n")
	commitFile(t, dir, "src/harness/THIRD_PARTY_NOTICES.md", "# Third-party notices\n")
	s39 := closure.RecordPath(Story, acceptance.S39Stage)
	s39Text := strings.ReplaceAll(string(fixture), "0123abcd", closedAt[:8])
	commitFile(t, dir, s39, s39Text)
	s46 := closure.RecordPath(Story, S46Stage)
	commitFile(t, dir, s46, fmt.Sprintf(s46Head, "")+ReleaseWheelsHeading+"\n\nNot yet published.\n")
	noWheels := testGit(t, dir, "rev-parse", "HEAD")
	head := commitFile(t, dir, s39, s39Text+"\n"+acceptanceSection(acceptanceWheels()))

	plan := dryRun(t)
	opts := func(commit string) Options {
		return Options{Root: dir, Version: testVersion, Commit: commit, Dist: plan.Dist, Out: filepath.Join(t.TempDir(), "out")}
	}
	vuln := func(context.Context) VulnResult { return plan.Vuln }
	run := func(c *recordingClient, o Options) error {
		_, err := Step{Signer: fakeSigner{}, Client: c, Wheels: fakeWheels}.RunRelease(t.Context(), o, vuln)
		return err
	}
	for _, tc := range []struct {
		name, want string
		tags       map[string]string
		commit     string
		prepare    func()
	}{
		{"not the checkout's commit", "is at " + head + ", not the release commit", map[string]string{"v1.2.3": noWheels}, noWheels, nil},
		{"tag elsewhere", "release tag v1.2.3 points at", map[string]string{"v1.2.3": noWheels}, head, nil},
		{"dirty checkout", "has changes or files over the release commit", map[string]string{"v1.2.3": head}, head, func() {
			os.WriteFile(filepath.Join(dir, "LICENSE"), []byte("changed\n"), 0o644)
		}},
		{"untracked python source", "?? src/sdk/python/dsh_sdk/extra.py", map[string]string{"v1.2.3": head}, head, func() {
			testGit(t, dir, "checkout", "-q", "--", ".")
			os.MkdirAll(filepath.Join(dir, "src", "sdk", "python", "dsh_sdk"), 0o755)
			os.WriteFile(filepath.Join(dir, "src", "sdk", "python", "dsh_sdk", "extra.py"), []byte("x = 1\n"), 0o644)
		}},
		{"ignored python source", "src/sdk/python/dsh_sdk/local.py", map[string]string{"v1.2.3": head}, head, func() {
			os.Remove(filepath.Join(dir, "src", "sdk", "python", "dsh_sdk", "extra.py"))
			os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("local.py\n"), 0o644)
			os.WriteFile(filepath.Join(dir, "src", "sdk", "python", "dsh_sdk", "local.py"), []byte("x = 2\n"), 0o644)
		}},
		{"no acceptance wheels", "lists no acceptance wheel", map[string]string{"v1.2.3": noWheels}, noWheels, func() {
			os.RemoveAll(filepath.Join(dir, "src", "sdk"))
			testGit(t, dir, "checkout", "-q", "--", ".")
			testGit(t, dir, "checkout", "-q", noWheels)
		}},
	} {
		if tc.prepare != nil {
			tc.prepare()
		}
		c := &recordingClient{tags: tc.tags}
		if err := run(c, opts(tc.commit)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		c.assertNoCreate(t)
	}
	testGit(t, dir, "checkout", "-q", head)

	// A Python change after the closure blocks before anything is built.
	testGit(t, dir, "checkout", "-q", "-b", "py", head)
	py := commitFile(t, dir, "src/sdk/python/harness/session.py", "# changed\n")
	c := &recordingClient{tags: map[string]string{"v1.2.3": py}}
	o := opts(py)
	if err := run(c, o); err == nil || !strings.Contains(err.Error(), "step 39.20 must be rerun") {
		t.Errorf("python change: %v", err)
	}
	if _, err := os.Stat(o.Out); !os.IsNotExist(err) {
		t.Errorf("a candidate was built before admission: %v", err)
	}
	c.assertNoCreate(t)
	testGit(t, dir, "checkout", "-q", head)

	// Admitted: published, then the wheels are recorded in the working DH-S-46.
	c = &recordingClient{tags: map[string]string{"v1.2.3": head}}
	if err := run(c, opts(head)); err != nil {
		t.Fatal(err)
	}
	if len(c.releases) != 1 || c.releases[0].Commit != head || len(c.created) != 3 {
		t.Fatalf("releases %+v, tags %q", c.releases, c.created)
	}
	written, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(s46)))
	if b := CheckWheelRecords(record(t, s39, s39Text+"\n"+acceptanceSection(acceptanceWheels())), record(t, s46, string(written))); len(b) != 0 {
		t.Errorf("the recorded wheels do not check: %q", b)
	}

	// The draft stays while the record is only in the working tree; committing it with
	// 46.4 ticked retires it.
	retire := &recordingClient{exists: true}
	step := Step{Client: retire}
	if err := step.RetireDraft(t.Context(), dir, testVersion, "dsh-acceptance-v1.2.3-rc1"); err == nil || !strings.Contains(err.Error(), "46.4 cites no commit") {
		t.Errorf("uncommitted record: %v", err)
	}
	testGit(t, dir, "checkout", "-q", "-b", "tick")
	commitFile(t, dir, s46, strings.Replace(string(written), "| 46.4 |  |", "| 46.4 | `"+head[:8]+"` |", 1))
	if err := step.RetireDraft(t.Context(), dir, testVersion, "dsh-acceptance-v1.2.3-rc1"); err != nil || !slices.Equal(retire.deleted, []string{"dsh-acceptance-v1.2.3-rc1"}) {
		t.Errorf("ticked record: %v, deleted %q", err, retire.deleted)
	}
	if err := step.RetireDraft(t.Context(), t.TempDir(), testVersion, "dsh-acceptance-v1.2.3-rc1"); err == nil {
		t.Error("no repository: no error")
	}
}
