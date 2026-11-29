// Package inputs decodes the committed DSH_SCENARIO_* inputs files of
// tools/harness-gate/inputs (harness:DSH-M2-GAPS architecture.md sec. 4.4, K4,
// INV-G7, INV-G9). Three readers consume one such file: wsl.sh --inputs (which
// sources it with "set -a; . FILE"), win.ps1 -Inputs (the lanes/inputs.ps1 loop:
// one level of matching quotes stripped, nothing expanded) and Load. The only
// form all three decode to the same bytes is one NAME='VALUE' line per input, so
// Load accepts exactly that form and refuses everything else:
//
//   - a blank line, or one whose first non-space character is '#', is skipped;
//   - every other line is NAME='VALUE' with nothing before NAME or after the
//     closing quote, NAME matching [A-Z][A-Z0-9_]* with the DSH_SCENARIO_ prefix
//     and VALUE a run of printable ASCII other than the single quote;
//   - lines end in LF or CRLF;
//   - a name appears once, and no name or value names a model key.
//
// Single quotes suppress every sh expansion ($, backquote, backslash) and keep
// the value one word, and the PowerShell loop strips the same pair, so the bytes
// between the quotes are the value under every reader.
package inputs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Prefix is the prefix every input name carries.
const Prefix = "DSH_SCENARIO_"

// ModelKeyName matches a name that holds a model key or a token standing for
// one: the variables the signed-in routes remove and the API-key names of every
// provider the harness has known. It is the marker of the workflow lint
// modelKeyRefs (scenarios_test.go), which uses this value, so the lint and the
// inputs files refuse the same names.
var ModelKeyName = regexp.MustCompile(`(?i)[a-z0-9_]*(api_key|auth_token|oauth_token|gh_token|github_token|anthropic|openai|deepseek)[a-z0-9_]*`)

var nameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// Entry is one decoded input.
type Entry struct {
	// Name is the input's environment variable name.
	Name string
	// Value is the bytes between the quotes, unmodified.
	Value string
	// Line is the 1-based line of the entry in its file.
	Line int
}

// File is a decoded inputs file.
type File struct {
	// Path is the file as given to Load.
	Path string
	// Entries are the file's inputs in file order.
	Entries []Entry
}

// Load reads and decodes the inputs file at path. Any line outside the grammar
// is refused with "inputs: <path>:<line>: <reason>" and no File.
func Load(path string) (File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return File{}, fmt.Errorf("inputs: %w", err)
	}
	return Parse(path, data)
}

// Parse decodes data as the inputs file named path (used in messages only).
func Parse(path string, data []byte) (File, error) {
	f := File{Path: path}
	first := map[string]int{}
	for i, line := range strings.Split(string(data), "\n") {
		n := i + 1
		line = strings.TrimSuffix(line, "\r")
		if t := strings.TrimLeft(line, " \t"); t == "" || t[0] == '#' {
			continue
		}
		e, err := parseLine(line)
		if err != nil {
			return File{}, fmt.Errorf("inputs: %s:%d: %w", path, n, err)
		}
		if at, ok := first[e.Name]; ok {
			return File{}, fmt.Errorf("inputs: %s:%d: duplicate name %s (first at line %d)", path, n, e.Name, at)
		}
		first[e.Name] = n
		e.Line = n
		f.Entries = append(f.Entries, e)
	}
	return f, nil
}

func parseLine(line string) (Entry, error) {
	switch {
	case strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t"):
		return Entry{}, errors.New("export prefix not allowed")
	case line[0] == ' ' || line[0] == '\t':
		return Entry{}, errors.New("leading space not allowed")
	}
	eq := strings.IndexByte(line, '=')
	if eq < 0 {
		return Entry{}, errors.New("not NAME='VALUE'")
	}
	name, rest := line[:eq], line[eq+1:]
	if strings.TrimRight(name, " \t") != name || strings.TrimLeft(rest, " \t") != rest {
		return Entry{}, errors.New("space around '=' not allowed")
	}
	if !nameRE.MatchString(name) {
		return Entry{}, fmt.Errorf("bad name %q", name)
	}
	if !strings.HasPrefix(name, Prefix) {
		return Entry{}, errors.New("name must start with " + Prefix)
	}
	if rest == "" || rest[0] != '\'' {
		return Entry{}, errors.New("value must be single-quoted")
	}
	end := strings.IndexByte(rest[1:], '\'')
	if end < 0 {
		return Entry{}, errors.New("unterminated single quote")
	}
	value := rest[1 : 1+end]
	if rest[2+end:] != "" {
		return Entry{}, errors.New("text after closing quote")
	}
	for i := 0; i < len(value); i++ {
		if c := value[i]; c < 0x20 || c > 0x7e {
			return Entry{}, fmt.Errorf("value byte 0x%02x is not printable ASCII", c)
		}
	}
	for _, s := range []string{name, value} {
		if m := ModelKeyName.FindString(s); m != "" {
			return Entry{}, fmt.Errorf("references model key name %s", m)
		}
	}
	return Entry{Name: name, Value: value}, nil
}

// Names returns the file's input names, sorted.
func (f File) Names() []string {
	names := make([]string, 0, len(f.Entries))
	for _, e := range f.Entries {
		names = append(names, e.Name)
	}
	slices.Sort(names)
	return names
}

// Lookup returns the value of the input name.
func (f File) Lookup(name string) (string, bool) {
	for _, e := range f.Entries {
		if e.Name == name {
			return e.Value, true
		}
	}
	return "", false
}

// Resolve returns f with every value that is a relative path naming an existing
// regular file under root replaced by that file's absolute path, so a reader that
// opens the value from another working directory (layerInput opens it from the
// scenario package's directory under go test) finds the committed file. Directory
// values and every other value are kept: a directory input such as
// DSH_SCENARIO_TOOLCHAIN1_DIR is joined with the repository root by its reader.
func (f File) Resolve(root string) (File, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return File{}, fmt.Errorf("inputs: %w", err)
	}
	out := File{Path: f.Path, Entries: slices.Clone(f.Entries)}
	for i, e := range out.Entries {
		if e.Value == "" || filepath.IsAbs(e.Value) || !filepath.IsLocal(filepath.FromSlash(e.Value)) {
			continue
		}
		p := filepath.Join(abs, filepath.FromSlash(e.Value))
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			out.Entries[i].Value = p
		}
	}
	return out, nil
}

// GitHubEnv appends f's entries to w in the multi-line-safe NAME<<DELIM form of
// a $GITHUB_ENV file, each with a random delimiter checked to be absent from its
// value. A name already set in environ (os.Environ form) is skipped and
// "kept from the runner: NAME" is written to log, so a runner-level override wins.
func (f File) GitHubEnv(environ []string, w, log io.Writer) error {
	set := map[string]bool{}
	for _, kv := range environ {
		if name, _, ok := strings.Cut(kv, "="); ok {
			set[name] = true
		}
	}
	for _, e := range f.Entries {
		if set[e.Name] {
			fmt.Fprintf(log, "kept from the runner: %s\n", e.Name)
			continue
		}
		delim, err := delimiter(e.Value)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%s<<%s\n%s\n%s\n", e.Name, delim, e.Value, delim); err != nil {
			return fmt.Errorf("inputs: %w", err)
		}
	}
	return nil
}

// delimiter returns a random heredoc delimiter that does not occur in value.
func delimiter(value string) (string, error) {
	for range 8 {
		var b [12]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", fmt.Errorf("inputs: delimiter: %w", err)
		}
		d := "DSH_INPUTS_" + hex.EncodeToString(b[:])
		if !strings.Contains(value, d) {
			return d, nil
		}
	}
	return "", errors.New("inputs: no delimiter absent from the value")
}
