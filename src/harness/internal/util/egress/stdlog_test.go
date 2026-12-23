package egress_test

import (
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

type lines chan string

func (l lines) Write(p []byte) (int, error) {
	l <- string(p)
	return len(p), nil
}

// net/http itself logs what an endpoint sends on an idle connection; the standard
// logger's writer keeps the line and drops what it quotes.
func TestStdLogQuotesNoUnsolicitedResponse(t *testing.T) {
	logged := make(lines, 4)
	was := log.Writer()
	log.SetOutput(egress.StdLog(logged))
	t.Cleanup(func() { log.SetOutput(was) })

	log.Print("another line")
	if got := <-logged; !strings.HasSuffix(got, "another line\n") {
		t.Fatalf("another line was written as %q", got)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	read, idle, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer close(done)
		defer c.Close()
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
		<-idle
		io.WriteString(c, "Bearer token-7f3a")
		<-read
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); <-done })
	defer close(read)

	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	resp, err := egress.Over(tr).Get("http://" + ln.Addr().String())
	close(idle)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	select {
	case got := <-logged:
		if !strings.Contains(got, "Unsolicited response") || strings.Contains(got, "token") {
			t.Fatalf("the unsolicited response was logged as %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("net/http logged no unsolicited response")
	}
}
