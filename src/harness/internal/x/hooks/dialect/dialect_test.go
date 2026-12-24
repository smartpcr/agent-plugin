package dialect_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks/dialect"
)

func parse(t *testing.T, d dialect.Dialect, file string) dialect.File {
	t.Helper()
	f, err := dialect.Parse(d, []byte(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// Matchers select as tabled in x-hooks-mods-terminal.md section 6.2.
//
//dsh:test DH-T-XHOOKS-5
func TestMatchers(t *testing.T) {
	tool := func(name string) dialect.Event { return dialect.Event{Name: dialect.PreToolUse, Tool: name} }
	for _, c := range []struct {
		name    string
		d       dialect.Dialect
		matcher string
		ev      dialect.Event
		want    bool
	}{
		{"empty selects all", dialect.Codex, "", tool("bash"), true},
		{"star selects all", dialect.ClaudeCode, "*", tool("bash"), true},
		{"claude literal is the whole name", dialect.ClaudeCode, "Edit", tool("NotebookEdit"), false},
		{"claude literal by alias", dialect.ClaudeCode, "Write|Bash", tool("bash"), true},
		{"claude literal by own name", dialect.ClaudeCode, "bash", tool("bash"), true},
		{"claude list with commas", dialect.ClaudeCode, "Read, Bash", tool("bash"), true},
		{"claude pattern", dialect.ClaudeCode, "mcp__.*__write.*", tool("mcp__fs__write_file"), true},
		{"claude pattern by alias", dialect.ClaudeCode, "^Ba", tool("bash"), true},
		{"codex is always a pattern", dialect.Codex, "edit", tool("notebook_edit"), true},
		{"codex has no alias", dialect.Codex, "^Bash$", tool("bash"), false},
		{"session source", dialect.ClaudeCode, "resume", dialect.Event{Name: dialect.SessionStart, Source: "startup"}, false},
		{"provider", dialect.Codex, "^local$", dialect.Event{Name: dialect.SubagentStop, AgentType: "local"}, true},
		{"stop has no subject", dialect.ClaudeCode, "Bash", dialect.Event{Name: dialect.Stop}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _ := json.Marshal(c.matcher)
			f := parse(t, c.d, `{"hooks":{"`+c.ev.Name+`":[{"matcher":`+string(m)+`,"hooks":[{"type":"command","command":"x"}]}]}}`)
			if got := len(f.Select(c.d, c.ev, dialect.Aliases())) == 1; got != c.want {
				t.Errorf("selected %v, want %v", got, c.want)
			}
		})
	}
}

// What cannot run is listed, not dropped, and a rule that cannot be judged is
// selected as broken.
//
//dsh:test DH-T-XHOOKS-5
func TestParseListsWhatItDoesNotRun(t *testing.T) {
	f := parse(t, dialect.ClaudeCode, `{"model":"x","hooks":{
		"PreCompact":[{"hooks":[{"type":"command","command":"x"}]}],
		"PreToolUse":[
			{"matcher":"Bash","hooks":[
				{"type":"http","url":"http://x"},
				{"type":"command","command":"later","async":true},
				{"type":"command","command":"node","args":["a b.js"],"timeout":1.5,"if":"Bash(git *)"},
				{"type":"command","command":"dir","shell":"powershell"}]},
			{"matcher":"^(?!Bash)","hooks":[{"type":"command","command":"guard"}]}]}}`)
	if want := []string{"PreCompact", `PreToolUse[0].hooks[0]: a "http" handler`, "PreToolUse[0].hooks[1]: an asynchronous handler"}; !slices.Equal(f.Unsupported, want) {
		t.Errorf("unsupported %q", f.Unsupported)
	}
	if d := strings.Join(f.Diagnostics, "\n"); len(f.Diagnostics) != 2 || !strings.Contains(d, "hooks[2]: if has no effect") || !strings.Contains(d, "RE2") {
		t.Errorf("diagnostics %q", f.Diagnostics)
	}
	got := f.Select(dialect.ClaudeCode, dialect.Event{Name: dialect.PreToolUse, Tool: "bash"}, dialect.Aliases())
	if len(got) != 3 || got[0].Args[0] != "a b.js" || got[0].Timeout != 1500*time.Millisecond || got[1].Shell != "powershell" || got[2].Broken == "" {
		t.Errorf("selected %+v", got)
	}
	for _, bad := range []string{`{`, `{"hooks":[]}`, `{"hooks":{"Stop":{"hooks":1}}}`} {
		if _, err := dialect.Parse(dialect.Codex, []byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// Each dialect frames and names as its product does.
func TestEncode(t *testing.T) {
	ev := dialect.Event{Name: dialect.PreToolUse, Session: "s", Cwd: "/w", Turn: 2, Tool: "bash", CallID: "c", Input: json.RawMessage(`{"command":"a<b"}`)}
	for d, want := range map[dialect.Dialect]string{
		dialect.ClaudeCode: `{"session_id":"s","transcript_path":"","cwd":"/w","hook_event_name":"PreToolUse","turn_id":"2","tool_name":"Bash","tool_input":{"command":"a<b"},"tool_use_id":"c"}` + "\n",
		dialect.Codex:      `{"session_id":"s","transcript_path":"","cwd":"/w","hook_event_name":"PreToolUse","turn_id":"2","tool_name":"bash","tool_input":{"command":"a<b"},"tool_use_id":"c"}`,
	} {
		if got, err := d.Encode(ev, dialect.Aliases()); err != nil || string(got) != want {
			t.Errorf("%s: %s, %v", d, got, err)
		}
	}
}
