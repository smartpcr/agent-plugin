package stream

// LoggedLen is how many failures the hub remembers having logged.
func LoggedLen(h Hub) int {
	x := h.(*hub)
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.logged)
}

const LogKeep = logKeep

// SetReplacing runs fn in Replace between its context check and the lock.
func SetReplacing(fn func()) func() {
	replacing.Store(&fn)
	return func() { replacing.Store(nil) }
}

// Open is a snapshot of the hub's open streams.
func Open(h Hub) []*Connection {
	x := h.(*hub)
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]*Connection, 0, len(x.conns))
	for c := range x.conns {
		out = append(out, c)
	}
	return out
}

// NewHubOptions is the options newHub keeps for o, its defaults applied.
func NewHubOptions(o Options) Options { return newHub(o).opts }
