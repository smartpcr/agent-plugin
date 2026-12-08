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

// DefaultIdentityCheck is how often, by default, open lanes' identifier is
// compared with the one the home holds.
const DefaultIdentityCheck = time.Second

// IdentityTimeout bounds each identity read or creation the reporter makes, so
// a slow or locked home cannot hold up a caller or the recheck without limit.
const IdentityTimeout = 2 * time.Second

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
	// IdentityCheck is how often, while a lane is open, a background check reads
	// the home's identifier and retires every lane carrying another one (an
	// identity reset, here or by another process); 0 is DefaultIdentityCheck.
	// Record itself never reads the home once its lane is open.
	IdentityCheck time.Duration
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
	opened  uint64 // lanes opened so far; each lane's gen is its number
	stats   Stats
	closed  bool
	retired sync.WaitGroup

	// watchStop ends the identity recheck, started with the first lane;
	// watching waits for it.
	watchStop context.CancelFunc
	watching  sync.WaitGroup
}

// lane is one channel's permit and exporter channel, and the installation
// identifier its resource carries.
type lane struct {
	permit *sharing.Permit
	ch     *otlplog.Channel
	id     string
	gen    uint64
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
	if o.IdentityCheck <= 0 {
		o.IdentityCheck = DefaultIdentityCheck
	}
	return &Service{o: o, lanes: map[Channel]*lane{}}
}

// Record implements Reporter. Once the event's lane is open it does no
// database work and never waits on I/O: the identifier the lane carries is
// rechecked off this path (Options.IdentityCheck). Opening a lane reads or
// creates the identifier for at most IdentityTimeout.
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
// when c's kind has no permit. It reads nothing from the home for a lane that
// is open: checkIdentity retires a lane whose identifier the home no longer
// holds, and the next record opens a new one under the identifier it holds now.
func (s *Service) laneLocked(ctx context.Context, c Channel) (*lane, error) {
	if s.closed || s.o.Gate == nil {
		return nil, nil
	}
	if l := s.lanes[c]; l != nil {
		if l.permit.Context().Err() == nil {
			return l, nil
		}
		l.permit.Release()
		delete(s.lanes, c)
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
	s.opened++
	l := &lane{permit: p, ch: ch, id: id, gen: s.opened}
	s.lanes[c] = l
	s.watchLocked()
	return l, nil
}

// watchLocked starts the identity recheck once, with the first lane; it runs
// until Close, or until Owner ends.
func (s *Service) watchLocked() {
	if s.watchStop != nil {
		return
	}
	base := s.o.Owner
	if base == nil {
		base = context.Background()
	}
	ctx, stop := context.WithCancel(base)
	s.watchStop = stop
	s.watching.Add(1)
	go func() {
		defer s.watching.Done()
		t := time.NewTicker(s.o.IdentityCheck)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_ = s.checkIdentity(ctx)
			}
		}
	}()
}

// checkIdentity reads the identifier the home holds, for at most
// IdentityTimeout and without holding s.mu, and retires every lane opened
// before the read that carries another one (identity reset, here or by another
// process), so the next record opens a lane under the new identifier. A failed
// read retires nothing; the next tick tries again.
func (s *Service) checkIdentity(ctx context.Context) error {
	s.mu.Lock()
	seen := s.opened
	s.mu.Unlock()
	rctx, cancel := context.WithTimeout(ctx, IdentityTimeout)
	defer cancel()
	id, ok, err := s.o.Identity.Current(rctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	for c, l := range s.lanes {
		// A lane opened after the read may carry an identifier newer than it.
		if l.gen > seen || (ok && id == l.id) {
			continue
		}
		delete(s.lanes, c)
		s.retireLocked(l)
	}
	return nil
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
	ctx, cancel := context.WithTimeout(ctx, IdentityTimeout)
	defer cancel()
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
	stop := s.watchStop
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
	s.watching.Wait()
	var errs []error
	for _, l := range lanes {
		errs = append(errs, l.ch.Shutdown(ctx))
		l.permit.Release()
	}
	s.retired.Wait()
	return errors.Join(errs...)
}
