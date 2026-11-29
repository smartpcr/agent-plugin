//go:build e2e

// Command claude-standin is the recorded-line player of package standin as a
// program (K23): a test builds it with `go build -tags e2e` and names its
// absolute path as the program of a claude-code route item, with the STANDIN_*
// settings in the item's env. No release build carries the tag.
package main

import (
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
)

func main() { os.Exit(standin.Main()) }
