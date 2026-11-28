package assets

import (
	"net/http"

	hweb "github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

func routes(w http.ResponseWriter) []hweb.Route {
	w.Header().Set(hweb.HeaderReferrerPolicy, "no-referrer") // seeded: host/web's name for a header
	ok := hweb.Route{Name: "assets.ok", Access: nil}
	bare := hweb.Route{Name: "assets.bare"} // seeded: no Access
	return append([]hweb.Route{ok, bare,
		{ // seeded: an elided element without Access
			Name: "assets.elided"},
		{Name: "assets.fine", Access: nil},
	}, hweb.Route{}) // seeded: an empty Route
}
