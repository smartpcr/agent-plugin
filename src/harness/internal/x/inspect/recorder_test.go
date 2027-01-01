package inspect_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
)

func echo(t *testing.T, answer string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "sid=resp-cookie-1")
		w.Header().Set("Location", "/next?code=resp-code-2&page=3")
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Every place a credential can stand in is masked, by its name, or by its value
// where the secret store has released it, while what is no credential stays.
func TestStoredExchangeHoldsNoCredential(t *testing.T) {
	const released = "rel-v@lue/9"
	srv := echo(t, `{"access_token":"resp-body-3","note":"kept `+released+`","escaped_secret":"a\"resp-body-4"}`)
	rec := inspect.NewRecorder(inspect.Options{Bodies: true, Released: func() secret.Snapshot { return secret.NewSnapshot(secret.Released{Value: secret.NewValue(released)}) }})
	body := send(t, capturing(t, rec, srv.URL), http.MethodPost,
		srv.URL+"/v1/"+url.PathEscape(released)+"?q="+url.QueryEscape(released)+"&%61pi_key=enc-name-5&page=2",
		"grant_type=refresh&refresh_token=req-body-6&scope=read",
		http.Header{"X-Goog-Api-Key": {"hdr-7"}, "Referer": {"https://user:pw-8@example.com/?sig=ref-9&lang=en"}, "X-Note": {"see " + released}})
	if !strings.Contains(body, "resp-body-3") {
		t.Fatalf("the caller read %q: masking changed the traffic", body)
	}
	e, ok := rec.Get(rec.Recent(1)[0].ID)
	if !ok {
		t.Fatal("no exchange")
	}
	stored := encoded(t, e)
	for _, leak := range []string{"resp-cookie-1", "resp-code-2", "resp-body-3", "resp-body-4", "enc-name-5", "req-body-6", "hdr-7", "pw-8", "ref-9",
		released, url.PathEscape(released), url.QueryEscape(released)} {
		if strings.Contains(stored, leak) {
			t.Errorf("%q is stored:\n%s", leak, stored)
		}
	}
	for _, kept := range []string{"page=2", "page=3", "lang=en", "scope=read", "grant_type=refresh", "kept ***", "see ***"} {
		if !strings.Contains(stored, kept) {
			t.Errorf("%q is gone:\n%s", kept, stored)
		}
	}
	if e.ResponseBytes != int64(len(body)) || e.RequestBytes == 0 || e.Total < e.FirstByte {
		t.Errorf("sizes and times = %d %d %s %s", e.RequestBytes, e.ResponseBytes, e.FirstByte, e.Total)
	}
}

// A stored body is a prefix, and a credential that the cut goes through is masked
// whole: by value when released, by name when its field is cut off.
func TestBodyPrefixHoldsNoPartOfACredential(t *testing.T) {
	const released = "released-credential-value"
	for name, answer := range map[string]string{
		"released": strings.Repeat("x", 90) + released + strings.Repeat("y", 100),
		"field":    `{"pad":"` + strings.Repeat("x", 60) + `","api_key":"unreleased-` + strings.Repeat("z", 100) + `"}`,
	} {
		srv := echo(t, answer)
		rec := inspect.NewRecorder(inspect.Options{Bodies: true, MaxBodyBytes: 100, Released: func() secret.Snapshot { return secret.NewSnapshot(secret.Released{Value: secret.NewValue(released)}) }})
		send(t, capturing(t, rec, srv.URL), http.MethodGet, srv.URL, "", nil)
		e := rec.Recent(1)[0]
		if !e.Truncated || !strings.Contains(e.ResponseBody, "***") || strings.Contains(e.ResponseBody, "released") {
			t.Errorf("%s: truncated %v, body %q", name, e.Truncated, e.ResponseBody)
		}
	}
	srv := echo(t, "plain")
	rec := inspect.NewRecorder(inspect.Options{})
	send(t, capturing(t, rec, srv.URL), http.MethodPost, srv.URL, "sent", nil)
	if e := rec.Recent(1)[0]; e.ResponseBody != "" || e.RequestBody != "" || e.ResponseBytes != 5 || e.RequestBytes != 4 {
		t.Errorf("without Bodies the exchange is %+v", e)
	}
}

// A released value can be longer than what is held of a body, and its spelling longer
// still. Whichever part of it is held is masked, sent and answered, and so is the
// part of one that a body closed early ends with.
func TestLongReleasedValueAcrossTheCutIsMasked(t *testing.T) {
	const limit = 1000
	releasing := func(v string) *inspect.Recorder {
		return inspect.NewRecorder(inspect.Options{Bodies: true, MaxBodyBytes: limit, Released: func() secret.Snapshot { return secret.NewSnapshot(secret.Released{Value: secret.NewValue(v)}) }})
	}
	for _, size := range []int{limit, 16 << 10, 64 << 10, 200 << 10} {
		var b strings.Builder
		for i := 0; b.Len() < size; i++ {
			fmt.Fprintf(&b, "LEAK%d/<é \n", i)
		}
		long := b.String()
		quoted, err := json.Marshal(long)
		if err != nil {
			t.Fatal(err)
		}
		inner := string(quoted[1 : len(quoted)-1])
		slashed := strings.ReplaceAll(inner, "/", `\/`)
		nested, err := json.Marshal(`{"a":"` + slashed + `"}`)
		if err != nil {
			t.Fatal(err)
		}
		pad := strings.Repeat("x", limit-20)
		for name, body := range map[string]string{
			"plain":              pad + long + "end",
			"JSON":               `{"n":"` + pad + inner + `"}`,
			"JSON, other escape": `{"n":"` + pad + slashed + `"}`,
			"JSON in JSON":       `{"n":"` + pad + `","b":` + string(nested) + `}`,
			"form":               "n=" + pad + "&v=" + url.QueryEscape(long) + "&z=1",
		} {
			srv := echo(t, body)
			rec := releasing(long)
			send(t, capturing(t, rec, srv.URL), http.MethodPost, srv.URL, body, nil)
			e := rec.Recent(1)[0]
			for of, got := range map[string]string{"request": e.RequestBody, "response": e.ResponseBody} {
				if strings.Contains(got, "LEAK") || !strings.Contains(got, pad) || len(got) > limit || !e.Truncated {
					t.Errorf("%s, a value of %d bytes: truncated %v, %s body of %d bytes ends %q", name, size, e.Truncated, of, len(got), got[max(0, len(got)-60):])
				}
			}
		}
	}

	srv := echo(t, "answer: released-val and the rest")
	rec := releasing("released-value")
	resp, err := capturing(t, rec, srv.URL).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, len("answer: released-val"))); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if e := rec.Recent(1)[0]; e.ResponseBody != "answer: ***" {
		t.Errorf("a body closed within a released value is stored as %q", e.ResponseBody)
	}
}

// MaxBodyBytes bounds what is stored, which masking and the replacement of invalid
// UTF-8 can make longer than what was sent. Truncated says that some is missing.
func TestStoredBodyIsWithinItsLimitAfterMasking(t *testing.T) {
	for _, c := range []struct {
		body  string
		limit int
		want  string
		cut   bool
	}{
		{"token=x", 9, "token=***", false},
		{"token=x", 8, "token=**", true},
		{"token=x", 7, "token=*", true},
		{"plain", 5, "plain", false},
		{"plain", 4, "plai", true},
		{"ab\xff", 5, "ab\uFFFD", false},
		{"ab\xff", 4, "ab", true},
		{"ab\xff", 3, "ab", true},
		{"né", 3, "né", false},
		{"né", 2, "n", true},
		{"token=" + strings.Repeat("x", 100), 20, "token=***", true}, // too long only as it was sent
	} {
		plain, answering := echo(t, "ok"), echo(t, c.body)
		for of, run := range map[string]struct {
			url, sent string
			stored    func(inspect.Exchange) string
		}{
			"request":  {plain.URL, c.body, func(e inspect.Exchange) string { return e.RequestBody }},
			"response": {answering.URL, "", func(e inspect.Exchange) string { return e.ResponseBody }},
		} {
			rec := inspect.NewRecorder(inspect.Options{Bodies: true, MaxBodyBytes: c.limit})
			send(t, capturing(t, rec, run.url), http.MethodPost, run.url, run.sent, nil)
			if e := rec.Recent(1)[0]; run.stored(e) != c.want || e.Truncated != c.cut {
				t.Errorf("%s body %.20q within %d bytes is %q, truncated %v; want %q, %v", of, c.body, c.limit, run.stored(e), e.Truncated, c.want, c.cut)
			}
		}
	}
}

func TestRingIsBoundedAndCleared(t *testing.T) {
	observe := func(rec *inspect.Recorder, path string) func(*http.Response, error) {
		return rec.Observe("k", httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil))
	}
	rec := inspect.NewRecorder(inspect.Options{MaxExchanges: 2})
	first := observe(rec, "/1")
	for i := 2; i <= 4; i++ {
		observe(rec, fmt.Sprintf("/%d", i))(nil, fmt.Errorf("dial http://u:pw@h: refused, token=t0k"))
	}
	got := rec.Recent(0)
	if len(got) != 2 || !strings.HasSuffix(got[0].URL, "/4") || !strings.HasSuffix(got[1].URL, "/3") || rec.Dropped() != 2 {
		t.Fatalf("ring = %+v, dropped %d; want /4, /3 and 2", got, rec.Dropped())
	}
	if e := got[0].Err; e != "dial http://***@h: refused, token=***" {
		t.Errorf("Err = %q", e)
	}
	first(nil, fmt.Errorf("late")) // its exchange has left the ring
	if _, ok := rec.Get(1); ok || len(rec.Recent(0)) != 2 {
		t.Error("a dropped exchange came back")
	}
	rec.Clear()
	if len(rec.Recent(0)) != 0 || rec.Dropped() != 0 {
		t.Error("Clear left something")
	}

	small := inspect.NewRecorder(inspect.Options{MaxTotalBytes: 3000})
	for range 5 {
		observe(small, "/"+strings.Repeat("a", 800))
	}
	if n := len(small.Recent(0)); n != 2 || small.Dropped() != 3 {
		t.Errorf("under 3000 bytes: %d entries, %d dropped; want 2, 3", n, small.Dropped())
	}
}

// What Recent and Get return is the caller's own: no change to it reaches the ring,
// its byte count, or another copy.
func TestReturnedExchangesAreIndependent(t *testing.T) {
	srv := echo(t, "answer")
	rec := inspect.NewRecorder(inspect.Options{MaxTotalBytes: 3000})
	c := capturing(t, rec, srv.URL)
	header := http.Header{"X-Note": {"one", "two"}}
	send(t, c, http.MethodGet, srv.URL, "", header)
	id := rec.Recent(1)[0].ID
	get := func() inspect.Exchange {
		e, ok := rec.Get(id)
		if !ok {
			t.Fatal("the exchange is gone")
		}
		return e
	}
	want := encoded(t, get())
	for name, read := range map[string]func() inspect.Exchange{"Recent": func() inspect.Exchange { return rec.Recent(1)[0] }, "Get": get} {
		e := read()
		e.RequestHeader["X-Note"][0] = "changed"
		e.RequestHeader["X-Large"] = []string{strings.Repeat("a", 10_000)}
		e.ResponseHeader["Location"][0] = "changed"
		delete(e.ResponseHeader, "Set-Cookie")
		if a, b := encoded(t, get()), encoded(t, rec.Recent(1)[0]); a != want || b != want {
			t.Errorf("after a change to what %s returned the ring holds:\n%s\n%s\nwant:\n%s", name, a, b, want)
		}
	}
	// Were the added header counted, the next exchange would push this one out.
	send(t, c, http.MethodGet, srv.URL, "", header)
	if n := len(rec.Recent(0)); n != 2 || rec.Dropped() != 0 {
		t.Errorf("%d exchanges, %d dropped; want 2, 0", n, rec.Dropped())
	}
}

func TestRecorderIsSafeUnderConcurrentRequests(t *testing.T) {
	srv := echo(t, "answer")
	rec := inspect.NewRecorder(inspect.Options{MaxExchanges: 8, Bodies: true})
	c := capturing(t, rec, srv.URL)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				resp, err := c.Post(srv.URL+"?token=t", "text/plain", strings.NewReader("body"))
				if err != nil {
					t.Error(err)
					return
				}
				_ = resp.Body.Close()
				rec.Recent(3)
			}
		})
	}
	wg.Wait()
	if n := len(rec.Recent(0)); n != 8 || rec.Dropped() != 32 {
		t.Errorf("%d entries, %d dropped; want 8, 32", n, rec.Dropped())
	}
}
