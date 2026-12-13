// Package raw names gh without a lookup: planted (rule 5, unresolved).
package raw

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"

func View() error {
	return subprocess.Run(subprocess.Spec{Argv: []string{"gh", "pr", "view"}})
}
