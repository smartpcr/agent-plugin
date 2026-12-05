package product_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// docsFile is path under the repository's docs/harness tree.
func docsFile(t *testing.T, path string) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		b, err := os.ReadFile(filepath.Join(dir, "docs", "harness", filepath.FromSlash(path)))
		if err == nil {
			return string(b)
		}
		up := filepath.Dir(dir)
		if up == dir {
			t.Fatalf("docs/harness/%s not found above the test", path)
		}
		dir = up
	}
}

// section is the text of the heading that starts with head, to the next heading
// of the same or a higher level.
func section(t *testing.T, doc, head string) string {
	t.Helper()
	i := strings.Index(doc, "\n"+head)
	if i < 0 {
		t.Fatalf("no section %q", head)
	}
	level := strings.Index(head, " ")
	rest := doc[i+1+len(head):]
	end := regexp.MustCompile(`\n#{1,` + strconv.Itoa(level) + `} `).FindStringIndex(rest)
	if end == nil {
		return rest
	}
	return rest[:end[0]]
}

// rows are a markdown table's body rows, each split into trimmed cells.
func rows(text string) [][]string {
	var out [][]string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "|") || strings.HasPrefix(l, "|---") || strings.HasPrefix(l, "| #") {
			continue
		}
		cells := strings.Split(strings.Trim(l, "|"), " | ")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		out = append(out, cells)
	}
	return out
}

// answer is the class of a duty answer: Web, CLI, N/A or Dropped, from its
// first words; "" when it is none of them.
func answer(a string) string {
	a = strings.TrimLeft(a, "*")
	for _, c := range []struct{ prefix, class string }{
		{"Web", "Web"}, {"CLI", "CLI"}, {"Command line", "CLI"}, {"N/A", "N/A"}, {"Not applicable", "N/A"},
		{"Not required", "N/A"}, {"None upstream", "N/A"}, {"Dropped", "Dropped"},
	} {
		if strings.HasPrefix(a, c.prefix) {
			return c.class
		}
	}
	return ""
}

var decision = regexp.MustCompile(`ADR|^With [EX]\d+$`)

// DH-T-WEBAPP-14: every desktop duty of app-web.md §6.4 has one of the four
// answers; a dropped row names its decision; a Web or CLI row names what
// provides it; the E rows are exactly libs/electron.md §2's rows, in order, and
// each agrees with the library's answer unless it says it disagrees; the
// stated total matches the table.
func TestDesktopDuties(t *testing.T) {
	duties := section(t, docsFile(t, "areas/app-web.md"), "### 6.4 ")
	// The library's feature table is the run of rows numbered 1, 2, ... in §2.
	var lib [][]string
	for _, r := range rows(section(t, docsFile(t, "libs/electron.md"), "## 2. ")) {
		if r[0] == strconv.Itoa(len(lib)+1) {
			lib = append(lib, r)
		}
	}
	var e, x int
	for _, r := range rows(duties) {
		if len(r) != 4 {
			t.Errorf("%s: %d cells, want 4", r[0], len(r))
			continue
		}
		id, ans, by := r[0], r[2], r[3]
		class := answer(ans)
		switch {
		case class == "":
			t.Errorf("%s: answer %q is none of Web, CLI, N/A, Dropped", id, ans)
		case class == "Dropped" && !decision.MatchString(by):
			t.Errorf("%s: dropped without naming a decision: %q", id, by)
		case (class == "Web" || class == "CLI") && (by == "" || strings.EqualFold(by, "n/a")):
			t.Errorf("%s: %s names no provider", id, class)
		}
		switch {
		case id == "E"+strconv.Itoa(e+1):
			e++
			if e > len(lib) {
				t.Errorf("%s: libs/electron.md §2 has %d rows", id, len(lib))
				continue
			}
			want := answer(strings.TrimPrefix(lib[e-1][len(lib[e-1])-1], "**"))
			if want != class && !strings.Contains(ans, "Disagree") {
				t.Errorf("%s: answer %s, the library's is %s, and the row does not say it disagrees", id, class, want)
			}
		case id == "X"+strconv.Itoa(x+1):
			x++
		default:
			t.Errorf("row %q is out of sequence after E%d, X%d", id, e, x)
		}
	}
	if e != len(lib) || e != 26 {
		t.Errorf("%d E rows, libs/electron.md §2 has %d, want 26 each", e, len(lib))
	}
	if !strings.Contains(duties, "Result: "+strconv.Itoa(e+x)+" duties.") || e+x != 44 {
		t.Errorf("%d duties in the table; the stated result differs or is not 44", e+x)
	}
}
