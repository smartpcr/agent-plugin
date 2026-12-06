package terminal

// FailScreen puts session id's screen in its failed state (Err non-nil, reads
// empty), as a broken emulator does, while the program keeps running.
func FailScreen(s *Service, id string) {
	s.mu.Lock()
	ses := s.sessions[id]
	s.mu.Unlock()
	ses.mu.Lock()
	ses.scr.Close()
	ses.mu.Unlock()
}

// OpensInFlight is how many Opens are not yet settled: still pending
// publication, or still holding their launch in the opening fence.
func OpensInFlight(s *Service) (pending, opening int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending), len(s.opening)
}
