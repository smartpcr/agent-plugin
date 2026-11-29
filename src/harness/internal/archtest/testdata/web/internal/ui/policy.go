package ui

import "net/http"

// SetPolicy is a second CSP writer: rule 3 refuses it.
func SetPolicy(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'") // seeded: CSP outside host/web
	w.Header().Set("x-content-type-options", "nosniff")             // seeded: case does not hide a name
	w.Header().Set("Cache-Control", "no-store")
}
