// Command egressrecorder is the recording proxy of the Stage 5.10 suite
// (DH-E-BUNDLE-3, TC-24s): an HTTP forward proxy on -listen that relays every
// CONNECT tunnel and plain-HTTP request and appends one line per request to
// -log before relaying it -- "CONNECT host:port" for a tunnel, "<METHOD> <URL>"
// for a plain request -- the forms the scenario's egressHost reads. A request
// it cannot read is logged as "UNREAD <remote>" (a line naming no host, which
// the scenario counts as egress) and refused. It never terminates TLS, so it
// sees the destination of each tunnel and none of its bytes. -also names a
// second file that receives the same lines: the suite's own copy, which outlives
// the scenario's temporary directory.
package main

import (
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
	srv := &http.Server{Handler: &recorder{files: files}, ReadHeaderTimeout: 30 * time.Second}
	log.Fatal(srv.Serve(ln))
}

type recorder struct {
	mu    sync.Mutex
	files []*os.File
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
	up, err := net.DialTimeout("tcp", req.Host, 30*time.Second)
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
	resp, err := http.DefaultTransport.RoundTrip(out)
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
