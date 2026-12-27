package termtools

import (
	"strconv"
	"strings"
)

// keyHelp names the keys for the model.
const keyHelp = "enter, tab, shift-tab, escape, backspace, delete, insert, space, up, down, left, right, home, end, page-up, page-down, f1 to f12, ctrl-<letter> or alt-<letter>"

// named are xterm's bytes for the keys that have no modifier form here.
var named = map[string]string{
	"enter": "\r", "tab": "\t", "shift-tab": "\x1b[Z", "escape": "\x1b", "esc": "\x1b", "backspace": "\x7f", "space": " ",
	"delete": "\x1b[3~", "insert": "\x1b[2~",
	"page-up": "\x1b[5~", "page-down": "\x1b[6~", "ctrl-space": "\x00",
}

// cursor are the final bytes of the keys whose form follows the terminal's
// cursor key mode.
var cursor = map[string]string{"up": "A", "down": "B", "right": "C", "left": "D", "home": "H", "end": "F"}

// functions are f1 to f12.
var functions = []string{"\x1bOP", "\x1bOQ", "\x1bOR", "\x1bOS", "\x1b[15~", "\x1b[17~", "\x1b[18~", "\x1b[19~", "\x1b[20~", "\x1b[21~", "\x1b[23~", "\x1b[24~"}

// keyBytes is what a keyboard sends for the named key, in any letter case.
// application is whether the program turned application cursor keys on
// (terminal.Info.CursorKeys): it then looks for ESC O A, not ESC [ A.
func keyBytes(name string, application bool) ([]byte, bool) {
	k := strings.ToLower(name)
	if final, ok := cursor[k]; ok {
		if application {
			return []byte("\x1bO" + final), true
		}
		return []byte("\x1b[" + final), true
	}
	if s, ok := named[k]; ok {
		return []byte(s), true
	}
	if num, ok := strings.CutPrefix(k, "f"); ok {
		n, err := strconv.Atoi(num)
		if err != nil || n < 1 || n > len(functions) {
			return nil, false
		}
		return []byte(functions[n-1]), true
	}
	mod, c, ok := strings.Cut(k, "-")
	if !ok || len(c) != 1 {
		return nil, false
	}
	letter := c[0] >= 'a' && c[0] <= 'z'
	switch {
	case mod == "ctrl" && (letter || strings.Contains(`[\]^_`, c)):
		return []byte{c[0] & 0x1f}, true
	case mod == "alt" && letter:
		return []byte{0x1b, c[0]}, true
	}
	return nil, false
}
