package transcript_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/transcript"
)

func scratch(ctx context.Context) (transcript.Scratch, error) {
	return sqlite.OpenScratch(ctx, "")
}

// heapProbe samples the live heap, after a collection: on every half MiB
// written, and on every read of the store, while the history is folded,
// rewritten and rendered.
type heapProbe struct {
	since, peak uint64
}

func (p *heapProbe) Write(b []byte) (int, error) {
	if p.since += uint64(len(b)); p.since >= 512<<10 {
		p.since = 0
		p.sample()
	}
	return len(b), nil
}

func (p *heapProbe) sample() {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	p.peak = max(p.peak, m.HeapAlloc)
}

// probed is a reader that samples the heap before every read.
type probed struct {
	store.Reader
	p *heapProbe
}

func (r probed) Read(ctx context.Context, from store.Seq, limit int, o store.ReadOptions) ([]store.Record, error) {
	r.p.sample()
	return r.Reader.Read(ctx, from, limit, o)
}

func (r probed) ReadSeqs(ctx context.Context, seqs []store.Seq, o store.ReadOptions) ([]store.Record, error) {
	r.p.sample()
	return r.Reader.ReadSeqs(ctx, seqs, o)
}

type restatement struct {
	From, To event.Seq
	Size     int
}

// restate rewrites the nodes from From to To with new text of Size bytes,
// emitting each as it reads the history, as a typed rewrite may.
var restate = event.MustDefine(event.Default(), event.Spec[restatement]{Name: "transcript-test/restate", Version: 1,
	Rewrites: map[int]event.RewriteFunc{1: func(ev event.Event, h event.HistoryView, emit func(event.NodeRewrite) error) error {
		var p restatement
		if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
			return err
		}
		for v, err := range h.All() {
			if err != nil {
				return err
			}
			if v.Seq >= p.From && v.Seq <= p.To {
				m, err := vocab.RestoreMessage(v.Message.ID(), v.Message.Role(), nil, vocab.TextBlock(filler(int(v.Seq), "restated", p.Size)))
				if err != nil {
					return err
				}
				if err := emit(event.NodeRewrite{Seq: v.Seq, Message: m}); err != nil {
					return err
				}
			}
		}
		return nil
	}}})

// rewrites is where a history has restatements: none, every 100th event
// restating the 50 before it, or its last event restating all the others.
type rewrites int

const (
	noRewrites rewrites = iota
	someRewrites
	wholeRewrite
)

func (rw rewrites) at(i, n, size int) (restatement, bool) {
	switch {
	case rw == someRewrites && i >= 100 && i%100 == 0:
		return restatement{From: store.Seq(i - 50), To: store.Seq(i - 1), Size: size}, true
	case rw == wholeRewrite && i == n-1:
		return restatement{From: 0, To: store.Seq(n - 2), Size: size}, true
	}
	return restatement{}, false
}

func filler(i int, what string, size int) string {
	return strings.Repeat(fmt.Sprintf("%s %d of the history ", what, i), size/16+1)[:size]
}

// surfacePeak writes the surface transcript of a session of n messages of
// size bytes each, stored in SQLite, with rws's restatements. It returns the
// most heap the export held above what it started with.
func surfacePeak(t *testing.T, n, size int, rws rewrites) uint64 {
	t.Helper()
	st, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	recs := make([]store.Record, n)
	for i := range recs {
		d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(t, vocab.RoleUser, vocab.TextBlock(filler(i, "message", size)))})
		if p, ok := rws.at(i, n, size); ok {
			d, err = restate.Draft(p)
		}
		recs[i] = stamp(t, d, err, store.Seq(i))
	}
	if err := st.Seed(bg, store.Header{ID: "big"}, recs); err != nil {
		t.Fatal(err)
	}
	recs = nil
	r, err := st.OpenRead(bg, "big")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(bg) })
	var p heapProbe
	p.sample()
	base := p.peak
	var out countingDiscard
	err = transcript.WriteTranscript(bg, io.MultiWriter(&out, &p), []store.Reader{probed{r, &p}},
		transcript.TranscriptOptions{Scope: transcript.Surface, Visible: except(), Cut: transcript.StatCut(st), Scratch: scratch})
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(n * size * 9 / 10); out.n < want {
		t.Fatalf("transcript of %d bytes, want at least %d bytes of messages", out.n, want)
	}
	if want := map[rewrites]int{someRewrites: n / 3, wholeRewrite: n - 1}[rws]; out.restated < want {
		t.Fatal("the restatements are not in the transcript")
	}
	if p.peak < base {
		return 0
	}
	return p.peak - base
}

// countingDiscard counts what is written, and the restated text in it.
type countingDiscard struct {
	n        int64
	restated int
}

func (c *countingDiscard) Write(b []byte) (int, error) {
	c.n += int64(len(b))
	c.restated += bytes.Count(b, []byte("restated"))
	return len(b), nil
}

// DH-T-VIEW-19: a surface transcript holds memory independent of the
// history's size, while it folds the history, runs typed rewrites over it and
// writes it. Quadrupling the history grows the most heap the export holds by
// less than a fixed budget: for many small messages, for large ones, and for
// large ones of which half are rewritten by rewrites that read every node, and
// for large ones all rewritten by one rewrite. Keeping the nodes, or one
// rewrite's outputs, in memory grows it by the added nodes or text.
func TestWriteTranscriptSurfaceMemoryIsBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("writes about 40 MiB of history")
	}
	const budget = 1 << 20
	for _, c := range []struct {
		name    string
		n, size int
		rws     rewrites
	}{
		{"small messages", 10000, 64, noRewrites},
		{"large messages", 600, 4 << 10, noRewrites},
		{"rewritten history", 600, 4 << 10, someRewrites},
		{"one rewrite of the whole history", 600, 4 << 10, wholeRewrite},
	} {
		small := surfacePeak(t, c.n, c.size, c.rws)
		large := surfacePeak(t, 4*c.n, c.size, c.rws)
		t.Logf("%s: held %d KiB for %d messages, %d KiB for %d", c.name, small>>10, c.n, large>>10, 4*c.n)
		if large > small+budget {
			t.Errorf("%s: the export held %d KiB for %d messages and %d KiB for %d: it grows with the history (budget %d KiB)",
				c.name, large>>10, 4*c.n, small>>10, c.n, budget>>10)
		}
	}
}
