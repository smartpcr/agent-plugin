package hooks

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// TranscriptDir is the directory of the transcript files, below the home's cache:
// a sandbox shows a hook the home read-only, and hides the temporary directory.
const TranscriptDir = "hook-transcripts"

// exporter is what a session store that can write a transcript has.
type exporter interface {
	Export(ctx context.Context, w io.Writer, id string, o sqlite.ExportOptions) error
}

// transcripts writes a session's log, as `dsh session export` does, to a new file
// only the current user can read; done deletes it.
func transcripts(c *cordis.Context, sessions session.Service) func(context.Context, session.ID) (string, func(), error) {
	return func(ctx context.Context, id session.ID) (path string, done func(), err error) {
		st, _ := session.StoreKey.Lookup(c)
		from, ok := st.(exporter)
		if !ok {
			return "", nil, errors.New("this process's session store has no export")
		}
		layout, ok := home.Key.Lookup(c)
		if !ok {
			return "", nil, errors.New("this process has no home directory")
		}
		// What is logged so far. A session that has ended is stored already.
		if s, ok := sessions.Get(id); ok {
			if _, err := s.Flush(ctx); err != nil && !errors.Is(err, session.ErrClosed) {
				return "", nil, err
			}
		}
		dir := filepath.Join(layout.Cache(), TranscriptDir)
		if err := errors.Join(home.EnsurePrivateDir(layout.Cache()), home.EnsurePrivateDir(dir)); err != nil {
			return "", nil, err
		}
		path = filepath.Join(dir, rand.Text()+".jsonl")
		f, err := home.CreatePrivateFile(path)
		if err != nil {
			return "", nil, err
		}
		done = func() {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("a hook's transcript file could not be deleted", "path", path, "err", err)
			}
		}
		if err := errors.Join(from.Export(ctx, f, string(id), sqlite.ExportOptions{}), f.Close()); err != nil {
			done()
			return "", nil, err
		}
		return path, done, nil
	}
}
