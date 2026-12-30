package scenario

import "github.com/smartpcr/agent-plugin/src/harness/internal/session/upstreamimport"

// FirstLine is the first line of an upstream session file, plain or a
// Zstandard stream, for a scenario that checks the header itself.
func FirstLine(path string) ([]byte, error) { return upstreamimport.FirstLine(path) }
