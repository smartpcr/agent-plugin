// Command dsh is a stand-in that builds everywhere with CGO_ENABLED=0 but links a
// package carrying a cgo file beside its pure-Go fallback.
package main

import "example.com/crosscgo/internal/fast"

func main() { _ = fast.Mode }
