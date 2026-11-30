// Command egressrecorder is the recording proxy of the Stage 5.10 suite
// (DH-E-BUNDLE-3, TC-24s): an HTTP forward proxy on -listen that relays every
// CONNECT tunnel and plain-HTTP request and appends one line per request to
// -log before relaying it -- "CONNECT host:port" for a tunnel, "<METHOD> <URL>"
// for a plain request -- the forms the scenario's egressHost reads. A request
// it cannot read is logged as "UNREAD <remote>" (a line naming no host, which
// the scenario counts as egress) and refused. It never terminates TLS, so it
// sees the destination of each tunnel and none of its bytes. -also names a
// second file that receives the same lines: the suite's own copy, which outlives
// the scenario's temporary directory. -gateway names the unix socket of an
// egressjail gateway (testdata/egress/jail): every upstream dial then goes
// through it, the recorder's only route out of the jail.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

func main() {
	listen := flag.String("listen", "", "host:port")
	logPath := flag.String("log", "", "the request log, one line per request")
	also := flag.String("also", "", "an optional copy of the request log")
	gateway := flag.String("gateway", "", "an egressjail gateway's unix socket for every upstream dial")
	flag.Parse()
	if *listen == "" || *logPath == "" {
		log.Fatal("-listen and -log are required")
	}
	f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	files := []*os.File{f}
	if *also != "" {
		c, err := os.OpenFile(*also, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			log.Fatal(err)
		}
		files = append(files, c)
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("egressrecorder: listening on %s, logging to %s", ln.Addr(), *logPath)
	rec := &recorder{files: files, dial: (&net.Dialer{Timeout: 30 * time.Second}).DialContext}
	if *gateway != "" {
		rec.dial = viaGateway(*gateway)
	}
	rec.transport = &http.Transport{DialContext: rec.dial}
	srv := &http.Server{Handler: rec, ReadHeaderTimeout: 30 * time.Second}
	log.Fatal(srv.Serve(ln))
}

type recorder struct {
	mu        sync.Mutex
	files     []*os.File
	dial      func(ctx context.Context, network, addr string) (net.Conn, error)
	transport http.RoundTripper
}

// viaGateway dials addr through the gateway at sock: it sends "host:port\n"
// and reads one line, "ok" or the gateway's refusal; then the socket is the
// connection.
func viaGateway(sock string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(c, addr+"\n"); err != nil {
			c.Close()
			return nil, err
		}
		var line []byte
		for b := make([]byte, 1); len(line) < 512; line = append(line, b[0]) {
			if _, err := c.Read(b); err != nil {
				c.Close()
				return nil, err
			}
			if b[0] == '\n' {
				break
			}
		}
		if string(line) != "ok" {
			c.Close()
			return nil, errors.New("gateway: " + string(line))
		}
		return c, nil
	}
}

// note appends line to the log and syncs it, so a log read after the run holds
// every request relayed.
func (r *recorder) note(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	line = strings.NewReplacer("\r", " ", "\n", " ").Replace(line)
	for _, f := range r.files {
		if _, err := f.WriteString(line + "\n"); err == nil {
			_ = f.Sync()
		}
	}
}

var hop = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch {
	case req.Method == http.MethodConnect && req.Host != "":
		r.note("CONNECT " + req.Host)
		r.tunnel(w, req)
	case req.URL.IsAbs() && req.URL.Host != "":
		r.note(req.Method + " " + req.URL.String())
		r.forward(w, req)
	default:
		r.note("UNREAD " + req.RemoteAddr)
		http.Error(w, "not a proxy request", http.StatusBadRequest)
	}
}

func (r *recorder) tunnel(w http.ResponseWriter, req *http.Request) {
	up, err := r.dial(req.Context(), "tcp", req.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return
	}
	down, buf, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	if _, err := down.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		up.Close()
		down.Close()
		return
	}
	go func() {
		if n := buf.Reader.Buffered(); n > 0 {
			b, _ := buf.Reader.Peek(n)
			_, _ = up.Write(b)
		}
		_, _ = io.Copy(up, down)
		up.Close()
	}()
	_, _ = io.Copy(down, up)
	down.Close()
}

func (r *recorder) forward(w http.ResponseWriter, req *http.Request) {
	out := req.Clone(req.Context())
	out.RequestURI = ""
	for _, h := range hop {
		out.Header.Del(h)
	}
	resp, err := r.transport.RoundTrip(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, h := range hop {
		resp.Header.Del(h)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
