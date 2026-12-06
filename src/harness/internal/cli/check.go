package cli

import (
	"context"
	"io"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
)

// Check reads the words after the program name as Main does: the launcher's options
// and rules, then a fixed command's path, options, option rules and free arguments,
// or a profile name. It returns the error Main would report for them (a
// *cmdline.UsageError for words that do not fit), but it never runs the command and
// never launches the profile: a fixed command stops once its words parse, and a
// profile's app words are its app's, not read here. Checks a command makes inside
// its own run are not made. The documentation checks every dsh line it quotes with
// it (DH-T-TOOLCHAIN-15).
func Check(args []string) error {
	st := &state{
		env: Env{Stdout: io.Discard, Stderr: io.Discard,
			Launch: func(context.Context, Launch) error { return nil }},
		ctx:  context.Background(),
		res:  output.New(io.Discard, io.Discard, output.Text),
		tree: newTree(),
		dry:  true,
	}
	return st.run(args)
}
