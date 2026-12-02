package wsconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fixture is one test server whose handler accepts a socket and runs serve on it.
type fixture struct {
	srv  *httptest.Server
	reg  *Registry
	ends chan error // serve's result, once per accepted socket
	hdrs chan http.Header
}

func newFixture(t *testing.T, l Limits, serve func(ctx context.Context, c *Conn) error) *fixture {
	t.Helper()
	f := &fixture{reg: &Registry{}, ends: make(chan error, 4), hdrs: make(chan http.Header, 4)}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := f.reg.Accept(w, r, l)
		if err != nil {
			return
		}
		f.hdrs <- w.Header().Clone()
		f.ends <- serve(r.Context(), c)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) url() string { return "ws" + strings.TrimPrefix(f.srv.URL, "http") }

func (f *fixture) dial(t *testing.T, o DialOptions) *Conn {
	t.Helper()
	if o.Client == nil {
		o.Client = f.srv.Client()
	}
	c, _, err := Dial(context.Background(), f.url(), o)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.ws.CloseNow() })
	return c
}

func (f *fixture) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-f.ends:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the server's Run did not return")
		return nil
	}
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// echo runs a socket that sends every input back.
func echo(ctx context.Context, c *Conn) error {
	down := make(chan []byte)
	return c.Run(ctx, func(p []byte) error {
		select {
		case down <- p:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, down)
}

// TestAcceptRefusesForeignOrigin is DH-T-WS-1's library half: a cross-origin
// upgrade and a plain GET are answered with an HTTP status and no socket opens.
// Credential and Host refusal are the web host's admission, run before Accept.
func TestAcceptRefusesForeignOrigin(t *testing.T) {
	f := newFixture(t, Limits{}, echo)
	h := http.Header{"Origin": {"http://evil.example"}}
	_, resp, err := Dial(ctxT(t), f.url(), DialOptions{Client: f.srv.Client(), Header: h})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin: err %v, response %v; want 403", err, resp)
	}
	plain, err := f.srv.Client().Get(f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = plain.Body.Close()
	if plain.StatusCode < 400 {
		t.Fatalf("plain GET: status %d, want a refusal", plain.StatusCode)
	}
	if n := f.reg.Len(); n != 0 {
		t.Fatalf("open sockets after refusals: %d", n)
	}
	same := http.Header{"Origin": {f.srv.URL}}
	c := f.dial(t, DialOptions{Header: same})
	if err := c.Send(ctxT(t), []byte("ok")); err != nil {
		t.Fatal(err)
	}
	if p, err := c.Receive(ctxT(t)); err != nil || string(p) != "ok" {
		t.Fatalf("same origin echo: %q, %v", p, err)
	}
}

// TestBinaryInOrderAndCloseCodes is DH-T-WS-2: binary input and output in order
// from a Go client; a text frame closes 1003 and an oversized one 1009.
func TestBinaryInOrderAndCloseCodes(t *testing.T) {
	f := newFixture(t, Limits{MaxMessageBytes: 1024}, echo)
	c := f.dial(t, DialOptions{})
	ctx := ctxT(t)
	for i := range 50 {
		if err := c.Send(ctx, []byte(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 50 {
		p, err := c.Receive(ctx)
		if err != nil || string(p) != fmt.Sprint(i) {
			t.Fatalf("message %d: %q, %v", i, p, err)
		}
	}
	if err := c.ws.Write(ctx, websocket.MessageText, []byte("text")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Receive(ctx); !errors.Is(err, ErrPeerClosed) || CloseCode(err) != 1003 {
		t.Fatalf("after a text frame: %v (code %d), want close 1003", err, CloseCode(err))
	}
	if err := f.end(t); !errors.Is(err, ErrText) {
		t.Fatalf("Run: %v, want ErrText", err)
	}

	big := f.dial(t, DialOptions{})
	if err := big.Send(ctx, bytes.Repeat([]byte("x"), 2048)); err != nil {
		t.Fatal(err)
	}
	if _, err := big.Receive(ctx); CloseCode(err) != 1009 {
		t.Fatalf("after an oversized message: %v (code %d), want close 1009", err, CloseCode(err))
	}
	if err := f.end(t); !errors.Is(err, ErrTooBig) {
		t.Fatalf("Run: %v, want ErrTooBig", err)
	}
}

// TestSlowReaderIsClosedWithoutBlockingTheProducer is DH-T-WS-3: a client that
// stops reading is closed at the outbox limit or the write deadline; every send
// of the producer returns promptly and the outbox never passes its limit.
func TestSlowReaderIsClosedWithoutBlockingTheProducer(t *testing.T) {
	const limit = 256 << 10
	var slowest atomic.Int64
	var conn atomic.Pointer[Conn]
	var producers sync.WaitGroup
	t.Cleanup(producers.Wait)
	f := newFixture(t, Limits{OutboxBytes: limit, WriteTimeout: 300 * time.Millisecond}, func(ctx context.Context, c *Conn) error {
		conn.Store(c)
		down := make(chan []byte)
		ended := make(chan struct{})
		producers.Add(1)
		go func() {
			defer producers.Done()
			chunk := bytes.Repeat([]byte("y"), 32<<10)
			for {
				start := time.Now()
				select {
				case down <- chunk:
				case <-ended:
					return
				}
				if d := time.Since(start); int64(d) > slowest.Load() {
					slowest.Store(int64(d))
				}
			}
		}()
		err := c.Run(ctx, nil, down)
		close(ended)
		return err
	})
	f.dial(t, DialOptions{}) // never reads
	err := f.end(t)
	if !errors.Is(err, ErrOutboxFull) && !errors.Is(err, ErrWriteTimeout) {
		t.Fatalf("Run: %v, want ErrOutboxFull or ErrWriteTimeout", err)
	}
	if d := time.Duration(slowest.Load()); d > time.Second {
		t.Fatalf("the producer was blocked for %v", d)
	}
	if p := conn.Load().peak.Load(); p > limit {
		t.Fatalf("outbox peak %d bytes, over the %d limit", p, limit)
	}
}

// TestHeartbeatOwnerAndHostEndTheSocket is DH-T-WS-4.
func TestHeartbeatOwnerAndHostEndTheSocket(t *testing.T) {
	t.Run("a peer that stops answering pings is dead", func(t *testing.T) {
		f := newFixture(t, Limits{PingEvery: 20 * time.Millisecond, DeadAfter: 150 * time.Millisecond}, echo)
		f.dial(t, DialOptions{}) // never reads, so never answers a ping
		if err := f.end(t); !errors.Is(err, ErrDead) {
			t.Fatalf("Run: %v, want ErrDead", err)
		}
	})
	t.Run("a peer that answers stays open", func(t *testing.T) {
		f := newFixture(t, Limits{PingEvery: 20 * time.Millisecond, DeadAfter: 150 * time.Millisecond}, echo)
		c := f.dial(t, DialOptions{})
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		if _, err := c.Receive(ctx); err == nil || CloseCode(err) != -1 {
			t.Fatalf("an answering peer was closed: %v", err)
		}
	})
	t.Run("the owner's end closes 1001", func(t *testing.T) {
		owner, stop := context.WithCancel(context.Background())
		f := newFixture(t, Limits{}, func(ctx context.Context, c *Conn) error {
			return echo(owner, c)
		})
		c := f.dial(t, DialOptions{})
		got, received := make(chan error, 1), make(chan struct{})
		t.Cleanup(func() { <-received })
		go func() {
			defer close(received)
			_, err := c.Receive(ctxT(t))
			got <- err
		}()
		stop()
		if err := <-got; CloseCode(err) != 1001 {
			t.Fatalf("client: %v (code %d), want close 1001", err, CloseCode(err))
		}
		if err := f.end(t); !errors.Is(err, ErrGone) {
			t.Fatalf("Run: %v, want ErrGone", err)
		}
	})
	t.Run("closing the registry leaves no open socket", func(t *testing.T) {
		f := newFixture(t, Limits{}, echo)
		c := f.dial(t, DialOptions{})
		if err := c.Send(ctxT(t), []byte("up")); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Receive(ctxT(t)); err != nil {
			t.Fatal(err)
		}
		got, received := make(chan error, 1), make(chan struct{})
		t.Cleanup(func() { <-received })
		go func() {
			defer close(received)
			_, err := c.Receive(ctxT(t))
			got <- err
		}()
		if err := f.reg.Close(ctxT(t)); err != nil {
			t.Fatal(err)
		}
		if err := <-got; CloseCode(err) != 1001 {
			t.Fatalf("client: %v (code %d), want close 1001", err, CloseCode(err))
		}
		if err := f.end(t); !errors.Is(err, ErrHostClosing) {
			t.Fatalf("Run: %v, want ErrHostClosing", err)
		}
		if n := f.reg.Len(); n != 0 {
			t.Fatalf("open sockets: %d", n)
		}
		if _, _, err := Dial(ctxT(t), f.url(), DialOptions{Client: f.srv.Client()}); err == nil {
			t.Fatal("a closed registry accepted a socket")
		} else if CloseCode(err) != -1 {
			t.Fatalf("a closed registry upgraded before refusing: %v", err)
		}
	})
	t.Run("a closed producer drains and closes 1000", func(t *testing.T) {
		f := newFixture(t, Limits{}, func(ctx context.Context, c *Conn) error {
			down := make(chan []byte, 2)
			down <- []byte("a")
			down <- []byte("b")
			close(down)
			return c.Run(ctx, nil, down)
		})
		c := f.dial(t, DialOptions{})
		for _, want := range []string{"a", "b"} {
			if p, err := c.Receive(ctxT(t)); err != nil || string(p) != want {
				t.Fatalf("got %q, %v; want %q", p, err, want)
			}
		}
		if _, err := c.Receive(ctxT(t)); CloseCode(err) != 1000 {
			t.Fatalf("client: %v (code %d), want close 1000", err, CloseCode(err))
		}
		if err := f.end(t); err != nil {
			t.Fatalf("Run: %v, want nil", err)
		}
	})
}

// TestCompressionOffAndDialThroughProxy is DH-T-WS-5.
func TestCompressionOffAndDialThroughProxy(t *testing.T) {
	f := newFixture(t, Limits{}, echo)
	f.dial(t, DialOptions{Limits: Limits{Compression: true}}) // the client offers deflate
	if ext := (<-f.hdrs).Get("Sec-WebSocket-Extensions"); ext != "" {
		t.Fatalf("default handshake negotiated %q, want no extension", ext)
	}
	on := newFixture(t, Limits{Compression: true}, echo)
	on.dial(t, DialOptions{Limits: Limits{Compression: true}})
	if ext := (<-on.hdrs).Get("Sec-WebSocket-Extensions"); !strings.Contains(ext, "permessage-deflate") {
		t.Fatalf("configured compression negotiated %q", ext)
	}

	if _, _, err := Dial(ctxT(t), f.url(), DialOptions{}); !errors.Is(err, ErrNoClient) {
		t.Fatalf("Dial without a client: %v, want ErrNoClient", err)
	}
	var proxied atomic.Value
	proxy := newFixture(t, Limits{}, echo)
	inner := proxy.srv.Config.Handler
	proxy.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Store(r.URL.String())
		inner.ServeHTTP(w, r)
	})
	pu, _ := url.Parse(proxy.srv.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	target := "ws://upstream.invalid/socket"
	c, _, err := Dial(ctxT(t), target, DialOptions{Client: client, Header: http.Header{"Origin": {"http://upstream.invalid"}}})
	if err != nil {
		t.Fatalf("Dial through the proxy: %v", err)
	}
	defer func() { _ = c.ws.CloseNow() }()
	if got, _ := proxied.Load().(string); got != "http://upstream.invalid/socket" {
		t.Fatalf("the proxy saw %q, want the absolute target", got)
	}
}

// TestEmptyMessagesFillTheOutbox: an empty message costs outbox room too, so a
// producer flooding a peer that never reads with empty output is closed 1013
// instead of queueing without bound.
func TestEmptyMessagesFillTheOutbox(t *testing.T) {
	o := newOutbox(4096)
	n := 0
	for o.push(nil) {
		n++
		if n > 4096 {
			t.Fatal("the outbox took more than 4096 empty messages under a 4096-byte limit")
		}
	}
	if want := 4096 / msgCost; n != want {
		t.Fatalf("queued %d empty messages, want %d", n, want)
	}

	var conn atomic.Pointer[Conn]
	var producers sync.WaitGroup
	t.Cleanup(producers.Wait)
	f := newFixture(t, Limits{OutboxBytes: 4096, WriteTimeout: 10 * time.Second}, func(ctx context.Context, c *Conn) error {
		conn.Store(c)
		down := make(chan []byte)
		ended := make(chan struct{})
		producers.Add(1)
		go func() {
			defer producers.Done()
			for {
				select {
				case down <- []byte{}:
				case <-ended:
					return
				}
			}
		}()
		err := c.Run(ctx, nil, down)
		close(ended)
		return err
	})
	f.dial(t, DialOptions{}) // never reads
	if err := f.end(t); !errors.Is(err, ErrOutboxFull) {
		t.Fatalf("Run: %v, want ErrOutboxFull", err)
	}
	if p := conn.Load().peak.Load(); p > 4096 {
		t.Fatalf("outbox peak %d, over the 4096 limit", p)
	}
}

// TestRegistryCloseHonoursItsContext: sockets accepted but not run, whose peers
// never answer the close handshake, hold Registry.Close no longer than its
// context, and are closed together rather than one after another.
func TestRegistryCloseHonoursItsContext(t *testing.T) {
	f := newFixture(t, Limits{}, func(_ context.Context, c *Conn) error {
		<-c.Done()
		return nil
	})
	for range 3 {
		f.dial(t, DialOptions{}) // never reads, so never answers the close
	}
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for f.reg.Len() < 3 && time.Now().Before(deadline) {
		<-tick.C
	}
	if n := f.reg.Len(); n != 3 {
		t.Fatalf("open sockets: %d, want 3", n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := f.reg.Close(ctx)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Close took %v under a 200ms context (err %v)", d, err)
	}
	if err == nil {
		t.Fatal("Close reported every socket ended while their handshakes were still waiting")
	}
}
