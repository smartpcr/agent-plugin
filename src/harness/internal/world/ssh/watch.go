package ssh

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Watch defaults.
const (
	DefaultWatchLimit = 2000
	DefaultWatchPoll  = time.Second
)

// WatchOptions configure Connection.Watch.
type WatchOptions struct {
	// Path is the remote directory, relative paths in the workspace.
	Path string
	// Limit bounds the entries compared; 0 is DefaultWatchLimit.
	Limit int
	// Poll is the polling interval when the helper cannot watch; 0 is
	// DefaultWatchPoll.
	Poll time.Duration
	// After is the polling clock; nil is time.After.
	After func(time.Duration) <-chan time.Time
}

// Watch reports the changes of a remote directory's entries to fn until ctx
// ends (DH-D-SANDBOX-10). The helper sends listings on a stream of their own;
// a helper that cannot watch is polled with fs.list every Poll instead, which
// a mode event says ("poll"). A lost connection is redialled and followed by a
// resync event, after which only what changed meanwhile is reported, once. fn
// runs on Watch's goroutine. Watch returns ctx's cause, or the error that ended
// it: a failed redial, a refused path, a protocol fault.
func (c *Connection) Watch(ctx context.Context, o WatchOptions, fn func(WatchEvent)) error {
	if o.Limit <= 0 {
		o.Limit = DefaultWatchLimit
	}
	w := &differ{fn: fn}
	for {
		l, err := c.link(ctx)
		if err != nil {
			return err
		}
		err = c.watchOn(ctx, l, o, w)
		switch {
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case herr.Has(err, ReasonUnsupportedRemote):
			return c.poll(ctx, o, w)
		case !herr.Has(err, ReasonConnectionLost):
			return err
		}
		w.lost()
	}
}

// watchOn runs one fs.watch on link l until it ends.
func (c *Connection) watchOn(ctx context.Context, l *link, o WatchOptions, w *differ) error {
	if err := l.holdLong("watch a directory"); err != nil {
		return err
	}
	defer l.releaseLong()
	st, err := l.mux.Open()
	if err != nil {
		return c.classify(l, err, false)
	}
	defer st.Close()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := c.call(cctx, l, MethodWatch, WatchParams{Path: o.Path, Stream: st.ID(), Limit: o.Limit}, nil, false)
		if err != nil {
			_ = st.Reset()
		}
		done <- err
	}()
	sc := bufio.NewScanner(st)
	sc.Buffer(make([]byte, 0, 64<<10), DefaultMaxMessageBytes)
	var perr error
	for sc.Scan() {
		var ls WatchListing
		if err := json.Unmarshal(sc.Bytes(), &ls); err != nil {
			perr = herr.Wrap(ReasonProtocol, err, "watch "+o.Path+": a listing is not JSON")
			break
		}
		w.apply(ls.Mode, ls.Entries)
	}
	cancel()
	cerr := <-done
	switch {
	case l.dead():
		return c.classify(l, io.ErrUnexpectedEOF, false)
	case perr != nil:
		return perr
	case cerr != nil:
		return cerr
	case sc.Err() != nil:
		return c.classify(l, sc.Err(), false)
	}
	return herr.Newf(ReasonProtocol, "watch %s: the helper ended the watch", o.Path)
}

// poll lists o.Path every o.Poll; a lost connection is redialled by the next
// list and followed by a resync.
func (c *Connection) poll(ctx context.Context, o WatchOptions, w *differ) error {
	after, every := o.After, o.Poll
	if after == nil {
		after = time.After
	}
	if every <= 0 {
		every = DefaultWatchPoll
	}
	for {
		r, err := c.List(ctx, ListParams{Path: o.Path, Limit: o.Limit})
		switch {
		case err == nil:
			w.apply("poll", r.Entries)
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case herr.Has(err, ReasonConnectionLost):
			w.lost()
		default:
			return err
		}
		select {
		case <-after(every):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// differ turns successive listings into events: the first is the baseline, a
// listing after a loss is announced by resync.
type differ struct {
	fn     func(WatchEvent)
	mode   string
	known  map[string]ListEntry
	resync bool
}

func (w *differ) lost() { w.resync = w.known != nil }

func (w *differ) apply(mode string, ents []ListEntry) {
	if w.resync {
		w.resync = false
		w.fn(WatchEvent{Kind: WatchResync})
	}
	if mode != w.mode {
		w.mode = mode
		w.fn(WatchEvent{Kind: WatchMode, Mode: mode})
	}
	now := make(map[string]ListEntry, len(ents))
	for _, e := range ents {
		now[e.Name] = e
	}
	if w.known != nil {
		names := make([]string, 0, len(now)+len(w.known))
		for n := range now {
			names = append(names, n)
		}
		for n := range w.known {
			if _, ok := now[n]; !ok {
				names = append(names, n)
			}
		}
		slices.Sort(names)
		for _, n := range names {
			old, was := w.known[n]
			e, is := now[n]
			switch {
			case !was:
				w.fn(WatchEvent{Kind: WatchCreate, Name: n})
			case !is:
				w.fn(WatchEvent{Kind: WatchRemove, Name: n})
			case old.Type != e.Type || old.Size != e.Size || !old.ModTime.Equal(e.ModTime):
				w.fn(WatchEvent{Kind: WatchChange, Name: n})
			}
		}
	}
	w.known = now
}
