//go:build scenario

package scenarios

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// host11Body is an OTLP/JSON logs body holding records first..last, each with
// its seq attribute as the collector's exporter writes it.
func host11Body(first, last uint64) []byte {
	var recs []string
	for n := first; n <= last; n++ {
		recs = append(recs, fmt.Sprintf(`{"body":{"stringValue":"record %d"},"attributes":[{"key":"seq","value":{"intValue":"%d"}}]}`, n, n))
	}
	return []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + strings.Join(recs, ",") + `]}]}]}`)
}

// The relay forwards until holdAll, then holds a request, forwarding nothing,
// until its client ends it; each arrival carries its records.
func TestHost11RelayForwardsThenHoldsUntilTheClientEnds(t *testing.T) {
	var mu sync.Mutex
	var got [][]byte
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(collector.Close)
	r := newHost11Relay(t, collector.URL+"/v1/logs")

	resp, err := http.Post(r.url+"/v1/logs", "application/json", bytes.NewReader(host11Body(1, 2)))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("forwarded post: %v %v", resp, err)
	}
	resp.Body.Close()
	if a := r.all(); len(a) != 1 || a[0].first != 1 || a[0].last != 2 || a[0].records != 2 || !a[0].forwarded {
		t.Fatalf("first arrival %+v; want 1..2, 2 records, forwarded", a)
	}

	mark := r.holdAll()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, r.url+"/v1/logs", bytes.NewReader(host11Body(3, 5)))
	posted, done := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		posted <- err
	}()
	held := r.waitHeld(t, mark, 10*time.Second)
	if held.first != 3 || held.last != 5 || held.records != 3 {
		t.Fatalf("held %+v; want 3..5", held)
	}
	select {
	case err := <-posted:
		t.Fatalf("the held request answered before its client ended it: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	ended := time.Now()
	cancel()
	if at := r.waitEnded(t, mark, 10*time.Second); at.Before(ended) {
		t.Errorf("the held request is recorded ended at %s, before its client ended it at %s", at, ended)
	}
	if err := <-posted; err == nil {
		t.Error("the held request answered; want its client's cancellation")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Errorf("the collector received %d requests; want only the one before holdAll", len(got))
	}
	if a := r.all(); a[mark].forwarded {
		t.Error("the held request is recorded forwarded")
	}
}

// With the collector down the relay breaks the connection, as the collector's
// absence would, rather than answering for it.
func TestHost11RelayBreaksTheConnectionWhenTheCollectorIsDown(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(down.Close)
	target := down.URL + "/v1/logs"
	down.Close()
	r := newHost11Relay(t, target)
	resp, err := http.Post(r.url+"/v1/logs", "application/json", bytes.NewReader(host11Body(1, 1)))
	if err == nil {
		resp.Body.Close()
		t.Fatalf("the relay answered %s for a down collector; want a broken connection", resp.Status)
	}
	if a := r.all(); len(a) != 1 || a[0].forwarded {
		t.Errorf("arrivals %+v; want one, not forwarded", a)
	}
}

func TestHost11OutcomesNeedOneOutcomePerRecord(t *testing.T) {
	good := []string{
		"ready",
		"emitted 1 1000", "delivered 1 512 512 0 100", "delivered 513 1000 488 0 110",
		"emitted 1001 1100", "failed 1001 1100 100 0 200",
		"emitted 1101 1150", "emitted 1151 1350",
		"withdrawn 300", "cancelled 1101 1150 50 0 305", "cancelled 1151 1350 200 0 306",
		"refused 1351",
	}
	log := func(lines ...string) host11Log { return parseHost11Log(strings.Join(lines, "\n")) }
	if errs := host11Outcomes(log(good...), 1350, 300); errs != nil {
		t.Fatalf("a correct run is reported wrong: %v", errs)
	}
	cases := map[string]struct {
		lines []string
		want  string
	}{
		"delivered after the withdrawal": {
			lines: append(append([]string{}, good[:9]...), "delivered 1101 1150 50 0 301", "cancelled 1151 1350 200 0 306"),
			want:  "after the withdrawal",
		},
		"a queued batch without outcome": {lines: good[:10], want: "record 1151: [], want [cancelled]"},
		"a record with two outcomes":     {lines: append(append([]string{}, good...), "dropped 1200 1200 1 0 307"), want: "record 1200: [dropped cancelled]"},
		"a renumbered record":            {lines: append(append([]string{}, good...), "mismatch 1352 1353"), want: "renumbered"},
	}
	for name, c := range cases {
		errs := host11Outcomes(log(c.lines...), 1350, 300)
		if !strings.Contains(strings.Join(errs, "\n"), c.want) {
			t.Errorf("%s: got %v; want an error naming %q", name, errs, c.want)
		}
	}
	if errs := host11Outcomes(log(good[:8]...), 1350, 0); len(errs) != 1 {
		t.Errorf("a log without withdrawal: %v; want one error", errs)
	}
}
