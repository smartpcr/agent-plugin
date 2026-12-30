// Command dsh is the harness binary. It holds main only; every implementation
// package lives under src/harness/internal (RM-5), the command tree in
// internal/cli (DH-D-CLI-1).
package main

import (
	"context"
	"io"
	"log"
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/clientroute/listing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/helper"

	// The zone database is embedded so that zone names resolve the same on every
	// host, a Windows host without Go installed included (DH-T-TEMPORAL-5).
	_ "time/tzdata"
)

// version is set at release time with -ldflags "-X main.version=<v>". When empty,
// the module version recorded by the go command is used.
var version string

// exit is os.Exit; a test replaces it.
var exit = os.Exit

// hidden are the hidden modes a tagged build adds (testhook); a release build
// has none. Each serves args when they ask for it and reports its status.
var hidden []func(args []string, stdout, stderr io.Writer) (int, bool)

func main() {
	for _, serve := range hidden {
		if code, ok := serve(os.Args[1:], os.Stdout, os.Stderr); ok {
			exit(code)
			return
		}
	}
	// The sandbox launch stage (DH-D-SANDBOX-2) is the first hidden mode: it runs
	// between "start" and "confined", so nothing else of the harness runs first.
	if code, ok := launch.ServeIfAsked(os.Args[1:], os.Stderr); ok {
		exit(code)
		return
	}
	// The listing-only MCP server a signed-in client route's client starts
	// (DH-ADR-LLM-10) is a hidden mode dispatched before the command tree.
	if code, ok := listing.ServeIfAsked(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); ok {
		exit(code)
		return
	}
	// The remote world's helper (DH-D-SANDBOX-8) serves the host's ssh child over
	// its standard streams.
	if code, ok := helper.ServeIfAsked(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); ok {
		exit(code)
		return
	}
	log.SetOutput(egress.StdLog(os.Stderr))
	exit(cli.Main(context.Background(), cli.ProcessEnv(version)))
}
