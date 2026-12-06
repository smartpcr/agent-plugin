package product

import _ "embed"

// notices is THIRD_PARTY_NOTICES.md as the binary was built with it: the
// third-party notices /about shows (app-web.md §6.2). It sits in this package,
// not at the module root, because every implementation package of the harness
// is under internal/ (design.md §4.2) and go:embed reads only files in or below
// the embedding package's directory.
//
//go:embed THIRD_PARTY_NOTICES.md
var notices string
