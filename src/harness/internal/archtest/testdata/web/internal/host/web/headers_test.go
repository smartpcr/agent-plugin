package web

import "net/http"

func setInTest(w http.ResponseWriter) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	_ = Route{Name: "test.bare"}
}
