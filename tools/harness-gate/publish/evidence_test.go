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

// An asset replaced after Prepare never publishes: a Windows archive swapped for the
// unsigned build (with or without its recorded digest updated), a tampered wheel, a
// changed notice, or a signature that no longer verifies (46.6, M4-C-16).
func TestPublishRechecksAssetBytes(t *testing.T) {
	unsigned := func(t *testing.T, c *Candidate, a *Asset, rehash bool) {
		data := zipBytes(t, "LICENSE", "MIT\n", "dsh.exe", "MZ dsh "+a.Platform)
		if err := os.WriteFile(a.Path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if rehash {
			a.SHA256 = sum(data)
		}
	}
	for _, tc := range []struct {
		name, asset, want string
		edit              func(t *testing.T, c *Candidate, a *Asset, s *Step)
	}{
		{"unsigned archive", "dsh_1.2.3_windows_amd64.zip", "the asset changed after it was prepared",
			func(t *testing.T, c *Candidate, a *Asset, _ *Step) { unsigned(t, c, a, false) }},
		{"unsigned archive, digest rewritten", "dsh_1.2.3_windows_arm64.zip", "is not the signed binary of windows/arm64",
			func(t *testing.T, c *Candidate, a *Asset, _ *Step) { unsigned(t, c, a, true) }},
		{"wheel tampered", "dsh_sdk-1.2.3-py3-none-win_amd64.whl", "the asset changed after it was prepared",
			func(t *testing.T, _ *Candidate, a *Asset, _ *Step) {
				os.WriteFile(a.Path, []byte("PK tampered"), 0o644)
			}},
		{"wheel swapped, digest rewritten", "dsh_sdk-1.2.3-py3-none-win_arm64.whl", "is not the signed binary of windows/arm64",
			func(t *testing.T, _ *Candidate, a *Asset, _ *Step) {
				data := zipBytes(t, WheelBinaryDir+"dsh.exe", "MZ dsh windows/arm64")
				os.WriteFile(a.Path, data, 0o644)
				a.SHA256 = sum(data)
			}},
		{"notice deleted", "THIRD_PARTY_NOTICES.md", "THIRD_PARTY_NOTICES.md", func(t *testing.T, _ *Candidate, a *Asset, _ *Step) { os.Remove(a.Path) }},
		{"signature no longer verifies", "dsh_1.2.3_windows_amd64.zip", "verifying dsh.exe: revoked",
			func(_ *testing.T, _ *Candidate, _ *Asset, s *Step) { s.Signer = verifyErr{} }},
		{"another signer", "dsh_1.2.3_windows_amd64.zip", "is signed by",
			func(_ *testing.T, c *Candidate, _ *Asset, _ *Step) { c.Signatures["windows/amd64"] = "CN=Someone Else" }},
		{"no signer at publish", "dsh_1.2.3_windows_amd64.zip", "no signer to verify dsh.exe",
			func(_ *testing.T, _ *Candidate, _ *Asset, s *Step) { s.Signer = nil }},
	} {
		c := &recordingClient{tags: map[string]string{}}
		s := step(c, fakeSigner{})
		cand, err := s.Prepare(t.Context(), dryRun(t))
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(cand.Assets, func(a Asset) bool { return a.Name == tc.asset })
		if i < 0 {
			t.Fatalf("%s: no asset %s", tc.name, tc.asset)
		}
		tc.edit(t, cand, &cand.Assets[i], &s)
		if err := s.Publish(t.Context(), cand); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.want)
		}
		c.assertNoCreate(t)
	}
}

type verifyErr struct{ fakeSigner }

func (verifyErr) Verify(context.Context, string) (string, error) { return "", errors.New("revoked") }

// The release carries LICENSE and THIRD_PARTY_NOTICES.md, both with content.
func TestNoticesComplete(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(p *Plan)
		want string
	}{
		{"no third-party notices", func(p *Plan) { p.Notices = []string{filepath.Join(filepath.Dir(p.Dist), "notices", "LICENSE")} }, `"THIRD_PARTY_NOTICES.md"`},
		{"no licence", func(p *Plan) {
			p.Notices = []string{filepath.Join(filepath.Dir(p.Dist), "notices", "THIRD_PARTY_NOTICES.md")}
		}, `"LICENSE"`},
		{"another file", func(p *Plan) { p.Notices = append(p.Notices, filepath.Join(p.Dist, ChecksumFile)) }, "exactly"},
		{"empty notice", func(p *Plan) {
			os.WriteFile(filepath.Join(filepath.Dir(p.Dist), "notices", "THIRD_PARTY_NOTICES.md"), []byte(" \n"), 0o644)
		}, "THIRD_PARTY_NOTICES.md is empty"},
		{"notice unreadable", func(p *Plan) { os.Remove(filepath.Join(filepath.Dir(p.Dist), "notices", "LICENSE")) }, "licence notice"},
	} {
		c := &recordingClient{tags: map[string]string{}}
		p := dryRun(t)
		tc.edit(&p)
		if _, err := step(c, fakeSigner{}).Run(t.Context(), p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.want)
		}
		c.assertNoCreate(t)
	}
}

// Each release wheel is published only beside a 39.20 acceptance wheel (M4-C-12).
func TestPublishNeedsAcceptanceWheels(t *testing.T) {
	c := &recordingClient{tags: map[string]string{}}
	p := dryRun(t)
	p.Acceptance = slices.DeleteFunc(p.Acceptance, func(w WheelRecord) bool { return w.Platform == "linux/arm64" })
	_, err := step(c, fakeSigner{}).Run(t.Context(), p)
	if err == nil || !strings.Contains(err.Error(), "has no 39.20 acceptance wheel for linux/arm64") {
		t.Errorf("err %v", err)
	}
	c.assertNoCreate(t)
}

// Prepare refuses a dist that does not match its checksums, lacks an archive or a
// binary, a failed vulnerability check, and a wheel set that is not one per platform.
func TestPrepareRefuses(t *testing.T) {
	win := filepath.Join("dist", archiveName(testVersion, "windows/amd64"))
	for _, tc := range []struct {
		name, want string
		edit       func(t *testing.T, p *Plan, s *Step)
	}{
		{"vulnerability", "no candidate is built", func(_ *testing.T, p *Plan, _ *Step) { p.Vuln.Passed = false }},
		{"no checksums", ChecksumFile, func(_ *testing.T, p *Plan, _ *Step) { os.Remove(filepath.Join(p.Dist, ChecksumFile)) }},
		{"bad checksums", `is not "<sha256>  <file>"`, func(_ *testing.T, p *Plan, _ *Step) {
			os.WriteFile(filepath.Join(p.Dist, ChecksumFile), []byte("not a checksum line\n"), 0o644)
		}},
		{"archive changed", "records", func(_ *testing.T, p *Plan, _ *Step) {
			os.WriteFile(filepath.Join(filepath.Dir(p.Dist), win), []byte("changed"), 0o644)
		}},
		{"archive missing", "linux/arm64", func(_ *testing.T, p *Plan, _ *Step) {
			os.Remove(filepath.Join(p.Dist, archiveName(testVersion, "linux/arm64")))
		}},
		{"no signer", "no signer", func(_ *testing.T, _ *Plan, s *Step) { s.Signer = nil }},
		{"no wheel builder", "no wheel builder", func(_ *testing.T, _ *Plan, s *Step) { s.Wheels = nil }},
		{"wheel builder fails", "building the wheels: boom", func(_ *testing.T, _ *Plan, s *Step) {
			s.Wheels = func(context.Context, string, string, string) ([]string, error) { return nil, errors.New("boom") }
		}},
		{"macOS wheel", "is not for a released platform", func(_ *testing.T, _ *Plan, s *Step) { s.Wheels = extraWheel("macosx_11_0_arm64") }},
		{"second wheel", "two wheels for any", func(_ *testing.T, _ *Plan, s *Step) { s.Wheels = extraWheel("any", "py2") }},
		{"missing wheel", "no wheel for linux/arm64", func(_ *testing.T, _ *Plan, s *Step) {
			s.Wheels = func(ctx context.Context, v, bin, out string) ([]string, error) {
				ps, err := fakeWheels(ctx, v, bin, out)
				return slices.DeleteFunc(ps, func(p string) bool { return strings.Contains(p, "aarch64") }), err
			}
		}},
		{"verifier names nobody", "names no identity", func(_ *testing.T, _ *Plan, s *Step) { s.Signer = anonSigner{} }},
	} {
		c := &recordingClient{tags: map[string]string{}}
		s := step(c, fakeSigner{})
		p := dryRun(t)
		tc.edit(t, &p, &s)
		if _, err := s.Run(t.Context(), p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.want)
		}
		c.assertNoCreate(t)
	}
}

type anonSigner struct{ fakeSigner }

func (anonSigner) Verify(context.Context, string) (string, error) { return "", nil }

// extraWheel adds one more wheel, named with the given tag (and python tag), to the
// fixture wheels.
func extraWheel(tag string, py ...string) func(context.Context, string, string, string) ([]string, error) {
	return func(ctx context.Context, v, bin, out string) ([]string, error) {
		ps, err := fakeWheels(ctx, v, bin, out)
		p := filepath.Join(out, "dsh_sdk-"+v+"-"+strings.Join(append(py, "py3"), ".")+"-none-"+tag+".whl")
		return append(ps, p), errors.Join(err, os.WriteFile(p, []byte("PK"), 0o644))
	}
}

// A client error stops publication where it happens; nothing after it is called.
func TestPublishClientErrors(t *testing.T) {
	for _, method := range []string{"ReleaseExists", "TagCommit", "CreateTag", "CreateRelease"} {
		c := &recordingClient{tags: map[string]string{}, fail: method}
		if _, err := step(c, fakeSigner{}).Run(t.Context(), dryRun(t)); err == nil || !strings.Contains(err.Error(), method+" failed") {
			t.Errorf("%s: err %v", method, err)
		}
		if len(c.releases) != 0 {
			t.Errorf("%s: a release was created", method)
		}
	}
	// A module tag already on the release commit is kept, not recreated.
	var log strings.Builder
	c := &recordingClient{tags: map[string]string{"src/go/v1.2.3": testCommit}}
	s := step(c, fakeSigner{})
	s.Log = &log
	if _, err := s.Run(t.Context(), dryRun(t)); err != nil {
		t.Fatal(err)
	}
	if len(c.created) != 2 || !strings.Contains(log.String(), "published v1.2.3") {
		t.Errorf("created %q, log %q", c.created, log.String())
	}
}

func TestWheelPlatform(t *testing.T) {
	for name, want := range map[string]string{
		"dsh_sdk-1-py3-none-any.whl":                        "any",
		"dsh_sdk-1-py3-none-win_amd64.whl":                  "windows/amd64",
		"dsh_sdk-1-py3-none-win_arm64.whl":                  "windows/arm64",
		"dsh_sdk-1-py3-none-manylinux_2_17_aarch64.whl":     "linux/arm64",
		"dsh_sdk-1-py3-none-musllinux_1_1_x86_64.whl":       "linux/amd64",
		"dsh_sdk-1-py3-none-macosx_11_0_arm64.whl":          "darwin/arm64",
		"dsh_sdk-1-py3-none-win32.whl":                      "",
		"dsh_sdk-1-py3-none-freebsd_14_x86_64.whl":          "",
		"dsh_sdk-1-py3-none-manylinux_2_17_riscv64.whl":     "",
		"dsh_sdk-1-py3-none-manylinux_2_17_x86_64.tar.gz":   "",
		"dsh_sdk-1-py3-none-manylinux2014_x86_64.whl":       "linux/amd64",
		"dsh_sdk-1-py3-none-macosx_10_9_universal2_x86.whl": "",
	} {
		if got := WheelPlatform(name); got != want {
			t.Errorf("WheelPlatform(%q) = %q, want %q", name, got, want)
		}
	}
}

// record parses text as an evidence record with the wheel sections.
func record(t *testing.T, path, text string) *closure.Record {
	t.Helper()
	rec, err := closure.ParseDocument(path, strings.NewReader(text), AcceptanceWheelsHeading, ReleaseWheelsHeading)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func acceptanceSection(ws []WheelRecord) string {
	var b strings.Builder
	b.WriteString(AcceptanceWheelsHeading + "\n\n| Platform | Wheel | SHA-256 |\n| --- | --- | --- |\n")
	for _, w := range ws {
		fmt.Fprintf(&b, "| %s | `%s` | `%s` |\n", w.Platform, w.Name, w.SHA256)
	}
	return b.String()
}

const s46Head = "# DH-S-46\n\n## Steps\n\n| Step | Commit |\n| --- | --- |\n| 46.4 | %s |\n\n"

// Scenario: Wheel provenance recorded -- the release job writes each release wheel
// beside the 39.20 acceptance wheel of its platform into DH-S-46 (golden
// testdata/release/wheels.golden), the check then passes, and any drift is named.
func TestWheelProvenanceRecorded(t *testing.T) {
	c := &recordingClient{tags: map[string]string{}}
	p := dryRun(t)
	s39 := record(t, "DH-S-39.md", "# DH-S-39\n\n"+acceptanceSection(p.Acceptance))
	acc, bad := AcceptanceWheels(s39)
	if len(bad) != 0 || !slices.Equal(acc, p.Acceptance) {
		t.Fatalf("acceptance wheels %v, malformed %q", acc, bad)
	}
	cand, err := step(c, fakeSigner{}).Run(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "DH-S-46.md")
	os.WriteFile(path, []byte(fmt.Sprintf(s46Head, "`0123abcd`")+ReleaseWheelsHeading+"\n\nNot yet published.\n\n## Results\n\nkept\n"), 0o644)
	if err := RecordWheels(path, cand.WheelPairs); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	golden := filepath.Join("testdata", "release", "wheels.golden")
	if *update && os.Getenv("CI") == "" {
		os.WriteFile(golden, data, 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("DH-S-46 differs from %s:\n%s", golden, data)
	}
	s46 := record(t, path, string(data))
	if b := CheckWheelRecords(s39, s46); len(b) != 0 {
		t.Errorf("blockers %q, want none", b)
	}

	// Drift: another acceptance digest, a missing and a duplicated release row, a
	// malformed acceptance row, and an absent section are each named.
	drift := strings.Replace(string(data), p.Acceptance[0].SHA256, strings.Repeat("0", 64), 1)
	if got := strings.Join(CheckWheelRecords(s39, record(t, "DH-S-46.md", drift)), "\n"); !strings.Contains(got, p.Acceptance[0].Platform+" is listed beside acceptance wheel") {
		t.Errorf("acceptance digest drift: blockers %q", got)
	}
	lines := strings.Split(drift, "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "| linux/arm64 ") })
	j := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "| windows/amd64 ") })
	lines[i] = lines[j]
	got := strings.Join(CheckWheelRecords(record(t, "DH-S-39.md", "# DH-S-39\n\n"+acceptanceSection(append(p.Acceptance[1:], WheelRecord{"linux/amd64", "x.whl", "zz"}))),
		record(t, "DH-S-46.md", strings.Join(lines, "\n"))), "\n")
	for _, want := range []string{"a second release wheel for windows/amd64", "no release wheel for linux/arm64", "no acceptance wheel for " + p.Acceptance[0].Platform,
		`wheel "x.whl" is not a linux/amd64 wheel`} {
		if !strings.Contains(got, want) {
			t.Errorf("blockers %q lack %q", got, want)
		}
	}
	got = strings.Join(CheckWheelRecords(s39, record(t, "DH-S-46.md", strings.Replace(string(data), "`"+cand.WheelPairs[0].Release.SHA256+"`", "`nope`", 1))), "\n")
	if !strings.Contains(got, "is not a "+cand.WheelPairs[0].Platform+" wheel and its digest") {
		t.Errorf("blockers %q", got)
	}
	got = strings.Join(CheckWheelRecords(record(t, "a", "# a\n"), record(t, "b", "# b\n")), "\n")
	if !strings.Contains(got, `a has no "## Acceptance wheels" section`) || !strings.Contains(got, `b has no "## Release wheels" section`) {
		t.Errorf("blockers %q", got)
	}
	// Every required row valid plus an unexpected macOS or unknown-platform row fails.
	for row, want := range map[string]string{
		"| darwin/arm64 | `dsh_sdk-1.2.3-py3-none-macosx_11_0_arm64.whl` | `" + strings.Repeat("a", 64) + "` | `` | `` |": `"darwin/arm64": macOS`,
		"| freebsd/amd64 | `x.whl` | `nope` | `` | `` |":                                                                  `"freebsd/amd64": not a released platform`,
	} {
		extra := strings.Replace(string(data), "\n\n## Results", "\n"+row+"\n\n## Results", 1)
		if got := strings.Join(CheckWheelRecords(s39, record(t, "DH-S-46.md", extra)), "\n"); !strings.Contains(got, want) {
			t.Errorf("extra row %q: blockers %q, want %q", row, got, want)
		}
	}
	if err := RecordWheels(filepath.Join(t.TempDir(), "none.md"), nil); err == nil {
		t.Error("RecordWheels wrote a missing record")
	}
	os.WriteFile(path, []byte("# DH-S-46\n"), 0o644)
	if err := RecordWheels(path, nil); err == nil || !strings.Contains(err.Error(), "no \"## Release wheels\" section") {
		t.Errorf("err %v", err)
	}
}

// The committed DH-S-39 and DH-S-46 records carry the wheel sections the release job
// fills in; until DH-S-39 closes and 46.4 runs, the check names what is missing.
func TestCommittedWheelSections(t *testing.T) {
	read := func(stage string) *closure.Record {
		rel := closure.RecordPath("harness:DSH-M4", stage)
		data, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return record(t, rel, string(data))
	}
	s39, s46 := read(acceptance.S39Stage), read("DH-S-46")
	for _, r := range []struct {
		rec *closure.Record
		h   string
	}{{s39, AcceptanceWheelsHeading}, {s46, ReleaseWheelsHeading}} {
		if tb := r.rec.Extra[r.h]; tb == nil || !tb.Present {
			t.Errorf("%s has no %q section", r.rec.Path, r.h)
		}
	}
	if acc, _ := AcceptanceWheels(s39); len(acc) == 0 {
		if b := CheckWheelRecords(s39, s46); len(b) == 0 {
			t.Error("the wheel check passes with no acceptance wheel recorded")
		}
	}
}

// The acceptance draft is deleted only after 46.4 is ticked: the release exists, the
// 46.4 row cites its commit and the wheel pairing is recorded (M4-C-12).
func TestRetireAcceptanceDraft(t *testing.T) {
	p := dryRun(t)
	s39 := record(t, "DH-S-39.md", "# DH-S-39\n\n"+acceptanceSection(p.Acceptance))
	cand, err := step(&recordingClient{tags: map[string]string{}}, fakeSigner{}).Run(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	ticked := record(t, "DH-S-46.md", fmt.Sprintf(s46Head, "`0123abcd`")+WheelTable(cand.WheelPairs))
	const draft = "dsh-acceptance-v1.2.3-rc1"
	for _, tc := range []struct {
		name, draft, fail, want string
		exists                  bool
		s46                     *closure.Record
	}{
		{"not a draft tag", "v1.2.3", "", "is not an acceptance-wheel draft tag", true, ticked},
		{"46.4 not ticked", draft, "", "46.4 cites no commit", true, record(t, "DH-S-46.md", fmt.Sprintf(s46Head, "")+WheelTable(cand.WheelPairs))},
		{"wheels not recorded", draft, "", "no release wheel for windows/arm64", true, record(t, "DH-S-46.md", fmt.Sprintf(s46Head, "0123abcd")+WheelTable(cand.WheelPairs[:4]))},
		{"macOS wheel recorded", draft, "", `"darwin/arm64": macOS`, true, record(t, "DH-S-46.md", fmt.Sprintf(s46Head, "0123abcd")+
			WheelTable(append(slices.Clone(cand.WheelPairs), WheelPair{Platform: "darwin/arm64", Release: WheelRecord{"darwin/arm64", "dsh_sdk-1.2.3-py3-none-macosx_11_0_arm64.whl", strings.Repeat("a", 64)}})))},
		{"release missing", draft, "", "release v1.2.3 is not published", false, ticked},
		{"lookup fails", draft, "ReleaseExists", "ReleaseExists failed", true, ticked},
		{"delete fails", draft, "DeleteDraftRelease", "deleting draft", true, ticked},
		{"retired", draft, "", "", true, ticked},
	} {
		c := &recordingClient{exists: tc.exists, fail: tc.fail}
		err := step(c, fakeSigner{}).RetireAcceptanceDraft(t.Context(), "v1.2.3", tc.draft, s39, tc.s46)
		switch {
		case tc.want == "" && (err != nil || !slices.Equal(c.deleted, []string{draft})):
			t.Errorf("%s: err %v, deleted %q", tc.name, err, c.deleted)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || len(c.deleted) != 0):
			t.Errorf("%s: err %v, deleted %q; want %q and no deletion", tc.name, err, c.deleted, tc.want)
		}
	}
}

// git runs git in dir for a test repository.
func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitFile(t *testing.T, dir, path, text string) string {
	t.Helper()
	if err := writeFile(filepath.Join(dir, filepath.FromSlash(path)), []byte(text)); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "add", "--", path)
	testGit(t, dir, "commit", "-q", "-m", path)
	return testGit(t, dir, "rev-parse", "HEAD")
}

// Scenario: Python change after S39 blocks publication, read from repository history
// and the committed DH-S-39 record (ReadProvenance): a change to the Python client
// after the closure blocks until both 39.20 lanes rerun at a later commit; a failed
// or unrun 39.20 row blocks through the closure check.
func TestReadProvenance(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	fixture, err := os.ReadFile(filepath.Join("..", "closure", "testdata", "dhs39_closure", "closed", "DH-S-39.md"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	testGit(t, dir, "init", "-q")
	closedAt := commitFile(t, dir, "README.md", "dsh\n")
	commitFile(t, dir, "src/sdk/python/harness/session.py", "# changed\n")
	rerun := commitFile(t, dir, "docs/guide.md", "guide\n")
	release := commitFile(t, dir, "tools/harness-gate/publish/signtool.go", "package publish\n")
	s39Path := closure.RecordPath(Story, acceptance.S39Stage)
	recordText := func(edit func(line string) string) string {
		var lines []string
		for _, l := range strings.Split(strings.ReplaceAll(string(fixture), "0123abcd", closedAt[:8]), "\n") {
			lines = append(lines, edit(l))
		}
		return strings.Join(lines, "\n")
	}
	// commitRecord commits the edited record and returns the commit, the release.
	commitRecord := func(edit func(line string) string) string { return commitFile(t, dir, s39Path, recordText(edit)) }
	rerunOn := func(lane string) func(string) string {
		return func(l string) string {
			if strings.Contains(l, "| 39.20 |") && strings.Contains(l, lane) {
				return strings.ReplaceAll(l, closedAt[:8], rerun[:8])
			}
			return l
		}
	}
	for _, tc := range []struct {
		name string
		edit func(string) string
		want string // "" when allowed
	}{
		{"no rerun", func(l string) string { return l }, "src/sdk/python/harness/session.py"},
		{"one lane rerun", rerunOn("Windows"), "step 39.20 must be rerun"},
		{"both lanes rerun", rerunOn("|"), ""},
		{"rerun failed", func(l string) string {
			if l = rerunOn("|")(l); strings.Contains(l, "DH-E-PYSDK-2 | 39.20 | Windows") {
				return strings.Replace(l, "| pass |", "| fail |", 1)
			}
			return l
		}, "does not close"},
	} {
		p, err := ReadProvenance(dir, commitRecord(tc.edit))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		err = p.Check()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v, want allowed", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "39.20")):
			t.Errorf("%s: %v, want blocked naming %q and step 39.20", tc.name, err, tc.want)
		}
	}
	allowed := commitRecord(rerunOn("|"))
	if p, _ := ReadProvenance(dir, allowed); len(p.After) < 3 || !slices.Equal(p.After[0].Paths, []string{"src/sdk/python/harness/session.py"}) || p.After[len(p.After)-1].SHA != allowed {
		t.Errorf("commits after the closure: %+v", p.After)
	}

	// The record is read as committed at the release commit: an uncommitted edit of the
	// working tree does not admit a blocked release, and a release commit that holds no
	// record (an earlier revision) is refused.
	blocked := commitRecord(func(l string) string { return l })
	if err := writeFile(filepath.Join(dir, filepath.FromSlash(s39Path)), []byte(recordText(rerunOn("|")))); err != nil {
		t.Fatal(err)
	}
	if p, err := ReadProvenance(dir, blocked); err != nil || p.Check() == nil {
		t.Errorf("uncommitted rerun rows admitted the release: %v", err)
	}
	if _, err := ReadProvenance(dir, release); err == nil || !strings.Contains(err.Error(), "is not committed at "+release) {
		t.Errorf("release commit without the record: %v", err)
	}
	if p, err := ReadProvenance(dir, allowed); err != nil || p.Check() != nil {
		t.Errorf("the committed rerun at %s: %v", allowed, err)
	}

	// A closure commit the release does not descend from, or no repository, is an error.
	testGit(t, dir, "checkout", "-q", "--", s39Path)
	testGit(t, dir, "checkout", "-q", "-b", "side", closedAt)
	side := commitFile(t, dir, "side.txt", "x\n")
	testGit(t, dir, "checkout", "-q", "-")
	unrelated := commitRecord(func(l string) string { return strings.ReplaceAll(l, closedAt[:8], side[:8]) })
	if _, err := ReadProvenance(dir, unrelated); err == nil || !strings.Contains(err.Error(), "is not in the history of the release commit") {
		t.Errorf("side branch: %v", err)
	}
	if _, err := ReadProvenance(t.TempDir(), release); err == nil {
		t.Error("no record: no error")
	}
}

// fakeRun records signtool and PowerShell calls and answers Verify's query.
type fakeRun struct {
	calls  []string
	status string
	thumb  string
	fail   string
	raw    string // PowerShell's answer verbatim, when set
}

func (f *fakeRun) run(_ context.Context, env []string, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.TrimSpace(strings.Join(env, " ")+" "+name+" "+strings.Join(args, " ")))
	if f.fail != "" && slices.Contains(args, f.fail) {
		return nil, errors.New(f.fail + " failed")
	}
	if name == "powershell" && f.raw != "" {
		return []byte(f.raw), nil
	}
	if name == "powershell" {
		return []byte(f.status + "|CN=smartpcr, O=smartpcr|" + f.thumb + "\r\n"), nil
	}
	return nil, nil
}

// SignTool signs with the pinned certificate, a SHA-256 digest and a timestamp, and
// accepts only a Valid signature by that certificate (46.6, DH-ADR-ELECTRONBUILDER-3).
func TestSignTool(t *testing.T) {
	const thumb = "00112233445566778899aabbccddeeff00112233"
	f := &fakeRun{status: "Valid", thumb: strings.ToUpper(thumb)}
	s := SignTool{Thumbprint: thumb, TimestampURL: "https://timestamp.example.com", Run: f.run}
	if err := s.Sign(t.Context(), `C:\out\dsh.exe`); err != nil {
		t.Fatal(err)
	}
	id, err := s.Verify(t.Context(), `C:\out\dsh.exe`)
	if err != nil || id != "CN=smartpcr, O=smartpcr (thumbprint "+strings.ToUpper(thumb)+")" {
		t.Errorf("Verify: %q, %v", id, err)
	}
	want := []string{
		`signtool sign /sha1 ` + thumb + ` /fd sha256 /tr https://timestamp.example.com /td sha256 C:\out\dsh.exe`,
		`signtool verify /pa C:\out\dsh.exe`,
		`DSH_SIGNED_FILE=C:\out\dsh.exe powershell -NoProfile -NonInteractive -Command ` + verifyScript,
	}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls\n%q\nwant\n%q", f.calls, want)
	}
	for _, tc := range []struct {
		name string
		s    SignTool
		f    fakeRun
		want string
	}{
		{"no certificate", SignTool{TimestampURL: s.TimestampURL}, fakeRun{status: "Valid", thumb: thumb}, "no code-signing certificate thumbprint"},
		{"plain-http timestamp", SignTool{Thumbprint: thumb, TimestampURL: "http://ts.example.com"}, fakeRun{status: "Valid", thumb: thumb}, "is not an https URL"},
		{"not signed", s, fakeRun{status: "NotSigned", thumb: ""}, "reports NotSigned, not Valid"},
		{"other certificate", s, fakeRun{status: "Valid", thumb: strings.Repeat("9", 40)}, "not the release certificate"},
		{"signtool verify fails", s, fakeRun{fail: "/pa"}, "/pa failed"},
		{"powershell fails", s, fakeRun{fail: "-NoProfile"}, "-NoProfile failed"},
		{"unreadable answer", s, fakeRun{raw: "garbage"}, "printed"},
	} {
		f := tc.f
		tc.s.Run = f.run
		if _, err := tc.s.Verify(t.Context(), "dsh.exe"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.want)
		}
	}
	if err := (SignTool{}).Sign(t.Context(), "dsh.exe"); err == nil {
		t.Error("signed with no certificate")
	}
	// The real runner reports a tool that cannot run.
	s = SignTool{Tool: filepath.Join(t.TempDir(), "no-signtool"), Thumbprint: thumb, TimestampURL: "https://ts.example.com"}
	if err := s.Sign(t.Context(), "dsh.exe"); err == nil || !strings.Contains(err.Error(), "sign") {
		t.Errorf("missing signtool: %v", err)
	}
}
