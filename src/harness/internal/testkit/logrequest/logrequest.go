// Package logrequest rebuilds the first model request of an exported session from
// its log. A scenario that drives the built binary uses its program to see what a
// model was sent, which the log's own messages do not prove.
package logrequest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// Package is the import path of the program.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/logrequest/cmd/log-request"

// Request is a model request rebuilt from the log. Its digest is the one the log
// stored when the request was sent, so Messages are what was sent.
type Request struct {
	AsOf     event.Seq       `json:"asOf"`
	Digest   string          `json:"digest"`
	Messages []vocab.Message `json:"messages"`
}

// First is the request of the session's first settled attempt. export is what
// `dsh session export` wrote, and dir an empty directory for a scratch store. The
// event types of the log must be declared in this process.
func First(ctx context.Context, export io.Reader, dir string) (r Request, err error) {
	st, err := sqlite.Open(ctx, filepath.Join(dir, "log.db"))
	if err != nil {
		return r, err
	}
	defer func() { err = errors.Join(err, st.Close(ctx)) }()
	h, err := st.Import(ctx, export, sqlite.ImportOptions{})
	if err != nil {
		return r, err
	}
	rd, err := st.OpenRead(ctx, h.ID)
	if err != nil {
		return r, err
	}
	defer func() { err = errors.Join(err, rd.Close(ctx)) }()
	read := func(ctx context.Context, from event.Offset, limit int) ([]event.Record, error) {
		return rd.Read(ctx, from, limit, store.ReadOptions{WithAux: true})
	}
	recs, err := read(ctx, 0, 0)
	if err != nil {
		return r, err
	}
	for _, rec := range recs {
		if rec.Type != "assistant/message" && rec.Type != "assistant/attempt" {
			continue
		}
		var sent struct {
			AsOf   *event.Seq `json:"request_as_of"`
			Digest string     `json:"request_digest"`
		}
		if err := json.Unmarshal([]byte(rec.Payload), &sent); err != nil {
			return r, fmt.Errorf("event %d: %w", rec.Seq, err)
		}
		if sent.AsOf == nil || sent.Digest == "" {
			continue
		}
		b, err := surface.Rebuild(ctx, event.Default(), read, h.ID, *sent.AsOf)
		if err != nil {
			return r, err
		}
		if b.Digest() != sent.Digest {
			return r, fmt.Errorf("the request rebuilt at %d has digest %s, the one sent had %s", *sent.AsOf, b.Digest(), sent.Digest)
		}
		r.AsOf, r.Digest = *sent.AsOf, sent.Digest
		r.Messages, err = b.Messages()
		return r, err
	}
	return r, errors.New("the log settles no model request")
}

// Main is the program: it prints First of the export file its one argument names,
// as JSON, and returns the exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	if err := run(args, stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, "log-request:", err)
		return 1
	}
	return 0
}

func run(args []string, stdout io.Writer) (err error) {
	if len(args) != 1 {
		return errors.New("usage: log-request <export file>")
	}
	f, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	dir, err := os.MkdirTemp("", "log-request-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	r, err := First(context.Background(), f, dir)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(r)
}
