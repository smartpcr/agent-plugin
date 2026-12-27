// Package screen is the host-side terminal emulator of a terminal session
// (DH-D-EXEC-6, C113): the Screen interface, its one adapter over the emulator module
// (DH-ADR-XTERM-1, headless.go is the only importer) and the harness-owned text yield,
// marks and snapshot serializer (DH-ADR-XTERM-2), which read harness cells only.
package screen

import (
	"errors"
	"strings"
)

// Stable reasons a screen reports (docs/harness/libs/xterm.md R7, R9).
const (
	ReasonClosed = "screen/closed"
	ReasonBroken = "screen/emulator-failed"
)

var (
	errClosed = errors.New(ReasonClosed)
	errBroken = errors.New(ReasonBroken)
)

// Screen is the emulator state of one terminal. One mutex covers Write and every
// read, so a reader sees the state after a whole prefix of the written chunks.
type Screen interface {
	// Write applies output and returns the replies the emulator produced for it.
	Write(p []byte) (replies []byte, err error)
	Resize(cols, rows int) error
	Alternate() bool
	// CursorKeys reports whether application cursor keys (DECCKM) are on.
	CursorKeys() bool
	// Lines returns the joined, right-trimmed lines from the mark (zero Mark: all
	// retained); truncated is true when the marked row has left the history.
	Lines(from Mark) (lines []string, truncated bool)
	CursorPrefix() string
	Mark() Mark
	// Snapshot is the byte stream that restores this view in a fresh xterm.js.
	Snapshot() []byte
	// Err is nil, or the stable error reads fail with after Close or a broken emulator.
	Err() error
	Close()
}

// Mark is a position on one screen: on the primary screen the absolute row number
// (rows ever evicted plus the screen row), on the alternate screen the screen row.
type Mark struct {
	row int64
	alt bool
	set bool
}

// Options size a screen; zero values take the execution.md shellpty defaults.
type Options struct {
	Cols, Rows int
	History    int // retained history rows; negative keeps none
	ReplyLimit int // bytes of replies held per Write; the excess is dropped and counted
}

func (o Options) withDefaults() Options {
	if o.Cols <= 0 {
		o.Cols = 160
	}
	if o.Rows <= 0 {
		o.Rows = 40
	}
	if o.History == 0 {
		o.History = 10000
	} else if o.History < 0 {
		o.History = 0
	}
	if o.ReplyLimit <= 0 {
		o.ReplyLimit = 4096
	}
	return o
}

// Color is a harness colour: the default, a palette index or a 24-bit value.
type Color struct {
	Kind uint8 // colorDefault, colorPalette, colorRGB
	V    uint32
}

const (
	colorDefault uint8 = iota
	colorPalette
	colorRGB
)

// Attr is the set of character attributes the serializer writes.
type Attr uint16

const (
	AttrBold Attr = 1 << iota
	AttrDim
	AttrItalic
	AttrUnderline
	AttrBlink
	AttrReverse
	AttrHidden
	AttrStrike
)

// Cell is one grid cell in harness form; Spacer is the right half of a wide rune.
type Cell struct {
	Ch     rune
	Fg, Bg Color
	Attrs  Attr
	Spacer bool
}

func (c Cell) blank() bool {
	return (c.Ch == 0 || c.Ch == ' ') && c.Fg == (Color{}) && c.Bg == (Color{}) && c.Attrs == 0
}

// row is one grid row; continues means it carries on the row above (xterm.js's flag).
type row struct {
	cells     []Cell
	continues bool
}

// joinLines turns rows into lines: a row that continues joins the line above, and
// each line is right-trimmed; trailing empty lines are dropped.
func joinLines(rows []row) []string {
	var out []string
	var b strings.Builder
	for i, r := range rows {
		if i > 0 && !r.continues {
			out = append(out, strings.TrimRight(b.String(), " "))
			b.Reset()
		}
		for _, c := range r.cells {
			if c.Spacer {
				continue
			}
			if c.Ch == 0 {
				b.WriteByte(' ')
			} else {
				b.WriteRune(c.Ch)
			}
		}
	}
	if len(rows) > 0 {
		out = append(out, strings.TrimRight(b.String(), " "))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}
