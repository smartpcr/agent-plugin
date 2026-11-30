package headless

import (
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
)

// Args are the parsed words of `dsh headless` (app-cli.md §6.2.2).
type Args struct {
	JSON        bool
	Session     string
	AgentPreset string
	// Reasoning is auto, show or hide: where the model's reasoning is written.
	Reasoning string
	// ApprovalPolicy is ask or never; "" keeps the session's policy.
	ApprovalPolicy string
	// Command is the "/name input" line of --command, run through the command
	// registry instead of a task; "" for a task.
	Command string
	// Task is the joined task words; Stdin is set when the task is read from
	// standard input ("-" or no task word).
	Task  string
	Stdin bool
	// Replay is the scenario directory of --replay: the run plays its recorded
	// session keylessly instead of a task (replay.go).
	Replay string
	// ReplayMode, ReplayRequests and ReplayWorkspace are the --replay-mode,
	// --replay-requests and --replay-workspace options of a --replay run, used by
	// the dsh-replay front: llm.replay's mode (replay or refresh; "" is replay),
	// the directory its requests are written to, and the directory the session
	// works in (absent or empty; kept after the run) instead of a temporary copy.
	ReplayMode, ReplayRequests, ReplayWorkspace string
	// Attach are the files of the repeatable --attach, in order: images sent
	// with the task, or with a --replay scenario's input (attach.go).
	Attach []string
}

// valued are the flags that take a value.
var valued = map[string]bool{
	"--session": true, "--agent-preset": true, "--reasoning": true, "--approval-policy": true,
	"--permission-mode": true, "--add-dir": true, "--command": true, "--replay": true,
	"--replay-mode": true, "--replay-requests": true, "--replay-workspace": true, "--attach": true,
}

// Parse reads the app words. A flag's value is the next word or follows "=";
// "--" ends the flags. A usage error is status 64.
func Parse(words []string) (Args, error) {
	a := Args{Reasoning: "auto"}
	var task []string
	flags := true
	for i := 0; i < len(words); i++ {
		w := words[i]
		if !flags || !strings.HasPrefix(w, "--") || w == "-" {
			task = append(task, w)
			continue
		}
		if w == "--" {
			flags = false
			continue
		}
		name, value, inline := strings.Cut(w, "=")
		if name == "--json" {
			if inline {
				return Args{}, output.Usagef("--json takes no value")
			}
			a.JSON = true
			continue
		}
		if !valued[name] {
			return Args{}, output.Usagef("unknown flag %s", name)
		}
		if !inline {
			if i+1 >= len(words) {
				return Args{}, output.Usagef("%s needs a value", name)
			}
			i++
			value = words[i]
		}
		switch name {
		case "--session":
			a.Session = value
		case "--agent-preset":
			a.AgentPreset = value
		case "--reasoning":
			if value != "auto" && value != "show" && value != "hide" {
				return Args{}, output.Usagef("--reasoning is auto, show or hide, not %q", value)
			}
			a.Reasoning = value
		case "--approval-policy":
			if value != "ask" && value != "never" {
				return Args{}, output.Usagef("--approval-policy is ask or never, not %q", value)
			}
			a.ApprovalPolicy = value
		case "--command":
			if !strings.HasPrefix(strings.TrimSpace(value), "/") {
				return Args{}, output.Usagef(`--command is "/name input", not %q`, value)
			}
			a.Command = value
		case "--replay":
			if strings.TrimSpace(value) == "" {
				return Args{}, output.Usagef("--replay needs a scenario directory")
			}
			a.Replay = value
		case "--attach":
			if strings.TrimSpace(value) == "" {
				return Args{}, output.Usagef("--attach needs a file")
			}
			a.Attach = append(a.Attach, value)
		case "--replay-mode":
			if value != "replay" && value != "refresh" {
				return Args{}, output.Usagef("--replay-mode is replay or refresh, not %q", value)
			}
			a.ReplayMode = value
		case "--replay-requests", "--replay-workspace":
			if strings.TrimSpace(value) == "" {
				return Args{}, output.Usagef("%s needs a directory", name)
			}
			if name == "--replay-requests" {
				a.ReplayRequests = value
			} else {
				a.ReplayWorkspace = value
			}
		default:
			// --permission-mode and --add-dir need A17's preset table and A10's
			// per-session roots, which this build's headless profile does not
			// mount yet: refused rather than ignored.
			return Args{}, output.Usagef("%s is not supported by this build", name)
		}
	}
	// A resumed session keeps its recorded preset (app-cli.md: --agent-preset
	// is the preset of a fresh run), so the pair is refused rather than ignored.
	if a.Session != "" && a.AgentPreset != "" {
		return Args{}, output.Usagef("--agent-preset applies to a fresh run, not --session")
	}
	if a.Replay == "" && (a.ReplayMode != "" || a.ReplayRequests != "" || a.ReplayWorkspace != "") {
		return Args{}, output.Usagef("--replay-mode, --replay-requests and --replay-workspace apply to --replay")
	}
	// --replay sends the scenario's own input in a fresh session: a session, a
	// command or task words would be a second, unrecorded input.
	if a.Replay != "" {
		switch {
		case a.Session != "":
			return Args{}, output.Usagef("--replay runs a fresh session, not --session")
		case a.Command != "":
			return Args{}, output.Usagef("--replay sends the scenario's input, not --command")
		case len(task) > 0:
			return Args{}, output.Usagef("--replay sends the scenario's input: give no task words")
		}
		return a, nil
	}
	if a.Command != "" {
		if len(a.Attach) > 0 {
			return Args{}, output.Usagef("--attach goes with a task, not --command")
		}
		if len(task) > 0 {
			return Args{}, output.Usagef("--command runs instead of a task: give no task words")
		}
		return a, nil
	}
	if len(task) == 0 || (len(task) == 1 && task[0] == "-") {
		a.Stdin = true
		return a, nil
	}
	a.Task = strings.Join(task, " ")
	return a, nil
}
