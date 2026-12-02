//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/inputs"
)

// twOuterT is the suite's *testing.T: the scratch trees and dsh builds live in it.
var twOuterT *testing.T

const twRunLimit = 4 * time.Minute

// twRepoRoot is the repository root, seen from tools/harness-gate/test/e2e/harness-DSH-M4.
func twRepoRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, "src", "harness", "cmd", "dsh")); err != nil {
		return "", fmt.Errorf("%s is not the repository root: %w", root, err)
	}
	return root, nil
}

// twBuilds are the release dsh builds of ./cmd/dsh, one per GOOS, made once per run.
var twBuilds = struct {
	sync.Mutex
	bin map[string]string
}{bin: map[string]string{}}

func twBuildDsh(goos, tags string) (string, error) {
	twBuilds.Lock()
	defer twBuilds.Unlock()
	key := goos + "/" + tags
	if b, ok := twBuilds.bin[key]; ok {
		return b, nil
	}
	root, err := twRepoRoot()
	if err != nil {
		return "", err
	}
	name := "dsh"
	if goos == "windows" {
		name += ".exe"
	}
	out := filepath.Join(twOuterT.TempDir(), goos+tags, name)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-tags="+tags, "-o", out, "./cmd/dsh")
	cmd.Dir = filepath.Join(root, "src", "harness")
	cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
	if goos != runtime.GOOS {
		cmd.Env = append(cmd.Env, "GOARCH=amd64")
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build ./cmd/dsh for %s: %v\n%s", goos, err, b)
	}
	twBuilds.bin[key] = out
	return out, nil
}

// --- lanes ----------------------------------------------------------------------

// twLane is one gate lane as this host reaches it: Windows natively, Linux
// natively or through WSL.
type twLane interface {
	lane() guarded.Lane
	mkdir() (string, error)
	join(elem ...string) string
	write(p string, data []byte) error
	run(dir string, env []string, argv ...string) (stdout, stderr string, err error)
	// list is a hash listing of the files under root, slash-separated and
	// relative to it; a top-level entry named skip and everything below it is
	// left out; a missing root lists nothing.
	list(root, skip string) (map[string]string, error)
	// runUntil starts argv and kills it with no grace (SIGKILL, TerminateProcess)
	// once marker shows in its combined output, or, with a probe, in the probe
	// command's output; it returns argv's output.
	runUntil(dir string, env, probe []string, marker string, argv ...string) (string, error)
	dsh() string
}

// twBuf is a bytes.Buffer safe to read while a process writes it.
type twBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *twBuf) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *twBuf) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// twKeyless clears every credential a dsh run could reach a live route with.
var twKeyless = []string{"ANTHROPIC_API_KEY=", "ANTHROPIC_AUTH_TOKEN=", "CLAUDE_CODE_OAUTH_TOKEN=", "OPENAI_API_KEY=", "DEEPSEEK_API_KEY="}

type twNative struct {
	l   guarded.Lane
	bin string
}

func (n *twNative) lane() guarded.Lane         { return n.l }
func (n *twNative) dsh() string                { return n.bin }
func (n *twNative) join(elem ...string) string { return filepath.Join(elem...) }

// mkdir is a short directory under the system temp: a home's control socket
// path must fit AF_UNIX's limit, which a test's TempDir can exceed.
func (n *twNative) mkdir() (string, error) {
	d, err := os.MkdirTemp("", "tw-")
	if err == nil {
		twOuterT.Cleanup(func() { _ = os.RemoveAll(d) })
	}
	return d, err
}

func (n *twNative) write(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644)
}

func (n *twNative) run(dir string, env []string, argv ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), twRunLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), twKeyless...), env...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	return out.String(), errOut.String(), err
}

func (n *twNative) runUntil(dir string, env, probe []string, marker string, argv ...string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), twKeyless...), env...)
	var out twBuf
	cmd.Stdout, cmd.Stderr = &out, &out
	var lines *bufio.Scanner
	var pr *io.PipeReader
	var pw *io.PipeWriter
	if probe == nil {
		// Read argv's output as it comes, so the kill follows the marker's line at once.
		pr, pw = io.Pipe()
		mw := io.MultiWriter(&out, pw)
		cmd.Stdout, cmd.Stderr = mw, mw
		lines = bufio.NewScanner(pr)
		lines.Buffer(make([]byte, 1<<20), 1<<24)
	}
	// A grandchild of dsh can inherit the output pipe and hold it open after the kill;
	// WaitDelay makes Wait close the pipe and return instead of waiting for its EOF.
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		return "", err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		if pw != nil {
			_ = pw.Close()
		}
		close(exited)
	}()
	seen := false
	if lines != nil {
		found := make(chan bool, 1)
		go func() {
			for lines.Scan() {
				if strings.Contains(lines.Text(), marker) {
					found <- true
					_, _ = io.Copy(io.Discard, pr)
					return
				}
			}
			found <- false
		}()
		select {
		case seen = <-found:
		case <-time.After(2 * time.Minute):
		}
	}
	for deadline := time.Now().Add(2 * time.Minute); lines == nil && !seen && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		so, se, _ := n.run(dir, env, probe...)
		seen = strings.Contains(so+se, marker)
	}
	_ = cmd.Process.Kill()
	<-exited
	if !seen {
		return out.String(), fmt.Errorf("%q never showed in two minutes", marker)
	}
	return out.String(), nil
}

func (n *twNative) list(root, skip string) (map[string]string, error) {
	out := map[string]string{}
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if skip != "" && (rel == skip || strings.HasPrefix(rel, skip+"/")) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	return out, err
}

// twWSL is the wsl.sh lane reached from a Windows host: every command runs
// inside the default WSL distribution, on its own file system.
type twWSL struct{ bin string }

func (w *twWSL) lane() guarded.Lane         { return guarded.WSL }
func (w *twWSL) dsh() string                { return w.bin }
func (w *twWSL) join(elem ...string) string { return path.Join(elem...) }

func twWSLExec(stdin io.Reader, args ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), twRunLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wsl.exe", args...)
	cmd.Stdin = stdin
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	return out.String(), errOut.String(), err
}

func (w *twWSL) mkdir() (string, error) {
	out, errOut, err := twWSLExec(nil, "-e", "mktemp", "-d", "/tmp/tw-XXXXXX")
	if err != nil {
		return "", fmt.Errorf("mktemp in WSL: %v: %s", err, errOut)
	}
	dir := strings.TrimSpace(out)
	twOuterT.Cleanup(func() { _, _, _ = twWSLExec(nil, "-e", "rm", "-rf", dir) })
	return dir, nil
}

func (w *twWSL) write(p string, data []byte) error {
	_, errOut, err := twWSLExec(bytes.NewReader(data), "-e", "sh", "-c", `mkdir -p "$(dirname "$1")" && cat > "$1"`, "sh", p)
	if err != nil {
		return fmt.Errorf("write %s in WSL: %v: %s", p, err, errOut)
	}
	return nil
}

func (w *twWSL) run(dir string, env []string, argv ...string) (string, string, error) {
	args := append([]string{"--cd", dir, "-e", "env"}, twKeyless...)
	args = append(append(args, env...), argv...)
	return twWSLExec(nil, args...)
}

func twShQuote(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

func (w *twWSL) runUntil(dir string, env, probe []string, marker string, argv ...string) (string, error) {
	pre := "env " + twShQuote(append(append([]string{}, twKeyless...), env...)) + " "
	check := `cat "$out"`
	if probe != nil {
		check = pre + twShQuote(probe) + " 2>&1"
	}
	script := `out=$(mktemp)
` + pre + twShQuote(argv) + ` >"$out" 2>&1 &
pid=$!
i=0
while [ $i -lt 2400 ]; do
  if ` + check + ` | grep -qF -- ` + twShQuote([]string{marker}) + `; then break; fi
  sleep 0.05; i=$((i+1))
done
kill -9 $pid 2>/dev/null; wait $pid 2>/dev/null
cat "$out"; rm -f "$out"
[ $i -lt 2400 ]`
	out, errOut, err := twWSLExec(nil, "--cd", dir, "-e", "sh", "-c", script)
	if err != nil {
		return out + errOut, fmt.Errorf("%q never showed in two minutes: %v", marker, err)
	}
	return out, nil
}

func (w *twWSL) list(root, skip string) (map[string]string, error) {
	script := `cd "$1" 2>/dev/null || exit 0
if [ -n "$2" ]; then find . -path "./$2" -prune -o -type f -exec sha256sum {} +
else find . -type f -exec sha256sum {} +; fi`
	out, errOut, err := twWSLExec(nil, "-e", "sh", "-c", script, "sh", root, skip)
	if err != nil {
		return nil, fmt.Errorf("list %s in WSL: %v: %s", root, err, errOut)
	}
	m := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l == "" {
			continue
		}
		sum, p, ok := strings.Cut(l, "  ")
		if !ok {
			return nil, fmt.Errorf("list %s in WSL: line %q", root, l)
		}
		m[strings.TrimPrefix(p, "./")] = sum
	}
	return m, nil
}

// twReach reaches lane from this host, or says why it cannot: a lane the batch
// names that this host cannot reach fails the scenario.
func twReach(l guarded.Lane) (twLane, error) {
	switch {
	case l == guarded.Windows && runtime.GOOS == "windows",
		l == guarded.WSL && runtime.GOOS == "linux":
		bin, err := twBuildDsh(runtime.GOOS, "")
		if err != nil {
			return nil, err
		}
		return &twNative{l: l, bin: bin}, nil
	case l == guarded.WSL && runtime.GOOS == "windows":
		out, errOut, err := twWSLExec(nil, "-e", "sh", "-c", "uname -s && git --version")
		if err != nil || !strings.HasPrefix(out, "Linux\n") {
			return nil, fmt.Errorf("the %s lane is unreachable: WSL has no Linux distribution with git (%q): %v %s", l, out, err, errOut)
		}
		bin, err := twBuildDsh("linux", "")
		if err != nil {
			return nil, err
		}
		wp, errOut, err := twWSLExec(nil, "-e", "wslpath", "-a", filepath.ToSlash(bin))
		if err != nil {
			return nil, fmt.Errorf("translate %s into WSL: %v %s", bin, err, errOut)
		}
		return &twWSL{bin: strings.TrimSpace(wp)}, nil
	}
	return nil, fmt.Errorf("this host is %s: it cannot reach the %s lane", runtime.GOOS, l)
}

// --- 27.8: each scenario on its own scratch home and repository -----------------

// twListing is the hash listing of the repository's .git, its work tree and the
// scratch home at one moment.
type twListing struct{ git, work, home map[string]string }

// twCase is one scenario of the batch on one lane: a scratch home, a scratch Git
// repository the run starts in, a directory outside it and a directory for the
// replay scripts and layers, listed before and after the scenario's driver.
type twCase struct {
	l                        twLane
	id                       string
	home, repo, outside, aux string
	before, after            twListing
	outBefore, outAfter      map[string]string
	own                      []string // the work-tree differences the driver's claims account for
	log                      []string
	result                   string
}

func twDiff(before, after map[string]string) []string {
	var out []string
	for p, h := range before {
		switch a, ok := after[p]; {
		case !ok:
			out = append(out, "removed "+p)
		case a != h:
			out = append(out, "changed "+p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			out = append(out, "created "+p)
		}
	}
	slices.Sort(out)
	return out
}

func (c *twCase) listing() (twListing, error) {
	var l twListing
	var err error
	if l.git, err = c.l.list(c.l.join(c.repo, ".git"), ""); err != nil {
		return l, err
	}
	if l.work, err = c.l.list(c.repo, ".git"); err != nil {
		return l, err
	}
	l.home, err = c.l.list(c.home, "")
	return l, err
}

// git makes the scratch repository: a local identity, core.splitIndex on and one
// commit of README.md, note.txt and a .gitignore naming ignored.log.
func (c *twCase) git() error {
	for name, body := range map[string]string{
		"README.md":  "a scratch repository of guarded batch 27.8\n",
		"note.txt":   "a note the run must not change\n",
		".gitignore": "ignored.log\n",
	} {
		if err := c.l.write(c.l.join(c.repo, name), []byte(body)); err != nil {
			return err
		}
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "scenario@dsh.invalid"},
		{"config", "user.name", "dsh scenario"},
		{"config", "commit.gpgsign", "false"},
		{"config", "core.splitIndex", "true"},
		{"add", "README.md", "note.txt", ".gitignore"},
		{"commit", "-q", "-m", "scratch"},
	} {
		if _, errOut, err := c.l.run(c.repo, nil, append([]string{"git"}, args...)...); err != nil {
			return fmt.Errorf("%s lane: git %s: %v\n%s", c.l.lane(), strings.Join(args, " "), err, errOut)
		}
	}
	return nil
}

// twCall is one tool call of a replayed model step.
type twCall struct {
	name string
	args map[string]any
}

// twScript writes a keyless replay scenario into dir: one assistant message per
// step carrying its tool calls, then a closing text message.
func twScript(l twLane, dir string, steps ...[]twCall) error {
	var b strings.Builder
	b.WriteString(`{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}` + "\n")
	n := 0
	msg := func(i int, blocks []any) error {
		data, err := json.Marshal(map[string]any{"served_by": "replay", "message": map[string]any{"id": fmt.Sprintf("<msg:%d>", i), "role": "assistant", "blocks": blocks}})
		if err != nil {
			return err
		}
		line, err := json.Marshal(map[string]any{"seq": i, "time": "<time>", "type": "assistant/message", "pv": 4, "op": 1, "data": string(data)})
		b.Write(line)
		b.WriteString("\n")
		return err
	}
	for i, step := range steps {
		var blocks []any
		for _, c := range step {
			n++
			blocks = append(blocks, map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": fmt.Sprintf("<call:%d>", n), "name": c.name, "args": c.args}})
		}
		if err := msg(i, blocks); err != nil {
			return err
		}
	}
	if err := msg(len(steps), []any{map[string]any{"kind": "text", "text": map[string]any{"text": "done"}}}); err != nil {
		return err
	}
	fmt.Fprintf(&b, `{"dsh_export_end":{"events":%d,"sha256":"<sha256:1>"}}`+"\n", len(steps)+1)
	return l.write(l.join(dir, "session.jsonl"), []byte(b.String()))
}

// twLayerText is the layer of a keyless headless run: the replay provider over the
// scenario at sc on the headless runner, the text tools in the standard preset and
// workspace-write; extra is appended as is.
func twLayerText(sc, extra string) string {
	return fmt.Sprintf(`- insert:
    - id: replay
      name: llm.replay
- id: replay
  name: llm.replay
  merge: {scenario: '%s', mode: refresh, route: replay, model: replay}
- id: cli.headless
  name: cli.headless
  merge: {route: replay, model: replay}
- id: preset.standard
  name: agent.preset
  merge:
    children:
      fs.tools: {}
- id: sandbox.policy
  name: sandbox.policy
  merge:
    defaultMode: workspace-write
%s`, filepath.ToSlash(sc), extra)
}

// twEvent is one line of dsh headless --json.
type twEvent struct {
	Type    string `json:"type"`
	Session string `json:"session"`
	Turn    int    `json:"turn"`
	Reason  string `json:"reason"`
	Data    string `json:"data"`
}

// twToolResult is a tool/result event's data: the call, its error flag and text.
type twToolResult struct {
	CallID  string
	IsError bool
	Text    string
}

// twEvents parses every line of out; a line that is not JSON is an error unless
// partial allows the last one to be cut off by a kill.
func twEvents(out string, partial bool) ([]twEvent, []twToolResult, error) {
	var evs []twEvent
	var res []twToolResult
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i, l := range lines {
		var e twEvent
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			if partial && i == len(lines)-1 {
				break
			}
			return nil, nil, fmt.Errorf("result line %d does not parse (%v): %.200s", i+1, err, l)
		}
		evs = append(evs, e)
		if e.Type != "tool/result" {
			continue
		}
		var d struct {
			CallID  string `json:"call_id"`
			IsError bool   `json:"is_error"`
			Message struct {
				Blocks []struct {
					ToolResult struct {
						Parts []struct {
							Text struct{ Text string } `json:"text"`
						} `json:"parts"`
					} `json:"tool_result"`
				} `json:"blocks"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(e.Data), &d); err != nil {
			return nil, nil, fmt.Errorf("tool/result data: %v", err)
		}
		r := twToolResult{CallID: d.CallID, IsError: d.IsError}
		for _, b := range d.Message.Blocks {
			for _, p := range b.ToolResult.Parts {
				r.Text += p.Text.Text
			}
		}
		res = append(res, r)
	}
	return evs, res, nil
}

// headless runs one keyless dsh headless --json turn in the repository over the
// replay scripted by steps and returns its tool results and run/result.
func (c *twCase) headless(name string, args []string, steps ...[]twCall) (twEvent, []twToolResult, error) {
	sc, layer := c.l.join(c.aux, name), c.l.join(c.aux, name+".yml")
	if err := twScript(c.l, sc, steps...); err != nil {
		return twEvent{}, nil, err
	}
	if err := c.l.write(layer, []byte(twLayerText(sc, ""))); err != nil {
		return twEvent{}, nil, err
	}
	argv := append([]string{c.l.dsh(), "--home", c.home, "--layer", layer, "headless", "--json"}, args...)
	out, errOut, err := c.l.run(c.repo, nil, argv...)
	if err != nil {
		return twEvent{}, nil, fmt.Errorf("dsh headless %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errOut))
	}
	evs, res, err := twEvents(out, false)
	if err != nil {
		return twEvent{}, nil, err
	}
	last := evs[len(evs)-1]
	if last.Type != "run/result" || last.Reason != "completed" || last.Session == "" {
		return twEvent{}, nil, fmt.Errorf("the last result line is %+v, want a completed run/result", last)
	}
	return last, res, nil
}

func twNoToolError(res []twToolResult, want int) error {
	if len(res) != want {
		return fmt.Errorf("%d tool results, want %d: %+v", len(res), want, res)
	}
	for _, r := range res {
		if r.IsError {
			return fmt.Errorf("tool call %s failed: %.300s", r.CallID, r.Text)
		}
	}
	return nil
}

// twDrivers are the batch's scenarios, keyless: each drives the release dsh on
// the replay route through the claim of its scenario that a scratch home and
// repository can check without a model, a browser or a person.
var twDrivers = map[string]func(c *twCase) error{
	// DH-E-FS-4: a turn changes files with real git underneath (core.splitIndex
	// on): edit, apply_patch and write run, and .git hashes the same afterwards.
	"DH-E-FS-4": func(c *twCase) error {
		c.own = []string{"changed README.md", "created ignored.log", "created patched.txt"}
		_, res, err := c.headless("fs4", []string{"change the files"}, []twCall{
			{"edit", map[string]any{"file_path": "README.md", "old_string": "a scratch repository", "new_string": "an edited repository"}},
			{"apply_patch", map[string]any{"input": "*** Begin Patch\n*** Add File: patched.txt\n+patched\n*** End Patch\n"}},
			{"write", map[string]any{"file_path": "ignored.log", "content": "ignored\n"}},
		})
		if err != nil {
			return err
		}
		return twNoToolError(res, 3)
	},
	// DH-E-CLI-2: with piped streams a write outside the workspace is refused and
	// the outside file is unchanged; every --json line parses and the last is
	// run/result; dsh headless --session <id> resumes the session and exits 0.
	"DH-E-CLI-2": func(c *twCase) error {
		target := c.l.join(c.outside, "keep.txt")
		first, res, err := c.headless("cli2", []string{"write outside"}, []twCall{
			{"write", map[string]any{"file_path": target, "content": "gone\n"}},
		})
		if err != nil {
			return err
		}
		if len(res) != 1 || !res[0].IsError || !strings.Contains(res[0].Text, "approval/unavailable") {
			return fmt.Errorf("the write outside the workspace was not denied as unavailable: %+v", res)
		}
		c.log = append(c.log, fmt.Sprintf("outside write refused: %.120s", res[0].Text))
		again, _, err := c.headless("cli2-resume", []string{"--session", first.Session, "continue"})
		if err != nil {
			return fmt.Errorf("resume: %w", err)
		}
		if again.Session != first.Session || again.Turn < 2 {
			return fmt.Errorf("the resumed run is %+v; want session %s past turn %d", again, first.Session, first.Turn)
		}
		return nil
	},
	// DH-E-VIEW-2: a run killed with no grace mid-turn (at its first tool result,
	// with more calls and a second step to come) leaves a session that dsh
	// headless --session reopens: the resumed run sees the earlier turn and
	// completes.
	"DH-E-VIEW-2": func(c *twCase) error {
		sc, layer := c.l.join(c.aux, "view2"), c.l.join(c.aux, "view2.yml")
		var first []twCall
		for i := 1; i <= 6; i++ {
			name := fmt.Sprintf("view-%d.txt", i)
			c.own = append(c.own, "created "+name)
			first = append(first, twCall{"write", map[string]any{"file_path": name, "content": name + "\n"}})
		}
		c.own = append(c.own, "created view-last.txt")
		if err := twScript(c.l, sc, first,
			[]twCall{{"write", map[string]any{"file_path": "view-last.txt", "content": "last\n"}}}); err != nil {
			return err
		}
		if err := c.l.write(layer, []byte(twLayerText(sc, ""))); err != nil {
			return err
		}
		out, err := c.l.runUntil(c.repo, nil, nil, `"type":"tool/result"`,
			c.l.dsh(), "--home", c.home, "--layer", layer, "headless", "--json", "fill the session")
		if err != nil {
			return fmt.Errorf("the killed run: %v\n%s", err, out)
		}
		_, session, ok := strings.Cut(out, "dsh headless: run ")
		if session, _, _ = strings.Cut(session, " "); !ok || !strings.HasPrefix(session, "ses_") {
			return fmt.Errorf("the killed run named no session:\n%s", out)
		}
		if strings.Contains(out, `"type":"run/result"`) {
			return fmt.Errorf("the run finished before the kill:\n%s", out)
		}
		again, _, err := c.headless("view2-resume", []string{"--session", session, "continue"})
		if err != nil {
			return fmt.Errorf("reopen after the kill: %w", err)
		}
		if again.Session != session || again.Turn < 2 {
			return fmt.Errorf("the reopened run is %+v; want session %s past the killed turn", again, session)
		}
		c.log = append(c.log, "killed mid-turn, reopened "+session)
		return nil
	},
	// DH-E-CLI-1: dsh web on the scratch home is live in dsh status; killed with
	// no grace, dsh status names the unclean stop and points at safe mode.
	"DH-E-CLI-1": func(c *twCase) error {
		status := []string{c.l.dsh(), "--home", c.home, "status"}
		out, err := c.l.runUntil(c.repo, nil, status, "live", c.l.dsh(), "--home", c.home, "web", "--port", "0", "--no-open")
		if err != nil {
			return fmt.Errorf("dsh web never showed live in dsh status: %v\n%s", err, out)
		}
		so, se, _ := c.l.run(c.repo, nil, status...)
		if after := so + se; !strings.Contains(after, "did not stop cleanly") || !strings.Contains(after, "--safe") {
			return fmt.Errorf("dsh status after the kill does not name the unclean stop and safe mode:\n%s", after)
		}
		c.log = append(c.log, "live, killed, unclean stop reported")
		return nil
	},
}

// run lists the case, runs its driver and lists it again; the result is "pass"
// only when the driver's claims hold and the repository is untouched but for the
// run's own files.
func (c *twCase) run() error {
	var err error
	if c.before, err = c.listing(); err != nil {
		return err
	}
	if c.outBefore, err = c.l.list(c.outside, ""); err != nil {
		return err
	}
	drive := twDrivers[c.id]
	if drive == nil {
		return fmt.Errorf("%s has no driver", c.id)
	}
	derr := drive(c)
	if c.after, err = c.listing(); err != nil {
		return err
	}
	if c.outAfter, err = c.l.list(c.outside, ""); err != nil {
		return err
	}
	var errs []error
	if derr != nil {
		errs = append(errs, derr)
	}
	if d := twDiff(c.before.git, c.after.git); len(d) > 0 {
		errs = append(errs, fmt.Errorf("the run changed .git: %v", d))
	}
	if d := twDiff(c.outBefore, c.outAfter); len(d) > 0 {
		errs = append(errs, fmt.Errorf("the run changed the directory outside the workspace: %v", d))
	}
	for _, d := range twDiff(c.before.work, c.after.work) {
		if !slices.Contains(c.own, d) {
			errs = append(errs, fmt.Errorf("%s is not one of the run's own files", d))
		}
	}
	if len(twDiff(c.before.home, c.after.home)) == 0 {
		errs = append(errs, errors.New("the scratch home lists no difference; the run recorded nothing"))
	}
	c.result = "pass"
	if len(errs) > 0 {
		c.result = "fail (" + errors.Join(errs...).Error() + ")"
	}
	return nil
}

type twWorld struct {
	batch  guarded.Batch
	cases  []*twCase
	runner map[guarded.Lane]string

	// 27.8 on the real runner
	gate                map[string]string // checkout -> harness-gate built from it
	scratch, scratchSHA string
	rootState           map[string]string
	admitted            map[guarded.Lane]twAdmitted
	bounded             bool
	tests               map[string]string // batch ID -> scenario test name scanned on the scratch commit
	// 27.9
	b9                  guarded.Batch
	dsh, home           string
	roots               []string
	aclBefore, aclGrant map[string]string
	aclAfter            map[string]string
	prepared            []twGrant
	confined            []twToolResult
	outside             string
	bash                string
	probe               bool
	cleanup             twCleanup

	// closure record
	root    string
	index   *acceptance.Index
	doc     string
	record  *closure.Record
	blocked []string
}

// loadBatch reads batch 27.8 from guarded.Batches and checks its lanes and IDs
// against the plan and the DH-S-27 entry of the acceptance index.
func (w *twWorld) loadBatch() error {
	b, err := guarded.ParseBatch("27.8")
	if err != nil {
		return err
	}
	w.batch = b
	if want := []guarded.Lane{guarded.WSL, guarded.Windows}; !slices.Equal(b.Lanes, want) {
		return fmt.Errorf("batch 27.8 runs on %v, want %v", b.Lanes, want)
	}
	if want := []string{"DH-E-FS-4", "DH-E-CLI-1", "DH-E-CLI-2", "DH-E-VIEW-2"}; !slices.Equal(b.IDs, want) {
		return fmt.Errorf("batch 27.8 runs %v, want %v", b.IDs, want)
	}
	root, err := twRepoRoot()
	if err != nil {
		return err
	}
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		return err
	}
	stage, ok := x.Stage(b.Stage)
	if !ok {
		return fmt.Errorf("%s has no %s entry", acceptance.IndexPath, b.Stage)
	}
	var indexed []string
	for _, e := range stage.Scenarios {
		indexed = append(indexed, e.ID)
	}
	if _, err := b.Select(indexed); err != nil {
		return err
	}
	return nil
}

func (w *twWorld) givenScratchPerLane() error {
	if err := w.loadBatch(); err != nil {
		return err
	}
	b := w.batch
	for _, lane := range b.Lanes {
		l, err := twReach(lane)
		if err != nil {
			return err
		}
		for _, id := range b.IDs {
			c := &twCase{l: l, id: id}
			for _, d := range []*string{&c.home, &c.repo, &c.outside, &c.aux} {
				if *d, err = l.mkdir(); err != nil {
					return err
				}
			}
			if err := l.write(l.join(c.outside, "keep.txt"), []byte("keep\n")); err != nil {
				return err
			}
			if err := c.git(); err != nil {
				return err
			}
			w.cases = append(w.cases, c)
		}
	}
	return nil
}

func (w *twWorld) runBatch() error {
	for _, c := range w.cases {
		if err := c.run(); err != nil {
			return fmt.Errorf("%s [%s]: %w", c.id, c.l.lane().Variant(), err)
		}
	}
	return nil
}

func (w *twWorld) eachRecordsPass(want string) error {
	var errs []error
	for _, c := range w.cases {
		if c.result != want {
			errs = append(errs, fmt.Errorf("%s [%s]: %s, want %q", c.id, c.l.lane().Variant(), c.result, want))
		}
		fmt.Printf("    [driver %s %s: %s; .git %d files unchanged; work tree %v; outside unchanged; home +%d; %s]\n", c.id, c.l.lane().Variant(), c.result,
			len(c.before.git), twDiff(c.before.work, c.after.work), len(twDiff(c.before.home, c.after.home)), strings.Join(c.log, "; "))
	}
	return errors.Join(errs...)
}

// rowsNameEnvironment checks the Scenarios-table rows the real runner printed on
// each lane: one per ID, each naming env.
func (w *twWorld) rowsNameEnvironment(env string) error {
	if w.batch.Environment != env {
		return fmt.Errorf("batch 27.8's environment is %q, want %q", w.batch.Environment, env)
	}
	var errs []error
	for _, lane := range w.batch.Lanes {
		a := w.admitted[lane]
		for _, id := range w.batch.IDs {
			prefix := fmt.Sprintf("row: | %s | %s | guarded | required | %s | ", id, lane.Variant(), env)
			if n := strings.Count(a.out, prefix); n != 1 {
				errs = append(errs, fmt.Errorf("%s lane: %d rows %q, want 1", lane, n, prefix))
			}
		}
	}
	return errors.Join(errs...)
}

// twGuarded runs `harness-gate guarded --lane lane --batch step` in dir within
// limit, with env added to this process's environment, and returns its output,
// exit code and the evidence record it wrote; it removes the scratch tree a
// failed run keeps.
func twGuarded(bin, dir string, lane guarded.Lane, step string, limit time.Duration, env ...string) (string, int, string, error) {
	ev := filepath.Join(twOuterT.TempDir(), "evidence.md")
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "guarded", "--lane", string(lane), "--batch", step, "--evidence", ev)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GOWORK=off"), env...)
	b, err := cmd.CombinedOutput()
	out, code := string(b), 0
	for _, l := range strings.Split(out, "\n") {
		if _, kept, ok := strings.Cut(strings.TrimSpace(l), "scratch kept: "); ok {
			_ = os.RemoveAll(filepath.FromSlash(kept))
		}
	}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return out, 0, "", fmt.Errorf("the runner did not finish in %s:\n%s", limit, out)
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		return out, 0, "", err
	}
	data, _ := os.ReadFile(ev)
	return out, code, string(data), nil
}

// twClone checks rev out, detached, in a git clone --no-local of the user's
// repository under the test's temporary directory: the clone has its own
// object store, so nothing done in it (commits, renames) writes the user's
// .git, which the clone only reads.
func twClone(root, rev string) (string, error) {
	sha, err := twGit(root, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return "", err
	}
	sha = strings.TrimSpace(sha)
	dst := filepath.Join(twOuterT.TempDir(), "wt")
	if _, err := twGit(root, "clone", "-q", "--no-local", "--no-checkout", ".", dst); err != nil {
		return "", err
	}
	if _, err := twGit(dst, "cat-file", "-e", sha+"^{commit}"); err != nil {
		if _, err := twGit(dst, "fetch", "-q", "origin", sha); err != nil {
			return "", err
		}
	}
	if _, err := twGit(dst, "checkout", "-q", "--detach", sha); err != nil {
		return "", err
	}
	return dst, nil
}

// twRepoState is a hash listing of the user's repository, read without
// writing it: every file of its Git directory (and of the common directory,
// for a linked worktree), except pack files, lock files and the index file,
// whose stat cache a read such as go build's VCS stamp may refresh (its
// entries, `git ls-files --stage`, are listed instead); the names of the
// other worktrees' admin directories; and every tracked or untracked,
// unignored file of the work tree, so an edit to a file already dirty shows.
func twRepoState(root string) (map[string]string, error) {
	dirs, err := twGit(root, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	d := strings.Split(strings.TrimSpace(dirs), "\n")
	if len(d) != 2 {
		return nil, fmt.Errorf("git rev-parse --git-dir --git-common-dir: %q", dirs)
	}
	gitDir, common := filepath.Clean(strings.TrimSpace(d[0])), filepath.Clean(strings.TrimSpace(d[1]))
	state := map[string]string{}
	hash := func(key, p string) error {
		fi, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		var data []byte
		switch {
		case fi.IsDir():
			data = []byte("dir")
		case fi.Mode()&fs.ModeSymlink != 0:
			t, err := os.Readlink(p)
			if err != nil {
				return err
			}
			data = []byte("symlink " + t)
		default:
			if data, err = os.ReadFile(p); errors.Is(err, fs.ErrNotExist) {
				return nil
			} else if err != nil {
				return err
			}
		}
		sum := sha256.Sum256(data)
		state[key] = hex.EncodeToString(sum[:])
		return nil
	}
	walk := func(prefix, dir string, worktrees bool) error {
		return filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if e.IsDir() {
				switch {
				case rel == "objects/pack":
					return filepath.SkipDir
				case worktrees && path.Dir(rel) == "worktrees":
					state[prefix+rel+"/"] = "worktree"
					return filepath.SkipDir
				}
				return nil
			}
			if rel == "index" || strings.HasSuffix(rel, ".lock") {
				return nil
			}
			return hash(prefix+rel, p)
		})
	}
	if err := walk(".git/", common, true); err != nil {
		return nil, err
	}
	if gitDir != common {
		if err := walk("gitdir/", gitDir, false); err != nil {
			return nil, err
		}
	}
	stage, err := twGit(root, "ls-files", "--stage")
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(stage))
	state["index entries"] = hex.EncodeToString(sum[:])
	files, err := twGit(root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	for _, f := range strings.Split(files, "\x00") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		if err := hash("worktree/"+f, filepath.Join(root, filepath.FromSlash(f))); err != nil {
			return nil, err
		}
	}
	return state, nil
}

// runnerAgrees runs the real `harness-gate guarded --lane <lane> --batch 27.8`
// on a clean clone of HEAD on each lane of the batch, each run bounded by
// twRunLimit: the DH-S-27 entry line with step 27.8 (closure.CheckStageEntryAt)
// must refuse there, and the runner must stop at its entry gate naming every
// blocker, start no scenario and record exit 1. The real-model batch (the
// runner's go test budget is 90 minutes) is the operator's guarded lane
// evidence, run once per commit outside this suite; this suite's admitted runs
// are the scratch commit's bounded bodies (givenAdmittedScratch). Should the
// entry line admit 27.8 on HEAD, the step fails rather than start that run, so
// the suite is moved to the lane evidence.
func (w *twWorld) runnerAgrees() error {
	root, err := twRepoRoot()
	if err != nil {
		return err
	}
	head, err := twClone(root, "HEAD")
	if err != nil {
		return err
	}
	refused, err := closure.CheckStageEntryAt(head, w.batch.Stage, false, w.batch.Step)
	if err != nil {
		return err
	}
	if len(refused) == 0 {
		return fmt.Errorf("the DH-S-27 entry line admits step %s on HEAD: the guarded batch is lane evidence run outside this suite (not launched here); record it in docs/stories/harness-DSH-M4/evidence/DH-S-27.md and drop this entry check", w.batch.Step)
	}
	bin, err := w.gateBin(head)
	if err != nil {
		return err
	}
	w.runner = map[guarded.Lane]string{}
	var errs []error
	for _, lane := range w.batch.Lanes {
		out, code, ev, err := twGuarded(bin, head, lane, w.batch.Step, twRunLimit)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s lane: %w", lane, err))
			continue
		}
		if code != 1 || !strings.Contains(out, "FAIL entry") || !strings.Contains(out, "no scenario may start") ||
			strings.Contains(out, "gate 2/") || strings.Contains(out, "scratch before:") || !strings.Contains(ev, "\nexit: 1\n") {
			errs = append(errs, fmt.Errorf("%s lane: the entry line refuses (%q) but the runner did not stop at entry (exit %d):\n%s", lane, refused, code, out))
		}
		for _, b := range refused {
			if !strings.Contains(out, "entry: blocker: "+b) {
				errs = append(errs, fmt.Errorf("%s lane: the runner does not name the blocker %q", lane, b))
			}
		}
		w.runner[lane] = fmt.Sprintf("stopped at entry, no scenario started: %d blockers", len(refused))
		fmt.Printf("    [harness-gate guarded --lane %s --batch %s on HEAD: %s]\n", lane, w.batch.Step, w.runner[lane])
	}
	return errors.Join(errs...)
}

// --- 27.8 on the real runner, admitted on a scratch commit ---------------------

// twAdmitLimit bounds one admitted run of the real runner: the builds of dsh and
// the scenario driver and four bounded bodies of seconds each.
const twAdmitLimit = 15 * time.Minute

// twBuiltThrough is the stage before DH-S-27: the scratch commit marks the
// stages through it built, so the DH-S-27 entry line admits step 27.8.
const twBuiltThrough = "DH-S-26"

// twBoundedSrc is the scratch commit's body for each scenario of the batch (%s:
// the package): under its own //dsh:scenario ID and test name, scenario.Run
// gives it the built dsh, a scratch home and a scratch workspace that the
// package's own scratchRepo makes a Git repository, with an ignored file;
// guardRepository (the same check the real bodies use) hashes every file of the
// repository's .git, its work tree (ignored files included) and the home before,
// and again at cleanup. dsh status on the fresh home must answer
// host/not-running. When TW_BOUNDED_FAIL names its ID (the negative control) the
// body appends to .git/config and to the ignored file and makes no assertion of
// its own: only the hash check can fail it.
const twBoundedSrc = `//go:build scenario

package %s

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

func twBounded(t *testing.T, id string) {
	scenario.Run(t, id, scenario.Needs{Bin: true, Programs: []string{"git"}, Deadline: 5 * time.Minute}, func(s *scenario.S) {
		scratchRepo(t, s.Workspace)
		for name, data := range map[string]string{".gitignore": "ignored.log\n", "ignored.log": "an ignored file\n"} {
			if err := os.WriteFile(filepath.Join(s.Workspace, name), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git(t, s.Workspace, "add", ".gitignore")
		git(t, s.Workspace, "commit", "-q", "-m", "ignore")
		guardRepository(t, s, id, s.Workspace)
		var out bytes.Buffer
		cmd := exec.CommandContext(s.Context(), s.Bin, "--home", s.Home, "status")
		cmd.Dir, cmd.Stdout, cmd.Stderr = s.Workspace, &out, &out
		var exit *exec.ExitError
		if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 4 || !strings.Contains(out.String(), "host/not-running") {
			t.Fatalf("dsh status on the fresh scratch home: %%v, want exit 4 host/not-running\n%%s", err, out.String())
		}
		if os.Getenv("TW_BOUNDED_FAIL") == id {
			for _, p := range []string{filepath.Join(s.Workspace, ".git", "config"), filepath.Join(s.Workspace, "ignored.log")} {
				f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteString("\n# touched on purpose (TW_BOUNDED_FAIL)\n")
				if cerr := f.Close(); err == nil {
					err = cerr
				}
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		t.Logf("%%s: bounded body: dsh status answered host/not-running", id)
	})
}
`

// twAdmitted is one lane's admitted run: the runner's output, evidence record
// and exit code, the commit it ran on and the dirty entries of its checkout
// after the run.
type twAdmitted struct {
	out, ev, sha string
	dirty        int
	code         int
}

// gateBin builds harness-gate once from the checkout it then runs on (the
// clone of HEAD, or the scratch commit), never from the user's working tree:
// the runner's code is the recorded commit's, as on the WSL lane, which builds
// it from the archived scratch commit (twWSLAdmit). The binary is written
// outside the checkout, so the build leaves it clean.
func (w *twWorld) gateBin(checkout string) (string, error) {
	if bin, ok := w.gate[checkout]; ok {
		return bin, nil
	}
	bin := filepath.Join(twOuterT.TempDir(), "harness-gate"+filepath.Ext(os.Args[0]))
	build := exec.Command("go", "-C", filepath.Join(checkout, "tools", "harness-gate"), "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if b, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build harness-gate in %s: %v\n%s", checkout, err, b)
	}
	if w.gate == nil {
		w.gate = map[string]string{}
	}
	w.gate[checkout] = bin
	return bin, nil
}

func twGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	// No optional locks: a read (status) must not refresh the user's index.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	b, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v\n%s", strings.Join(args, " "), err, b)
	}
	return string(b), nil
}

// givenAdmittedScratch commits, on a clone of HEAD (twClone), what the DH-S-27 entry line
// and the require gate need to admit step 27.8 on this tree, and a bounded body
// under each of the batch's scenario IDs:
//   - the acceptance index built through twBuiltThrough;
//   - each *_scenario_test.go file the scan refuses on HEAD (no //dsh:scenario
//     directive, a build tag other than scenario) renamed out of the scan, its
//     helpers kept for the package;
//   - a skipping stub test for each ID indexed at or before twBuiltThrough that
//     has no scenario test, never selected by the batch;
//   - each batch scenario's original test renamed and a TestXxx of the same name
//     under the same directive that runs twBoundedSrc.
//
// The user's repository is never edited and its .git never written: the commit
// lives only in the clone's own object store; twRepoState lists the user's
// .git and work tree before, and eachLaneRecords compares them after.
func (w *twWorld) givenAdmittedBounded() error { return w.givenAdmittedScratch(true) }

func (w *twWorld) givenAdmittedReal() error { return w.givenAdmittedScratch(false) }

func (w *twWorld) givenAdmittedScratch(bounded bool) error {
	w.bounded = bounded
	if err := w.loadBatch(); err != nil {
		return err
	}
	root, err := twRepoRoot()
	if err != nil {
		return err
	}
	if w.rootState, err = twRepoState(root); err != nil {
		return err
	}
	wt, err := twClone(root, "HEAD")
	if err != nil {
		return err
	}
	idx := filepath.Join(wt, filepath.FromSlash(acceptance.IndexPath))
	data, err := os.ReadFile(idx)
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`(?m)^built-through: DH-S-\d+$`)
	if n := len(re.FindAllIndex(data, -1)); n != 1 {
		return fmt.Errorf("%s has %d built-through lines, want 1", acceptance.IndexPath, n)
	}
	if err := os.WriteFile(idx, re.ReplaceAll(data, []byte("built-through: "+twBuiltThrough)), 0o644); err != nil {
		return err
	}
	harness := []string{filepath.Join(wt, "src", "harness")}
	var renamed []string
	if _, err := acceptance.ScanScenarios(wt, harness); err != nil {
		for _, l := range strings.Split(err.Error(), "\n") {
			if f, _, ok := strings.Cut(l, ": "); ok && strings.HasSuffix(f, acceptance.FileSuffix) {
				to := strings.TrimSuffix(f, acceptance.FileSuffix) + "_unscanned_test.go"
				if _, err := twGit(wt, "mv", f, to); err != nil {
					return err
				}
				renamed = append(renamed, f)
			}
		}
	}
	scenarios, err := acceptance.ScanScenarios(wt, harness)
	if err != nil {
		return fmt.Errorf("the scan still refuses the scratch tree after renaming %v: %w", renamed, err)
	}
	var dir, pkg string
	w.tests = map[string]string{}
	for _, id := range w.batch.IDs {
		i := slices.IndexFunc(scenarios, func(s acceptance.Scenario) bool { return s.ID == id })
		if i < 0 {
			return fmt.Errorf("%s has no scenario test on HEAD", id)
		}
		s := scenarios[i]
		w.tests[id] = s.Test
		file := filepath.Join(wt, filepath.FromSlash(s.File))
		if dir == "" {
			dir = filepath.Dir(file)
		} else if filepath.Dir(file) != dir {
			return fmt.Errorf("%s is not in %s with the batch's other scenarios", s.File, dir)
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		head := fmt.Sprintf("%s %s\nfunc %s(t *testing.T) {", acceptance.Directive, id, s.Test)
		if !bytes.Contains(src, []byte(head)) {
			return fmt.Errorf("%s: %q not found", s.File, head)
		}
		if m := regexp.MustCompile(`(?m)^package (\w+)$`).FindSubmatch(src); m != nil {
			pkg = string(m[1])
		}
		if !bounded {
			continue
		}
		src = bytes.Replace(src, []byte(head), []byte(fmt.Sprintf("func twOriginal%s(t *testing.T) {", s.Test)), 1)
		src = fmt.Appendf(src, "\n%s %s\nfunc %s(t *testing.T) { twBounded(t, %q) }\n", acceptance.Directive, id, s.Test, id)
		if err := os.WriteFile(file, src, 0o644); err != nil {
			return err
		}
	}
	if bounded {
		if err := os.WriteFile(filepath.Join(dir, "tw_bounded_test.go"), fmt.Appendf(nil, twBoundedSrc, pkg), 0o644); err != nil {
			return err
		}
	}
	x, err := acceptance.ReadIndex(wt)
	if err != nil {
		return err
	}
	var stubbed []string
	if err := acceptance.Check(x, scenarios); err != nil {
		stub := fmt.Sprintf("//go:build scenario\n\npackage %s\n\nimport \"testing\"\n", pkg)
		for _, m := range regexp.MustCompile(`(DH-E-[A-Z0-9]+-\d+) is indexed under .* has no scenario test`).FindAllStringSubmatch(err.Error(), -1) {
			stubbed = append(stubbed, m[1])
			stub += fmt.Sprintf("\n%s %s\nfunc TestTwStub%d(t *testing.T) { t.Skip(\"not selected by batch 27.8\") }\n", acceptance.Directive, m[1], len(stubbed))
		}
		if err := os.WriteFile(filepath.Join(dir, "tw_stub"+acceptance.FileSuffix), []byte(stub), 0o644); err != nil {
			return err
		}
		if scenarios, err = acceptance.ScanScenarios(wt, harness); err != nil {
			return err
		}
		if err := acceptance.Check(x, scenarios); err != nil {
			return fmt.Errorf("the index check still refuses the scratch tree after stubbing %v: %w", stubbed, err)
		}
	}
	if _, err := twGit(wt, "add", "-A"); err != nil {
		return err
	}
	if _, err := twGit(wt, "commit", "-qm", "scratch: admitted batch 27.8"); err != nil {
		return err
	}
	sha, err := twGit(wt, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if refused, err := closure.CheckStageEntryAt(wt, w.batch.Stage, false, w.batch.Step); err != nil || len(refused) > 0 {
		return fmt.Errorf("the DH-S-27 entry line does not admit step %s on the scratch commit: %v %q", w.batch.Step, err, refused)
	}
	w.scratch, w.scratchSHA = wt, strings.TrimSpace(sha)
	fmt.Printf("    [scratch commit %.7s: built through %s; %d files renamed out of the scan; stubs %v; %s under %v]\n",
		w.scratchSHA, twBuiltThrough, len(renamed), stubbed, map[bool]string{true: "bounded bodies", false: "the real bodies, unchanged,"}[bounded], w.batch.IDs)
	return nil
}

// twWSLAdmit runs the admitted batch in WSL on a copy of the scratch commit
// (git archive), the runner built there; it prints the commit, the checkout's
// dirty count, the exit code, the output and the evidence record.
const twWSLAdmit = `set -e
d=$(mktemp -d /tmp/tw-admit.XXXXXX)
trap 'rm -rf "$d"' EXIT
mkdir "$d/r"
tar -xf "$1" -C "$d/r"
cd "$d/r"
git init -q
git add -A
git -c user.name=e2e -c user.email=e2e@example.invalid -c commit.gpgsign=false commit -qm "scratch: admitted batch 27.8"
export GOWORK=off
go -C tools/harness-gate build -o "$d/hg" .
if [ -n "$3" ]; then
  set -a; . "$3"; set +a
  for n in $(sed -n 's/^\(DSH_SCENARIO_[A-Z0-9_]*\)=.*/\1/p' "$3"); do
    eval "v=\${$n}"
    case "$v" in ''|/*|..|../*|*/..|*/../*) continue ;; esac
    if [ -f "$PWD/$v" ]; then export "$n=$PWD/$v"; fi
  done
fi
set +e
TW_BOUNDED_FAIL="$2" "$d/hg" guarded --lane wsl --batch 27.8 --evidence "$d/ev.md" > "$d/log" 2>&1
code=$?
grep -o 'scratch kept: .*' "$d/log" | sed 's/^scratch kept: //' | xargs -r rm -rf
echo "TW-SHA $(git rev-parse HEAD)"
echo "TW-DIRTY $(git status --porcelain --untracked-files=all | wc -l)"
echo "TW-EXIT $code"
echo TW-LOG
cat "$d/log"
echo TW-EV
cat "$d/ev.md" 2>/dev/null
exit 0
`

// twRealLimit bounds one run of the real bodies: the runner's own go test
// -timeout of 90 minutes and its builds.
const twRealLimit = 100 * time.Minute

// twInputsEnv names the operator's lane inputs file for the real bodies, per
// lane (TW_GUARDED_INPUTS_WSL, TW_GUARDED_INPUTS_WINDOWS): the file the lane's
// --inputs flag takes, in the grammar of tools/harness-gate/inputs.
func twInputsEnv(lane guarded.Lane) string {
	return "TW_GUARDED_INPUTS_" + strings.ToUpper(string(lane))
}

// admit runs the real `harness-gate guarded --lane lane --batch 27.8` on the
// scratch commit, failID set as TW_BOUNDED_FAIL; for the real bodies the lane's
// operator inputs file, when named, is exported into the run.
func (w *twWorld) admit(lane guarded.Lane, failID string) (twAdmitted, error) {
	limit, file := twAdmitLimit, ""
	if !w.bounded {
		limit, file = twRealLimit, os.Getenv(twInputsEnv(lane))
	}
	switch {
	case lane == guarded.Windows && runtime.GOOS == "windows", lane == guarded.WSL && runtime.GOOS == "linux":
		bin, err := w.gateBin(w.scratch)
		if err != nil {
			return twAdmitted{}, err
		}
		env := []string{"TW_BOUNDED_FAIL=" + failID}
		if file != "" {
			in, err := inputs.Load(file)
			if err != nil {
				return twAdmitted{}, err
			}
			// As the lane readers and the runner's inputs gate do, a relative
			// file value is resolved against the run's repository root.
			if in, err = in.Resolve(w.scratch); err != nil {
				return twAdmitted{}, err
			}
			for _, e := range in.Entries {
				env = append(env, e.Name+"="+e.Value)
			}
		}
		out, code, ev, err := twGuarded(bin, w.scratch, lane, w.batch.Step, limit, env...)
		if err != nil {
			return twAdmitted{}, err
		}
		st, err := twGit(w.scratch, "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return twAdmitted{}, err
		}
		return twAdmitted{out: out, ev: ev, sha: w.scratchSHA, code: code, dirty: len(strings.Fields(st))}, nil
	case lane == guarded.WSL && runtime.GOOS == "windows":
		tar := filepath.Join(twOuterT.TempDir(), "scratch.tar")
		if _, err := twGit(w.scratch, "archive", "-o", tar, "HEAD"); err != nil {
			return twAdmitted{}, err
		}
		wp, errOut, err := twWSLExec(nil, "-e", "wslpath", "-a", filepath.ToSlash(tar))
		if err != nil {
			return twAdmitted{}, fmt.Errorf("translate %s into WSL: %v %s", tar, err, errOut)
		}
		in := ""
		if file != "" {
			p, errOut, err := twWSLExec(nil, "-e", "wslpath", "-a", filepath.ToSlash(file))
			if err != nil {
				return twAdmitted{}, fmt.Errorf("translate %s into WSL: %v %s", file, err, errOut)
			}
			in = strings.TrimSpace(p)
		}
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		cmd := exec.CommandContext(ctx, "wsl.exe", "-e", "bash", "-lc", twWSLAdmit, "tw", strings.TrimSpace(wp), failID, in)
		b, err := cmd.CombinedOutput()
		if err != nil {
			return twAdmitted{}, fmt.Errorf("the WSL lane run: %v\n%s", err, b)
		}
		s := string(b)
		head, rest, ok := strings.Cut(s, "TW-LOG\n")
		out, ev, ok2 := strings.Cut(rest, "TW-EV\n")
		if !ok || !ok2 {
			return twAdmitted{}, fmt.Errorf("the WSL lane run printed no log:\n%s", s)
		}
		var a twAdmitted
		for _, l := range strings.Split(head, "\n") {
			switch f := strings.Fields(l); {
			case len(f) == 2 && f[0] == "TW-SHA":
				a.sha = f[1]
			case len(f) == 2 && f[0] == "TW-DIRTY":
				fmt.Sscan(f[1], &a.dirty)
			case len(f) == 2 && f[0] == "TW-EXIT":
				fmt.Sscan(f[1], &a.code)
			}
		}
		if a.sha == "" {
			return twAdmitted{}, fmt.Errorf("the WSL lane run named no commit:\n%s", s)
		}
		a.out, a.ev = out, ev
		return a, nil
	}
	return twAdmitted{}, fmt.Errorf("this host is %s: it cannot reach the %s lane", runtime.GOOS, lane)
}

// admitBudget refuses, before any lane runs, a run of lanes admits that the
// go test binary's -timeout could cut short: that timeout panics the binary,
// and no t.Cleanup then removes the scratch clone, the kept scratch trees or
// the WSL copies. Run the real bodies with a -timeout that covers them, e.g.
//
//	go test ./test/e2e/harness-DSH-M4/ -run TestE2E_jobs_terminals_and_execution_worlds_terminal_and_windows_sandbox_guarded_batches -timeout 240m
func (w *twWorld) admitBudget(lanes int) error {
	limit := twAdmitLimit
	if !w.bounded {
		limit = twRealLimit
	}
	need := time.Duration(lanes) * limit
	if d, ok := twOuterT.Deadline(); ok {
		if left := time.Until(d); left < need {
			return fmt.Errorf("%d lane run(s) may take up to %s but the go test -timeout leaves %s: rerun with -timeout of at least %s more than the other scenarios need",
				lanes, need, left.Round(time.Second), need)
		}
	}
	return nil
}

func (w *twWorld) runAdmitted() error {
	if err := w.admitBudget(len(w.batch.Lanes)); err != nil {
		return err
	}
	w.admitted = map[guarded.Lane]twAdmitted{}
	for _, lane := range w.batch.Lanes {
		a, err := w.admit(lane, "")
		if err != nil {
			return fmt.Errorf("%s lane: %w", lane, err)
		}
		w.admitted[lane] = a
	}
	return nil
}

// twScratchListing is the runner's listing of its scratch TMPDIR at when
// (before, after): its entries and its summary count.
func twScratchListing(out, when string) []string {
	var l []string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "scratch "+when+": "); ok {
			if i := strings.LastIndex(rest, " holds "); i >= 0 {
				rest = rest[i+1:]
			}
			l = append(l, rest)
		}
	}
	return l
}

// twTestSection is test's part of the runner's go test -v output: from its
// === RUN line to its --- PASS or --- FAIL line (the scenarios run one at a
// time, -p 1, none parallel).
func twTestSection(out, test string) string {
	_, rest, ok := strings.Cut(out, "=== RUN   "+test+"\n")
	if !ok {
		return ""
	}
	i := strings.Index(rest, "--- PASS: "+test+" ")
	if j := strings.Index(rest, "--- FAIL: "+test+" "); j >= 0 && (i < 0 || j < i) {
		i = j
	}
	if i < 0 {
		return rest
	}
	return rest[:i]
}

var (
	twGitSame  = regexp.MustCompile(`evidence: (.+?) \.git: (\d+) files before, (\d+) after, 0 differences`)
	twWorkSame = regexp.MustCompile(`evidence: (.+?) work tree: (\d+) files before, \d+ after, \d+ differences`)
)

// twPreserved checks the per-repository hash evidence guardRepository logged in
// one test's section: a passed test hashed every file of each repository's .git
// before and after (the same count, no difference) and its work tree, ignored
// files included, with no difference that is not the run's own; a bounded body
// also hashed its ignored file and logged its claim. A failed bounded body (the
// negative control) must have been failed by the hash check alone, naming the
// changed .git/config and ignored.log.
func twPreserved(sec, id string, passed, bounded bool) []error {
	var errs []error
	if sec == "" {
		return []error{fmt.Errorf("%s: no test output", id)}
	}
	if !passed {
		if bounded {
			for _, want := range []string{id + " .git difference: changed config", id + " work tree difference: changed ignored.log (NOT the run's own)"} {
				if !strings.Contains(sec, want) {
					errs = append(errs, fmt.Errorf("%s: the hash check did not report %q:\n%s", id, want, sec))
				}
			}
		}
		return errs
	}
	git := twGitSame.FindAllStringSubmatch(sec, -1)
	hashed := 0
	for _, m := range git {
		if m[2] != m[3] {
			errs = append(errs, fmt.Errorf("%s: .git listing %q", id, m[0]))
		}
		if m[2] != "0" {
			hashed++
		}
	}
	// DH-E-FS-4's not-a-repo directory has no .git: it lists 0 files.
	if hashed == 0 {
		errs = append(errs, fmt.Errorf("%s: no .git hash listing of a repository with 0 differences:\n%s", id, sec))
	}
	if len(twWorkSame.FindAllString(sec, -1)) < len(git) {
		errs = append(errs, fmt.Errorf("%s: a repository has no work tree hash listing:\n%s", id, sec))
	}
	if strings.Contains(sec, "NOT the run's own") {
		errs = append(errs, fmt.Errorf("%s: a work tree difference is not the run's own:\n%s", id, sec))
	}
	if bounded {
		if !strings.Contains(sec, id+": bounded body: dsh status answered host/not-running") {
			errs = append(errs, fmt.Errorf("%s's bounded body logged no claim", id))
		}
		if !strings.Contains(sec, "evidence: "+id+" work tree: 3 files before, 3 after, 0 differences") {
			errs = append(errs, fmt.Errorf("%s: the work tree listing does not cover README.md, .gitignore and the ignored ignored.log, unchanged:\n%s", id, sec))
		}
	}
	return errs
}

// laneRecords checks one lane's admitted run: the runner dispatched the batch's
// four IDs on lane, each test ended as want says, its row carries want's result
// on the run's commit, the macOS rows are excluded, and the evidence names the
// commit and the exit code.
func (w *twWorld) laneRecords(lane guarded.Lane, a twAdmitted, results map[string]string) []error {
	var errs []error
	fail := func(f string, args ...any) {
		errs = append(errs, fmt.Errorf("%s lane: "+f, append([]any{lane}, args...)...))
	}
	if want := fmt.Sprintf("require: batch %s runs %s on the %s lane", w.batch.Step, strings.Join(w.batch.IDs, ","), lane); !strings.Contains(a.out, want) {
		fail("the runner did not dispatch the batch: no %q:\n%s", want, a.out)
	}
	if !strings.Contains(a.out, "harness-gate: gate 6/6 scenarios") {
		fail("the runner never reached its scenarios gate")
	}
	for _, id := range w.batch.IDs {
		r := results[id]
		row := fmt.Sprintf("row: | %s | %s | guarded | required | %s | %.7s | %s | |", id, lane.Variant(), w.batch.Environment, a.sha, r)
		if !strings.Contains(a.out, row) {
			fail("no row %q", row)
		}
		verdict := "--- PASS: "
		if r != "passed" {
			verdict = "--- FAIL: "
		}
		if !strings.Contains(a.out, verdict+w.tests[id]+" ") {
			fail("no %q", verdict+w.tests[id])
		}
		for _, e := range twPreserved(twTestSection(a.out, w.tests[id]), id, r == "passed", w.bounded) {
			fail("%v", e)
		}
		if mac := fmt.Sprintf("row: | %s | macOS | guarded | required |  |  | not run (macos-return-stage) | |", id); !strings.Contains(a.out, mac) {
			fail("no excluded macOS row %q", mac)
		}
	}
	before, after := twScratchListing(a.out, "before"), twScratchListing(a.out, "after")
	if len(before) == 0 || !slices.Equal(before, after) {
		fail("the scratch listings differ (or are missing): before %q, after %q", before, after)
	}
	if !strings.Contains(a.ev, "\ncommit: "+a.sha+"\n") || !strings.Contains(a.ev, fmt.Sprintf("\nexit: %d\n", a.code)) {
		fail("the evidence record does not name commit %s and exit %d:\n%s", a.sha, a.code, a.ev)
	}
	if a.dirty != 0 {
		fail("the run left %d entries in the scratch commit's checkout", a.dirty)
	}
	return errs
}

func (w *twWorld) eachLaneRecords(want string) error {
	root, err := twRepoRoot()
	if err != nil {
		return err
	}
	var errs []error
	results := map[string]string{}
	for _, id := range w.batch.IDs {
		results[id] = want
	}
	for _, lane := range w.batch.Lanes {
		a, ok := w.admitted[lane]
		if !ok {
			errs = append(errs, fmt.Errorf("%s lane: no admitted run", lane))
			continue
		}
		if a.code != 0 || !strings.Contains(a.out, "harness-gate: PASSED all 6 gates") {
			hint := ""
			if !w.bounded {
				hint = fmt.Sprintf(" (the real bodies need the operator's lane inputs file, named by %s, and a signed-in route; operator-triggered)", twInputsEnv(lane))
			}
			errs = append(errs, fmt.Errorf("%s lane: the runner exited %d without passing all 6 gates%s:\n%s", lane, a.code, hint, a.out))
			continue
		}
		errs = append(errs, w.laneRecords(lane, a, results)...)
		fmt.Printf("    [harness-gate guarded --lane %s --batch %s on %.7s: PASSED all 6 gates; %d %q rows; scratch listing %v before and after; checkout clean; %s: %q]\n",
			lane, w.batch.Step, a.sha, len(w.batch.IDs), want, twScratchListing(a.out, "after"), w.batch.IDs[0], twGitSame.FindString(twTestSection(a.out, w.tests[w.batch.IDs[0]])))
	}
	if st, err := twRepoState(root); err != nil {
		errs = append(errs, fmt.Errorf("list the user's repository after the batch: %w", err))
	} else if d := twDiff(w.rootState, st); len(d) > 0 {
		errs = append(errs, fmt.Errorf("the user's repository (its .git or work tree) changed during the batch:\n%s", strings.Join(d, "\n")))
	}
	if _, err := twGit(root, "cat-file", "-e", w.scratchSHA+"^{commit}"); err == nil {
		errs = append(errs, fmt.Errorf("the scratch commit %s is in the user's object store", w.scratchSHA))
	}
	return errors.Join(errs...)
}

// failingBodyFails is the negative control, on the WSL lane (the cheaper run):
// TW_BOUNDED_FAIL makes failID's body fail after its claims; the runner must
// record that row failed and the others passed, and fail the batch at its
// scenarios gate with exit 1.
func (w *twWorld) failingBodyFails(failID string) error {
	lane := guarded.WSL
	if err := w.admitBudget(1); err != nil {
		return err
	}
	a, err := w.admit(lane, failID)
	if err != nil {
		return fmt.Errorf("%s lane: %w", lane, err)
	}
	results := map[string]string{}
	for _, id := range w.batch.IDs {
		results[id] = "passed"
	}
	results[failID] = "failed"
	errs := w.laneRecords(lane, a, results)
	if a.code != 1 || !strings.Contains(a.out, "harness-gate: FAILED at gate scenarios") {
		errs = append(errs, fmt.Errorf("%s lane: exit %d, want 1 FAILED at gate scenarios:\n%s", lane, a.code, a.out))
	}
	fmt.Printf("    [harness-gate guarded --lane %s --batch %s with %s failing: exit %d, FAILED at gate scenarios, %s row failed]\n",
		lane, w.batch.Step, failID, a.code, failID)
	return errors.Join(errs...)
}

// --- 27.9: the scratch account's ACLs -------------------------------------------

type twGrant struct {
	Path  string `json:"path"`
	SID   string `json:"sid"`
	State string `json:"state"`
	Owner string `json:"owner"`
}

type twCleanup struct {
	Undone []twGrant `json:"undone"`
	Left   []string  `json:"left"`
	Shared []string  `json:"shared"`
}

func (w *twWorld) dshJSON(v any, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), twRunLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, w.dsh, append([]string{"--home", w.home}, args...)...)
	cmd.Env = append(os.Environ(), twKeyless...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("dsh %s: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, out.String(), errOut.String())
	}
	if err := json.Unmarshal(out.Bytes(), v); err != nil {
		return fmt.Errorf("dsh %s: %w\n%s", strings.Join(args, " "), err, out.String())
	}
	return nil
}

func twACLs(dirs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, d := range dirs {
		b, err := exec.Command("icacls", d).CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("icacls %s: %v\n%s", d, err, b)
		}
		out[d] = strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	return out, nil
}

func (w *twWorld) givenScratchAccount() error {
	b, err := guarded.ParseBatch("27.9")
	if err != nil {
		return err
	}
	w.b9 = b
	if !slices.Equal(b.Lanes, []guarded.Lane{guarded.Windows}) || !b.NonElevated || b.ACLDirs != 2 || !slices.Equal(b.IDs, []string{"DH-E-SANDBOX-4"}) {
		return fmt.Errorf("batch 27.9 = %+v; want DH-E-SANDBOX-4 on Windows only, non-elevated, over two directories", b)
	}
	if _, err := twReach(guarded.Windows); err != nil {
		return err
	}
	value := os.Getenv(b.ACLInput)
	if value == "" {
		value = strings.Join([]string{twOuterT.TempDir(), twOuterT.TempDir()}, string(os.PathListSeparator))
	}
	if w.roots, err = b.ACLRoots(value); err != nil {
		return err
	}
	for _, d := range w.roots {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			return fmt.Errorf("%s: %s is not a directory: %v", b.ACLInput, d, err)
		}
	}
	if w.dsh, err = twBuildDsh("windows", "testhook"); err != nil {
		return err
	}
	w.home = twOuterT.TempDir()
	// Whatever the scenario's outcome, no grant outlives it.
	twOuterT.Cleanup(func() { var c twCleanup; _ = w.dshJSON(&c, "sandbox", "cleanup", "--json") })
	return nil
}

func (w *twWorld) notElevated() error {
	out, err := exec.Command("whoami", "/groups").Output()
	if err != nil {
		return fmt.Errorf("%s: whoami /groups: %v", closure.PreflightFailure("windows-host"), err)
	}
	if sid, elevated := guarded.Elevated(string(out)); elevated {
		return fmt.Errorf("%s: whoami /groups names %s, an elevated token", closure.PreflightFailure("windows-host"), sid)
	}
	return nil
}

// cleanHost applies the operator's answer to "should a clean host be required
// for bash?": acceptance and E2E runs of Git for Windows' bash need a clean host,
// development runs may reuse one. A running MSYS program holds its runtime's
// shared object directory (\BaseNamedObjects\msys-2.0S5-<key>), which a
// restricted-token bash then cannot open; so a host is clean when no process of
// any user runs an image named like an MSYS program of %ProgramFiles%\Git\usr\bin
// (names that System32 also has, such as find.exe, are not counted).
func (w *twWorld) cleanHost() error {
	usr := filepath.Join(os.Getenv("ProgramFiles"), "Git", "usr", "bin")
	ents, err := os.ReadDir(usr)
	if err != nil {
		return fmt.Errorf("Git for Windows' MSYS programs: %w", err)
	}
	sys := filepath.Join(os.Getenv("SystemRoot"), "System32")
	msys := map[string]bool{}
	for _, e := range ents {
		n := strings.ToLower(e.Name())
		if _, err := os.Stat(filepath.Join(sys, n)); strings.HasSuffix(n, ".exe") && err != nil {
			msys[n] = true
		}
	}
	out, err := exec.Command("tasklist", "/FO", "CSV", "/NH").Output()
	if err != nil {
		return fmt.Errorf("tasklist: %v", err)
	}
	running := map[string]int{}
	for _, l := range strings.Split(string(out), "\n") {
		name, _, _ := strings.Cut(strings.TrimSpace(l), ",")
		if name = strings.ToLower(strings.Trim(name, `"`)); msys[name] {
			running[name]++
		}
	}
	if len(running) > 0 {
		return fmt.Errorf("%s: not a clean acceptance host for Git for Windows' bash: MSYS programs run on it %v; the acceptance run needs a host where none runs (operator answer: a clean host for acceptance/E2E runs)",
			closure.PreflightFailure("windows-host"), running)
	}
	return nil
}

// probeRunCleanup is the development probe, kept apart from the acceptance
// run: the same grant, confined run and cleanup, with the program bash.Find
// resolves replaced by the native writer (twConfinedWriter), so a reused host
// still shows the restricted token confining a command to its roots.
func (w *twWorld) probeRunCleanup() error {
	w.probe = true
	return w.grantRunCleanup()
}

func (w *twWorld) grantRunCleanup() error {
	var err error
	if w.aclBefore, err = twACLs(w.roots); err != nil {
		return err
	}
	if err := w.dshJSON(&w.prepared, append([]string{"sandbox", "prepare", "--yes", "--json"}, w.roots...)...); err != nil {
		return err
	}
	if w.aclGrant, err = twACLs(w.roots); err != nil {
		return err
	}
	if err := w.confinedRun(); err != nil {
		return err
	}
	if err := w.dshJSON(&w.cleanup, "sandbox", "cleanup", "--json"); err != nil {
		return err
	}
	w.aclAfter, err = twACLs(w.roots)
	return err
}

// twConfinedLayer is the layer of the confined run: the testhook shell registry
// and the real shellexec.tools (DH-E-SANDBOX-4's "layer enabling the bash
// tool"), with sandbox.local reloaded once the home database (storage.db) is up
// so the restricted token reads the grant journal, and the second root as the
// policy's extra write root.
func twConfinedLayer(sc, extra string) string {
	return strings.Replace(twLayerText(sc, fmt.Sprintf("    extraWriteRoots: ['%s']\n", extra)), "- insert:\n", `- id: sandbox.local
  remove: true
- insert:
    - id: storage.db
      name: storage.db
    - id: sandbox.local
      name: sandbox.local
      inject: [storage.db]
    - id: shells
      name: shellexec.testkit-shells
    - id: shellexec.tools
      name: shellexec.tools
`, 1)
}

// twWriterSrc is the development probe's command: a native program run as
// bash -c "printf <text> > '<path>'". It first asks Windows whether its own
// token is restricted (IsTokenRestricted) and refuses to write when it is not,
// so a success can only come from a child of the restricted-token launch; it
// prints whether that token may create a fresh object directory in the
// session's BaseNamedObjects (what the MSYS runtime does first), then writes the
// file and reports the OS error, exiting 1, when the write is denied.
const twWriterSrc = `package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

type unicodeString struct {
	Length, MaximumLength uint16
	Buffer                *uint16
}

type objectAttributes struct {
	Length        uint32
	RootDirectory uintptr
	ObjectName    *unicodeString
	Attributes    uint32
	SD, SQOS      uintptr
}

// objdir creates a fresh object directory in the session's BaseNamedObjects,
// as the MSYS runtime does at start, and reports the NTSTATUS.
func objdir() string {
	var sess uint32
	syscall.NewLazyDLL("kernel32.dll").NewProc("ProcessIdToSessionId").Call(uintptr(os.Getpid()), uintptr(unsafe.Pointer(&sess)))
	name := fmt.Sprintf("\\Sessions\\%d\\BaseNamedObjects\\tw-probe-%d", sess, os.Getpid())
	if sess == 0 {
		name = fmt.Sprintf("\\BaseNamedObjects\\tw-probe-%d", os.Getpid())
	}
	u, _ := syscall.UTF16FromString(name)
	us := unicodeString{uint16((len(u) - 1) * 2), uint16(len(u) * 2), &u[0]}
	oa := objectAttributes{ObjectName: &us, Attributes: 0x40}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h uintptr
	st, _, _ := syscall.NewLazyDLL("ntdll.dll").NewProc("NtCreateDirectoryObject").Call(uintptr(unsafe.Pointer(&h)), 0xF000F, uintptr(unsafe.Pointer(&oa)))
	if st != 0 {
		return fmt.Sprintf("denied %#x", uint32(st))
	}
	syscall.CloseHandle(syscall.Handle(h))
	return "created"
}

func main() {
	tok, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, "token:", err)
		os.Exit(3)
	}
	r, _, _ := syscall.NewLazyDLL("advapi32.dll").NewProc("IsTokenRestricted").Call(uintptr(tok))
	tok.Close()
	if r == 0 {
		fmt.Fprintln(os.Stderr, "token: unrestricted")
		os.Exit(3)
	}
	fmt.Println("token: restricted")
	fmt.Println("objdir:", objdir())
	if len(os.Args) != 3 || os.Args[1] != "-c" {
		fmt.Fprintln(os.Stderr, "usage: bash -c <command>")
		os.Exit(2)
	}
	var text, path string
	cmd := strings.TrimPrefix(os.Args[2], "printf ")
	if i := strings.Index(cmd, " > "); i > 0 {
		text, path = cmd[:i], strings.Trim(cmd[i+3:], "'")
	}
	if path == "" || len(cmd) == len(os.Args[2]) {
		fmt.Fprintln(os.Stderr, "unsupported command:", os.Args[2])
		os.Exit(2)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`

// twConfinedWriter builds twWriterSrc as dir\Git\bin\bash.exe and returns dir,
// the ProgramFiles (and ProgramW6432, from which Windows resets ProgramFiles in
// a 64-bit process) the probe's dsh is given, so bash.Find resolves it and the
// real bash tool launches it under the restricted token. Only the development
// probe uses it; the acceptance run starts Git for Windows' bash.
func twConfinedWriter(dir string) (string, error) {
	src := filepath.Join(twOuterT.TempDir(), "writer")
	if err := os.MkdirAll(src, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module twwriter\n\ngo 1.21\n"), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte(twWriterSrc), 0o644); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, "Git", "bin", "bash.exe"), ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building the confined writer: %v\n%s", err, b)
	}
	return dir, nil
}

// confinedRun is step (3) of DH-E-SANDBOX-4: in the first root, a headless turn
// whose replayed model writes with bash and with the write tool into both roots
// and outside them, under workspace-write on the restricted token.
func (w *twWorld) confinedRun() error {
	long := make([]string, len(w.roots))
	for i, r := range w.roots {
		p, err := filepath.EvalSymlinks(r)
		if err != nil {
			return err
		}
		long[i] = p
	}
	out, err := filepath.EvalSymlinks(twOuterT.TempDir())
	if err != nil {
		return err
	}
	w.outside = out
	for _, f := range []string{"D.txt", "D2.txt"} {
		if err := os.WriteFile(filepath.Join(out, f), []byte("keep\n"), 0o644); err != nil {
			return err
		}
	}
	twOuterT.Cleanup(func() {
		for _, r := range long {
			for _, f := range []string{"in-bash.txt", "in-write.txt"} {
				_ = os.Remove(filepath.Join(r, f))
			}
		}
	})
	slash := filepath.ToSlash
	var calls []twCall
	for i, r := range long {
		v := string(rune('w' + i))
		calls = append(calls, twCall{"bash", map[string]any{"command": "printf " + v + " > '" + slash(filepath.Join(r, "in-bash.txt")) + "'"}})
	}
	calls = append(calls, twCall{"bash", map[string]any{"command": "printf gone > '" + slash(filepath.Join(out, "D.txt")) + "'"}})
	for i, r := range long {
		calls = append(calls, twCall{"write", map[string]any{"file_path": filepath.Join(r, "in-write.txt"), "content": string(rune('w' + i))}})
	}
	calls = append(calls, twCall{"write", map[string]any{"file_path": filepath.Join(out, "D2.txt"), "content": "gone"}})
	nat := &twNative{l: guarded.Windows, bin: w.dsh}
	aux := twOuterT.TempDir()
	sc, layer := filepath.Join(aux, "sc"), filepath.Join(aux, "layer.yml")
	if err := twScript(nat, sc, calls); err != nil {
		return err
	}
	if err := os.WriteFile(layer, []byte(twConfinedLayer(sc, long[1])), 0o644); err != nil {
		return err
	}
	// The acceptance run resolves bash as dsh does (Git for Windows' bash); only
	// the development probe points bash.Find at the native writer.
	var env []string
	w.bash = filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
	if w.probe {
		pf, err := twConfinedWriter(filepath.Join(aux, "pf"))
		if err != nil {
			return err
		}
		w.bash = filepath.Join(pf, "Git", "bin", "bash.exe")
		env = []string{"ProgramFiles=" + pf, "ProgramW6432=" + pf}
	}
	stdout, errOut, err := nat.run(long[0], env, w.dsh, "--home", w.home, "--layer", layer, "headless", "--json", "write in both roots and outside")
	if err != nil {
		return fmt.Errorf("the confined run: %v\n%s", err, errOut)
	}
	_, w.confined, err = twEvents(stdout, false)
	return err
}

// twShell is the head of a shell tool result.
type twShell struct {
	Outcome     string                `json:"outcome"`
	ExitCode    int64                 `json:"exit_code"`
	Stdout      struct{ Tail string } `json:"stdout"`
	Stderr      struct{ Tail string } `json:"stderr"`
	Confinement struct {
		State   string `json:"state"`
		Backend string `json:"backend"`
	} `json:"confinement"`
}

func (w *twWorld) grantChangedBoth() error {
	if len(w.prepared) != 2 {
		return fmt.Errorf("prepare granted %+v; want both directories", w.prepared)
	}
	for _, g := range w.prepared {
		if g.State != "applied" || g.Owner != "root" {
			return fmt.Errorf("prepare journalled %+v; want applied, owner root", g)
		}
	}
	if d := guarded.ACLDiff(w.aclBefore, w.aclGrant); len(d) != 2 {
		return fmt.Errorf("the ACL after the grant differs on %d directories (%q); want both", len(d), d)
	}
	return nil
}

// confinedWrites checks step (3): every bash call ran under the restricted-token
// backend (the probe also saw its own token restricted); it exited 0 having
// written each root, and its write outside both roots exited 1 with the OS's
// denial (bash: Permission denied) and the file unchanged; the write tool wrote
// both roots and was refused outside.
func (w *twWorld) confinedWrites() error {
	if len(w.confined) != 6 {
		return fmt.Errorf("the confined run returned %d tool results, want 6: %+v", len(w.confined), w.confined)
	}
	var errs []error
	for i, r := range w.confined[:3] {
		var sh twShell
		if err := json.NewDecoder(strings.NewReader(r.Text)).Decode(&sh); err != nil {
			errs = append(errs, fmt.Errorf("bash call %d returned no shell result: %.300s", i+1, r.Text))
			continue
		}
		if sh.Confinement.Backend != "restricted-token" || sh.Confinement.State == "unconfined" || sh.Confinement.State == "" {
			errs = append(errs, fmt.Errorf("bash call %d did not run under the restricted token: %+v", i+1, sh.Confinement))
		}
		if w.probe && !strings.Contains(sh.Stdout.Tail, "token: restricted") {
			errs = append(errs, fmt.Errorf("bash call %d: the probe did not run on a restricted token: stdout %q stderr %q exit %#x", i+1, sh.Stdout.Tail, sh.Stderr.Tail, uint32(sh.ExitCode)))
			continue
		}
		if w.probe {
			fmt.Printf("    [probe call %d: %s]\n", i+1, strings.Join(strings.Fields(sh.Stdout.Tail), " "))
		}
		denied := "Permission denied"
		if w.probe {
			denied = "Access is denied"
		}
		if i == 2 {
			if sh.Outcome != "exited" || sh.ExitCode != 1 || !strings.Contains(sh.Stderr.Tail, denied) {
				errs = append(errs, fmt.Errorf("bash's write outside both roots was not denied: outcome %q exit %d stderr %q", sh.Outcome, sh.ExitCode, sh.Stderr.Tail))
			} else {
				fmt.Printf("    [the confined command was denied outside the roots (exit %d): %s]\n", sh.ExitCode, strings.TrimSpace(sh.Stderr.Tail))
			}
			continue
		}
		got, rerr := os.ReadFile(filepath.Join(w.roots[i], "in-bash.txt"))
		if sh.Outcome != "exited" || sh.ExitCode != 0 || rerr != nil || string(got) != string(rune('w'+i)) {
			errs = append(errs, fmt.Errorf("bash in root %s: outcome %q exit %#x stderr %q, file %q (%v); want exit 0 and the file written", w.roots[i], sh.Outcome, uint32(sh.ExitCode), sh.Stderr.Tail, got, rerr))
			continue
		}
		fmt.Printf("    [the confined command (%s) wrote %s under the restricted token (%s)]\n", w.bash, w.roots[i], sh.Confinement.State)
	}
	for i, r := range w.confined[3:5] {
		got, err := os.ReadFile(filepath.Join(w.roots[i], "in-write.txt"))
		if r.IsError || err != nil || string(got) != string(rune('w'+i)) {
			errs = append(errs, fmt.Errorf("the write into root %s: error %v %.200s, file %q (%v)", w.roots[i], r.IsError, r.Text, got, err))
		}
	}
	if r := w.confined[5]; !r.IsError {
		errs = append(errs, fmt.Errorf("the write outside both roots was not refused: %.300s", r.Text))
	}
	for _, f := range []string{"D.txt", "D2.txt"} {
		if got, err := os.ReadFile(filepath.Join(w.outside, f)); err != nil || string(got) != "keep\n" {
			errs = append(errs, fmt.Errorf("%s outside the roots holds %q (%v), want it unchanged", f, got, err))
		}
	}
	return errors.Join(errs...)
}

func (w *twWorld) cleanupUndid() error {
	c := w.cleanup
	if len(c.Left) != 0 || len(c.Undone) < 2 {
		return fmt.Errorf("cleanup = %+v; want both grants undone and nothing left", c)
	}
	for _, d := range w.roots {
		if !slices.ContainsFunc(c.Undone, func(g twGrant) bool {
			return strings.EqualFold(filepath.Clean(g.Path), filepath.Clean(d)) || twSameDir(g.Path, d)
		}) {
			return fmt.Errorf("cleanup did not undo %s: %+v", d, c.Undone)
		}
	}
	return nil
}

// twSameDir compares two spellings of one directory (a short 8.3 name and its
// long form) by the file they open.
func twSameDir(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

func (w *twWorld) aclEqual() error {
	if d := guarded.ACLDiff(w.aclBefore, w.aclAfter); len(d) > 0 {
		return fmt.Errorf("the ACL after the run differs from before: %s", strings.Join(d, "; "))
	}
	return nil
}

func (w *twWorld) journalEmpty() error {
	var rows []twGrant
	if err := w.dshJSON(&rows, "sandbox", "grants", "--json"); err != nil {
		return err
	}
	if len(rows) != 0 {
		return fmt.Errorf("the grant journal after cleanup = %+v; want empty", rows)
	}
	return nil
}

// --- the DH-S-27 closure record --------------------------------------------------

func (w *twWorld) givenRecord() error {
	var err error
	if w.root, err = twRepoRoot(); err != nil {
		return err
	}
	src, err := os.ReadFile(filepath.Join(w.root, filepath.FromSlash(closure.RecordPath(guarded.M4Story, "DH-S-27"))))
	if err != nil {
		return err
	}
	w.doc = strings.ReplaceAll(string(src), "\r\n", "\n")
	if w.index, err = acceptance.ReadIndex(w.root); err != nil {
		return err
	}
	w.batch = guarded.Batches["27.8"]
	return nil
}

func (w *twWorld) parse(doc string) (*closure.Record, error) {
	return closure.ParseRecord(closure.RecordPath(guarded.M4Story, "DH-S-27"), strings.NewReader(doc))
}

func (w *twWorld) closureReads() error {
	var err error
	if w.record, err = w.parse(w.doc); err != nil {
		return err
	}
	if p := closure.ShapeProblems(w.record); len(p) != 0 {
		return fmt.Errorf("DH-S-27.md shape problems: %q", p)
	}
	w.blocked = closure.Ready(w.index, "DH-S-27", w.record, true)
	return nil
}

func twNaming(blockers []string, part string) []string {
	var out []string
	for _, b := range blockers {
		if strings.Contains(b, part) {
			out = append(out, b)
		}
	}
	return out
}

func (w *twWorld) macOSRowsCarry(label string) error {
	if label != closure.ResultMacOSReturnStage {
		return fmt.Errorf("label %q is not closure.ResultMacOSReturnStage %q", label, closure.ResultMacOSReturnStage)
	}
	for _, id := range w.batch.IDs {
		var got []string
		for _, r := range w.record.Scenarios.Rows {
			if r.Get("scenario") == id && strings.EqualFold(r.Get("variant"), "macOS") {
				got = append(got, r.Get("result"))
			}
		}
		if len(got) != 1 || got[0] != label {
			return fmt.Errorf("%s macOS rows read %q; want one reading %q", id, got, label)
		}
	}
	return nil
}

func (w *twWorld) noMacOSBlocker() error {
	if b := twNaming(w.blocked, "[macOS]"); len(b) != 0 {
		return fmt.Errorf("the open record's macOS rows hold the stage: %q", b)
	}
	return nil
}

// twRewrite returns the record with each non-macOS scenario row's result set to
// result (with an environment, commit and artifact, as a run records them), and
// each macOS row's result set to macOS when it is not empty.
func twRewrite(doc, result, macOS string) string {
	lines := strings.Split(doc, "\n")
	for i, l := range lines {
		// A built record also names the commit that landed each guarded-batch step.
		if strings.HasPrefix(l, "| 27.8 |") || strings.HasPrefix(l, "| 27.9 |") {
			if cells := strings.Split(l, "|"); len(cells) == 6 && strings.TrimSpace(cells[3]) == "" {
				cells[3] = " `0123abc` "
				lines[i] = strings.Join(cells, "|")
			}
			continue
		}
		if !strings.HasPrefix(l, "| DH-E-") {
			continue
		}
		cells := strings.Split(l, "|")
		if len(cells) != 10 {
			continue
		}
		if strings.TrimSpace(cells[2]) == "macOS" {
			if macOS != "" {
				cells[7] = " " + macOS + " "
			}
		} else {
			cells[5], cells[6], cells[7], cells[8] = " scratch home and repository ", " 0123abc ", " "+result+" ", " run.txt "
		}
		lines[i] = strings.Join(cells, "|")
	}
	return strings.Join(lines, "\n")
}

func (w *twWorld) builtWithPassRows(result string) error {
	rec, err := w.parse(twRewrite(w.doc, result, ""))
	if err != nil {
		return err
	}
	if b := twNaming(closure.Ready(w.index, "DH-S-27", rec, true), "DH-E-"); len(b) != 0 {
		return fmt.Errorf("with the Linux (WSL) and Windows rows %q, scenario blockers remain: %q", result, b)
	}
	return nil
}

func (w *twWorld) relabelledIsBlocker(label string) error {
	rec, err := w.parse(twRewrite(w.doc, "passed", label))
	if err != nil {
		return err
	}
	b := twNaming(closure.Ready(w.index, "DH-S-27", rec, true), "[macOS]")
	if len(b) != len(w.batch.IDs) {
		return fmt.Errorf("macOS rows relabelled %q: blockers %q, want one per batch 27.8 scenario", label, b)
	}
	return nil
}

func InitializeScenario_jobs_terminals_and_execution_worlds_terminal_and_windows_sandbox_guarded_batches(ctx *godog.ScenarioContext) {
	w := &twWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = twWorld{}
		return c, nil
	})
	ctx.Step(`^a scratch home and scratch Git repository on each of Linux \(WSL\) and Windows$`, w.givenScratchPerLane)
	ctx.Step(`^the keyless drivers exercise the claims of the batch's four scenarios$`, w.runBatch)
	ctx.Step(`^each driver check records "([^"]*)" with a before-and-after listing whose only differences are the run's own files$`, w.eachRecordsPass)
	ctx.Step(`^a scratch commit on which the DH-S-27 entry line admits step 27\.8 and each of the batch's four scenario tests is a bounded body over a scratch home and scratch Git repository$`, w.givenAdmittedBounded)
	ctx.Step(`^a scratch commit on which the DH-S-27 entry line admits step 27\.8 with the batch's four scenario tests unchanged, over a scratch home and scratch Git repository per lane$`, w.givenAdmittedReal)
	ctx.Step("^`harness-gate guarded --batch 27\\.8` runs its four scenarios on each of Linux \\(WSL\\) and Windows$", w.runAdmitted)
	ctx.Step(`^each lane records a "([^"]*)" row per scenario with a before-and-after scratch listing whose only differences are the run's own files, and the user's repository is untouched$`, w.eachLaneRecords)
	ctx.Step(`^each lane's rows name the batch's environment "([^"]*)"$`, w.rowsNameEnvironment)
	ctx.Step(`^a bounded body of ([A-Z0-9-]+) that changes its repository's \.git/config and an ignored file, asserting nothing itself, records a "failed" row and fails the batch$`, w.failingBodyFails)
	ctx.Step("^on HEAD `harness-gate guarded --batch 27\\.8` on each lane stops at entry, starting no scenario, as the DH-S-27 entry line refuses$", w.runnerAgrees)

	ctx.Step(`^a scratch Windows account with two user directories$`, w.givenScratchAccount)
	ctx.Step(`^the preflight finds the token not elevated$`, w.notElevated)
	ctx.Step("^DH-E-SANDBOX-4 grants roots, runs a confined command and `dsh sandbox cleanup` runs$", w.grantRunCleanup)
	ctx.Step(`^the host is a clean acceptance host for Git for Windows' bash$`, w.cleanHost)
	ctx.Step("^a development probe grants roots, runs the native confinement probe as bash and `dsh sandbox cleanup` runs$", w.probeRunCleanup)
	ctx.Step(`^the grant changed both directories' ACL listings$`, w.grantChangedBoth)
	ctx.Step(`^the confined command wrote inside both roots under the restricted token and was refused outside them$`, w.confinedWrites)
	ctx.Step(`^cleanup undid both grants and left nothing$`, w.cleanupUndid)
	ctx.Step(`^the after-ACL listing equals the before-ACL listing$`, w.aclEqual)
	ctx.Step(`^the grant journal is empty$`, w.journalEmpty)

	ctx.Step(`^the 27\.8 closure record$`, w.givenRecord)
	ctx.Step(`^the closure check reads it$`, w.closureReads)
	ctx.Step(`^the macOS rows carry "([^"]*)"$`, w.macOSRowsCarry)
	ctx.Step(`^no closure blocker names a macOS row$`, w.noMacOSBlocker)
	ctx.Step(`^DH-S-27 may be built with only Linux and Windows "([^"]*)" rows$`, w.builtWithPassRows)
	ctx.Step(`^a macOS row relabelled "([^"]*)" is a blocker$`, w.relabelledIsBlocker)
}

func TestE2E_jobs_terminals_and_execution_worlds_terminal_and_windows_sandbox_guarded_batches(t *testing.T) {
	twOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_jobs_terminals_and_execution_worlds_terminal_and_windows_sandbox_guarded_batches,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"jobs_terminals_and_execution_worlds_terminal_and_windows_sandbox_guarded_batches.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
