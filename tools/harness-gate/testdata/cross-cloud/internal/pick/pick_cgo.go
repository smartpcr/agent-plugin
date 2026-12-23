//go:build cgo

// Package pick imports a cloud vendor package only in its !cgo file.
package pick

// Mode says which file was compiled.
const Mode = "cgo"
