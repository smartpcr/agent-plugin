// Command dsh is a stand-in whose cgo listing is cloud-free but whose release build
// (CGO_ENABLED=0) links a cloud vendor package.
package main

import "example.com/crosscloud/internal/pick"

func main() { _ = pick.Mode }
