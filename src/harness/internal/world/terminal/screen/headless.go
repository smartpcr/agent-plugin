package screen

import (
	"errors"
	"image/color"
	"sync"
	"unicode"
	"unicode/utf8"

	ansicode "github.com/danielgatis/go-ansicode"
	ht "github.com/danielgatis/go-headless-term"
	"golang.org/x/text/unicode/norm"
)

// headless adapts go-headless-term to Screen. This is the only file that imports an
// emulator module (DH-ADR-XTERM-1); everything above it reads harness cells.
type headless struct {
	mu      sync.Mutex
	term    *ht.Terminal
	hist    *history
	replies replyBuf
	// primary is the primary screen copied as the alternate screen is entered: the
	// module exposes only the showing buffer, and the snapshot needs both.
	primary []row
	// pen mirrors the module's drawing attributes, which it keeps private: a 1x1
	// emulator fed the same SGR, save, restore and reset calls; penCell reads it.
	pen *ht.Terminal
	// saved is the DECSC slot (also filled by entering the alternate screen),
	// which leaving the alternate screen or a DECRC restores.
	saved *savedCursor
	err   error
}

// savedCursor is the cursor position and pen of the save slot.
type savedCursor struct {
	row, col int
	pen      Cell
}

// New returns a screen of the given size over the emulator module.
func New(o Options) Screen {
	o = o.withDefaults()
	s := &headless{hist: &history{max: o.History}, replies: replyBuf{limit: o.ReplyLimit}}
	s.pen = ht.New(ht.WithSize(1, 1))
	swap := ansicode.TerminalModeSwapScreenAndSetRestoreCursor
	mw := &ht.Middleware{
		Input: func(r rune, next func(rune)) {
			if !s.combine(r) {
				next(r)
			}
		},
		// An erase that starts at a row's first column ends the line above there, as
		// xterm.js does; line editors redraw a wrapped command line so (DH-T-XTERM-9).
		ClearLine: func(m ansicode.LineClearMode, next func(ansicode.LineClearMode)) {
			row, col := s.term.CursorPos()
			next(m)
			if m == ansicode.LineClearModeAll || m == ansicode.LineClearModeRight && col == 0 {
				s.unwrap(row)
			}
		},
		ClearScreen: func(m ansicode.ClearMode, next func(ansicode.ClearMode)) {
			row, col := s.term.CursorPos()
			next(m)
			from, to := 0, -1
			switch m {
			case ansicode.ClearModeBelow:
				from, to = row+1, s.term.Rows()-1
				if col == 0 {
					from = row
				}
			case ansicode.ClearModeAbove:
				to = row
				if col+1 >= s.term.Cols() {
					to = row + 1
				}
			case ansicode.ClearModeAll:
				to = s.term.Rows() - 1
			}
			for r := from; r <= to; r++ {
				s.unwrap(r)
			}
		},
		SetMode: func(m ansicode.TerminalMode, next func(ansicode.TerminalMode)) {
			if m == swap && !s.term.IsAlternateScreen() {
				s.primary = s.gridRows()
				s.save()
			}
			next(m)
		},
		UnsetMode: func(m ansicode.TerminalMode, next func(ansicode.TerminalMode)) {
			if m == swap {
				if s.term.IsAlternateScreen() {
					s.pen.RestoreCursorPosition()
				}
				s.primary = nil
			}
			next(m)
		},
		SetTerminalCharAttribute: func(a ansicode.TerminalCharAttribute, next func(ansicode.TerminalCharAttribute)) {
			next(a)
			s.pen.SetTerminalCharAttribute(a)
		},
		SaveCursorPosition: func(next func()) {
			s.save()
			next()
		},
		RestoreCursorPosition: func(next func()) {
			next()
			s.pen.RestoreCursorPosition()
		},
		ResetState: func(next func()) {
			next()
			s.pen.ResetState()
		},
	}
	s.term = ht.New(ht.WithSize(o.Rows, o.Cols), ht.WithScrollback(s.hist),
		ht.WithPTYWriter(&s.replies), ht.WithMiddleware(mw))
	return s
}

// unwrap makes row start a line of its own; the module flags the row above.
func (s *headless) unwrap(row int) {
	if row > 0 && row < s.term.Rows() {
		s.term.SetWrapped(row-1, false)
	}
}

// combine joins a combining mark to the character before the cursor, which the
// module would drop: a cell holds one rune, so the pair is kept in its composed
// (NFC) form, canonically equal to what xterm.js shows. A mark with no composed
// form, or with nothing before it, is dropped as before.
func (s *headless) combine(r rune) bool {
	if !unicode.In(r, unicode.Mn, unicode.Me) {
		return false
	}
	row, col := s.term.CursorPos()
	c := s.term.Cell(row, col-1)
	if c != nil && c.Flags&ht.CellFlagWideCharSpacer != 0 {
		c = s.term.Cell(row, col-2)
	}
	if c == nil || c.Char == 0 {
		return true
	}
	if comp := norm.NFC.String(string(c.Char) + string(r)); utf8.RuneCountInString(comp) == 1 {
		c.Char, _ = utf8.DecodeRuneInString(comp)
	}
	return true
}

// save records the save slot as the module is about to fill it.
func (s *headless) save() {
	r, c := s.term.CursorPos()
	s.saved = &savedCursor{row: r, col: c, pen: s.penCell()}
	s.pen.SaveCursorPosition()
}

// penCell is the current drawing attributes, read by drawing a cell on the mirror.
func (s *headless) penCell() Cell {
	s.pen.Goto(0, 0)
	s.pen.Input('x')
	c := cellOf(s.pen.Cell(0, 0))
	return Cell{Fg: c.Fg, Bg: c.Bg, Attrs: c.Attrs}
}

func (s *headless) Write(p []byte) (replies []byte, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	defer s.recoverBroken(&err)
	s.replies.buf = s.replies.buf[:0]
	if _, err := s.term.Write(p); err != nil {
		return nil, err
	}
	if len(s.replies.buf) == 0 {
		return nil, nil
	}
	return append([]byte(nil), s.replies.buf...), nil
}

// recoverBroken turns a panic in the module into the stable broken state: the
// session keeps its process, and every later read fails (xterm.md R9).
func (s *headless) recoverBroken(err *error) {
	if r := recover(); r != nil {
		s.err = errBroken
		*err = errBroken
	}
}

func (s *headless) Resize(cols, rows int) (err error) {
	if cols <= 0 || rows <= 0 {
		return errors.New("screen/bad-size")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	defer s.recoverBroken(&err)
	s.term.Resize(rows, cols)
	return nil
}

func (s *headless) Alternate() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err == nil && s.term.IsAlternateScreen()
}

func (s *headless) CursorKeys() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err == nil && s.term.HasMode(ht.ModeCursorKeys)
}

func (s *headless) Lines(from Mark) ([]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, false
	}
	if s.term.IsAlternateScreen() {
		rows := s.gridRows()
		if from.set && from.alt {
			rows = fromRow(rows, from.row)
		}
		return joinLines(rows), false
	}
	all := s.primaryRows()
	if !from.set {
		return joinLines(all), false
	}
	if from.alt {
		return joinLines(all[len(s.hist.lines):]), false
	}
	start := from.row - (s.hist.evicted - int64(len(s.hist.lines)))
	return joinLines(fromRow(all, start)), start < 0
}

// fromRow drops the rows before start (clamped at zero); the first kept row starts a line.
func fromRow(rows []row, start int64) []row {
	if start < 0 {
		start = 0
	}
	if start >= int64(len(rows)) {
		return nil
	}
	rows = rows[start:]
	rows[0].continues = false
	return rows
}

func (s *headless) CursorPrefix() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return ""
	}
	r, c := s.term.CursorPos()
	cells := make([]Cell, 0, c)
	for col := 0; col < c; col++ {
		cells = append(cells, cellOf(s.term.Cell(r, col)))
	}
	var b []rune
	for _, x := range cells {
		switch {
		case x.Spacer:
		case x.Ch == 0:
			b = append(b, ' ')
		default:
			b = append(b, x.Ch)
		}
	}
	return string(b)
}

func (s *headless) Mark() Mark {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return Mark{}
	}
	r, _ := s.term.CursorPos()
	if s.term.IsAlternateScreen() {
		return Mark{row: int64(r), alt: true, set: true}
	}
	return Mark{row: s.hist.evicted + int64(r), set: true}
}

// modeSeqs lists the input-affecting modes a re-attached tab needs, in snapshot order.
var modeSeqs = [...]struct {
	m   ht.TerminalMode
	seq string
}{
	{ht.ModeCursorKeys, "\x1b[?1h"},
	{ht.ModeReportMouseClicks, "\x1b[?1000h"},
	{ht.ModeReportCellMouseMotion, "\x1b[?1002h"},
	{ht.ModeReportAllMouseMotion, "\x1b[?1003h"},
	{ht.ModeReportFocusInOut, "\x1b[?1004h"},
	{ht.ModeSGRMouse, "\x1b[?1006h"},
	{ht.ModeBracketedPaste, "\x1b[?2004h"},
	{ht.ModeKeypadApplication, "\x1b="},
}

func (s *headless) Snapshot() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil
	}
	v := view{primary: s.primaryRows(), cursorHidden: !s.term.CursorVisible()}
	if s.term.IsAlternateScreen() {
		v.alt = s.gridRows()
	}
	v.curRow, v.curCol = s.term.CursorPos()
	v.pen, v.saved = s.penCell(), s.saved
	for _, m := range modeSeqs {
		if s.term.HasMode(m.m) {
			v.modes = append(v.modes, m.seq)
		}
	}
	return serialize(v)
}

func (s *headless) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close drops the grid and the history; nothing else belongs to the emulator.
func (s *headless) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = errClosed
	s.term, s.hist, s.primary, s.pen, s.saved = nil, nil, nil, nil, nil
}

// droppedReplies is the count of reply bytes dropped over the bound.
func (s *headless) droppedReplies() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replies.dropped
}

// gridRows copies the showing screen; the module flags the row that overflowed,
// harness rows flag the row that continues it.
func (s *headless) gridRows() []row {
	rows, cols := s.term.Rows(), s.term.Cols()
	out := make([]row, rows)
	for r := range out {
		cells := make([]Cell, cols)
		for c := range cells {
			cells[c] = cellOf(s.term.Cell(r, c))
		}
		out[r] = row{cells: cells, continues: r > 0 && s.term.IsWrapped(r-1)}
	}
	return out
}

// primaryRows is the retained history then the primary screen. A history row's
// wrapped flag is lost on eviction, so a row continues the one above when that row
// ends in a non-blank cell (the approximation xterm.md section 5 records).
func (s *headless) primaryRows() []row {
	screen := s.primary
	if !s.term.IsAlternateScreen() {
		screen = s.gridRows()
	}
	out := make([]row, 0, len(s.hist.lines)+len(screen))
	for i, l := range s.hist.lines {
		cells := make([]Cell, len(l))
		for c := range l {
			cells[c] = cellOf(&l[c])
		}
		out = append(out, row{cells: cells, continues: i > 0 && endsFull(out[i-1])})
	}
	for i, r := range screen {
		if i == 0 && len(out) > 0 {
			r.continues = endsFull(out[len(out)-1])
		}
		out = append(out, r)
	}
	return out
}

func endsFull(r row) bool {
	n := len(r.cells)
	return n > 0 && r.cells[n-1].Ch != 0 && r.cells[n-1].Ch != ' '
}

var attrFlags = [...]struct {
	f ht.CellFlags
	a Attr
}{
	{ht.CellFlagBold, AttrBold}, {ht.CellFlagDim, AttrDim}, {ht.CellFlagItalic, AttrItalic},
	{ht.CellFlagUnderline | ht.CellFlagDoubleUnderline | ht.CellFlagCurlyUnderline |
		ht.CellFlagDottedUnderline | ht.CellFlagDashedUnderline, AttrUnderline},
	{ht.CellFlagBlinkSlow | ht.CellFlagBlinkFast, AttrBlink}, {ht.CellFlagReverse, AttrReverse},
	{ht.CellFlagHidden, AttrHidden}, {ht.CellFlagStrike, AttrStrike},
}

func cellOf(c *ht.Cell) Cell {
	if c == nil {
		return Cell{}
	}
	out := Cell{Ch: c.Char, Fg: colorOf(c.Fg), Bg: colorOf(c.Bg), Spacer: c.Flags&ht.CellFlagWideCharSpacer != 0}
	for _, af := range attrFlags {
		if c.Flags&af.f != 0 {
			out.Attrs |= af.a
		}
	}
	return out
}

func colorOf(c color.Color) Color {
	switch v := c.(type) {
	case *ht.IndexedColor:
		return Color{Kind: colorPalette, V: uint32(v.Index)}
	case *ht.NamedColor:
		if v.Name >= 0 && v.Name < 16 {
			return Color{Kind: colorPalette, V: uint32(v.Name)}
		}
	case color.RGBA:
		return Color{Kind: colorRGB, V: uint32(v.R)<<16 | uint32(v.G)<<8 | uint32(v.B)}
	}
	return Color{}
}

// history is the emulator's scrollback, owned by the screen and guarded by its mutex
// (the module calls it only from inside Write and Resize). evicted counts every row
// ever pushed, less those popped back on a resize, so marks stay absolute.
type history struct {
	lines   [][]ht.Cell
	max     int
	evicted int64
}

func (h *history) Push(line []ht.Cell) {
	h.lines = append(h.lines, append([]ht.Cell(nil), line...))
	h.evicted++
	h.trim()
}

func (h *history) Pop() []ht.Cell {
	if len(h.lines) == 0 {
		return nil
	}
	l := h.lines[len(h.lines)-1]
	h.lines = h.lines[:len(h.lines)-1]
	h.evicted--
	return l
}

func (h *history) Len() int { return len(h.lines) }

func (h *history) Line(i int) []ht.Cell {
	if i < 0 || i >= len(h.lines) {
		return nil
	}
	return h.lines[i]
}

func (h *history) Clear()            { h.lines = nil }
func (h *history) SetMaxLines(m int) { h.max = m; h.trim() }
func (h *history) MaxLines() int     { return h.max }

func (h *history) trim() {
	if n := len(h.lines) - h.max; n > 0 {
		clear(h.lines[:n])
		h.lines = h.lines[n:]
	}
}

// replyBuf holds the replies of one Write up to its limit; the rest is dropped and
// counted, since a reply only matters to the program that asked (xterm.md R2).
type replyBuf struct {
	buf     []byte
	limit   int
	dropped int
}

func (r *replyBuf) Write(p []byte) (int, error) {
	n := len(p)
	if room := max(r.limit-len(r.buf), 0); room < n {
		r.dropped += n - room
		p = p[:room]
	}
	r.buf = append(r.buf, p...)
	return n, nil
}
