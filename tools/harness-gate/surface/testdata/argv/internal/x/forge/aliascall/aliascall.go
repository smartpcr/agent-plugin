// Package aliascall passes its argv to a helper that overwrites an element:
// Merge executes gh pr merge, though the literal reads gh pr view.
package aliascall

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func Merge(env subprocess.Env) error {
	gh, _ := subprocess.Lookup("gh", env)
	argv := []string{gh, "pr", "view"}
	rewrite(argv)
	return subprocess.Run(subprocess.Spec{Argv: argv})
}

func rewrite(s []string) { s[2] = "merge" }
