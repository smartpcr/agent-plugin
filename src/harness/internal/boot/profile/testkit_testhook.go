//go:build testhook

package profile

import "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"

// A testhook launch adds <home>/config/testkit.yml, when present, below the
// profile layer, so the probes it inserts are edited by merges in the profile
// layer (DH-E-BOOT-2).
func init() { testkitBundle = probe.BundleFile }
