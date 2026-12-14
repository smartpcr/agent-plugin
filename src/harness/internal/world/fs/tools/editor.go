package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// DefaultEditorMaxOutputChars is the most characters a str_replace_editor
// result shows (filesystem.md sec. 6.2, the tool table).
const DefaultEditorMaxOutputChars = 16000

// EditorConfig configures str_replace_editor (DH-D-FS-8), the upstream
// single-editor tool: one tool with a command argument, a front end over the
// operation service, so it has the fence, the policy and the file records of
// edit (DH-ADR-35).
type EditorConfig struct {
	// Enabled registers str_replace_editor; it is off by default.
	Enabled bool `json:"enabled,omitempty"`
	// MaxOutputChars is the most characters one result shows; a longer one is
	// clipped with a notice.
	MaxOutputChars int `json:"maxOutputChars,omitempty"`
	// Description, when not empty, replaces the model-facing description.
	Description string `json:"description,omitempty"`
}

// The editor's commands.
const (
	cmdView       = "view"
	cmdCreate     = "create"
	cmdStrReplace = "str_replace"
	cmdInsert     = "insert"
	cmdUndoEdit   = "undo_edit"
)

const editorDescription = "View, create and edit UTF-8 text files with one tool; path is always absolute. " +
	"view shows a file with line numbers (view_range [start, end], 1-based, end -1 for the last line) " +
	"or lists a directory two levels deep without hidden entries. " +
	"create writes file_text to a new file and refuses an existing one. " +
	"str_replace replaces old_str with new_str; old_str must occur exactly once, so include enough context. " +
	"insert puts new_str after line insert_line (0 for the top). " +
	"undo_edit reverts this session's last create, str_replace or insert of the file."

// EditorIn is str_replace_editor's input. A parameter a command does not use
// may be sent, or sent as null, and is ignored (DH-LIB-ZOD-R13).
type EditorIn struct {
	// Command is the operation.
	Command string `json:"command" dsh:"required,enum=view|create|str_replace|insert|undo_edit"`
	// Path is the absolute path of the file or directory.
	Path string `json:"path" dsh:"required"`
	// FileText is create's content.
	FileText string `json:"file_text,omitempty"`
	// OldStr is str_replace's literal text; it must occur exactly once.
	OldStr string `json:"old_str,omitempty"`
	// NewStr is str_replace's replacement and insert's text.
	NewStr string `json:"new_str,omitempty"`
	// InsertLine is the line insert puts new_str after; 0 is the top.
	InsertLine int `json:"insert_line,omitempty" dsh:"min=0"`
	// ViewRange is view's first and last line; -1 as the last is the end.
	// (An array, not a slice: a slice derives a nullable array.)
	ViewRange [2]int `json:"view_range,omitempty"`

	given map[string]bool // the parameters the call sent, null ones excluded
}

// UnmarshalJSON decodes the parameters and records which were sent, so an
// absent file_text or insert_line is told from an empty or zero one.
func (in *EditorIn) UnmarshalJSON(b []byte) error {
	type plain EditorIn
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return err
	}
	*in = EditorIn(p)
	in.given = make(map[string]bool, len(keys))
	for k := range keys {
		in.given[k] = true
	}
	return nil
}

func (in EditorIn) mutates() bool { return in.Command != cmdView }

func (f *files) editor() *htools.Declaration {
	desc := f.cfg.Editor.Description
	if desc == "" {
		desc = editorDescription
	}
	return htools.Define(htools.Spec[EditorIn, string]{
		Name:        EditorName,
		Description: desc,
		Run:         f.runEditor,
		Overlap: func(in EditorIn) htools.Overlap {
			if in.mutates() {
				return htools.Exclusive
			}
			return htools.Reads(pathKey(in.Path))
		},
		BoundsOwnOutput: true,
		Effects:         []htools.Effect{htools.EffectFiles},
		NullIsAbsent:    true,
	})
}

func (f *files) runEditor(ctx context.Context, in EditorIn, run htools.Run) (string, error) {
	c := call(run)
	if !filepath.IsAbs(in.Path) {
		return "", f.relative(ctx, c, in.Path)
	}
	ref := fs.Ref{Path: in.Path}
	switch in.Command {
	case cmdView:
		return f.view(ctx, c, ref, in)
	case cmdCreate:
		return f.create(ctx, c, ref, in)
	case cmdStrReplace:
		return f.strReplace(ctx, c, ref, in)
	case cmdInsert:
		return f.insert(ctx, c, ref, in)
	case cmdUndoEdit:
		return f.undoEdit(ctx, c, ref)
	}
	return "", argError("command %q is not one of view, create, str_replace, insert, undo_edit", in.Command)
}

// relative is the refusal of a relative path, with upstream's hint: the
// absolute path it names from the session's working directory.
func (f *files) relative(ctx context.Context, c ops.Call, p string) error {
	hint := ""
	if st, err := f.ops.Stat(ctx, c, fs.Ref{Path: p}); err == nil && st.Target.Display != "" {
		hint = " Maybe you meant " + st.Target.Display + "?"
	}
	return herr.Newf(fs.CodeInvalidPath, "the path %s is not an absolute path; str_replace_editor takes absolute paths.%s", p, hint)
}

func argError(format string, a ...any) error {
	return herr.Newf(herr.Reason(htools.CodeInvalidArguments), format, a...)
}

func (f *files) view(ctx context.Context, c ops.Call, ref fs.Ref, in EditorIn) (string, error) {
	st, err := f.ops.Stat(ctx, c, ref)
	if err != nil {
		return "", err
	}
	if st.Exists && st.Type == fs.TypeDir {
		return f.viewDir(ctx, c, st.Target.Display)
	}
	raw, info, err := readAll(ctx, f.ops, c, ref, f.cfg.TextMaxBytes)
	if err != nil {
		return "", err
	}
	text, _, err := checkText(info.Target.Display, raw)
	if err != nil {
		return "", err
	}
	lines := splitLines(text)
	from, to := 1, len(lines)
	if in.given["view_range"] {
		from, to = in.ViewRange[0], in.ViewRange[1]
		if to == -1 {
			to = len(lines)
		}
		if from < 1 || from > len(lines) || to < from || to > len(lines) {
			return "", argError("view_range %v is not within the %d lines of %s: give [start, end] with 1 <= start <= end <= %d, or end -1",
				in.ViewRange, len(lines), info.Target.Display, len(lines))
		}
	}
	return f.clip(fmt.Sprintf("Here's the result of running `cat -n` on %s:\n", info.Target.Display) + numbered(lines, from, to)), nil
}

// errListed stops a directory walk whose listing is already past the output
// bound.
var errListed = errors.New("listed enough")

// viewDir lists dir two levels deep, without hidden, node_modules and
// __pycache__ entries.
func (f *files) viewDir(ctx context.Context, c ops.Call, dir string) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Here's the files and directories up to 2 levels deep in %s, excluding hidden items:\n%s\n", dir, dir)
	// n counts characters as clip does, so a walk stopped here is announced.
	n := utf8.RuneCountInString(b.String())
	var walk func(d string, depth int) error
	walk = func(d string, depth int) error {
		es, _, err := f.ops.ReadDir(ctx, c, fs.Ref{Path: d}, 0)
		if err != nil {
			return err
		}
		for _, e := range es {
			if strings.HasPrefix(e.Name, ".") || e.Name == "node_modules" || e.Name == "__pycache__" {
				continue
			}
			p := filepath.Join(d, e.Name)
			b.WriteString(p + "\n")
			if n += utf8.RuneCountInString(p) + 1; n > f.cfg.Editor.MaxOutputChars {
				return errListed
			}
			if e.Type != fs.TypeDir || depth >= 2 {
				continue
			}
			err := walk(p, depth+1)
			if err == nil {
				continue
			}
			if errors.Is(err, errListed) || ctx.Err() != nil {
				return err
			}
			// A subdirectory that cannot be listed says so on its own line,
			// so the listing never reads as complete when it is not.
			note := fmt.Sprintf("%s: not listed: %v\n", p, err)
			b.WriteString(note)
			if n += utf8.RuneCountInString(note); n > f.cfg.Editor.MaxOutputChars {
				return errListed
			}
		}
		return nil
	}
	err := walk(dir, 1)
	if errors.Is(err, errListed) {
		return f.clipAs(b.String(), "view a subdirectory to see the rest", true), nil
	}
	if err != nil {
		return "", err
	}
	return f.clip(b.String()), nil
}

func (f *files) create(ctx context.Context, c ops.Call, ref fs.Ref, in EditorIn) (string, error) {
	if !in.given["file_text"] {
		return "", argError("create needs file_text")
	}
	if len(in.FileText) > f.cfg.TextMaxBytes {
		return "", herr.Newf(fs.CodeTooLarge, "file_text is %d bytes, more than the %d a text tool writes", len(in.FileText), f.cfg.TextMaxBytes)
	}
	out, err := f.ops.Write(ctx, c, ref, []byte(in.FileText), fs.CreateIfAbsent)
	if err != nil {
		return "", err
	}
	f.undo.push(undoEntry{key: undoKey(c, out.Target), absent: true, after: out.Version})
	return fmt.Sprintf("File created successfully at %s (version %s)%s", out.Target.Display, version(out.Version), durability(out)), nil
}

func (f *files) strReplace(ctx context.Context, c ops.Call, ref fs.Ref, in EditorIn) (string, error) {
	if in.OldStr == "" {
		return "", argError("str_replace needs a non-empty old_str")
	}
	c.Intent = fs.OpEdit
	raw, info, err := readAll(ctx, f.ops, c, ref, f.cfg.TextMaxBytes)
	if err != nil {
		return "", err
	}
	text, bom, err := checkText(info.Target.Display, raw)
	if err != nil {
		return "", err
	}
	edited, n := substitute(text, in.OldStr, in.NewStr, false)
	if n != 1 {
		return "", herr.Newf(fs.CodeMatchCount, "old_str occurs %d times in %s; str_replace needs exactly one match, so nothing was replaced", n, info.Target.Display)
	}
	first := strings.Count(text[:commonPrefix(text, edited)], "\n") + 1
	return f.commit(ctx, c, ref, info, raw, bom, edited, first, strings.Count(fsx.NormalizeEOL(in.NewStr), "\n"))
}

func (f *files) insert(ctx context.Context, c ops.Call, ref fs.Ref, in EditorIn) (string, error) {
	if !in.given["insert_line"] || !in.given["new_str"] {
		return "", argError("insert needs insert_line and new_str")
	}
	c.Intent = fs.OpEdit
	raw, info, err := readAll(ctx, f.ops, c, ref, f.cfg.TextMaxBytes)
	if err != nil {
		return "", err
	}
	text, bom, err := checkText(info.Target.Display, raw)
	if err != nil {
		return "", err
	}
	if n := len(splitLines(text)); in.InsertLine > n {
		return "", argError("insert_line %d is not within the lines of %s: give 0 to %d", in.InsertLine, info.Target.Display, n)
	}
	eol := fsx.DominantEOL(text)
	ins := fsx.NormalizeEOL(in.NewStr)
	added := strings.Count(ins, "\n")
	if eol != "\n" {
		ins = fsx.RestoreEOL(ins, eol)
	}
	off := lineOffset(text, in.InsertLine)
	var edited string
	if off == len(text) && text != "" && !strings.HasSuffix(text, "\n") {
		// The last line has no ending: the inserted lines follow it, and the
		// file keeps ending without one.
		edited = text + eol + ins
	} else {
		if !strings.HasSuffix(ins, eol) {
			ins += eol
		}
		edited = text[:off] + ins + text[off:]
	}
	return f.commit(ctx, c, ref, info, raw, bom, edited, in.InsertLine+1, added)
}

// commit writes edited (with the file's mark kept) under the version read,
// keeps the bytes it replaced for undo_edit, and shows the changed lines
// first..first+added with four lines of context.
func (f *files) commit(ctx context.Context, c ops.Call, ref fs.Ref, info fs.Info, before []byte, bom bool, edited string, first, added int) (string, error) {
	data := []byte(edited)
	if bom {
		data = append(append([]byte(nil), utf8BOM...), data...)
	}
	if len(data) > f.cfg.TextMaxBytes {
		return "", herr.Newf(fs.CodeTooLarge, "the edited %s would be %d bytes, more than the %d a text tool writes", info.Target.Display, len(data), f.cfg.TextMaxBytes)
	}
	out, err := f.ops.Write(ctx, c, ref, data, fs.ReplaceIfVersion{Version: info.Version})
	if err != nil {
		return "", err
	}
	f.undo.push(undoEntry{key: undoKey(c, out.Target), before: before, after: out.Version})
	lines := splitLines(edited)
	from, to := max(first-4, 1), min(first+added+4, len(lines))
	return f.clip(fmt.Sprintf("The file %s has been edited (version %s)%s. Here's the result of running `cat -n` on a snippet of it:\n",
		out.Target.Display, version(out.Version), durability(out)) + numbered(lines, from, to) +
		"Review the changes and make sure they are as expected; undo_edit reverts them."), nil
}

func (f *files) undoEdit(ctx context.Context, c ops.Call, ref fs.Ref) (string, error) {
	st, err := f.ops.Stat(ctx, c, ref)
	if err != nil {
		return "", err
	}
	key := undoKey(c, st.Target)
	e, ok := f.undo.last(key)
	if !ok {
		return "", herr.Newf(fs.CodeEditNotFound, "str_replace_editor made no change to %s in this session that is left to undo", st.Target.Display)
	}
	c.Intent = fs.OpEdit
	// The guard is the version the change left: a file changed since by
	// anything else is not overwritten (fs/stale-version).
	guard := fs.ReplaceIfVersion{Version: e.after}
	if e.absent {
		if _, err := f.ops.Delete(ctx, c, ref, guard); err != nil {
			return "", err
		}
		f.undo.drop(key)
		return fmt.Sprintf("Last edit to %s undone successfully: the file it created was removed", st.Target.Display), nil
	}
	out, err := f.ops.Write(ctx, c, ref, e.before, guard)
	if err != nil {
		return "", err
	}
	f.undo.drop(key)
	return fmt.Sprintf("Last edit to %s undone successfully (version %s)%s", out.Target.Display, version(out.Version), durability(out)), nil
}

// clip bounds s to the configured characters, with a notice.
func (f *files) clip(s string) string {
	return f.clipAs(s, "view a smaller view_range to see the rest", false)
}

// clipAs bounds s to the configured characters; the notice, ending in rest,
// is added when s is longer or when cut says s is already incomplete.
func (f *files) clipAs(s, rest string, cut bool) string {
	limit := f.cfg.Editor.MaxOutputChars
	if utf8.RuneCountInString(s) <= limit {
		if cut {
			return s + fmt.Sprintf("<response clipped at %d characters: %s>", limit, rest)
		}
		return s
	}
	end := 0
	for i := range s {
		if limit == 0 {
			end = i
			break
		}
		limit--
	}
	return s[:end] + fmt.Sprintf("\n<response clipped at %d characters: %s>", f.cfg.Editor.MaxOutputChars, rest)
}

// splitLines is text's lines without their endings; a final ending does not
// start another line.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

// numbered is lines from..to (1-based, inclusive) in cat -n's form.
func numbered(lines []string, from, to int) string {
	var b strings.Builder
	for i := from; i <= to && i <= len(lines); i++ {
		fmt.Fprintf(&b, "%6d\t%s\n", i, lines[i-1])
	}
	return b.String()
}

// lineOffset is the byte offset at which line k+1 of text starts: 0 for k 0,
// len(text) when text has fewer than k line endings.
func lineOffset(text string, k int) int {
	off := 0
	for ; k > 0; k-- {
		i := strings.IndexByte(text[off:], '\n')
		if i < 0 {
			return len(text)
		}
		off += i + 1
	}
	return off
}

func commonPrefix(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// Bounds of the undo history: changes kept per file, entries and bytes kept
// in all. The oldest entry goes first.
const (
	undoDepth      = 10
	undoMaxEntries = 1024
	undoMaxBytes   = 64 << 20
)

// undoEntry is one change str_replace_editor made: the bytes it replaced
// (absent for a file it created) and the version it left.
type undoEntry struct {
	key    string
	absent bool
	before []byte
	after  fs.Version
}

// history is undo_edit's memory, per session and file; it is not durable, as
// upstream's is not.
type history struct {
	mu      sync.Mutex
	entries []undoEntry
	bytes   int
}

func newHistory() *history { return &history{} }

func undoKey(c ops.Call, t fs.Target) string { return string(c.Session) + "\x00" + string(t.Key) }

func (h *history) push(e undoEntry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, oldest := 0, -1
	for i, x := range h.entries {
		if x.key == e.key {
			if oldest < 0 {
				oldest = i
			}
			n++
		}
	}
	if n >= undoDepth {
		h.remove(oldest)
	}
	h.entries = append(h.entries, e)
	h.bytes += len(e.before)
	for len(h.entries) > 1 && (h.bytes > undoMaxBytes || len(h.entries) > undoMaxEntries) {
		h.remove(0)
	}
}

func (h *history) last(key string) (undoEntry, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.entries) - 1; i >= 0; i-- {
		if h.entries[i].key == key {
			return h.entries[i], true
		}
	}
	return undoEntry{}, false
}

func (h *history) drop(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.entries) - 1; i >= 0; i-- {
		if h.entries[i].key == key {
			h.remove(i)
			return
		}
	}
}

func (h *history) remove(i int) {
	h.bytes -= len(h.entries[i].before)
	h.entries = append(h.entries[:i], h.entries[i+1:]...)
}
