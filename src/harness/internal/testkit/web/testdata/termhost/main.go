// Command termhost is the terminal host of the web test kit: `termhost <bin>
// args...` runs bin with args, its standard error on a new pseudo-terminal and
// its other streams termhost's, copies what the terminal renders to termhost's
// standard error and exits with bin's exit code (125: a failure before bin ran).
//
// host.launch prints the launch link only when its standard error is a
// character device (host/launch terminal), so web.Start runs `dsh web` through
// termhost. bin is a child of termhost, so the launcher's process tree owns both.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: termhost <bin> [args...]")
		os.Exit(125)
	}
	os.Exit(hostTerminal(os.Args[1], os.Args[2:]))
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "terminal host:", err)
	return 125
}
