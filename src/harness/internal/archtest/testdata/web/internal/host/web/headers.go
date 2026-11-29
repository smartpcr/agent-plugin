package web

import "net/http"

type Route struct{ Name, Access string }

func set(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_ = Route{Name: "web.ok", Access: "owner"}
	_ = Route{Name: "web.bare"} // seeded: a Route without Access inside host/web
}
