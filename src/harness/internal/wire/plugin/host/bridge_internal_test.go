package host

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// A tools/call whose connection closes in flight (the plugin killed mid-call)
// ends plugin/connection-closed with its outcome unknown, never the raw codec
// reason; any other session failure keeps its own text.
func TestCallClosedMidFlightIsConnectionClosed(t *testing.T) {
	closed := fmt.Errorf("jsonrpc/closed: the connection ended before the response: %w",
		&jsonrpc.Error{Code: jsonrpc.CodeApplication, Reason: jsonrpc.ReasonClosed, Message: "the peer's input ended: EOF"})
	got := callFailure("ext2a", closed)
	if got.Code != tools.CodeFailed || !strings.Contains(got.Msg, plugin.ReasonConnectionClosed) || !strings.Contains(got.Msg, "outcome is unknown") {
		t.Errorf("a closed connection answered %v, want %s with the outcome unknown", got, plugin.ReasonConnectionClosed)
	}
	other := callFailure("ext2a", &jsonrpc.Error{Code: jsonrpc.CodeApplication, Reason: "plugin/tool-error", Message: "boom"})
	if strings.Contains(other.Msg, plugin.ReasonConnectionClosed) || !strings.Contains(other.Msg, "plugin/tool-error") {
		t.Errorf("a tool error answered %v, want its own reason", other)
	}
	if plain := callFailure("ext2a", errors.New("io: read/write on closed pipe")); strings.Contains(plain.Msg, plugin.ReasonConnectionClosed) {
		t.Errorf("an error without the closed reason answered %v", plain)
	}
}
