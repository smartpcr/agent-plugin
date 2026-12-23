// Package github draws gh through a LookupProgram path kept in a field and an
// append helper: "pr view" is a read, "pr merge" is planted (rule 5).
package github

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

type Client struct{ gh string }

func New(env subprocess.Env) *Client {
	p, _ := subprocess.LookupProgram("gh", env)
	return &Client{gh: p.Path}
}

func (c *Client) run(args ...string) error {
	return subprocess.Run(subprocess.Spec{Argv: append([]string{c.gh}, args...)})
}

func (c *Client) View(n string) error { return c.run("pr", "view", n) }

func (c *Client) Merge(n string) error { return c.run("pr", "merge", n) }
