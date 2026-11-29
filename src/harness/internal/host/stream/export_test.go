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
