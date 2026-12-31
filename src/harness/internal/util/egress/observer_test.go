package egress_test

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// An observer sees the requests of a client built before it was attached, with the
// permit's kind and how each ended; it sees none that the permit refused, and none
// once it is detached.
func TestAttachObservesClientsAlreadyHandedOut(t *testing.T) {
	srv := newCountingServer(t, nil)
	refused := errors.New("refused by the launch")
	var refuse bool
	svc := egress.New(egress.Config{Observe: func(*http.Request) error {
		if refuse {
			return refused
		}
		return nil
	}})
	t.Cleanup(svc.CloseIdleConnections)
	c, err := svc.Client("model-request", permit.New(t, "model-request", srv.URL), egress.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	attach := func(name string) func() {
		return svc.Attach(func(kind string, req *http.Request) func(*http.Response, error) {
			seen = append(seen, name+" "+kind+" "+req.Method+" "+req.URL.Path)
			return func(resp *http.Response, err error) {
				if err != nil {
					seen = append(seen, name+" failed")
					return
				}
				seen = append(seen, name+" "+resp.Status)
			}
		})
	}
	detachA, detachB := attach("a"), attach("b")
	send := func(path string) error {
		resp, err := post(t, c, srv.URL+path, "{}")
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "ok" {
			t.Errorf("the caller read %q, %v", b, err)
		}
		return nil
	}
	if err := send("/both"); err != nil {
		t.Fatal(err)
	}
	refuse = true
	if err := send("/refused"); !errors.Is(err, refused) {
		t.Fatalf("err = %v, want the launch's refusal", err)
	}
	refuse = false
	detachA()
	detachA()
	if err := send("/one"); err != nil {
		t.Fatal(err)
	}
	detachB()
	if err := send("/none"); err != nil {
		t.Fatal(err)
	}
	want := []string{"a model-request POST /both", "b model-request POST /both", "a 200 OK", "b 200 OK",
		"b model-request POST /one", "b 200 OK"}
	if !slices.Equal(seen, want) {
		t.Errorf("seen = %q, want %q", seen, want)
	}
}
