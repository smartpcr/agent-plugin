// Package selfrec's run calls itself with an argument added: View starts it at
// gh pr view, and the recursion executes gh pr view merge.
package selfrec

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func run(env subprocess.Env, args []string, n int) error {
	if n > 0 {
		return run(env, append(args, "merge"), n-1)
	}
	gh, _ := subprocess.Lookup("gh", env)
	return subprocess.Run(subprocess.Spec{Argv: append([]string{gh}, args...)})
}

func View(env subprocess.Env, n int) error { return run(env, []string{"pr", "view"}, n) }
