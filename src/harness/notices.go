// Package harness holds what the binary ships from the module root: the
// third-party notices /about shows (app-web.md §6.2).
package harness

import _ "embed"

// Notices is THIRD_PARTY_NOTICES.md as the binary was built with it.
//
//go:embed THIRD_PARTY_NOTICES.md
var Notices string
