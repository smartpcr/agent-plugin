package report

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Key is the reporter service (host.report).
var Key = cordis.NewServiceKey[Reporter]("host.report")

// Reporter records declared events.
type Reporter interface {
	// Record sends the declared event key with fields on its channel, or drops it
	// when the channel's kind has no permit. It returns report/undeclared-event,
	// report/undeclared-field, report/missing-field or report/field-value, and
	// queues nothing, when the event breaks its declaration.
	Record(ctx context.Context, key string, fields Fields) error
}

// Identity creates the installation identifier for a purpose that is on, and
// reads the one the home holds now (identity.Service).
type Identity interface {
	Ensure(ctx context.Context, p identity.Purpose) (string, error)
	Current(ctx context.Context) (id string, ok bool, err error)
}

// ServiceName is the resource's service.name.
const ServiceName = "dsh"

// Config is report.Config: the channels' limits. Whether each channel sends,
// and where, is the sharing gate's (sharing.Config's analytics and telemetry
// kinds), so the one off-switch stops both. Zero fields take the defaults.
type Config struct {
	// Gzip compresses request bodies; nil is true.
	Gzip *bool `json:"gzip,omitempty"`
	// MaxQueue is the records a channel holds; 0 is 2048.
	MaxQueue int `json:"maxQueue,omitempty"`
	// MaxBatchRecords is the records per request; 0 is 512.
	MaxBatchRecords int `json:"maxBatchRecords,omitempty"`
	// MaxRequestBytes is the uncompressed request body; 0 is 1,000,000, at most 4,000,000.
	MaxRequestBytes int `json:"maxRequestBytes,omitempty"`
	// FlushInterval is the longest a record waits; 0 is 30 s.
	FlushInterval time.Duration `json:"flushInterval,omitempty"`
	// RequestTimeout is one request's deadline; 0 is 15 s.
	RequestTimeout time.Duration `json:"requestTimeout,omitempty"`
}

// Validate refuses negative limits, a batch above the queue and a request size
// above otlplog.HardMaxRequestBytes.
func (c Config) Validate() error {
	o := c.options("")
	switch {
	case c.MaxQueue < 0 || c.MaxBatchRecords < 0 || c.MaxRequestBytes < 0 || c.FlushInterval < 0 || c.RequestTimeout < 0:
		return errors.New("report: a limit is negative")
	case o.MaxBatchRecords > o.MaxQueue:
		return fmt.Errorf("report: maxBatchRecords %d exceeds maxQueue %d", o.MaxBatchRecords, o.MaxQueue)
	case o.MaxRequestBytes > otlplog.HardMaxRequestBytes:
		return fmt.Errorf("report: maxRequestBytes %d exceeds %d", o.MaxRequestBytes, otlplog.HardMaxRequestBytes)
	}
	return nil
}

func (c Config) options(endpoint string) otlplog.Options {
	o := otlplog.Options{
		Endpoint: endpoint, Gzip: c.Gzip == nil || *c.Gzip, Scope: otlplog.Scope{Name: Name},
		MaxQueue: 2048, MaxBatchRecords: 512, MaxRequestBytes: 1_000_000,
		FlushInterval: 30 * time.Second, RequestTimeout: 15 * time.Second,
	}
	if c.MaxQueue > 0 {
		o.MaxQueue = c.MaxQueue
	}
	if c.MaxBatchRecords > 0 {
		o.MaxBatchRecords = c.MaxBatchRecords
	}
	if c.MaxRequestBytes > 0 {
		o.MaxRequestBytes = c.MaxRequestBytes
	}
	if c.FlushInterval > 0 {
		o.FlushInterval = c.FlushInterval
	}
	if c.RequestTimeout > 0 {
		o.RequestTimeout = c.RequestTimeout
	}
	return o
}

// Options build a Service.
type Options struct {
	Gate     *sharing.Gate
	Exporter *otlplog.Service
	Identity Identity
	Config   Config
	// Version and OS are the resource's service.version and os.type; empty is
	// "devel" and runtime.GOOS.
	Version, OS string
	// Owner releases every permit when it ends, discarding what is queued; nil
	// leaves that to Close, which drains first. Withdrawn consent ends a permit
	// either way.
	Owner context.Context
	// Logger receives the exporter's local diagnostics; nil discards them.
	Logger *slog.Logger
	// Now stamps records; nil is time.Now.
	Now func() time.Time
}

// Stats count what Record did.
type Stats struct {
	Sent    int // handed to a channel
	Dropped int // no permit, or the channel refused it
	Refused int // broke its declaration
}

// Service is the Reporter.
type Service struct {
	o Options

	mu      sync.Mutex
	lanes   map[Channel]*lane
	stats   Stats
	closed  bool
	retired sync.WaitGroup
}

// lane is one channel's permit and exporter channel, and the installation
// identifier its resource carries.
type lane struct {
	permit *sharing.Permit
	ch     *otlplog.Channel
	id     string
}

// New returns a reporter; it opens nothing until a permitted record.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Version == "" {
		o.Version = "devel"
	}
	if o.OS == "" {
		o.OS = runtime.GOOS
	}
	return &Service{o: o, lanes: map[Channel]*lane{}}
}

// Record implements Reporter.
func (s *Service) Record(ctx context.Context, key string, fields Fields) error {
	d, ok := lookup(key)
	if !ok {
		s.count(func(st *Stats) { st.Refused++ })
		return herr.Newf(ReasonUndeclaredEvent, "no catalogue declares event %q", key)
	}
	attrs, err := d.encode(fields)
	if err != nil {
		s.count(func(st *Stats) { st.Refused++ })
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.laneLocked(ctx, d.Channel)
	if err != nil || l == nil {
		s.stats.Dropped++
		return err
	}
	if _, ok := l.ch.Emit(otlplog.Record{EventName: key, Time: s.o.Now(), Level: slog.LevelInfo, Attrs: attrs}); !ok {
		s.stats.Dropped++
		return nil
	}
	s.stats.Sent++
	return nil
}

// laneLocked is c's live lane, opened under a new permit when it has none; nil
// when c's kind has no permit. A lane whose identifier the home no longer holds
// (identity reset, here or by another process) is retired and a new one opened,
// so no record after a reset carries the identifier from before it.
func (s *Service) laneLocked(ctx context.Context, c Channel) (*lane, error) {
	if s.closed || s.o.Gate == nil {
		return nil, nil
	}
	if l := s.lanes[c]; l != nil {
		if l.permit.Context().Err() != nil {
			l.permit.Release()
			delete(s.lanes, c)
		} else {
			id, ok, err := s.o.Identity.Current(ctx)
			if err != nil {
				return nil, err
			}
			if ok && id == l.id {
				return l, nil
			}
			delete(s.lanes, c)
			s.retireLocked(l)
		}
	}
	p, err := s.o.Gate.PermitFor(s.o.Owner, c.Kind())
	if err != nil {
		return nil, nil
	}
	id, err := s.ensure(ctx, c)
	if err != nil {
		p.Release()
		if herr.Has(err, identity.ReasonNotEnabled) {
			return nil, nil
		}
		return nil, err
	}
	o := s.o.Config.options(p.Destination())
	o.Logger = s.o.Logger
	o.Resource = func() []slog.Attr {
		return []slog.Attr{
			slog.String("service.name", ServiceName),
			slog.String("service.version", s.o.Version),
			slog.String("os.type", s.o.OS),
			slog.String("host.arch", runtime.GOARCH),
			slog.String("dsh.installation.id", id),
		}
	}
	if s.o.Exporter == nil {
		p.Release()
		return nil, errors.New("report: no exporter")
	}
	ch, err := s.o.Exporter.Open(p, o)
	if err != nil {
		p.Release()
		return nil, err
	}
	l := &lane{permit: p, ch: ch, id: id}
	s.lanes[c] = l
	return l, nil
}

// retireLocked drains l's queue, records taken under the identifier before a
// reset, for at most otlplog.DrainTimeout without holding up Record, then
// releases its permit; Close waits for it.
func (s *Service) retireLocked(l *lane) {
	s.retired.Add(1)
	go func() {
		defer s.retired.Done()
		ctx, cancel := context.WithTimeout(context.Background(), otlplog.DrainTimeout)
		defer cancel()
		_ = l.ch.Shutdown(ctx)
		l.permit.Release()
	}()
}

func (s *Service) ensure(ctx context.Context, c Channel) (string, error) {
	if s.o.Identity == nil {
		return "", herr.New(identity.ReasonNotEnabled, "no identity service")
	}
	p := identity.PurposeTelemetry
	if c == Product {
		p = identity.PurposeAnalytics
	}
	return s.o.Identity.Ensure(ctx, p)
}

func (s *Service) count(f func(*Stats)) {
	s.mu.Lock()
	f(&s.stats)
	s.mu.Unlock()
}

// Stats returns the counts so far.
func (s *Service) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

// Close drains every open channel until ctx ends, then releases its permit;
// later records are dropped.
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	lanes := s.lanes
	s.lanes = map[Channel]*lane{}
	s.mu.Unlock()
	var errs []error
	for _, l := range lanes {
		errs = append(errs, l.ch.Shutdown(ctx))
		l.permit.Release()
	}
	s.retired.Wait()
	return errors.Join(errs...)
}
