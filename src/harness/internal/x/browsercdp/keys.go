package browsercdp

import (
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/input"
)

// key is one key as the input domain wants it; text is what it enters.
type key struct {
	name, code, text string
	vk               int64
}

// named are the keys that go by a name, lower-cased.
var named = map[string]key{
	"enter": {"Enter", "Enter", "\r", 13}, "tab": {"Tab", "Tab", "", 9}, "escape": {"Escape", "Escape", "", 27},
	"backspace": {"Backspace", "Backspace", "", 8}, "delete": {"Delete", "Delete", "", 46}, "insert": {"Insert", "Insert", "", 45},
	"arrowup": {"ArrowUp", "ArrowUp", "", 38}, "arrowdown": {"ArrowDown", "ArrowDown", "", 40},
	"arrowleft": {"ArrowLeft", "ArrowLeft", "", 37}, "arrowright": {"ArrowRight", "ArrowRight", "", 39},
	"home": {"Home", "Home", "", 36}, "end": {"End", "End", "", 35},
	"pageup": {"PageUp", "PageUp", "", 33}, "pagedown": {"PageDown", "PageDown", "", 34},
	"space": {" ", "Space", " ", 32},
}

var modifiers = map[string]int64{"alt": 1, "control": 2, "ctrl": 2, "meta": 4, "shift": 8}

// parseKey reads a key: a name (Enter, ArrowDown, F5), one character, or either
// after modifiers (Shift+Tab, Control+a). Shift makes a letter upper-case.
func parseKey(s string) (key, int64, error) {
	rest, mods := strings.TrimSpace(s), int64(0)
	for {
		m, after, ok := strings.Cut(rest, "+")
		bit := modifiers[strings.ToLower(strings.TrimSpace(m))]
		if !ok || bit == 0 || after == "" {
			break
		}
		mods, rest = mods|bit, strings.TrimSpace(after)
	}
	if k, ok := named[strings.ToLower(rest)]; ok {
		return k, mods, nil
	}
	var n int64
	if _, err := fmt.Sscanf(strings.ToUpper(rest), "F%d", &n); err == nil && n >= 1 && n <= 12 {
		name := fmt.Sprintf("F%d", n)
		return key{name, name, "", 111 + n}, mods, nil
	}
	if r := []rune(rest); len(r) == 1 {
		if mods&modifiers["shift"] != 0 {
			rest = strings.ToUpper(rest)
		}
		k := key{name: rest, text: rest}
		switch up := strings.ToUpper(rest); {
		case up >= "A" && up <= "Z":
			k.code, k.vk = "Key"+up, int64(up[0])
		case up >= "0" && up <= "9":
			k.code, k.vk = "Digit"+up, int64(up[0])
		}
		return k, mods, nil
	}
	return key{}, 0, fmt.Errorf("browser: unknown key %q; use a name such as Enter, Escape or ArrowDown, or one character", s)
}

// events are the press and release of k; with Control, Alt or Meta held it
// enters no text.
func (k key) events(mods int64) []input.DispatchKeyEventParams {
	down := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeRawKeyDown, Key: k.name, Code: k.code, WindowsVirtualKeyCode: k.vk, NativeVirtualKeyCode: k.vk, Modifiers: mods}
	up := down
	up.Type = input.DispatchKeyEventTypeKeyUp
	if k.text != "" && mods&^modifiers["shift"] == 0 {
		down.Type, down.Text, down.UnmodifiedText = input.DispatchKeyEventTypeKeyDown, k.text, k.text
	}
	return []input.DispatchKeyEventParams{down, up}
}
