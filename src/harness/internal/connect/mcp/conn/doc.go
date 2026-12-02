// Package conn is the harness's only door to the MCP protocol library
// (DH-D-CONNECT-1, C130; docs/harness/libs/modelcontextprotocol.md DH-ADR-MCP-2).
//
// Dial connects once to one server over pipes the host already owns (stdio, the
// child was started by world/subprocess, DH-ADR-MCP-3) or over HTTP, and returns a
// Session carrying only harness types. Dial never retries and never spawns a
// process: reconnecting and supervision are the fleet's policy. Every failure is an
// *Error with a Kind from the closed set of the area doc, so callers never inspect
// library error classes.
//
// Server builds an MCP server from harness types for the serving command and for
// the testkit's stub server; ServeStdio runs it on byte streams and HTTPHandler
// exposes it as a streamable-HTTP endpoint.
//
// Archtest M4 rule 1 keeps github.com/mark3labs/mcp-go imported here and nowhere
// else, test files included.
package conn
