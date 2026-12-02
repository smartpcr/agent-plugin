package screen

import (
	"bytes"
	"strconv"
)

// view is the state a snapshot is written from, copied under the screen's mutex.
type view struct {
	primary      []row // retained history rows, then the primary screen rows
	alt          []row // the alternate screen, nil unless it is showing
	curRow       int
	curCol       int
	cursorHidden bool
	modes        []string // complete set-mode sequences, in a fixed order
	pen          Cell     // the drawing attributes later output is written with
	saved        *savedCursor
}

// serialize writes v as a byte stream that, fed to a fresh terminal of the same size,
// rebuilds its rows, colours, showing screen, modes and cursor (xterm.md R4).
func serialize(v view) []byte {
	var b bytes.Buffer
	var cur Cell
	for i, r := range v.primary {
		if i > 0 && !r.continues {
			resetSGR(&b, &cur)
			b.WriteString("\r\n")
		}
		next := i+1 < len(v.primary) && v.primary[i+1].continues
		writeCells(&b, &cur, r.cells, !next)
	}
	resetSGR(&b, &cur)
	// The save slot is rebuilt first: entering the alternate screen saves the
	// primary cursor and pen, which leaving it restores.
	if v.saved != nil {
		b.WriteString("\x1b[" + strconv.Itoa(v.saved.row+1) + ";" + strconv.Itoa(v.saved.col+1) + "H")
		setPen(&b, &cur, v.saved.pen)
		if v.alt == nil {
			b.WriteString("\x1b7")
		}
	}
	if v.alt != nil {
		b.WriteString("\x1b[?1049h")
		resetSGR(&b, &cur)
		for i, r := range v.alt {
			b.WriteString("\x1b[" + strconv.Itoa(i+1) + ";1H")
			writeCells(&b, &cur, r.cells, true)
			resetSGR(&b, &cur)
		}
	}
	for _, m := range v.modes {
		b.WriteString(m)
	}
	resetSGR(&b, &cur)
	b.WriteString("\x1b[" + strconv.Itoa(v.curRow+1) + ";" + strconv.Itoa(v.curCol+1) + "H")
	setPen(&b, &cur, v.pen)
	if v.cursorHidden {
		b.WriteString("\x1b[?25l")
	}
	return b.Bytes()
}

// writeCells writes one row; trim drops trailing default blanks, which a row that the
// next row continues must keep so the terminal wraps at the same column.
func writeCells(b *bytes.Buffer, cur *Cell, cells []Cell, trim bool) {
	end := len(cells)
	if trim {
		for end > 0 && cells[end-1].blank() {
			end--
		}
	}
	for _, c := range cells[:end] {
		if c.Spacer {
			continue
		}
		if c.Fg != cur.Fg || c.Bg != cur.Bg || c.Attrs != cur.Attrs {
			writeSGR(b, c)
			cur.Fg, cur.Bg, cur.Attrs = c.Fg, c.Bg, c.Attrs
		}
		if c.Ch == 0 {
			b.WriteByte(' ')
		} else {
			b.WriteRune(c.Ch)
		}
	}
}

// setPen makes c's attributes the current ones.
func setPen(b *bytes.Buffer, cur *Cell, c Cell) {
	if c.Fg != cur.Fg || c.Bg != cur.Bg || c.Attrs != cur.Attrs {
		writeSGR(b, c)
		cur.Fg, cur.Bg, cur.Attrs = c.Fg, c.Bg, c.Attrs
	}
}

func resetSGR(b *bytes.Buffer, cur *Cell) {
	if cur.Fg != (Color{}) || cur.Bg != (Color{}) || cur.Attrs != 0 {
		b.WriteString("\x1b[0m")
		*cur = Cell{}
	}
}

var attrCodes = [...]struct {
	a    Attr
	code string
}{
	{AttrBold, "1"}, {AttrDim, "2"}, {AttrItalic, "3"}, {AttrUnderline, "4"},
	{AttrBlink, "5"}, {AttrReverse, "7"}, {AttrHidden, "8"}, {AttrStrike, "9"},
}

// writeSGR writes the whole attribute state of c from a reset, so no earlier
// attribute can leak into it. Underline goes in its own sequence: go-headless-term
// v1.0.9 reads the parameter after a 4 as an underline style ("4;5" loses the blink).
func writeSGR(b *bytes.Buffer, c Cell) {
	b.WriteString("\x1b[0")
	for _, ac := range attrCodes {
		if c.Attrs&ac.a != 0 && ac.a != AttrUnderline {
			b.WriteString(";" + ac.code)
		}
	}
	writeColor(b, c.Fg, 30, 90, "38")
	writeColor(b, c.Bg, 40, 100, "48")
	b.WriteByte('m')
	if c.Attrs&AttrUnderline != 0 {
		b.WriteString("\x1b[4m")
	}
}

func writeColor(b *bytes.Buffer, c Color, base, bright int, ext string) {
	switch c.Kind {
	case colorPalette:
		switch {
		case c.V < 8:
			b.WriteString(";" + strconv.Itoa(base+int(c.V)))
		case c.V < 16:
			b.WriteString(";" + strconv.Itoa(bright+int(c.V)-8))
		default:
			b.WriteString(";" + ext + ";5;" + strconv.FormatUint(uint64(c.V), 10))
		}
	case colorRGB:
		b.WriteString(";" + ext + ";2;" + strconv.FormatUint(uint64(c.V>>16&0xff), 10) + ";" +
			strconv.FormatUint(uint64(c.V>>8&0xff), 10) + ";" + strconv.FormatUint(uint64(c.V&0xff), 10))
	}
}
