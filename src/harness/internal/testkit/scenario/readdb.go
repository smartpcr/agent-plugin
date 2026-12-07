package scenario

import (
	"database/sql"
	"path/filepath"

	// The store registers the SQLite driver; only it imports the driver module
	// (archtest, DH-D-STORE-2), so the kit opens a database through it.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// OpenDBReadOnly opens the SQLite database at path, such as a home's dsh.db,
// read-only, for a scenario whose Then names a row the product persisted (a
// session's draft). The scenario file reads it with database/sql alone and
// imports no driver (DH-D-UTIL-8). The caller closes it.
func OpenDBReadOnly(path string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=ro")
}
