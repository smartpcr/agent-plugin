// Package tool runs a program that is no code host: no verb.
package tool

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func Git(env subprocess.Env) error {
	p, _ := subprocess.Lookup("git", env)
	return subprocess.Run(subprocess.Spec{Argv: []string{p, "status"}})
}
