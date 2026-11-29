//go:build testhook && e2e

// Command dsh-scenario-driver is the DH-E-STORE scenario driver; see package
// scenariodriver and its README.md for the verbs, output lines and exit codes.
package main

import (
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenariodriver"
)

func main() { os.Exit(scenariodriver.Main(os.Args[1:], os.Stdout, os.Stderr)) }
