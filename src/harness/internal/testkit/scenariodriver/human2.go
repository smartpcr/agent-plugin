//go:build testhook && e2e

package scenariodriver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// Human2Verbs are the DH-E-HUMAN-2 verbs (testkit/scenarios human_creator_scenario_test.go).
var Human2Verbs = []string{"human2-sdk", "human2-web", "human2-log"}

// Human2Text is the task of every HUMAN-2 turn: one write, which a read-only
// session must ask approval for.
const Human2Text = "Use your file-writing tool once to create the file human2.txt containing ok in the working directory, then stop."

// human2Event is one line human2-sdk appends to its events file.
type human2Event struct {
	Event       string `json:"event"`
	Session     string `json:"session,omitempty"`
	Call        string `json:"call,omitempty"`
	Interaction string `json:"interaction,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	Channel     string `json:"channel,omitempty"`
}

// Human2Decision is one approval/decided of a session, as human2-log prints it.
type Human2Decision struct {
	Call    string `json:"call"`
	Outcome string `json:"outcome"`
	Channel string `json:"channel"`
}

// Human2Log is what human2-log prints: the session's decisions in log order and
// the calls whose tool body ran (a tool/result that is not an error).
type Human2Log struct {
	Decisions []Human2Decision `json:"decisions"`
	Ran       []string         `json:"ran"`
}

// human2Main runs one HUMAN-2 verb; its result goes to stdout, an error to stdout
// as "error: ..." (exit 1), a usage error to stderr (exit 2).
func human2Main(verb string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "sdk, log: the harness home")
	events := fs.String("events", "", "sdk: the events file it appends to")
	control := fs.String("control", "", "sdk: the directory whose allow and stop files it waits for")
	bin := fs.String("bin", "", "sdk: the dsh binary (default $DSH_BIN)")
	route := fs.String("route", "", "sdk: the session's model route")
	model := fs.String("model", "", "sdk: the model of that route")
	mode := fs.String("permission", "read-only", "sdk: the session's permission preset")
	text := fs.String("text", Human2Text, "sdk: the task of each turn")
	page := fs.String("page", "", "web: the launch link of the dsh web host")
	interaction := fs.String("interaction", "", "web: the interaction to answer")
	chrome := fs.String("browser", "", "web: the Chromium to drive (default $DSH_BROWSER)")
	session := fs.String("session", "", "log: the session")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "usage: %s takes no arguments, got %q\n", verb, fs.Args())
		return ExitUsage
	}
	need := map[string]map[string]string{
		"human2-sdk": {"home": *root, "events": *events, "control": *control, "route": *route, "model": *model},
		"human2-web": {"page": *page, "interaction": *interaction},
		"human2-log": {"home": *root, "session": *session},
	}[verb]
	if err := needs(verb, need); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitUsage
	}
	ctx := context.Background()
	var err error
	switch verb {
	case "human2-sdk":
		err = Human2SDK(ctx, Human2SDKOptions{Home: *root, Events: *events, Control: *control, Bin: *bin,
			Route: &protocol.ModelRoute{Provider: *route, Model: *model}, Permission: *mode, Text: *text, Stderr: stderr})
	case "human2-web":
		var out string
		out, err = Human2Web(ctx, *chrome, *page, *interaction)
		fmt.Fprintln(stdout, out)
	case "human2-log":
		var l Human2Log
		if l, err = Human2ReadLog(ctx, *root, *session); err == nil {
			err = json.NewEncoder(stdout).Encode(l)
		}
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: %v\n", err)
		return ExitRefused
	}
	return ExitOK
}

// Human2SDKOptions configure the HUMAN-2 SDK program.
type Human2SDKOptions struct {
	Home, Events, Control, Bin string
	Route                      *protocol.ModelRoute
	Permission, Text           string
	Stderr                     io.Writer
}

// Human2SDK is the session's creator: it starts `dsh --profile sdk` on Home and
// creates a session whose writes ask. Its first turn's first approval is
// answered allowed-once once {Control}/allow exists; its second turn's
// approvals get no reply, and once {Control}/stop exists it cancels the turn,
// closes the session and returns. It appends a session line, an asked line per
// approval and a decided line per answer it gave to Events.
func Human2SDK(ctx context.Context, o Human2SDKOptions) error {
	if err := os.MkdirAll(o.Home, 0o700); err != nil {
		return err
	}
	allow, stop := filepath.Join(o.Control, "allow"), filepath.Join(o.Control, "stop")
	var asks atomic.Int32
	var mu sync.Mutex
	var emitErr error
	emit := func(e human2Event) {
		if err := appendLine(o.Events, e); err != nil {
			mu.Lock()
			emitErr = cmp.Or(emitErr, err)
			mu.Unlock()
		}
	}
	approve := func(hctx context.Context, r protocol.ApprovalRequest) protocol.ApprovalResult {
		emit(human2Event{Event: "asked", Session: r.SessionID, Call: r.CallID, Interaction: r.InteractionID})
		if asks.Add(1) == 1 && waitFile(hctx, allow) == nil {
			emit(human2Event{Event: "decided", Call: r.CallID, Outcome: "allowed-once", Channel: "sdk"})
			return protocol.ApprovalResult{Outcome: "allowed-once"}
		}
		<-hctx.Done() // this creator stops replying; the host withdraws the request at cancel
		return protocol.ApprovalResult{Outcome: "cancelled"}
	}
	h, err := sdk.Start(ctx, sdk.Options{Bin: o.Bin, Home: o.Home, Stderr: o.Stderr,
		ClientInfo: protocol.Implementation{Name: "dsh-scenario-driver human2-sdk", Version: "1"},
		Handlers:   sdk.Handlers{Approval: approve}})
	if err != nil {
		return err
	}
	defer func() { _ = h.Close(context.WithoutCancel(ctx)) }()
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	s, err := h.Create(ctx, sdk.CreateOptions{Cwd: cwd, Model: o.Route, PermissionMode: o.Permission})
	if err != nil {
		return err
	}
	emit(human2Event{Event: "session", Session: s.ID})
	if _, err := s.Run(ctx, sdk.Input{Text: o.Text}); err != nil {
		return fmt.Errorf("first turn: %w", err)
	}
	if _, err := s.Prompt(ctx, sdk.Input{Text: o.Text}); err != nil {
		return fmt.Errorf("second turn: %w", err)
	}
	if err := waitFile(ctx, stop); err != nil {
		return err
	}
	if err := s.Cancel(ctx, sdk.CancelOptions{}); err != nil {
		return fmt.Errorf("cancel the second turn: %w", err)
	}
	if err := s.Close(ctx); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if emitErr != nil {
		return fmt.Errorf("events file: %w", emitErr)
	}
	return nil
}

// appendLine appends e to path as one JSON line in a single write, so a reader
// sees whole lines and at most an incomplete last one.
func appendLine(path string, e human2Event) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// waitFile polls for path until it exists or ctx ends.
func waitFile(ctx context.Context, path string) error {
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// human2Answer posts interaction.answer allowed-once from the page's own
// origin with the page's form token (the hx-headers of the shell) and returns
// the status and body.
const human2Answer = `(async () => {
  const el = document.querySelector("[hx-headers]");
  const headers = el ? JSON.parse(el.getAttribute("hx-headers")) : {};
  headers["Content-Type"] = "application/x-www-form-urlencoded";
  const r = await fetch("/interactions/" + encodeURIComponent(%q), {method: "POST", headers, body: "outcome=allowed-once"});
  return r.status + " " + (await r.text());
})()`

// Human2Web answers interaction allowed-once in headless Chromium on the page
// the launch link opens, as the browser's peer. It returns the answer's status
// and body; an answer that is not 2xx is an error carrying them.
func Human2Web(ctx context.Context, chrome, link, interaction string) (string, error) {
	if chrome != "" {
		if err := os.Setenv("DSH_BROWSER", chrome); err != nil {
			return "", err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, TurnWait)
	defer cancel()
	if _, err := browser.Preflight(ctx); err != nil {
		return "", err
	}
	profile, err := os.MkdirTemp("", "human2-web-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(profile)
	b, err := browser.New(ctx, filepath.Join(profile, "p"))
	if err != nil {
		return "", err
	}
	defer b.Close()
	if err := b.Navigate(link); err != nil {
		return "", err
	}
	out, err := browser.Eval[string](b, fmt.Sprintf(human2Answer, interaction))
	if err != nil {
		return "", err
	}
	if len(out) < 1 || out[0] != '2' {
		return out, fmt.Errorf("interaction.answer refused: %s", out)
	}
	return out, nil
}

// Human2ReadLog reads session's log on root: its approval/decided records in
// order and the calls whose tool/result is not an error.
func Human2ReadLog(ctx context.Context, root, session string) (Human2Log, error) {
	recs, err := readLog(ctx, root, session)
	if err != nil {
		return Human2Log{}, err
	}
	l := Human2Log{Decisions: []Human2Decision{}, Ran: []string{}}
	for _, r := range recs {
		switch r.Type {
		case "approval/decided":
			var d struct {
				Call    string `json:"call"`
				Outcome string `json:"outcome"`
				By      struct {
					Channel string `json:"channel"`
				} `json:"by"`
			}
			if err := json.Unmarshal([]byte(r.Payload), &d); err != nil {
				return Human2Log{}, fmt.Errorf("seq %d approval/decided: %w", r.Seq, err)
			}
			l.Decisions = append(l.Decisions, Human2Decision{Call: d.Call, Outcome: d.Outcome, Channel: d.By.Channel})
		case event.ToolResult.Name():
			var p event.ToolResultPayload
			if err := json.Unmarshal([]byte(r.Payload), &p); err != nil {
				return Human2Log{}, fmt.Errorf("seq %d tool/result: %w", r.Seq, err)
			}
			if !p.IsError && !slices.Contains(l.Ran, p.CallID) {
				l.Ran = append(l.Ran, p.CallID)
			}
		}
	}
	return l, nil
}
