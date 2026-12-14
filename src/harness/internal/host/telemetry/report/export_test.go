package report

import (
	"context"
	"log/slog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
)

// TryDeclare is Declare returning its error instead of panicking.
func TryDeclare(channel Channel, entries ...Entry) (Catalogue, error) {
	return declare(channel, entries)
}

// PermitContext is the context of c's current permit; nil when c has no lane.
func (s *Service) PermitContext(c Channel) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.lanes[c]; l != nil {
		return l.permit.Context()
	}
	return nil
}

// Options is the exporter options c gives a channel to endpoint.
func (c Config) Options(endpoint string) otlplog.Options { return c.options(endpoint) }

// Encode is what Record would send for key and fields.
func Encode(key string, fields Fields) ([]slog.Attr, error) {
	d, _ := lookup(key)
	return d.encode(fields)
}

// LogTo is the slog logger host.report gives the exporter over l.
func LogTo(l *cordis.Logger) *slog.Logger { return slog.New(logHandler{l}) }
