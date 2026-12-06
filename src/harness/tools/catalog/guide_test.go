package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli"
)

// docs is the repository's documentation directory.
var docs = filepath.FromSlash("../../../../docs")

// unaudited is the statement of DH-ADR-SECURITY-12 (a).
const unaudited = "**The harness is unaudited.** It has had no independent security review. Its\n" +
	"sandbox, approval prompts and permission controls reduce risk and do not guarantee\n" +
	"isolation, and a command the model runs under full access acts as you."

// sections splits a Markdown page into its level-two sections by title.
func sections(page string) map[string]string {
	out := map[string]string{}
	parts := strings.Split("\n"+page, "\n## ")
	for _, p := range parts[1:] {
		title, body, _ := strings.Cut(p, "\n")
		out[title] = body
	}
	return out
}

var (
	fenced = regexp.MustCompile("(?s)```[a-z]*\n(.*?)```")
	inline = regexp.MustCompile("`(dsh(?: [^`]*)?)`")
)

// quoted is one dsh command line a page quotes. An example is a line to run: each
// line of a code block, and each inline code span that is more than a name. A
// mention only names the program, a command or a profile (`dsh`, `dsh status`,
// `dsh sandbox prepare`) and is not a line to run as written.
type quoted struct {
	line    string
	example bool
}

// commandLines are the dsh command lines a page quotes: each line of a code block
// that starts with the word dsh is an example; an inline code span that starts with
// it is a mention when names says its words name the program, a command or a
// profile, and an example otherwise.
func commandLines(page string, names map[string]bool) []quoted {
	var out []quoted
	for _, m := range fenced.FindAllStringSubmatch(page, -1) {
		for _, line := range strings.Split(m[1], "\n") {
			if line = strings.TrimSpace(line); line == "dsh" || strings.HasPrefix(line, "dsh ") {
				out = append(out, quoted{line: line, example: true})
			}
		}
	}
	for _, m := range inline.FindAllStringSubmatch(fenced.ReplaceAllString(page, ""), -1) {
		line := strings.Join(strings.Fields(m[1]), " ")
		out = append(out, quoted{line: line, example: !names[line]})
	}
	return out
}

// commandNames are the lines that only name something: dsh itself, every command
// of the published command surface and "dsh <profile>" for every built-in profile.
func commandNames() map[string]bool {
	doc := cli.ReferenceDoc()
	names := map[string]bool{}
	for _, c := range doc.Commands {
		names[c.Name] = true
	}
	for _, p := range doc.Profiles {
		names["dsh "+p.Name] = true
	}
	return names
}

// words splits a command line as a POSIX shell does for the plain lines the pages
// quote: on blanks, with '...' and "..." each one word. Any other shell syntax
// (escapes, variables, redirections, pipes) is refused, so the check never
// guesses what a line means.
func words(line string) ([]string, error) {
	if strings.ContainsAny(line, "\\$`|&;<>()*?") {
		return nil, fmt.Errorf("uses shell syntax the check does not read")
	}
	var out []string
	var cur strings.Builder
	in, quoted := rune(0), false
	for _, r := range line {
		switch {
		case in != 0 && r == in:
			in = 0
		case in != 0:
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			in, quoted = r, true
		case r == ' ' || r == '\t':
			if cur.Len() > 0 || quoted {
				out = append(out, cur.String())
			}
			cur.Reset()
			quoted = false
		default:
			cur.WriteRune(r)
		}
	}
	if in != 0 {
		return nil, fmt.Errorf("has an unclosed quote")
	}
	if cur.Len() > 0 || quoted {
		out = append(out, cur.String())
	}
	return out, nil
}

// parses is "" when q is right. An example is read by cli.Check, the parser dsh
// runs, without running it: the launcher's options and rules, then a profile (whose
// app owns every later word) or a command path with that command's options, values,
// option rules and argument count. A mention must name the program, a command or a
// profile. Otherwise parses says why not.
func parses(q quoted, names map[string]bool) string {
	if !q.example {
		if !names[q.line] {
			return "names no command or profile"
		}
		return ""
	}
	w, err := words(q.line)
	if err != nil {
		return err.Error()
	}
	if len(w) == 0 || w[0] != "dsh" {
		return "does not start with dsh"
	}
	if err := cli.Check(w[1:]); err != nil {
		return err.Error()
	}
	return ""
}

// DH-D-TOOLCHAIN-9: the operator guide has the sections install, first start,
// upgrade, uninstall and runtime prerequisites; the uninstall section keeps the
// harness home; the prerequisites name bwrap, LibreOffice, Git and PowerShell;
// the guide's first start and the safety page carry the unaudited statement
// (DH-ADR-SECURITY-12); and every dsh command line the pages quote is read by the
// parser dsh runs (cli.Check): each example parses as written, and each mention
// names the program, a command or a profile.
//
//dsh:test DH-T-TOOLCHAIN-15
func TestOperatorGuideCoversTheLifecycle(t *testing.T) {
	read := func(rel string) string {
		data, err := os.ReadFile(filepath.Join(docs, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	guide, safety := read("operator/guide.md"), read("safety.md")
	sec := sections(guide)
	for _, title := range []string{"Install", "First start", "Upgrade", "Uninstall", "Runtime prerequisites", "What replaced the desktop application"} {
		if strings.TrimSpace(sec[title]) == "" {
			t.Errorf("the operator guide has no %q section", title)
		}
	}
	if u := sec["Uninstall"]; !strings.Contains(u, "the harness home stays") || !strings.Contains(u, "does not delete the harness home") {
		t.Error("the uninstall section does not state that the harness home is kept")
	}
	for _, p := range []string{"bwrap", "LibreOffice", "Git", "PowerShell"} {
		if !strings.Contains(sec["Runtime prerequisites"], p) {
			t.Errorf("the runtime prerequisites do not name %s", p)
		}
	}
	if !strings.Contains(sec["First start"], unaudited) {
		t.Error("the guide's first start does not carry the unaudited statement")
	}
	if !strings.Contains(safety, unaudited) {
		t.Error("the safety page does not carry the unaudited statement")
	}

	names := commandNames()
	total, examples := 0, 0
	for name, page := range map[string]string{"operator/guide.md": guide, "safety.md": safety} {
		for _, q := range commandLines(page, names) {
			total++
			if q.example {
				examples++
			}
			if why := parses(q, names); why != "" {
				t.Errorf("%s quotes %q: %s", name, q.line, why)
			}
		}
	}
	if total < 10 || examples < 5 {
		t.Errorf("the pages quote %d dsh command lines, %d of them examples; the check is vacuous", total, examples)
	}
}

// The command-line check reads an example as dsh does: it refuses an unknown
// command or option, an option without its value, a missing required argument, an
// extra argument, a launcher option after which nothing runs, a launch-only option
// before a command, and a broken option rule; a mention must name a command or a
// profile; and an inline span with more than a name is an example.
func TestCommandLineCheckRefuses(t *testing.T) {
	names := commandNames()
	example := func(line string) quoted { return quoted{line: line, example: true} }
	for _, line := range []string{"dsh web", "dsh --home /h web", "dsh --home=/h web", "dsh sandbox status",
		"dsh session export 1 --out f", "dsh version", "dsh --safe web", "dsh --profile sdk --anything goes",
		"dsh headless 'run the tests' --json", "dsh help catalog commands"} {
		if why := parses(example(line), names); why != "" {
			t.Errorf("%q: %s", line, why)
		}
	}
	for _, line := range []string{"dsh upgrade", "dsh sandbox status --verbose", "dsh --nope web", "dsh --home /h",
		"dsh --home", "dsh session export", "dsh sandbox status unexpected", "dsh session export 1 --out",
		"dsh sandbox", "dsh --safe status", "dsh --version --profile web", "dsh", "dsh web 'unclosed",
		"dsh web $HOME", "dsh status | more"} {
		if parses(example(line), names) == "" {
			t.Errorf("%q parses", line)
		}
	}
	for _, line := range []string{"dsh", "dsh status", "dsh sandbox prepare", "dsh session export", "dsh web"} {
		if why := parses(quoted{line: line}, names); why != "" {
			t.Errorf("mention %q: %s", line, why)
		}
	}
	for _, line := range []string{"dsh upgrade", "dsh sandbox status unexpected", "dsh --home"} {
		if parses(quoted{line: line}, names) == "" {
			t.Errorf("mention %q is accepted", line)
		}
	}
	page := "Run `dsh status` or `dsh --home` or `dsh session export x`.\n\n```sh\ndsh sandbox status\n```\n"
	got := map[string]bool{}
	for _, q := range commandLines(page, names) {
		got[q.line] = q.example
	}
	want := map[string]bool{"dsh status": false, "dsh --home": true, "dsh session export x": true, "dsh sandbox status": true}
	if !maps.Equal(got, want) {
		t.Errorf("commandLines = %v, want %v", got, want)
	}
}
