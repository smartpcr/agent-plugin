package transcript_test

import (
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

// heapProbe is an output that samples the live heap, after a collection,
// every half MiB written: what the export retains while it writes.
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

// surfacePeak writes the surface transcript of a session of n messages of
// size bytes each, stored in SQLite, and returns the most heap it held above
// what it started with.
func surfacePeak(t *testing.T, n, size int) uint64 {
	t.Helper()
	st, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	recs := make([]store.Record, n)
	for i := range recs {
		text := strings.Repeat(fmt.Sprintf("message %d of the history ", i), size/24)[:size]
		d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(t, vocab.RoleUser, vocab.TextBlock(text))})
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
	err = transcript.WriteTranscript(bg, io.MultiWriter(&out, &p), []store.Reader{r},
		transcript.TranscriptOptions{Scope: transcript.Surface, Visible: except(), Cut: transcript.StatCut(st)})
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(n * size); out.n < want {
		t.Fatalf("transcript of %d bytes, want at least the %d bytes of the messages", out.n, want)
	}
	if p.peak < base {
		return 0
	}
	return p.peak - base
}

type countingDiscard struct{ n int64 }

func (c *countingDiscard) Write(b []byte) (int, error) { c.n += int64(len(b)); return len(b), nil }

// DH-T-VIEW-19: a surface transcript holds memory independent of the
// history's size. Quadrupling the history (2.4 MiB to 9.6 MiB of message text)
// grows the heap the export holds while it writes by less than a fixed budget,
// where folding every message before rendering grows it by the added text.
func TestWriteTranscriptSurfaceMemoryIsBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("writes about 12 MiB of history")
	}
	const size = 4 << 10
	small := surfacePeak(t, 600, size)
	large := surfacePeak(t, 2400, size)
	const budget = 2 << 20
	t.Logf("held %d KiB for 600 messages, %d KiB for 2400", small>>10, large>>10)
	if large > small+budget {
		t.Fatalf("the export held %d KiB for 2400 messages and %d KiB for 600: it grows with the history (budget %d KiB)", large>>10, small>>10, budget>>10)
	}
}
