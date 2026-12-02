package mcp

import (
	"errors"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
)

// HealthKey is where mcp.fleet provides the health of its configured servers,
// so a status surface can say why a server's tools are absent.
var HealthKey = cordis.NewServiceKey[*Health]("mcp.fleet.health")

// ServerHealth is one configured, enabled server.
type ServerHealth struct {
	Name string
	// Listed is false while the server has not been added to the fleet yet, or
	// when adding it was refused (Err says why).
	Listed bool
	Status fleet.Status
	// Err is why the server or its tools are not as configured: a refused add,
	// a refused start, or the bridge's last failure to publish its generation.
	Err error
}

// Health reports the servers of one mcp.fleet.
type Health struct {
	f     *fleet.Fleet
	b     *Bridge
	names []string

	mu    sync.Mutex
	added map[string]error
}

func newHealth(f *fleet.Fleet, b *Bridge, names []string) *Health {
	return &Health{f: f, b: b, names: names, added: map[string]error{}}
}

func (h *Health) setAdded(name string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.added[name] = err
}

// Servers is every configured, enabled server in name order.
func (h *Health) Servers() []ServerHealth {
	out := make([]ServerHealth, 0, len(h.names))
	for _, n := range h.names {
		st, ok := h.f.Status(n)
		h.mu.Lock()
		added := h.added[n]
		h.mu.Unlock()
		out = append(out, ServerHealth{Name: n, Listed: ok, Status: st, Err: errors.Join(added, h.b.Err(n))})
	}
	return out
}
