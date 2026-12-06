package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// commandLines are the dsh command lines a page quotes: each line of a code
// block and each inline code span that starts with the word dsh.
func commandLines(page string) []string {
	var out []string
	for _, m := range fenced.FindAllStringSubmatch(page, -1) {
		for _, line := range strings.Split(m[1], "\n") {
			if line = strings.TrimSpace(line); line == "dsh" || strings.HasPrefix(line, "dsh ") {
				out = append(out, line)
			}
		}
	}
	for _, m := range inline.FindAllStringSubmatch(fenced.ReplaceAllString(page, ""), -1) {
		out = append(out, m[1])
	}
	return out
}

// parses is "" when line parses against the command catalogue doc: launcher
// options, then a profile (whose app owns every later word) or a command path,
// then that command's options and arguments. Otherwise it says why not.
func parses(doc cli.ReferenceDocument, line string) string {
	byName := map[string]cli.CommandDoc{}
	for _, c := range doc.Commands {
		byName[c.Name] = c
	}
	profiles := map[string]bool{}
	for _, p := range doc.Profiles {
		profiles[p.Name] = true
	}
	words := strings.Fields(line)
	cmd, i := byName["dsh"], 1
	option := func(c cli.CommandDoc, w string) (cli.OptionDoc, bool) {
		name, _, _ := strings.Cut(strings.TrimLeft(w, "-"), "=")
		for _, o := range c.Options {
			if (strings.HasPrefix(w, "--") && o.Name == name) || (!strings.HasPrefix(w, "--") && o.Short == name) {
				return o, true
			}
		}
		return cli.OptionDoc{}, false
	}
	for ; i < len(words); i++ {
		w := words[i]
		if strings.HasPrefix(w, "-") {
			o, ok := option(cmd, w)
			if !ok {
				return w + " is not an option of " + cmd.Name
			}
			if o.Kind != "bool" && !strings.Contains(w, "=") {
				i++
			}
			continue
		}
		if cmd.Name == "dsh" && profiles[w] {
			return ""
		}
		if next, ok := byName[cmd.Name+" "+w]; ok && slices.Contains(cmd.Commands, w) {
			cmd = next
			continue
		}
		if cmd.Name == "dsh" {
			return w + " is neither a profile nor a command"
		}
	}
	if cmd.Name == "dsh" && len(words) > 1 && !strings.HasPrefix(words[len(words)-1], "-") {
		return "no profile or command"
	}
	return ""
}

// DH-D-TOOLCHAIN-9: the operator guide has the sections install, first start,
// upgrade, uninstall and runtime prerequisites; the uninstall section keeps the
// harness home; the prerequisites name bwrap, LibreOffice, Git and PowerShell;
// the guide's first start and the safety page carry the unaudited statement
// (DH-ADR-SECURITY-12); and every dsh command line the pages quote parses
// against the generated command catalogue.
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

	doc := cli.ReferenceDoc()
	n := 0
	for name, page := range map[string]string{"operator/guide.md": guide, "safety.md": safety} {
		for _, line := range commandLines(page) {
			n++
			if why := parses(doc, line); why != "" {
				t.Errorf("%s quotes %q: %s", name, line, why)
			}
		}
	}
	if n < 10 {
		t.Errorf("the pages quote %d dsh command lines; the check is vacuous", n)
	}
}

// The command-line check refuses an unknown command, an unknown option and a
// launcher option after which nothing is launched.
func TestCommandLineCheckRefuses(t *testing.T) {
	doc := cli.ReferenceDoc()
	for _, line := range []string{"dsh web", "dsh --home /h web", "dsh sandbox status", "dsh session export 1 --out f", "dsh version", "dsh --safe web"} {
		if why := parses(doc, line); why != "" {
			t.Errorf("%q: %s", line, why)
		}
	}
	for _, line := range []string{"dsh upgrade", "dsh sandbox status --verbose", "dsh --nope web", "dsh --home /h"} {
		if parses(doc, line) == "" {
			t.Errorf("%q parses", line)
		}
	}
}
