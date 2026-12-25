// Package dialect knows the two hook file formats x/hooks reads, Claude Code's and
// Codex's (DH-D-XHOOKS-2): which entries of a file can run, which events they match,
// and the JSON object a hook is given on standard input. It starts no process and
// reads no file.
package dialect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Dialect names a hook file format.
type Dialect string

// The dialects.
const (
	ClaudeCode Dialect = "claude-code"
	Codex      Dialect = "codex"
)

// Valid reports whether d is a dialect this package reads.
func (d Dialect) Valid() bool { return d == ClaudeCode || d == Codex }

// The events this harness fires, by their name in a file.
const (
	SessionStart       = "SessionStart"
	SessionEnd         = "SessionEnd"
	UserPromptSubmit   = "UserPromptSubmit"
	PreToolUse         = "PreToolUse"
	PostToolUse        = "PostToolUse"
	PostToolUseFailure = "PostToolUseFailure"
	Stop               = "Stop"
	SubagentStart      = "SubagentStart"
	SubagentStop       = "SubagentStop"
)

var events = []string{SessionStart, SessionEnd, UserPromptSubmit, PreToolUse, PostToolUse, PostToolUseFailure,
	Stop, SubagentStart, SubagentStop}

// Aliases are Claude Code's names of this harness's tools. A matcher of that
// dialect selects a tool by either name, and its hooks are given the alias, as the
// scripts written for it compare tool_name with that.
func Aliases() map[string]string {
	return map[string]string{
		"bash": "Bash", "pwsh": "PowerShell", "read": "Read", "write": "Write", "edit": "Edit", "apply_patch": "Edit",
		"glob": "Glob", "grep": "Grep", "skill": "Skill", "web_fetch": "WebFetch", "web_search": "WebSearch",
	}
}

// Rule is one command handler of a file and what selects it.
type Rule struct {
	Event string
	// At is the handler's place in the file, as in PreToolUse[0].hooks[1].
	At string
	// Matcher is the pattern as written; "" and "*" select every event.
	Matcher string
	// Command is a shell command line, or with Args the program they are for.
	Command string
	Args    []string
	// Shell is "" for bash or "powershell".
	Shell string
	// Timeout is zero when the file sets none.
	Timeout time.Duration
	// Broken says why the rule cannot be judged or started. It then selects every
	// occurrence of Event, so a guard with a bad matcher never silently stops
	// guarding (DH-ADR-XHOOKS-2).
	Broken string

	match func(string) bool
}

// File is what a hook file declares.
type File struct {
	Rules []Rule
	// Unsupported are the entries that are listed and never run.
	Unsupported []string
	// Diagnostics are the options that have no effect and the rules that are broken.
	Diagnostics []string
}

type handler struct {
	Type          string          `json:"type"`
	Command       string          `json:"command"`
	Args          []string        `json:"args"`
	Shell         string          `json:"shell"`
	Timeout       float64         `json:"timeout"`
	Async         bool            `json:"async"`
	AsyncRewake   bool            `json:"asyncRewake"`
	If            json.RawMessage `json:"if"`
	Once          json.RawMessage `json:"once"`
	StatusMessage json.RawMessage `json:"statusMessage"`
	Windows       json.RawMessage `json:"commandWindows"`
}

type group struct {
	Matcher string    `json:"matcher"`
	Hooks   []handler `json:"hooks"`
}

// Parse reads a hook file of dialect d: the "hooks" object of a settings.json, a
// plugin's hooks.json or a Codex hooks.json. Other settings are ignored.
func Parse(d Dialect, data []byte) (File, error) {
	if !d.Valid() {
		return File{}, fmt.Errorf("%q is not a hook file dialect", d)
	}
	var doc struct {
		Hooks   map[string]json.RawMessage `json:"hooks"`
		Disable bool                       `json:"disableAllHooks"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &doc); err != nil {
		return File{}, fmt.Errorf("the hook file is not valid: %w", err)
	}
	var f File
	if doc.Disable && d == ClaudeCode {
		f.Diagnostics = append(f.Diagnostics, "disableAllHooks is set: no hook of this file runs")
		return f, nil
	}
	for _, event := range slices.Sorted(maps.Keys(doc.Hooks)) {
		if !slices.Contains(events, event) {
			f.Unsupported = append(f.Unsupported, event)
			continue
		}
		var groups []group
		if err := json.Unmarshal(doc.Hooks[event], &groups); err != nil {
			return File{}, fmt.Errorf("the hook file's %s entry is not valid: %w", event, err)
		}
		for i, g := range groups {
			f.group(d, event, fmt.Sprintf("%s[%d]", event, i), g)
		}
	}
	return f, nil
}

func (f *File) group(d Dialect, event, at string, g group) {
	note := func(format string, args ...any) { f.Diagnostics = append(f.Diagnostics, fmt.Sprintf(format, args...)) }
	match, err := matcher(d, g.Matcher)
	if err != nil {
		note("%s: %v", at, err)
	}
	for i, h := range g.Hooks {
		at := fmt.Sprintf("%s.hooks[%d]", at, i)
		switch {
		case h.Type != "command":
			f.Unsupported = append(f.Unsupported, fmt.Sprintf("%s: a %q handler", at, h.Type))
			continue
		case h.Async || h.AsyncRewake:
			f.Unsupported = append(f.Unsupported, at+": an asynchronous handler")
			continue
		}
		r := Rule{Event: event, At: at, Matcher: g.Matcher, Command: h.Command, Args: h.Args, Shell: h.Shell, match: match}
		if err != nil {
			r.Broken = err.Error()
		}
		if h.Timeout > 0 {
			r.Timeout = time.Duration(min(h.Timeout, 24*3600) * float64(time.Second))
		}
		switch {
		case strings.TrimSpace(h.Command) == "":
			r.Broken = "it has no command"
			note("%s: %s", at, r.Broken)
		case h.Shell == "bash":
			r.Shell = ""
		case h.Shell != "" && h.Shell != "powershell":
			r.Broken = fmt.Sprintf("%q is not a shell", h.Shell)
			note("%s: %s", at, r.Broken)
		}
		for _, o := range []struct {
			name string
			raw  json.RawMessage
		}{{"if", h.If}, {"once", h.Once}, {"statusMessage", h.StatusMessage}, {"commandWindows", h.Windows}} {
			if o.raw != nil {
				note("%s: %s has no effect here", at, o.name)
			}
		}
		f.Rules = append(f.Rules, r)
	}
}

// literal is a Claude Code matcher that names tools instead of being a pattern.
var literal = regexp.MustCompile(`^[A-Za-z0-9_\-, |]+$`)

// matcher is nil for a pattern that selects everything.
func matcher(d Dialect, m string) (func(string) bool, error) {
	switch {
	case m == "" || m == "*":
		return nil, nil
	case d == ClaudeCode && literal.MatchString(m):
		names := strings.FieldsFunc(m, func(r rune) bool { return r == '|' || r == ',' || r == ' ' })
		return func(s string) bool { return slices.Contains(names, s) }, nil
	}
	re, err := regexp.Compile(m)
	if err != nil {
		return nil, fmt.Errorf("matcher %q is not an RE2 pattern: %w", m, err)
	}
	return re.MatchString, nil
}

// Event is one occurrence of an event, as its payload reports it. A field the
// event does not have is left zero.
type Event struct {
	Name       string
	Session    string
	Transcript string
	Cwd        string
	Permission string
	Model      string
	Turn       int

	// Source is SessionStart's and Reason SessionEnd's.
	Source, Reason string
	Prompt         string

	// Tool is this harness's name of the tool.
	Tool, CallID string
	Input        json.RawMessage
	Response     *Response
	Error        string

	StopActive  bool
	LastMessage string

	AgentID, AgentType string
}

// Response is a tool's result: the text the model reads and the tool's value.
type Response struct {
	Text  string `json:"text"`
	Value any    `json:"value,omitempty"`
}

// Select returns f's rules for ev in file order.
func (f File) Select(d Dialect, ev Event, aliases map[string]string) []Rule {
	var subjects []string
	switch ev.Name {
	case SessionStart:
		subjects = []string{ev.Source}
	case PreToolUse, PostToolUse, PostToolUseFailure:
		subjects = []string{ev.Tool}
		if a := aliases[ev.Tool]; d == ClaudeCode && a != "" {
			subjects = append(subjects, a)
		}
	case SubagentStart, SubagentStop:
		subjects = []string{ev.AgentType}
	}
	var out []Rule
	for _, r := range f.Rules {
		if r.Event == ev.Name && (r.Broken != "" || r.match == nil || subjects == nil || slices.ContainsFunc(subjects, r.match)) {
			out = append(out, r)
		}
	}
	return out
}

type payload struct {
	Session    string          `json:"session_id"`
	Transcript string          `json:"transcript_path"`
	Cwd        string          `json:"cwd"`
	Event      string          `json:"hook_event_name"`
	Permission string          `json:"permission_mode,omitempty"`
	Model      string          `json:"model,omitempty"`
	Turn       string          `json:"turn_id,omitempty"`
	Source     string          `json:"source,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	Prompt     *string         `json:"prompt,omitempty"`
	Tool       string          `json:"tool_name,omitempty"`
	Input      json.RawMessage `json:"tool_input,omitempty"`
	CallID     string          `json:"tool_use_id,omitempty"`
	Response   *Response       `json:"tool_response,omitempty"`
	Error      string          `json:"error,omitempty"`
	StopActive *bool           `json:"stop_hook_active,omitempty"`
	Last       *string         `json:"last_assistant_message,omitempty"`
	AgentID    string          `json:"agent_id,omitempty"`
	AgentType  string          `json:"agent_type,omitempty"`
}

// Encode is ev as d's hooks read it on standard input: one JSON object, which
// Claude Code ends with a newline and Codex does not.
func (d Dialect) Encode(ev Event, aliases map[string]string) ([]byte, error) {
	p := payload{Session: ev.Session, Transcript: ev.Transcript, Cwd: ev.Cwd, Event: ev.Name, Permission: ev.Permission,
		Model: ev.Model, Source: ev.Source, Reason: ev.Reason, Tool: ev.Tool, Input: ev.Input, CallID: ev.CallID,
		Response: ev.Response, Error: ev.Error, AgentID: ev.AgentID, AgentType: ev.AgentType}
	if a := aliases[ev.Tool]; d == ClaudeCode && a != "" {
		p.Tool = a
	}
	if ev.Turn > 0 {
		p.Turn = fmt.Sprint(ev.Turn)
	}
	switch ev.Name {
	case UserPromptSubmit:
		p.Prompt = &ev.Prompt
	case Stop:
		p.StopActive, p.Last = &ev.StopActive, &ev.LastMessage
	case SubagentStop:
		p.Last = &ev.LastMessage
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return nil, fmt.Errorf("encode the %s payload: %w", ev.Name, err)
	}
	if d == Codex {
		b.Truncate(b.Len() - 1)
	}
	return b.Bytes(), nil
}
