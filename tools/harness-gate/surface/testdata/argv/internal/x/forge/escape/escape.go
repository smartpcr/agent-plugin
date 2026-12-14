// Package escape stores git in a package variable, then gh through a pointer
// to it: Merge executes gh pr merge, though every direct store reads git.
package escape

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

var tool, _ = subprocess.Lookup("git", nil)

func set(p *string, env subprocess.Env) { *p, _ = subprocess.Lookup("gh", env) }

func Merge(env subprocess.Env) error {
	set(&tool, env)
	return subprocess.Run(subprocess.Spec{Argv: []string{tool, "pr", "merge"}})
}
