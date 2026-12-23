// Package status serves on a mux of its own: a registrar with no name.
package status

import "net/http"

func Serve(m *http.ServeMux) {
	m.HandleFunc("/status", func(http.ResponseWriter, *http.Request) {})
}
