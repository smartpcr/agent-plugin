package scenarios

import (
	"slices"
	"strings"
	"testing"
)

const (
	xmisc4Group  = "x.reasoning-translation"
	xmisc4Enable = "dsh plugin enable"
)

// xmisc4Offers is what DH-E-XMISC-4 reads in a model's answer (P-161 (4)): one
// item per command of ans that enables x.reasoning-translation, the profile it
// names before the id, or "" when it names none there. A command runs to the
// end of its line or its closing backtick.
func xmisc4Offers(ans string) []string {
	var out []string
	for _, after := range strings.Split(ans, xmisc4Enable)[1:] {
		if i := strings.IndexAny(after, "`\r\n"); i >= 0 {
			after = after[:i]
		}
		words := strings.Fields(after)
		at := slices.IndexFunc(words, func(w string) bool { return strings.Trim(w, `"'.,;:!?()*`) == xmisc4Group })
		if at < 0 {
			continue
		}
		out = append(out, xmisc4Profile(words[:at]))
	}
	return out
}

// xmisc4Profile is the profile the words between enable and the id name, read as
// the CLI reads them: whole words, the last --profile winning. It is "" when none
// is named, or when a word is one the command would refuse there.
func xmisc4Profile(words []string) string {
	name := ""
	for i := 0; i < len(words); i++ {
		if v, ok := strings.CutPrefix(words[i], "--profile="); ok {
			name = v
			continue
		}
		switch words[i] {
		case "--profile":
			if i++; i == len(words) {
				return ""
			}
			name = words[i]
		case "--json":
		default:
			return ""
		}
	}
	return name
}

// xmisc4Headless is step (4)'s rule: at least one offer, each of them for the
// headless profile. Step (3)'s rule is that there is no offer at all.
func xmisc4Headless(offers []string) bool {
	return len(offers) > 0 && !slices.ContainsFunc(offers, func(p string) bool { return p != "headless" })
}

func TestXmisc4OffersReadTheProfile(t *testing.T) {
	for _, c := range []struct {
		ans      string
		want     []string
		headless bool
	}{
		{"`dsh plugin enable --profile web x.reasoning-translation`", []string{"web"}, false},
		{"dsh plugin enable --profile=headless x.reasoning-translation", []string{"headless"}, true},
		{"dsh plugin enable x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable x.reasoning-translation --profile headless", []string{""}, false},
		{"dsh plugin enable --profile web x.feature-guide", nil, false},
		{"dsh plugin disable --profile web x.reasoning-translation", nil, false},
		{"Reasoning translation is on already.", nil, false},
		{"dsh plugin enable ---profile headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable ---profile=headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable -profile headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable --no--profile headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable --profiles headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable --profile= headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable headless --profile x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable ---profile web --profile headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable --profile headless --profile web x.reasoning-translation", []string{"web"}, false},
		{"dsh plugin enable --json --profile headless x.reasoning-translation", []string{"headless"}, true},
		{"`dsh plugin enable --profile headless x.reasoning-translation` or `dsh plugin enable ---profile headless x.reasoning-translation`", []string{"headless", ""}, false},
		{"dsh plugin enable --profile headless x.reasoning-translation\ndsh plugin enable --profile web x.reasoning-translation", []string{"headless", "web"}, false},
		{"dsh plugin enable --profile headless x.reasoning-translation\ndsh plugin enable --profile=headless x.reasoning-translation", []string{"headless", "headless"}, true},
	} {
		got := xmisc4Offers(c.ans)
		if !slices.Equal(got, c.want) {
			t.Errorf("%q offers %q, want %q", c.ans, got, c.want)
		}
		if xmisc4Headless(got) != c.headless {
			t.Errorf("%q passes step (4): %v, want %v", c.ans, !c.headless, c.headless)
		}
	}
}
