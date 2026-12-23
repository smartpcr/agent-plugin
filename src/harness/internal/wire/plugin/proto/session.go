package proto

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// Host defaults (extensions.md §6.2, host.Config).
const (
	DefaultMaxLineBytes   = 1 << 20
	DefaultMaxPending     = 64
	DefaultCallTimeout    = 60 * time.Second
	DefaultStartupTimeout = 30 * time.Second
	// MaxListPages bounds the pages of one initial listing.
	MaxListPages = 64
)

// Config is one host-side protocol session.
type Config struct {
	Manifest       *plugin.Manifest // the identity the plugin must answer with
	Grants         []plugin.Capability
	StateDir       string
	Trust          string
	Limits         HostLimits // zero fields take the defaults
	StartupTimeout time.Duration
	HostVersion    string
	// Handlers serve the plugin's requests that passed the gate (host/callTool,
	// host/subscribe, ...). A gated method with no handler is plugin/unavailable.
	Handlers map[string]jsonrpc.Handler
	// OnNotify receives the plugin's notifications that passed the gate, except
	// log, which the session writes to Log under the plugin's label.
	OnNotify func(method string, params json.RawMessage)
	Log      *slog.Logger
}

// Session is the host's side of one plugin process's protocol session
// (DH-D-EXT-2, C133). Start runs the handshake; every plugin-to-host message then
// passes the capability gate (DH-D-EXT-3) before any handler sees it.
type Session struct {
	cfg         Config
	gate        *plugin.Gate
	conn        *jsonrpc.Conn
	log         *slog.Logger
	initialized atomic.Bool
	serving     atomic.Int64 // tools/call requests in flight: the call context
	denials     atomic.Int64
	version     int

	lmu    sync.Mutex // guards the listings, which Relist replaces
	tools  []Tool
	skills []Skill
}

// Start speaks to a plugin on r and w and returns once it is ready: initialize
// answered with an offered version and the manifest's identity, initialized sent,
// and the first tools and skills listings pulled when granted, all within the
// startup timeout. Any failure closes the session.
func Start(ctx context.Context, r io.Reader, w io.Writer, cfg Config) (*Session, error) {
	if cfg.Limits.MaxLineBytes <= 0 {
		cfg.Limits.MaxLineBytes = DefaultMaxLineBytes
	}
	if cfg.Limits.MaxPending <= 0 {
		cfg.Limits.MaxPending = DefaultMaxPending
	}
	if cfg.Limits.CallTimeoutMs <= 0 {
		cfg.Limits.CallTimeoutMs = DefaultCallTimeout.Milliseconds()
	}
	if cfg.StartupTimeout <= 0 {
		cfg.StartupTimeout = DefaultStartupTimeout
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	// The session holds its own copy: a grant set is fixed for one session.
	cfg.Grants = plugin.CloneGrants(cfg.Grants)
	s := &Session{cfg: cfg, gate: plugin.NewGate(cfg.Grants), log: cfg.Log.With("plugin", string(cfg.Manifest.Name))}
	methods := map[string]jsonrpc.Handler{}
	for _, m := range plugin.Methods {
		if !m.Notification {
			methods[m.Method] = s.serve(m.Method)
		}
	}
	s.conn = jsonrpc.Serve(context.Background(), r, w, jsonrpc.Options{
		MaxFrameBytes: cfg.Limits.MaxLineBytes,
		MaxPending:    cfg.Limits.MaxPending,
		MaxInFlight:   cfg.Limits.MaxPending,
		Methods:       methods,
		Unknown:       s.unknown,
		OnNotify:      s.notified,
		Log:           cfg.Log,
	})
	ctx, cancel := context.WithTimeout(ctx, cfg.StartupTimeout)
	defer cancel()
	if err := s.handshake(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) handshake(ctx context.Context) error {
	m := s.cfg.Manifest
	var res InitializeResult
	err := s.conn.Call(ctx, plugin.MethodInitialize, InitializeParams{
		ProtocolVersions: Versions, Plugin: m.Name, StateDir: s.cfg.StateDir,
		Trust: s.cfg.Trust, Grants: s.cfg.Grants, Limits: s.cfg.Limits,
	}, &res)
	if err != nil {
		return fmt.Errorf("plugin %s: initialize: %w", m.Name, err)
	}
	if !slices.Contains(Versions, res.ProtocolVersion) {
		return plugin.Errorf(plugin.ReasonVersionUnsupported, fmt.Sprintf("the plugin chose version %d; the host offered %v", res.ProtocolVersion, Versions))
	}
	if res.Name != m.Name || res.Version != m.Version {
		return plugin.Errorf(plugin.ReasonIdentityMismatch, fmt.Sprintf("the plugin says %s %s; the manifest says %s %s", res.Name, res.Version, m.Name, m.Version))
	}
	s.version = res.ProtocolVersion
	s.initialized.Store(true)
	if err := s.conn.Notify(plugin.MethodInitialized, Empty{}); err != nil {
		return err
	}
	if err := s.Relist(ctx, plugin.MethodToolsChanged); err != nil {
		return err
	}
	return s.Relist(ctx, plugin.MethodSkillsChanged)
}

// Relist pulls the listing a change notification names again (tools/changed:
// tools/list; skills/changed: skills/list) and replaces the held one whole. A
// listing whose capability is not granted stays empty; a failed pull keeps the
// last one.
func (s *Session) Relist(ctx context.Context, changed string) error {
	switch changed {
	case plugin.MethodToolsChanged:
		if !s.gate.Granted(plugin.CapToolsOffer) {
			return nil
		}
		var got []Tool
		if err := pages(ctx, s, plugin.MethodToolsList, func(r ToolsListResult) string {
			got = append(got, r.Tools...)
			return r.NextCursor
		}); err != nil {
			return err
		}
		s.lmu.Lock()
		s.tools = got
		s.lmu.Unlock()
	case plugin.MethodSkillsChanged:
		if !s.gate.Granted(plugin.CapSkillsProvide) {
			return nil
		}
		var got []Skill
		if err := pages(ctx, s, plugin.MethodSkillsList, func(r SkillsListResult) string {
			got = append(got, r.Skills...)
			return r.NextCursor
		}); err != nil {
			return err
		}
		s.lmu.Lock()
		s.skills = got
		s.lmu.Unlock()
	default:
		return plugin.Errorf(plugin.ReasonUnknownMethod, changed+" names no listing")
	}
	return nil
}

// pages pulls a listing until its cursor ends, at most MaxListPages pages.
func pages[R any](ctx context.Context, s *Session, method string, add func(R) string) error {
	cursor := ""
	for range MaxListPages {
		var r R
		if err := s.conn.Call(ctx, method, ListParams{Cursor: cursor}, &r); err != nil {
			return fmt.Errorf("plugin %s: %s: %w", s.cfg.Manifest.Name, method, err)
		}
		next := add(r)
		if next == "" {
			return nil
		}
		cursor = next
	}
	return plugin.Errorf(plugin.ReasonInvalidResult, fmt.Sprintf("%s returned more than %d pages", method, MaxListPages))
}

// admit runs every plugin-to-host message through the handshake order and the
// gate, logging and counting each refusal.
// A request sent as a notification, or the reverse, is plugin/unknown-method.
func (s *Session) admit(method string, notification bool, params json.RawMessage) *jsonrpc.Error {
	var err *jsonrpc.Error
	row, known := plugin.LookupMethod(method)
	switch {
	case !s.initialized.Load():
		err = &jsonrpc.Error{Code: jsonrpc.CodeApplication, Message: method + " before the initialize answer", Reason: plugin.ReasonNotInitialized}
	case known && row.Notification != notification:
		kind := map[bool]string{true: "a notification", false: "a request"}
		err = &jsonrpc.Error{Code: jsonrpc.CodeApplication, Message: fmt.Sprintf("%s is %s, not %s", method, kind[row.Notification], kind[notification]), Reason: plugin.ReasonUnknownMethod}
	default:
		err = s.gate.Check(method, params)
	}
	if err != nil {
		s.denials.Add(1)
		s.log.Warn("plugin message refused", "method", method, "reason", err.Reason, "details", string(err.Details), "message", err.Message)
	}
	return err
}

func (s *Session) serve(method string) jsonrpc.Handler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		if err := s.admit(method, false, params); err != nil {
			return nil, err
		}
		switch method {
		case plugin.MethodPing:
			return Empty{}, nil
		case plugin.MethodDescribe:
			return DescribeResult{Grants: s.cfg.Grants, Limits: s.cfg.Limits, HostVersion: s.cfg.HostVersion}, nil
		case plugin.MethodCallTool:
			if s.serving.Load() == 0 {
				return nil, plugin.Errorf(plugin.ReasonNoCallContext, "host/callTool outside a served tools/call")
			}
		}
		h := s.cfg.Handlers[method]
		if h == nil {
			return nil, plugin.Errorf(plugin.ReasonUnavailable, "the host serves no "+method)
		}
		return h(ctx, params)
	}
}

// unknown answers a request with no row in the method table. It passes admission
// like any other request, so it is refused (not-initialized or unknown-method)
// and logged, and reaches no handler.
func (s *Session) unknown(_ context.Context, method string, params json.RawMessage) (any, error) {
	if err := s.admit(method, false, params); err != nil {
		return nil, err
	}
	return nil, plugin.Errorf(plugin.ReasonUnknownMethod, method)
}

func (s *Session) notified(method string, params json.RawMessage) {
	if s.admit(method, true, params) != nil {
		return
	}
	if method != plugin.MethodLog {
		if s.cfg.OnNotify != nil {
			s.cfg.OnNotify(method, params)
		}
		return
	}
	var p LogParams
	if json.Unmarshal(params, &p) != nil {
		return
	}
	var level slog.Level
	if level.UnmarshalText([]byte(p.Level)) != nil {
		level = slog.LevelInfo
	}
	s.log.Log(context.Background(), level, p.Message, "source", "plugin")
}

// Call sends a host-to-plugin request under the call deadline. A method the host
// may not send, or whose capability the plugin does not hold, is refused without
// reaching the plugin. Ending ctx sends $/cancel. While a tools/call is pending,
// the plugin may make nested host/callTool requests.
func (s *Session) Call(ctx context.Context, method string, params, result any) error {
	if err := s.outbound(method, false); err != nil {
		return err
	}
	if method == plugin.MethodToolsCall {
		s.serving.Add(1)
		defer s.serving.Add(-1)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.cfg.Limits.CallTimeoutMs)*time.Millisecond)
	defer cancel()
	return s.conn.Call(ctx, method, params, result)
}

// Notify sends a host-to-plugin notification, such as events/notify.
func (s *Session) Notify(method string, params any) error {
	if err := s.outbound(method, true); err != nil {
		return err
	}
	return s.conn.Notify(method, params)
}

// Written returns once every frame sent before it has been written to the
// plugin, so a sender paced by it waits on a plugin that reads slowly instead
// of piling frames up in the connection's queue.
func (s *Session) Written(ctx context.Context) error { return s.conn.Barrier(ctx) }

func (s *Session) outbound(method string, notification bool) error {
	row, ok := plugin.LookupMethod(method)
	if !ok || row.Direction == plugin.PluginToHost || row.Notification != notification {
		return plugin.Errorf(plugin.ReasonUnknownMethod, fmt.Sprintf("the host does not send %q this way", method))
	}
	if !s.initialized.Load() {
		return plugin.Errorf(plugin.ReasonNotInitialized, method+" before the handshake")
	}
	if row.Needs != "" && !s.gate.Granted(row.Needs) {
		return plugin.Errorf(plugin.ReasonCapabilityDenied, fmt.Sprintf("%s needs %s, which the plugin does not hold", method, row.Needs))
	}
	return nil
}

// Version is the negotiated protocol version.
func (s *Session) Version() int { return s.version }

// Tools and Skills are the current listings, each a copy: pulled during Start
// and again by Relist.
func (s *Session) Tools() []Tool {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	return slices.Clone(s.tools)
}

func (s *Session) Skills() []Skill {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	return slices.Clone(s.skills)
}

// Denials counts plugin messages the handshake order or the gate refused.
func (s *Session) Denials() int64 { return s.denials.Load() }

// Done is closed when the connection ends.
func (s *Session) Done() <-chan struct{} { return s.conn.Done() }

// Shutdown closes the gate first (authority before anything else), asks the
// plugin to finish, and closes the connection.
func (s *Session) Shutdown(ctx context.Context) error {
	s.gate.Close()
	err := s.conn.Call(ctx, plugin.MethodShutdown, Empty{}, nil)
	_ = s.conn.Close()
	return err
}

// Close closes the gate and the connection at once.
func (s *Session) Close() {
	s.gate.Close()
	_ = s.conn.Close()
}
