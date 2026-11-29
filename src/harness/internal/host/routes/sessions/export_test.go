package sessions

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// RoutesDefining is Routes(d) with defs defined on the routes' own transcript,
// the one drawn when d.Transcript has none.
func RoutesDefining(d Deps, defs ...transcript.NodeDef) []web.Route {
	h := newHandlers(d)
	for _, nd := range defs {
		if _, err := h.local.Define(nd); err != nil {
			panic(err)
		}
	}
	return h.routes()
}
