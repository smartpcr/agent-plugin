package hooks

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Exit codes bash gives for a command that gave none itself: 126 and 127 when it
// could not start, 128+n when signal n ended it. A script may also choose them,
// so readShell says which it was. An exit code has 8 bits: above that, Git for
// Windows' bash gives a signal in the next byte.
//
// Bash prints no message for SIGINT and SIGPIPE. When nothing explains a 130 or a
// 141 that a command ended with, it counts as a signal's: a hook that was
// interrupted must not pass for one that answered.
const (
	shellNoExec   = 126
	shellNotFound = 127
	shellSignal   = 128
	shellInt      = 130
	shellPipe     = 141
	shellMaxExit  = 255
)

// ntStatusError is the lowest Windows error status. A process a console event or
// a fault ended has one as its exit code; no program returns one by itself.
const ntStatusError = 0xC0000000

// shellName is bash's $0 for a command line. It starts every message bash itself
// writes and every report of shellPrologue, and no hook can know it beforehand.
func shellName() string { return "dsh-hook-" + rand.Text() }

// shellJob defines __dsh_x, which runs a program and reports how it ended, on
// descriptor 199, as <name>!<verb> <n> <how>:
//
//	own      the program chose the exit code n
//	killed   a signal ended the program, which bash gives as n
//	start    the program, or its interpreter, cannot be executed
//
// The program is a job: only for one does bash word "Exit 130" and "Interrupt"
// apart. Job control is on only while the job is waited for, in a subshell whose
// output is that wording, so the program stays in the hook's process group and ends
// with it whatever sandbox there is, and a line's own jobs and $! are untouched. A
// job starts with SIGINT ignored, which trap - undoes only before another trap. The
// subshell is nested because bash words nothing in a command substitution itself.
const shellJob = `__dsh_say() { printf '%s!%s\n' "$0" "$1" >&199; }; ` +
	`__dsh_runs() { local p h= q=$'^#! *([^ \t]+)'; p=$(type -P -- "$1") || :; [ -x "$p" ] || return 1; read -r -n 500 h <"$p" || :; ` +
	`! [[ $h =~ $q ]] || [ -x "${BASH_REMATCH[1]}" ]; } 2>/dev/null; ` +
	`__dsh_x() { local s r; { s=$( ( ( trap - EXIT INT QUIT DEBUG; exec "$@" >&197 2>&198 197>&- 198>&- 199>&- ) <&0 & ` +
	`set -m; r=0; wait $! || r=$?; echo "=$r" ) 2>&1 ); } 197>&1 198>&2 || :; r=${s##*=}; ` +
	`if [ "$r" = 126 ] || [ "$r" = 127 ]; then if ! __dsh_runs "$1"; then __dsh_say "$__dsh_v $r start"; return "$r"; fi; fi; ` +
	`[ "$r" -le 125 ] || if [[ $s =~ (^|$'\n')\[1\]\+?\ +Exit\ $r\  ]]; then __dsh_say "$__dsh_v $r own"; else __dsh_say "$__dsh_v $r killed"; fi; return "$r"; }; `

// shellWatch runs its arguments as the program of a confined hook. A sandbox may
// turn the signal that ended a process into an exit code of 128+n, which is also a
// code a program can choose; so this runs inside the sandbox, sees which it was, and
// reports it as end. What it says is the outcome of the hook's own process, be that
// a program without a shell, a line's bash, or what the line's exec replaced it by.
const shellWatch = `exec 199>&2; __dsh_v=end; ` + shellJob + `__dsh_x "$@"; exit $?`

// shellPrologue precedes a hook's command line, on the same line, so bash's
// messages still count the hook's lines from one. Without it a code bash gave
// for a missing or killed program looks like the hook's own answer. It reports on
// a copy of standard error that the line's redirections do not reach:
//
//	<name>!code <n> <how>    how a program of the line, or an exit in it, came by
//	                         the code n, in shellJob's words
//	<name>!seen <n>          some command, or part of a pipeline, ended with n
//	<name>!unsure            a program runs that the prologue cannot watch
//	<name>!exec              a program replaces the shell
//	<name>!missing           the last command's program is absent or not executable
//	<name>!last <word>       it is not; word is the last command's first
//	<name>!lost              some command was not found
//
// Before each simple command a DEBUG trap (__dsh_d) looks at its program. A file
// gets a function of its own name for that one call, which runs it by __dsh_x. So
// does the word before it in command <file> and in exec <file>, whose program
// replaces the shell itself, or in a subshell runs by __dsh_x and ends it.
//
// At the end the EXIT trap (__dsh_end) adds missing or last. A line that sets its
// own EXIT trap or execs a program leaves neither. A program's word is expanded
// again only when it is plain text, quotes and variables. A program whose path
// cannot name a function, as one with a space, is not watched.
const shellPrologue = `exec 199>&2; __dsh_v=code; ` + shellJob +
	`__dsh_exec() { if [ "$BASH_SUBSHELL" != 0 ]; then trap - EXIT; __dsh_x "$@"; exit $?; fi; __dsh_say exec; ` +
	`__dsh_runs "$1" || { __dsh_say "code 126 start"; __dsh_say "code 127 start"; }; builtin exec "$@"; }; ` +
	`__dsh_lost() { __dsh_say lost; printf '%s: %s: command not found\n' "$0" "$1" >&2; return 127; }; command_not_found_handle() { __dsh_lost "$1"; }; ` +
	`__dsh_set='^[A-Za-z_][A-Za-z_0-9]*=[A-Za-z0-9_./:~${}@%+,-]* +(.*)$'; ` +
	`__dsh_word='^(exec +)?("[A-Za-z0-9_./:\~${}@%+, -]+"|["'"'"'A-Za-z0-9_./:\~${}@%+,-]+)( |$)'; ` +
	`__dsh_seen() { local p; for p; do case $p in 130|141) __dsh_say "seen $p";; esac; done; }; ` +
	`__dsh_d() { [[ ${FUNCNAME[1]-} != __dsh_* ]] || return 0; local c=$1 w= k=; shift; __dsh_seen "$@"; ` +
	`while [[ $c =~ $__dsh_set ]]; do c=${BASH_REMATCH[1]}; done; ` +
	`if [[ $c =~ ^(exit|return)\ +([0-9]+)$ ]]; then __dsh_say "code ${BASH_REMATCH[2]} own"; return 0; fi; ` +
	`if [[ $c =~ ^[A-Za-z_][A-Za-z_0-9]*\+?=([^[:space:]]*|\"[^\"]*\")$ ]]; then return 0; fi; ` +
	`if [[ $c =~ ^command\ +([^-].*)$ ]]; then k=1; c=${BASH_REMATCH[1]}; fi; ` +
	`case $c in exec\ *) if [[ $c =~ ^exec\ +([0-9]*|\{[A-Za-z_0-9]+\})[\<\>\&] ]]; then :; elif [ -n "$k" ] || [[ $c =~ ^exec\ +- ]]; then __dsh_say exec; ` +
	`else exec() { unset -f -- exec; __dsh_exec "$@"; }; fi; return 0;; command\ -[vV]*|'[['*|'(('*|'[ '*|for\ *|case\ *|select\ *) return 0;; esac; ` +
	`[[ $c =~ $__dsh_word ]] && eval "w=${BASH_REMATCH[2]}" 2>/dev/null; ` +
	`if [ "$w" != command ] && { { [ -z "$k" ] && declare -F -- "$w"; } || compgen -b -X "!$w" -- "$w"; } >/dev/null 2>&1; then return 0; fi; ` +
	`if [ -n "$k" ] && [ -n "$w" ] && type -P -- "$w" >/dev/null; then command() { unset -f -- command; __dsh_x "$@"; }; ` +
	`elif ! [[ $w =~ ^[A-Za-z0-9_./:@%+,~-]+$ ]] || [ "$w" = command ]; then __dsh_say unsure; ` +
	`elif type -P -- "$w" >/dev/null; then eval "function $w { unset -f -- \"\$FUNCNAME\"; __dsh_x \"\$FUNCNAME\" \"\$@\"; }"; fi; return 0; }; ` +
	`__dsh_end() { trap - EXIT DEBUG; local r=$1 c=$2 w= v; shift 2; __dsh_seen "$@"; if [ "$r" -gt 125 ]; then ` +
	`while [[ $c =~ $__dsh_set ]]; do c=${BASH_REMATCH[1]}; done; v="last ${c%%[[:space:]]*}"; ` +
	`if [ "$r" -lt 128 ] && [[ $c =~ $__dsh_word ]] && eval "w=${BASH_REMATCH[2]}" 2>/dev/null && [ -n "$w" ] && ` +
	`! type -- "$w" >/dev/null 2>&1 && ! type -- "${w%% *}" >/dev/null 2>&1; then v=missing; fi; ` +
	`__dsh_say "$v"; fi; exit "$r"; }; ` +
	`trap '__dsh_end $? "$BASH_COMMAND" "${PIPESTATUS[@]}"' EXIT; set -T; trap '__dsh_d "$BASH_COMMAND" "${PIPESTATUS[@]}"' DEBUG; `

// simpleLine is a line that is one command: assignments, then plain, quoted and
// variable words, with no operator, redirection or substitution.
var simpleLine = regexp.MustCompile(`^ *(?:[A-Za-z_]\w*=` + shellWord + `* +)*(` + shellWord + `+)(?: +` + shellWord + `+)* *$`)

const shellWord = `(?:[A-Za-z0-9_./:=@%+,~\-]|'[^'\n]*'|"(?:[^"\\$` + "`" + `\n]|\$\w+|\$\{\w+\})*"|\$\w+|\$\{\w+\})`

// shellWords cannot start a simple command whose program bash replaces itself by.
var shellWords = strings.Fields("if then else elif fi for while until do done case esac select function time coproc in eval source . trap exec command builtin")

// shellArgs are bash's arguments for line. A simple line needs no prologue: bash
// becomes its program, whose signal is then the process's own.
func shellArgs(line, name string) []string {
	m := simpleLine.FindStringSubmatch(line)
	if m == nil || slices.Contains(shellWords, m[1]) {
		line = shellPrologue + line
	}
	return []string{"-c", line, name}
}

// shellReport is what bash and the prologue said about a command line.
type shellReport struct {
	// codes says of an exit code how the last command that ended with it came by
	// it; seen are the codes a command ended with.
	codes map[int]string
	seen  map[int]bool
	// end is how the hook's own process ended, "" when nothing watched it or it
	// ended with an ordinary code.
	end           string
	missing, lost bool
	// absent says that a PowerShell line ended because its program could not start.
	absent bool
	// last is the last command's first word, "" when it is not known.
	last string
	// message is standard error from bash's last own message on; ends says that
	// nothing but that message's line follows.
	message string
	ends    bool
}

// What shellReport.codes and end say, in shellJob's words.
const (
	codeOwn    = "own"
	codeKilled = "killed"
	codeStart  = "start"
)

// killedMessage is how bash reports a program a signal ended: with its process id.
var killedMessage = regexp.MustCompile(`^line \d+: +\d+ `)

// readShell takes the reports out of stderr, where bash is called name.
func readShell(name string, stderr []byte) ([]byte, shellReport) {
	r := shellReport{codes: map[int]string{}, seen: map[int]bool{}}
	mark := regexp.MustCompile(name + `!([^\n]*)\n`)
	for _, m := range mark.FindAllSubmatch(stderr, -1) {
		verb, word, _ := strings.Cut(string(m[1]), " ")
		number, how, _ := strings.Cut(word, " ")
		n, _ := strconv.Atoi(number)
		switch verb {
		case "code":
			r.codes[n] = how
		case "end":
			r.end = how
		case "seen":
			r.seen[n] = true
		case "unsure":
			clear(r.codes)
		case "exec":
			// What came before ended with the shell.
			clear(r.codes)
			clear(r.seen)
		case "missing":
			r.missing = true
		case "absent":
			r.absent = true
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
	case r.message == "":
		return false
	case r.last == "":
		return r.ends
	}
	return slices.Contains([]string{"exit", "return"}, r.last) || strings.Contains(r.message, r.last)
}

// noAnswer is the failure an exit code stands for, none when the code is the
// hook's own answer. A hook file whose program is gone must not exit 127 and
// silently stop protecting (DH-ADR-XHOOKS-2), and a script's own exit 137 must
// not deny. watched says that shellWatch ran the hook: it reports on every code
// a signal could have given, so with no report a signal ended the watcher itself.
func noAnswer(code int, shell, watched bool, said shellReport) Output {
	switch {
	case code < 0:
		return Output{Failure: FailureKilled, Detail: "a signal ended the process"}
	case code >= ntStatusError:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("the process ended with status %#x", code)}
	case shell && code > shellMaxExit:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("the shell ended with status %#x", code)}
	case code == powershellFailed && said.absent:
		return Output{Failure: FailureStart, Detail: "PowerShell could not start the command"}
	case said.end == codeStart:
		return Output{Failure: FailureStart, Detail: fmt.Sprintf("the sandbox could not execute the command (exit code %d)", code)}
	case code > shellSignal && said.end == codeKilled:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("signal %d ended the hook", code-shellSignal)}
	case code > shellSignal && watched && said.end == "":
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("signal %d ended the shell that watched the hook", code-shellSignal)}
	case !shell || said.codes[code] == codeOwn:
	case said.codes[code] == codeStart:
		return Output{Failure: FailureStart, Detail: fmt.Sprintf("the shell could not execute the command (exit code %d)", code)}
	case code > shellSignal && said.codes[code] == codeKilled:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("signal %d ended the command", code-shellSignal)}
	case (code == shellInt || code == shellPipe) && said.seen[code]:
		return Output{Failure: FailureKilled, Detail: fmt.Sprintf("a signal may have ended the command (exit code %d)", code)}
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
