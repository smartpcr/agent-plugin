package fleet

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// Service is the running fleet as another area reaches it (mcp.Service of
// extensions.md DH-D-EXT-6): a tool-only plugin's fiber registers one entry,
// named by the plugin id, and the fleet starts, supervises and bridges it like
// a configured server.
type Service interface {
	// Register adds e and returns once its first start ended. A failed start
	// leaves it listed Failed and still returns its remover with the error; a
	// refused entry (invalid or taken name) returns no remover. The remover
	// stops and forgets the entry; an unconfirmed stop keeps it listed
	// StoppingUnconfirmed and a later call retries.
	Register(ctx context.Context, e Entry) (remove func(context.Context) error, err error)
	Status(name string) (Status, bool)
	// ToolNames are the harness names of a connected entry's callable tools.
	ToolNames(name string) []string
	// Watch calls fn after every status change; fn must not block or call the
	// fleet.
	Watch(fn func(name string, s Status)) (stop func())
}

// Key is the fleet's Service, provided by mcp.fleet in its scope.
var Key = cordis.NewServiceKey[Service]("mcp.fleet.service")
