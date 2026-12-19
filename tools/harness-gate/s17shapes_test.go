package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/inputs"
	"mvdan.cc/sh/v3/syntax"
)

// The reader kinds of architecture.md sec. 3.2.10 (G10/K21).
const (
	kindLayerText = "layer-text"
	kindLayerFile = "layer-file"
	kindText      = "text"
	kindIdent     = "ident"
	kindPath      = "path"
	kindTemplate  = "template"
)

// shellRunners are the scenario helpers that run a command line through the shell
// (realenv_test.go); a need value reaching one is a template.
var shellRunners = map[string]bool{
	"shell": true, "mustShell": true, "spawnShell": true, "startShell": true,
	"startShellTree": true, "shellTree": true, "shellArgv": true, "batchFile": true,
}

// fileOpeners are the os functions that open or stat a value; a need value reaching
// one (and no shell) is a path.
var fileOpeners = map[string]bool{"ReadFile": true, "Open": true, "Stat": true, "Lstat": true, "ReadDir": true}

// readerSrc is the parsed scenario package the kinds are derived from.
type readerSrc struct {
	fset   *token.FileSet
	funcs  map[string]*ast.FuncDecl
	routes []string // the Input of every clientRoute literal
	kinds  map[string]map[string][]string
}

// readerKinds derives each input's reader kind from the Go sources in dir by
// go/ast: a layerInput literal is layer-file; a need (or needList) literal is
// layer-text, ident or path by its suffix (_LAYER; _MODEL, _ROUTE, _EFFORT; _REPOS,
// _DIR, _FILE), else template when its value reaches a shell runner or exec, else
// path when it reaches an os open or stat, else text. A name built as
// "DSH_SCENARIO_"+r.Input+suffix stands for every clientRoute's Input. It returns
// every kind each name is read as, with the reading positions.
func readerKinds(t *testing.T, dir string) map[string]map[string][]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go source under %s: %v", dir, err)
	}
	s := readerSrc{fset: token.NewFileSet(), funcs: map[string]*ast.FuncDecl{}, kinds: map[string]map[string][]string{}}
	var parsed []*ast.File
	for _, f := range files {
		file, err := parser.ParseFile(s.fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, file)
		for _, d := range file.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Body != nil {
				s.funcs[fd.Name.Name] = fd
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if kv, ok := n.(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Input" {
					if v, ok := strLit(kv.Value); ok {
						s.routes = append(s.routes, v)
					}
				}
			}
			return true
		})
	}
	for _, file := range parsed {
		for _, d := range file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) < 2 {
					return true
				}
				fn, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				switch fn.Name {
				case "layerInput":
					if name, ok := strLit(call.Args[1]); ok {
						s.add(name, kindLayerFile, call)
					}
				case "need", "needList":
					for _, name := range s.names(call.Args[1]) {
						s.add(name, s.needKind(name, fd.Body, call), call)
					}
				}
				return true
			})
		}
	}
	return s.kinds
}

func (s *readerSrc) add(name, kind string, at ast.Node) {
	if s.kinds[name] == nil {
		s.kinds[name] = map[string][]string{}
	}
	pos := s.fset.Position(at.Pos())
	s.kinds[name][kind] = append(s.kinds[name][kind], fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line))
}

// names returns the input names a need argument stands for: a literal, or
// "DSH_SCENARIO_"+x.Input+"SUFFIX" for every clientRoute Input.
func (s *readerSrc) names(e ast.Expr) []string {
	if v, ok := strLit(e); ok {
		return []string{v}
	}
	var parts []ast.Expr
	var flat func(ast.Expr)
	flat = func(e ast.Expr) {
		if b, ok := e.(*ast.BinaryExpr); ok && b.Op == token.ADD {
			flat(b.X)
			flat(b.Y)
			return
		}
		parts = append(parts, e)
	}
	flat(e)
	if len(parts) != 3 {
		return nil
	}
	pre, ok1 := strLit(parts[0])
	sel, ok2 := parts[1].(*ast.SelectorExpr)
	suf, ok3 := strLit(parts[2])
	if !ok1 || !ok2 || !ok3 || sel.Sel.Name != "Input" {
		return nil
	}
	var out []string
	for _, r := range s.routes {
		out = append(out, pre+r+suf)
	}
	return out
}

func (s *readerSrc) needKind(name string, body *ast.BlockStmt, call *ast.CallExpr) string {
	switch {
	case strings.HasSuffix(name, "_LAYER"):
		return kindLayerText
	case strings.HasSuffix(name, "_MODEL"), strings.HasSuffix(name, "_ROUTE"), strings.HasSuffix(name, "_EFFORT"):
		return kindIdent
	case strings.HasSuffix(name, "_REPOS"), strings.HasSuffix(name, "_DIR"), strings.HasSuffix(name, "_FILE"):
		return kindPath
	}
	shell, open := s.reaches(body, taint(body, call, nil), call, 0)
	switch {
	case shell:
		return kindTemplate
	case open:
		return kindPath
	}
	return kindText
}

// taint returns the identifiers of body whose value is computed from seed (a node)
// or from an identifier in from, to a fixed point over assignments.
func taint(body *ast.BlockStmt, seed ast.Node, from map[string]bool) map[string]bool {
	set := map[string]bool{}
	for k := range from {
		set[k] = true
	}
	for changed := true; changed; {
		changed = false
		ast.Inspect(body, func(n ast.Node) bool {
			var lhs, rhs []ast.Expr
			switch a := n.(type) {
			case *ast.AssignStmt:
				lhs, rhs = a.Lhs, a.Rhs
			case *ast.ValueSpec:
				for _, id := range a.Names {
					lhs = append(lhs, id)
				}
				rhs = a.Values
			default:
				return true
			}
			if !slices.ContainsFunc(rhs, func(e ast.Expr) bool { return mentions(e, seed, set) }) {
				return true
			}
			for i, l := range lhs {
				if len(lhs) == len(rhs) && !mentions(rhs[i], seed, set) {
					continue
				}
				// An error or ok result carries no part of the value.
				if id, ok := l.(*ast.Ident); ok && id.Name != "_" && id.Name != "err" && id.Name != "ok" && !set[id.Name] {
					set[id.Name], changed = true, true
				}
			}
			return true
		})
	}
	return set
}

// baseOnly names the calls of which only the first argument is a value's path or
// template: expand substitutes its vars into the template, and a path built under
// a base (filepath.Join(dir, name), profile.LayerPath(home, name)) makes the later
// arguments names, not paths.
func baseOnly(call *ast.CallExpr) bool {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name == "expand"
	case *ast.SelectorExpr:
		return fn.Sel.Name == "Join" || strings.HasSuffix(fn.Sel.Name, "Path")
	}
	return false
}

// mentions reports whether e holds seed or an identifier of set; of a baseOnly
// call only the first argument counts.
func mentions(e ast.Node, seed ast.Node, set map[string]bool) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		if n != nil && n == seed {
			found = true
		}
		if call, ok := n.(*ast.CallExpr); ok && call != seed {
			if baseOnly(call) && len(call.Args) > 0 {
				found = mentions(call.Args[0], seed, set)
				return false
			}
		}
		// m["key"] reads one entry, not every value the map was built from.
		if ix, ok := n.(*ast.IndexExpr); ok && ix != seed {
			if _, lit := strLit(ix.Index); lit {
				return false
			}
		}
		if id, ok := n.(*ast.Ident); ok && set[id.Name] {
			found = true
		}
		return !found
	})
	return found
}

// reaches reports whether a value computed from seed or set reaches a shell
// runner or exec (shell), or an os open or stat (open), in body or, through a
// parameter, in a package function body calls (at most four calls deep).
func (s *readerSrc) reaches(body *ast.BlockStmt, set map[string]bool, seed ast.Node, depth int) (shell, open bool) {
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || shell {
			return !shell
		}
		var args []int
		for i, a := range call.Args {
			if mentions(a, seed, set) {
				args = append(args, i)
			}
		}
		if len(args) == 0 {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			if shellRunners[fn.Name] {
				shell = true
				return false
			}
			fd := s.funcs[fn.Name]
			if fd == nil || depth >= 4 || fn.Name == "need" || fn.Name == "expand" {
				return true
			}
			params := paramNames(fd)
			for _, i := range args {
				if i < len(params) && params[i] != "_" {
					sh, op := s.reaches(fd.Body, taint(fd.Body, nil, map[string]bool{params[i]: true}), nil, depth+1)
					shell, open = shell || sh, open || op
				}
			}
		case *ast.SelectorExpr:
			if pkg, ok := fn.X.(*ast.Ident); ok {
				switch {
				case pkg.Name == "exec" && (fn.Sel.Name == "Command" || fn.Sel.Name == "CommandContext"):
					shell = true
				case pkg.Name == "os" && fileOpeners[fn.Sel.Name]:
					open = true
				}
			}
		}
		return !shell
	})
	return shell, open
}

func paramNames(fd *ast.FuncDecl) []string {
	var out []string
	for _, f := range fd.Type.Params.List {
		if len(f.Names) == 0 {
			out = append(out, "_")
		}
		for _, n := range f.Names {
			out = append(out, n.Name)
		}
	}
	return out
}

func strLit(e ast.Expr) (string, bool) {
	b, ok := e.(*ast.BasicLit)
	if !ok || b.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(b.Value)
	return v, err == nil
}

// placeholder is a {name} the scenarios expand in a value.
var placeholder = regexp.MustCompile(`\{[a-z][a-z0-9]*\}`)

// identValue is the shape of an ident value.
var identValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// templatePrograms are the programs a template may run besides a dsh command:
// shell builtins and base utilities every runner has.
var templatePrograms = map[string]bool{"echo": true, "exit": true, "kill": true, "printf": true, "sleep": true, "true": true, "false": true, "test": true}

// pendingPrograms are the programs a template may name before the gap that builds
// them merges; a template naming one is logged, not failed.
var pendingPrograms = map[string]string{"dsh-replay": "G3 (src/harness/test/replay/cmd/dsh-replay, stage toolchain record and replay)"}

// pendingPath is a path input whose directory a later gap commits: only Value,
// and only while it does not exist, is logged instead of failed.
type pendingPath struct{ Value, Why string }

// pendingPaths are the path inputs whose directory a later gap commits.
var pendingPaths = map[string]pendingPath{"DSH_SCENARIO_TOOLCHAIN1_DIR": {
	Value: "src/harness/test/replay/testdata/toolchain-1",
	Why:   "G3 (stage toolchain record and replay) commits it",
}}

// dshCommands returns every "dsh ..." command path the CLI tree declares
// (src/harness/internal/cli/tree.go): true for a command with a run handler,
// false for a group that only holds children.
func dshCommands(t *testing.T, root string) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "src", "harness", "internal", "cli", "tree.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		name, runs := "", false
		for _, el := range lit.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			switch k, _ := kv.Key.(*ast.Ident); {
			case k == nil:
			case k.Name == "run":
				runs = true
			case k.Name == "spec":
				if spec, ok := kv.Value.(*ast.CompositeLit); ok {
					for _, sel := range spec.Elts {
						if skv, ok := sel.(*ast.KeyValueExpr); ok {
							if sk, ok := skv.Key.(*ast.Ident); ok && sk.Name == "Name" {
								name, _ = strLit(skv.Value)
							}
						}
					}
				}
			}
		}
		if strings.HasPrefix(name, "dsh ") {
			out[name] = runs
		}
		return true
	})
	if !slices.Contains(slices.Collect(maps.Values(out)), true) {
		t.Fatal("no runnable dsh command in the CLI tree")
	}
	return out
}

// templateFindings parses a template (placeholders replaced) with mvdan.cc/sh/v3
// and checks every command it runs: a dsh command must exist in the CLI tree, any
// other program must be a base utility or a pending one.
func templateFindings(t *testing.T, name, value string, commands map[string]bool) []string {
	f, err := syntax.NewParser().Parse(strings.NewReader(placeholder.ReplaceAllString(value, "x")), name)
	if err != nil {
		return []string{fmt.Sprintf("%s: the template does not parse: %v", name, err)}
	}
	var out []string
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		var words []string
		for _, w := range call.Args {
			words = append(words, wordText(w))
		}
		switch prog := words[0]; {
		case prog == "dsh":
			path, i := "dsh", 1
			for ; i < len(words) && strings.HasPrefix(words[i], "-"); i++ {
				if !strings.Contains(words[i], "=") {
					i++
				}
			}
			for ; i < len(words); i++ {
				if _, known := commands[path+" "+words[i]]; !known {
					break
				}
				path += " " + words[i]
			}
			switch runs, known := commands[path]; {
			case !known:
				out = append(out, fmt.Sprintf("%s: %q names no command of the dsh CLI tree", name, strings.Join(words, " ")))
			case !runs:
				out = append(out, fmt.Sprintf("%s: %q stops at the group %q, which runs no command", name, strings.Join(words, " "), path))
			}
		case templatePrograms[prog]:
		case pendingPrograms[prog] != "":
			t.Logf("%s runs %s, which %s builds", name, prog, pendingPrograms[prog])
		default:
			out = append(out, fmt.Sprintf("%s: runs %q, neither a dsh command nor a base utility", name, prog))
		}
		return true
	})
	return out
}

// wordText returns a shell word with its quotes removed; an expansion reads as $.
func wordText(w *syntax.Word) string {
	var b strings.Builder
	var parts func([]syntax.WordPart)
	parts = func(ps []syntax.WordPart) {
		for _, p := range ps {
			switch p := p.(type) {
			case *syntax.Lit:
				b.WriteString(p.Value)
			case *syntax.SglQuoted:
				b.WriteString(p.Value)
			case *syntax.DblQuoted:
				parts(p.Parts)
			default:
				b.WriteString("$")
			}
		}
	}
	parts(w.Parts)
	return b.String()
}

// layerDecode is what src/harness/internal/testkit/layercheck made of one layer.
type layerDecode struct {
	Name  string `json:"name"`
	Ops   int    `json:"ops"`
	Error string `json:"error"`
}

// decodeLayers decodes texts with the real layer decoder (boot/profile) through
// the layercheck command of module src/harness, which this module cannot import.
func decodeLayers(t *testing.T, root string, texts map[string]string) map[string]layerDecode {
	t.Helper()
	type layer struct {
		Name string `json:"name"`
		Text string `json:"text"`
	}
	var in []layer
	for k, v := range texts {
		in = append(in, layer{Name: k, Text: v})
	}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "-C", filepath.Join(root, "src", "harness"), "run", "./internal/testkit/layercheck")
	cmd.Stdin = bytes.NewReader(data)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("layercheck: %v\n%s", err, stderr.String())
	}
	var got []layerDecode
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("layercheck output: %v\n%s", err, out)
	}
	res := map[string]layerDecode{}
	for _, r := range got {
		res[r.Name] = r
	}
	return res
}

// shapeCheck checks entries against their derived reader kinds; layers are
// decoded in one batch.
type shapeCheck struct {
	t        *testing.T
	root     string
	kinds    map[string]map[string][]string
	commands map[string]bool
}

func (c shapeCheck) findings(entries []inputs.Entry) []string {
	var out []string
	texts := map[string]string{}
	key := func(e inputs.Entry) string { return e.Name + "=" + e.Value }
	kindOf := map[string]string{}
	for _, e := range entries {
		ks := c.kinds[e.Name]
		switch len(ks) {
		case 0:
			out = append(out, fmt.Sprintf("%s: no reader in the scenario sources derives its kind", e.Name))
			continue
		case 1:
		default:
			out = append(out, fmt.Sprintf("%s: read by more than one kind: %v", e.Name, ks))
			continue
		}
		for k := range ks {
			kindOf[e.Name] = k
		}
		switch kindOf[e.Name] {
		case kindLayerText:
			texts[key(e)] = placeholder.ReplaceAllString(e.Value, "x")
		case kindLayerFile:
			rel := filepath.ToSlash(filepath.Clean(e.Value))
			data, err := os.ReadFile(filepath.Join(c.root, filepath.FromSlash(rel)))
			if err != nil || !strings.HasPrefix(rel, "tools/harness-gate/inputs/s17/") {
				out = append(out, fmt.Sprintf("%s: %q is not a committed layer template under tools/harness-gate/inputs/s17/ (%v)", e.Name, e.Value, err))
				continue
			}
			texts[key(e)] = placeholder.ReplaceAllString(string(data), "x")
		}
	}
	decoded := map[string]layerDecode{}
	if len(texts) > 0 {
		decoded = decodeLayers(c.t, c.root, texts)
	}
	for _, e := range entries {
		switch kindOf[e.Name] {
		case kindLayerText, kindLayerFile:
			if d, ok := decoded[key(e)]; ok && (d.Error != "" || d.Ops == 0) {
				out = append(out, fmt.Sprintf("%s: %q does not decode to a layer item: ops=%d %s", e.Name, e.Value, d.Ops, d.Error))
			}
		case kindText:
			if strings.TrimSpace(e.Value) == "" {
				out = append(out, e.Name+": empty text")
			} else if _, err := os.Stat(filepath.Join(c.root, filepath.FromSlash(e.Value))); err == nil {
				out = append(out, fmt.Sprintf("%s: the text %q names a file", e.Name, e.Value))
			}
		case kindIdent:
			if !identValue.MatchString(e.Value) {
				out = append(out, fmt.Sprintf("%s: %q is not an identifier", e.Name, e.Value))
			}
		case kindPath:
			_, err := os.Stat(filepath.Join(c.root, filepath.FromSlash(e.Value)))
			switch p, pending := pendingPaths[e.Name]; {
			case err == nil:
			case errors.Is(err, fs.ErrNotExist) && pending && e.Value == p.Value:
				c.t.Logf("%s: %s is not committed yet: %s", e.Name, e.Value, p.Why)
			case errors.Is(err, fs.ErrNotExist):
				out = append(out, fmt.Sprintf("%s: the path %q does not exist", e.Name, e.Value))
			default:
				out = append(out, fmt.Sprintf("%s: the path %q cannot be checked: %v", e.Name, e.Value, err))
			}
		case kindTemplate:
			out = append(out, templateFindings(c.t, e.Name, e.Value, c.commands)...)
		}
	}
	slices.Sort(out)
	return out
}

// TestS17InputsValueShapes checks every s17.env value against the reader kind the
// scenario sources derive for its name (G10/K21, architecture.md sec. 3.2.10), and
// that the check catches a path given to a layer-text reader, layer text given to
// layerInput, a template naming a command the dsh CLI lacks, a name read by two
// kinds and a name no reader derives.
func TestS17InputsValueShapes(t *testing.T) {
	requireSelfGate(t)
	root := mustAbs(t, filepath.Join("..", ".."))
	f, err := inputs.Load(filepath.Join(root, filepath.FromSlash(s17InputsFile)))
	if err != nil {
		t.Fatal(err)
	}
	c := shapeCheck{t: t, root: root, commands: dshCommands(t, root),
		kinds: readerKinds(t, filepath.Join(root, "src", "harness", "internal", "testkit", "scenarios"))}
	for _, e := range f.Entries {
		t.Logf("%s: %v", e.Name, c.kinds[e.Name])
	}
	for _, finding := range c.findings(f.Entries) {
		t.Error(finding)
	}

	fixtures := []inputs.Entry{
		{Name: "DSH_SCENARIO_PREFLIGHT_LAYER", Value: "tools/harness-gate/inputs/s17/sdk1-layer.yml"},
		{Name: "DSH_SCENARIO_SDK1_LAYER", Value: "[{insert: [{id: route, name: llm.claude-code}]}]"},
		{Name: "DSH_SCENARIO_AGENT3_LOG", Value: `dsh --home "{home}" serve`},
		{Name: "DSH_SCENARIO_LOADER_DISABLE", Value: `dsh --home "{home}" config disable --profile {profile} probe-b`},
		{Name: "DSH_SCENARIO_LOADER_INSPECT", Value: `dsh --home "{home}" config show --profile {profile} --format json`},
		{Name: "DSH_SCENARIO_TOOLCHAIN1_DIR", Value: "src/harness/test/replay/testdata/not-toolchain-1"},
		{Name: "DSH_SCENARIO_NOT_READ", Value: "x"},
	}
	got := strings.Join(c.findings(fixtures), "\n")
	for _, want := range []string{
		"DSH_SCENARIO_PREFLIGHT_LAYER: \"tools/harness-gate/inputs/s17/sdk1-layer.yml\" does not decode",
		"DSH_SCENARIO_SDK1_LAYER: \"[{insert",
		"DSH_SCENARIO_AGENT3_LOG: \"dsh --home x serve\" names no command",
		"DSH_SCENARIO_LOADER_DISABLE: \"dsh --home x config disable --profile x probe-b\" stops at the group \"dsh config\"",
		"DSH_SCENARIO_TOOLCHAIN1_DIR: the path \"src/harness/test/replay/testdata/not-toolchain-1\" does not exist",
		"DSH_SCENARIO_NOT_READ: no reader",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("fixture findings lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "DSH_SCENARIO_LOADER_INSPECT") {
		t.Errorf("a runnable config subcommand is a finding:\n%s", got)
	}

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a_test.go"), "package x\n\nfunc a(t T) { mustShell(t, need(t, \"DSH_SCENARIO_X\", \"\")) }\n")
	writeFile(t, filepath.Join(dir, "b_test.go"), "package x\n\nfunc b(t T) { send(need(t, \"DSH_SCENARIO_X\", \"\")) }\n")
	if ks := readerKinds(t, dir)["DSH_SCENARIO_X"]; len(ks) != 2 || ks[kindTemplate] == nil || ks[kindText] == nil {
		t.Errorf("a name read as a template and as text derives %v", ks)
	}
	if got := (shapeCheck{t: t, root: dir, kinds: readerKinds(t, dir)}).findings([]inputs.Entry{{Name: "DSH_SCENARIO_X", Value: "x"}}); len(got) != 1 || !strings.Contains(got[0], "more than one kind") {
		t.Errorf("a name read by two kinds: findings %q", got)
	}
}
