package hooks

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Exit codes bash gives for a command that gave none itself: 126 and 127 when it
// could not start, 128+n when signal n ended it. A script may also choose them,
// so readShell says which it was. An exit code has 8 bits: above that, Git for
// Windows' bash gives a signal in the next byte.
//
// Bash prints no message for SIGINT and SIGPIPE. A simple command line is
// therefore run so that a signal shows by itself (shellArgs). In any other line,
// as in ./guard | tee log, nothing tells an interrupted program from one that
// chose 130 or 141: both codes are then read as the program's own, which does not
// block.
const (
	shellNoExec   = 126
	shellNotFound = 127
	shellSignal   = 128
	shellMaxExit  = 255
)

// ntStatusError is the lowest Windows error status. A process a console event or
// a fault ended has one as its exit code; no program returns one by itself.
const ntStatusError = 0xC0000000

// shellName is bash's $0 for a command line. It starts every message bash itself
// writes and every report of shellPrologue, and no hook can know it beforehand.
func shellName() string { return "dsh-hook-" + rand.Text() }

// shellPrologue precedes a hook's command line, on the same line, so bash's
// messages still count the hook's lines from one. Without it a code bash gave
// for a missing or killed program looks like the hook's own answer. When the
// shell ends with such a code, its EXIT trap reports how the last command ended,
// on a copy of standard error that the line's redirections do not reach:
//
//	<name>!own           the line itself chose the code, as in exit 137
//	<name>!missing       the last command's program is absent or not executable
//	<name>!last <word>   neither; word is the last command's first
//
// and <name>!lost says earlier that some command was not found. A line that sets
// its own EXIT trap or execs a program leaves no final report. A program's word
// is expanded again only when it is plain text, quotes and variables.
const shellPrologue = `exec 199>&2; ` +
	`command_not_found_handle() { printf '%s!lost\n' "$0" >&199; printf '%s: %s: command not found\n' "$0" "$1" >&2; return 127; }; ` +
	`__dsh_end() { trap - EXIT; if [ "$1" -gt 125 ]; then ` +
	`local c=$2 w= v own='^(exit|return) +[0-9]+$' ` +
	`set='^[A-Za-z_][A-Za-z_0-9]*=[A-Za-z0-9_./:~${}@%+,-]* +(.*)$' ` +
	`word='^(exec +)?("[A-Za-z0-9_./:\~${}@%+, -]+"|["'"'"'A-Za-z0-9_./:\~${}@%+,-]+)( |$)'; ` +
	`while [[ $c =~ $set ]]; do c=${BASH_REMATCH[1]}; done; v="last ${c%%[[:space:]]*}"; ` +
	`if [[ $c =~ $own ]]; then v=own; ` +
	`elif [ "$1" -lt 128 ] && [[ $c =~ $word ]] && eval "w=${BASH_REMATCH[2]}" 2>/dev/null && [ -n "$w" ] && ` +
	`! type -- "$w" >/dev/null 2>&1 && ! type -- "${w%% *}" >/dev/null 2>&1; then v=missing; fi; ` +
	`printf '%s!%s\n' "$0" "$v" >&199; fi; exit "$1"; }; ` +
	`trap '__dsh_end $? "$BASH_COMMAND"' EXIT; `

// shellJob runs the simple command before it as a job, whose end bash words apart:
// "Exit 130" for a code, "Interrupt" for a signal. Bash writes that line to its
// own standard error, here a pipe to itself so the hook's stays clean, and
// <name>!killed follows for a signal, or when the shell itself fails on the way.
// The job has its own process group, which is safe only where the sandbox ends
// every process with its pid namespace.
const shellJob = ` <&0 & __dsh_p=$!; trap 'printf "%s!killed\n" "$0" >&2' EXIT; exec 199>&2 198<> <(:) 2>&198; ` +
	`wait $__dsh_p; __dsh_r=$?; :; echo >&2; read -r __dsh_s <&198; __dsh_own='^\[1\]\+ +[^ ]+ '$__dsh_r'( |$)'; ` +
	`[ $__dsh_r -le 128 ] || [[ $__dsh_s =~ $__dsh_own ]] || printf '%s!killed\n' "$0" >&199; trap - EXIT; exit $__dsh_r`

// simpleLine is a line that is one command: assignments, then plain, quoted and
// variable words, with no operator, redirection or substitution.
var simpleLine = regexp.MustCompile(`^ *(?:[A-Za-z_]\w*=` + shellWord + `* +)*(` + shellWord + `+)(?: +` + shellWord + `+)* *$`)

const shellWord = `(?:[A-Za-z0-9_./:=@%+,~\-]|'[^'\n]*'|"(?:[^"\\$` + "`" + `\n]|\$\w+|\$\{\w+\})*"|\$\w+|\$\{\w+\})`

// shellWords cannot start a simple command whose program bash replaces itself by.
var shellWords = strings.Fields("if then else elif fi for while until do done case esac select function time coproc in eval source . trap exec command builtin")

// shellArgs are bash's arguments for line. A simple line needs no prologue: bash
// becomes its program, whose signal is then the process's own. The Linux sandbox
// turns a signal into a code of 128+n, so there the line is a job.
func shellArgs(line, name string, sandboxed bool) []string {
	m := simpleLine.FindStringSubmatch(line)
	switch {
	case m == nil || slices.Contains(shellWords, m[1]):
		line = shellPrologue + line
	case sandboxed:
		line = "set -m; " + line + shellJob
	}
	return []string{"-c", line, name}
}

// shellReport is what bash and the prologue said about a command line.
type shellReport struct {
	own, missing, lost, killed bool
	// last is the last command's first word, "" when it is not known.
	last string
	// message is standard error from bash's last own message on; ends says that
	// nothing but that message's line follows.
	message string
	ends    bool
}

// killedMessage is how bash reports a program a signal ended: with its process id.
var killedMessage = regexp.MustCompile(`^line \d+: +\d+ `)

// readShell takes the reports out of stderr, where bash is called name.
func readShell(name string, stderr []byte) ([]byte, shellReport) {
	var r shellReport
	mark := regexp.MustCompile(name + `!([^\n]*)\n`)
	for _, m := range mark.FindAllSubmatch(stderr, -1) {
		switch verb, word, _ := strings.Cut(string(m[1]), " "); verb {
		case "own":
			r.own = true
		case "missing":
			r.missing = true
		case "killed":
			r.killed = true
		case "lost":
			r.lost = true
		case "last":
			r.last = word
		}
	}
	stderr = mark.ReplaceAll(stderr, nil)
	if i := bytes.LastIndex(stderr, []byte(name+": ")); i >= 0 {
		r.message = strings.TrimRight(string(stderr[i+len(name)+2:]), "\n")
		r.ends = !strings.Contains(r.message, "\n")
	}
	return bytes.ReplaceAll(stderr, []byte(name), []byte("bash")), r
}

// concerns reports whether bash's last message is about the command that ended
// the line. A line that ends in exit $? passes on an earlier command's code; one
// with no report ended in its program, which wrote nothing after the message.
func (r shellReport) concerns() bool {
	switch {
	case r.message == "" || r.own:
		return false
	case r.last == "":
		return r.ends
	}
	return slices.Contains([]string{"exit", "return"}, r.last) || strings.Contains(r.message, r.last)
}

// noAnswer is the failure an exit code stands for, none when the code is the
// hook's own answer. A hook file whose program is gone must not exit 127 and
// silently stop protecting (DH-ADR-XHOOKS-2), and a script's own exit 137 must
// not deny.
func noAnswer(code int, shell bool, said shellReport) Output {
	switch {
	case code < 0:
		return Output{Failure: FailureKilled, Detail: "a signal ended the process"}
	case code >= ntStatusError:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("the process ended with status %#x", code)}
	case shell && code > shellMaxExit:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("the shell ended with status %#x", code)}
	case !shell || said.own:
	case said.killed:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("a signal ended the command (exit code %d)", code)}
	case code == shellNoExec || code == shellNotFound:
		passedOn := said.lost && slices.Contains([]string{"", "exit", "return"}, said.last)
		if said.missing || passedOn || said.concerns() {
			return Output{Failure: FailureStart, Detail: fmt.Sprintf("the shell could not start the command (exit code %d)", code)}
		}
	case code > shellSignal && said.concerns() && killedMessage.MatchString(said.message):
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("signal %d ended the command", code-shellSignal)}
	}
	return Output{}
}
