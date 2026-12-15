package mcp

import "github.com/smartpcr/agent-plugin/src/harness/internal/tools"

// Disclosures is c.disclosures, for the tests of hosted connectors.
func Disclosures(c Config) map[string]tools.Disclosure { return c.disclosures() }
