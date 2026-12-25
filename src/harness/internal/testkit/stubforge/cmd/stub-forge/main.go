// Command stub-forge is the service:stubforge fixture's `gh` and `glab`: which
// of the two it is comes from its file name, its answers from the script beside
// it (see package stubforge).
package main

import (
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
)

func main() {
	exe, _ := os.Executable() // an unknown path names no program, so Serve refuses the call
	os.Exit(stubforge.Serve(exe, os.Args[1:], os.Stdout, os.Stderr))
}
