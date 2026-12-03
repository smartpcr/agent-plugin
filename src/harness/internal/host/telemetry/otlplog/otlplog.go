// Package otlplog is the harness's own OTLP/HTTP JSON logs exporter
// (DH-D-HOST-5, C140; docs/harness/areas/host-telemetry.md and
// docs/harness/libs/opentelemetry.md, DH-ADR-OTEL-1), on the standard library.
//
// Nothing is sent unless a consumer opens a channel, and a channel is opened
// only under a permit from the sharing gate (host/sharing) for the endpoint the
// consumer names: there is no default destination (NG-M4-8), no OTEL_*
// variable is read, and no record is added that the consumer did not give.
// Requests go through the egress client (util/egress) handed out under that
// permit, so the launch's proxy and certificate policy apply.
//
// Emit encodes a record once, gives it a sequence number and queues it; it
// never waits for the network. One goroutine per channel packs records greedily
// into requests bounded by record count and by uncompressed body bytes
// (MaxRequestBytes, at most HardMaxRequestBytes) and posts one request at a
// time, in order. For every batch OnBatch is called exactly once with an
// Outcome: Delivered, Failed (the deadline passed after retries), Dropped (the
// queue was full) or Cancelled (consent was withdrawn, or the drain ended).
//
// The off-switch, or the kind's setting turned off, ends the permit's context:
// the channel then closes without a last flush -- the request in flight is
// cancelled, every queued record is discarded and reported Cancelled, and no
// further request is made. Shutdown drains until its context ends; a context
// already ended closes the same way.
package otlplog

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Limits fixed in the harness (host-telemetry.md DH-ADR-HOST-7).
const (
	// HardMaxRequestBytes is the uncompressed request ceiling a channel may not
	// exceed (upstream's 4,000,000; a deployment may only lower it).
	HardMaxRequestBytes = 4_000_000
	// OrdinaryMaxRequestBytes is an ordinary channel's ceiling (Defaults).
	OrdinaryMaxRequestBytes = 1_000_000
	// DrainTimeout bounds the drain when the owning component unloads.
	DrainTimeout = 3 * time.Second
	// MaxResponseBytes is the most of a response that is read.
	MaxResponseBytes = 4 << 20
)

// Reasons of the package's errors.
const (
	// ReasonOptions refuses a channel whose options are invalid; the error names
	// the field.
	ReasonOptions herr.Reason = "otlplog/options"
	// ReasonNoPermit refuses a channel without a live permit naming its endpoint.
	ReasonNoPermit herr.Reason = "otlplog/no-permit"
)

// Status is how one batch ended.
type Status uint8

const (
	// Delivered: the collector answered success for the whole request
	// (Outcome.Rejected counts a partial rejection).
	Delivered Status = iota + 1
	// Failed: the request failed, or its deadline passed after retries.
	Failed
	// Dropped: the queue was full, so the record was never sent.
	Dropped
	// Cancelled: consent was withdrawn or the drain ended before it was sent.
	Cancelled
)

func (s Status) String() string {
	switch s {
	case Delivered:
		return "delivered"
	case Failed:
		return "failed"
	case Dropped:
		return "dropped"
	case Cancelled:
		return "cancelled"
	}
	return fmt.Sprintf("status(%d)", uint8(s))
}

// Outcome reports one batch: its first and last sequence numbers, how many
// records and uncompressed body bytes it held, how many the collector rejected,
// and how it ended.
type Outcome struct {
	First, Last uint64
	Records     int
	Bytes       int
	Rejected    int
	Status      Status
}

// Scope is the instrumentation scope the consumer names.
type Scope struct{ Name, Version string }

// Record is one log record. Attrs are strings, integers, floats, booleans,
// durations, times or one level of groups of those; a value of kind Any is
// refused.
type Record struct {
	EventName string
	Body      string
	Time      time.Time
	Level     slog.Level
	Attrs     []slog.Attr
}

// Options configure one channel; every field but Headers, Gzip, Resource,
// OnBatch and Logger is required (Defaults fills the limits).
type Options struct {
	// Endpoint is the full http(s) URL requests are posted to. There is no
	// default; plain http is allowed only to a loopback address. The permit must
	// name its origin.
	Endpoint string
	// Headers are sent as given; nothing is added from the environment.
	Headers         map[string]string
	Gzip            bool
	Scope           Scope
	Resource        func() []slog.Attr // called once, at the first accepted record
	MaxQueue        int                // records
	MaxBatchRecords int
	MaxRequestBytes int // uncompressed body
	FlushInterval   time.Duration
	RequestTimeout  time.Duration
	// OnBatch is called once per batch, from the channel's goroutine, in order.
	OnBatch func(Outcome)
	// Logger receives local diagnostics only: counts, sizes, statuses and error
	// kinds, never record content or header values. nil discards them.
	Logger *slog.Logger
}

// Defaults returns options for endpoint with an ordinary channel's limits: 2048
// queued records, 512 per request, OrdinaryMaxRequestBytes, a 5 s flush interval
// and a 10 s request deadline.
func Defaults(endpoint string) Options {
	return Options{
		Endpoint: endpoint, MaxQueue: 2048, MaxBatchRecords: 512, MaxRequestBytes: OrdinaryMaxRequestBytes,
		FlushInterval: 5 * time.Second, RequestTimeout: 10 * time.Second,
	}
}

// check validates o (DH-LIB-OTEL-R11) and returns the endpoint URL.
func (o Options) check() (*url.URL, error) {
	bad := func(field, why string) error { return herr.Newf(ReasonOptions, "%s: %s", field, why) }
	if o.Endpoint == "" {
		return nil, bad("Endpoint", "required: the exporter has no default destination")
	}
	u, err := url.Parse(o.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, bad("Endpoint", "not an http(s) URL with a host")
	}
	if u.Scheme == "http" && !loopback(u.Hostname()) {
		return nil, bad("Endpoint", "plain http is allowed only to a loopback address")
	}
	switch {
	case o.MaxQueue <= 0:
		return nil, bad("MaxQueue", "must be positive")
	case o.MaxBatchRecords <= 0:
		return nil, bad("MaxBatchRecords", "must be positive")
	case o.MaxBatchRecords > o.MaxQueue:
		return nil, bad("MaxBatchRecords", "must not exceed MaxQueue")
	case o.MaxRequestBytes <= 0 || o.MaxRequestBytes > HardMaxRequestBytes:
		return nil, bad("MaxRequestBytes", fmt.Sprintf("must be in 1..%d", HardMaxRequestBytes))
	case o.FlushInterval <= 0:
		return nil, bad("FlushInterval", "must be positive")
	case o.RequestTimeout <= 0:
		return nil, bad("RequestTimeout", "must be positive")
	}
	for k := range o.Headers {
		if k == "" || http.CanonicalHeaderKey(k) == "Content-Length" {
			return nil, bad("Headers", "an empty or protocol header name")
		}
	}
	return u, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Service opens channels. Providing it allocates nothing and starts nothing.
type Service struct {
	eg *egress.Service
}

// New returns the service over the egress service every request goes through.
func New(eg *egress.Service) *Service { return &Service{eg: eg} }

// Open opens a channel under p for o.Endpoint. p must be live and name the
// endpoint's origin. The caller closes the channel with Shutdown; the end of
// p's context closes it without a drain.
func (s *Service) Open(p egress.Permit, o Options) (*Channel, error) {
	u, err := o.check()
	if err != nil {
		return nil, err
	}
	if p == nil || p.Context().Err() != nil {
		return nil, herr.New(ReasonNoPermit, "no live permit")
	}
	if !egress.Allows(p.Destination(), u) {
		return nil, herr.Newf(ReasonNoPermit, "the %s permit does not name the endpoint's origin", p.Kind())
	}
	client, err := s.eg.Client(p.Kind(), p, egress.Options{Label: Name})
	if err != nil {
		return nil, err
	}
	return start(p, o, u, client, func() { s.eg.Release(client) }), nil
}
