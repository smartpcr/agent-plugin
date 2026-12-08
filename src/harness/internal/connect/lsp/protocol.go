package lsp

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// FileURI is the file URI of an absolute path, as the protocol names documents.
func FileURI(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // a Windows volume: file:///C:/...
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// PathOf is the absolute path a file URI names; false for another scheme.
func PathOf(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return "", false
	}
	p := u.Path
	if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:] // "/C:/x" is the Windows path "C:/x"
	}
	return filepath.FromSlash(p), true
}

type textDocument struct {
	URI string `json:"uri"`
}

type positionParams struct {
	TextDocument textDocument `json:"textDocument"`
	Position     Position     `json:"position"`
	Context      *refContext  `json:"context,omitempty"`
}

type refContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

// request is the method and parameters of q; ok is false for diagnostics, which
// the server pushes rather than answers.
func request(q Query, uri string) (method string, params any, ok bool) {
	pos := positionParams{TextDocument: textDocument{uri}, Position: q.Position}
	switch q.Operation {
	case OpDefinition:
		return "textDocument/definition", pos, true
	case OpImplementation:
		return "textDocument/implementation", pos, true
	case OpHover:
		return "textDocument/hover", pos, true
	case OpReferences:
		pos.Context = &refContext{IncludeDeclaration: true}
		return "textDocument/references", pos, true
	case OpDocumentSymbols:
		return "textDocument/documentSymbol", struct {
			TextDocument textDocument `json:"textDocument"`
		}{textDocument{uri}}, true
	case OpWorkspaceSymbols:
		return "workspace/symbol", struct {
			Query string `json:"query"`
		}{q.Symbol}, true
	}
	return "", nil, false
}

func malformed(method string, err error) error {
	return herr.Wrap(ReasonMalformedResponse, err, "the language server's answer to "+method+" is malformed")
}

type wireLocation struct {
	URI                  string `json:"uri"`
	Range                *Range `json:"range"`
	TargetURI            string `json:"targetUri"`
	TargetSelectionRange *Range `json:"targetSelectionRange"`
}

// errBadRange reports a range with a negative line or character: the
// protocol's coordinates are unsigned, so such an answer is malformed.
var errBadRange = errors.New("negative line or character in a range")

func validRange(r Range) bool {
	return r.Start.Line >= 0 && r.Start.Character >= 0 && r.End.Line >= 0 && r.End.Character >= 0
}

func (w wireLocation) location() (Location, bool) {
	uri, rg := w.URI, w.Range
	if w.TargetURI != "" { // a LocationLink
		uri, rg = w.TargetURI, w.TargetSelectionRange
	}
	p, ok := PathOf(uri)
	if !ok || rg == nil {
		return Location{}, false
	}
	return Location{Path: p, Range: *rg}, true
}

// decodeLocations reads Location, Location[] or LocationLink[] (or null).
func decodeLocations(method string, raw json.RawMessage) ([]Location, error) {
	raw = bytes.TrimSpace(raw)
	var list []wireLocation
	switch {
	case len(raw) == 0 || bytes.Equal(raw, []byte("null")):
		return nil, nil
	case raw[0] == '{':
		var one wireLocation
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, malformed(method, err)
		}
		list = []wireLocation{one}
	default:
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, malformed(method, err)
		}
	}
	out := make([]Location, 0, len(list))
	for _, w := range list {
		if l, ok := w.location(); ok {
			if !validRange(l.Range) {
				return nil, malformed(method, errBadRange)
			}
			out = append(out, l)
		}
	}
	return out, nil
}

// decodeHover reads the contents of a Hover: MarkupContent, a MarkedString or a
// list of them.
func decodeHover(raw json.RawMessage) (string, error) {
	var h struct {
		Contents json.RawMessage `json:"contents"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return "", malformed("textDocument/hover", err)
	}
	var parts []string
	var one func(json.RawMessage) error
	one = func(r json.RawMessage) error {
		r = bytes.TrimSpace(r)
		switch {
		case len(r) == 0 || bytes.Equal(r, []byte("null")):
			return nil
		case r[0] == '"':
			var s string
			if err := json.Unmarshal(r, &s); err != nil {
				return err
			}
			parts = append(parts, s)
		case r[0] == '[':
			var list []json.RawMessage
			if err := json.Unmarshal(r, &list); err != nil {
				return err
			}
			for _, e := range list {
				if err := one(e); err != nil {
					return err
				}
			}
		default:
			var m struct{ Value string }
			if err := json.Unmarshal(r, &m); err != nil {
				return err
			}
			parts = append(parts, m.Value)
		}
		return nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", nil
	}
	if err := one(h.Contents); err != nil {
		return "", malformed("textDocument/hover", err)
	}
	return strings.Join(parts, "\n\n"), nil
}

var symbolKinds = []string{"", "file", "module", "namespace", "package", "class", "method", "property",
	"field", "constructor", "enum", "interface", "function", "variable", "constant", "string", "number",
	"boolean", "array", "object", "key", "null", "enum-member", "struct", "event", "operator", "type-parameter"}

func kindName(k int) string {
	if k > 0 && k < len(symbolKinds) {
		return symbolKinds[k]
	}
	return "kind-" + strconv.Itoa(k)
}

type wireSymbol struct {
	Name           string        `json:"name"`
	Kind           int           `json:"kind"`
	ContainerName  string        `json:"containerName"`
	Location       *wireLocation `json:"location"`
	SelectionRange *Range        `json:"selectionRange"`
	Children       []wireSymbol  `json:"children"`
}

// decodeSymbols reads DocumentSymbol[] (flattened, the parent as container) or
// SymbolInformation[]; path is the document a DocumentSymbol belongs to.
func decodeSymbols(method, path string, raw json.RawMessage) ([]Symbol, error) {
	var list []wireSymbol
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, malformed(method, err)
	}
	var out []Symbol
	bad := false
	var walk func([]wireSymbol, string)
	walk = func(ws []wireSymbol, container string) {
		for _, w := range ws {
			if bad {
				return
			}
			s := Symbol{Name: w.Name, Kind: kindName(w.Kind), Container: w.ContainerName}
			switch {
			case w.Location != nil:
				l, ok := w.Location.location()
				if !ok {
					continue
				}
				s.Location = l
			case w.SelectionRange != nil:
				s.Container, s.Location = container, Location{Path: path, Range: *w.SelectionRange}
			default:
				continue
			}
			if !validRange(s.Location.Range) {
				bad = true
				return
			}
			out = append(out, s)
			walk(w.Children, w.Name)
		}
	}
	walk(list, "")
	if bad {
		return nil, malformed(method, errBadRange)
	}
	return out, nil
}

var severities = []string{"", "error", "warning", "information", "hint"}

type wireDiagnostic struct {
	Range    Range           `json:"range"`
	Severity int             `json:"severity"`
	Code     json.RawMessage `json:"code"`
	Source   string          `json:"source"`
	Message  string          `json:"message"`
}

type publishDiagnostics struct {
	URI         string           `json:"uri"`
	Version     *int             `json:"version"` // nil when the server omits it
	Diagnostics []wireDiagnostic `json:"diagnostics"`
}

// diagnostic converts w; ok is false for a diagnostic with a negative
// coordinate, which a notification cannot refuse, so the caller drops it.
func (w wireDiagnostic) diagnostic() (Diagnostic, bool) {
	if !validRange(w.Range) {
		return Diagnostic{}, false
	}
	d := Diagnostic{Range: w.Range, Source: w.Source, Message: w.Message}
	if w.Severity > 0 && w.Severity < len(severities) {
		d.Severity = severities[w.Severity]
	}
	var s string
	if json.Unmarshal(w.Code, &s) == nil {
		d.Code = s
	} else if len(w.Code) > 0 && !bytes.Equal(w.Code, []byte("null")) {
		d.Code = string(w.Code)
	}
	return d, true
}
