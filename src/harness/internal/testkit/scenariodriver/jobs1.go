//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// DH-E-JOBS-1 (TestBackgroundJobAcrossHostKill): the serve of `--script jobs1`
// mounts the release's persistent shell and tool.jobs over a loopback model
// (loopbackModel) that asks the shell to run the fixture in the background,
// then, given the job id the result names, reads it with job_output and stops
// it with job_kill. jobs1-call runs that turn (--mode kill) or returns once the
// job is registered (--mode host-kill); the resume's question is answered with
// text. The model is a function of the request, so a second serve on the same
// home answers the resume.
const (
	// Jobs1Script is serve --script's value for DH-E-JOBS-1.
	Jobs1Script = "jobs1"
	// The prompts of jobs1-call's two modes and of the resume.
	Jobs1PromptKill     = "Start the fixture in the background, read its output, then kill the job."
	Jobs1PromptHostKill = "Start the fixture in the background and leave it running."
	Jobs1PromptResume   = "What happened to the background job?"
	// The model's tool-use ids.
	jobs1ShellKill     = "j1-shell-kill"
	jobs1ShellHostKill = "j1-shell-host-kill"
	jobs1Output        = "j1-output"
	jobs1Kill          = "j1-kill"
	// jobs1Wait bounds host-kill mode's wait for job/registered.
	jobs1Wait = 2 * time.Minute
)

// jobs1JobID finds the job id a tool result names: a job_id or jobId field.
var jobs1JobID = regexp.MustCompile(`"?job_?[iI]d"?\s*[:=]\s*"?([A-Za-z0-9._:-]+)`)

// jobs1Serve prepares the serve: the persistent shell's layer (writeTools3Layer)
// and a layer of the loopback model (closed by stop) with tool.jobs inserted.
func jobs1Serve(root, proc, exe string) (layers []string, stop func(), err error) {
	l := home.New(root)
	if err := home.Ensure(l); err != nil {
		return nil, nil, err
	}
	shell, err := writeTools3Layer(root, proc+".jobs1")
	if err != nil {
		return nil, nil, err
	}
	m := &jobs1Model{command: Tools3Command(exe, tools3PidsFile(root, proc))}
	model, stop, err := loopbackModel(l, m)
	if err != nil {
		return nil, nil, err
	}
	text := model + "- insert:\n    - id: j1.jobs\n      name: tool.jobs\n"
	layer := filepath.Join(StateDir(root), proc+".jobs1.yml")
	if err := writeFile(layer, []byte(text)); err != nil {
		stop()
		return nil, nil, err
	}
	return []string{shell, layer}, stop, nil
}

// jobs1Model is the loopback Anthropic Messages endpoint of DH-E-JOBS-1.
type jobs1Model struct {
	command string
	mu      sync.Mutex
	job     string // the job id run A's shell result named
}

func (m *jobs1Model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var last json.RawMessage
	if n := len(req.Messages); n > 0 {
		last = req.Messages[n-1].Content
	}
	w.Header().Set("content-type", "text/event-stream")
	id, name, input, text := m.next(last)
	storage3Reply(w, id, name, input, text)
}

// next is the reply to a request whose last message is last: a tool use (id,
// name, input) or, when id is "", text.
func (m *jobs1Model) next(last json.RawMessage) (id, name string, input map[string]any, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	shell := func(id string) (string, string, map[string]any, string) {
		return id, Tools3Shell(), map[string]any{"command": m.command, "background": true, "timeoutMs": Tools3BudgetMs}, ""
	}
	called, result := storage3ToolResult(last)
	switch called {
	case "":
		prompt := jobs1UserText(last)
		switch {
		case strings.Contains(prompt, Jobs1PromptResume):
			return "", "", nil, "The background job ended when the host stopped."
		case strings.Contains(prompt, Jobs1PromptHostKill):
			return shell(jobs1ShellHostKill)
		default:
			return shell(jobs1ShellKill)
		}
	case jobs1ShellKill:
		s := jobs1JobID.FindStringSubmatch(result)
		if s == nil {
			return "", "", nil, "The command started no background job, so there is none to read or kill."
		}
		m.job = s[1]
		return jobs1Output, "job_output", map[string]any{"job_id": m.job}, ""
	case jobs1Output:
		return jobs1Kill, "job_kill", map[string]any{"job_id": m.job}, ""
	case jobs1ShellHostKill:
		if jobs1JobID.MatchString(result) {
			return "", "", nil, "The job is running."
		}
		return "", "", nil, "The command started no background job."
	default:
		return "", "", nil, "Done."
	}
}

// jobs1UserText is the text of content (a string or a block list).
func jobs1UserText(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &blocks)
	var sb strings.Builder
	for _, b := range blocks {
		sb.WriteString(b.Text)
	}
	return sb.String()
}

// jobs1Call runs c.Mode's turn with c.Pids as the fixture's pids directory:
// "kill" waits for the turn; "host-kill" returns once the session's log holds
// job/registered and refuses driver/no-job when the turn ends without one.
func (s *server) jobs1Call(ctx context.Context, c Call) ([]string, error) {
	if s.script != Jobs1Script {
		return nil, Refusef("driver/no-script", "proc %s was not served with --script %s", s.state.Proc, Jobs1Script)
	}
	switch c.Mode {
	case "kill":
		return s.fixtureTurn(ctx, c.Pids, false, nil, Jobs1PromptKill)
	case "host-kill":
	default:
		return nil, Usagef("jobs1-call --mode is kill or host-kill, not %q", c.Mode)
	}
	pids, err := filepath.Abs(c.Pids)
	if err != nil {
		return nil, err
	}
	if err := writeFile(tools3PidsFile(s.state.Home, s.state.Proc), []byte(pids)); err != nil {
		return nil, err
	}
	ses, err := s.h.Create(ctx, sdk.CreateOptions{Cwd: s.cwd, Model: s.model})
	if err != nil {
		return nil, err
	}
	s.keep(ses)
	lines := []string{"session=" + ses.ID}
	if _, err := ses.Prompt(ctx, sdk.Input{Text: Jobs1PromptHostKill}); err != nil {
		return lines, err
	}
	ctx, cancel := context.WithTimeout(ctx, jobs1Wait)
	defer cancel()
	for {
		evs, err := ses.History(ctx, -1, 0)
		if err != nil {
			return lines, err
		}
		for _, e := range evs {
			switch e.Type {
			case "job/registered":
				return append(lines, "job="+string(e.Data)), nil
			case "turn/end":
				return lines, Refusef("driver/no-job", "session %s's turn ended with no job/registered: the release's shell started no background job (%s)", ses.ID, e.Data)
			}
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return lines, Refusef("driver/no-job", "no job/registered in session %s within %s", ses.ID, jobs1Wait)
		}
	}
}
