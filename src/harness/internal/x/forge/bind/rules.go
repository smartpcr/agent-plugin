package bind

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
)

// found is one change request a call is evidence of.
type found struct {
	action Action
	url    string
}

// push is a branch a call pushed.
type push struct {
	repo   forge.Repository
	branch string
}

// Verbs that take the change request they are about as their first argument.
var (
	ghNames   = []string{"view", "checkout", "diff", "checks", "comment", "edit", "review", "ready", "merge", "close", "reopen"}
	glabNames = []string{"view", "checkout", "diff", "note", "update", "approve", "merge", "close", "reopen", "rebase"}
	// switches are options that take no value. An option not listed is taken to
	// have one, so an unknown switch can hide a selector but never invent one.
	switches = []string{"--web", "-w", "--comments", "--watch", "--squash", "--rebase", "--merge", "--delete-branch", "--auto", "--admin",
		"--approve", "--request-changes", "--name-only", "--patch", "--required", "--undo", "--force", "--detach", "--yes", "-y"}
	// quiet are the git commands that print no line a rule could misread.
	quiet = []string{"add", "commit", "push", "pull", "fetch", "checkout", "switch", "rebase", "status"}
)

// read applies the rules to one call's commands and output (DH-ADR-XFORGE-4).
// ok says that the line ended with status 0. The output is read only when every
// command of the line is known to print nothing else that looks like an answer.
func read(f forge.Service, cmds []command, ok bool, output []string) (named []found, pushed []push) {
	creates, pushes, clean, tags := false, false, true, false
	for _, c := range cmds {
		switch git := gitArgs(c); {
		case c.is("gh", "pr", "create"), c.is("glab", "mr", "create"):
			creates = creates || ok && c.done
		case len(git) > 0 && git[0] == "push":
			pushes = true
			tags = tags || slices.ContainsFunc(git, func(w string) bool {
				return w == "tag" || w == "--tags" || w == "--follow-tags" || strings.Contains(w, "refs/tags/")
			})
		case len(git) > 0 && slices.Contains(quiet, git[0]), c.is("cd"):
		default:
			clean = false
			if ok && c.done {
				if u, ok := selected(f, c); ok {
					named = append(named, found{Referenced, u})
				}
			}
		}
	}
	if !clean {
		return named, nil
	}
	for _, text := range output {
		if creates {
			named = append(named, printed(f, text)...)
		}
		if pushes {
			pushed = append(pushed, pushedBranches(f, text, tags)...)
		}
	}
	return named, pushed
}

// gitArgs are c's words from its git subcommand on.
func gitArgs(c command) []string {
	if !c.is("git") {
		return nil
	}
	words := c.words[1:]
	for len(words) > 2 && (words[0] == "-C" || words[0] == "-c") {
		words = words[2:]
	}
	return words
}

// selected is the change request c names: by address, or by number with a
// literal repository. Anything else, a branch or a bare number, depends on where
// the command ran, and is not guessed.
func selected(f forge.Service, c command) (string, bool) {
	gh := c.is("gh", "pr")
	verbs := glabNames
	if gh {
		verbs = ghNames
	}
	if !gh && !c.is("glab", "mr") || len(c.words) < 4 || !slices.Contains(verbs, c.words[2]) {
		return "", false
	}
	var selector, repo string
	if gh {
		repo = c.env["GH_REPO"]
	}
	for args := c.words[3:]; len(args) > 0; args = args[1:] {
		name, value, has := strings.Cut(args[0], "=")
		switch {
		case !strings.HasPrefix(name, "-"):
			if selector == "" {
				selector = args[0]
			}
			continue
		case slices.Contains(switches, name):
			continue
		case !has && len(args) > 1:
			args = args[1:]
			value = args[0]
		}
		if name == "-R" || name == "--repo" {
			repo = value
		}
	}
	if r, ok := f.Resolve(selector); ok {
		return f.URL(r)
	}
	n, err := strconv.Atoi(strings.TrimLeft(selector, "#!"))
	if err != nil || n <= 0 || repo == "" {
		return "", false
	}
	r, ok := repository(f, gh, c.env["GH_HOST"], repo)
	if !ok {
		return "", false
	}
	return f.URL(forge.Ref{Repository: r, Number: n})
}

// repository reads the value of --repo: an address, or a path with or without
// its host.
func repository(f forge.Service, gh bool, host, repo string) (forge.Repository, bool) {
	if r, ok := f.Repository(repo); ok {
		return r, true
	}
	if first, _, _ := strings.Cut(repo, "/"); strings.Contains(first, ".") && strings.Count(repo, "/") > 1 {
		return f.Repository("https://" + repo)
	}
	switch {
	case !gh:
		host = "gitlab.com"
	case host == "":
		host = "github.com"
	}
	return f.Repository("https://" + host + "/" + repo)
}

// printed are the change requests whose address is a line of text, as
// `gh pr create` and `glab mr create` print the one they made, or the one that
// was there already.
func printed(f forge.Service, text string) []found {
	action := Created
	if strings.Contains(text, "already exists") {
		action = Referenced
	}
	var out []found
	for line := range strings.Lines(text) {
		if r, ok := f.Resolve(strings.TrimSpace(line)); ok {
			if u, ok := f.URL(r); ok {
				out = append(out, found{action, u})
			}
		}
	}
	return out
}

// pushLine is git's report of one branch pushed: new, moved forward, or forced.
// A new tag has "[new tag]" in the second place and is no branch.
var pushLine = regexp.MustCompile(`^ ([ +*]) (?:\[new branch\]|[0-9a-f]+\.\.\.?[0-9a-f]+) +\S+ -> (\S+)`)

// pushedBranches are the branches text, git's report, says were pushed. A tag
// that moved is reported like a branch that was forced, so with tags no forced
// name counts.
func pushedBranches(f forge.Service, text string, tags bool) (out []push) {
	var repo forge.Repository
	known := false
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		if to, ok := strings.CutPrefix(line, "To "); ok {
			repo, known = f.Repository(to)
			continue
		}
		m := pushLine.FindStringSubmatch(line)
		if m == nil || !known || tags && m[1] == "+" || strings.HasPrefix(m[2], "refs/") {
			continue
		}
		out = append(out, push{repo, m[2]})
	}
	return out
}
