package publish

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// The wheel provenance list (M4-C-12): the DH-S-39 record lists the acceptance wheels
// its 39.20 runs installed, and the release job lists each release wheel of DH-S-46
// beside the acceptance wheel of the same platform.
const (
	// AcceptanceWheelsHeading is the DH-S-39 table: | Platform | Wheel | SHA-256 |.
	AcceptanceWheelsHeading = "## Acceptance wheels"
	// ReleaseWheelsHeading is the DH-S-46 table: | Platform | Release wheel |
	// Release SHA-256 | Acceptance wheel | Acceptance SHA-256 |.
	ReleaseWheelsHeading = "## Release wheels"
)

// WheelRecord is one wheel file and its SHA-256.
type WheelRecord struct{ Platform, Name, SHA256 string }

// WheelPair is a release wheel beside the acceptance wheel of its platform; the
// acceptance half is empty when DH-S-39 records none.
type WheelPair struct {
	Platform            string
	Release, Acceptance WheelRecord
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// wheelPlatforms are the platforms that carry a wheel: the public targets and any.
func wheelPlatforms() []string { return append(slices.Clone(PublicTargets), "any") }

// AcceptanceWheels reads the acceptance wheels of the DH-S-39 record s39 (parsed with
// AcceptanceWheelsHeading); the second result lists every malformed row.
func AcceptanceWheels(s39 *closure.Record) ([]WheelRecord, []string) {
	t := s39.Extra[AcceptanceWheelsHeading]
	if t == nil || !t.Present {
		return nil, []string{fmt.Sprintf("%s has no %q section", s39.Path, AcceptanceWheelsHeading)}
	}
	var out []WheelRecord
	var bad []string
	for _, r := range t.Rows {
		w := WheelRecord{Platform: r.Get("platform"), Name: r.Get("wheel"), SHA256: strings.ToLower(r.Get("sha-256"))}
		switch {
		case WheelPlatform(w.Name) != w.Platform || !slices.Contains(wheelPlatforms(), w.Platform):
			bad = append(bad, fmt.Sprintf("%s:%d: wheel %q is not a %s wheel of a released platform", s39.Path, r.Line, w.Name, w.Platform))
		case !sha256Hex.MatchString(w.SHA256):
			bad = append(bad, fmt.Sprintf("%s:%d: %q is not a SHA-256", s39.Path, r.Line, w.SHA256))
		default:
			out = append(out, w)
		}
	}
	return out, bad
}

// pairWheels pairs each release wheel with the acceptance wheel of its platform.
func pairWheels(release []Asset, acceptance []WheelRecord) []WheelPair {
	var out []WheelPair
	for _, a := range release {
		p := WheelPair{Platform: a.Platform, Release: WheelRecord{a.Platform, a.Name, a.SHA256}}
		if i := slices.IndexFunc(acceptance, func(w WheelRecord) bool { return w.Platform == a.Platform }); i >= 0 {
			p.Acceptance = acceptance[i]
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(x, y WheelPair) int { return strings.Compare(x.Platform, y.Platform) })
	return out
}

// WheelTable is the ReleaseWheelsHeading section of the DH-S-46 record for pairs.
func WheelTable(pairs []WheelPair) string {
	var b strings.Builder
	b.WriteString(ReleaseWheelsHeading + "\n\nWritten by the release job (M4-C-12): each release wheel beside the 39.20 acceptance wheel of its platform.\n\n")
	b.WriteString("| Platform | Release wheel | Release SHA-256 | Acceptance wheel | Acceptance SHA-256 |\n| --- | --- | --- | --- | --- |\n")
	for _, p := range pairs {
		fmt.Fprintf(&b, "| %s | `%s` | `%s` | `%s` | `%s` |\n", p.Platform, p.Release.Name, p.Release.SHA256, p.Acceptance.Name, p.Acceptance.SHA256)
	}
	return b.String()
}

// RecordWheels replaces the ReleaseWheelsHeading section of the DH-S-46 record at
// path with WheelTable(pairs).
func RecordWheels(path string, pairs []WheelPair) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.SplitAfter(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == ReleaseWheelsHeading })
	if start < 0 {
		return fmt.Errorf("%s has no %q section", path, ReleaseWheelsHeading)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	section := WheelTable(pairs)
	if end < len(lines) {
		section += "\n"
	}
	out := strings.Join(lines[:start], "") + section + strings.Join(lines[end:], "")
	return os.WriteFile(path, []byte(out), 0o644)
}

// CheckWheelRecords is the "Wheel provenance recorded" check: nothing when the DH-S-46
// record s46 lists one release wheel per platform with its SHA-256 beside the
// acceptance wheel and SHA-256 the DH-S-39 record s39 holds for that platform.
func CheckWheelRecords(s39, s46 *closure.Record) []string {
	acc, out := AcceptanceWheels(s39)
	t := s46.Extra[ReleaseWheelsHeading]
	if t == nil || !t.Present {
		return append(out, fmt.Sprintf("%s has no %q section", s46.Path, ReleaseWheelsHeading))
	}
	rows := map[string]closure.Row{}
	for _, r := range t.Rows {
		plat := r.Get("platform")
		if !slices.Contains(wheelPlatforms(), plat) {
			why := "not a released platform"
			if strings.HasPrefix(plat, "darwin") {
				why = "macOS, which this release does not publish (step 46.5 waits for the macOS return stage)"
			}
			out = append(out, fmt.Sprintf("%s:%d: release wheel row for %q: %s", s46.Path, r.Line, plat, why))
			continue
		}
		if _, dup := rows[plat]; dup {
			out = append(out, fmt.Sprintf("%s:%d: a second release wheel for %s", s46.Path, r.Line, plat))
		}
		rows[plat] = r
	}
	for _, plat := range wheelPlatforms() {
		i := slices.IndexFunc(acc, func(w WheelRecord) bool { return w.Platform == plat })
		if i < 0 {
			out = append(out, fmt.Sprintf("%s: no acceptance wheel for %s", s39.Path, plat))
		}
		r, ok := rows[plat]
		if !ok {
			out = append(out, fmt.Sprintf("%s: no release wheel for %s", s46.Path, plat))
			continue
		}
		name, sha := r.Get("release wheel"), strings.ToLower(r.Get("release sha-256"))
		if WheelPlatform(name) != plat || !sha256Hex.MatchString(sha) {
			out = append(out, fmt.Sprintf("%s:%d: release wheel %q with SHA-256 %q is not a %s wheel and its digest", s46.Path, r.Line, name, sha, plat))
		}
		if i >= 0 && (r.Get("acceptance wheel") != acc[i].Name || strings.ToLower(r.Get("acceptance sha-256")) != acc[i].SHA256) {
			out = append(out, fmt.Sprintf("%s:%d: %s is listed beside acceptance wheel %q %q; DH-S-39 records %q %q",
				s46.Path, r.Line, plat, r.Get("acceptance wheel"), r.Get("acceptance sha-256"), acc[i].Name, acc[i].SHA256))
		}
	}
	return out
}
