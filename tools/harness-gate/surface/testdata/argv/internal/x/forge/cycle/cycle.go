// Package cycle's ping and pong call each other, pong adding an argument: View
// starts at gh pr view, and the cycle executes gh pr view merge.
package cycle

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func ping(env subprocess.Env, args []string, n int) error {
	if n > 0 {
		return pong(env, args, n-1)
	}
	gh, _ := subprocess.Lookup("gh", env)
	return subprocess.Run(subprocess.Spec{Argv: append([]string{gh}, args...)})
}

func pong(env subprocess.Env, args []string, n int) error {
	return ping(env, append(args, "merge"), n)
}

func View(env subprocess.Env, n int) error { return ping(env, []string{"pr", "view"}, n) }
