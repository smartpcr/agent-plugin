package lsp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

type stubProvider struct {
	id   string
	exts map[string]string
	res  Result
	err  error
	got  []Query
}

func (p *stubProvider) ID() string                    { return p.id }
func (p *stubProvider) Extensions() map[string]string { return p.exts }
func (p *stubProvider) Status() ProviderStatus        { return ProviderStatus{ID: p.id} }
func (p *stubProvider) Query(_ context.Context, q Query) (Result, error) {
	p.got = append(p.got, q)
	return p.res, p.err
}

func TestReasonsAreDeclared(t *testing.T) {
	for _, r := range Reasons {
		if !r.Valid() || r.Domain() != "lsp" {
			t.Errorf("%q is not an lsp reason", r)
		}
	}
}

// DH-T-CONNECT-12: registration is atomic; routes resolves an overlap and its
// absence is a load error; status and Changed; lsp/unavailable without a provider.
func TestRouterRegistrationRoutesAndStatus(t *testing.T) {
	r := NewRouter(Config{})
	var changes []string
	cancel := r.Watch(func(c Changed) { changes = append(changes, c.Provider) })
	if _, err := r.Query(t.Context(), Query{Operation: OpDefinition, Path: "/w/a.go"}); !herr.Has(err, ReasonUnavailable) {
		t.Fatalf("no provider: %v", err)
	}
	gopls := &stubProvider{id: "gopls", exts: map[string]string{".go": "go"}}
	if err := r.Register(gopls); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(gopls); err == nil {
		t.Fatal("a second registration of one id was accepted")
	}
	if err := r.Register(&stubProvider{}); err == nil {
		t.Fatal("a provider without an id was accepted")
	}
	both := &stubProvider{id: "both", exts: map[string]string{".ts": "typescript", ".go": "go"}}
	err := r.Register(both)
	if !herr.Has(err, ReasonUnavailable) || !strings.Contains(err.Error(), ".go (also gopls)") {
		t.Fatalf("overlap without a route: %v", err)
	}
	if _, err := r.Query(t.Context(), Query{Operation: OpHover, Path: "/w/a.ts"}); !herr.Has(err, ReasonUnavailable) {
		t.Fatalf("a refused registration took .ts: %v", err)
	}
	r.Reconfigure(Config{Routes: map[string]string{".go": "both"}})
	if err := r.Register(both); err != nil {
		t.Fatalf("overlap settled by a route: %v", err)
	}
	if _, err := r.Query(t.Context(), Query{Operation: OpDefinition, Path: "/w/A.GO"}); err != nil {
		t.Fatal(err)
	}
	if len(both.got) != 1 || len(gopls.got) != 0 || both.got[0].Wait != DefaultDiagnosticsWait {
		t.Fatalf("routed to both=%d gopls=%d", len(both.got), len(gopls.got))
	}
	ids := []string{}
	for _, s := range r.Status() {
		ids = append(ids, s.ID)
	}
	if !slices.Equal(ids, []string{"gopls", "both"}) {
		t.Fatalf("status = %v", ids)
	}
	r.Unregister("both")
	r.Unregister("both")
	cancel()
	r.Unregister("gopls")
	if !slices.Equal(changes, []string{"gopls", "both", "both"}) {
		t.Fatalf("changes = %v", changes)
	}
	if _, err := r.Query(t.Context(), Query{Operation: "rename", Path: "/w/a.go"}); !herr.Has(err, ReasonUnsupportedOperation) {
		t.Fatalf("unknown operation: %v", err)
	}
}

func TestRouterCapsAndMergesWorkspaceSymbols(t *testing.T) {
	r := NewRouter(Config{MaxSymbols: 2, MaxDiagnostics: 1})
	if _, err := r.Query(t.Context(), Query{Operation: OpWorkspaceSymbols, Symbol: "x"}); !herr.Has(err, ReasonUnavailable) {
		t.Fatalf("no provider: %v", err)
	}
	a := &stubProvider{id: "a", exts: map[string]string{".a": "a"},
		res: Result{Symbols: []Symbol{{Name: "a1"}, {Name: "a2"}}, Diagnostics: []Diagnostic{{Message: "1"}, {Message: "2"}}}}
	b := &stubProvider{id: "b", exts: map[string]string{".b": "b"}, res: Result{Symbols: []Symbol{{Name: "b1"}}, Indexing: true}}
	c := &stubProvider{id: "c", exts: map[string]string{".c": "c"}, err: herr.New(ReasonServerExited, "gone")}
	for _, p := range []Provider{a, b, c} {
		if err := r.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	res, err := r.Query(t.Context(), Query{Operation: OpWorkspaceSymbols, Symbol: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != "a,b" || len(res.Symbols) != 2 || !res.Truncated || !res.Indexing {
		t.Fatalf("merged = %+v", res)
	}
	res, err = r.Query(t.Context(), Query{Operation: OpDiagnostics, Path: "/w/x.a"})
	if err != nil || len(res.Diagnostics) != 1 || !res.Truncated || res.Provider != "a" {
		t.Fatalf("diagnostics cap: %+v %v", res, err)
	}
	if _, err := r.Query(t.Context(), Query{Operation: OpHover, Path: "/w/x.c"}); !herr.Has(err, ReasonServerExited) {
		t.Fatalf("provider error: %v", err)
	}
	r.Unregister("a")
	r.Unregister("b")
	if _, err := r.Query(t.Context(), Query{Operation: OpWorkspaceSymbols}); !herr.Has(err, ReasonServerExited) {
		t.Fatalf("every provider failed: %v", err)
	}
}

func TestFileURIRoundTrip(t *testing.T) {
	p := filepath.Join(string(filepath.Separator)+"w s", "é#.go")
	if runtime.GOOS == "windows" {
		p = `C:\w s\é#.go`
	}
	uri := FileURI(p)
	if !strings.HasPrefix(uri, "file:///") || strings.Contains(uri, " ") {
		t.Fatalf("uri = %s", uri)
	}
	if got, ok := PathOf(uri); !ok || got != p {
		t.Fatalf("PathOf(%s) = %q, %v", uri, got, ok)
	}
	if runtime.GOOS == "windows" {
		if got, _ := PathOf("file:///c%3A/w/a.go"); got != `c:\w\a.go` {
			t.Fatalf("encoded drive: %q", got)
		}
	}
	if _, ok := PathOf("untitled:1"); ok {
		t.Fatal("a non-file URI was taken")
	}
}

func TestDecodeLocations(t *testing.T) {
	uri := FileURI(testFile)
	rg := `{"start":{"line":1,"character":2},"end":{"line":1,"character":4}}`
	for name, raw := range map[string]string{
		"single": `{"uri":"` + uri + `","range":` + rg + `}`,
		"list":   `[{"uri":"` + uri + `","range":` + rg + `},{"uri":"jdt://x","range":` + rg + `}]`,
		"links":  `[{"targetUri":"` + uri + `","targetRange":` + rg + `,"targetSelectionRange":` + rg + `}]`,
	} {
		got, err := decodeLocations("m", json.RawMessage(raw))
		if err != nil || len(got) != 1 || got[0].Path != testFile || got[0].Range.Start.Character != 2 {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	if got, err := decodeLocations("m", json.RawMessage(" null ")); err != nil || got != nil {
		t.Errorf("null: %+v %v", got, err)
	}
	negEnd := `{"start":{"line":0,"character":0},"end":{"line":-3,"character":0}}`
	for _, bad := range []string{`{"uri":1}`, `[1]`, `[{"uri":"` + uri + `","range":` + negEnd + `}]`} {
		if _, err := decodeLocations("m", json.RawMessage(bad)); !herr.Has(err, ReasonMalformedResponse) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestDecodeHover(t *testing.T) {
	for raw, want := range map[string]string{
		`{"contents":{"kind":"markdown","value":"**f**"}}`:        "**f**",
		`{"contents":"plain"}`:                                    "plain",
		`{"contents":["a",{"language":"go","value":"func f()"}]}`: "a\n\nfunc f()",
		`null`:              "",
		`{"contents":null}`: "",
	} {
		if got, err := decodeHover(json.RawMessage(raw)); err != nil || got != want {
			t.Errorf("%s: %q %v", raw, got, err)
		}
	}
	for _, bad := range []string{`[]`, `{"contents":[1]}`, `{"contents":{"value":1}}`, `{"contents":"x`} {
		if _, err := decodeHover(json.RawMessage(bad)); !herr.Has(err, ReasonMalformedResponse) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestDecodeSymbols(t *testing.T) {
	rg := `{"start":{"line":3,"character":0},"end":{"line":3,"character":1}}`
	nested := `[{"name":"T","kind":23,"range":` + rg + `,"selectionRange":` + rg + `,"children":[{"name":"M","kind":6,"range":` + rg + `,"selectionRange":` + rg + `}]},{"name":"skip","kind":99}]`
	got, err := decodeSymbols("m", testFile, json.RawMessage(nested))
	if err != nil || len(got) != 2 || got[0].Kind != "struct" || got[1].Container != "T" || got[1].Kind != "method" || got[1].Location.Path != testFile {
		t.Fatalf("document symbols: %+v %v", got, err)
	}
	info := `[{"name":"F","kind":12,"containerName":"pkg","location":{"uri":"` + FileURI(testFile) + `","range":` + rg + `}},{"name":"G","kind":12,"location":{"uri":"x:y","range":` + rg + `}}]`
	got, err = decodeSymbols("m", "", json.RawMessage(info))
	if err != nil || len(got) != 1 || got[0].Container != "pkg" || got[0].Kind != "function" {
		t.Fatalf("symbol information: %+v %v", got, err)
	}
	neg := `{"start":{"line":0,"character":-2},"end":{"line":0,"character":1}}`
	for name, raw := range map[string]string{
		"document child": `[{"name":"T","kind":23,"selectionRange":` + rg + `,"children":[{"name":"M","kind":6,"selectionRange":` + neg + `}]}]`,
		"information":    `[{"name":"F","kind":12,"location":{"uri":"` + FileURI(testFile) + `","range":` + neg + `}}]`,
	} {
		if got, err := decodeSymbols("m", testFile, json.RawMessage(raw)); !herr.Has(err, ReasonMalformedResponse) {
			t.Errorf("negative %s: %+v %v", name, got, err)
		}
	}
	if kindName(99) != "kind-99" {
		t.Fatal(kindName(99))
	}
	if _, err := decodeSymbols("m", "", json.RawMessage(`{}`)); !herr.Has(err, ReasonMalformedResponse) {
		t.Fatalf("malformed: %v", err)
	}
}

func TestRequestShapes(t *testing.T) {
	for _, op := range Operations {
		method, params, ok := request(Query{Operation: op, Symbol: "q"}, "file:///a")
		if ok != (op != OpDiagnostics) {
			t.Errorf("%s: ok = %v", op, ok)
			continue
		}
		if !ok {
			continue
		}
		b, _ := json.Marshal(params)
		if op == OpReferences && !strings.Contains(string(b), `"includeDeclaration":true`) {
			t.Errorf("references: %s", b)
		}
		if op == OpWorkspaceSymbols && (method != "workspace/symbol" || string(b) != `{"query":"q"}`) {
			t.Errorf("workspace symbols: %s %s", method, b)
		}
		if op.Positional() != strings.Contains(string(b), `"position"`) {
			t.Errorf("%s: %s", op, b)
		}
	}
}

// A diagnostic with a negative coordinate arrives in a notification, which
// cannot be refused, so it is dropped rather than handed to the tool.
func TestDiagnosticWithANegativeCoordinateIsDropped(t *testing.T) {
	var w wireDiagnostic
	if err := json.Unmarshal([]byte(`{"range":{"start":{"line":-1,"character":0},"end":{"line":0,"character":0}},"message":"m"}`), &w); err != nil {
		t.Fatal(err)
	}
	if d, ok := w.diagnostic(); ok {
		t.Fatalf("kept %+v", d)
	}
	w.Range.Start.Line = 0
	if d, ok := w.diagnostic(); !ok || d.Message != "m" {
		t.Fatalf("valid one dropped: %+v", d)
	}
}
