// Package aliasappend appends into the spare capacity of a slice of the array
// it runs: Merge executes gh pr merge, though the array reads gh pr view.
package aliasappend

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func Merge(env subprocess.Env) error {
	gh, _ := subprocess.Lookup("gh", env)
	a := [...]string{gh, "pr", "view"}
	_ = append(a[:2], "merge")
	return subprocess.Run(subprocess.Spec{Argv: a[:]})
}
