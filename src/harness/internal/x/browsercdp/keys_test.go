package browsercdp

import "testing"

// TestShiftedLetter: Shift makes a letter upper-case in the key's name and in
// what it enters, other modifiers held or not; without Shift it stays as given.
func TestShiftedLetter(t *testing.T) {
	for _, c := range []struct{ press, name, code, text string }{
		{"a", "a", "KeyA", "a"},
		{"Shift+é", "É", "", "É"},
		{"Control+a", "a", "KeyA", ""},
		{"Control+Shift+a", "A", "KeyA", ""},
	} {
		k, mods, err := parseKey(c.press)
		if err != nil {
			t.Fatal(err)
		}
		evs := k.events(mods)
		if down := evs[0]; down.Key != c.name || down.Code != c.code || down.Text != c.text || down.UnmodifiedText != c.text {
			t.Errorf("%s: the press is %+v, want key %q, code %q, text %q", c.press, down, c.name, c.code, c.text)
		}
		if up := evs[1]; up.Key != c.name {
			t.Errorf("%s: the release is of %q, want %q", c.press, up.Key, c.name)
		}
	}
}
