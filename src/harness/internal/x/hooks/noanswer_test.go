package hooks

import (
	"maps"
	"testing"
)

// A code is the hook's own answer unless no program can choose it, or the shell
// said beside it that it could not start the command or saw it killed.
func TestNoAnswerReadsTheExitCode(t *testing.T) {
	gone := shellReport{missing: true}
	killed := shellReport{last: "x", message: "line 1:  12 Killed   x"}
	code := func(n int, how string) shellReport {
		return shellReport{codes: map[int]string{n: how}, message: killed.message}
	}
	for _, c := range []struct {
		code    int
		shell   bool
		watched bool
		said    shellReport
		want    Failure
	}{
		{code: -1, want: FailureKilled},
		{code: 0xC000013A, want: FailureKilled},
		{code: 127}, {code: 137}, {code: 512},
		{code: 126, shell: true}, {code: 127, shell: true}, {code: 137, shell: true}, {code: 192, shell: true}, {code: 255, shell: true},
		{code: 126, shell: true, said: gone, want: FailureStart},
		{code: 127, shell: true, said: gone, want: FailureStart},
		{code: 137, shell: true, said: killed, want: FailureKilled},
		{code: 130, shell: true}, {code: 141, shell: true}, {code: 130, shell: true, said: shellReport{last: "./hook"}},
		{code: 137, shell: true, said: code(137, codeOwn)},
		{code: 137, shell: true, said: shellReport{last: "y", message: killed.message}},
		{code: 137, shell: true, said: shellReport{last: "x", message: "line 1: x: Permission denied"}},
		{code: 130, shell: true, said: code(130, codeKilled), want: FailureKilled},
		{code: 130, shell: true, said: code(141, codeKilled)}, {code: 126, shell: true, said: code(126, codeStart), want: FailureStart},
		// A command ended with the code and nothing says how it came by it.
		{code: 141, shell: true, said: shellReport{seen: map[int]bool{141: true}}, want: FailureKilled},
		{code: 143, shell: true, said: shellReport{seen: map[int]bool{143: true}}},
		// In a sandbox only the watcher knows a signal from a code, and says so for
		// a program and for a shell or what replaced it alike.
		{code: 137, watched: true, said: shellReport{end: codeKilled}, want: FailureKilled},
		{code: 137, watched: true, said: shellReport{end: codeOwn}},
		{code: 130, shell: true, watched: true, said: shellReport{end: codeKilled}, want: FailureKilled},
		{code: 130, shell: true, watched: true, said: shellReport{end: codeOwn}},
		{code: 130, shell: true, watched: true, said: shellReport{end: codeOwn, codes: map[int]string{130: codeKilled}}, want: FailureKilled},
		{code: 127, watched: true, said: shellReport{end: codeStart}, want: FailureStart},
		{code: 137, watched: true, want: FailureKilled}, {code: 7, watched: true}, {code: 127, watched: true},
		{code: 0, shell: true, said: killed}, {code: 1, shell: true, said: killed}, {code: 2, shell: true, said: gone},
		{code: 512, shell: true, want: FailureKilled},
		{code: 1, said: shellReport{absent: true}, want: FailureStart},
		{code: 0, said: shellReport{absent: true}}, {code: 2, said: shellReport{absent: true}},
	} {
		if got := noAnswer(c.code, c.shell, c.watched, c.said); got.Failure != c.want || (c.want != "") != (got.Detail != "") {
			t.Errorf("%+v: %+v", c, got)
		}
	}
}

// The reports tell, of each code, how the last command that ended with it came by
// it; a program nobody watched makes them worthless.
func TestReadShellCodes(t *testing.T) {
	for in, want := range map[string]map[int]string{
		"N!code 130 killed\nN!code 130 own\n":           {130: codeOwn},
		"N!code 127 own\nN!code 127 start\n":            {127: codeStart},
		"N!code 130 own\nN!unsure\nN!code 141 killed\n": {141: codeKilled},
		"N!code 130 own\nN!exec\n":                      {},
		"N!code 130 killed\nN!end 130 own\n":            {130: codeKilled},
	} {
		if _, got := readShell("N", []byte(in)); !maps.Equal(got.codes, want) {
			t.Errorf("%q: %v, want %v", in, got.codes, want)
		}
	}
}
