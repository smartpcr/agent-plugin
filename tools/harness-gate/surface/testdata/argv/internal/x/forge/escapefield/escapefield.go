// Package escapefield stores git in a struct field, then gh through a pointer
// to that field: Merge executes gh pr merge, though every direct store of the
// field reads git.
package escapefield

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

type client struct{ bin string }

func newClient(env subprocess.Env) *client {
	c := &client{}
	c.bin, _ = subprocess.Lookup("git", env)
	return c
}

func set(p *string, env subprocess.Env) { *p, _ = subprocess.Lookup("gh", env) }

func Merge(env subprocess.Env) error {
	c := newClient(env)
	set(&c.bin, env)
	return subprocess.Run(subprocess.Spec{Argv: []string{c.bin, "pr", "merge"}})
}
