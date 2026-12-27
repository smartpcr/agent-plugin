package oar

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

const (
	// bridgeRevision is bridge.mjs's protocol revision.
	bridgeRevision = 1
	// maxLine bounds one line from the child, maxAnswer its whole text.
	maxLine   = 4 << 20
	maxAnswer = 16 << 20
	// closeWait is how long the child has to leave after its turn before the
	// stop ladder ends it.
	closeWait = 5 * time.Second
)

// The versions the bridge drives: Node from 24, and the OAR release whose calls
// upstream verified. DH-E-OAR-1 widens the range.
var (
	nodeFloor = [3]int{24, 0, 0}
	oarFloor  = [3]int{0, 67, 0}
	oarEnd    = [3]int{0, 68, 0}
)

// The stages of DH-LIB-OAR-R9: with the category, all a parent is told.
const (
	stageBridge   = "bridge unavailable"
	stageRuntime  = "runtime unavailable"
	stageStart    = "start failed"
	stageTurn     = "turn failed"
	stageDeadline = "deadline"
	stageProtocol = "protocol"
	stageCleanup  = "cleanup failed"
)

// diagnostic is the fixed text of a failure.
func diagnostic(stage, category string) string {
	return fmt.Sprintf("the OAR run, outside the sandbox, failed: %s (%s)", stage, category)
}

func failure(stage, category string) error {
	err := error(&external.Ended{Stop: subagent.StopError, Diagnostic: diagnostic(stage, category)})
	switch stage {
	case stageBridge, stageRuntime:
		return fmt.Errorf("%w: %w", subagent.ErrUnavailable, err)
	case stageProtocol:
		return fmt.Errorf("%w: %w", external.ErrProtocol, err)
	}
	return err
}

// message is one line from the child; the fields of its type are set.
type message struct {
	Type string `json:"type"`
	// ready
	Bridge   int      `json:"bridge"`
	OAR      string   `json:"oar"`
	Node     string   `json:"node"`
	Runtimes []string `json:"runtimes"`
	Failure  string   `json:"failure"`
	// installation
	Status  string `json:"status"`
	Version string `json:"version"`
	// text
	ID   string `json:"id"`
	Text string `json:"text"`
	// turn
	Outcome  string `json:"outcome"`
	Category string `json:"category"`
	// Option is the session option OAR refused, when a start failed for that.
	Option string `json:"option"`
	// Detail is native error text: the local log's only, at debug level.
	Detail string `json:"detail"`
}

var categoryPattern = regexp.MustCompile(`^[a-z]+([_-][a-z]+)*$`)

// category is a category the child named, or "unknown": the child is untrusted,
// so anything that is not a short lower-case word is dropped.
func category(s string) string {
	if len(s) > 40 || !categoryPattern.MatchString(s) {
		return "unknown"
	}
	return s
}

// categoryModeRefused is the start failure of an OAR release that takes no permission
// mode for its runtime (0.67.0 and claude, DH-LIB-OAR-R1).
const categoryModeRefused = "permission-mode-refused"

// startCategory is the category of a session that did not open. The refused mode is
// told by the option OAR names and its words for the flag, never by the category
// alone, which every failed start shares.
func (m message) startCategory() string {
	if m.Option == "launchArgs" && strings.Contains(m.Detail, "launchArgs cannot include --permission-mode:") {
		return categoryModeRefused
	}
	return category(m.Category)
}

// version is the x.y.z s starts with; a pre-release or build suffix is ignored.
func version(s string) (v [3]int, ok bool) {
	s, _, _ = strings.Cut(strings.TrimPrefix(s, "v"), "-")
	s, _, _ = strings.Cut(s, "+")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func before(a, b [3]int) bool { return slices.CompareFunc(a[:], b[:], cmp.Compare[int]) < 0 }

// check is what ready says about the bridge child, before any task is sent.
func (m message) check(runtime, pkg string) error {
	node, ok := version(m.Node)
	if !ok || before(node, nodeFloor) {
		return failure(stageBridge, "Node.js 24 or later is needed")
	}
	v, ok := version(m.OAR)
	switch {
	case m.Bridge != bridgeRevision:
		return failure(stageBridge, "the bridge script has another revision")
	case !ok || before(v, oarFloor) || !before(v, oarEnd):
		return failure(stageBridge, "the @botiverse/oar in "+pkg+" is not a 0.67 release")
	case m.Failure != "":
		return failure(stageBridge, "the @botiverse/oar in "+pkg+" could not be loaded")
	case m.Runtimes != nil && !slices.Contains(m.Runtimes, runtime):
		return failure(stageRuntime, "OAR has no runtime "+runtime)
	}
	return nil
}

// answer collects the root-level text: the last non-empty message when the
// runtime labels them, else all of it (DH-LIB-OAR-R6).
type answer struct {
	order []string
	byID  map[string]string
	all   strings.Builder
}

func (a *answer) add(id, text string) {
	a.all.WriteString(text)
	if id == "" {
		return
	}
	if _, ok := a.byID[id]; !ok {
		a.order = append(a.order, id)
	}
	a.byID[id] += text
}

func (a *answer) String() string {
	for _, id := range slices.Backward(a.order) {
		if strings.TrimSpace(a.byID[id]) != "" {
			return a.byID[id]
		}
	}
	return a.all.String()
}

type read struct {
	line []byte
	err  error
}

// drive serves one delegation of prompt over the child's streams. dir is the
// child directory and pkg the package's, named when it cannot be used.
func (c Config) drive(prompt, dir, pkg, inputID string) external.Drive {
	return func(ctx context.Context, conn external.Conn) (string, error) {
		stop := make(chan struct{})
		defer close(stop)
		lines := make(chan read)
		go func() {
			rd := jsonrpc.NewReader(conn.Out, maxLine)
			for {
				raw, err := rd.ReadLine()
				raw = slices.Clone(raw)
				select {
				case lines <- read{raw, err}:
				case <-stop:
					return
				}
				if err != nil {
					return
				}
			}
		}()
		// Each message is written whole by one goroutine at a time; the ask rung
		// may overtake a prompt the child does not take, so it waits aside.
		send := func(m map[string]any) error {
			raw, err := json.Marshal(m)
			if err == nil {
				_, err = conn.In.Write(append(raw, '\n'))
			}
			return err
		}
		conn.OnStop(func(ctx context.Context) error {
			sent := make(chan error, 1)
			go func() {
				sent <- errors.Join(send(map[string]any{"type": "abort"}), send(map[string]any{"type": "close"}))
			}()
			select {
			case err := <-sent:
				return err
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		})
		started := false
		next := func(types ...string) (message, error) {
			var r read
			select {
			case r = <-lines:
			case <-ctx.Done():
				return message{}, context.Cause(ctx)
			}
			var m message
			switch {
			case errors.Is(r.err, io.EOF) && len(r.line) == 0 && !started:
				return m, failure(stageBridge, "Node ended before the bridge started")
			case errors.Is(r.err, io.EOF) && len(r.line) == 0:
				return m, failure(stageProtocol, "the child left before its turn ended")
			case r.err != nil && !errors.Is(r.err, io.EOF):
				return m, failure(stageProtocol, "a line is too long or unreadable")
			case json.Unmarshal(r.line, &m) != nil:
				return m, failure(stageProtocol, "a line is not a message")
			case !slices.Contains(types, m.Type):
				return m, failure(stageProtocol, "an unknown or misplaced message")
			}
			started = true
			if m.Detail != "" {
				slog.Debug("x.oar: the native agent reported an error", "provider", c.Name, "pid", conn.Pid, "detail", m.Detail)
			}
			return m, nil
		}

		m, err := next("ready")
		if err != nil {
			return "", err
		}
		slog.Info("x.oar: a run is outside the sandbox: the native agent's own permission mode applies", "provider", c.Name,
			"runtime", c.Runtime, "pid", conn.Pid, "oar", m.OAR, "node", m.Node, "runtime_tested", postures[c.Runtime].modes != nil,
			"max_duration", c.MaxDuration.String())
		if err := m.check(c.Runtime, pkg); err != nil {
			return "", err
		}
		if err := send(map[string]any{"type": "open", "runtime": c.Runtime, "dir": dir, "model": c.Model, "effort": c.Effort, "launchArgs": c.LaunchArgs}); err != nil {
			return "", failure(stageProtocol, "the child does not read")
		}
		if m, err = next("installation"); err != nil {
			return "", err
		}
		switch m.Status {
		case "available":
		case "not_found", "unsupported":
			return "", failure(stageRuntime, "the program of "+c.Runtime+" is "+strings.ReplaceAll(m.Status, "_", " "))
		default:
			return "", failure(stageProtocol, "an unknown installation status")
		}
		if m, err = next("opened", "turn", "request"); err != nil {
			return "", err
		}
		if m.Type != "opened" {
			return "", failure(stageStart, m.startCategory())
		}
		if err := send(map[string]any{"type": "prompt", "id": inputID, "text": prompt}); err != nil {
			return "", failure(stageProtocol, "the child does not read")
		}
		conn.Ready()

		got := answer{byID: map[string]string{}}
		for {
			if m, err = next("text", "request", "turn"); err != nil {
				return "", err
			}
			if m.Type != "text" {
				break
			}
			if got.all.Len()+len(m.Text) > maxAnswer {
				return "", failure(stageProtocol, "the answer is too long")
			}
			got.add(m.ID, m.Text)
		}
		switch {
		case m.Type == "request":
			return "", failure(stageTurn, "the native agent asked for an approval or input")
		case m.Outcome == "aborted":
			return "", &external.Ended{Stop: subagent.StopAborted, Diagnostic: "the native agent ended its turn early"}
		case m.Outcome == "failed" || m.Outcome == "rejected":
			return "", failure(stageTurn, category(m.Category))
		case m.Outcome != "completed":
			return "", failure(stageProtocol, "an unknown outcome")
		}
		_ = send(map[string]any{"type": "close"})
		select {
		case r := <-lines:
			if !errors.Is(r.err, io.EOF) || len(r.line) > 0 {
				return "", failure(stageProtocol, "output after the turn")
			}
		case <-time.After(closeWait):
		case <-ctx.Done():
			return "", context.Cause(ctx)
		}
		return got.String(), nil
	}
}
