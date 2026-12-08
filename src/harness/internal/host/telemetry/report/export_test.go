package report

import "context"

// TryDeclare is Declare returning its error instead of panicking.
func TryDeclare(channel Channel, entries ...Entry) (Catalogue, error) {
	return declare(channel, entries)
}

// PermitContext is the context of c's current permit; nil when c has no lane.
func (s *Service) PermitContext(c Channel) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.lanes[c]; l != nil {
		return l.permit.Context()
	}
	return nil
}
