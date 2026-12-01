package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// scratchCache is a scratch database's page cache, in KiB: SQLite's cache
// lives in this process's heap, so it bounds what the scratch holds there.
const scratchCache = 512

// Scratch is a private SQLite database in a temporary file, for a reader that
// must keep a working set off the heap: a transcript's projected history
// (DH-T-VIEW-19). It has one connection, no durability, and a bounded page
// cache; Close removes its file.
type Scratch struct {
	db  *sql.DB
	dir string
}

// OpenScratch creates a scratch database in a new directory under dir (the
// system's temporary directory when empty).
func OpenScratch(ctx context.Context, dir string) (*Scratch, error) {
	tmp, err := os.MkdirTemp(dir, "dsh-scratch-")
	if err != nil {
		return nil, &store.Error{Code: CodeIO, Msg: err.Error()}
	}
	path := filepath.Join(tmp, "scratch.db")
	db, err := sql.Open("sqlite", path+fmt.Sprintf("?_pragma=journal_mode(OFF)&_pragma=synchronous(OFF)&_pragma=temp_store(FILE)&_pragma=cache_size(-%d)", scratchCache))
	if err == nil {
		db.SetMaxOpenConns(1)
		err = db.PingContext(ctx)
	}
	if err != nil {
		if db != nil {
			_ = db.Close()
		}
		_ = os.RemoveAll(tmp)
		return nil, translate(ctx, err)
	}
	return &Scratch{db: db, dir: tmp}, nil
}

// DB is the scratch database.
func (s *Scratch) DB() *sql.DB { return s.db }

// Close closes the database and removes its file.
func (s *Scratch) Close() error {
	err := s.db.Close()
	if rerr := os.RemoveAll(s.dir); err == nil && rerr != nil {
		err = &store.Error{Code: CodeIO, Msg: rerr.Error()}
	}
	return err
}
