//go:build !cgo

// Package pick imports a cloud vendor package only in its !cgo file.
package pick

import "github.com/aws/fake"

// Mode says which file was compiled.
const Mode = fake.Name
