package hooks

import "testing"

// A code is the hook's own answer unless no program can choose it, or bash said
// beside it that it could not start the command or saw it killed.
func TestNoAnswerReadsTheExitCode(t *testing.T) {
	for _, c := range []struct {
		code            int
		shell, reported bool
		want            Failure
	}{
		{code: -1, want: FailureKilled},
		{code: 0xC000013A, want: FailureKilled},
		{code: 127}, {code: 137}, {code: 512},
		{code: 126, shell: true}, {code: 127, shell: true}, {code: 137, shell: true}, {code: 192, shell: true}, {code: 255, shell: true},
		{code: 126, shell: true, reported: true, want: FailureStart},
		{code: 127, shell: true, reported: true, want: FailureStart},
		{code: 137, shell: true, reported: true, want: FailureKilled},
		{code: 0, shell: true, reported: true}, {code: 1, shell: true, reported: true}, {code: 2, shell: true, reported: true},
		{code: 512, shell: true, want: FailureKilled},
	} {
		if got := noAnswer(c.code, c.shell, c.reported); got.Failure != c.want || (c.want != "") != (got.Detail != "") {
			t.Errorf("%+v: %+v", c, got)
		}
	}
}
