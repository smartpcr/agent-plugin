package cli

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/toolcmd"
)

// toolCommand is `dsh tool`, the tool command line a script started by a hosting
// tool uses to call tools (DH-D-CLI-6, app-cli.md). It reads only
// DSH_TOOL_ENDPOINT and DSH_TOOL_TOKEN and opens no home.
func toolCommand() *command {
	listing := "Works only inside a script a hosting tool started in this turn: it reads\n" +
		"DSH_TOOL_ENDPOINT and DSH_TOOL_TOKEN and exits 4 without them."
	return &command{
		spec: cmdline.Spec{Name: "dsh tool", Summary: "Call a tool from a script through the tool endpoint"},
		children: []*command{
			{
				spec: cmdline.Spec{Name: "dsh tool call", Summary: "Call one tool and print its result",
					Description: "Builds the argument object from --args, --args-file or --args - (standard\n" +
						"input), then each --arg in order: field=value is a string, field:=json a typed\n" +
						"value. Prints the result's JSON value, or --text, --envelope or --pick.\n" +
						"Statuses: 0 ok, 1 the tool failed, 3 denied (do not retry), 4 unavailable,\n" +
						"5 invalid call, 6 busy, 7 limit, 8 cancelled. " + listing,
					Options: []cmdline.Option{
						{Name: "args", Kind: cmdline.String, Value: "json", Help: "The argument document; - reads standard input"},
						{Name: "args-file", Kind: cmdline.String, Value: "file", Help: "Read the argument document from a file"},
						{Name: "arg", Kind: cmdline.Strings, Value: "field=value", Help: "Set one field: field=value (a string) or field:=json"},
						{Name: "text", Kind: cmdline.Bool, Help: "Print the text the model would read"},
						{Name: "envelope", Kind: cmdline.Bool, Help: "Print the whole reply"},
						{Name: "pick", Kind: cmdline.String, Value: "json-pointer", Help: "Print one value of the result; a string prints raw"},
						{Name: "lines", Kind: cmdline.Bool, Help: "With --pick: print an array one element per line"},
						{Name: "attach", Kind: cmdline.Bool, Help: "Ask for the result's images; this endpoint refuses it (status 5)"},
					},
					Rules: []cmdline.Rule{{Kind: cmdline.OneOf, Names: []string{"args", "args-file"}},
						{Kind: cmdline.OneOf, Names: []string{"text", "envelope", "pick"}}},
					Args: cmdline.Args{Name: "name", Help: "The tool's name", Min: 1, Max: 1},
					Examples: []cmdline.Example{
						{Command: "dsh tool call read_file --arg path=a.txt --pick /text"},
						{Command: "dsh tool call grep --arg pattern=TODO --arg limit:=20"},
					}},
				run: runToolCall,
			},
			{
				spec: cmdline.Spec{Name: "dsh tool list", Summary: "List the tools a script may call",
					Description: listing, Options: []cmdline.Option{jsonOption()}},
				run: runToolList,
			},
			{
				spec: cmdline.Spec{Name: "dsh tool describe", Summary: "Print one tool's description and input schema",
					Description: listing, Options: []cmdline.Option{jsonOption()},
					Args: cmdline.Args{Name: "name", Help: "The tool's name", Min: 1, Max: 1}},
				run: runToolDescribe,
			},
			{
				spec: cmdline.Spec{Name: "dsh tool pick", Summary: "Print one value of a JSON document",
					Description: "Reads one JSON document from --file or standard input and prints the value\n" +
						"at the JSON pointer (RFC 6901); a string prints raw. Exits 5 when there is no\n" +
						"such value or the input is not JSON.",
					Options: []cmdline.Option{
						{Name: "file", Kind: cmdline.String, Value: "path", Help: "Read the document from a file"},
						{Name: "lines", Kind: cmdline.Bool, Help: "Print an array one element per line"},
					},
					Args:     cmdline.Args{Name: "json-pointer", Help: "The value to print, such as /items/0", Min: 1, Max: 1},
					Examples: []cmdline.Example{{Command: "dsh tool pick /phase --file \"$DSH_WORKFLOW_ARGS\""}}},
				run: runToolPick,
			},
		},
	}
}

func (st *state) toolEnv() toolcmd.Env {
	return toolcmd.Env{Environ: st.env.Request.Environ, Cwd: st.env.Request.Cwd, Stdin: st.env.Stdin,
		Stdout: st.env.Stdout, Stderr: st.env.Stderr}
}

func runToolCall(st *state, v *cmdline.Values) error {
	if v.Bool("lines") && !v.Set("pick") {
		return output.Usagef("--lines needs --pick")
	}
	o := toolcmd.CallOptions{Args: v.String("args"), ArgsFile: v.String("args-file"), Arg: v.Strings("arg"),
		Text: v.Bool("text"), Envelope: v.Bool("envelope"), Pick: v.String("pick"), Picked: v.Set("pick"),
		Lines: v.Bool("lines"), Attach: v.Bool("attach")}
	return output.Exit(toolcmd.Call(st.ctx, st.toolEnv(), v.Args()[0], o))
}

func runToolList(st *state, v *cmdline.Values) error {
	return output.Exit(toolcmd.List(st.ctx, st.toolEnv(), v.Bool("json")))
}

func runToolDescribe(st *state, v *cmdline.Values) error {
	return output.Exit(toolcmd.Describe(st.ctx, st.toolEnv(), v.Args()[0], v.Bool("json")))
}

func runToolPick(st *state, v *cmdline.Values) error {
	return output.Exit(toolcmd.Pick(st.toolEnv(), v.Args()[0], v.String("file"), v.Bool("lines")))
}
