//go:build scenario

package scenarios

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// xhooksEvents numbers "type payload" lines as a session's log.
func xhooksEvents(lines ...string) []protocol.Event {
	var out []protocol.Event
	for i, l := range lines {
		typ, data, _ := strings.Cut(l, " ")
		out = append(out, protocol.Event{Seq: int64(i), Type: typ, Data: json.RawMessage(data)})
	}
	return out
}

// A call is found by the arguments string the log stores.
func TestXhooksCallReadsTheLoggedArguments(t *testing.T) {
	evs := xhooksEvents(
		`tool/call {"call_id":"a","name":"bash","arguments":"{\"command\": \"echo one\"}"}`,
		`tool/result {"call_id":"a","is_error":false,"content":[{"kind":"text","text":{"text":"one"}}]}`,
		`tool/call {"call_id":"b","name":"bash","arguments":"{\"command\": \"echo two\"}"}`,
		`tool/result {"call_id":"b","is_error":true,"content":[{"kind":"text","text":{"text":"refused"}}]}`)
	args, _, failed := xhooksCall(t, evs, "two")
	if args != `{"command": "echo two"}` || !failed {
		t.Errorf("args %s, failed %v", args, failed)
	}
}

// Each Stop run needs its own denial and continuation, and the cap ends them.
func TestXhooksStopRuns(t *testing.T) {
	var good []string
	for i := range xhooksStops {
		good = append(good,
			fmt.Sprintf(`hook/invoked {"run":"s%d","point":"Stop"}`, i),
			fmt.Sprintf(`hook/result {"run":"s%d","decision":"deny","exitCode":2}`, i),
			`user/message {"message":"`+xhooksAgain+`"}`, `assistant/message {}`)
	}
	other := []string{`hook/invoked {"run":"p","point":"PreToolUse"}`, `hook/result {"run":"p","decision":"none","exitCode":0}`, `assistant/message {}`}
	for name, c := range map[string]struct {
		lines []string
		ok    bool
	}{
		"as specified":         {slices.Concat(other, good), true},
		"one too few":          {good[4:], false},
		"asked after the cap":  {slices.Concat(good, good[:2]), false},
		"a run without result": {slices.Concat(good[:1], good[2:]), false},
		"another run's result": {slices.Concat(good[:1], other[1:2], good[2:]), false},
		"allowed":              {slices.Concat(good[:9], []string{`hook/result {"run":"s2","decision":"none","exitCode":0}`}, good[10:]), false},
		"not continued":        {good[:11], false},
	} {
		if err := xhooksStopRuns(xhooksEvents(c.lines...)); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The hook's line must be in a user message of the request, beside the prompt.
func TestXhooksSent(t *testing.T) {
	user := func(role, text string) string {
		return fmt.Sprintf(`{"role":%q,"blocks":[{"text":{"text":%q}}]}`, role, text)
	}
	for name, c := range map[string]struct {
		request string
		ok      bool
	}{
		"both":           {`{"messages":[` + user("user", xhooksPrompt) + `,` + user("user", xhooksContext) + `]}`, true},
		"no hook line":   {`{"messages":[` + user("user", xhooksPrompt) + `]}`, false},
		"another's line": {`{"messages":[` + user("user", xhooksPrompt) + `,` + user("system", xhooksContext) + `]}`, false},
	} {
		if err := xhooksSent(c.request); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// That no process is found means the hook ended only when both of its processes
// were found before and every look at the host succeeded.
func TestXhooksWatch(t *testing.T) {
	const marker = "beat-A1"
	host := func(cmdlines map[string]string) string {
		proc := t.TempDir()
		for id, line := range cmdlines {
			if err := os.MkdirAll(filepath.Join(proc, id), 0o700); err != nil {
				t.Fatal(err)
			}
			if line == "" {
				continue // the process ended between the listing and the read
			}
			if err := os.WriteFile(filepath.Join(proc, id, "cmdline"), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return proc
	}
	unreadable := host(map[string]string{"1": "init", "2": ""})
	if err := os.Mkdir(filepath.Join(unreadable, "2", "cmdline"), 0o700); err != nil {
		t.Fatal(err)
	}
	both := host(map[string]string{"1": "init", "7": "bash\x00-c\x00>>" + marker + "-hook", "8": "bash >>" + marker + "-child", "9": ""})
	ended := host(map[string]string{"1": "init", "9": "bash >>beat-OTHER-child", "10": "", "self": "x"})
	for name, c := range map[string]struct{ during, after, want string }{
		"both ended":            {both, ended, ""},
		"one still runs":        {both, host(map[string]string{"8": marker}), "still runs"},
		"never seen":            {ended, ended, "cannot be told"},
		"only one seen":         {host(map[string]string{"7": marker}), ended, "cannot be told"},
		"no process listing":    {both, filepath.Join(ended, "missing"), "cannot be told"},
		"an empty listing":      {both, t.TempDir(), "cannot be told"},
		"an unreadable process": {both, unreadable, "cannot be told"},
		"one failed look":       {unreadable, ended, "cannot be told"},
	} {
		w := &xhooksWatch{proc: c.during, marker: marker, stop: func() {}}
		w.look()
		w.proc = c.after
		if err := w.gone(time.Millisecond); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// The sleeping hook's own script is seen on this host with its child, and gone
// once it is told to stop.
func TestXhooksWatchSeesTheSleepingHook(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only the Linux check looks for command lines")
	}
	marker, ws := "beat-"+rand.Text(), t.TempDir()
	w := xhooksWatchFor(t, marker)
	cmd := exec.CommandContext(t.Context(), "bash", "-c", xhooksScriptsFor("linux", marker).tool)
	cmd.Dir, cmd.Stdin = ws, strings.NewReader(xhooksSleeper)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Halting ends the hook and its child, which the kill alone would leave.
	t.Cleanup(func() {
		xhooksHalt(t, ws, marker)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	seen := pollUntil(20*time.Second, 50*time.Millisecond, func() bool {
		ids, _ := xhooksRunning("/proc", marker)
		return len(ids) >= 2
	})
	w.stop()
	w.look()
	if err := w.gone(time.Millisecond); !seen || err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Errorf("while the hook runs: seen %v, %v", seen, err)
	}
	xhooksHalt(t, ws, marker)
	if err := cmd.Wait(); err != nil {
		t.Error(err)
	}
	if err := w.gone(20 * time.Second); err != nil {
		t.Error(err)
	}
}

// Only a ralph call refused in the turn that took the scheduled message counts: not
// one of the person's own turn, of another tool, or of a turn still running.
func TestXhooksScheduledDenial(t *testing.T) {
	const start, end = `turn/start {"turn":1}`, `turn/end {"turn":1}`
	message := func(kind string) string {
		return `user/message {"message":{"id":"m-` + kind + `","role":"user","source":{"kind":"` + kind + `"}}}`
	}
	call := func(tool, result string, isErr bool) []string {
		return []string{`tool/call {"call_id":"` + tool + `","name":"` + tool + `","arguments":"{}"}`,
			fmt.Sprintf(`tool/result {"call_id":%q,"is_error":%t,"content":[{"kind":"text","text":{"text":%q}}]}`, tool, isErr, result)}
	}
	turn := func(kind string, calls []string) []string {
		return slices.Concat([]string{start, message(kind)}, calls, []string{end})
	}
	denied := call("ralph", "ralph/denied: only a person starts a run", true)
	for name, c := range map[string]struct {
		lines []string
		ok    bool
	}{
		"as specified":                  {turn("schedule", denied), true},
		"after a turn without the call": {slices.Concat(turn("schedule", nil), turn("schedule", denied)), true},
		"in the person's turn":          {slices.Concat(turn("user", denied), turn("schedule", nil)), false},
		"a person's message in it":      {slices.Concat([]string{start, message("user"), message("schedule")}, denied, []string{end}), false},
		"another tool says it":          {turn("schedule", call("bash", "ralph/denied", true)), false},
		"ralph answered it":             {turn("schedule", call("ralph", "ralph/denied", false)), false},
		"another refusal":               {turn("schedule", call("ralph", "approval/unavailable", true)), false},
		"still running":                 {turn("schedule", denied)[:3], false},
	} {
		if got := xhooks2ScheduledDenial(t, xhooksEvents(c.lines...)); (got != nil) != c.ok {
			t.Errorf("%s: found %+v, want one %v", name, got, c.ok)
		}
	}
}

func TestXhooksRalphBudget(t *testing.T) {
	for args, ok := range map[string]bool{`{"objective":"x","maxRounds":3}`: true, `{"objective":"x","maxRounds":2}`: false,
		`{"objective":"x"}`: false, `{"maxRounds":64}`: false, `not json`: false} {
		if err := xhooks2Budget(json.RawMessage(args), 3); (err == nil) != ok {
			t.Errorf("%s: %v, want accepted %v", args, err, ok)
		}
	}
}

// Claude may fail to start only because the OAR release refuses its permission mode.
func TestOARModeRefused(t *testing.T) {
	const pre = "the OAR run, outside the sandbox, failed: "
	for diagnostic, ok := range map[string]bool{pre + "start failed (permission-mode-refused)": true, pre + "start failed (startup)": false,
		pre + "start failed (authentication)": false, pre + "turn failed (permission-mode-refused)": false} {
		if oarModeRefused("start-failed", diagnostic) != ok {
			t.Errorf("%s: want accepted %v", diagnostic, ok)
		}
	}
	if oarModeRefused("error", pre+"start failed (permission-mode-refused)") {
		t.Error("a run that started was accepted")
	}
}
