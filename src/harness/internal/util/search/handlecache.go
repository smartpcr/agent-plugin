package search

import (
	"sync"
)

// handleCache is a bounded LRU of open directory handles keyed by slash name.
// A handle in use is counted; one evicted or dropped while in use is closed by
// its last release, so no caller's handle is closed under it.
type handleCache struct {
	mu    sync.Mutex
	max   int
	close func(h uintptr)
	byKey map[string]*dirHandle
	head  *dirHandle // most recently used
	tail  *dirHandle // least recently used, evicted first
	n     int        // handles in the LRU
	root  dirHandle
	open  int // handles opened and not yet closed, the root excluded
}

// dirHandle is one open directory. list serialises its listings, which share the
// handle's enumeration position.
type dirHandle struct {
	h   uintptr
	key string
	//lint:ignore U1000 serialises the listings of source_windows.go; the cache is built on every system, its listings only on Windows
	list sync.Mutex
	refs int
	gone bool // out of the cache: close at the last release
	root bool
	// prev and next link the handle into its cache's LRU, under the cache's mu.
	prev, next *dirHandle
}

func newHandleCache(max int, close func(uintptr)) *handleCache {
	return &handleCache{max: max, close: close, byKey: map[string]*dirHandle{}}
}

// setRoot records the handle of the source's root, owned elsewhere and never
// cached nor closed here. Call it before any use of the cache.
func (c *handleCache) setRoot(h uintptr) { c.root.h, c.root.root = h, true }

// rootHandle is the root's handle as setRoot recorded it.
func (c *handleCache) rootHandle() *dirHandle { return &c.root }

// get returns the cached handle of key, counted, or nil.
func (c *handleCache) get(key string) *dirHandle {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.byKey[key]
	if !ok {
		return nil
	}
	c.moveToFront(d)
	d.refs++
	return d
}

// put caches the newly opened handle h of key and returns it counted. When another
// caller cached key first, h is closed and theirs returned.
func (c *handleCache) put(key string, h uintptr) *dirHandle {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open++
	if d, ok := c.byKey[key]; ok {
		c.closeLocked(h)
		c.moveToFront(d)
		d.refs++
		return d
	}
	d := &dirHandle{h: h, key: key, refs: 1}
	c.byKey[key] = d
	c.pushFront(d)
	for c.n > c.max {
		c.evictLocked(c.tail)
	}
	return d
}

// release returns a handle get, put or rootHandle gave.
func (c *handleCache) release(d *dirHandle) {
	if d.root {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	d.refs--
	if d.refs == 0 && d.gone {
		c.closeLocked(d.h)
	}
}

// drop empties the cache: idle handles close now, those in use at their release.
func (c *handleCache) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.n > 0 {
		c.evictLocked(c.tail)
	}
}

func (c *handleCache) evictLocked(d *dirHandle) {
	c.remove(d)
	delete(c.byKey, d.key)
	d.gone = true
	if d.refs == 0 {
		c.closeLocked(d.h)
	}
}

// pushFront links d, not in the LRU, as its most recently used handle.
func (c *handleCache) pushFront(d *dirHandle) {
	d.prev, d.next = nil, c.head
	if c.head != nil {
		c.head.prev = d
	} else {
		c.tail = d
	}
	c.head = d
	c.n++
}

// remove unlinks d, in the LRU, from it.
func (c *handleCache) remove(d *dirHandle) {
	if d.prev != nil {
		d.prev.next = d.next
	} else {
		c.head = d.next
	}
	if d.next != nil {
		d.next.prev = d.prev
	} else {
		c.tail = d.prev
	}
	d.prev, d.next = nil, nil
	c.n--
}

// moveToFront makes d, in the LRU, its most recently used handle.
func (c *handleCache) moveToFront(d *dirHandle) {
	if c.head == d {
		return
	}
	c.remove(d)
	c.pushFront(d)
}

func (c *handleCache) closeLocked(h uintptr) {
	c.open--
	c.close(h)
}

// handles reports the open handles, for tests.
func (c *handleCache) handles() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open
}

// handleReleaser is a Source holding handles a search should give back when it
// ends.
type handleReleaser interface{ releaseHandles() }

// releaseHandles gives back src's cached handles, if it holds any.
func releaseHandles(src Source) {
	if r, ok := src.(handleReleaser); ok {
		r.releaseHandles()
	}
}
