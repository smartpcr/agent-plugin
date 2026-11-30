// Command egressjail is the Stage 5.10 suite's enforced route out (DH-E-BUNDLE-3,
// TC-24s). "egressjail run" starts a command in a new user and network
// namespace that holds only loopback, so no process of it can reach any other
// address by TCP, UDP or DNS, however short-lived. Its one way out is the
// gateway this process serves, outside the namespace, on a unix socket: a
// client sends "host:port\n", the gateway dials it when the host is allowed,
// answers "ok\n" or "refused <why>\n", logs "DIAL host:port" or
// "REFUSED host:port", and relays the bytes. The recorder dials through it
// (egressrecorder -gateway). "egressjail probe" is the suite's control: it
// tries a short-lived direct TCP connection, a UDP datagram, a DNS lookup, and
// tunnels through a proxy, and prints one "check <name> ok|fail <detail>" line
// for each.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// innerArg marks the re-exec of this binary inside the namespace.
const innerArg = "__egressjail_inner"

func main() {
	log.SetFlags(0)
	if len(os.Args) > 1 && os.Args[1] == innerArg {
		inner(os.Args[2:]) // does not return
	}
	if len(os.Args) < 2 {
		log.Fatal("usage: egressjail run|probe ...")
	}
	switch os.Args[1] {
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		sock := fs.String("gateway", "", "the gateway's unix socket")
		logPath := fs.String("log", "", "the gateway's log")
		allow := fs.String("allow", "", "the hosts the gateway dials, comma-separated; *.suffix allowed")
		_ = fs.Parse(os.Args[2:])
		if *sock == "" || *logPath == "" || *allow == "" || fs.NArg() == 0 {
			log.Fatal("run: -gateway, -log, -allow and a command are required")
		}
		g, err := serveGateway(*sock, *logPath, strings.Split(*allow, ","))
		if err != nil {
			log.Fatal(err)
		}
		code := jailed(fs.Args())
		g.Close()
		os.Exit(code)
	case "probe":
		probe(os.Args[2:])
	default:
		log.Fatalf("unknown mode %q", os.Args[1])
	}
}

type gateway struct {
	ln    net.Listener
	mu    sync.Mutex
	log   *os.File
	allow []string
}

func serveGateway(sock, logPath string, allow []string) (*gateway, error) {
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		ln.Close()
		return nil, err
	}
	g := &gateway{ln: ln, log: f, allow: allow}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go g.serve(c)
		}
	}()
	return g, nil
}

func (g *gateway) Close() {
	g.ln.Close()
	g.mu.Lock()
	g.log.Close()
	g.mu.Unlock()
}

func (g *gateway) note(line string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, _ = g.log.WriteString(line + "\n")
	_ = g.log.Sync()
}

func allowed(host string, allow []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, a := range allow {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == host || (strings.HasPrefix(a, "*.") && strings.HasSuffix(host, a[1:])) {
			return true
		}
	}
	return false
}

func (g *gateway) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	if err != nil {
		return
	}
	addr := strings.TrimSpace(line)
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !allowed(host, g.allow) {
		g.note("REFUSED " + addr)
		fmt.Fprintf(c, "refused %s is not an allowed host\n", addr)
		return
	}
	up, err := net.DialTimeout("tcp", addr, 30*time.Second)
	if err != nil {
		g.note("FAILED " + addr)
		fmt.Fprintf(c, "refused %v\n", err)
		return
	}
	defer up.Close()
	g.note("DIAL " + addr)
	if _, err := io.WriteString(c, "ok\n"); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(up, r)
		if t, ok := up.(*net.TCPConn); ok {
			_ = t.CloseWrite()
		}
	}()
	_, _ = io.Copy(c, up)
}

func probe(args []string) {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	direct := fs.String("direct", "", "ip:port to connect to directly, then close at once")
	udp := fs.String("udp", "", "ip:port to send one UDP datagram to")
	lookup := fs.String("lookup", "", "a host name to resolve")
	proxy := fs.String("proxy", "", "the proxy's host:port for -via and -denied")
	via := fs.String("via", "", "host:port to tunnel to through -proxy, then shake hands with over TLS")
	denied := fs.String("denied", "", "host:port to tunnel to through -proxy")
	_ = fs.Parse(args)
	report := func(name string, err error, ok string) {
		if err != nil {
			fmt.Printf("check %s fail %v\n", name, err)
		} else {
			fmt.Printf("check %s ok %s\n", name, ok)
		}
	}
	if *direct != "" {
		c, err := net.DialTimeout("tcp", *direct, 5*time.Second)
		if err == nil {
			c.Close()
		}
		report("direct-tcp", err, *direct)
	}
	if *udp != "" {
		c, err := net.Dial("udp", *udp)
		if err == nil {
			_, err = c.Write([]byte{0})
			c.Close()
		}
		report("direct-udp", err, *udp)
	}
	if *lookup != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		addrs, err := net.DefaultResolver.LookupHost(ctx, *lookup)
		cancel()
		report("dns", err, strings.Join(addrs, ","))
	}
	if *via != "" {
		c, err := tunnel(*proxy, *via)
		detail := ""
		if err == nil {
			host, _, _ := net.SplitHostPort(*via)
			t := tls.Client(c, &tls.Config{ServerName: host})
			_ = t.SetDeadline(time.Now().Add(15 * time.Second))
			if err = t.Handshake(); err == nil {
				detail = "TLS with " + t.ConnectionState().PeerCertificates[0].Subject.CommonName
			}
			t.Close()
		}
		report("via-proxy", err, detail)
	}
	if *denied != "" {
		c, err := tunnel(*proxy, *denied)
		if err == nil {
			c.Close()
		}
		report("denied-via-proxy", err, *denied)
	}
}

// tunnel opens a CONNECT tunnel to addr through the HTTP proxy at proxy.
func tunnel(proxy, addr string) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", proxy, 5*time.Second)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr)
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		c.Close()
		return nil, fmt.Errorf("the proxy answered %s", resp.Status)
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}
