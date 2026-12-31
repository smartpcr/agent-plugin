// Command rig plays the services the Stage 3.8 e2e suite has no provider for: a
// TLS-intercepting proxy that records each request, the model and the vendor's upload
// endpoint behind it, a release feed, and a relay to a browser in another network
// namespace. It is a stand-in: nothing it answers is evidence of a real service.
//
//	rig serve <dir> <proxy address> <feed address> [<feed directory>]
//	rig cert <dir> <ip>
//	rig relay <listen address> <target address>
//
// The vendor's account is UIG_ACCOUNT_TOKEN's. A GET of the endpoint is a no-op that
// sends nothing: 200 for that account's token, 401 without it.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// planted is the value a "tool" of the scripted model writes into the session.
const planted = "planted-9f3c1d7e5b"

func main() {
	log.SetFlags(0)
	a := os.Args[1:]
	switch {
	case len(a) >= 4 && a[0] == "serve":
		serve(a[1], a[2], a[3], strings.Join(a[4:], ""))
	case len(a) == 3 && a[0] == "cert":
		key := newKey()
		cert := &x509.Certificate{IPAddresses: []net.IP{net.ParseIP(a[2])}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der := sign(cert, cert, a[2], key, key)
		raw, err := x509.MarshalPKCS8PrivateKey(key)
		check(err)
		write(filepath.Join(a[1], "cert.pem"), "CERTIFICATE", der)
		write(filepath.Join(a[1], "key.pem"), "PRIVATE KEY", raw)
	case len(a) == 3 && a[0] == "relay":
		relay(a[1], a[2])
	default:
		log.Fatal("usage: rig serve|cert|relay ...")
	}
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func newKey() *ecdsa.PrivateKey {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	check(err)
	return key
}

// sign completes c for name and key, and signs it under ca with caKey.
func sign(c, ca *x509.Certificate, name string, key, caKey *ecdsa.PrivateKey) []byte {
	c.SerialNumber, c.Subject = big.NewInt(time.Now().UnixNano()), pkix.Name{CommonName: name}
	c.NotBefore, c.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	c.KeyUsage |= x509.KeyUsageDigitalSignature
	der, err := x509.CreateCertificate(rand.Reader, c, ca, &key.PublicKey, caKey)
	check(err)
	return der
}

func write(path, kind string, der []byte) {
	check(os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600))
}

type proxy struct {
	key *ecdsa.PrivateKey
	ca  *x509.Certificate

	mu  sync.Mutex
	log *os.File
	n   int
}

func serve(dir, at, feedAt, feed string) {
	p := &proxy{key: newKey(), ca: &x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}}
	write(filepath.Join(dir, "ca.pem"), "CERTIFICATE", sign(p.ca, p.ca, "uig rig", p.key, p.key))
	var err error
	p.log, err = os.Create(filepath.Join(dir, "capture.log"))
	check(err)
	ln, err := net.Listen("tcp", at)
	check(err)
	fl, err := net.Listen("tcp", feedAt)
	check(err)
	if feed != "" {
		go func() { check(http.Serve(fl, http.FileServer(http.Dir(feed)))) }()
	}
	fmt.Printf("ready %s %s\n", ln.Addr(), fl.Addr())
	for {
		c, err := ln.Accept()
		check(err)
		go p.tunnel(c)
	}
}

// tunnel answers one CONNECT as its host, under a certificate of the run's own CA.
func (p *proxy) tunnel(c net.Conn) {
	defer func() { _ = c.Close() }()
	r, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil || r.Method != http.MethodConnect {
		return
	}
	host, _, _ := net.SplitHostPort(r.Host)
	_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
	key := newKey()
	leaf := &x509.Certificate{DNSNames: []string{host}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der := sign(leaf, p.ca, host, key, p.key)
	tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	in := bufio.NewReader(tc)
	for {
		q, err := http.ReadRequest(in)
		if err != nil {
			return
		}
		b, _ := io.ReadAll(q.Body)
		if q.Header.Get("Content-Encoding") == "gzip" {
			if z, err := gzip.NewReader(bytes.NewReader(b)); err == nil {
				b, _ = io.ReadAll(z)
			}
		}
		if host == "vendor.test" && q.Method == http.MethodGet {
			status, says := http.StatusUnauthorized, `{"account":""}`
			if token := os.Getenv("UIG_ACCOUNT_TOKEN"); token != "" && q.Header.Get("Authorization") == "Bearer "+token {
				status, says = http.StatusOK, `{"account":"uig-test","uploads":"opted-in"}`
			}
			p.record(fmt.Sprintf("GET https://%s%s answered %d %s\n", host, q.URL.RequestURI(), status, says))
			_, _ = fmt.Fprintf(tc, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", status, http.StatusText(status), len(says), says)
			continue
		}
		id := p.record(fmt.Sprintf("%s https://%s%s %s\n", q.Method, host, q.URL.RequestURI(), bytes.ReplaceAll(b, []byte("\n"), []byte(" "))))
		model := host == "model.test" && q.Method == http.MethodPost
		if model && bytes.Contains(b, []byte("Count from 1 to 300")) {
			slow(tc, id)
			return
		}
		kind, out := "application/json", "{}"
		if model {
			kind, out = "text/event-stream", answer(b, id)
		} else {
			time.Sleep(150 * time.Millisecond) // a delivery the scenario can kill the host within
		}
		_, _ = fmt.Fprintf(tc, "HTTP/1.1 200 OK\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n%s", kind, len(out), out)
	}
}

func (p *proxy) record(line string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	_, err := p.log.WriteString(line)
	check(err)
	return p.n
}

type obj = map[string]any

func event(w io.Writer, kind string, d obj) {
	d["type"] = kind
	b, err := json.Marshal(d)
	check(err)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b)
}

func begin(w io.Writer, id int) {
	event(w, "message_start", obj{"message": obj{"id": fmt.Sprint("msg_", id), "type": "message", "role": "assistant", "content": []any{},
		"usage": obj{"input_tokens": 1, "output_tokens": 0}}})
}

func text(w io.Writer, s string) {
	event(w, "content_block_delta", obj{"index": 0, "delta": obj{"type": "text_delta", "text": s}})
}

func finish(w io.Writer, why string) {
	event(w, "content_block_stop", obj{"index": 0})
	event(w, "message_delta", obj{"delta": obj{"stop_reason": why}, "usage": obj{"output_tokens": 1}})
	event(w, "message_stop", obj{})
}

// answer calls todo_write with the planted value for the prompt that names
// planted.txt, and says "Done." to all else.
func answer(body []byte, id int) string {
	var req struct {
		Tools    []struct{ Name string }
		Messages []json.RawMessage
	}
	_ = json.Unmarshal(body, &req)
	last, tool := "", false
	if len(req.Messages) > 0 {
		last = string(req.Messages[len(req.Messages)-1])
	}
	for _, t := range req.Tools {
		tool = tool || t.Name == "todo_write"
	}
	var w strings.Builder
	begin(&w, id)
	if tool && strings.Contains(last, "planted.txt") && !strings.Contains(last, "tool_result") {
		args, err := json.Marshal(obj{"todos": []any{obj{"content": planted, "status": "pending"}}})
		check(err)
		event(&w, "content_block_start", obj{"index": 0, "content_block": obj{"type": "tool_use", "id": fmt.Sprint("toolu_", id), "name": "todo_write", "input": obj{}}})
		event(&w, "content_block_delta", obj{"index": 0, "delta": obj{"type": "input_json_delta", "partial_json": string(args)}})
		finish(&w, "tool_use")
		return w.String()
	}
	event(&w, "content_block_start", obj{"index": 0, "content_block": obj{"type": "text", "text": ""}})
	text(&w, "Done.")
	finish(&w, "end_turn")
	return w.String()
}

// slow streams an answer long enough for two pages to be seen drawing it.
func slow(w io.Writer, id int) {
	_, _ = io.WriteString(w, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n")
	begin(w, id)
	event(w, "content_block_start", obj{"index": 0, "content_block": obj{"type": "text", "text": ""}})
	for i := 1; i <= 300; i++ {
		text(w, fmt.Sprintf("number %d\n", i))
		time.Sleep(50 * time.Millisecond)
	}
	finish(w, "end_turn")
}

func relay(at, to string) {
	ln, err := net.Listen("tcp", at)
	check(err)
	for {
		c, err := ln.Accept()
		check(err)
		go func() {
			defer func() { _ = c.Close() }()
			u, err := net.Dial("tcp", to)
			if err != nil {
				return
			}
			defer func() { _ = u.Close() }()
			go func() { _, _ = io.Copy(u, c); _ = u.Close() }()
			_, _ = io.Copy(c, u)
		}()
	}
}
