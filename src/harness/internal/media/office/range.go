package office

import (
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The bounds of a worksheet range (DH-D-MEDIA-7): a spreadsheet's grid, and the
// most cells one image may show.
const (
	MaxColumns    = 16384
	MaxRows       = 1048576
	MaxRangeCells = 100_000
)

// Range is one worksheet range: Sheet is the worksheet's name ("" is the
// first sheet) and Cells an A1 reference such as "B2:F20" or "C3".
type Range struct {
	Sheet string `json:"sheet,omitempty"`
	Cells string `json:"cells,omitempty"`
}

// IsZero reports whether r names no range.
func (r Range) IsZero() bool { return r == Range{} }

// String is r as a spreadsheet reference: Data!A1:B2, or 'My data'!A1:B2.
func (r Range) String() string {
	if r.Sheet == "" {
		return r.Cells
	}
	return QuoteSheet(r.Sheet) + "!" + r.Cells
}

// QuoteSheet is name as a formula's sheet reference: quoted unless it is
// letters, digits and underscores only and cannot be read as anything but a
// sheet name. A name such as 2024, Q1, R1C1 or TRUE is quoted, because
// unquoted it parses as a number, a cell or a boolean, not a sheet.
func QuoteSheet(name string) string {
	if plainSheet(name) {
		return name
	}
	return "'" + strings.ReplaceAll(name, "'", "''") + "'"
}

func plainSheet(name string) bool {
	const digits = "0123456789"
	if name == "" || strings.ContainsRune(digits, rune(name[0])) {
		return false
	}
	for _, c := range name {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	u := strings.ToUpper(name)
	if u == "TRUE" || u == "FALSE" {
		return false
	}
	// An A1 cell: one to three letters, then digits (Q1, XFD1048576).
	if letters := strings.TrimRight(u, digits); len(letters) < len(u) && len(letters) <= 3 &&
		strings.Trim(letters, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
		return false
	}
	// An R1C1 reference: R, C, RC, R2, C3, R1C1.
	rest := u
	if strings.HasPrefix(rest, "R") {
		if rest = strings.TrimLeft(rest[1:], digits); rest == "" {
			return false
		}
	}
	if strings.HasPrefix(rest, "C") && strings.Trim(rest[1:], digits) == "" {
		return false
	}
	return true
}

// ParseRange reads office_render's sheet and range arguments. ref is "A1:B2",
// "Data!A1:B2" or "'My data'!A1:B2"; sheet, when also given, must agree with
// the sheet ref names. A range that names no cell, lies outside the grid or
// holds more than MaxRangeCells cells fails with office/range.
func ParseRange(sheet, ref string) (Range, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Range{}, herr.New(ReasonRange, "a worksheet range needs cells, such as \"A1:B2\" or \"Data!A1:B2\"")
	}
	r := Range{Sheet: sheet, Cells: ref}
	if i := strings.LastIndex(ref, "!"); i >= 0 {
		named, err := unquoteSheet(ref[:i])
		if err != nil {
			return Range{}, err
		}
		if sheet != "" && sheet != named {
			return Range{}, herr.Newf(ReasonRange, "range %q names sheet %q, but sheet is %q", ref, named, sheet)
		}
		r.Sheet, r.Cells = named, strings.TrimSpace(ref[i+1:])
	}
	r.Cells = strings.ToUpper(strings.ReplaceAll(r.Cells, "$", ""))
	if _, _, _, _, err := r.Bounds(); err != nil {
		return Range{}, err
	}
	return r, nil
}

func unquoteSheet(s string) (string, error) {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		s = strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	if s == "" || strings.ContainsAny(s, "[]*?:/\\") {
		return "", herr.Newf(ReasonRange, "%q is not a worksheet name", s)
	}
	return s, nil
}

// Bounds are r's 1-based first and last column and row, in order.
func (r Range) Bounds() (col1, row1, col2, row2 int, err error) {
	a, b, isArea := strings.Cut(r.Cells, ":")
	if col1, row1, err = cell(a); err != nil {
		return 0, 0, 0, 0, err
	}
	col2, row2 = col1, row1
	if isArea {
		if col2, row2, err = cell(b); err != nil {
			return 0, 0, 0, 0, err
		}
	}
	col1, col2 = min(col1, col2), max(col1, col2)
	row1, row2 = min(row1, row2), max(row1, row2)
	if n := int64(col2-col1+1) * int64(row2-row1+1); n > MaxRangeCells {
		return 0, 0, 0, 0, herr.Newf(ReasonRange, "range %s holds %d cells, over the limit of %d", r.Cells, n, MaxRangeCells)
	}
	return col1, row1, col2, row2, nil
}

// cell reads an A1 cell reference into its 1-based column and row.
func cell(s string) (col, row int, err error) {
	bad := herr.Newf(ReasonRange, "%q is not a cell such as B2", s)
	i := 0
	for ; i < len(s) && s[i] >= 'A' && s[i] <= 'Z'; i++ {
		if col = col*26 + int(s[i]-'A'+1); col > MaxColumns {
			return 0, 0, bad
		}
	}
	if i == 0 || i == len(s) || s[i] == '0' {
		return 0, 0, bad
	}
	for ; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, 0, bad
		}
		if row = row*10 + int(s[i]-'0'); row > MaxRows {
			return 0, 0, bad
		}
	}
	return col, row, nil
}

// Absolute is r's cells as an absolute A1 area ($B$2:$F$20).
func (r Range) Absolute() string {
	c1, r1, c2, r2, err := r.Bounds()
	if err != nil {
		return ""
	}
	return fmt.Sprintf("$%s$%d:$%s$%d", column(c1), r1, column(c2), r2)
}

func column(n int) string {
	var b []byte
	for ; n > 0; n = (n - 1) / 26 {
		b = append([]byte{byte('A' + (n-1)%26)}, b...)
	}
	return string(b)
}
