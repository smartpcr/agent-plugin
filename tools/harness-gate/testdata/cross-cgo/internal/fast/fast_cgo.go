//go:build cgo

// Package fast has a cgo file the CGO_ENABLED=0 build silently drops.
package fast

import "C"

// Mode says which file was compiled.
const Mode = "cgo"
