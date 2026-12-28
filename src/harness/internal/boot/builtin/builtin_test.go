package builtin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/instructions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/homedir"
)

// Every family's items build into one catalogue, and each family owns only its
// own prefix.
func TestSetsBuild(t *testing.T) {
	c, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	families := map[string][]catalog.Item{
		"boot": Boot(), "host": Host(), "util": Util(),
		"session": Session(), "agent": Agent(), "jobs": Jobs(), "subagent": Subagent(), "team": Team(), "workflow": Workflow(), "llm": LLM(), "tools": Tools(),
		"fs": FS(), "sandbox": Sandbox(), "human": Human(), "tool": Tool(), "mcp": MCP(), "connector": Connector(), "lsp": LSP(), "plugin": Plugin(), "web": Web(), "program": Program(), "office": Office(), "browser": Browser(), "computer": Computer(), "x": append(X(), Speech()...), "permission": Permission(), "context": Context(), "skill": Skill(), "compact": Compact(),
		"wire": Wire(), "cli": CLI(), "storage": Storage(), "ui": UI(), "dirbrowse": Dirbrowse(), "terminal": Terminal(), "shellexec": Shellexec(),
	}
	families["translate"] = Translate()
	families["title"] = Title()
	families["x"] = append(families["x"], FeatureGuide()...)
	total := 0
	families["update"] = Update()
	for family, items := range families {
		for _, item := range items {
			if got, _, _ := strings.Cut(item.Name, "."); got != family {
				t.Fatalf("%s is listed under family %s", item.Name, family)
			}
			if _, ok := c.Resolve(item.Name); !ok {
				t.Fatalf("%s does not resolve", item.Name)
			}
		}
		total += len(items)
	}
	if len(c.Items()) != total || len(Sets()) != len(families) {
		t.Fatalf("catalogue has %d items, families %d", len(c.Items()), total)
	}
}

// K13: with agentsHome unset and no user home, context.instructions' homes
// fail with homedir.ReasonNoUserHome naming agentsHome, instead of dropping
// ~/.agents/AGENTS.md from the chain unseen.
func TestUserHomesUnknownUserHomeFails(t *testing.T) {
	noHome := func(string) (string, error) {
		return "", herr.Wrap(homedir.ReasonNoUserHome, os.ErrNotExist, "no home")
	}
	_, err := userHomes(instructions.Config{}, filepath.FromSlash("/launch"), noHome)
	if r, _ := herr.ReasonOf(err); r != homedir.ReasonNoUserHome || !strings.Contains(err.Error(), "agentsHome") {
		t.Fatalf("userHomes = %v, want %s naming agentsHome", err, homedir.ReasonNoUserHome)
	}
}

// K13: a configured agentsHome and harnessHome are kept as given, and the
// user's home is not looked up, so a launch without one still mounts.
func TestUserHomesKeepsConfiguredHomes(t *testing.T) {
	called := false
	fail := func(string) (string, error) { called = true; return "", errors.New("looked up") }
	cfg := instructions.Config{HarnessHome: filepath.FromSlash("/h"), AgentsHome: filepath.FromSlash("/a")}
	got, err := userHomes(cfg, filepath.FromSlash("/launch"), fail)
	if err != nil || called || got.HarnessHome != cfg.HarnessHome || got.AgentsHome != cfg.AgentsHome {
		t.Fatalf("userHomes = %+v, %v (looked up %v), want the configured homes kept", got, err, called)
	}
}

// K13: unset homes default to the launch's home and <user home>/.agents.
func TestUserHomesDefaults(t *testing.T) {
	user := filepath.FromSlash("/u")
	expand := func(p string) (string, error) { return filepath.Join(user, strings.TrimPrefix(p, "~/")), nil }
	got, err := userHomes(instructions.Config{}, filepath.FromSlash("/launch"), expand)
	if err != nil || got.HarnessHome != filepath.FromSlash("/launch") || got.AgentsHome != filepath.Join(user, ".agents") {
		t.Fatalf("userHomes = %+v, %v", got, err)
	}
}
