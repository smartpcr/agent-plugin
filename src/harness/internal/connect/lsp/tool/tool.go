// Package lsptool is the model-facing surface of the language-server seam
// (DH-D-CONNECT-5, C193, docs/harness/areas/mcp-lsp-web-connector.md §6.2): the
// lsp tool. It reads the file through a handle rooted at the session's project
// root, so a path outside it is refused before a byte is read, converts the
// model's one-based character column (or a symbol on the line) to the
// protocol's UTF-16 offset, and every returned column back to characters.
package lsptool

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// ToolName is the model-facing name.
const ToolName = "lsp"

// MaxFileBytes bounds the read of one file the tool opens or maps a result into.
const MaxFileBytes = 4_000_000

// Config is tool.lsp's configuration (UP-CFG-dsh-tool-lsp).
type Config struct {
	MaxLocations   int           `json:"maxLocations,omitempty"`
	MaxResultBytes int           `json:"maxResultBytes,omitempty"`
	Timeout        time.Duration `json:"timeout,omitempty"`
}

// WithDefaults fills the unset fields: 100 locations, 16,000 bytes, 60 s.
func (c Config) WithDefaults() Config {
	if c.MaxLocations <= 0 {
		c.MaxLocations = 100
	}
	if c.MaxResultBytes <= 0 {
		c.MaxResultBytes = 16_000
	}
	if c.Timeout <= 0 {
		c.Timeout = 60 * time.Second
	}
	return c
}

// In is the tool's arguments.
type In struct {
	Operation string `json:"operation" dsh:"required,enum=definition|references|implementation|hover|document_symbols|workspace_symbols|diagnostics"`
	// FilePath is the file, absolute or relative to the working directory.
	FilePath string `json:"file_path,omitempty"`
	// Line is one-based.
	Line int `json:"line,omitempty"`
	// Character is one-based, counted in characters (not UTF-16 units).
	Character int `json:"character,omitempty"`
	// Symbol is an identifier on Line, used instead of Character; Occurrence
	// picks which of its occurrences on the line (one-based, default the first).
	Symbol     string `json:"symbol,omitempty"`
	Occurrence int    `json:"occurrence,omitempty"`
	// Query is workspace_symbols' search text.
	Query string `json:"query,omitempty"`
}

// Options are the tool's collaborators.
type Options struct {
	// Workdir gives the session's project root and working directory.
	Workdir workdir.Lookup
	// Files opens a file confined to the root; nil refuses every file.
	Files func() (fs.BoundedOpener, bool)
}

// Tool is the lsp tool over one service.
type Tool struct {
	svc lsp.Service
	cfg Config
	o   Options
}

// New is the tool over svc.
func New(svc lsp.Service, cfg Config, o Options) *Tool {
	return &Tool{svc: svc, cfg: cfg.WithDefaults(), o: o}
}

// Declaration is the lsp tool, offered only while a provider is registered.
func (t *Tool) Declaration() *tools.Declaration {
	return tools.Define(tools.Spec[In, string]{
		Name: ToolName,
		Description: "Navigate code with a language server (read-only). operation is one of definition, references, implementation, hover " +
			"(file_path, a one-based line, and either a one-based character column or a symbol on that line with an optional occurrence), " +
			"document_symbols and diagnostics (file_path only), or workspace_symbols (query). Results are capped and say when they are cut, " +
			"incomplete while the server indexes, or stale.",
		When:    func(tools.Target) (bool, error) { return len(t.svc.Status()) > 0, nil },
		Timeout: t.cfg.Timeout,
		Effects: []tools.Effect{tools.EffectProcess},
		Overlap: func(In) tools.Overlap { return tools.Free },
		Run:     t.Run,
	})
}

func invalid(format string, a ...any) error {
	return herr.Newf(herr.Reason(tools.CodeInvalidArguments), format, a...)
}

// Run answers one call.
func (t *Tool) Run(ctx context.Context, in In, run tools.Run) (string, error) {
	op := lsp.Operation(in.Operation)
	if !op.Valid() {
		return "", invalid("operation %q is not one of %v", in.Operation, lsp.Operations)
	}
	root, dir, err := t.workspace(run.Agent.Session)
	if err != nil {
		return "", err
	}
	q := lsp.Query{Operation: op, Root: root}
	if op == lsp.OpWorkspaceSymbols {
		if strings.TrimSpace(in.Query) == "" {
			return "", invalid("workspace_symbols needs a query")
		}
		q.Symbol = in.Query
	} else {
		if in.FilePath == "" {
			return "", invalid("%s needs file_path", op)
		}
		q.Path = in.FilePath
		if !filepath.IsAbs(q.Path) {
			q.Path = filepath.Join(dir, q.Path)
		}
		q.Path = filepath.Clean(q.Path)
		if q.Text, err = t.read(ctx, root, q.Path); err != nil {
			return "", err
		}
		if op.Positional() {
			if q.Position, err = position(q.Text, in); err != nil {
				return "", err
			}
		}
	}
	r, err := t.svc.Query(ctx, q)
	if err != nil {
		return "", err
	}
	m := &mapper{t: t, ctx: ctx, root: root, file: q.Path, texts: map[string][]string{q.Path: lines(q.Text)}}
	return t.render(op, r, m), nil
}

// workspace is the session's project root and working directory.
func (t *Tool) workspace(s session.ID) (root, dir string, err error) {
	if t.o.Workdir == nil {
		return "", "", herr.New(lsp.ReasonWorkspaceRequired, "the lsp tool needs a session working directory")
	}
	a, err := t.o.Workdir.Access(s)
	if err == nil {
		root, err = a.Root()
	}
	if err == nil {
		dir, err = a.Path()
	}
	if err != nil {
		return "", "", herr.Wrap(lsp.ReasonWorkspaceRequired, err, "the session has no available working directory")
	}
	return root, dir, nil
}

// read is the text of p, opened confined to root.
func (t *Tool) read(ctx context.Context, root, p string) (string, error) {
	if !within(root, p) {
		return "", herr.Newf(lsp.ReasonOutsideWorkspace, "%s is outside the workspace %s", p, root)
	}
	var files fs.BoundedOpener
	ok := false
	if t.o.Files != nil {
		files, ok = t.o.Files()
	}
	if !ok {
		return "", herr.New(lsp.ReasonUnavailable, "no filesystem is mounted to read the file")
	}
	rc, _, err := files.OpenBounded(ctx, fs.Ref{Path: p}, root, MaxFileBytes+1)
	if herr.Kind(err) == fs.CodeSandboxDenied {
		return "", herr.Wrap(lsp.ReasonOutsideWorkspace, err, p+" resolves outside the workspace")
	}
	if err != nil {
		return "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, MaxFileBytes+1))
	if err != nil {
		return "", herr.Wrap(fs.CodeIO, err, "the file cannot be read")
	}
	if len(b) > MaxFileBytes {
		return "", herr.Newf(lsp.ReasonMessageTooLarge, "%s is over the %d byte bound", p, MaxFileBytes)
	}
	return string(b), nil
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func lines(text string) []string { return strings.Split(text, "\n") }

// position is the protocol position of the call's line and character or symbol.
func position(text string, in In) (lsp.Position, error) {
	ls := lines(text)
	if in.Line < 1 || in.Line > len(ls) {
		return lsp.Position{}, invalid("line %d is not in the file's 1 to %d", in.Line, len(ls))
	}
	line := strings.TrimSuffix(ls[in.Line-1], "\r")
	runes := []rune(line)
	col := in.Character - 1
	if in.Symbol != "" {
		var ok bool
		if col, ok = symbolAt(runes, []rune(in.Symbol), max(in.Occurrence, 1)); !ok {
			return lsp.Position{}, invalid("symbol %q does not occur %d time(s) on line %d", in.Symbol, max(in.Occurrence, 1), in.Line)
		}
	} else if col < 0 || col > len(runes) {
		return lsp.Position{}, invalid("character %d is not in line %d's 1 to %d", in.Character, in.Line, len(runes)+1)
	}
	return lsp.Position{Line: in.Line - 1, Character: len(utf16.Encode(runes[:col]))}, nil
}

// symbolAt is the rune index of the n-th whole-word occurrence of sym in line.
func symbolAt(line, sym []rune, n int) (int, bool) {
	for i := 0; i+len(sym) <= len(line); i++ {
		if string(line[i:i+len(sym)]) != string(sym) ||
			(i > 0 && ident(line[i-1])) || (i+len(sym) < len(line) && ident(line[i+len(sym)])) {
			continue
		}
		if n--; n == 0 {
			return i, true
		}
	}
	return 0, false
}

func ident(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// mapper maps a returned UTF-16 position to a one-based line and character,
// reading each workspace file once. A file it cannot read (outside the
// workspace, gone, or too large) keeps the UTF-16 column plus one, which is the
// character column of a line without characters beyond the BMP.
type mapper struct {
	t     *Tool
	ctx   context.Context
	root  string
	file  string
	texts map[string][]string
}

func (m *mapper) at(p string, pos lsp.Position) string {
	ls, ok := m.texts[p]
	if !ok {
		if text, err := m.t.read(m.ctx, m.root, p); err == nil {
			ls = lines(text)
		}
		m.texts[p] = ls
	}
	if pos.Line < 0 || pos.Character < 0 { // a provider that skipped validation
		return "?:?"
	}
	col := pos.Character
	if pos.Line < len(ls) {
		col = chars(ls[pos.Line], pos.Character)
	}
	return fmt.Sprintf("%d:%d", pos.Line+1, col+1)
}

// chars is the number of characters in the first units UTF-16 units of line.
func chars(line string, units int) int {
	n := 0
	for _, r := range line {
		if units <= 0 {
			break
		}
		units -= utf16.RuneLen(r)
		n++
	}
	return n
}

func (m *mapper) loc(l lsp.Location) string {
	name := l.Path
	if within(m.root, l.Path) {
		if rel, err := filepath.Rel(m.root, l.Path); err == nil {
			name = filepath.ToSlash(rel)
		}
	}
	return name + ":" + m.at(l.Path, l.Range.Start)
}

func (t *Tool) render(op lsp.Operation, r lsp.Result, m *mapper) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Provider: %s\n", r.Provider)
	if r.Indexing {
		b.WriteString("The language server is still indexing; the answer may be incomplete.\n")
	}
	if r.Stale {
		b.WriteString("These are the last diagnostics the server reported; no newer report came within the wait.\n")
	}
	cut := r.Truncated
	n := 0
	// item renders one entry lazily: once the entry or byte cap is reached it
	// stops without calling render, so no file is read for an entry not shown.
	item := func(render func() string) bool {
		if n == t.cfg.MaxLocations || b.Len() > t.cfg.MaxResultBytes {
			cut = true
			return false
		}
		n++
		b.WriteString(render() + "\n")
		return true
	}
	switch {
	case op == lsp.OpHover:
		if strings.TrimSpace(r.Hover) == "" {
			b.WriteString("No hover information.\n")
		}
		b.WriteString(r.Hover)
	case op == lsp.OpDiagnostics:
		for _, d := range r.Diagnostics {
			if !item(func() string {
				tag := strings.TrimSpace(strings.Join([]string{d.Source, d.Code}, " "))
				if tag != "" {
					tag = " [" + tag + "]"
				}
				return fmt.Sprintf("%s %s%s: %s", m.at(m.file, d.Range.Start), orDefault(d.Severity, "error"), tag, oneLine(d.Message))
			}) {
				break
			}
		}
		if len(r.Diagnostics) == 0 {
			b.WriteString("No diagnostics.\n")
		}
	case op == lsp.OpDocumentSymbols || op == lsp.OpWorkspaceSymbols:
		for _, s := range r.Symbols {
			if !item(func() string {
				c := ""
				if s.Container != "" {
					c = " in " + s.Container
				}
				return fmt.Sprintf("%s %s%s %s", s.Kind, s.Name, c, m.loc(s.Location))
			}) {
				break
			}
		}
		if len(r.Symbols) == 0 {
			b.WriteString("No symbols.\n")
		}
	default:
		for _, l := range r.Locations {
			if !item(func() string { return m.loc(l) }) {
				break
			}
		}
		if len(r.Locations) == 0 {
			b.WriteString("No locations.\n")
		}
	}
	out := b.String()
	if len(out) > t.cfg.MaxResultBytes {
		out, cut = out[:t.cfg.MaxResultBytes], true
		for len(out) > 0 && !utf8.ValidString(out) {
			out = out[:len(out)-1]
		}
		if i := strings.LastIndexByte(out, '\n'); i >= 0 {
			out = out[:i+1]
		}
	}
	if cut {
		out += "[The result was cut; narrow the request to see the rest.]\n"
	}
	return out
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
