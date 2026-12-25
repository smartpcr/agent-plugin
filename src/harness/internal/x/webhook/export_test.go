package webhook

// OnSettled has f called after the rules of each delivery to rt have run.
func OnSettled(rt Runtime, f func()) {
	r := rt.(*runtime)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settled = f
}
