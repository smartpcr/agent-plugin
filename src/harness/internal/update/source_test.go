package update_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// dripFeed answers every request at once with a body that sends its bytes one
// per gap, then holds the read until the request ends.
type dripFeed struct {
	data string
	gap  time.Duration
}

func (d dripFeed) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Request: req,
		Body: io.NopCloser(&dripBody{ctx: req.Context(), data: d.data, gap: d.gap})}, nil
}

type dripBody struct {
	ctx  context.Context
	data string
	gap  time.Duration
}

func (b *dripBody) Read(p []byte) (int, error) {
	if b.data == "" {
		<-b.ctx.Done()
		return 0, b.ctx.Err()
	}
	select {
	case <-time.After(b.gap):
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	}
	n := copy(p[:1], b.data)
	b.data = b.data[n:]
	return n, nil
}

// Item 9: a body that keeps arriving within the silence completes however long
// it takes in total; one that stops after its headers and first bytes is
// abandoned, as a failed fetch, once the silence passes with nothing read.
func TestABodyThatStopsSendingIsAbandoned(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		const silence = 10 * time.Second
		slow := update.Source{Base: "https://updates.invalid/stable", Silence: silence,
			Client: &http.Client{Transport: dripFeed{data: "abcdef", gap: 9 * time.Second}}}
		start := time.Now()
		var got strings.Builder
		if _, _, err := slow.Download(context.Background(), "a", 6, &got); err == nil {
			t.Fatal("a body that never ends completed")
		} else if got.String() != "abcdef" {
			t.Fatalf("read %q before the stall, want every byte sent", got.String())
		}
		if took := time.Since(start); took != 6*9*time.Second+silence {
			t.Fatalf("abandoned after %v, want the silence after the last byte", took)
		}

		start = time.Now()
		_, err := slow.Fetch(context.Background(), "a", 1<<10)
		wantReason(t, err, update.ReasonFetch)
		if !strings.Contains(err.Error(), "sent nothing for 10s") || time.Since(start) != 6*9*time.Second+silence {
			t.Fatalf("stalled fetch: %v after %v", err, time.Since(start))
		}
	})
}

// A feed file is taken up to its limit and refused one byte over it; an answer
// that is not the file, and a source that cannot be asked, are refused by name.
func TestAFeedFileIsBoundedAndItsAbsenceIsNamed(t *testing.T) {
	feed := &memFeed{files: map[string][]byte{"a": []byte("12345")}}
	src := update.Source{Base: "https://updates.invalid/stable", Client: &http.Client{Transport: feed}}
	ctx := context.Background()
	if got, err := src.Fetch(ctx, "a", 5); err != nil || string(got) != "12345" {
		t.Fatalf("at the limit: %q, %v", got, err)
	}
	if digest, n, err := src.Download(ctx, "a", 5, io.Discard); err != nil || n != 5 || len(digest) != 64 {
		t.Fatalf("download at the limit: %q, %d, %v", digest, n, err)
	}
	fetch := func(s update.Source, file string) error { _, err := s.Fetch(ctx, file, 4); return err }
	_, _, over := src.Download(ctx, "a", 4, io.Discard)
	_, _, gone := src.Download(ctx, "b", 4, io.Discard)
	for _, tc := range []struct {
		name   string
		err    error
		reason herr.Reason
		says   string
	}{
		{"fetch over the limit", fetch(src, "a"), update.ReasonFetch, "a is larger than 4 bytes"},
		{"download over the limit", over, update.ReasonDigest, "a is larger than the 4 bytes the manifest names"},
		{"fetch of a missing file", fetch(src, "b"), update.ReasonFetch, "fetching b from https://updates.invalid: 404 Not Found"},
		{"download of a missing file", gone, update.ReasonFetch, "404 Not Found"},
		{"no client", fetch(update.Source{Base: src.Base}, "a"), update.ReasonNoSource, "no client"},
		{"not an http address", fetch(update.Source{Base: "file:///srv/feed", Client: src.Client}, "a"), update.ReasonNoSource, `"file:///srv/feed" is not an http(s) address`},
	} {
		if herr.Kind(tc.err) != tc.reason || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: err = %v, want %s saying %q", tc.name, tc.err, tc.reason, tc.says)
		}
	}
}

// An archive the signed checksums do not list is refused before it is asked for.
func TestAnArchiveTheChecksumsDoNotListIsNotRequested(t *testing.T) {
	sums := []byte(zeros + "  other.tar.gz\n")
	feed := &memFeed{files: map[string][]byte{update.SumsFile: sums, update.SumsSigFile: updatefeed.Sign(feedKeys(t).Test, sums),
		"dsh.tar.gz": []byte("x")}}
	src := update.Source{Base: "https://updates.invalid/stable", Client: &http.Client{Transport: feed}}
	dir := t.TempDir()
	_, err := src.Archive(context.Background(), verifier, update.Platform{File: "dsh.tar.gz", Size: 1}, dir)
	wantReason(t, err, update.ReasonDigest)
	if strings.Contains(strings.Join(feed.reqs, " "), "dsh.tar.gz") || len(entries(t, dir)) != 0 {
		t.Fatalf("requests = %q, directory = %q; want no archive", feed.reqs, entries(t, dir))
	}
}
