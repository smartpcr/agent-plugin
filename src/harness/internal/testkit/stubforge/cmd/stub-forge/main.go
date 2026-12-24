// Command stub-forge is the service:stubforge fixture's `gh` and `glab`: which
// of the two it is comes from its file name, its answers from the script beside
// it (see package stubforge).
package main

import (
	"fmt"
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "stubforge:", err)
		os.Exit(stubforge.ExitUnscripted)
	}
	os.Exit(stubforge.Serve(exe, os.Args[1:], os.Stdout, os.Stderr))
}
