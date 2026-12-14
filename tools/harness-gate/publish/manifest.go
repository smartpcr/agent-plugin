package publish

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var publishedWheel = regexp.MustCompile(`^  (\S+) (\S+) sha256:([0-9a-f]{64}) acceptance: (\S+) sha256:([0-9a-f]{64})$`)

// PublishedWheels reads the wheel pairs of a published release manifest (render),
// which must name tag and commit: what a re-run records, since its own rebuilt
// wheels were never uploaded. A manifest with no wheel, or a wheel line without
// its acceptance wheel, is refused.
func PublishedWheels(manifest, tag, commit string) ([]WheelPair, error) {
	lines := strings.Split(strings.ReplaceAll(manifest, "\r\n", "\n"), "\n")
	if !slices.Contains(lines, "release: "+tag) || !slices.Contains(lines, "commit: "+commit) {
		return nil, fmt.Errorf("the published %s does not name release %s at commit %s", ManifestFile, tag, commit)
	}
	var pairs []WheelPair
	in := false
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "python wheels"):
			in = true
		case in && strings.HasPrefix(l, "  "):
			m := publishedWheel.FindStringSubmatch(l)
			if m == nil {
				return nil, fmt.Errorf("the published %s wheel line %q is not a release wheel beside its acceptance wheel", ManifestFile, strings.TrimSpace(l))
			}
			pairs = append(pairs, WheelPair{Platform: m[1], Release: WheelRecord{m[1], m[2], m[3]}, Acceptance: WheelRecord{m[1], m[4], m[5]}})
		default:
			in = false
		}
	}
	if len(pairs) == 0 {
		return nil, fmt.Errorf("the published %s lists no wheel", ManifestFile)
	}
	return pairs, nil
}

// samePairing refuses published wheel pairs whose platforms or acceptance wheels are
// not those of this run's candidate: the release was then published beside other
// 39.20 acceptance wheels than the DH-S-39 record at its commit lists.
func samePairing(published, candidate []WheelPair) error {
	key := func(ps []WheelPair) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.Platform+" "+p.Acceptance.Name+" "+p.Acceptance.SHA256)
		}
		slices.Sort(out)
		return out
	}
	if got, want := key(published), key(candidate); !slices.Equal(got, want) {
		return fmt.Errorf("the published %s pairs its wheels with acceptance wheels %q, not the DH-S-39 record's %q", ManifestFile, got, want)
	}
	return nil
}

// render is the release manifest: every asset of the candidate with its SHA-256, the
// three module tags on the release commit, the licence notices, the vulnerability-
// check result and each wheel; the golden of the "Release manifest complete" scenario
// (testdata/release/manifest.golden) holds its form.
func (c *Candidate) render() string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	of := func(kind string) []Asset {
		var out []Asset
		for _, a := range c.Assets {
			if a.Kind == kind {
				out = append(out, a)
			}
		}
		slices.SortFunc(out, func(x, y Asset) int { return strings.Compare(x.Platform+" "+x.Name, y.Platform+" "+y.Name) })
		return out
	}
	line("# dsh release manifest (impl.md 46.4, DH-D-TOOLCHAIN-6)")
	line("release: %s", c.Tag)
	line("commit: %s", c.Commit)
	line("module tags (one commit):")
	for _, t := range ModuleTags(c.Version) {
		line("  %s %s", t, c.Commit)
	}
	line("binaries:")
	for _, a := range of(KindArchive) {
		if id := c.Signatures[a.Platform]; id != "" {
			line("  %s %s sha256:%s dsh.exe signed by %q", a.Platform, a.Name, a.SHA256, id)
		} else {
			line("  %s %s sha256:%s", a.Platform, a.Name, a.SHA256)
		}
	}
	line("licence notices:")
	for _, a := range of(KindNotices) {
		line("  %s sha256:%s", a.Name, a.SHA256)
	}
	result := "fail"
	if c.Vuln.Passed {
		result = "pass"
	}
	line("vulnerability check: %s (%s)", result, c.Vuln.Summary)
	for _, a := range of(KindVuln) {
		line("  %s sha256:%s", a.Name, a.SHA256)
	}
	line("python wheels (D-5; beside the 39.20 acceptance wheel, M4-C-12):")
	for _, a := range of(KindWheel) {
		acc := "acceptance: none recorded"
		for _, p := range c.WheelPairs {
			if p.Platform == a.Platform && p.Acceptance.SHA256 != "" {
				acc = fmt.Sprintf("acceptance: %s sha256:%s", p.Acceptance.Name, p.Acceptance.SHA256)
			}
		}
		line("  %s %s sha256:%s %s", a.Platform, a.Name, a.SHA256, acc)
	}
	if ups := of(KindUpdateMetadata); len(ups) > 0 {
		line("update metadata (C243, release kind %s):", c.Kind)
		for _, a := range ups {
			line("  %s sha256:%s", a.Name, a.SHA256)
		}
	}
	line("macOS assets: none (D-4, M4-C-11; 46.5 not run (macos-return-stage))")
	return b.String()
}
