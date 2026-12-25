// Command stub-hook is the stubhook fixture as a real hook command; its flags
// are stubhook.Options.
package main

import (
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook"
)

func main() { os.Exit(stubhook.Main()) }
