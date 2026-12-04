package otlplog

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ReasonClosed is the cause a channel's context ends with when it is shut down.
const ReasonClosed herr.Reason = "otlplog/closed"

// Stats counts a channel's records by how they ended.
type Stats struct {
	Accepted, Delivered, Rejected, Failed, Dropped, Cancelled, Refused int
}

type queued struct {
	seq uint64
	enc []byte
}

// Channel is one consumer's exporter: its own queue, endpoint, headers, resource
// and scope. It is safe for concurrent use.
type Channel struct {
	o       Options
	u       *url.URL
	client  *http.Client
	release func()
	log     *slog.Logger

	ctx    context.Context // ends with the permit's, or at the end of a drain
	cancel context.CancelCauseFunc

	envOnce        sync.Once
	prefix, suffix []byte
	envErr         error

	mu      sync.Mutex
	closed  bool
	seq     uint64
	queue   []queued
	firstAt time.Time
	drops   []Outcome
	stats   Stats

	wake      chan struct{}
	drain     chan struct{}
	drainOnce sync.Once
	relOnce   sync.Once
	done      chan struct{}
}

func start(p interface{ Context() context.Context }, o Options, u *url.URL, client *http.Client, release func()) *Channel {
	ctx, cancel := context.WithCancelCause(p.Context())
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	c := &Channel{
		o: o, u: u, client: client, release: release, log: log, ctx: ctx, cancel: cancel,
		wake: make(chan struct{}, 1), drain: make(chan struct{}), done: make(chan struct{}),
	}
	go c.run()
	return c
}

// Emit encodes r, gives it the next sequence number and queues it; it never
// waits for the network. ok is false when r is refused (closed channel, a value
// Emit cannot encode, or a record that alone exceeds MaxRequestBytes; seq is 0)
// or dropped because the queue is full (seq is its number, and OnBatch reports
// it Dropped).
func (c *Channel) Emit(r Record) (seq uint64, ok bool) {
	if c.isClosed() {
		return 0, false
	}
	c.envOnce.Do(c.resolve)
	if c.envErr != nil {
		c.refuse("resource attributes cannot be encoded")
		return 0, false
	}
	now := time.Now()
	enc, err := encodeRecord(r, now)
	if err != nil {
		c.refuse("record cannot be encoded: " + string(herr.Kind(err)))
		return 0, false
	}
	if size := len(c.prefix) + len(c.suffix) + len(enc); size > c.o.MaxRequestBytes {
		c.refuse("record of " + strconv.Itoa(size) + " bytes is over the request ceiling of " + strconv.Itoa(c.o.MaxRequestBytes))
		return 0, false
	}
	c.mu.Lock()
	if c.closed || c.ctx.Err() != nil {
		c.mu.Unlock()
		return 0, false
	}
	c.seq++
	seq = c.seq
	if len(c.queue) >= c.o.MaxQueue {
		c.stats.Dropped++
		if n := len(c.drops); n > 0 && c.drops[n-1].Last == seq-1 {
			c.drops[n-1].Last, c.drops[n-1].Records, c.drops[n-1].Bytes = seq, c.drops[n-1].Records+1, c.drops[n-1].Bytes+len(enc)
		} else {
			c.drops = append(c.drops, Outcome{First: seq, Last: seq, Records: 1, Bytes: len(enc), Status: Dropped})
		}
		c.mu.Unlock()
		c.signal()
		return seq, false
	}
	if len(c.queue) == 0 {
		c.firstAt = now
	}
	c.queue = append(c.queue, queued{seq: seq, enc: enc})
	c.stats.Accepted++
	c.mu.Unlock()
	c.signal()
	return seq, true
}

// Shutdown stops accepting records and drains the queue until ctx ends; then it
// cancels the request in flight, discards what is queued (reported Cancelled)
// and returns once the channel's goroutine has ended and its client is
// released. A ctx already ended closes the channel without sending anything
// more. Calling it again waits for the same end.
func (c *Channel) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	// Without a drain the context ends before the drain signal is visible, so
	// the goroutine cannot take the queue as a drain batch and send it.
	if ctx.Err() != nil {
		c.cancel(herr.New(ReasonClosed, "closed without a drain"))
	}
	c.drainOnce.Do(func() { close(c.drain) })
	select {
	case <-c.done:
	case <-ctx.Done():
		c.cancel(herr.New(ReasonClosed, "the drain deadline passed"))
		<-c.done
	}
	c.relOnce.Do(c.release)
	if lost := c.Stats().Cancelled; lost > 0 {
		c.log.Warn("otlplog: records discarded at close", "records", lost)
	}
	return nil
}

// Done is closed when the channel's goroutine has ended: after Shutdown, or
// once the permit's context ended and the queue was discarded.
func (c *Channel) Done() <-chan struct{} { return c.done }

// Stats returns the channel's counts.
func (c *Channel) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

func (c *Channel) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed || c.ctx.Err() != nil
}

func (c *Channel) resolve() {
	var res []slog.Attr
	if c.o.Resource != nil {
		res = c.o.Resource()
	}
	c.prefix, c.suffix, c.envErr = envelope(res, c.o.Scope)
}

func (c *Channel) refuse(why string) {
	c.mu.Lock()
	c.stats.Refused++
	c.mu.Unlock()
	c.log.Warn("otlplog: record refused", "why", why)
}

func (c *Channel) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Channel) draining() bool {
	select {
	case <-c.drain:
		return true
	default:
		return false
	}
}

// run is the channel's one goroutine: it reports drops, sends batches one at a
// time, and on the end of the context discards the queue.
func (c *Channel) run() {
	defer close(c.done)
	// Detach the channel's context from the permit's on every exit, so a
	// long-lived permit does not accumulate a child per closed channel. A cause
	// set earlier (drain deadline, permit end) is kept.
	defer c.cancel(herr.New(ReasonClosed, "shut down"))
	defer c.relOnce.Do(c.release)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	drain := c.drain // set to nil once seen, so the wait does not spin on it
	for {
		c.reportDrops()
		if c.ctx.Err() != nil {
			c.discard()
			return
		}
		batch, wait := c.take(time.Now())
		if batch != nil {
			c.send(batch)
			continue
		}
		if wait < 0 && c.draining() {
			c.reportDrops()
			return
		}
		if wait > 0 {
			timer.Reset(wait)
		}
		select {
		case <-c.wake:
		case <-timer.C:
		case <-drain:
			drain = nil
		case <-c.ctx.Done():
		}
		timer.Stop()
	}
}

// take returns the next batch when one is ready: full by count, the next record
// does not fit the byte ceiling, the flush interval passed, or the channel is
// draining. Otherwise it returns how long to wait for the flush interval, or -1
// when the queue is empty.
func (c *Channel) take(now time.Time) ([]queued, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) == 0 {
		return nil, -1
	}
	budget := c.o.MaxRequestBytes - len(c.prefix) - len(c.suffix)
	n, size := 0, 0
	for n < len(c.queue) && n < c.o.MaxBatchRecords {
		add := len(c.queue[n].enc)
		if n > 0 {
			add++
		}
		if size+add > budget {
			break
		}
		size += add
		n++
	}
	full := n == c.o.MaxBatchRecords || n < len(c.queue)
	due := c.firstAt.Add(c.o.FlushInterval)
	if !full && !c.draining() && now.Before(due) {
		return nil, due.Sub(now)
	}
	batch := make([]queued, n)
	copy(batch, c.queue)
	c.queue = append(c.queue[:0:0], c.queue[n:]...)
	return batch, 0
}

func (c *Channel) reportDrops() {
	c.mu.Lock()
	drops := c.drops
	c.drops = nil
	c.mu.Unlock()
	for _, o := range drops {
		c.log.Warn("otlplog: queue full, records dropped", "records", o.Records)
		c.emitOutcome(o)
	}
}

// discard reports every queued record Cancelled, one outcome per contiguous run
// of sequence numbers, and empties the queue.
func (c *Channel) discard() {
	c.mu.Lock()
	q := c.queue
	c.queue = nil
	c.closed = true
	c.mu.Unlock()
	for i := 0; i < len(q); {
		j := i + 1
		for j < len(q) && q[j].seq == q[j-1].seq+1 {
			j++
		}
		o := Outcome{First: q[i].seq, Last: q[j-1].seq, Records: j - i, Status: Cancelled}
		for _, r := range q[i:j] {
			o.Bytes += len(r.enc)
		}
		c.finish(o)
		i = j
	}
}

// send posts one batch, retrying inside its deadline, and reports its outcome.
func (c *Channel) send(batch []queued) {
	var body bytes.Buffer
	body.Write(c.prefix)
	for i, r := range batch {
		if i > 0 {
			body.WriteByte(',')
		}
		body.Write(r.enc)
	}
	body.Write(c.suffix)
	out := Outcome{First: batch[0].seq, Last: batch[len(batch)-1].seq, Records: len(batch), Bytes: body.Len()}
	payload := body.Bytes()
	if c.o.Gzip {
		var z bytes.Buffer
		w := gzip.NewWriter(&z)
		_, _ = w.Write(payload)
		_ = w.Close()
		payload = z.Bytes()
	}
	out.Status, out.Rejected = c.post(payload)
	// The collector's count is untrusted; never let it exceed the batch.
	out.Rejected = min(out.Rejected, out.Records)
	c.finish(out)
}

func (c *Channel) post(payload []byte) (Status, int) {
	ctx, cancel := context.WithTimeout(c.ctx, c.o.RequestTimeout)
	defer cancel()
	backoff := 100 * time.Millisecond
	for {
		if c.ctx.Err() != nil {
			return Cancelled, 0
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.u.String(), bytes.NewReader(payload))
		if err != nil {
			return Failed, 0
		}
		for k, v := range c.o.Headers {
			req.Header.Set(k, v)
		}
		req.Header.Set("Content-Type", "application/json")
		if c.o.Gzip {
			req.Header.Set("Content-Encoding", "gzip")
		}
		wait := backoff
		resp, err := c.client.Do(req)
		switch {
		case err != nil:
			if c.ctx.Err() != nil {
				return Cancelled, 0
			}
			if ctx.Err() != nil {
				c.log.Warn("otlplog: request deadline passed")
				return Failed, 0
			}
			if herr.Kind(err) != "" {
				c.log.Warn("otlplog: request refused", "kind", string(herr.Kind(err)))
				return Failed, 0
			}
			c.log.Warn("otlplog: network error, retrying")
		default:
			data, rerr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
			_ = resp.Body.Close()
			code := resp.StatusCode
			if rerr != nil {
				// A stalled or truncated answer is no acknowledgement.
				if c.ctx.Err() != nil {
					return Cancelled, 0
				}
				if ctx.Err() != nil {
					c.log.Warn("otlplog: request deadline passed reading the response")
					return Failed, 0
				}
				c.log.Warn("otlplog: response unreadable, retrying", "status", code)
				break
			}
			if code >= 200 && code < 300 {
				rejected := partialRejected(data)
				if rejected > 0 {
					c.log.Warn("otlplog: collector rejected records", "records", rejected)
				}
				return Delivered, rejected
			}
			if !retryable(code) {
				c.log.Warn("otlplog: batch failed", "status", code)
				return Failed, 0
			}
			if after, ok := retryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
				// Retry-After may lengthen the wait but never shorten it below
				// our own backoff; "0" or a past date must not cause a tight loop.
				wait = max(after, backoff)
			}
			c.log.Warn("otlplog: collector busy, retrying", "status", code)
		}
		if dl, ok := ctx.Deadline(); ok && time.Now().Add(wait).After(dl) {
			c.log.Warn("otlplog: request deadline passed")
			return Failed, 0
		}
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			if c.ctx.Err() != nil {
				return Cancelled, 0
			}
			return Failed, 0
		}
		backoff = min(backoff*2, 2*time.Second)
	}
}

func (c *Channel) finish(o Outcome) {
	c.mu.Lock()
	switch o.Status {
	case Delivered:
		c.stats.Delivered += o.Records - o.Rejected
		c.stats.Rejected += o.Rejected
	case Failed:
		c.stats.Failed += o.Records
	case Cancelled:
		c.stats.Cancelled += o.Records
	}
	c.mu.Unlock()
	c.emitOutcome(o)
}

func (c *Channel) emitOutcome(o Outcome) {
	if c.o.OnBatch != nil {
		c.o.OnBatch(o)
	}
}

func retryable(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// retryAfter reads a Retry-After value: delay seconds or an HTTP date.
func retryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if s, err := strconv.Atoi(v); err == nil && s >= 0 {
		return time.Duration(s) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0), true
	}
	return 0, false
}

// partialRejected reads partialSuccess.rejectedLogRecords (an int64 the JSON
// mapping may write as a string or a number) from a success response.
func partialRejected(data []byte) int {
	var r struct {
		PartialSuccess struct {
			RejectedLogRecords json.RawMessage `json:"rejectedLogRecords"`
		} `json:"partialSuccess"`
	}
	if json.Unmarshal(data, &r) != nil {
		return 0
	}
	raw := strings.Trim(string(r.PartialSuccess.RejectedLogRecords), `"`)
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
