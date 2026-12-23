package wsfiles

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
)

// WithWatch is a reader whose Watch asks e first. e watches the host's own
// paths, so it is given only over a provider that reads them.
func (s *Service) WithWatch(e watch.Engine) *Service {
	c := *s
	c.engine = e
	return &c
}

// Watch reports that p in the session's directory changed and is to be read
// again (api.md, Workspace files: watches carry invalidation only, and stay
// inside the directory) until ctx ends. A change comes from the watch engine
// where one is given and accepts the file, else from comparing Stat every
// Config.Poll. The channel holds at most one pending change; it is closed when
// ctx ends. A Stat that fails while polling is a change too, and polling goes
// on: the reader's next read says why, and the file's next state is reported.
// On Windows a file deleted while another handle holds it is denied to Stat
// until that handle closes; ending the watch there drew the removed file as
// stale instead of saying it was gone. Watch answers once the polling
// baseline is taken: a change after it returns is never missed.
func (s *Service) Watch(ctx context.Context, root, p string) (<-chan struct{}, error) {
	c, err := s.fence(ctx, root, p)
	if err != nil {
		return nil, err
	}
	out := make(chan struct{}, 1)
	notify := func() {
		select {
		case out <- struct{}{}:
		default:
		}
	}
	if s.engine != nil && filepath.IsAbs(root) {
		target := watch.Target{Path: filepath.Join(root, filepath.FromSlash(c))}
		if w, err := s.engine.Watch(ctx, target, func(error) { notify() }); err == nil {
			go func() {
				<-ctx.Done()
				// Close returns once the callback can no longer run.
				_ = w.Close()
				close(out)
			}()
			return out, nil
		}
	}
	// The baseline is taken before Watch returns, so a change made after it,
	// even before the caller's first read, is reported.
	last, err := s.signature(ctx, root, c)
	if err != nil {
		return nil, err
	}
	go s.poll(ctx, root, c, last, out, notify)
	return out, nil
}

func (s *Service) poll(ctx context.Context, root, c, last string, out chan struct{}, notify func()) {
	defer close(out)
	t := time.NewTicker(s.cfg.Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		sig, err := s.signature(ctx, root, c)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			sig = "error " + string(herr.Kind(err))
		}
		if sig != last {
			last = sig
			notify()
		}
	}
}

// signature is what polling compares: existence, type, size and version.
func (s *Service) signature(ctx context.Context, root, c string) (string, error) {
	info, err := s.fs.Stat(ctx, ref(root, c, true))
	if err != nil {
		return "", err
	}
	return fmt.Sprint(info.Exists, info.Type, info.Size, version(info)), nil
}
