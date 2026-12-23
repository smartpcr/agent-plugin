package egress_test

import (
	"bufio"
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
	select { // log.Print has written by the time it returns
	case got := <-logged:
		if !strings.HasSuffix(got, "another line\n") {
			t.Fatalf("another line was written as %q", got)
		}
	default:
		t.Fatal("another line was dropped")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	idle, served := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(served)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
			return // hangs up, so the client ends too
		}
		if _, err := io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"); err != nil {
			return
		}
		select {
		case <-idle:
			io.WriteString(c, "Bearer token-7f3a")
		case <-t.Context().Done():
		}
		<-t.Context().Done()
	}()
	// The endpoint ends however the test does: the closed listener ends Accept, the
	// deadline a read, and the test's context, done before any cleanup, the rest.
	t.Cleanup(func() { ln.Close(); <-served })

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
