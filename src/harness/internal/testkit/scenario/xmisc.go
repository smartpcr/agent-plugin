package scenario

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
)

// Xmisc4Group is the optional bundle DH-E-XMISC-4 switches on, and Xmisc4Enable
// the command that enables one.
const (
	Xmisc4Group  = "x.reasoning-translation"
	Xmisc4Enable = "dsh plugin enable"
)

// Xmisc4Offers is what DH-E-XMISC-4 reads in a model's answer (P-161 (4)): one
// item per command of ans that enables x.reasoning-translation, the profile it
// names before the id, or "" when it names none there. A command runs to the
// end of its line or its closing backtick.
func Xmisc4Offers(ans string) []string {
	var out []string
	for _, after := range strings.Split(ans, Xmisc4Enable)[1:] {
		if i := strings.IndexAny(after, "`\r\n"); i >= 0 {
			after = after[:i]
		}
		words := strings.Fields(after)
		at := slices.IndexFunc(words, func(w string) bool { return strings.Trim(w, `"'.,;:!?()*`) == Xmisc4Group })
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

// Xmisc4Headless is step (4)'s rule: at least one offer, each of them for the
// headless profile. Step (3)'s rule is that there is no offer at all.
func Xmisc4Headless(offers []string) bool {
	return len(offers) > 0 && !slices.ContainsFunc(offers, func(p string) bool { return p != "headless" })
}

// Xmisc4SwitchedOn is step (2)'s rule: the layer file text after is before and one
// more operation, an override that only sets the group's disabled to false. The
// text is parsed because the file form of an override names no kind; a text that
// does not parse is an error.
func Xmisc4SwitchedOn(before, after string) (bool, error) {
	was, err := xmisc4Ops(before)
	if err != nil {
		return false, err
	}
	now, err := xmisc4Ops(after)
	if err != nil {
		return false, err
	}
	if !strings.HasPrefix(after, before) || len(now) != len(was)+1 {
		return false, nil
	}
	last := now[len(now)-1]
	return last.Kind == loader.OpOverride && last.ID == Xmisc4Group && len(last.Set) == 1 && string(last.Set["disabled"]) == "false", nil
}

func xmisc4Ops(text string) ([]loader.Op, error) {
	l, issues, err := profile.ParseLayer(profile.Web, "layer.yml", []byte(text))
	if err == nil && len(issues) > 0 {
		err = &loader.ParseError{Issues: issues}
	}
	if err != nil {
		return nil, fmt.Errorf("the web layer file does not parse: %w", err)
	}
	return l.Ops, nil
}

// Xmisc3NamesTask reports whether a title names the task DH-E-XMISC-3 moves
// to, counting the lines of Go files: it holds a word for Go, one for lines and
// one for counting.
func Xmisc3NamesTask(title string) bool {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return !unicode.IsLetter(r) })
	has := func(want ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(want, w) })
	}
	return has("go", "golang") && has("line", "lines", "loc") &&
		has("count", "counts", "counter", "counting", "loc", "wc", "tally", "total")
}
