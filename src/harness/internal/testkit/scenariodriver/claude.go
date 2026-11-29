//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// The recording proxy's settings, which serve --insert puts in the claude-code
// item's env. They are not DSH_* names and match no deny pattern, so the
// route passes them to its client.
const (
	ClaudeProgramEnv = "SCENARIODRIVER_CLAUDE_PROGRAM" // the real claude the proxy forwards to
	ClaudeRecordEnv  = "SCENARIODRIVER_CLAUDE_RECORD"  // the directory it records each request in
)

// ClaudeRequest is one request the claude-code route sent its client, as the
// recording proxy received it before forwarding: the argument list, the
// standard input (the rendered conversation) and the attempt files the
// arguments name. SessionID is the client session id of --session-id, which
// the host also records in the attempt's assistant record (ClientInvocation).
type ClaudeRequest struct {
	SessionID string            `json:"session_id"`
	Args      []string          `json:"args"`
	Stdin     string            `json:"stdin"`
	Files     map[string]string `json:"files,omitempty"`
}

// claudeRequestsDir is where the recording proxy of proc's serve writes its
// requests, one NNNNNN.json file each, numbered in the order received.
func claudeRequestsDir(root, proc string) string {
	return filepath.Join(StateDir(root), proc+".claude", "requests")
}

// isClaudeProxy says whether Main was started as the claude-code route's
// client: the route passes the proxy's settings and only flags, never a verb.
func isClaudeProxy(args []string) bool {
	return os.Getenv(ClaudeProgramEnv) != "" && len(args) > 0 && strings.HasPrefix(args[0], "-")
}

// claudeProxy records the request (not the --version probe) and runs the real
// claude with the same arguments and input, its output and exit status passed
// through.
func claudeProxy(args []string, stdin io.Reader, stderr io.Writer) int {
	in, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintln(stderr, "scenario-driver claude proxy: read stdin:", err)
		return ExitRefused
	}
	if !slices.Equal(args, []string{"--version"}) {
		if err := recordClaude(os.Getenv(ClaudeRecordEnv), args, in); err != nil {
			fmt.Fprintln(stderr, "scenario-driver claude proxy: record:", err)
			return ExitRefused
		}
	}
	var host []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, ClaudeProgramEnv+"=") && !strings.HasPrefix(kv, ClaudeRecordEnv+"=") {
			host = append(host, kv)
		}
	}
	env := subprocess.BuildEnv(host, subprocess.EnvOptions{})
	prog, err := subprocess.LookupProgram(os.Getenv(ClaudeProgramEnv), env)
	if err != nil {
		fmt.Fprintln(stderr, "scenario-driver claude proxy:", err)
		return ExitRefused
	}
	spec := subprocess.Spec{
		Argv: append([]string{prog.Path}, args...), Env: env,
		Stdin: subprocess.StdinData(in), Stdout: subprocess.Inherit, Stderr: subprocess.Inherit,
		Launch: sandbox.Trusted("scenario driver: the claude the claude-code route under test would have started"),
	}
	if prog.Batch {
		spec.Batch = subprocess.AllowChecked
	}
	// The route stops its tree with a signal on POSIX; the forwarded client is
	// stopped with it.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p, err := subprocess.Start(ctx, spec)
	if err != nil {
		fmt.Fprintln(stderr, "scenario-driver claude proxy:", err)
		return ExitRefused
	}
	_ = p.Wait()
	return p.ExitCode()
}

// recordClaude writes one ClaudeRequest under dir as the next NNNNNN.json. The
// document is complete before its name exists (written aside, then linked), so
// a reader never sees a partial request, and a name taken by a concurrent
// proxy moves this one to the next number.
func recordClaude(dir string, args []string, in []byte) error {
	if dir == "" {
		return errors.New(ClaudeRecordEnv + " is not set")
	}
	req := ClaudeRequest{Args: args, Stdin: string(in)}
	if i := slices.Index(args, "--session-id"); i >= 0 && i+1 < len(args) {
		req.SessionID = args[i+1]
	}
	if i := slices.Index(args, "--system-prompt-file"); i >= 0 && i+1 < len(args) {
		attempt := filepath.Dir(args[i+1])
		for _, name := range []string{claudecode.SystemFile, claudecode.ToolsFile} {
			if data, err := os.ReadFile(filepath.Join(attempt, name)); err == nil {
				if req.Files == nil {
					req.Files = map[string]string{}
				}
				req.Files[name] = string(data)
			}
		}
	}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".tmp-%d", os.Getpid()))
	if err := writeFile(tmp, data); err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for n := len(entries); ; n++ {
		err := os.Link(tmp, filepath.Join(dir, fmt.Sprintf("%06d.json", n)))
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
}

// clientSessions are the client session ids of the attempts session id's log
// records: each assistant/message or assistant/attempt of a signed-in client
// route names the --session-id it started its client with.
func clientSessions(ctx context.Context, root, id string) (map[string]bool, error) {
	recs, err := readLog(ctx, root, id)
	if err != nil {
		return nil, err
	}
	sids := map[string]bool{}
	for _, r := range recs {
		var p struct {
			Client *event.ClientInvocation `json:"client"`
		}
		if (r.Type == "assistant/message" || r.Type == "assistant/attempt") && json.Unmarshal([]byte(r.Payload), &p) == nil && p.Client != nil && p.Client.SessionID != "" {
			sids[p.Client.SessionID] = true
		}
	}
	return sids, nil
}

// claudeSessionOf is the client session id of a recorded ClaudeRequest line.
func claudeSessionOf(line string) string {
	var r ClaudeRequest
	_ = json.Unmarshal([]byte(line), &r)
	return r.SessionID
}

// writeClaudeLayer writes {home}.driver/{proc}.claude.yml, inserting
// llm.testkit-claude-code with this driver as its client: the recording proxy,
// which forwards each request to the claude on PATH.
func writeClaudeLayer(root, proc string, env subprocess.Env) (string, error) {
	// A batch shim (npm's claude.cmd) is found too: the proxy runs it checked.
	prog, err := subprocess.LookupProgram("claude", env)
	claude := prog.Path
	if err != nil {
		return "", Refusef("driver/no-claude", "--insert "+ClaudeCodeItem+" needs claude on PATH: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	record := claudeRequestsDir(root, proc)
	// Each level is created private: on Windows MkdirAll would leave an
	// inherited DACL that EnsurePrivateDir then refuses for the state file.
	for _, d := range []string{StateDir(root), filepath.Dir(record), record} {
		if err := home.EnsurePrivateDir(d); err != nil {
			return "", err
		}
	}
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	text := "- insert:\n    - id: claude\n      name: " + ClaudeCodeItem + "\n      config:\n" +
		"        program: " + quote(self) + "\n" +
		"        env: [" + quote(ClaudeProgramEnv+"="+claude) + ", " + quote(ClaudeRecordEnv+"="+record) + "]\n"
	path := filepath.Join(StateDir(root), proc+".claude.yml")
	if err := writeFile(path, []byte(text)); err != nil {
		return "", err
	}
	return path, nil
}
