package scenario

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
)

// StartOAuthMCP serves a stub MCP server over HTTP that admits the access
// tokens of a stub authorization server, and returns both addresses. The
// authorization server knows the client clientID and approves whoever opens
// its authorization page. Both stop when t ends.
func StartOAuthMCP(t testing.TB, clientID string) (serverURL, issuerURL string) {
	t.Helper()
	iss := fakeoauth.New(t, fakeoauth.Options{ClientID: clientID})
	return stubmcp.HTTPOAuth(t, stubmcp.Options{}, iss.URL, iss.Valid).HTTP.URL, iss.URL
}
