// Package pair passes gh's arguments as two parameters from two call sites:
// gh pr list and gh repo view are reads, and no verb mixes the two sites.
package pair

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func run(env subprocess.Env, verb, sub string) error {
	gh, _ := subprocess.Lookup("gh", env)
	return subprocess.Run(subprocess.Spec{Argv: []string{gh, verb, sub}})
}

func List(env subprocess.Env) error { return run(env, "pr", "list") }

func Repo(env subprocess.Env) error { return run(env, "repo", "view") }
