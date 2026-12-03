package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// ErrNoDatabase is Inspect's answer for a home whose database was never
// created (or holds no layout yet): there is nothing to read.
var ErrNoDatabase = errors.New("sqlite: the home has no session database yet")

// InspectHome is Inspect on the database of the harness home l.
func InspectHome(ctx context.Context, l home.Layout, opts ...Option) (*Store, error) {
	return Inspect(ctx, l.DB(), append([]Option{WithRunDir(l.Run()), WithSpillDir(l.Spill())}, opts...)...)
}

// Inspect opens the database at path for reading only, for the commands that
// look and change nothing (`dsh session list|show|export`, `dsh store check`,
// DH-O-2): unlike Open it creates no file, takes no lock under run/, registers
// no instance, upgrades no layout and finishes no deletion a dead instance left,
// so a tombstoned session stays for Check to report. Only the read operations
// (List, Stat, OpenRead, Export, Check, Backups) work on the store it returns;
// every write is refused with session/closed. A missing or empty database is
// ErrNoDatabase; a foreign, newer or older layout is refused as Open refuses
// it, or (older) because only a writing open may upgrade it.
func Inspect(ctx context.Context, path string, opts ...Option) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := &Store{path: path, reg: event.Default(), now: time.Now, kind: "dsh", busy: DefaultBusyTimeout,
		shutdown: DefaultShutdownFlushTimeout, follow: DefaultFollowInterval, chunk: DefaultDeleteChunk,
		pid: os.Getpid(), writers: map[*writer]struct{}{}, subs: map[*Subscription]struct{}{},
		version: BinaryVersion(), target: layoutTarget()}
	for _, o := range opts {
		o(s)
	}
	if s.run == "" {
		s.run = filepath.Join(filepath.Dir(path), "run")
	}
	switch _, err := os.Stat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return nil, ErrNoDatabase
	case err != nil:
		return nil, &store.Error{Code: CodeIO, Msg: err.Error(), Err: err}
	}
	rdb, err := sql.Open("sqlite", readOnlyDSN(path, s.busy))
	if err != nil {
		return nil, translate(ctx, err)
	}
	rdb.SetMaxOpenConns(readPool)
	rdb.SetMaxIdleConns(readPool)
	var app, version, objects int64
	if err := rdb.QueryRowContext(ctx, `SELECT
		(SELECT application_id FROM pragma_application_id),
		(SELECT user_version FROM pragma_user_version),
		(SELECT count(*) FROM sqlite_schema)`).Scan(&app, &version, &objects); err != nil {
		_ = rdb.Close()
		return nil, s.openErr(ctx, err)
	}
	switch {
	case app == 0 && version == 0 && objects == 0:
		err = ErrNoDatabase
	case app != ApplicationID:
		err = store.Errorf(CodeForeign, "%s is not a dsh database (application id %#x)", path, app)
	case version > int64(s.target):
		err = store.Errorf(CodeNewerLayout, "%s has layout %d; this build knows layouts up to %d: upgrade dsh", path, version, s.target)
	case version < int64(s.target):
		err = store.Errorf(CodeMigrationBlocked, "%s has layout %d, older than %d: a writing command upgrades it first", path, version, s.target)
	}
	if err != nil {
		_ = rdb.Close()
		return nil, err
	}
	s.rdb, s.layout = rdb, s.target
	return s, nil
}

// readOnlyDSN opens path read-only through a file: URI (mode=ro), not only with
// query_only: a read-write connection that is the last to close a WAL database
// checkpoints the WAL into it and removes dsh.db-wal, so even reading would write
// the commits a crashed writer left. A read-only connection still reads them.
func readOnlyDSN(path string, busy time.Duration) string {
	p := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(filepath.ToSlash(path))
	return fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(%d)&_pragma=query_only(1)", p, busy.Milliseconds())
}
