// Package lone's Run is its own only caller.
package lone

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func Run(env subprocess.Env, args []string, n int) error {
	if n > 0 {
		return Run(env, append(args, "merge"), n-1)
	}
	gh, _ := subprocess.Lookup("gh", env)
	return subprocess.Run(subprocess.Spec{Argv: append([]string{gh}, args...)})
}
