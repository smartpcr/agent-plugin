package fileref

import (
	"regexp"
	"strings"
)

// maxIgnoreBytes bounds the read of one ignore file.
const maxIgnoreBytes = 64 << 10

// rule is one line of an ignore file, relative to the directory holding it.
type rule struct {
	// base is the slash path of that directory, "." at the workspace root.
	base    string
	re      *regexp.Regexp
	negate  bool
	dirOnly bool
}

// parseIgnore reads the rules of one ignore file found in directory base, in
// the gitignore syntax: blank lines and # comments are skipped, ! re-includes,
// a trailing / matches directories only, a / elsewhere anchors the pattern to
// base, and *, ? and ** are wildcards. A line that does not compile is skipped.
func parseIgnore(base string, data []byte) []rule {
	var out []rule
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(strings.TrimRight(line, "\r"), " ")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := rule{base: base}
		if strings.HasPrefix(line, "!") {
			r.negate, line = true, line[1:]
		} else if strings.HasPrefix(line, `\`) {
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly, line = true, strings.TrimSuffix(line, "/")
		}
		anchored := strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		if line == "" {
			continue
		}
		expr := globExpr(line)
		if !anchored {
			expr = "(?:.*/)?" + expr
		}
		re, err := regexp.Compile("^" + expr + "$")
		if err != nil {
			continue
		}
		r.re = re
		out = append(out, r)
	}
	return out
}

// globExpr is the regular expression of one gitignore glob.
func globExpr(g string) string {
	var b strings.Builder
	for i := 0; i < len(g); i++ {
		switch {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "/**") && i+3 == len(g):
			b.WriteString("/.*")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i++
		case g[i] == '*':
			b.WriteString("[^/]*")
		case g[i] == '?':
			b.WriteString("[^/]")
		case g[i] == '\\' && i+1 < len(g):
			i++
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		default:
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		}
	}
	return b.String()
}

// ignored reports whether the slash path p (relative to the root; dir for a
// directory) is ignored by rules: the last rule that matches decides.
func ignored(rules []rule, p string, dir bool) bool {
	out := false
	for _, r := range rules {
		if r.dirOnly && !dir {
			continue
		}
		rel := p
		if r.base != "." {
			if !strings.HasPrefix(p, r.base+"/") {
				continue
			}
			rel = p[len(r.base)+1:]
		}
		if r.re.MatchString(rel) {
			out = !r.negate
		}
	}
	return out
}
