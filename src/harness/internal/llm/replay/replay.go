// Package replay is the component llm.replay (DH-D-UTIL-7, C54;
// DH-ADR-UTIL-7): it answers every model attempt of a run from a recorded session
// log, so the built binary replays a committed scenario without a key. The log is
// the product's own export format (session.jsonl in the scenario directory); its
// assistant/message and assistant/attempt events, in order, are the script. The
// component listens on llm.StreamAround: before serving attempt n it compares the
// live request's digest with the n-th recorded one and fails the attempt with
// replay/request-mismatch when they differ, so a replay also checks what the
// binary sent (DH-O-4). A recorded failed attempt replays as that failure. An
// attempt past the script fails with replay/unscripted, and a run that ends with
// script left fails its unload with replay/unconsumed.
//
// A session with children (H-10) is bound by lineage: the root's ledger
// (subagent/started) starts each child of the tree, and the child that starts
// N-th is child-N, whatever its name or id; its export is
// children/child-N.jsonl beside the root's, and each attempt is served from
// the script of the session that sent it, found by walking its header's
// creators to the root and reading the root's ledger. A forked child's
// inherited events are its creator's and are not its script.
package replay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the catalogue name of Component.
const Name = "llm.replay"

// ServedBy names the replay in each attempt record it serves.
const ServedBy = "replay"

// SessionFile is the recorded log in a scenario directory.
const SessionFile = "session.jsonl"

// The reasons of the replay's failures (util-test-support.md sec. 6.2).
const (
	Unscripted      herr.Reason = "replay/unscripted"
	Unconsumed      herr.Reason = "replay/unconsumed"
	RequestMismatch herr.Reason = "replay/request-mismatch"
)

// The modes. ModeReplay (the default) plays the recorded replies and checks each
// request; ModeRefresh plays them without the check, so the runner can rewrite
// the expected log and requests from the run (an authored script's first run, or
// a reviewed prompt change). Record runs a live route instead of this
// component (test/replay/cmd/dsh-replay record).
const (
	ModeReplay  = "replay"
	ModeRefresh = "refresh"
)

// Config is replay.Config (util-test-support.md sec. 6.2).
type Config struct {
	// Scenario is the scenario directory holding session.jsonl; required.
	Scenario string `json:"scenario"`
	// Mode is "replay" (the default) or "refresh".
	Mode string `json:"mode,omitempty"`
	// Route, when set, is registered as a stub route with the one model Model
	// ("replay" when empty), so a recorded route no loaded provider registers can
	// still be bound without a key. The stub is never reached: the replay serves
	// every attempt.
	Route string `json:"route,omitempty"`
	Model string `json:"model,omitempty"`
	// Requests, when set, is a directory that receives each live request's
	// canonical form as NNN.json in attempt order, for the runner to compare.
	Requests string `json:"requests,omitempty"`
	// Pace, when set, streams each text and reasoning block as Deltas pieces
	// of near-equal length, one every Every, as a provider would; unset, a
	// block is one delta, at once. The web speed gate replays its reply at
	// 120 deltas every 16ms (DH-ADR-WEBAPP-7).
	Pace *Pace `json:"pace,omitempty"`
}

// Pace is Config.Pace: Every is a Go duration ("16ms"), Deltas at least 1.
type Pace struct {
	Every  string `json:"every"`
	Deltas int    `json:"deltas"`
}

// pace is a checked Pace.
type pace struct {
	every  time.Duration
	deltas int
}

func (c *Pace) check() (pace, error) {
	if c == nil {
		return pace{deltas: 1}, nil
	}
	every, err := time.ParseDuration(c.Every)
	if err != nil || every < 0 || c.Deltas < 1 {
		return pace{}, fmt.Errorf("replay: pace {every %q, deltas %d}: want a duration of 0 or more and 1 or more deltas", c.Every, c.Deltas)
	}
	return pace{every: every, deltas: c.Deltas}, nil
}

// ScenarioFile is the manifest of a scenario directory.
const ScenarioFile = "scenario.json"

// Scenario is a scenario directory's scenario.json: what a replay of the
// directory starts and sends. It is release code because `dsh headless
// --replay` reads it; the replay runners read it through testkit/fixture.
type Scenario struct {
	// Profile is the profile the run starts; "headless" is the one driver built.
	Profile string `json:"profile"`
	// Input is the prompt the driver sends.
	Input string `json:"input"`
	// Recording is "authored" (a written script, refreshed keylessly) or "live".
	Recording string `json:"recording"`
	// Route and Model are the recorded route and model, registered as a stub.
	Route string `json:"route"`
	Model string `json:"model,omitempty"`
	// OS lists the operating systems the scenario runs on; empty is every one.
	OS []string `json:"os,omitempty"`
}

// ReadScenario reads and checks dir/scenario.json; an unknown field is refused.
func ReadScenario(dir string) (Scenario, error) {
	var m Scenario
	b, err := os.ReadFile(filepath.Join(dir, ScenarioFile))
	if err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("%s: %w", dir, err)
	}
	switch {
	case m.Profile != "headless":
		return m, fmt.Errorf("%s: profile %q: only headless is driven", dir, m.Profile)
	case m.Input == "" || m.Route == "":
		return m, fmt.Errorf("%s: scenario.json needs input and route", dir)
	case m.Recording != "authored" && m.Recording != "live":
		return m, fmt.Errorf("%s: recording %q is neither authored nor live", dir, m.Recording)
	}
	return m, nil
}

// RunsOn reports whether the scenario runs on goos: its OS list is empty or
// names goos.
func (m Scenario) RunsOn(goos string) bool {
	return len(m.OS) == 0 || slices.Contains(m.OS, goos)
}

// Turn is one recorded attempt: the digest of the request it answered and its
// settlement (the assembled message, or the failure, or both).
type Turn struct {
	Digest  string
	Message *vocab.Message
	Usage   *vocab.Usage
	Failure *vocab.Failure
}

// Load reads the script of an export file: its assistant/message and
// assistant/attempt events, in log order.
func Load(r io.Reader) ([]Turn, error) {
	turns, _, err := load(r)
	return turns, err
}

// ChildrenDir is the directory of a scenario holding each child's export as
// KEY.jsonl, KEY being its ChildKey.
const ChildrenDir = "children"

// ChildKey is the lineage identity of the n-th (from 1) distinct child the
// root's ledger starts: stable across a recording and its replay, where names
// repeat and ids are minted afresh.
func ChildKey(n int) string { return "child-" + strconv.Itoa(n) }

// Script is a recorded tree: the root's turns and each child's, by ChildKey.
type Script struct {
	Root     []Turn
	Children map[string][]Turn
}

// LoadScenario reads dir's session.jsonl and, for each child its ledger
// starts, children/KEY.jsonl; a started child without a log fails.
func LoadScenario(dir string) (Script, error) {
	read := func(p string) ([]Turn, int, error) {
		f, err := os.Open(p)
		if err != nil {
			return nil, 0, fmt.Errorf("replay: %w", err)
		}
		defer f.Close()
		return load(f)
	}
	root, n, err := read(filepath.Join(dir, SessionFile))
	if err != nil {
		return Script{}, err
	}
	s := Script{Root: root, Children: map[string][]Turn{}}
	for i := 1; i <= n; i++ {
		key := ChildKey(i)
		turns, _, err := read(filepath.Join(dir, ChildrenDir, key+".jsonl"))
		if err != nil {
			return Script{}, fmt.Errorf("replay: child %s of the recorded tree: %w", key, err)
		}
		s.Children[key] = turns
	}
	return s, nil
}

// startedType is subagent/started, the ledger record that names a child.
const startedType = "subagent/started"

// load is Load and the number of distinct children the log's ledger starts.
// The header's first inherited events (a fork's copy of its creator's log)
// are skipped.
func load(r io.Reader) ([]Turn, int, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 64<<20)
	var turns []Turn
	started := map[string]bool{}
	n, inherited, events := 0, 0, 0
	for sc.Scan() {
		n++
		var line struct {
			Format    *int   `json:"dsh_export"`
			Inherited int    `json:"inherited"`
			Type      string `json:"type"`
			Data      string `json:"data"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			return nil, 0, fmt.Errorf("replay: line %d: %w", n, err)
		}
		if n == 1 {
			if line.Format == nil {
				return nil, 0, errors.New("replay: line 1 is not an export header")
			}
			inherited = line.Inherited
			continue
		}
		if line.Type == "" {
			continue
		}
		if events++; events <= inherited {
			continue
		}
		if line.Type == startedType {
			var st struct {
				Child string `json:"child"`
			}
			if err := json.Unmarshal([]byte(line.Data), &st); err != nil {
				return nil, 0, fmt.Errorf("replay: line %d: %s: %w", n, line.Type, err)
			}
			started[st.Child] = true
			continue
		}
		if line.Type != "assistant/message" && line.Type != "assistant/attempt" {
			continue
		}
		var p struct {
			Message       *vocab.Message `json:"message"`
			RequestDigest string         `json:"request_digest"`
			Usage         *vocab.Usage   `json:"usage"`
			Failure       *vocab.Failure `json:"failure"`
		}
		if err := json.Unmarshal([]byte(line.Data), &p); err != nil {
			return nil, 0, fmt.Errorf("replay: line %d: %s: %w", n, line.Type, err)
		}
		if p.Message == nil && p.Failure == nil {
			return nil, 0, fmt.Errorf("replay: line %d: %s has neither a message nor a failure", n, line.Type)
		}
		turns = append(turns, Turn{Digest: p.RequestDigest, Message: p.Message, Usage: p.Usage, Failure: p.Failure})
	}
	if err := sc.Err(); err != nil {
		return nil, 0, fmt.Errorf("replay: %w", err)
	}
	if n == 0 {
		return nil, 0, errors.New("replay: the log is empty")
	}
	return turns, len(started), nil
}

// Lineage is the ChildKey of the child session id, or "" for a root.
type Lineage func(ctx context.Context, id string) (string, error)

// script is one session's turns and the next to serve.
type script struct {
	turns []Turn
	next  int
}

// Player answers attempts from a script, in order; with a lineage, each
// session of a recorded tree from its own.
type Player struct {
	requests string
	check    bool
	lineage  Lineage
	pace     pace

	mu      sync.Mutex
	scripts map[string]*script
}

// NewPlayer plays turns in mode; requests, when set, is Config.Requests.
func NewPlayer(turns []Turn, mode, requests string) *Player {
	return NewTreePlayer(Script{Root: turns}, mode, requests, nil)
}

// NewTreePlayer plays s in mode, serving each attempt from the script of the
// session lineage names; a nil lineage serves every attempt from the root's.
func NewTreePlayer(s Script, mode, requests string, lineage Lineage) *Player {
	p := &Player{requests: requests, check: mode != ModeRefresh, lineage: lineage, pace: pace{deltas: 1}, scripts: map[string]*script{"": {turns: s.Root}}}
	for name, turns := range s.Children {
		p.scripts[name] = &script{turns: turns}
	}
	return p
}

// Listen is the StreamAround listener: it serves the next turn of the
// sending session's script, or fails the attempt when the script is spent or
// the request is not the recorded one. A normalised recording holds a typed
// token, not a digest, in place of each request digest (the digest covers the
// run's ids); its requests are checked by the runner, which compares them
// normalised with the committed ones. Requests are written as NNN.json for
// the root and KEY-NNN.json for a child.
func (p *Player) Listen(_ *cordis.Context, req llm.StreamRequest, _ func() (llm.StreamDecision, error)) (llm.StreamDecision, error) {
	name := ""
	if p.lineage != nil {
		ctx := req.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		var err error
		if name, err = p.lineage(ctx, req.Request.Meta().Session); err != nil {
			return nil, herr.Newf(Unscripted, "the lineage of session %q: %v", req.Request.Meta().Session, err)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	sc, ok := p.scripts[name]
	if !ok {
		return nil, herr.Newf(Unscripted, "child %q has no recorded log; re-record the scenario", name)
	}
	n := sc.next
	sc.next++
	if p.requests != "" {
		file := fmt.Sprintf("%03d.json", n)
		if name != "" {
			file = name + "-" + file
		}
		if err := os.WriteFile(filepath.Join(p.requests, file), []byte(req.Request.Canonical()+"\n"), 0o600); err != nil {
			return nil, fmt.Errorf("replay: writing request %d: %w", n, err)
		}
	}
	if n >= len(sc.turns) {
		return nil, herr.Newf(Unscripted, "attempt %d%s has no recorded reply (the script has %d); re-record the scenario", n, of(name), len(sc.turns))
	}
	t := sc.turns[n]
	if got := req.Request.Digest(); p.check && strings.HasPrefix(t.Digest, "sha256:") && t.Digest != got {
		return nil, herr.Newf(RequestMismatch, "attempt %d%s sent request %s, the recording answered %s; re-record the scenario or fix the change", n, of(name), got, t.Digest)
	}
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return llm.Serve{Stream: t.Paced(ctx, p.pace.deltas, p.pace.every), ServedBy: ServedBy}, nil
}

func of(name string) string {
	if name == "" {
		return ""
	}
	return " of child " + strconv.Quote(name)
}

// Unconsumed fails when turns of any script were not played.
func (p *Player) Unconsumed() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	names := slices.Sorted(maps.Keys(p.scripts))
	for _, name := range names {
		sc := p.scripts[name]
		if left := len(sc.turns) - sc.next; left > 0 {
			return herr.Newf(Unconsumed, "the run ended with %d of %d recorded replies%s unplayed; re-record the scenario", left, len(sc.turns), of(name))
		}
	}
	return nil
}

// SessionLineage is the Lineage over the session service: a session whose
// header is no subagent's is a root; a child's creators are walked to the
// root, and its key is its ordinal among the children the root's ledger
// starts.
func SessionLineage(svc session.Service) Lineage {
	header := func(ctx context.Context, id string) (session.Header, error) {
		if s, ok := svc.Get(session.ID(id)); ok {
			return s.Header(), nil
		}
		r, done, err := svc.OpenRead(ctx, session.ID(id))
		if err != nil {
			return session.Header{}, err
		}
		defer done()
		return r.Header(), nil
	}
	return func(ctx context.Context, id string) (string, error) {
		h, err := header(ctx, id)
		if err != nil || h.Origin != "subagent" {
			return "", err
		}
		root := h.Creator
		for range 64 {
			rh, err := header(ctx, root)
			if err != nil {
				return "", err
			}
			if rh.Origin != "subagent" || rh.Creator == "" {
				break
			}
			root = rh.Creator
		}
		// Records below a forked root's inherited count are its source's, so a
		// fork starts an empty tree, as its ledger does.
		rh, err := header(ctx, root)
		if err != nil {
			return "", err
		}
		from := event.Seq(rh.InheritedCount)
		var evs []event.Event
		if s, ok := svc.Get(session.ID(root)); ok {
			evs, err = s.Read(ctx, from, 0)
		} else {
			r, done, oerr := svc.OpenRead(ctx, session.ID(root))
			if oerr != nil {
				return "", oerr
			}
			defer done()
			evs, err = r.Read(ctx, from, 0)
		}
		if err != nil {
			return "", err
		}
		seen := map[string]bool{}
		for _, ev := range evs {
			if ev.Type() != startedType {
				continue
			}
			var st struct {
				Child string `json:"child"`
			}
			if json.Unmarshal([]byte(ev.Raw()), &st) != nil || seen[st.Child] {
				continue
			}
			seen[st.Child] = true
			if st.Child == id {
				return ChildKey(len(seen)), nil
			}
		}
		return "", fmt.Errorf("root %q's ledger does not start child %q", root, id)
	}
}

// Stream is the turn as a model stream: each block opened, filled and closed,
// the usage, then the finish (the recorded failure, else tool_calls when the
// message calls a tool, else stop).
func (t Turn) Stream() iter.Seq2[vocab.Chunk, error] {
	return t.Paced(context.Background(), 1, 0)
}

// Paced is Stream with each text and reasoning block split into deltas
// pieces of near-equal length (fewer when the block is shorter), each sent
// every after the one before it; ctx ending stops the stream with its error.
func (t Turn) Paced(ctx context.Context, deltas int, every time.Duration) iter.Seq2[vocab.Chunk, error] {
	wait := func() error {
		if every <= 0 {
			return nil
		}
		tm := time.NewTimer(every)
		defer tm.Stop()
		select {
		case <-tm.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return func(yield func(vocab.Chunk, error) bool) {
		finish := vocab.Finish{Reason: vocab.FinishStop}
		if t.Message != nil {
			for i, b := range t.Message.Blocks() {
				if !yield(vocab.BlockStart{Index: i, Kind: b.Kind}, nil) {
					return
				}
				var text string
				var delta func(string) vocab.Chunk
				switch {
				case b.Text != nil:
					text, delta = b.Text.Text, func(s string) vocab.Chunk { return vocab.TextDelta{Index: i, Text: s} }
				case b.Reasoning != nil:
					text, delta = b.Reasoning.Text, func(s string) vocab.Chunk { return vocab.ReasoningDelta{Index: i, Text: s} }
				case b.ToolUse != nil:
					finish.Reason = vocab.FinishToolCalls
				}
				if delta != nil {
					for _, piece := range split(text, deltas) {
						if err := wait(); err != nil {
							yield(nil, err)
							return
						}
						if !yield(delta(piece), nil) {
							return
						}
					}
				}
				if !yield(vocab.BlockEnd{Index: i, Block: b}, nil) {
					return
				}
			}
		}
		if t.Usage != nil && !yield(vocab.UsageChunk{Usage: *t.Usage}, nil) {
			return
		}
		if t.Failure != nil {
			finish = vocab.Finish{Reason: vocab.FinishError, Failure: t.Failure}
		}
		yield(finish, nil)
	}
}

// split cuts s into n pieces of near-equal rune length, leaving out empty
// ones; an empty s is one empty piece, as an unpaced block is one delta.
func split(s string, n int) []string {
	r := []rune(s)
	if n <= 1 || len(r) == 0 {
		return []string{s}
	}
	out := make([]string, 0, n)
	for k := range n {
		if piece := string(r[k*len(r)/n : (k+1)*len(r)/n]); piece != "" {
			out = append(out, piece)
		}
	}
	return out
}

// stub is the adapter of the stub route; the replay serves every attempt
// before any adapter is reached.
type stub struct{}

func (stub) Prepare(context.Context, vocab.RouteID, string, vocab.CallConfig) (llm.Call, error) {
	return stub{}, nil
}

func (stub) Attempt(context.Context, session.Request) iter.Seq2[vocab.Chunk, error] {
	return func(yield func(vocab.Chunk, error) bool) {
		f, _ := vocab.NewFailure(vocab.CodeInvalidRequest, "replay: the stub route has no provider; only the replay serves it")
		yield(vocab.Finish{Reason: vocab.FinishError, Failure: f}, nil)
	}
}

// Component is llm.replay: it loads the scenario's script, registers the stub
// route when Config.Route is set, listens on llm.StreamAround and, at unload,
// fails with replay/unconsumed when script is left.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	switch {
	case cfg.Scenario == "":
		return errors.New("replay: config.scenario names no scenario directory")
	case cfg.Mode != "" && cfg.Mode != ModeReplay && cfg.Mode != ModeRefresh:
		return fmt.Errorf("replay: mode %q is not supported; only %q and %q", cfg.Mode, ModeReplay, ModeRefresh)
	}
	s, err := LoadScenario(cfg.Scenario)
	if err != nil {
		return err
	}
	rt, err := llm.RuntimeKey.Get(ctx)
	if err != nil {
		return err
	}
	// The session service is looked up per attempt: a composition without one
	// replays a single session, every attempt from the root's script.
	lineage := func(c context.Context, id string) (string, error) {
		svc, ok := session.Key.Lookup(ctx)
		if !ok || id == "" {
			return "", nil
		}
		return SessionLineage(svc)(c, id)
	}
	pc, err := cfg.Pace.check()
	if err != nil {
		return err
	}
	p := NewTreePlayer(s, cfg.Mode, cfg.Requests, lineage)
	p.pace = pc
	if cfg.Route != "" {
		model := cfg.Model
		if model == "" {
			model = "replay"
		}
		if _, err := ctx.Effect(Name+".route", func() (cordis.Disposer, error) {
			reg, err := rt.Register(Name, llm.Route{ID: vocab.RouteID(cfg.Route), Models: []llm.Model{{Name: model}}, Adapter: stub{}})
			if err != nil {
				return nil, err
			}
			return func() error { reg.Close(); return nil }, nil
		}); err != nil {
			return err
		}
	}
	if _, err := llm.StreamAround.On(ctx, p.Listen); err != nil {
		return err
	}
	_, err = ctx.Effect(Name+".unconsumed", func() (cordis.Disposer, error) { return p.Unconsumed, nil })
	return err
}, cordis.WithInject(llm.RuntimeKey.Name()))
