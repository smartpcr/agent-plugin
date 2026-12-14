package lsptool

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp/stdio"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stublsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

var who = agent.Ref{Session: session.ID("lsp"), Incarnation: 1}

func run() tools.Run { return tools.Run{CallID: "c1", Agent: who} }

func localFiles() (fs.BoundedOpener, bool) { return local.New(), true }

// workspace is a temp project root holding files, the session's directory.
func workspace(t *testing.T, files map[string]string) (string, workdir.Lookup) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := workdirtest.New()
	l.Set(who.Session, root, root)
	return root, l
}

// Gate scenario "Non-BMP positions converted": the emoji before the symbol is
// two UTF-16 units, so the offset sent is the character column plus one per
// emoji, and the location returned maps back to the character column.
func TestNonBMPPositionsConverted(t *testing.T) {
	const decl = `const Smile = "😀"; var Target = 1`
	const use = `func use() { _ = "😀😀" + Smile; _ = Target }`
	root, wd := workspace(t, map[string]string{"a.go": "package a\n\n" + decl + "\n\n" + use + "\n"})
	log := filepath.Join(t.TempDir(), "messages.log")
	svc := lsp.NewRouter(lsp.Config{})
	p := stdio.NewProvider("stub", stdio.ServerConfig{Command: stublsp.Build(t), Args: stublsp.Options{LogFile: log}.Flags(),
		ExtensionToLanguage: map[string]string{".go": "go"}}, stdio.Options{Plan: func(context.Context, stdio.ServerConfig, []string) (sandbox.Launch, error) {
		return sandbox.Trusted("test: the stub language server reads only its fixture"), nil
	}})
	t.Cleanup(func() { _ = p.Close(context.Background()) })
	if err := svc.Register(p); err != nil {
		t.Fatal(err)
	}
	tool := New(svc, Config{}, Options{Workdir: wd, Files: localFiles})

	usePrefix := use[:strings.Index(use, "Target")]
	out, err := tool.Run(t.Context(), In{Operation: "definition", FilePath: "a.go", Line: 5, Character: utf8.RuneCountInString(usePrefix) + 1}, run())
	if err != nil {
		t.Fatal(err)
	}
	declCol := utf8.RuneCountInString(decl[:strings.Index(decl, "Target")]) + 1
	if want := "a.go:3:" + itoa(declCol) + "\n"; !strings.Contains(out, want) {
		t.Fatalf("definition =\n%s\nwant the location %q", out, want)
	}
	if got, want := sentCharacter(t, log), len(utf16.Encode([]rune(usePrefix))); got != want {
		t.Fatalf("UTF-16 offset sent = %d, want %d", got, want)
	}

	// The symbol form resolves to the same offset.
	out2, err := tool.Run(t.Context(), In{Operation: "definition", FilePath: filepath.Join(root, "a.go"), Line: 5, Symbol: "Target"}, run())
	if err != nil || out2 != out {
		t.Fatalf("by symbol = %q, %v; want %q", out2, err, out)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// sentCharacter is the position.character of the first definition the stub read.
func sentCharacter(t *testing.T, log string) int {
	t.Helper()
	f, err := os.Open(log)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m struct {
			Method string `json:"method"`
			Params struct {
				Position lsp.Position `json:"position"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.Method == "textDocument/definition" {
			return m.Params.Position.Character
		}
	}
	t.Fatal("the stub read no definition request")
	return 0
}

type fakeService struct {
	status []lsp.ProviderStatus
	res    lsp.Result
	err    error
	got    []lsp.Query
}

func (f *fakeService) Register(lsp.Provider) error { return nil }
func (f *fakeService) Unregister(string)           {}
func (f *fakeService) Status() []lsp.ProviderStatus {
	return f.status
}
func (f *fakeService) Query(_ context.Context, q lsp.Query) (lsp.Result, error) {
	f.got = append(f.got, q)
	return f.res, f.err
}

type opener func(ctx context.Context, r fs.Ref, within string, limit int64) (io.ReadCloser, fs.Info, error)

func (o opener) OpenBounded(ctx context.Context, r fs.Ref, within string, limit int64) (io.ReadCloser, fs.Info, error) {
	return o(ctx, r, within, limit)
}

type goneLookup struct{}

func (goneLookup) Access(session.ID) (workdir.Access, error) {
	return nil, herr.New("workdir/unavailable", "gone")
}

func TestRunRefusals(t *testing.T) {
	root, wd := workspace(t, map[string]string{"a.go": "one\ntwo 😀 x\n"})
	svc := &fakeService{}
	denied := opener(func(context.Context, fs.Ref, string, int64) (io.ReadCloser, fs.Info, error) {
		return nil, fs.Info{}, herr.New(fs.CodeSandboxDenied, "a link leaves the root")
	})
	huge := opener(func(context.Context, fs.Ref, string, int64) (io.ReadCloser, fs.Info, error) {
		return io.NopCloser(strings.NewReader(strings.Repeat("x", MaxFileBytes+1))), fs.Info{}, nil
	})
	broken := opener(func(context.Context, fs.Ref, string, int64) (io.ReadCloser, fs.Info, error) {
		return io.NopCloser(io.MultiReader(strings.NewReader("x"), iotest{})), fs.Info{}, nil
	})
	with := func(f opener) func() (fs.BoundedOpener, bool) {
		return func() (fs.BoundedOpener, bool) { return f, true }
	}
	for _, tc := range []struct {
		name string
		o    Options
		in   In
		want herr.Reason
	}{
		{"no workdir", Options{Files: localFiles}, In{Operation: "hover", FilePath: "a.go", Line: 1, Character: 1}, lsp.ReasonWorkspaceRequired},
		{"workdir gone", Options{Workdir: goneLookup{}, Files: localFiles}, In{Operation: "hover"}, lsp.ReasonWorkspaceRequired},
		{"bad operation", Options{Workdir: wd, Files: localFiles}, In{Operation: "rename"}, herr.Reason(tools.CodeInvalidArguments)},
		{"no file_path", Options{Workdir: wd, Files: localFiles}, In{Operation: "diagnostics"}, herr.Reason(tools.CodeInvalidArguments)},
		{"no query", Options{Workdir: wd, Files: localFiles}, In{Operation: "workspace_symbols", Query: " "}, herr.Reason(tools.CodeInvalidArguments)},
		{"outside", Options{Workdir: wd, Files: localFiles}, In{Operation: "document_symbols", FilePath: filepath.Join("..", "x.go")}, lsp.ReasonOutsideWorkspace},
		{"link outside", Options{Workdir: wd, Files: with(denied)}, In{Operation: "document_symbols", FilePath: "a.go"}, lsp.ReasonOutsideWorkspace},
		{"no filesystem", Options{Workdir: wd}, In{Operation: "document_symbols", FilePath: "a.go"}, lsp.ReasonUnavailable},
		{"too large", Options{Workdir: wd, Files: with(huge)}, In{Operation: "document_symbols", FilePath: "a.go"}, lsp.ReasonMessageTooLarge},
		{"read fails", Options{Workdir: wd, Files: with(broken)}, In{Operation: "document_symbols", FilePath: "a.go"}, fs.CodeIO},
		{"missing", Options{Workdir: wd, Files: localFiles}, In{Operation: "document_symbols", FilePath: "b.go"}, fs.CodeNotFound},
		{"line 0", Options{Workdir: wd, Files: localFiles}, In{Operation: "hover", FilePath: "a.go", Character: 1}, herr.Reason(tools.CodeInvalidArguments)},
		{"past the line", Options{Workdir: wd, Files: localFiles}, In{Operation: "hover", FilePath: "a.go", Line: 2, Character: 9}, herr.Reason(tools.CodeInvalidArguments)},
		{"no such symbol", Options{Workdir: wd, Files: localFiles}, In{Operation: "hover", FilePath: "a.go", Line: 2, Symbol: "x", Occurrence: 2}, herr.Reason(tools.CodeInvalidArguments)},
	} {
		_, err := New(svc, Config{}, tc.o).Run(t.Context(), tc.in, run())
		if !herr.Has(err, tc.want) {
			t.Errorf("%s: err = %v, want %s", tc.name, err, tc.want)
		}
	}
	if len(svc.got) != 0 {
		t.Fatalf("a refused call reached the service: %+v", svc.got)
	}
	if _, err := New(svc, Config{}, Options{Workdir: wd, Files: localFiles}).Run(t.Context(), In{Operation: "hover", FilePath: "a.go", Line: 2, Character: 7}, run()); err != nil {
		t.Fatal(err)
	}
	if q := svc.got[0]; q.Root != root || q.Position != (lsp.Position{Line: 1, Character: 7}) || q.Text != "one\ntwo 😀 x\n" {
		t.Fatalf("query = %+v", q)
	}
	svc.err = herr.New(lsp.ReasonServerExited, "gone")
	if _, err := New(svc, Config{}, Options{Workdir: wd, Files: localFiles}).Run(t.Context(), In{Operation: "workspace_symbols", Query: "x"}, run()); !herr.Has(err, lsp.ReasonServerExited) {
		t.Fatalf("service error: %v", err)
	}
}

type iotest struct{}

func (iotest) Read([]byte) (int, error) { return 0, errors.New("disk gone") }

func TestRenderCapsAndNotices(t *testing.T) {
	root, wd := workspace(t, map[string]string{"a.go": "😀 x\nline two\n", "b.go": "😀😀 y\n"})
	a, b := filepath.Join(root, "a.go"), filepath.Join(root, "b.go")
	outside := filepath.Join(filepath.Dir(root), "lib.go")
	loc := func(p string, line, char int) lsp.Location {
		return lsp.Location{Path: p, Range: lsp.Range{Start: lsp.Position{Line: line, Character: char}}}
	}
	svc := &fakeService{}
	call := func(cfg Config, in In) string {
		t.Helper()
		out, err := New(svc, cfg, Options{Workdir: wd, Files: localFiles}).Run(t.Context(), in, run())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	refs := In{Operation: "references", FilePath: "a.go", Line: 1, Symbol: "x"}

	svc.res = lsp.Result{Provider: "p", Indexing: true, Locations: []lsp.Location{loc(a, 0, 3), loc(b, 0, 5), loc(outside, 4, 2), loc(b, 9, 1)}}
	want := "Provider: p\nThe language server is still indexing; the answer may be incomplete.\na.go:1:3\nb.go:1:4\n" +
		outside + ":5:3\nb.go:10:2\n"
	if got := call(Config{}, refs); got != want {
		t.Fatalf("references =\n%q\nwant\n%q", got, want)
	}
	if got := call(Config{MaxLocations: 1}, refs); !strings.HasSuffix(got, "a.go:1:3\n[The result was cut; narrow the request to see the rest.]\n") {
		t.Fatalf("maxLocations 1 =\n%s", got)
	}
	if got := call(Config{MaxResultBytes: 90}, refs); len(got) > 90+60 || !strings.HasSuffix(got, "\n[The result was cut; narrow the request to see the rest.]\n") {
		t.Fatalf("maxResultBytes 90 =\n%s", got)
	}

	// A provider that skipped validation must not panic the renderer.
	svc.res = lsp.Result{Provider: "p", Locations: []lsp.Location{loc(a, -1, 0), loc(a, 0, -4)}}
	if got := call(Config{}, refs); got != "Provider: p\na.go:?:?\na.go:?:?\n" {
		t.Fatalf("negative coordinates =\n%q", got)
	}

	svc.res = lsp.Result{Provider: "p", Stale: true, Diagnostics: []lsp.Diagnostic{
		{Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 3}}, Severity: "warning", Source: "vet", Code: "V1", Message: "two\nlines"},
		{Range: lsp.Range{Start: lsp.Position{Line: 1}}, Message: "plain"},
	}}
	if got := call(Config{}, In{Operation: "diagnostics", FilePath: "a.go"}); got != "Provider: p\n"+
		"These are the last diagnostics the server reported; no newer report came within the wait.\n1:3 warning [vet V1]: two lines\n2:1 error: plain\n" {
		t.Fatalf("diagnostics =\n%s", got)
	}
	svc.res = lsp.Result{Provider: "p", Truncated: true, Symbols: []lsp.Symbol{{Name: "x", Kind: "variable", Container: "pkg", Location: loc(a, 0, 3)}}}
	if got := call(Config{}, In{Operation: "workspace_symbols", Query: "x"}); got != "Provider: p\nvariable x in pkg a.go:1:3\n[The result was cut; narrow the request to see the rest.]\n" {
		t.Fatalf("symbols =\n%s", got)
	}
	svc.res = lsp.Result{Provider: "p", Hover: "**x** int"}
	if got := call(Config{}, In{Operation: "hover", FilePath: "a.go", Line: 1, Character: 3}); got != "Provider: p\n**x** int" {
		t.Fatalf("hover =\n%s", got)
	}
	svc.res = lsp.Result{Provider: "p"}
	for in, want := range map[In]string{
		{Operation: "hover", FilePath: "a.go", Line: 1, Character: 1}: "No hover information.",
		{Operation: "diagnostics", FilePath: "a.go"}:                  "No diagnostics.",
		{Operation: "document_symbols", FilePath: "a.go"}:             "No symbols.",
		refs: "No locations.",
	} {
		if got := call(Config{}, in); !strings.Contains(got, want) {
			t.Errorf("%s with nothing = %q", in.Operation, got)
		}
	}
}

// The renderer maps a location only once it is shown: past maxLocations or the
// byte budget no further file is read, however many the server returned.
func TestRenderReadsOnlyShownFiles(t *testing.T) {
	root, wd := workspace(t, map[string]string{"a.go": "x\n"})
	var opened []string
	counting := opener(func(ctx context.Context, r fs.Ref, within string, limit int64) (io.ReadCloser, fs.Info, error) {
		opened = append(opened, r.Path)
		return io.NopCloser(strings.NewReader("x\n")), fs.Info{}, nil
	})
	files := func() (fs.BoundedOpener, bool) { return counting, true }
	locs := make([]lsp.Location, 50)
	for i := range locs {
		locs[i] = lsp.Location{Path: filepath.Join(root, "f"+itoa(i)+".go")}
	}
	syms := make([]lsp.Symbol, len(locs))
	for i, l := range locs {
		syms[i] = lsp.Symbol{Name: "s", Kind: "variable", Location: l}
	}
	for _, tc := range []struct {
		name  string
		cfg   Config
		res   lsp.Result
		in    In
		reads int
	}{
		{"references over maxLocations", Config{MaxLocations: 3}, lsp.Result{Provider: "p", Locations: locs},
			In{Operation: "references", FilePath: "a.go", Line: 1, Character: 1}, 3},
		{"symbols over maxLocations", Config{MaxLocations: 3}, lsp.Result{Provider: "p", Symbols: syms},
			In{Operation: "workspace_symbols", Query: "s"}, 3},
		{"references over maxResultBytes", Config{MaxResultBytes: 30}, lsp.Result{Provider: "p", Locations: locs},
			In{Operation: "references", FilePath: "a.go", Line: 1, Character: 1}, 2},
	} {
		opened = nil
		out, err := New(&fakeService{res: tc.res}, tc.cfg, Options{Workdir: wd, Files: files}).Run(t.Context(), tc.in, run())
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		mapped := slices.DeleteFunc(slices.Clone(opened), func(p string) bool { return p == filepath.Join(root, "a.go") })
		if len(mapped) != tc.reads {
			t.Errorf("%s: read %d result files, want %d", tc.name, len(mapped), tc.reads)
		}
		if !strings.HasSuffix(out, "[The result was cut; narrow the request to see the rest.]\n") {
			t.Errorf("%s: not marked cut:\n%s", tc.name, out)
		}
	}
}

// tool.lsp registers the tool, offered only while lsp.service has a provider.
func TestComponentOffersTheToolWhileAProviderIsRegistered(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	_, wd := workspace(t, nil)
	if _, err := workdir.Key.Provide(root, wd); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		c   *cordis.Component
		cfg any
	}{{scope.Component, cordis.None{}}, {core.Component, cordis.None{}}, {lsp.Item().Component, lsp.Config{}}, {Item().Component, Config{}}} {
		f, err := root.Use(c.c, c.cfg)
		if err != nil || f.Wait() != nil {
			t.Fatalf("%s: %v", c.c.Name(), err)
		}
	}
	var ts tools.Service
	var svc lsp.Service
	g, err := root.Inject([]string{tools.Key.Name(), lsp.Key.Name()}, func(x *cordis.Context) (err error) {
		if ts, err = tools.Key.Get(x); err != nil {
			return err
		}
		svc, err = lsp.Key.Get(x)
		return err
	})
	if err != nil || g.Wait() != nil {
		t.Fatalf("inject: %v", err)
	}
	offered := func() bool {
		v, err := ts.Resolve(context.Background(), tools.Target{Agent: who})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		return slices.ContainsFunc(tools.Declared(v), func(d *tools.Declaration) bool { return d.Name() == ToolName })
	}
	if offered() {
		t.Fatal("lsp offered with no provider")
	}
	if err := svc.Register(stdio.NewProvider("go", stdio.ServerConfig{Command: "unused", ExtensionToLanguage: map[string]string{".go": "go"}}, stdio.Options{})); err != nil {
		t.Fatal(err)
	}
	if !offered() {
		t.Fatal("lsp not offered with a provider registered")
	}
}
