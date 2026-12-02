package screen

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"
)

// conformanceRung is the rung of DH-ADR-EXEC-5's fallback ladder this gate selected:
// go-headless-term passes the must tier, so charmbracelet/x/vt and an own line
// screen are not needed. A change of emulator re-runs the gate and updates it.
const conformanceRung = "go-headless-term v1.0.9"

// xtermRef is a recording's reference, written by testdata/xterm/gen.mjs from
// xterm.js: a frame at each offset where the recording sent keys, and at its end.
type xtermRef struct {
	Cols, Rows int
	Tier       string
	Xterm      string
	Frames     []xtermFrame
}

type xtermFrame struct {
	At        int
	Alternate bool
	Cursor    [2]int
	History   []string
	Screen    []xtermRow
}

type xtermRow struct {
	Text    string
	Wrapped bool
	Attrs   [][3]any
}

// grid is the adapter's state in the reference's terms.
type grid struct {
	alternate bool
	cursor    [2]int
	history   []string
	text      []string
	wrapped   []bool
	attrs     [][]string
}

func (s *headless) grid() grid {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := grid{alternate: s.term.IsAlternateScreen()}
	g.cursor[0], g.cursor[1] = s.term.CursorPos()
	if !g.alternate {
		for _, l := range s.hist.lines {
			cells := make([]Cell, len(l))
			for i := range l {
				cells[i] = cellOf(&l[i])
			}
			g.history = append(g.history, rowText(cells))
		}
	}
	for _, r := range s.gridRows() {
		g.text = append(g.text, rowText(r.cells))
		g.wrapped = append(g.wrapped, r.continues)
		g.attrs = append(g.attrs, attrRuns(r.cells))
	}
	return g
}

// rowText is a row as xterm.js's translateToString(true) gives it.
func rowText(cells []Cell) string {
	var b strings.Builder
	for _, c := range cells {
		switch {
		case c.Spacer:
		case c.Ch == 0:
			b.WriteByte(' ')
		default:
			b.WriteRune(c.Ch)
		}
	}
	return strings.TrimRight(b.String(), " ")
}

// attrRuns spells each cell's attributes as gen.mjs does, run-length encoded.
func attrRuns(cells []Cell) []string {
	var out []string
	start, cur := 0, ""
	flush := func(end int) {
		if cur != "" {
			out = append(out, fmt.Sprintf("%d+%d:%s", start, end-start, cur))
		}
	}
	for i, c := range cells {
		p := penKey(c)
		if p != cur {
			flush(i)
			start, cur = i, p
		}
	}
	flush(len(cells))
	return out
}

func penKey(c Cell) string {
	col := func(c Color) string {
		switch c.Kind {
		case colorPalette:
			return fmt.Sprintf("p%d", c.V)
		case colorRGB:
			return fmt.Sprintf("r%06x", c.V)
		}
		return ""
	}
	var fl strings.Builder
	for i, k := range "bdiukrhs" {
		if c.Attrs&(1<<i) != 0 {
			fl.WriteRune(k)
		}
	}
	if fg, bg := col(c.Fg), col(c.Bg); fg != "" || bg != "" || fl.Len() > 0 {
		return fg + "/" + bg + "/" + fl.String()
	}
	return ""
}

// refText is a reference row as the harness reads text: a cell holds one rune, so
// a combining sequence is in its canonically equal composed form (headless.combine),
// and trailing blanks are dropped (xterm.md R5) -- the module has no unwritten-cell
// state to tell a written trailing space from an empty cell; attrs still compare
// a coloured one.
func refText(s string) string {
	return strings.TrimRight(norm.NFC.String(s), " ")
}

func refRuns(r xtermRow) []string {
	out := make([]string, 0, len(r.Attrs))
	for _, a := range r.Attrs {
		out = append(out, fmt.Sprintf("%v+%v:%v", a[0], a[1], a[2]))
	}
	return out
}

// The emulator's grid equals xterm.js's for every recording of the conformance
// corpus (DH-ADR-EXEC-5): the must tier in text, history, cursor, wrapped rows and
// showing screen; the should tier in text and cursor, its other differences, and
// every attribute difference, recorded in the log.
//
//dsh:test DH-T-XTERM-9
func TestEmulatorMatchesXtermJS(t *testing.T) {
	bins, err := filepath.Glob(filepath.Join("testdata", "xterm", "*.bin"))
	if err != nil || len(bins) == 0 {
		t.Fatalf("no corpus: %v", err)
	}
	tiers := map[string]int{}
	for _, bin := range bins {
		name := strings.TrimSuffix(filepath.Base(bin), ".bin")
		t.Run(name, func(t *testing.T) {
			var ref xtermRef
			raw, err := os.ReadFile(strings.TrimSuffix(bin, ".bin") + ".json")
			if err == nil {
				err = json.Unmarshal(raw, &ref)
			}
			data, rerr := os.ReadFile(bin)
			if err != nil || rerr != nil || ref.Xterm != "6.0.0" || len(ref.Frames) == 0 || ref.Frames[len(ref.Frames)-1].At != len(data) {
				t.Fatalf("reference grid: %v, %v (xterm.js %q, %d frames)", err, rerr, ref.Xterm, len(ref.Frames))
			}
			tiers[ref.Tier]++
			s := New(Options{Cols: ref.Cols, Rows: ref.Rows, History: 1000}).(*headless)
			must := ref.Tier == "must"
			at := 0
			for _, f := range ref.Frames {
				if _, err := s.Write(data[at:f.At]); err != nil {
					t.Fatal(err)
				}
				at = f.At
				g := s.grid()
				check := func(required bool, what string, got, want any) {
					switch {
					case fmt.Sprint(got) == fmt.Sprint(want):
					case required:
						t.Errorf("at byte %d, %s:\n got  %q\n want %q", at, what, got, want)
					default:
						t.Logf("at byte %d, %s differs (recorded, %s tier):\n got  %q\n want %q", at, what, ref.Tier, got, want)
					}
				}
				if len(f.Screen) != ref.Rows {
					t.Fatalf("at byte %d: %d reference rows, want %d", at, len(f.Screen), ref.Rows)
				}
				check(true, "cursor", g.cursor, f.Cursor)
				for i, r := range f.Screen {
					check(true, fmt.Sprintf("row %d text", i), g.text[i], refText(r.Text))
					check(must, fmt.Sprintf("row %d wrapped", i), g.wrapped[i], r.Wrapped)
					check(false, fmt.Sprintf("row %d attributes", i), g.attrs[i], refRuns(r))
				}
				check(must, "showing screen alternate", g.alternate, f.Alternate)
				hist := make([]string, len(f.History))
				for i, h := range f.History {
					hist[i] = refText(h)
				}
				check(must, "history", g.history, hist)
			}
		})
	}
	for _, tier := range []string{"must", "should"} {
		if tiers[tier] == 0 {
			t.Errorf("the corpus has no %s-tier recording", tier)
		}
	}
	if !slices.Contains(bins, filepath.Join("testdata", "xterm", "pwsh-conpty.bin")) {
		t.Error("the corpus has no ConPTY recording")
	}
	t.Logf("selected rung: %s", conformanceRung)
}
