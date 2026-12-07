package watch

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/fsnotify/fsnotify"
)

// dirNotifier is the Notifier over one fsnotify watcher per directory, which
// NewFSNotifier returns on Windows. There fsnotify's Remove can close a directory
// handle twice (fsnotify v1.10.1, backend_windows.go): Remove cancels the
// directory's read and closes its handle, but a read that completed just before is
// still queued, and when it is dequeued startRead finds no flags left and closes
// the handle again. Windows hands a closed handle's value to the next handle the
// process opens, so the second close ends a handle that is not fsnotify's, the Go
// runtime's own included (a fatal "runtime.semawakeup", or a stop of the world that
// never completes and leaves every allocating goroutine waiting). Closing a whole
// watcher has no such path: it closes each directory handle once, then the
// completion port with whatever is still queued. So Remove closes the directory's
// own watcher, and fsnotify's Remove is never called.
type dirNotifier struct {
	events chan string
	errs   chan error
	quit   chan struct{} // closed by Close: every pump stops handing over

	mu     sync.Mutex
	dirs   map[string]*dirWatcher
	closed bool
	pumps  sync.WaitGroup
}

// dirWatcher is one directory's fsnotify watcher and the state of its pump.
type dirWatcher struct {
	w      *fsnotify.Watcher
	stop   chan struct{} // closed by Remove: the pump stops handing over
	pumped chan struct{} // closed when the pump has returned
}

func newDirNotifier() *dirNotifier {
	return &dirNotifier{events: make(chan string, 256), errs: make(chan error, 16),
		quit: make(chan struct{}), dirs: map[string]*dirWatcher{}}
}

// Add watches dir with a watcher of its own; a directory already added is kept.
func (n *dirNotifier) Add(dir string) error {
	key := filepath.Clean(dir)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return fsnotify.ErrClosed
	}
	if _, ok := n.dirs[key]; ok {
		return nil
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	if err := w.Add(key); err != nil {
		_ = w.Close()
		return err
	}
	d := &dirWatcher{w: w, stop: make(chan struct{}), pumped: make(chan struct{})}
	n.dirs[key] = d
	n.pumps.Add(1)
	go func() {
		defer n.pumps.Done()
		defer close(d.pumped)
		pumpWatcher(w, n.events, n.errs, n.quit, d.stop)
	}()
	return nil
}

// Remove closes dir's watcher; a directory never added is an error, as with
// fsnotify's Remove.
func (n *dirNotifier) Remove(dir string) error {
	key := filepath.Clean(dir)
	n.mu.Lock()
	d, ok := n.dirs[key]
	delete(n.dirs, key)
	n.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", fsnotify.ErrNonExistentWatch, dir)
	}
	return d.close()
}

func (n *dirNotifier) Events() <-chan string { return n.events }
func (n *dirNotifier) Errors() <-chan error  { return n.errs }

// Close closes every directory's watcher, then both channels.
func (n *dirNotifier) Close() error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return nil
	}
	n.closed = true
	dirs := n.dirs
	n.dirs = nil
	n.mu.Unlock()
	close(n.quit)
	var errs []error
	for _, d := range dirs {
		if err := d.close(); err != nil {
			errs = append(errs, err)
		}
	}
	n.pumps.Wait()
	close(n.events)
	close(n.errs)
	return errors.Join(errs...)
}

// close stops the pump handing over, closes the watcher and waits for the pump,
// which ends once fsnotify has closed the watcher's channels.
func (d *dirWatcher) close() error {
	close(d.stop)
	err := d.w.Close()
	<-d.pumped
	return err
}

// pumpWatcher hands w's events and errors over until w's channels are closed.
// Once quit or stop is closed it reads on and drops them, so fsnotify's reader is
// never held up by a reader of the notifier that has stopped reading, and the
// watcher's Close returns.
func pumpWatcher(w *fsnotify.Watcher, events chan<- string, errs chan<- error, quit, stop <-chan struct{}) {
	evs, es := w.Events, w.Errors
	for evs != nil || es != nil {
		select {
		case ev, ok := <-evs:
			if !ok {
				evs = nil
				continue
			}
			select {
			case events <- ev.Name:
			case <-quit:
			case <-stop:
			}
		case err, ok := <-es:
			if !ok {
				es = nil
				continue
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				err = ErrOverflow
			}
			select {
			case errs <- err:
			case <-quit:
			case <-stop:
			}
		}
	}
}
