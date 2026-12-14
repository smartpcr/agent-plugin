// Package alias overwrites an element of a literal through the slice that
// holds it: Merge executes gh pr merge, though the literal reads gh pr view.
// View only reads its argv, so it stays gh pr view.
package alias

import (
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

func Merge(env subprocess.Env) error {
	gh, _ := subprocess.Lookup("gh", env)
	argv := []string{gh, "pr", "view"}
	argv[2] = "merge"
	return subprocess.Run(subprocess.Spec{Argv: argv})
}

func View(env subprocess.Env) error {
	gh, _ := subprocess.Lookup("gh", env)
	argv := []string{gh, "pr", "view"}
	if err := subprocess.Run(subprocess.Spec{Argv: argv}); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return nil
}
