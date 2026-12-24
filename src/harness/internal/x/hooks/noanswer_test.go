package hooks

import "testing"

// A program's own exit codes stay its answer; only the codes a shell or Windows
// gives for a process that never answered are failures.
func TestNoAnswerReadsTheExitCode(t *testing.T) {
	line, prog := Command{Line: "x"}, Command{Argv: []string{"x"}}
	for _, c := range []struct {
		cmd  Command
		code int
		want Failure
	}{
		{prog, -1, FailureKilled},
		{prog, 0xC000013A, FailureKilled},
		{prog, 127, ""}, {prog, 137, ""}, {prog, 512, ""},
		{line, 0, ""}, {line, 2, ""}, {line, 125, ""}, {line, 128, ""}, {line, 193, ""}, {line, 255, ""},
		{line, 126, FailureStart}, {line, 127, FailureStart},
		{line, 137, FailureKilled}, {line, 192, FailureKilled}, {line, 512, FailureKilled},
	} {
		if got := noAnswer(c.cmd, c.code); got.Failure != c.want || (c.want != "") != (got.Detail != "") {
			t.Errorf("line %q, code %d: %+v, want %q", c.cmd.Line, c.code, got, c.want)
		}
	}
}
