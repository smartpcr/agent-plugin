package publish

import (
	"fmt"
	"slices"
	"strings"
)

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
	line("macOS assets: none (D-4, M4-C-11; 46.5 not run (macos-return-stage))")
	return b.String()
}
