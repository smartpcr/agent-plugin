package hooks

import "testing"

// A code is the hook's own answer unless no program can choose it, or the shell
// said beside it that it could not start the command or saw it killed.
func TestNoAnswerReadsTheExitCode(t *testing.T) {
	gone := shellReport{missing: true}
	killed := shellReport{last: "x", message: "line 1:  12 Killed   x"}
	for _, c := range []struct {
		code  int
		shell bool
		said  shellReport
		want  Failure
	}{
		{code: -1, want: FailureKilled},
		{code: 0xC000013A, want: FailureKilled},
		{code: 127}, {code: 137}, {code: 512},
		{code: 126, shell: true}, {code: 127, shell: true}, {code: 137, shell: true}, {code: 192, shell: true}, {code: 255, shell: true},
		{code: 126, shell: true, said: gone, want: FailureStart},
		{code: 127, shell: true, said: gone, want: FailureStart},
		{code: 137, shell: true, said: killed, want: FailureKilled},
		{code: 130, shell: true}, {code: 141, shell: true}, {code: 130, shell: true, said: shellReport{last: "./hook"}},
		{code: 137, shell: true, said: shellReport{own: true, message: killed.message}},
		{code: 137, shell: true, said: shellReport{last: "y", message: killed.message}},
		{code: 137, shell: true, said: shellReport{last: "x", message: "line 1: x: Permission denied"}},
		{code: 130, shell: true, said: shellReport{killed: true}, want: FailureKilled},
		{code: 0, shell: true, said: killed}, {code: 1, shell: true, said: killed}, {code: 2, shell: true, said: gone},
		{code: 512, shell: true, want: FailureKilled},
	} {
		if got := noAnswer(c.code, c.shell, c.said); got.Failure != c.want || (c.want != "") != (got.Detail != "") {
			t.Errorf("%+v: %+v", c, got)
		}
	}
}
