// Package closure decides whether a stage of a story may close (C57; M2-C-2): the
// two-step protocol of "harness-gate ready" and "harness-gate close" over the stage's
// evidence record docs/stories/<story>/evidence/<stage>.md and the acceptance index.
//
// An evidence record is markdown in the impl.md sec. 7.3 form. The gate reads only
// these parts of it; everything else is prose for the reviewer:
//
//	Closure status: open                     (exactly one line: open, closed, or closed at <sha>)
//
//	## Steps
//	| Step | Deliverable | Commit | Notes |
//	## Scenarios
//	| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
//	## Manual checks register
//	| Step | Check | Seen | Operator | Commit | Label |
//	## Owner defaults (M2-C-4)                (or, in a harness:DSH-M4 record, (M4-C-10))
//	| Default | Raised in | Confirmed | By | Commit |
//	## Open list
//	| Item | Closing step | State |
//
// Each section holds one markdown table; its columns are found by header name, so a
// record may add columns. A section that is absent reads as an empty table.
package closure

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// The section headings of the tables the gate reads.
const (
	StepsHeading         = "## Steps"
	ScenariosHeading     = "## Scenarios"
	ManualChecksHeading  = "## Manual checks register"
	OwnerDefaultsHeading = "## Owner defaults (M2-C-4)"
	// OwnerDefaultsHeadingM4 is the harness:DSH-M4 spelling of OwnerDefaultsHeading
	// (M4-C-10); it reads the same table, and a record may give only one of the two.
	OwnerDefaultsHeadingM4 = "## Owner defaults (M4-C-10)"
	OpenListHeading        = "## Open list"
	statusPrefix           = "Closure status:"
	coveragePrefix         = "Coverage:"
	runKindPrefix          = "Run kind:"
)

// The run kinds of a harness:DSH-M5 guarded record (D-M5-1): a rehearsal is accepted
// and never counts; only a counted record, made once DH-S-48 has closed, completes
// its batch.
const (
	RunKindRehearsal = "rehearsal"
	RunKindCounted   = "counted"
)

// The M5 results that remove a row from its stage's exit set (harness:DSH-M5 tech-spec
// sec. 0.1): ResultCredentialPolicy only for CredentialPolicyScenarios (D-M5-3), and
// DroppedEnvironment(<service>) with the row's preflight record linked (D-M5-5).
const ResultCredentialPolicy = "open (credential policy)"

// droppedResult matches "dropped (environment unavailable: <service>)"; group 1 is the
// service.
var droppedResult = regexp.MustCompile(`^dropped \(environment unavailable:\s*([^()]*?)\s*\)$`)

// DroppedEnvironment is the result of an M5 row whose environment could not be
// obtained (D-M5-5).
func DroppedEnvironment(service string) string {
	return "dropped (environment unavailable: " + service + ")"
}

// ResultMacOSReturnStage is the result of a macOS or Safari row of an M4 stage
// (harness:DSH-M4 decision D-2, M4-I-10): the row is excluded from the stage's
// closure until the macOS return stage, and is never recorded pass or skip (INV-15).
const ResultMacOSReturnStage = "not run (macos-return-stage)"

// preflightResult matches "fail (preflight: <service>)", the result of a row whose
// preflight found a provided service missing (architecture.md TEC-5 rule 3,
// M4-DOD-3); group 1 is the service.
var preflightResult = regexp.MustCompile(`^fail \(preflight:\s*([^()]*?)\s*\)$`)

// PreflightFailure is the result a row records when its preflight finds service
// missing, in place of skip (TEC-5 rule 3).
func PreflightFailure(service string) string {
	return "fail (preflight: " + service + ")"
}

// macOSRow reports whether a scenario row's variant names macOS or Safari, the rows
// harness:DSH-M4 decision D-2 holds to ResultMacOSReturnStage.
func macOSRow(r Row) bool {
	v := strings.ToLower(r.Get("variant"))
	return strings.Contains(v, "macos") || strings.Contains(v, "safari")
}

// Status is the value of a record's status line.
type Status int

const (
	StatusMissing Status = iota // no status line
	StatusOpen                  // "Closure status: open"
	StatusClosed                // "Closure status: closed" or "closed at <sha>"
	StatusInvalid               // any other value, or more than one status line
)

func (s Status) String() string {
	switch s {
	case StatusOpen:
		return "open"
	case StatusClosed:
		return "closed"
	case StatusInvalid:
		return "invalid"
	}
	return "missing"
}

// Row is one table row, keyed by lower-cased column header.
type Row struct {
	Line  int
	Cells map[string]string
}

// Get returns the cell of column name (case-insensitive) with surrounding spaces and
// one pair of enclosing backticks removed.
func (r Row) Get(name string) string {
	v := strings.TrimSpace(r.Cells[strings.ToLower(name)])
	if len(v) >= 2 && strings.HasPrefix(v, "`") && strings.HasSuffix(v, "`") && strings.Count(v, "`") == 2 {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	return v
}

// Table is one parsed markdown table under a heading.
type Table struct {
	Present bool     // the heading exists
	Columns []string // lower-cased headers, in order
	Rows    []Row
}

// Has reports whether the table has column name.
func (t Table) Has(name string) bool {
	name = strings.ToLower(name)
	for _, c := range t.Columns {
		if c == name {
			return true
		}
	}
	return false
}

// Record is a parsed evidence record.
type Record struct {
	Path        string // as reported in messages
	Status      Status
	StatusValue string // the raw value after "Closure status:"
	StatusLine  int
	Headings    []string // every markdown heading outside code fences, trimmed, in order

	Steps         Table
	Scenarios     Table
	ManualChecks  Table
	OwnerDefaults Table
	OpenList      Table // the held-open items still open, published at the stage's exit

	// Coverage holds the text after each "Coverage:" line outside code fences and tables.
	Coverage []string

	// RunKind is the lower-cased value of the "Run kind:" line of an M5 guarded record
	// (RunKindRehearsal or RunKindCounted; D-M5-1), "" when it has none.
	RunKind string

	// Extra holds the tables of the additional headings ParseDocument was asked for.
	Extra map[string]*Table
}

var closedAt = regexp.MustCompile(`^closed at [0-9a-f]{7,40}$`)

// separatorCell is one cell of a table's separator row: dashes, optionally aligned.
var separatorCell = regexp.MustCompile(`^:?-{3,}:?$`)

// ParseRecord reads an evidence record. It fails only on a read error or a table it
// cannot read (a section given twice, a row with more cells than its header); every
// content problem is a blocker of Ready or Close, never a parse error.
func ParseRecord(path string, r io.Reader) (*Record, error) {
	return ParseDocument(path, r)
}

// ParseDocument is ParseRecord that also reads the table under each of the extra
// headings into Record.Extra (the closure record's tables).
func ParseDocument(path string, r io.Reader, extra ...string) (*Record, error) {
	rec := &Record{Path: path, Extra: map[string]*Table{}}
	tables := map[string]*Table{
		StepsHeading:           &rec.Steps,
		ScenariosHeading:       &rec.Scenarios,
		ManualChecksHeading:    &rec.ManualChecks,
		OwnerDefaultsHeading:   &rec.OwnerDefaults,
		OwnerDefaultsHeadingM4: &rec.OwnerDefaults,
		OpenListHeading:        &rec.OpenList,
	}
	for _, h := range extra {
		t := &Table{}
		rec.Extra[h] = t
		tables[h] = t
	}
	var (
		cur     *Table // the table section being read, nil outside one
		header  bool   // cur's header row is read
		sep     bool   // cur's separator row is read
		done    bool   // cur's table has ended
		inFence bool
		lineNo  int
	)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		lineNo++
		line := strings.TrimRight(sc.Text(), " \t\r")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(line, "#") {
			rec.Headings = append(rec.Headings, trimmed)
			cur, header, sep, done = nil, false, false, false
			if t, ok := tables[trimmed]; ok {
				if t.Present {
					return nil, fmt.Errorf("%s:%d: section %q given twice", path, lineNo, trimmed)
				}
				t.Present = true
				cur = t
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, statusPrefix); ok {
			v = strings.TrimSpace(v)
			if rec.StatusLine != 0 {
				rec.Status = StatusInvalid
				rec.StatusValue = fmt.Sprintf("a second status line at line %d (the first is at line %d)", lineNo, rec.StatusLine)
				continue
			}
			rec.StatusLine, rec.StatusValue = lineNo, v
			switch {
			case v == "open":
				rec.Status = StatusOpen
			case v == "closed" || closedAt.MatchString(v):
				rec.Status = StatusClosed
			default:
				rec.Status = StatusInvalid
			}
			continue
		}
		if v, ok := strings.CutPrefix(trimmed, coveragePrefix); ok {
			rec.Coverage = append(rec.Coverage, strings.TrimSpace(v))
			continue
		}
		if v, ok := strings.CutPrefix(trimmed, runKindPrefix); ok {
			rec.RunKind = strings.ToLower(strings.Trim(strings.TrimSpace(v), "`"))
			continue
		}
		if cur == nil || done {
			continue
		}
		if !strings.HasPrefix(trimmed, "|") {
			if header {
				done = true // the table ended; prose after it is not read
			}
			continue
		}
		cells := splitRow(trimmed)
		switch {
		case !header:
			for _, c := range cells {
				cur.Columns = append(cur.Columns, strings.ToLower(strings.TrimSpace(c)))
			}
			header = true
		case !sep:
			// The line after the header must be the separator; a data row in its place is
			// refused, never consumed, so a failed row cannot vanish from the table.
			if len(cells) != len(cur.Columns) || slices.ContainsFunc(cells, func(c string) bool { return !separatorCell.MatchString(strings.TrimSpace(c)) }) {
				return nil, fmt.Errorf("%s:%d: want the separator row of the %d-column table (| --- | ... |), got %q", path, lineNo, len(cur.Columns), trimmed)
			}
			sep = true
		default:
			if len(cells) > len(cur.Columns) {
				return nil, fmt.Errorf("%s:%d: row has %d cells, its table %d columns", path, lineNo, len(cells), len(cur.Columns))
			}
			row := Row{Line: lineNo, Cells: map[string]string{}}
			for i, c := range cells {
				row.Cells[cur.Columns[i]] = strings.TrimSpace(c)
			}
			cur.Rows = append(cur.Rows, row)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rec, nil
}

// splitRow splits a markdown table row "| a | b |" into its cells; "\|" is a literal
// bar inside a cell.
func splitRow(line string) []string {
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	var (
		cells []string
		b     strings.Builder
	)
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line) && line[i+1] == '|':
			b.WriteByte('|')
			i++
		case line[i] == '|':
			cells = append(cells, b.String())
			b.Reset()
		default:
			b.WriteByte(line[i])
		}
	}
	return append(cells, b.String())
}
