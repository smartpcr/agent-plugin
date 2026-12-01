//go:build testhook

package main

import "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/logonlyrole"

// A testhook build plays the processes of the log-only hand-off scenario
// (TC-02) as a hidden mode, so a built-binary test runs them as dsh.
func init() { hidden = append(hidden, logonlyrole.ServeIfAsked) }
