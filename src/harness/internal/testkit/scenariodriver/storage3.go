//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// DH-E-STORAGE-3 (TestFiveMegabyteOutputBoundedAndRecoverable): the release
// llm.deepseek route (the Anthropic dialect) pointed at a model endpoint the
// serve runs on loopback, with the spill store and its policy, the persistent
// shell and fs.tools under workspace-write. The endpoint answers from what each
// request carries: no tool result yet asks the shell to print the workspace
// file; a shell result that cites a saved file asks grep for the marker in it;
// a grep result is answered with the marker line it holds; a shell result that
// cites nothing is answered with "the full output was not saved". The gate
// accepts this scripted endpoint; a live-model run is still required before
// release (operator answer).
const (
	Storage3Script = "storage3"
	// Storage3Marker is the text on line Storage3MarkerLine.
	Storage3Marker     = "S73-STORAGE3-MARKER"
	Storage3MarkerLine = 40000
	storage3Lines      = 80000
	// Storage3Budget is the spill policy's default budget in bytes
	// (policy.DefaultMaxInlineTokens priced at meter.CharsPerToken).
	Storage3Budget = 50000
	storage3File   = "s3-lines.txt"
	storage3KeyRef = "secret://dshtest/s73-storage3-key"
	// Storage3Route and Storage3Model are llm.deepseek's route and model.
	Storage3Route = "deepseek-official"
	Storage3Model = "deepseek-chat"
	storage3Shell = "s3-shell"
	storage3Grep  = "s3-grep"
)

// Storage3Output is the 5 MB the workspace file holds and storage3-full prints:
// numbered lines of 70 bytes, the marker on line Storage3MarkerLine.
func Storage3Output() []byte {
	var b bytes.Buffer
	b.Grow(storage3Lines * 70)
	pad := strings.Repeat("x", 48)
	for i := 1; i <= storage3Lines; i++ {
		tail := pad
		if i == Storage3MarkerLine {
			tail = Storage3Marker + pad[len(Storage3Marker):]
		}
		fmt.Fprintf(&b, "line %08d %s........\n", i, tail)
	}
	return b.Bytes()
}

// Storage3Workspace is the sessions' directory, beside the home and the
// driver's state, so the sandbox shows it the workspace file.
func Storage3Workspace(root string) string { return filepath.Clean(root) + ".s3work" }

// storage3Command prints the workspace file through the session's shell.
func storage3Command() string {
	if runtime.GOOS == "windows" {
		return "[Console]::Out.Write([IO.File]::ReadAllText((Join-Path $PWD '" + storage3File + "')))"
	}
	return "cat ./" + storage3File
}

// storage3Serve prepares the serve: the workspace file, the route's key in the
// home's secret store, the loopback model endpoint (closed by stop) and the
// layer. It returns the layer's path.
func storage3Serve(root, proc, workspace, bin string) (layer string, stop func(), err error) {
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(filepath.Join(workspace, storage3File), Storage3Output(), 0o600); err != nil {
		return "", nil, err
	}
	l := home.New(root)
	if err := home.Ensure(l); err != nil {
		return "", nil, err
	}
	if runtime.GOOS == "windows" {
		// The restricted-token backend writes only to roots their owner granted
		// beforehand; this is that owner's consent, as an operator gives it.
		res, err := driverRun(context.Background(), subprocess.Spec{
			Launch: driverLaunch("dsh sandbox prepare of a scenario workspace"),
			Argv:   []string{bin, "--home", root, "sandbox", "prepare", "--yes", workspace},
		})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit status %d", res.ExitCode)
		}
		if err != nil {
			return "", nil, fmt.Errorf("dsh sandbox prepare %s: %w\n%s", workspace, err, combined(res))
		}
	}
	model, stop, err := loopbackModel(l, storage3Model{spill: l.Spill()})
	if err != nil {
		return "", nil, err
	}
	shell, err := lookPath(Tools3Shell())
	if err != nil {
		stop()
		return "", nil, err
	}
	text := model + "- insert:\n" +
		"    - id: terminal.service\n      name: terminal.service\n" +
		"    - id: storage.spill\n      name: storage.spill\n" +
		"    - id: storage.spill.policy\n      name: storage.spill.policy\n" +
		"    - id: s3.shell\n      name: shellexec.tools-persistent\n      config:\n        backend: " + Tools3Shell() + "\n        path: " + strconv.Quote(shell) + "\n" +
		"    - id: s3.fs\n      name: fs.tools\n" +
		"- id: sandbox.policy\n  merge:\n    defaultMode: workspace-write\n" +
		// The restricted-token backend keeps its grant journal in the home
		// database, which it finds only when it loads after storage.db.
		"- id: sandbox.local\n  inject: [storage.db]\n"
	layer = filepath.Join(StateDir(root), proc+".storage3.yml")
	if err := writeFile(layer, []byte(text)); err != nil {
		stop()
		return "", nil, err
	}
	return layer, stop, nil
}

// loopbackModel serves h as the Anthropic Messages endpoint of route
// Storage3Route on loopback, with the route's key (a fresh dshtest- token) set
// in home l's secret store. It returns the layer steps mounting the route over
// it and allowing model requests to it, and stop, which closes it.
func loopbackModel(l home.Layout, h http.Handler) (steps string, stop func(), err error) {
	ref, err := secret.Parse(storage3KeyRef)
	if err != nil {
		return "", nil, err
	}
	if _, err := secret.NewStore(file.New(l.Secrets(), file.Options{})).Set(context.Background(), ref, secret.NewValue("dshtest-"+newToken()), ""); err != nil {
		return "", nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	hs := &http.Server{Handler: h}
	go func() { _ = hs.Serve(ln) }()
	base := strconv.Quote("http://" + ln.Addr().String())
	steps = "- insert:\n" +
		"    - id: deepseek\n      name: llm.deepseek\n      config:\n        baseURL: " + base + "\n        key: " + storage3KeyRef + "\n" +
		"    - id: human.secrets\n      name: human.secrets\n" +
		"    - id: storage.db\n      name: storage.db\n" +
		"- id: sharing\n  merge:\n    kinds:\n      model-request:\n        enabled: true\n        endpoint: " + base + "\n"
	return steps, func() { _ = hs.Close() }, nil
}

// storage3Model is the loopback Anthropic Messages endpoint.
type storage3Model struct{ spill string }

var (
	storage3Notice = regexp.MustCompile(`Full result saved to (.+?), kept until`)
	storage3Stream = regexp.MustCompile(`"spill":\{"id":"([^"]+)"`)
)

func (m storage3Model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	id, result := storage3ToolResult(last)
	w.Header().Set("content-type", "text/event-stream")
	switch id {
	case "":
		storage3Reply(w, storage3Shell, Tools3Shell(), map[string]any{"command": storage3Command()}, "")
	case storage3Shell:
		if path := m.saved(result); path != "" {
			storage3Reply(w, storage3Grep, "grep", map[string]any{"pattern": Storage3Marker, "path": path}, "")
			return
		}
		storage3Reply(w, "", "", nil, "The full output was not saved, so the marker line cannot be read back.")
	default:
		answer := "The saved output holds no marker line."
		for _, line := range strings.Split(result, "\n") {
			if strings.Contains(line, Storage3Marker) {
				answer = "The marker line is: " + strings.TrimSpace(line)
				break
			}
		}
		storage3Reply(w, "", "", nil, answer)
	}
}

// saved is the host path of the file a shell result cites, or "".
func (m storage3Model) saved(result string) string {
	if s := storage3Notice.FindStringSubmatch(result); s != nil {
		return s[1]
	}
	if s := storage3Stream.FindStringSubmatch(result); s != nil {
		return filepath.Join(m.spill, filepath.FromSlash(s[1]))
	}
	return ""
}

// storage3ToolResult is the tool_use_id and text of the first tool_result block
// of content (a string or a block list), "" when it holds none.
func storage3ToolResult(content json.RawMessage) (id, text string) {
	var blocks []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return "", ""
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		var s string
		if json.Unmarshal(b.Content, &s) == nil {
			return b.ToolUseID, s
		}
		var parts []struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(b.Content, &parts)
		var sb strings.Builder
		for _, p := range parts {
			sb.WriteString(p.Text)
		}
		return b.ToolUseID, sb.String()
	}
	return "", ""
}

// storage3Reply streams one tool_use (when id is set) or one text block.
func storage3Reply(w io.Writer, id, name string, input map[string]any, text string) {
	ev := func(typ string, data map[string]any) {
		data["type"] = typ
		raw, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, raw)
	}
	ev("message_start", map[string]any{"message": map[string]any{"id": "msg_s3", "type": "message", "role": "assistant",
		"content": []any{}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
	stopReason := "end_turn"
	if id != "" {
		args, _ := json.Marshal(input)
		ev("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}})
		ev("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(args)}})
		stopReason = "tool_use"
	} else {
		ev("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		ev("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	}
	ev("content_block_stop", map[string]any{"index": 0})
	ev("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stopReason}, "usage": map[string]int{"output_tokens": 1}})
	ev("message_stop", map[string]any{})
}

// storage3FullMain is storage3-full: it prints Storage3Output.
func storage3FullMain(stdout io.Writer) int {
	if _, err := stdout.Write(Storage3Output()); err != nil {
		return ExitRefused
	}
	return ExitOK
}

// storage3LockMain is storage3-lock --dir D [--unlock]: it makes D read-only to
// its owner (0500 on POSIX; on Windows a deny of adding files and directories
// for the current user), or restores it.
func storage3LockMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("storage3-lock", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "", "the directory")
	unlock := fs.Bool("unlock", false, "restore the directory")
	if err := fs.Parse(args); err != nil || *dir == "" {
		fmt.Fprintln(stderr, "usage: storage3-lock --dir D [--unlock]")
		return ExitUsage
	}
	var err error
	if runtime.GOOS != "windows" {
		mode := os.FileMode(0o500)
		if *unlock {
			mode = 0o700
		}
		err = os.Chmod(*dir, mode)
	} else {
		var u *user.User
		if u, err = user.Current(); err == nil {
			argv := []string{*dir, "/deny", "*" + u.Uid + ":(OI)(CI)(WD,AD)"}
			if *unlock {
				argv = []string{*dir, "/remove:d", "*" + u.Uid}
			}
			var icacls string
			if icacls, err = lookPath("icacls"); err == nil {
				var res subprocess.Result
				res, err = driverRun(context.Background(), subprocess.Spec{
					Launch: driverLaunch("icacls on a scenario directory"),
					Argv:   append([]string{icacls}, argv...),
				})
				if err == nil && res.ExitCode != 0 {
					err = fmt.Errorf("exit status %d", res.ExitCode)
				}
				if err != nil {
					err = fmt.Errorf("icacls %s: %w\n%s", strings.Join(argv, " "), err, combined(res))
				}
			}
		}
	}
	if err != nil {
		fmt.Fprintf(stdout, "error: %v\n", err)
		return ExitRefused
	}
	fmt.Fprintf(stdout, "locked=%v\n", !*unlock)
	return ExitOK
}
