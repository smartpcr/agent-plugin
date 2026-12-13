// Package cond overwrites an element of an array on one branch only: Run
// executes gh pr view when read and gh pr merge otherwise, so the element has
// two stores and neither may hide the other. Run copies its literal in whole;
// Direct stores each element through its own index, so the overwrite is a
// second direct store of a[2].
package cond

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func Run(env subprocess.Env, read bool) error {
	gh, _ := subprocess.Lookup("gh", env)
	a := [...]string{gh, "pr", "merge"}
	if read {
		a[2] = "view"
	}
	return subprocess.Run(subprocess.Spec{Argv: a[:]})
}

func Direct(env subprocess.Env, read bool) error {
	gh, _ := subprocess.Lookup("gh", env)
	var a [4]string
	a[0] = gh
	a[1] = "pr"
	a[2] = "merge"
	a[3] = "12"
	if read {
		a[2] = "view"
	}
	return subprocess.Run(subprocess.Spec{Argv: a[:]})
}
