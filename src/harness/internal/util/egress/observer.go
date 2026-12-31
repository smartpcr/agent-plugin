package egress

import (
	"net/http"
	"slices"
	"sync"
)

// Observer is told of each request the service's clients send, once the permit,
// the guard and Config.Observe let it through, under the permit's kind; done, when
// not nil, is told how it ended. It runs on the request's goroutine. req is the
// request as it is sent: an observer reads it and changes nothing but the readers
// req.Body, req.GetBody and resp.Body, which it may wrap to see the bytes pass. It
// is handed no client and no transport, so it cannot send.
type Observer func(kind string, req *http.Request) (done func(resp *http.Response, err error))

type observers struct {
	mu   sync.RWMutex
	list []*Observer
}

// Attach has o observe every later request of every client of the service, one
// built before Attach included, until detach is called.
func (s *Service) Attach(o Observer) (detach func()) {
	own := &o
	s.observers.mu.Lock()
	defer s.observers.mu.Unlock()
	s.observers.list = append(slices.Clip(s.observers.list), own)
	return func() {
		s.observers.mu.Lock()
		defer s.observers.mu.Unlock()
		s.observers.list = slices.DeleteFunc(slices.Clone(s.observers.list), func(x *Observer) bool { return x == own })
	}
}

// send sends req on next with the attached observers told of it.
func (o *observers) send(kind string, req *http.Request, next http.RoundTripper) (*http.Response, error) {
	o.mu.RLock()
	list := o.list
	o.mu.RUnlock()
	var done []func(*http.Response, error)
	for _, each := range list {
		if d := (*each)(kind, req); d != nil {
			done = append(done, d)
		}
	}
	resp, err := next.RoundTrip(req)
	for _, d := range done {
		d(resp, err)
	}
	return resp, err
}
