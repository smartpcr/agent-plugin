//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/toolcmd"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/program"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	fstools "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
)

// tegOuterT is the suite's *testing.T: temp homes and the dsh build live in it.
var tegOuterT *testing.T

// tegBin is ./cmd/dsh of this checkout built with the testhook tag, which adds
// the shell registry and the real shell tools (no release profile mounts a
// shell yet).
var tegBin string

const (
	tegNote     = "read through the tool endpoint by the script\n"
	tegNoteFile = "a.txt"
	tegRunLimit = 4 * time.Minute
)

// tegGolden is the committed prompt-contract golden of internal/program.
var tegGolden = filepath.Join("..", "..", "..", "internal", "program", "testdata", "program", "contract.golden")

// tegShell is the lane's shell tool and how a script in it is written: pwsh on
// Windows, bash elsewhere.
type tegShell struct {
	name string
	// quote quotes a literal path for the shell.
	quote func(string) string
}

func tegLaneShell() tegShell {
	if runtime.GOOS == "windows" {
		return tegShell{name: "pwsh", quote: func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }}
	}
	return tegShell{name: "bash", quote: func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }}
}

func (sh tegShell) pwsh() bool { return sh.name == "pwsh" }

// tegEvent is one exported session event.
type tegEvent struct {
	Type string
	Data string
}

// tegState is one scenario's state.
type tegState struct {
	sh tegShell

	// The headless run.
	root     string
	runtime  string // the run's private XDG_RUNTIME_DIR
	leak     string // where scripts write what the test captures
	scripts  []string
	exit     int
	runErr   error
	stdout   string
	stderr   string
	session  string
	events   []tegEvent
	exported bool

	// The prompt contract.
	cordisRoot *cordis.Context
	tools      tools.Service
	prompt     *prompt.Service
	section    string
}

// layer mounts program.mode on the standard preset, as optional.yml says a
// layer adds it, with the testhook shell registry and real shell tools over
// sandbox.local, and opens sandbox.policy: the endpoint is under test, not the
// confinement.
func (s *tegState) layer() string {
	q := strconv.Quote
	text := "- insert:\n" +
		"    - id: sandbox.local\n      name: sandbox.local\n      config:\n        canaryDir: " + q(tegOuterT.TempDir()) + "\n" +
		"    - id: shells\n      name: shellexec.testkit-shells\n" +
		"    - id: shellexec.tools\n      name: shellexec.tools\n" +
		"- id: sandbox.policy\n  merge:\n    defaultMode: danger-full-access\n" +
		"- id: preset.standard\n  name: agent.preset\n  merge:\n    children:\n" +
		"      fs.tools: {}\n      shellexec.tools: {}\n      program.mode: {}\n"
	p := filepath.Join(tegOuterT.TempDir(), "program-mode.yml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		panic(err)
	}
	return p
}

// replayDir writes a keyless replay scenario whose one turn runs one shell tool
// call per script, each in a step of its own (so each hosting call has ended
// before the next starts), then ends the turn.
func (s *tegState) replayDir() (string, error) {
	dir := filepath.Join(tegOuterT.TempDir(), "program-replay")
	ws := filepath.Join(dir, replay.WorkspaceDir)
	if err := os.MkdirAll(ws, 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(ws, tegNoteFile), []byte(tegNote), 0o600); err != nil {
		return "", err
	}
	scenario := `{"profile":"headless","input":"call tools from a script","recording":"authored","route":"replay","model":"replay"}`
	if err := os.WriteFile(filepath.Join(dir, replay.ScenarioFile), []byte(scenario), 0o600); err != nil {
		return "", err
	}
	line := func(typ string, data any) (string, error) {
		d, err := json.Marshal(data)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(map[string]any{"type": typ, "pv": 4, "data": string(d)})
		return string(b), err
	}
	text := func(t string) map[string]any {
		return map[string]any{"kind": "text", "text": map[string]any{"text": t}}
	}
	lines := []string{`{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}`}
	for i, script := range s.scripts {
		l, err := line("assistant/message", map[string]any{
			"request_digest": fmt.Sprintf("<digest:%d>", i+1),
			"usage":          map[string]any{"input": 10 + i, "output": 5},
			"message": map[string]any{"id": fmt.Sprintf("<msg:%d>", i+1), "role": "assistant", "blocks": []any{
				text(fmt.Sprintf("Script %d.", i+1)),
				map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": fmt.Sprintf("<call:%d>", i+1), "name": s.sh.name, "args": map[string]any{"command": script}}},
			}},
		})
		if err != nil {
			return "", err
		}
		lines = append(lines, l)
	}
	l, err := line("assistant/message", map[string]any{
		"request_digest": fmt.Sprintf("<digest:%d>", len(s.scripts)+1),
		"usage":          map[string]any{"input": 50, "output": 4},
		"message":        map[string]any{"id": fmt.Sprintf("<msg:%d>", len(s.scripts)+1), "role": "assistant", "blocks": []any{text("Done.")}},
	})
	if err != nil {
		return "", err
	}
	lines = append(lines, l)
	return dir, os.WriteFile(filepath.Join(dir, replay.SessionFile), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func (s *tegState) newHeadless() error {
	s.sh = tegLaneShell()
	s.root = temphome.New(tegOuterT).Root()
	s.leak = tegOuterT.TempDir()
	// A short private runtime directory: the endpoint's Unix socket path must
	// stay under the platform's sun_path bound, which t.TempDir's long test name
	// would exceed.
	d, err := os.MkdirTemp("", "dshteg-")
	if err != nil {
		return err
	}
	tegOuterT.Cleanup(func() { _ = os.RemoveAll(d) })
	s.runtime = d
	return nil
}

func (s *tegState) leakPath(name string) string { return filepath.Join(s.leak, name) }

func (s *tegState) givenCallAndList() error {
	if err := s.newHeadless(); err != nil {
		return err
	}
	if s.sh.pwsh() {
		s.scripts = []string{"dsh tool call read --arg file_path=" + tegNoteFile + " --text\n" +
			"\"read-exit=$LASTEXITCODE\"\n" +
			"dsh tool list\n" +
			"\"list-exit=$LASTEXITCODE\"\n" +
			"exit 0"}
	} else {
		s.scripts = []string{"dsh tool call read --arg file_path=" + tegNoteFile + " --text; echo \"read-exit=$?\"\n" +
			"dsh tool list; echo \"list-exit=$?\""}
	}
	return nil
}

func (s *tegState) givenLeakedToken() error {
	if err := s.newHeadless(); err != nil {
		return err
	}
	q := s.sh.quote
	tok, ep, own := q(s.leakPath("token")), q(s.leakPath("endpoint")), q(s.leakPath("own"))
	env, errf, exit := q(s.leakPath("envelope.json")), q(s.leakPath("stderr.txt")), q(s.leakPath("exit"))
	kind := q(s.leakPath("endpoint-kind"))
	call := "dsh tool call read --arg file_path=" + tegNoteFile + " --envelope"
	// The first script records the endpoint's file kind while its hosting call
	// is live: pwsh (the Windows lane) has no -S test, so it reads the reparse
	// tag, IO_REPARSE_TAG_AF_UNIX (0x80000023) marking an AF_UNIX socket.
	if s.sh.pwsh() {
		s.scripts = []string{
			"Set-Content -NoNewline -LiteralPath " + tok + " -Value $env:" + tools.EnvToken + "\n" +
				"Set-Content -NoNewline -LiteralPath " + ep + " -Value $env:" + tools.EnvEndpoint + "\n" +
				"$tag = fsutil reparsepoint query $env:" + tools.EnvEndpoint + " 2>&1 | Out-String\n" +
				"Set-Content -NoNewline -LiteralPath " + kind + " -Value $(if ($tag -match '0x80000023') { 'socket' } else { 'not-socket: ' + $tag })\n" +
				"exit 0",
			"Set-Content -NoNewline -LiteralPath " + own + " -Value $env:" + tools.EnvToken + "\n" +
				"$env:" + tools.EnvToken + " = Get-Content -Raw -LiteralPath " + tok + "\n" +
				call + " > " + env + " 2> " + errf + "\n" +
				"Set-Content -NoNewline -LiteralPath " + exit + " -Value $LASTEXITCODE\n" +
				"exit 0",
		}
	} else {
		s.scripts = []string{
			"printf %s \"$" + tools.EnvToken + "\" > " + tok + "\n" +
				"printf %s \"$" + tools.EnvEndpoint + "\" > " + ep + "\n" +
				"if [ -S \"$" + tools.EnvEndpoint + "\" ]; then printf socket > " + kind + "; else printf not-socket > " + kind + "; fi",
			"printf %s \"$" + tools.EnvToken + "\" > " + own + "\n" +
				tools.EnvToken + "=\"$(cat " + tok + ")\" " + call + " > " + env + " 2> " + errf + "\n" +
				"printf %s \"$?\" > " + exit,
		}
	}
	return nil
}

func (s *tegState) givenTenCalls() error {
	if err := s.newHeadless(); err != nil {
		return err
	}
	tok := s.sh.quote(s.leakPath("tokens"))
	for range 10 {
		if s.sh.pwsh() {
			s.scripts = append(s.scripts, "Add-Content -LiteralPath "+tok+" -Value $env:"+tools.EnvToken+"\n"+
				"dsh tool call read --arg file_path="+tegNoteFile+" --text\n"+
				"exit $LASTEXITCODE")
		} else {
			s.scripts = append(s.scripts, "printf '%s\\n' \"$"+tools.EnvToken+"\" >> "+tok+"\n"+
				"dsh tool call read --arg file_path="+tegNoteFile+" --text")
		}
	}
	return nil
}

// runTurn runs the real dsh headless over the replay, with this very binary
// first on PATH as `dsh`, no keys, no inherited endpoint or token, and the
// endpoint's socket under the scenario's private runtime directory.
func (s *tegState) runTurn() error {
	dir, err := s.replayDir()
	if err != nil {
		return err
	}
	path := tegOuterT.TempDir()
	self, err := os.ReadFile(tegBin)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(path, "dsh"+filepath.Ext(tegBin)), self, 0o700); err != nil {
		return err
	}
	over := map[string]string{
		"PATH":                    path + string(os.PathListSeparator) + os.Getenv("PATH"),
		"XDG_RUNTIME_DIR":         s.runtime,
		"ANTHROPIC_API_KEY":       "",
		"ANTHROPIC_AUTH_TOKEN":    "",
		"CLAUDE_CODE_OAUTH_TOKEN": "",
		"OPENAI_API_KEY":          "",
		tools.EnvEndpoint:         "",
		tools.EnvToken:            "",
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := over[strings.ToUpper(k)]; ok {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range over {
		env = append(env, k+"="+v)
	}
	ctx, cancel := context.WithTimeout(context.Background(), tegRunLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, tegBin, "--home", s.root, "--layer", s.layer(), "headless", "--json",
		"--replay", dir, "--replay-workspace", filepath.Join(tegOuterT.TempDir(), "ws"))
	cmd.Dir, cmd.Env = tegOuterT.TempDir(), env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	s.runErr = cmd.Run()
	s.stdout, s.stderr = out.String(), errOut.String()
	var exit *exec.ExitError
	switch {
	case s.runErr == nil:
		s.exit = 0
	case errors.As(s.runErr, &exit):
		s.exit = exit.ExitCode()
	default:
		return fmt.Errorf("dsh headless did not run: %v\nstderr:\n%s", s.runErr, s.stderr)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("dsh headless did not end within %s\nstderr:\n%s", tegRunLimit, s.stderr)
	}
	return nil
}

func (s *tegState) runExitsZero() error {
	if s.exit != 0 {
		return fmt.Errorf("dsh headless exited %d (%v)\nstdout:\n%s\nstderr:\n%s", s.exit, s.runErr, s.stdout, s.stderr)
	}
	lines := strings.Split(strings.TrimSpace(s.stdout), "\n")
	var res struct{ Type, Session string }
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || res.Type != "run/result" || res.Session == "" {
		return fmt.Errorf("the last stdout line is not a run/result (%v):\n%s", err, s.stdout)
	}
	s.session = res.Session
	return nil
}

// export reads the run's session log from the closed home.
func (s *tegState) export() error {
	if s.exported {
		return nil
	}
	if s.session == "" {
		return errors.New("no session: the run did not report one")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := sqlite.Open(ctx, home.New(s.root).DB())
	if err != nil {
		return err
	}
	var log bytes.Buffer
	err = st.Export(ctx, &log, s.session, sqlite.ExportOptions{})
	if cerr := st.Close(ctx); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	for _, l := range strings.Split(strings.TrimSpace(log.String()), "\n") {
		var ev tegEvent
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			return fmt.Errorf("export line %q: %w", l, err)
		}
		s.events = append(s.events, ev)
	}
	s.exported = true
	return nil
}

func (s *tegState) endpointCalls() ([]tools.EndpointCall, error) {
	if err := s.export(); err != nil {
		return nil, err
	}
	var calls []tools.EndpointCall
	for _, ev := range s.events {
		if ev.Type != tools.EndpointCallType.Name() {
			continue
		}
		var c tools.EndpointCall
		if err := json.Unmarshal([]byte(ev.Data), &c); err != nil {
			return nil, fmt.Errorf("%s %s: %w", ev.Type, ev.Data, err)
		}
		calls = append(calls, c)
	}
	return calls, nil
}

func (s *tegState) oneEndpointCall(tool, outcome string) error {
	calls, err := s.endpointCalls()
	if err != nil {
		return err
	}
	if len(calls) != 1 || calls[0].Tool != tool || calls[0].Outcome != outcome {
		return fmt.Errorf("endpoint calls logged = %+v, want exactly one for %q with outcome %q", calls, tool, outcome)
	}
	if calls[0].Parent == "" || calls[0].CallID == "" {
		return fmt.Errorf("the endpoint call is not bound to its hosting call: %+v", calls[0])
	}
	return nil
}

// tegStrings collects every string leaf of a JSON document, unescaped; a leaf
// that starts with a JSON object (a shell result: its JSON, then summary lines)
// has that object walked too.
func tegStrings(v any, out *[]string) {
	switch v := v.(type) {
	case string:
		*out = append(*out, v)
		var inner map[string]any
		if strings.HasPrefix(v, "{") && json.NewDecoder(strings.NewReader(v)).Decode(&inner) == nil {
			tegStrings(inner, out)
		}
	case []any:
		for _, e := range v {
			tegStrings(e, out)
		}
	case map[string]any:
		for _, e := range v {
			tegStrings(e, out)
		}
	}
}

// shellResults are the tool/result events of the run, each as its string
// leaves joined.
func (s *tegState) shellResults() ([]string, error) {
	if err := s.export(); err != nil {
		return nil, err
	}
	var out []string
	for _, ev := range s.events {
		if ev.Type != "tool/result" {
			continue
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
			return nil, err
		}
		if d["is_error"] == true {
			return nil, fmt.Errorf("the %s call failed: %s", s.sh.name, ev.Data)
		}
		var leaves []string
		tegStrings(d, &leaves)
		out = append(out, strings.Join(leaves, "\n"))
	}
	if len(out) != len(s.scripts) {
		return nil, fmt.Errorf("%d tool results, want %d", len(out), len(s.scripts))
	}
	return out, nil
}

func (s *tegState) scriptGotNote(file string) error {
	res, err := s.shellResults()
	if err != nil {
		return err
	}
	if file != tegNoteFile || !strings.Contains(res[0], strings.TrimSpace(tegNote)) || !strings.Contains(res[0], "read-exit=0") {
		return fmt.Errorf("the script did not get %s's contents with status 0:\n%s", file, res[0])
	}
	return nil
}

func (s *tegState) listExitedZero(a, b, c string) error {
	res, err := s.shellResults()
	if err != nil {
		return err
	}
	if !strings.Contains(res[0], "list-exit=0") {
		return fmt.Errorf("dsh tool list did not exit 0:\n%s", res[0])
	}
	for _, name := range []string{a, b, c, s.sh.name} {
		if !strings.Contains(res[0], name+"\t") {
			return fmt.Errorf("dsh tool list does not list %q:\n%s", name, res[0])
		}
	}
	return nil
}

func (s *tegState) readLeak(name string) (string, error) {
	b, err := os.ReadFile(s.leakPath(name))
	if err != nil {
		return "", fmt.Errorf("the script did not write %s: %w\nstderr:\n%s", name, err, s.stderr)
	}
	return strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff")), nil
}

func (s *tegState) endpointUnderRuntime() error {
	ep, err := s.readLeak("endpoint")
	if err != nil {
		return err
	}
	if ep == "" || !filepath.IsAbs(ep) {
		return fmt.Errorf("the leaked endpoint %q is not an absolute socket path", ep)
	}
	rel, err := filepath.Rel(s.runtime, ep)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("the leaked endpoint %q is not under the run's runtime directory %s (rel %q, %v)", ep, s.runtime, rel, err)
	}
	kind, err := s.readLeak("endpoint-kind")
	if err != nil {
		return err
	}
	if kind != "socket" {
		return fmt.Errorf("the leaked endpoint %q was not a socket while its hosting call was live: %s", ep, kind)
	}
	return nil
}

func (s *tegState) ownTokenDiffers() error {
	leaked, err := s.readLeak("token")
	if err != nil {
		return err
	}
	own, err := s.readLeak("own")
	if err != nil {
		return err
	}
	if leaked == "" || own == "" || leaked == own {
		return fmt.Errorf("leaked token %d bytes, second call's own %d bytes, equal %v: want two distinct tokens", len(leaked), len(own), leaked == own)
	}
	return nil
}

func (s *tegState) envelopeOutcome(want string) error {
	b, err := s.readLeak("envelope.json")
	if err != nil {
		return err
	}
	var r scriptwire.Reply
	if err := json.Unmarshal([]byte(b), &r); err != nil {
		errOut, _ := s.readLeak("stderr.txt")
		return fmt.Errorf("the second process's envelope %q: %v (stderr %q)", b, err, errOut)
	}
	if string(r.Outcome) != want || string(scriptwire.TokenRejected) != want {
		return fmt.Errorf("the endpoint answered %q (%+v), want %q", r.Outcome, r.Error, want)
	}
	if r.Error == nil || r.Error.Code != string(tools.CodeTokenRejected) {
		return fmt.Errorf("the refusal carries error %+v, want code %q", r.Error, tools.CodeTokenRejected)
	}
	return nil
}

func (s *tegState) documentedExit(want int) error {
	got, err := s.readLeak("exit")
	if err != nil {
		return err
	}
	code, err := strconv.Atoi(got)
	if err != nil {
		return fmt.Errorf("exit status %q: %v", got, err)
	}
	documented := toolcmd.Status(scriptwire.Reply{Outcome: scriptwire.TokenRejected, Error: &scriptwire.Error{Code: string(tools.CodeTokenRejected)}})
	if documented != want || want != output.Unavailable {
		return fmt.Errorf("the documented status for a revoked token is %d (unavailable %d), the scenario says %d", documented, output.Unavailable, want)
	}
	var row string
	for _, st := range toolcmd.Statuses {
		if st.Status == want {
			row = st.Meaning
		}
	}
	if !strings.Contains(row, "revoked") {
		return fmt.Errorf("the exit table's row %d (%q) does not document a revoked token", want, row)
	}
	if code != want {
		errOut, _ := s.readLeak("stderr.txt")
		return fmt.Errorf("the second process exited %d, want %d (stderr %q)", code, want, errOut)
	}
	return nil
}

func (s *tegState) tenOkCalls(outcome string) error {
	calls, err := s.endpointCalls()
	if err != nil {
		return err
	}
	parents := map[string]bool{}
	for _, c := range calls {
		if c.Tool != "read" || c.Outcome != outcome {
			return fmt.Errorf("endpoint call %+v, want read with outcome %q", c, outcome)
		}
		parents[c.Parent] = true
	}
	if len(calls) != 10 || len(parents) != 10 {
		return fmt.Errorf("%d endpoint calls under %d hosting calls, want 10 and 10", len(calls), len(parents))
	}
	return nil
}

func (s *tegState) tokens() (map[string]bool, error) {
	b, err := s.readLeak("tokens")
	if err != nil {
		return nil, err
	}
	toks := map[string]bool{}
	for _, l := range strings.Split(b, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			toks[l] = true
		}
	}
	return toks, nil
}

func (s *tegState) tenTokens() error {
	toks, err := s.tokens()
	if err != nil {
		return err
	}
	if len(toks) != 10 {
		return fmt.Errorf("%d distinct tokens captured, want 10", len(toks))
	}
	for tok := range toks {
		if len(tok) < 16 {
			return fmt.Errorf("a captured token is %d bytes: too short to be a call token", len(tok))
		}
	}
	return nil
}

// noRowHoldsToken reopens the closed home's database and reads every column of
// every row of every table; none may hold a token, and some row must hold the
// note's name (a value the session did log) or the scan proves nothing.
func (s *tegState) noRowHoldsToken() error {
	toks, err := s.tokens()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := sqlite.OpenHome(ctx, home.New(s.root))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(ctx) }()
	rows, seen := 0, false
	var hits []string
	err = st.ReadTx(ctx, func(tx *sql.Tx) error {
		q, err := tx.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
		if err != nil {
			return err
		}
		var tables []string
		for q.Next() {
			var n string
			if err := q.Scan(&n); err != nil {
				_ = q.Close()
				return err
			}
			tables = append(tables, n)
		}
		if err := errors.Join(q.Err(), q.Close()); err != nil {
			return err
		}
		for _, tab := range tables {
			q, err := tx.Query(`SELECT * FROM "` + strings.ReplaceAll(tab, `"`, `""`) + `"`)
			if err != nil {
				return err
			}
			cols, err := q.Columns()
			if err != nil {
				_ = q.Close()
				return err
			}
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			for q.Next() {
				if err := q.Scan(ptrs...); err != nil {
					_ = q.Close()
					return err
				}
				rows++
				for i, v := range vals {
					var str string
					switch v := v.(type) {
					case []byte:
						str = string(v)
					case string:
						str = v
					default:
						continue
					}
					seen = seen || strings.Contains(str, tegNoteFile)
					for tok := range toks {
						if strings.Contains(str, tok) {
							hits = append(hits, tab+"."+cols[i])
						}
					}
				}
			}
			if err := errors.Join(q.Err(), q.Close()); err != nil {
				return fmt.Errorf("table %s: %w", tab, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(hits) > 0 {
		return fmt.Errorf("columns holding a token: %v", hits)
	}
	if rows == 0 || !seen {
		return fmt.Errorf("row scan: %d rows, %q seen %v; the scan read nothing the session wrote", rows, tegNoteFile, seen)
	}
	return nil
}

func (s *tegState) noFileHoldsToken() error {
	toks, err := s.tokens()
	if err != nil {
		return err
	}
	var hits []string
	scanned, db := 0, false
	l := home.New(s.root)
	err = filepath.WalkDir(l.Root(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		scanned++
		db = db || filepath.Clean(p) == filepath.Clean(l.DB())
		for tok := range toks {
			if bytes.Contains(b, []byte(tok)) {
				hits = append(hits, p)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if scanned == 0 || !db {
		return fmt.Errorf("home scan read %d files, database among them %v", scanned, db)
	}
	for tok := range toks {
		if strings.Contains(s.stdout, tok) || strings.Contains(s.stderr, tok) {
			hits = append(hits, "dsh output")
		}
	}
	if len(hits) > 0 {
		return fmt.Errorf("files holding a token: %v", hits)
	}
	return nil
}

// programSwitchOn mounts program.mode over the real registry, prompt and
// endpoint, with the endpoint's bounds pinned to the committed contract golden
// and the golden's tool set built from the shipped declarations
// (tegContractTools): hosting tools bash and pwsh, reachable glob, grep and
// read.
func (s *tegState) programSwitchOn() error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	s.cordisRoot = root
	use := func(c *cordis.Component, cfg any) error {
		f, err := root.Use(c, cfg)
		if err != nil {
			return err
		}
		if err := f.Wait(); err != nil {
			return fmt.Errorf("%s: %w", c.Name(), err)
		}
		return nil
	}
	ep := endpoint.Config{NestedCallsPerMinute: 120, MaxNestedCalls: 200, MaxPending: 16, MaxParallelNested: 4,
		MaxNestedValueBytes: 1 << 20, MaxConnections: 8, RequestTimeout: 5 * time.Minute}
	// A short socket directory: t.TempDir's long test name exceeds sun_path.
	d, err := os.MkdirTemp("", "dshteg-")
	if err != nil {
		return err
	}
	tegOuterT.Cleanup(func() { _ = os.RemoveAll(d) })
	ep.Dir = d
	for _, u := range []struct {
		c   *cordis.Component
		cfg any
	}{{scope.Component, cordis.None{}}, {core.Component, cordis.None{}}, {prompt.Component, prompt.Config{}}, {endpoint.Component, ep}} {
		if err := use(u.c, u.cfg); err != nil {
			return err
		}
	}
	g, err := root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) error {
		var err error
		if s.tools, err = tools.Key.Get(c); err != nil {
			return err
		}
		s.prompt, err = prompt.Key.Get(c)
		return err
	})
	if err != nil {
		return err
	}
	if err := g.Wait(); err != nil {
		return err
	}
	set, err := tegContractTools(root)
	if err != nil {
		return err
	}
	if _, err := s.tools.RegisterSet(root, set); err != nil {
		return err
	}
	return use(program.Component, program.Config{})
}

// tegNoResolver satisfies shellexec.tools' required resolver: declaring the
// shell tools reads no policy, and no call runs here.
type tegNoResolver struct{ sandbox.Resolver }

// tegContractTools is the golden's tool set built from the shipped
// declarations, so drift in them fails the scenario: glob, grep and read are
// fs.tools' own declarations, registered as shipped (a read that stops
// reaching scripts, or that starts hosting them, changes the section), and the
// hosting tools bash and pwsh must be shellexec.tools' declarations hosting
// scripts per call. The one fact pinned rather than read is the shells' reach:
// the golden lists only glob, grep and read as script-callable, while the
// shipped shells keep the default reach (scenario 1 lists the lane's shell in
// `dsh tool list`), so each shell is registered under its shipped name,
// description and hosting with the golden's direct-only reach. fs.tools'
// write, edit and apply_patch are not in the golden's set and are left out.
func tegContractTools(root *cordis.Context) ([]*tools.Declaration, error) {
	fsDecls, err := fstools.Declarations(ops.New(root, nil, nil, ops.Options{}), nil, fstools.Config{})
	if err != nil {
		return nil, err
	}
	shDecls, err := shelltools.Declarations(shelltools.Deps{Shells: shellexec.NewRegistry(), Resolver: tegNoResolver{}}, shelltools.OneShotConfig{})
	if err != nil {
		return nil, err
	}
	shipped := map[string]*tools.Declaration{}
	for _, d := range append(fsDecls, shDecls...) {
		shipped[d.Name()] = d
	}
	var set []*tools.Declaration
	for _, name := range []string{fstools.GlobName, fstools.GrepName, fstools.ReadName} {
		d, ok := shipped[name]
		if !ok {
			return nil, fmt.Errorf("fs.tools no longer declares %q", name)
		}
		set = append(set, d)
	}
	type in struct {
		Command string `json:"command"`
	}
	type out struct{}
	for _, name := range []string{shelltools.BashName, shelltools.PwshName} {
		d, ok := shipped[name]
		if !ok {
			return nil, fmt.Errorf("shellexec.tools no longer declares %q", name)
		}
		if d.HostsScripts() != tools.HostsCall {
			return nil, fmt.Errorf("shellexec.tools' %q hosts scripts %q, not per call (%q)", name, d.HostsScripts(), tools.HostsCall)
		}
		set = append(set, tools.Define(tools.Spec[in, out]{Name: d.Name(), Description: d.Description(),
			HostsScripts: d.HostsScripts(), Reach: tools.ReachDirect,
			Run: func(context.Context, in, tools.Run) (out, error) { return out{}, nil }}))
	}
	return set, nil
}

func (s *tegState) generateSection() error {
	ctx := context.Background()
	v, err := s.tools.Resolve(ctx, tools.Target{})
	if err != nil {
		return err
	}
	defer v.Release()
	a, err := s.prompt.Assemble(ctx, prompt.Input{View: v})
	if err != nil {
		return err
	}
	for _, sec := range a.Sections {
		if sec.Name == program.SectionName {
			s.section = sec.Text
			return nil
		}
	}
	return fmt.Errorf("no %q section in the assembled prompt", program.SectionName)
}

func (s *tegState) sectionEqualsGolden(name string) error {
	if filepath.ToSlash(name) != "testdata/program/contract.golden" {
		return fmt.Errorf("unexpected golden %q", name)
	}
	b, err := os.ReadFile(tegGolden)
	if err != nil {
		return err
	}
	want := strings.ReplaceAll(string(b), "\r\n", "\n")
	if got := s.section + "\n"; got != want {
		return fmt.Errorf("the program section differs from %s:\n%s", tegGolden, golden.Diff(want, got))
	}
	return nil
}

func (s *tegState) sectionLacks(word string) error {
	if s.section == "" || strings.Contains(s.section, word) {
		return fmt.Errorf("the section (%d bytes) contains %q or is empty", len(s.section), word)
	}
	return nil
}

func InitializeScenario_jobs_terminals_and_execution_worlds_tool_endpoint_and_tool_command_line(ctx *godog.ScenarioContext) {
	s := &tegState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.cordisRoot != nil {
			s.cordisRoot.Dispose()
		}
		return c, err
	})

	ctx.Step("^dsh headless on a temp home whose shell tool runs `dsh tool call read --arg file_path=a\\.txt` then `dsh tool list`$", s.givenCallAndList)
	ctx.Step(`^dsh headless on a temp home whose first shell call leaks its call token to a file and whose second shell call runs a second dsh process with that token$`, s.givenLeakedToken)
	ctx.Step(`^dsh headless on a temp home whose shell tool makes ten endpoint calls, one per hosting call, with every token captured in memory$`, s.givenTenCalls)
	ctx.Step(`^the turn runs$`, s.runTurn)
	ctx.Step(`^the dsh run exits 0$`, s.runExitsZero)

	ctx.Step(`^exactly one endpoint call is logged, for tool "([^"]+)" with outcome "([^"]+)"$`, s.oneEndpointCall)
	ctx.Step(`^the script received the contents of "([^"]+)" from the read call with exit status 0$`, s.scriptGotNote)
	ctx.Step("^`dsh tool list` exited 0 listing the preset's tools \"([^\"]+)\", \"([^\"]+)\", \"([^\"]+)\" and the shell tool$", s.listExitedZero)

	ctx.Step(`^the leaked endpoint is a socket under the run's private runtime directory$`, s.endpointUnderRuntime)
	ctx.Step(`^the second hosting call had a token of its own, different from the leaked one$`, s.ownTokenDiffers)
	ctx.Step(`^the endpoint answered the second process with outcome "([^"]+)"$`, s.envelopeOutcome)
	ctx.Step("^the second process exited with the documented `dsh tool` status for a revoked token, (\\d+)$", s.documentedExit)

	ctx.Step(`^ten endpoint calls are logged, each with outcome "([^"]+)"$`, s.tenOkCalls)
	ctx.Step(`^ten distinct tokens were captured$`, s.tenTokens)
	ctx.Step(`^no table row of the closed home's database holds a captured token$`, s.noRowHoldsToken)
	ctx.Step(`^no file of the home, its logs or the run's output holds a captured token$`, s.noFileHoldsToken)

	ctx.Step(`^the "script" preset switch on: program\.mode mounted over the real tool registry, prompt and endpoint with the contract's bounds$`, s.programSwitchOn)
	ctx.Step(`^the prompt section is generated$`, s.generateSection)
	ctx.Step(`^the section equals the committed "([^"]+)"$`, s.sectionEqualsGolden)
	ctx.Step(`^the section does not contain "([^"]+)"$`, s.sectionLacks)
}

func TestE2E_jobs_terminals_and_execution_worlds_tool_endpoint_and_tool_command_line(t *testing.T) {
	tegOuterT = t
	// Build here, on t's own goroutine: launcher.Build fails t directly.
	tegBin = launcher.Build(t, filepath.Join("..", "..", ".."), "./cmd/dsh", "testhook")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_jobs_terminals_and_execution_worlds_tool_endpoint_and_tool_command_line,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"jobs_terminals_and_execution_worlds_tool_endpoint_and_tool_command_line.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("tool endpoint and tool command line scenarios failed")
	}
}
