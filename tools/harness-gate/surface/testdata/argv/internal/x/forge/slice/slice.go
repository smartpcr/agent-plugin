// Package slice runs a bounded slice of one array: Merge executes gh pr merge
// and View gh pr view; Unknown's bound is not a constant.
package slice

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func Merge(env subprocess.Env) error {
	gh, _ := subprocess.Lookup("gh", env)
	a := [...]string{gh, "pr", "view", gh, "pr", "merge"}
	return subprocess.Run(subprocess.Spec{Argv: a[3:]})
}

func View(env subprocess.Env) error {
	gh, _ := subprocess.Lookup("gh", env)
	a := [...]string{gh, "pr", "view", gh, "pr", "merge"}
	return subprocess.Run(subprocess.Spec{Argv: a[:3]})
}

func Unknown(env subprocess.Env, i int) error {
	gh, _ := subprocess.Lookup("gh", env)
	a := [...]string{gh, "pr", "view", gh, "pr", "merge"}
	return subprocess.Run(subprocess.Spec{Argv: a[i:]})
}
