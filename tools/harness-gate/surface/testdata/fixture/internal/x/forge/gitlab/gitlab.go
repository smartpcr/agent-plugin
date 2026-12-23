// Package gitlab draws glab through Lookup.
package gitlab

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func View(env subprocess.Env) error {
	p, _ := subprocess.Lookup("glab", env)
	return subprocess.Run(subprocess.Spec{Argv: []string{p, "mr", "view"}})
}

func List(env subprocess.Env, labels []string) error {
	p, _ := subprocess.Lookup("glab", env)
	argv := []string{p, "mr", "list"}
	for _, l := range labels {
		argv = append(argv, "--label", l)
	}
	return subprocess.Run(subprocess.Spec{Argv: argv})
}
