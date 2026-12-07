//go:build testhook

package builtin

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
)

// TestSenderName is the catalogue name of the testhook telemetry sender of
// DH-E-HOST-11 (host-telemetry.md): under a sharing permit for the telemetry
// kind it opens an otlplog channel to Endpoint, emits numbered records when a
// test asks (a decimal count written to <dir>/emit) and logs every OnBatch
// outcome to <dir>/outcomes.log. It holds no credential and sends only what it
// numbers. No release build carries the tag: the wheel writer
// (internal/release/pywheel) and the release rehearsal (tools/harness-gate
// rehearse) refuse a binary built with it.
const TestSenderName = "host.testkit-sender"

// TestSenderConfig is the sender's configuration: the directory it is driven
// through and the full OTLP/HTTP logs URL.
type TestSenderConfig struct {
	Dir      string `json:"dir"`
	Endpoint string `json:"endpoint"`
}

// senderPoll is how often the sender looks for a request.
const senderPoll = 20 * time.Millisecond

var testSender = cordis.Define(TestSenderName, func(ctx *cordis.Context, cfg TestSenderConfig) error {
	gate, err := sharing.ConfiguredKey.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := otlplog.Key.Get(ctx)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(cfg.Dir) {
		return fmt.Errorf("%s: dir %q is not an absolute path", TestSenderName, cfg.Dir)
	}
	log := &senderLog{path: filepath.Join(cfg.Dir, "outcomes.log")}
	permit, err := gate.PermitFor(ctx.Lifetime(), sharing.Telemetry)
	if err != nil {
		log.line("no-permit", err.Error())
		return err
	}
	o := otlplog.Defaults(cfg.Endpoint)
	o.Scope = otlplog.Scope{Name: TestSenderName}
	o.FlushInterval = 100 * time.Millisecond
	// Long enough that a request DH-E-HOST-11 holds at the collector's
	// boundary ends by the switch's cancellation, not by its own deadline.
	o.RequestTimeout = 30 * time.Second
	o.OnBatch = log.outcome
	ch, err := svc.NewChannel(ctx, permit, o)
	if err != nil {
		log.line("no-channel", err.Error())
		return err
	}
	_, err = ctx.Effect(TestSenderName+" requests", func() (cordis.Disposer, error) {
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			runSender(stop, permit.Context().Done(), cfg.Dir, ch.Emit, log)
		}()
		return func() error { close(stop); <-done; return nil }, nil
	})
	if err == nil {
		log.line("ready")
	}
	return err
}, cordis.WithInject(sharing.ConfiguredKey.Name(), otlplog.Key.Name()))

// runSender serves requests until stop: every senderPoll it takes <dir>/emit (a
// count, removed once read) and emits that many records numbered from the last
// one, logging the range; once withdrawn closes it logs the time, once. A
// record the channel refuses (seq 0: closed or withdrawn) is logged refused and
// not numbered, so the numbers stay the channel's sequence numbers.
func runSender(stop, withdrawn <-chan struct{}, dir string, emit func(otlplog.Record) (uint64, bool), log *senderLog) {
	tick := time.NewTicker(senderPoll)
	defer tick.Stop()
	var last uint64
	for {
		select {
		case <-stop:
			return
		case <-withdrawn:
			log.line("withdrawn", strconv.FormatInt(time.Now().UnixNano(), 10))
			withdrawn = nil
		case <-tick.C:
			n, ok := takeRequest(dir, log)
			if !ok {
				continue
			}
			first := last + 1
			for range n {
				next := last + 1
				seq, _ := emit(otlplog.Record{Body: "record " + strconv.FormatUint(next, 10), Attrs: []slog.Attr{slog.Int64("seq", int64(next))}})
				switch {
				case seq == 0:
					log.line("refused", strconv.FormatUint(next, 10))
				case seq != next:
					log.line("mismatch", strconv.FormatUint(next, 10), strconv.FormatUint(seq, 10))
					last = seq
				default:
					last = seq
				}
			}
			if last >= first {
				log.line("emitted", strconv.FormatUint(first, 10), strconv.FormatUint(last, 10))
			}
		}
	}
}

// takeRequest reads and removes <dir>/emit; a malformed count is logged and
// dropped.
func takeRequest(dir string, log *senderLog) (int, bool) {
	p := filepath.Join(dir, "emit")
	data, err := os.ReadFile(p)
	if err != nil {
		return 0, false
	}
	if err := os.Remove(p); err != nil {
		log.line("bad-request", err.Error())
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || n <= 0 {
		log.line("bad-request", strconv.Quote(string(data)))
		return 0, false
	}
	return n, true
}

// senderLog appends one space-separated line per event to path.
type senderLog struct {
	mu   sync.Mutex
	path string
}

// outcome logs an OnBatch outcome: status, first, last, records, rejected and
// the time it was reported.
func (l *senderLog) outcome(o otlplog.Outcome) {
	l.line(o.Status.String(), strconv.FormatUint(o.First, 10), strconv.FormatUint(o.Last, 10),
		strconv.Itoa(o.Records), strconv.Itoa(o.Rejected), strconv.FormatInt(time.Now().UnixNano(), 10))
}

func (l *senderLog) line(fields ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(strings.Join(fields, " ") + "\n")
}

func init() {
	extra = append(extra, catalog.Item{Name: TestSenderName, Component: testSender, Config: reflect.TypeFor[TestSenderConfig]()})
}
