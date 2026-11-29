package stream

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// The catalogue keys of host/stream's Problem details. ui/msg declares each as a
// msg.Key; this package may not import it (rule 6), so it names them here.
const (
	msgTabMissing       ui.MsgKey = "stream.tab-missing"
	msgStoreNotLoaded   ui.MsgKey = "stream.store-not-loaded"
	msgReconnectTooFast ui.MsgKey = "stream.reconnect-too-fast"
	msgBadCursor        ui.MsgKey = "stream.bad-cursor"
)

// MessageKeys are the catalogue keys host/stream draws Problem details from; the
// catalogue test checks ui/msg has each.
func MessageKeys() []ui.MsgKey {
	return []ui.MsgKey{msgTabMissing, msgStoreNotLoaded, msgReconnectTooFast, msgBadCursor}
}

// CursorElement is the id of the element the page carries its journal cursor in,
// the seq it sends back as after= (architecture.md sec. 4.3).
const CursorElement = "stream-cursor"

// HeaderLastEventID is the header an EventSource reconnects with: the id of the
// last event it received, "<sid>:<seq>".
const HeaderLastEventID = "Last-Event-ID"

// Config is host.stream's liveness and resume limits (architecture.md R-05); a
// zero field takes host.web's stream setting.
type Config struct {
	// Heartbeat is how often an idle stream writes a comment.
	Heartbeat time.Duration `json:"heartbeat,omitempty"`
	// WriteTimeout closes a stream whose writer is stuck this long.
	WriteTimeout time.Duration `json:"writeTimeout,omitempty"`
	// MaxAge ends a stream cleanly, so the page reconnects with its cursor.
	MaxAge time.Duration `json:"maxAge,omitempty"`
	// ReplayLimit is the most missed journal events a reconnect replays; past it
	// the stream sends reset first.
	ReplayLimit int `json:"replayLimit,omitempty"`
}

// configJSON is Config without its methods, so its encoding is the fields'.
type configJSON Config

// MarshalJSON writes each duration as its text, "15s" (schema.Marshal).
func (c Config) MarshalJSON() ([]byte, error) { return schema.Marshal(configJSON(c)) }

// UnmarshalJSON reads each duration from its text; a number there is refused.
func (c *Config) UnmarshalJSON(b []byte) error { return schema.Unmarshal(b, (*configJSON)(c)) }

// over is c laid over w.
func (c Config) over(w web.Config) web.Config {
	set := func(dst *time.Duration, v time.Duration) {
		if v > 0 {
			*dst = v
		}
	}
	set(&w.Heartbeat, c.Heartbeat)
	set(&w.WriteTimeout, c.WriteTimeout)
	set(&w.MaxAge, c.MaxAge)
	if c.ReplayLimit > 0 {
		w.ReplayLimit = c.ReplayLimit
	}
	return w
}

// Journals reads the session journals a session.follow stream resumes from.
type Journals interface {
	// Head is the seq the session's next record takes.
	Head(ctx context.Context, id session.ID) (event.Seq, error)
	// Follow delivers the session's records from seq from on.
	Follow(ctx context.Context, id session.ID, from event.Seq) (Follower, error)
}

// routes are the stream routes over h (architecture.md sec. 5.3): each is a
// Stream, opened as Owner or on its session. journals is looked up per request;
// false answers session.follow 503.
func (h *hub) routes(journals func() (Journals, bool)) []web.Route {
	rs := []web.Route{
		{Name: "stream.events", Method: http.MethodGet, Pattern: "/events", Kind: web.Stream, Access: access.Owner()},
		{Name: "session.follow", Method: http.MethodGet, Pattern: "/sessions/{sid}/live", Kind: web.Stream,
			Access: access.On(access.Session("sid"))},
		{Name: "stream.attention", Method: http.MethodGet, Pattern: "/events/attention", Kind: web.Stream,
			Access: access.Owner()},
	}
	for i, kind := range []Kind{KindShell, KindSession, KindAttention} {
		rs[i].Handle = h.handle(kind, rs[i], journals)
	}
	return rs
}

func (h *hub) handle(kind Kind, route web.Route, journals func() (Journals, bool)) func(*web.Request) web.Response {
	cfg := h.cfg
	return func(rq *web.Request) web.Response {
		u := rq.URL()
		q := u.Query()
		req := Request{Tab: q.Get("tab"), TLS: rq.TLS(), Kind: kind, Principal: rq.Principal(), Env: rq.Env(),
			Access: route.Access, Action: route.Name, Resources: rq.Resources()}
		if p := rq.Peer(); p != nil {
			req.Peer = p.ID()
		}
		if req.Tab == "" && kind != KindAttention {
			return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Key: msgTabMissing}
		}
		ctx, release := lifetime(rq)
		served := false
		defer func() {
			if !served {
				release()
			}
		}()
		if kind == KindSession {
			req.Session = session.ID(rq.Session("sid"))
			after, err := cursor(rq, req.Session)
			if err != nil {
				return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Key: msgBadCursor}
			}
			js, ok := journals()
			if !ok || js == nil {
				return &web.Problem{Status: http.StatusServiceUnavailable, Key: msgStoreNotLoaded, RetryAfter: 1}
			}
			head, err := js.Head(ctx, req.Session)
			if errors.Is(err, store.ErrNotFound) {
				return &web.Problem{Status: http.StatusNotFound}
			}
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			from, reset := Resume(after, head, cfg.ReplayLimit)
			req.Reset = reset
			if req.Journal, err = js.Follow(ctx, req.Session, from); err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
		}
		w := &sseWriter{ctx: ctx, ready: make(chan struct{}), timeout: cfg.WriteTimeout}
		req.Writer = w
		c, err := h.Connect(ctx, req)
		if err != nil {
			if req.Journal != nil {
				req.Journal.Close()
			}
			var re *ReconnectError
			switch {
			case errors.As(err, &re):
				return re.Problem()
			case errors.Is(err, ErrForeignTab):
				return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied}
			default:
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
		}
		served = true
		return web.Hijack(func(rw http.ResponseWriter) {
			defer release()
			defer c.Close()
			w.bind(rw)
			<-c.Done()
			// The connection may serve another request: lift the last write's deadline.
			_ = w.rc.SetWriteDeadline(time.Time{})
		})
	}
}

// lifetime is the stream's context: it ends with the request or with the peer,
// so a peer revoked or expired (sign-out, revoke-all) closes its open streams
// rather than leaving them delivering until MaxAge. release frees it.
func lifetime(rq *web.Request) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(rq.Context())
	p := rq.Peer()
	if p == nil {
		return ctx, func() { cancel(nil) }
	}
	pc := p.Context()
	stop := context.AfterFunc(pc, func() { cancel(context.Cause(pc)) })
	return ctx, func() { stop(); cancel(nil) }
}

// errBadCursor is an after= that is not a seq.
var errBadCursor = errors.New("after= is not a seq")

// cursor is the last seq the client has of sid, from Last-Event-ID (which wins)
// or after=; -1 when it sent neither. A Last-Event-ID of another session is no
// cursor at all: the stream then resets.
func cursor(rq *web.Request, sid session.ID) (int64, error) {
	if id := rq.Header(HeaderLastEventID); id != "" {
		i := strings.LastIndexByte(id, ':')
		if i < 0 || session.ID(id[:i]) != sid {
			return -2, nil
		}
		n, err := strconv.ParseInt(id[i+1:], 10, 64)
		if err != nil || n < 0 {
			return -2, nil
		}
		return n, nil
	}
	u := rq.URL()
	v := u.Query().Get("after")
	if v == "" {
		return -1, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, errBadCursor
	}
	return n, nil
}

// Resume is where a stream whose client last has seq after (-1: none, -2: an
// unusable Last-Event-ID) picks up a journal whose next seq is head: the seq
// after the cursor, or head with reset first when the cursor is unusable, beyond
// the log, or more than limit events behind it (architecture.md F5).
func Resume(after int64, head event.Seq, limit int) (from event.Seq, reset bool) {
	if after < -1 || after >= int64(head) || int64(head)-(after+1) > int64(limit) {
		return head, true
	}
	return event.Seq(after + 1), false
}

// sseWriter is a stream's writer: it holds writes until the route's answer
// binds it, and bounds each by the write timeout, so a stuck writer closes.
type sseWriter struct {
	ctx     context.Context
	ready   chan struct{}
	once    sync.Once
	timeout time.Duration
	w       http.ResponseWriter
	rc      *http.ResponseController
}

func (s *sseWriter) bind(w http.ResponseWriter) {
	s.once.Do(func() {
		s.w, s.rc = w, http.NewResponseController(w)
		w.WriteHeader(http.StatusOK)
		_ = s.rc.Flush()
		close(s.ready)
	})
}

func (s *sseWriter) wait() error {
	select {
	case <-s.ready:
		return nil
	case <-s.ctx.Done():
		return context.Cause(s.ctx)
	}
}

func (s *sseWriter) Write(p []byte) (int, error) {
	if err := s.wait(); err != nil {
		return 0, err
	}
	if s.timeout > 0 {
		if err := s.rc.SetWriteDeadline(time.Now().Add(s.timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return 0, err
		}
	}
	return s.w.Write(p)
}

func (s *sseWriter) Flush() error {
	if err := s.wait(); err != nil {
		return err
	}
	return s.rc.Flush()
}
