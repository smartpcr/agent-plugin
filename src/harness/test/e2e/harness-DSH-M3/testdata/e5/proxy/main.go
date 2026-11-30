// Command e5proxy is the trusted TLS reverse proxy of the ephemeral E5: it
// serves the pair on -listen and forwards every request under -prefix, the
// prefix stripped and the Host kept, to -upstream over TLS verified against
// the same certificate.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
)

func main() {
	listen := flag.String("listen", "", "host:port")
	prefix := flag.String("prefix", "/dsh", "path prefix")
	upstream := flag.String("upstream", "", "https://host:port")
	cert := flag.String("cert", "", "PEM certificate")
	key := flag.String("key", "", "PEM key")
	forward := flag.String("forward", "", "with -listen: relay plain TCP from -listen to this host:port")
	flag.Parse()
	if *forward != "" {
		relay(*listen, *forward)
		return
	}
	up, err := url.Parse(*upstream)
	if err != nil || up.Host == "" {
		log.Fatalf("-upstream %q: %v", *upstream, err)
	}
	pem, err := os.ReadFile(*cert)
	if err != nil {
		log.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		log.Fatalf("%s holds no certificate", *cert)
	}
	p := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(up)
			r.Out.Host = r.In.Host
			r.Out.URL.Path = strings.TrimPrefix(r.In.URL.Path, *prefix)
			if r.Out.URL.Path == "" {
				r.Out.URL.Path = "/"
			}
			r.Out.URL.RawPath = ""
			r.SetXForwarded()
		},
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true},
		FlushInterval: -1,
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != *prefix && !strings.HasPrefix(r.URL.Path, *prefix+"/") {
			http.NotFound(w, r)
			return
		}
		p.ServeHTTP(w, r)
	})
	log.Printf("e5proxy %s%s -> %s", *listen, *prefix, up)
	log.Fatal(http.ListenAndServeTLS(*listen, *cert, *key, h))
}

// relay accepts on listen and pipes each connection to to: the second
// machine's DevTools, which Chromium binds to loopback only.
func relay(listen, to string) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		log.Fatal(err)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go func() {
			defer c.Close()
			u, err := net.Dial("tcp", to)
			if err != nil {
				return
			}
			defer u.Close()
			go io.Copy(u, c)
			io.Copy(c, u)
		}()
	}
}
