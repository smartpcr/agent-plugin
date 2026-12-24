// Command log-request prints, as JSON, the first model request of the session
// export its one argument names (package logrequest).
package main

import (
	"os"

	_ "github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin" // declares every event type
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/logrequest"
)

func main() { os.Exit(logrequest.Main(os.Args[1:], os.Stdout, os.Stderr)) }
