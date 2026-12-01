// Package toolcmd is the client side of the tool command line (DH-D-CLI-6,
// app-cli.md): `dsh tool call|list|describe|pick`. It reads only
// DSH_TOOL_ENDPOINT and DSH_TOOL_TOKEN, builds the argument object locally, sends
// one request to the tool endpoint and maps the reply to the closed exit table.
// The token is never printed.
package toolcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
)

// Env is what one tool command reads and writes.
type Env struct {
	// Environ is the process environment as NAME=value entries.
	Environ []string
	// Cwd resolves a relative --args-file or --file.
	Cwd    string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// CallOptions are the options of `dsh tool call`.
type CallOptions struct {
	// Args is the --args document; "-" reads standard input.
	Args     string
	ArgsFile string
	// Arg are the --arg entries in order: field=value or field:=json.
	Arg      []string
	Text     bool
	Envelope bool
	// Pick is the --pick pointer when Picked.
	Pick   string
	Picked bool
	Lines  bool
	Attach bool
}

// Synopsis is the usage text of the tool command line, one form per line; the
// script-calling prompt contract (internal/program) teaches exactly these.
const Synopsis = `dsh tool list [--json]
dsh tool describe <name> [--json]
dsh tool call <name> [--arg field=value]... [--arg field:=json]... [--args json | --args-file file | --args -] [--text | --envelope | --pick json-pointer [--lines]]
dsh tool pick <json-pointer> [--file path] [--lines]`

// ExitStatus is one row of the closed exit table.
type ExitStatus struct {
	Status  int
	Meaning string
}

// Statuses is the closed exit table of `dsh tool` (app-cli.md), in order.
var Statuses = []ExitStatus{
	{output.OK, "ok: the result was printed"},
	{output.Failed, "the tool ran and failed"},
	{output.Denied, "denied by a check or a person: do not retry it"},
	{output.Unavailable, "no endpoint or token here, the token was revoked, or the tool is not reachable from a script"},
	{output.Invalid, "invalid call: unknown tool, bad arguments, or a bad pointer"},
	{output.Busy, "too many calls in flight: wait, then try again"},
	{output.Limit, "a bound or a time limit was reached"},
	{output.Cancelled, "cancelled: the turn or the hosting call ended"},
}

// codeStatus is app-cli.md's table from error code to status; a code with no row
// falls back to its outcome's class.
var codeStatus = map[string]int{
	string(tools.CodeDenied):              output.Denied,
	string(tools.CodeBlocked):             output.Denied,
	string(tools.CodeEndpointUnavailable): output.Unavailable,
	string(tools.CodeTokenRejected):       output.Unavailable,
	"tools/not-reachable":                 output.Unavailable,
	string(tools.CodeActivationFailed):    output.Unavailable,
	string(tools.CodeUnknownTool):         output.Invalid,
	string(tools.CodeInvalidArguments):    output.Invalid,
	string(tools.CodeArgumentsTooLarge):   output.Invalid,
	string(tools.CodeBusy):                output.Busy,
	string(tools.CodeLimit):               output.Limit,
	string(tools.CodeTimeout):             output.Limit,
	string(tools.CodeAbortedBeforeStart):  output.Cancelled,
	string(tools.CodeAborted):             output.Cancelled,
	string(tools.CodeOutcomeUnknown):      output.Cancelled,
	string(tools.CodeNotStarted):          output.Cancelled,
}

var outcomeStatus = map[scriptwire.Outcome]int{
	scriptwire.OK:            output.OK,
	scriptwire.ToolFailed:    output.Failed,
	scriptwire.Refused:       output.Denied,
	scriptwire.Unavailable:   output.Unavailable,
	scriptwire.TokenRejected: output.Unavailable,
	scriptwire.BadRequest:    output.Invalid,
	scriptwire.Limit:         output.Limit,
	scriptwire.Cancelled:     output.Cancelled,
}

// Status is the exit status of a reply: its code's row, else its outcome's class,
// else Failed.
func Status(r scriptwire.Reply) int {
	if r.Outcome == scriptwire.OK {
		return output.OK
	}
	if r.Error != nil {
		if s, ok := codeStatus[r.Error.Code]; ok {
			return s
		}
	}
	if s, ok := outcomeStatus[r.Outcome]; ok {
		return s
	}
	return output.Failed
}

// Call runs `dsh tool call <name>` and returns its exit status.
func Call(ctx context.Context, env Env, name string, o CallOptions) int {
	args, err := BuildArgs(env, o)
	if err != nil {
		return fail(env, "call", output.Invalid, err.Error())
	}
	r, st := send(ctx, env, "call", scriptwire.MethodCall, scriptwire.Request{Name: name, Args: args, Attach: o.Attach})
	if st >= 0 {
		return st
	}
	if o.Envelope {
		if err := writeJSON(env.Stdout, r); err != nil {
			return fail(env, "call", output.Failed, err.Error())
		}
	}
	if r.Outcome != scriptwire.OK {
		return replyFail(env, "call", r)
	}
	switch {
	case o.Envelope:
		return output.OK
	case o.Text:
		_, err = io.WriteString(env.Stdout, r.Text)
	case o.Picked:
		return pickOut(env, "call", value(r), o.Pick, o.Lines)
	default:
		err = writeJSON(env.Stdout, json.RawMessage(value(r)))
	}
	return written(env, "call", err)
}

// List runs `dsh tool list`.
func List(ctx context.Context, env Env, asJSON bool) int {
	r, st := send(ctx, env, "list", scriptwire.MethodList, scriptwire.Request{})
	if st >= 0 {
		return st
	}
	if r.Outcome != scriptwire.OK {
		return replyFail(env, "list", r)
	}
	if asJSON {
		ts := make([]scriptwire.Tool, 0, len(r.Tools))
		for _, t := range r.Tools {
			ts = append(ts, scriptwire.Tool{Name: t.Name, Description: t.Description})
		}
		return written(env, "list", writeJSON(env.Stdout, ts))
	}
	var b strings.Builder
	for _, t := range r.Tools {
		line, _, _ := strings.Cut(strings.TrimSpace(t.Description), "\n")
		fmt.Fprintf(&b, "%s\t%s\n", t.Name, line)
	}
	_, err := io.WriteString(env.Stdout, b.String())
	return written(env, "list", err)
}

// Describe runs `dsh tool describe <name>`.
func Describe(ctx context.Context, env Env, name string, asJSON bool) int {
	r, st := send(ctx, env, "describe", scriptwire.MethodDescribe, scriptwire.Request{Name: name})
	if st >= 0 {
		return st
	}
	if r.Outcome != scriptwire.OK {
		return replyFail(env, "describe", r)
	}
	if len(r.Tools) != 1 {
		return fail(env, "describe", output.Failed, "the endpoint described no tool")
	}
	t := r.Tools[0]
	if asJSON {
		return written(env, "describe", writeJSON(env.Stdout, t))
	}
	var schema bytes.Buffer
	if err := json.Indent(&schema, t.Parameters, "", "  "); err != nil {
		schema.Reset()
		schema.WriteString("{}")
	}
	_, err := fmt.Fprintf(env.Stdout, "%s\n\n%s\n\nParameters:\n%s\n", t.Name, strings.TrimSpace(t.Description), schema.String())
	return written(env, "describe", err)
}

// Pick runs `dsh tool pick <pointer>`: it reads one JSON document from file, or
// standard input when file is "", and prints the selected value.
func Pick(env Env, pointer, file string, lines bool) int {
	var data []byte
	var err error
	if file == "" {
		data, err = io.ReadAll(env.Stdin)
	} else {
		data, err = os.ReadFile(resolve(env, file))
	}
	if err != nil {
		return fail(env, "pick", output.Invalid, err.Error())
	}
	return pickOut(env, "pick", data, pointer, lines)
}

// BuildArgs is the call's argument object: the document (--args, --args-file or
// standard input), then each --arg in order. A malformed document is refused
// with its line and column.
func BuildArgs(env Env, o CallOptions) (json.RawMessage, error) {
	doc := []byte("{}")
	src := "--args"
	switch {
	case o.ArgsFile != "":
		src = o.ArgsFile
		b, err := os.ReadFile(resolve(env, o.ArgsFile))
		if err != nil {
			return nil, fmt.Errorf("--args-file: %w", err)
		}
		doc = b
	case o.Args == "-":
		src = "standard input"
		b, err := io.ReadAll(env.Stdin)
		if err != nil {
			return nil, fmt.Errorf("--args -: %w", err)
		}
		doc = b
	case o.Args != "":
		doc = []byte(o.Args)
	}
	obj := map[string]json.RawMessage{}
	if err := strictObject(doc, &obj); err != nil {
		return nil, fmt.Errorf("%s: %w", src, located(doc, err))
	}
	for _, a := range o.Arg {
		field, val, typed, err := splitArg(a)
		if err != nil {
			return nil, err
		}
		if !typed {
			b, _ := json.Marshal(val)
			obj[field] = b
			continue
		}
		if err := strictValue([]byte(val), new(any)); err != nil {
			return nil, fmt.Errorf("--arg %s: %w", field, located([]byte(val), err))
		}
		obj[field] = json.RawMessage(val)
	}
	return json.Marshal(obj)
}

func splitArg(a string) (field, val string, typed bool, err error) {
	i := strings.IndexByte(a, '=')
	if i < 0 {
		return "", "", false, fmt.Errorf("--arg %q is not field=value or field:=json", a)
	}
	field, val = a[:i], a[i+1:]
	if strings.HasSuffix(field, ":") {
		field, typed = strings.TrimSuffix(field, ":"), true
	}
	if field == "" {
		return "", "", false, fmt.Errorf("--arg %q names no field", a)
	}
	return field, val, typed, nil
}

func strictObject(doc []byte, obj *map[string]json.RawMessage) error {
	if err := strictValue(doc, new(any)); err != nil {
		return err
	}
	if t := bytes.TrimSpace(doc); t[0] != '{' {
		return errors.New("the document is not a JSON object")
	}
	return json.Unmarshal(doc, obj)
}

// errTrailing is a second value after the document's one value.
type errTrailing struct{ offset int64 }

func (e errTrailing) Error() string { return "more than one JSON value" }

// strictValue decodes exactly one JSON value.
func strictValue(doc []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(doc))
	if err := d.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("the document is empty")
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return &json.SyntaxError{Offset: int64(len(doc)) + 1}
		}
		return err
	}
	off := d.InputOffset()
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errTrailing{offset: off}
	}
	return nil
}

// located adds the line and column of a syntax error.
func located(doc []byte, err error) error {
	var at int
	var se *json.SyntaxError
	var te errTrailing
	switch {
	case errors.As(err, &se):
		at = int(se.Offset) - 1 // the offset counts the offending byte
	case errors.As(err, &te):
		at = int(te.offset)
		for at < len(doc) && strings.ContainsRune(" \t\r\n", rune(doc[at])) {
			at++
		}
	default:
		return err
	}
	o := max(0, min(at, len(doc)))
	line := 1 + bytes.Count(doc[:o], []byte("\n"))
	col := o - bytes.LastIndexByte(doc[:o], '\n')
	msg := err.Error()
	if se != nil && se.Error() == "" {
		msg = "unexpected end of JSON input"
	}
	return fmt.Errorf("line %d, column %d: %s", line, col, msg)
}

// send makes one request with the environment's endpoint and token. A status of
// -1 means the reply came back and the caller handles it.
func send(ctx context.Context, env Env, cmd, method string, req scriptwire.Request) (scriptwire.Reply, int) {
	addr, token := lookup(env.Environ, tools.EnvEndpoint), lookup(env.Environ, tools.EnvToken)
	if addr == "" || token == "" {
		return scriptwire.Reply{}, fail(env, cmd, output.Unavailable,
			"DSH_TOOL_ENDPOINT and DSH_TOOL_TOKEN are not set: dsh tool works only inside a script a hosting tool started in this turn")
	}
	req.Token = token
	r, err := scriptwire.Send(ctx, addr, method, req)
	if err != nil {
		if ctx.Err() != nil {
			return r, fail(env, cmd, output.Cancelled, "cancelled")
		}
		return r, fail(env, cmd, output.Unavailable, "the tool endpoint is unavailable: "+err.Error())
	}
	return r, -1
}

func lookup(environ []string, name string) string {
	for i := len(environ) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(environ[i], "="); ok && k == name {
			return v
		}
	}
	return ""
}

func resolve(env Env, p string) string {
	if filepath.IsAbs(p) || env.Cwd == "" {
		return p
	}
	return filepath.Join(env.Cwd, p)
}

// value is the reply's typed value, or its text as a JSON string.
func value(r scriptwire.Reply) []byte {
	if len(r.Value) > 0 {
		return r.Value
	}
	b, _ := json.Marshal(r.Text)
	return b
}

func pickOut(env Env, cmd string, doc []byte, pointer string, lines bool) int {
	v, err := Select(doc, pointer)
	if err != nil {
		return fail(env, cmd, output.Invalid, err.Error())
	}
	var b strings.Builder
	if lines {
		arr, ok := v.([]any)
		if !ok {
			return fail(env, cmd, output.Invalid, "--lines: the picked value is not an array")
		}
		for _, e := range arr {
			b.WriteString(render(e))
			b.WriteByte('\n')
		}
	} else {
		b.WriteString(render(v))
		b.WriteByte('\n')
	}
	_, err = io.WriteString(env.Stdout, b.String())
	return written(env, cmd, err)
}

// render prints a string raw and any other value as compact JSON.
func render(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func replyFail(env Env, cmd string, r scriptwire.Reply) int {
	msg := string(r.Outcome)
	if r.Error != nil {
		msg = r.Error.Code
		if r.Error.Message != "" {
			msg += ": " + r.Error.Message
		}
	}
	if r.Text != "" && r.Outcome == scriptwire.ToolFailed {
		msg += "\n" + r.Text
	}
	return fail(env, cmd, Status(r), msg)
}

func fail(env Env, cmd string, status int, msg string) int {
	fmt.Fprintf(env.Stderr, "dsh tool %s: %s\n", cmd, msg)
	return status
}

func written(env Env, cmd string, err error) int {
	if err != nil {
		return fail(env, cmd, output.Failed, err.Error())
	}
	return output.OK
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}
