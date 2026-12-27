package screen

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

func write(t *testing.T, s Screen, data string) []byte {
	t.Helper()
	r, err := s.Write([]byte(data))
	if err != nil {
		t.Fatalf("Write(%q): %v", data, err)
	}
	return r
}

// readable spells a snapshot one line per row break, with ESC and CR visible, so the
// golden survives the repository's eol=lf checkout and reads in a diff.
func readable(b []byte) string {
	s := strings.NewReplacer("\x1b", `\e`, "\r\n", "\\r\\n\n").Replace(string(b))
	return s + "\n"
}

// restoreStream has history, colours (palette, bright, 256, RGB), attributes, a
// wrapped line, cursor moves, bracketed paste, a hidden cursor and the alternate
// screen, entered with a magenta pen at (2,6) and left with a cyan pen active.
const restoreStream = "\x1b[31mred\x1b[0m plain\r\n" +
	"\x1b[1;44mbold on blue\x1b[0m\r\n" +
	"a line longer than twenty columns wraps\r\n" +
	"\x1b[93mbright\x1b[0m \x1b[5;38;5;200m\x1b[4mix\x1b[0m\r\n" +
	"four\r\nfive\r\nsix\r\nseven" +
	"\x1b[2;3H\x1b[7mrev\x1b[0m\x1b[?2004h\x1b[35m" +
	"\x1b[?1049h\x1b[0m\x1b[H\x1b[32malt page\x1b[0m\x1b[3;5H\x1b[38;2;1;2;3mrgb\x1b[0m" +
	"\x1b[2;2H\x1b[?25l\x1b[36m"

//dsh:test DH-T-XTERM-4
func TestSnapshotRestoresAView(t *testing.T) {
	opts := Options{Cols: 20, Rows: 6, History: 100}
	s := New(opts)
	defer s.Close()
	write(t, s, restoreStream)
	snap := s.Snapshot()
	golden.Assert(t, "screen/restore", readable(snap))

	// The snapshot fed to a fresh screen rebuilds the same view, on both screens.
	r := New(opts)
	defer r.Close()
	write(t, r, string(snap))
	if got := r.Snapshot(); string(got) != string(snap) {
		t.Fatalf("restored snapshot differs:\n%s\nwant:\n%s", readable(got), readable(snap))
	}
	if !r.Alternate() {
		t.Fatal("restored screen is not showing the alternate screen")
	}
	// Later output lands where, and in the colours, it would on the original: Q in
	// the active cyan pen at the alternate cursor; after leaving, Z in the saved
	// magenta pen at the saved primary cursor.
	for _, sc := range []Screen{s, r} {
		write(t, sc, "Q\x1b[?1049lZ")
	}
	if got, want := r.Snapshot(), s.Snapshot(); string(got) != string(want) {
		t.Fatalf("after later output the restored screen differs:\n%s\nwant:\n%s", readable(got), readable(want))
	}
	if got := s.CursorPrefix(); got != "brrevZ" {
		t.Fatalf("the original resumed at %q, want \"brrevZ\"", got)
	}
	want, _ := s.Lines(Mark{})
	got, _ := r.Lines(Mark{})
	if !slices.Equal(got, want) {
		t.Fatalf("primary lines after leaving the alternate screen:\n got %q\nwant %q", got, want)
	}
	if !slices.Contains(want, "a line longer than twenty columns wraps") {
		t.Fatalf("wrapped line not joined: %q", want)
	}
}

func TestCursorKeysFollowTheProgram(t *testing.T) {
	s := New(Options{Cols: 20, Rows: 5})
	for _, c := range []struct {
		out  string
		want bool
	}{{"$ ", false}, {"\x1b[?1h", true}, {"\x1b[?1l", false}, {"\x1b[?1h\x1bc", false}, {"\x1b[?1h", true}} {
		write(t, s, c.out)
		if got := s.CursorKeys(); got != c.want {
			t.Errorf("after %q: %v, want %v", c.out, got, c.want)
		}
	}
	s.Close()
	if s.CursorKeys() {
		t.Error("a closed screen reports application cursor keys")
	}
}

//dsh:test DH-T-XTERM-2
func TestQueriesReplyInOrderAndAreBounded(t *testing.T) {
	s := New(Options{Cols: 20, Rows: 5, ReplyLimit: 16})
	defer s.Close()
	if got := string(write(t, s, "\x1b[2;3H\x1b[6n\x1b[5n")); got != "\x1b[2;3R\x1b[0n" {
		t.Fatalf("replies = %q", got)
	}
	if got := write(t, s, strings.Repeat("\x1b[6n", 100)); len(got) != 16 {
		t.Fatalf("flood replies = %d bytes, want the 16-byte bound", len(got))
	}
	if d := s.(*headless).droppedReplies(); d != 100*len("\x1b[2;3R")-16 {
		t.Fatalf("dropped = %d", d)
	}
}

//dsh:test DH-T-XTERM-5
//dsh:test DH-T-XTERM-6
func TestLinesFollowMarksAndScreens(t *testing.T) {
	s := New(Options{Cols: 10, Rows: 3, History: 2})
	defer s.Close()
	write(t, s, "first\r\n")
	m := s.Mark()
	write(t, s, "0123456789abc  \r\nnext")
	if got, trunc := s.Lines(m); trunc || !slices.Equal(got, []string{"0123456789abc", "next"}) {
		t.Fatalf("Lines(mark) = %q truncated=%v", got, trunc)
	}
	for i := range 6 {
		write(t, s, fmt.Sprintf("\r\nl%d", i))
	}
	if _, trunc := s.Lines(m); !trunc {
		t.Fatal("mark past the history bound is not reported truncated")
	}
	write(t, s, "\x1b[?1049h\x1b[Hpage")
	if got, _ := s.Lines(m); !slices.Equal(got, []string{"page"}) {
		t.Fatalf("alternate Lines = %q, want the whole page", got)
	}
	write(t, s, "\x1b[?1049l")
	if got, _ := s.Lines(Mark{}); !slices.Contains(got, "l5") {
		t.Fatalf("primary lines lost after the alternate screen: %q", got)
	}
}

//dsh:test DH-T-XTERM-8
func TestCursorPrefixReadsCellsNotBytes(t *testing.T) {
	for _, in := range []string{"dsh> ", "x\r\ndsh>\x1b[C"} {
		s := New(Options{Cols: 20, Rows: 4})
		write(t, s, in)
		if got := s.CursorPrefix(); got != "dsh> " {
			t.Errorf("CursorPrefix after %q = %q", in, got)
		}
		s.Close()
	}
}

//dsh:test DH-T-XTERM-7
func TestResizeAndClose(t *testing.T) {
	s := New(Options{Cols: 20, Rows: 10})
	write(t, s, "\x1b[9;18H")
	if err := s.Resize(0, 5); err == nil {
		t.Fatal("zero width accepted")
	}
	if err := s.Resize(8, 4); err != nil {
		t.Fatal(err)
	}
	if r, c := s.(*headless).term.CursorPos(); r >= 4 || c >= 8 {
		t.Fatalf("cursor (%d,%d) outside the 8x4 grid", r, c)
	}
	s.Close()
	if _, err := s.Write([]byte("x")); !errors.Is(err, errClosed) || s.Err().Error() != ReasonClosed {
		t.Fatalf("Write after Close = %v, Err = %v", err, s.Err())
	}
	if l, _ := s.Lines(Mark{}); l != nil || s.Snapshot() != nil || s.Resize(5, 5) == nil {
		t.Fatal("reads after Close did not fail")
	}
}
