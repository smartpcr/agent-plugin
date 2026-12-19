package builtin_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
)

// DH-T-CONTEXT-7 (25.1) and 25.3: a release dsh whose layer adds
// context.clock and compact.basic to the standard preset mounts both beside
// context.instructions (they inject its request pipeline), and the step's
// request carries the clock's reading. No zone is configured or sent by the
// carrier, so the reading says the zone is unknown rather than using the
// host's; the terminal location is not added.
func TestReleaseClockAndCompactionMountInThePreset(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "README.md"), "no instructions here\n")
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	layer := replayLayer(t, root, replayScenario(t, root), req)
	text, err := os.ReadFile(layer)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, layer, string(text)+fmt.Sprintf("      %s: {}\n      %s: {}\n", builtin.ClockName, builtin.CompactName))
	code, out := headlessRun(t, workdir, layer, releaseHome(root), "hello")
	if code != 0 || strings.Contains(out, "agentpreset/") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	r := readRequest(t, req)
	if !strings.Contains(r, "The current time is") || !strings.Contains(r, "time zone is unknown") {
		t.Fatalf("the request lacks the clock's reading:\n%s", r)
	}
	if strings.Contains(r, "tmux") {
		t.Fatalf("the request carries a terminal location:\n%s", r)
	}
}

// DH-T-CONTEXT-10 through the installed pipeline (25.2): a release dsh whose
// layer adds context.sessionref resolves a `dsh-session:<id>` mention of an
// earlier session in the same home by reading it through session/query as the
// headless CLI's principal, so the request carries that session's reply; a
// mention of a session the store does not hold rejects the step with
// sessionref/not-visible before any model call.
func TestReleaseSessionMentionResolvesUnderThePrincipal(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "README.md"), "no instructions here\n")
	run := func(name, prompt string) (int, string, string) {
		dir := filepath.Join(root, name)
		req := filepath.Join(dir, "requests")
		writeFile(t, filepath.Join(req, ".keep"), "")
		layer := replayLayer(t, dir, replayScenario(t, dir), req)
		text, err := os.ReadFile(layer)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, layer, string(text)+fmt.Sprintf("      %s: {}\n", builtin.SessionRefName))
		code, out := headlessRun(t, workdir, layer, releaseHome(root), prompt)
		return code, out, req
	}
	code, out, _ := run("first", "hello")
	if code != 0 {
		t.Fatalf("first run: exit %d:\n%s", code, out)
	}
	cited := resultSession(t, out)
	code, out, req := run("cite", "compare with dsh-session:"+cited)
	if code != 0 {
		t.Fatalf("citing run: exit %d:\n%s", code, out)
	}
	if r := readRequest(t, req); !strings.Contains(r, "session_reference") || !strings.Contains(r, "noted") {
		t.Fatalf("the request lacks the cited session's snapshot:\n%s", r)
	}
	code, out, req = run("refused", "compare with dsh-session:s-missing")
	if code == 0 || !strings.Contains(out, "sessionref/not-visible") {
		t.Fatalf("missing session: exit %d:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(req, "000.json")); err == nil {
		t.Fatal("a refused mention reached the model")
	}
}

// DH-T-CONTEXT-24 through the installed pipeline (49.6): a release dsh whose
// layer adds compact.recall to the standard preset declares history_read and
// history_search to the model, and a replayed history_search call runs through
// the tool pipeline over the caller's own session, which no compaction has
// replaced yet, so its result is no matches.
func TestReleaseRecallToolsMountInThePreset(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "README.md"), "no instructions here\n")
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	sc := replayScenario(t, root)
	writeFile(t, filepath.Join(sc, "session.jsonl"),
		`{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}`+"\n"+
			`{"seq":0,"time":"<time>","type":"assistant/message","pv":4,"op":1,"data":"{\"message\":{\"blocks\":[{\"kind\":\"tool_use\",\"tool_use\":{\"id\":\"<call:1>\",\"name\":\"history_search\",\"args\":{\"query\":\"walrus\"}}}],\"id\":\"<msg:1>\",\"role\":\"assistant\"},\"request_digest\":\"<digest:1>\",\"served_by\":\"replay\"}"}`+"\n"+
			`{"seq":1,"time":"<time>","type":"assistant/message","pv":4,"op":1,"data":"{\"message\":{\"blocks\":[{\"kind\":\"text\",\"text\":{\"text\":\"noted\"}}],\"id\":\"<msg:2>\",\"role\":\"assistant\"},\"request_digest\":\"<digest:2>\",\"served_by\":\"replay\"}"}`+"\n")
	layer := replayLayer(t, root, sc, req)
	text, err := os.ReadFile(layer)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, layer, string(text)+fmt.Sprintf("      %s: {}\n", builtin.RecallName))
	code, out := headlessRun(t, workdir, layer, releaseHome(root), "hello")
	if code != 0 || strings.Contains(out, "agentpreset/") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if r := readRequest(t, req); !strings.Contains(r, `"history_read"`) || !strings.Contains(r, `"history_search"`) {
		t.Fatalf("the request does not declare the recall tools:\n%s", r)
	}
	b, err := os.ReadFile(filepath.Join(req, "001.json"))
	if err != nil {
		t.Fatal(err)
	}
	if r := string(b); !strings.Contains(r, "(no matches)") {
		t.Fatalf("the second request lacks history_search's result:\n%s", r)
	}
}
