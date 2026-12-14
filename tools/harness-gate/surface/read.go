package surface

import (
	"cmp"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// CordisPackage is the import path of cordis, whose Define declares a catalogue
// component.
const CordisPackage = "github.com/smartpcr/agent-plugin/src/go/cordis"

// The kinds of a Registration, as archtest names them.
const (
	SignInComponent = "sign-in component"
	CredentialKind  = "account credential kind"
)

// Unresolved is the Program of a verb whose Argv[0] does not trace to a
// subprocess.Lookup or LookupProgram of a constant name; NonConstant is an
// argument that is not a constant, which ends the argument prefix.
const (
	Unresolved  = "<unresolved>"
	NonConstant = "<non-constant>"
)

// CodeHosts are the programs whose argument vectors are verbs.
var CodeHosts = []string{"gh", "glab"}

// maxCallDepth is how many calls up a parameter is followed to its call sites.
const maxCallDepth = 4

// maxVectors bounds the argument vectors one Spec yields in one call-site
// context, maxContexts the call-site contexts one Spec is read in. Past either
// bound the Spec yields an Unresolved verb: the reader fails closed rather
// than drop a vector. Variables so a test can reach the bound.
var maxVectors, maxContexts = 64, 1024

// File reads the surface of p: the call graph and the declarations.
func (p *Program) File() File {
	r := newReader(p)
	f := File{Calls: p.Calls(), Components: map[string]string{}}
	f.Verbs = r.verbs()
	defines := r.defines()
	for _, d := range defines {
		f.Components[d.name] = d.pkg
		if signIn(d.name) && !within(d.pkg, p.Module+"/internal/host/auth") {
			f.Registrations = append(f.Registrations, Registration{Package: d.pkg, Kind: SignInComponent, Name: d.name})
		}
	}
	f.Registrations = append(f.Registrations, r.credentialKinds()...)
	f.Registrars = r.registrars(f.Calls, defines)
	return f
}

type fieldKey struct {
	typ   string
	field int
}

type reader struct {
	p            *Program
	fns          []*ssa.Function
	fieldStores  map[fieldKey][]ssa.Value
	globalStores map[*ssa.Global][]ssa.Value
	subprocess   string
	argv         fieldKey

	// The loads of a field (by struct type) and of a package variable, and
	// the fields and package variables whose address goes elsewhere, so their
	// stores are not all of their values.
	fieldReads     map[fieldKey][]ssa.Value
	globalReads    map[*ssa.Global][]ssa.Value
	escapedFields  map[fieldKey]bool
	escapedGlobals map[*ssa.Global]bool

	// One Spec read: cur binds the parameters of the functions on its chain to
	// one call site each; frontier is the function whose parameters the next
	// context would bind; expand is set when the read reached one of them;
	// overflow when a bound was passed.
	cur      *binding
	frontier *ssa.Function
	expand   bool
	overflow bool
	deep     bool
}

// binding is one call-site context: fn's parameters are site's arguments, and
// parent binds the caller's (site.Parent()).
type binding struct {
	fn     *ssa.Function
	site   ssa.CallInstruction
	parent *binding
}

// arg is the argument site passes for p, a parameter of fn.
func (b *binding) arg(p *ssa.Parameter) (ssa.Value, bool) {
	i := slices.Index(b.fn.Params, p)
	c := b.site.Common()
	switch {
	case i < 0:
	case c.IsInvoke() && i == 0:
		return c.Value, true
	case c.IsInvoke() && i-1 < len(c.Args):
		return c.Args[i-1], true
	case !c.IsInvoke() && i < len(c.Args):
		return c.Args[i], true
	}
	return nil, false
}

func (b *binding) holds(fn *ssa.Function) bool {
	for ; b != nil; b = b.parent {
		if b.fn == fn {
			return true
		}
	}
	return false
}

func newReader(p *Program) *reader {
	r := &reader{p: p, fieldStores: map[fieldKey][]ssa.Value{}, globalStores: map[*ssa.Global][]ssa.Value{}, subprocess: p.Module + "/internal/world/subprocess",
		fieldReads: map[fieldKey][]ssa.Value{}, globalReads: map[*ssa.Global][]ssa.Value{}, escapedFields: map[fieldKey]bool{}, escapedGlobals: map[*ssa.Global]bool{}}
	r.argv = fieldKey{r.subprocess + ".Spec", -1}
	for fn := range ssautil.AllFunctions(p.SSA) {
		if fn.Blocks != nil && p.inModule(fn) {
			r.fns = append(r.fns, fn)
		}
	}
	slices.SortFunc(r.fns, func(a, b *ssa.Function) int { return strings.Compare(a.String(), b.String()) })
	r.each(func(_ *ssa.Function, instr ssa.Instruction) {
		escapedGlobals(instr, func(g *ssa.Global) { r.escapedGlobals[g] = true })
		switch x := instr.(type) {
		case *ssa.FieldAddr:
			if escapes(x) {
				r.escapedFields[keyOf(x)] = true
			}
		case *ssa.Field:
			k := fieldKeyAt(x.X.Type(), x.Field)
			r.fieldReads[k] = append(r.fieldReads[k], x)
		case *ssa.UnOp:
			if x.Op != token.MUL {
				return
			}
			switch a := x.X.(type) {
			case *ssa.FieldAddr:
				k := keyOf(a)
				r.fieldReads[k] = append(r.fieldReads[k], x)
			case *ssa.Global:
				r.globalReads[a] = append(r.globalReads[a], x)
			}
		}
		st, ok := instr.(*ssa.Store)
		if !ok {
			return
		}
		switch a := st.Addr.(type) {
		case *ssa.FieldAddr:
			k := keyOf(a)
			r.fieldStores[k] = append(r.fieldStores[k], st.Val)
		case *ssa.Global:
			r.globalStores[a] = append(r.globalStores[a], st.Val)
		}
	})
	return r
}

func (r *reader) each(f func(*ssa.Function, ssa.Instruction)) {
	for _, fn := range r.fns {
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				f(fn, instr)
			}
		}
	}
}

func keyOf(fa *ssa.FieldAddr) fieldKey {
	return fieldKeyAt(fa.X.Type(), fa.Field)
}

// fieldKeyAt keys field of the struct t is or points to by its type.
func fieldKeyAt(t types.Type, field int) fieldKey {
	t = deref(t)
	if st, ok := t.Underlying().(*types.Struct); ok && st.Field(field).Name() == "Argv" {
		// Spec.Argv is keyed by name so the reader can tell it apart.
		return fieldKey{types.TypeString(t, nil), -1}
	}
	return fieldKey{types.TypeString(t, nil), field}
}

func deref(t types.Type) types.Type {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

// verbs traces the Argv of every subprocess.Spec value a module function
// builds to its program and constant arguments.
func (r *reader) verbs() []Verb {
	seen := map[string]bool{}
	var out []Verb
	r.each(func(fn *ssa.Function, instr ssa.Instruction) {
		st, ok := instr.(*ssa.Store)
		if !ok {
			return
		}
		fa, ok := st.Addr.(*ssa.FieldAddr)
		if !ok || keyOf(fa) != r.argv {
			return
		}
		pkg := packagePath(fn)
		if pkg == r.subprocess {
			return
		}
		emit := func(v Verb) {
			if k := v.Package + "\x00" + v.Program + "\x00" + strings.Join(v.Args, "\x00"); !seen[k] {
				seen[k] = true
				out = append(out, v)
			}
		}
		contexts := 0
		if !r.read(pkg, st.Val, fn, nil, 0, &contexts, emit) {
			emit(Verb{Package: pkg, Program: Unresolved, Args: []string{}})
		}
	})
	slices.SortFunc(out, func(a, b Verb) int {
		return strings.Compare(a.Package+" "+a.Program+" "+strings.Join(a.Args, " "), b.Package+" "+b.Program+" "+strings.Join(b.Args, " "))
	})
	return out
}

// read emits the verbs of argv, stored in fn, in context c (level calls up).
// When the read reaches a parameter of the frontier function it is redone once
// per call site of that function, so the arguments of one call site stay
// together (one verb per resolved call site); past maxCallDepth such a
// parameter stays unresolved. It reports false when a bound was passed.
func (r *reader) read(pkg string, argv ssa.Value, fn *ssa.Function, c *binding, level int, contexts *int, emit func(Verb)) bool {
	if *contexts++; *contexts > maxContexts {
		return false
	}
	r.cur, r.frontier, r.expand, r.overflow = c, fn, false, false
	if c != nil {
		r.frontier = c.site.Parent()
	}
	r.deep = level >= maxCallDepth
	var verbs []Verb
	for _, vec := range r.vectors(argv, 0, map[ssa.Value]bool{}) {
		if len(vec) == 0 {
			vec = []ssa.Value{nil}
		}
		for _, prog := range r.program(vec[0]) {
			if prog != Unresolved && !slices.Contains(CodeHosts, prog) {
				continue
			}
			for _, args := range r.args(vec[1:]) {
				verbs = append(verbs, Verb{Package: pkg, Program: prog, Args: args})
			}
		}
	}
	if r.overflow {
		return false
	}
	if r.expand {
		// A caller already on the chain (self-recursion, a cycle back to fn)
		// would read the same parameters again; the values its recursion
		// passes are not followed, so such a caller, or no caller to follow at
		// all, keeps this context's verbs with those parameters unresolved.
		front := r.frontier
		followed, skipped := 0, false
		for _, e := range r.p.Graph.Nodes[front].In {
			if e.Site == nil {
				continue
			}
			if c.holds(e.Site.Parent()) || e.Site.Parent() == fn || e.Site.Parent() == front {
				skipped = true
				continue
			}
			followed++
			if !r.read(pkg, argv, fn, &binding{fn: front, site: e.Site, parent: c}, level+1, contexts, emit) {
				return false
			}
		}
		if followed > 0 && !skipped {
			return true
		}
	}
	for _, v := range verbs {
		emit(v)
	}
	return true
}

// sources follows v through phis, conversions, loads of locals, struct fields
// and package variables (every store of them) and parameters (every call site,
// at most maxCallDepth calls up) to the values it can come from.
func (r *reader) sources(v ssa.Value, depth int, seen map[ssa.Value]bool) []ssa.Value {
	if seen[v] {
		return nil
	}
	seen[v] = true
	switch x := v.(type) {
	case *ssa.Phi:
		var out []ssa.Value
		for _, e := range x.Edges {
			out = append(out, r.sources(e, depth, seen)...)
		}
		return out
	case *ssa.ChangeType:
		return r.sources(x.X, depth, seen)
	case *ssa.Parameter:
		for b := r.cur; b != nil; b = b.parent {
			if b.fn == x.Parent() {
				if a, ok := b.arg(x); ok {
					return r.sources(a, depth, seen)
				}
			}
		}
		if r.frontier != nil && x.Parent() == r.frontier {
			if n := r.p.Graph.Nodes[x.Parent()]; !r.deep && n != nil && len(n.In) > 0 {
				r.expand = true
			}
			return []ssa.Value{v}
		}
		if args := r.callArgs(x, depth); len(args) > 0 {
			var out []ssa.Value
			for _, a := range args {
				out = append(out, r.sources(a, depth+1, seen)...)
			}
			return out
		}
	case *ssa.UnOp:
		if x.Op == token.MUL {
			if stored, ok := r.stores(x.X); ok && len(stored) > 0 {
				var out []ssa.Value
				for _, s := range stored {
					out = append(out, r.sources(s, depth, seen)...)
				}
				return out
			}
		}
	}
	return []ssa.Value{v}
}

// stores are the values stored to addr: a package variable, a field (of a
// local struct only stored to field by field: its own stores; else every store
// of that field), a local. False when they are not all known: the address of
// the variable or field goes elsewhere, so a write through it is no store the
// reader sees.
func (r *reader) stores(addr ssa.Value) ([]ssa.Value, bool) {
	switch a := addr.(type) {
	case *ssa.Global:
		if r.escapedGlobals[a] {
			return nil, false
		}
		return r.globalStores[a], true
	case *ssa.FieldAddr:
		k := keyOf(a)
		if k == r.argv || r.escapedFields[k] {
			return nil, false
		}
		if alloc, ok := a.X.(*ssa.Alloc); ok {
			only, whole := fieldsOnly(alloc)
			if whole {
				// Stored whole: the field's values are not stores of it.
				return nil, false
			}
			if only {
				var out []ssa.Value
				for _, ref := range *alloc.Referrers() {
					if fa, ok := ref.(*ssa.FieldAddr); ok && fa.Field == a.Field {
						out = append(out, storedTo(fa)...)
					}
				}
				return out, true
			}
		}
		return r.fieldStores[k], true
	case *ssa.Alloc:
		if escapes(a) {
			return nil, false
		}
		return storedTo(a), true
	}
	return nil, false
}

// fieldsOnly reports whether the struct alloc is only written field by field
// (no whole store, no address that goes elsewhere: a callee taking it may
// still write its fields, through stores of the field) and whether it is
// stored whole.
func fieldsOnly(alloc *ssa.Alloc) (only, whole bool) {
	only = true
	for _, ref := range *alloc.Referrers() {
		switch x := ref.(type) {
		case *ssa.FieldAddr, *ssa.DebugRef:
		case *ssa.Store:
			if x.Addr == ssa.Value(alloc) {
				whole = true
			}
			only = false
		case *ssa.UnOp:
			if x.Op != token.MUL {
				only = false
			}
		default:
			only = false
		}
	}
	return only, whole
}

// wholeOnly reports whether the struct alloc is written only whole: every
// field address of it is only loaded, and nothing else takes its address.
func wholeOnly(alloc *ssa.Alloc) bool {
	for _, ref := range *alloc.Referrers() {
		switch x := ref.(type) {
		case *ssa.Store:
			if x.Addr != ssa.Value(alloc) || x.Val == ssa.Value(alloc) {
				return false
			}
		case *ssa.UnOp:
			if x.Op != token.MUL {
				return false
			}
		case *ssa.FieldAddr:
			if escapes(x) || len(storedTo(x)) > 0 {
				return false
			}
		case *ssa.DebugRef:
		default:
			return false
		}
	}
	return true
}

func storedTo(addr ssa.Value) []ssa.Value {
	var out []ssa.Value
	for _, ref := range *addr.Referrers() {
		if st, ok := ref.(*ssa.Store); ok && st.Addr == addr {
			out = append(out, st.Val)
		}
	}
	return out
}

// callArgs are the arguments every call site in the call graph passes for p.
func (r *reader) callArgs(p *ssa.Parameter, depth int) []ssa.Value {
	fn := p.Parent()
	i := slices.Index(fn.Params, p)
	n := r.p.Graph.Nodes[fn]
	if depth >= maxCallDepth || i < 0 || n == nil {
		return nil
	}
	var out []ssa.Value
	for _, e := range n.In {
		if e.Site == nil {
			continue
		}
		c := e.Site.Common()
		switch {
		case c.IsInvoke() && i == 0:
			out = append(out, c.Value)
		case c.IsInvoke() && i-1 < len(c.Args):
			out = append(out, c.Args[i-1])
		case !c.IsInvoke() && i < len(c.Args):
			out = append(out, c.Args[i])
		}
	}
	return out
}

// vectors are the element lists a []string value can hold; a nil element is
// one the trace cannot see. An append already on the stack (a loop appending
// to its own result) adds nothing: its other sources give each vector.
func (r *reader) vectors(v ssa.Value, depth int, stack map[ssa.Value]bool) [][]ssa.Value {
	var out [][]ssa.Value
	for _, s := range r.sources(v, depth, map[ssa.Value]bool{}) {
		switch x := s.(type) {
		case *ssa.Slice:
			if alloc, ok := x.X.(*ssa.Alloc); ok {
				if arr, ok := deref(alloc.Type()).Underlying().(*types.Array); ok {
					n := int(arr.Len())
					lo, okLo := sliceBound(x.Low, 0)
					hi, okHi := sliceBound(x.High, n)
					if okLo && okHi && 0 <= lo && lo <= hi && hi <= n {
						out = append(out, r.arrayElems(alloc, n)[lo:hi])
						continue
					}
				}
			}
			out = append(out, []ssa.Value{nil})
		case *ssa.Call:
			if b, ok := x.Call.Value.(*ssa.Builtin); ok && b.Name() == "append" && len(x.Call.Args) == 2 {
				if stack[x] {
					continue
				}
				stack[x] = true
				heads, tails := r.vectors(x.Call.Args[0], depth, stack), r.vectors(x.Call.Args[1], depth, stack)
				delete(stack, x)
				for _, head := range heads {
					for _, tail := range tails {
						out = append(out, append(slices.Clone(head), tail...))
					}
					if len(out) > maxVectors {
						r.overflow = true
						return out
					}
				}
				continue
			}
			out = append(out, []ssa.Value{nil})
		case *ssa.Const:
			out = append(out, nil)
		default:
			out = append(out, []ssa.Value{nil})
		}
		if len(out) > maxVectors {
			r.overflow = true
			return out
		}
	}
	return out
}

// sliceBound is the constant value of a slice bound, def when it is absent; a
// bound that is not a constant is not known.
func sliceBound(v ssa.Value, def int) (int, bool) {
	if v == nil {
		return def, true
	}
	k, ok := v.(*ssa.Const)
	if !ok || k.Value == nil {
		return 0, false
	}
	i, ok := constant.Int64Val(constant.ToInt(k.Value))
	return int(i), ok
}

// arrayElems are the values the n elements of the array alloc holds, nil for
// one the trace cannot see: each element's single store, or the elements of
// the one array copied whole into alloc (a literal built in a temporary).
// An element stored more than once, both whole and by index, through an
// index that is not a constant, or that may be written through an alias
// (aliasWritten), is not seen.
func (r *reader) arrayElems(alloc *ssa.Alloc, n int) []ssa.Value {
	return r.arrayElemsAt(alloc, n, 0)
}

func (r *reader) arrayElemsAt(alloc *ssa.Alloc, n, depth int) []ssa.Value {
	elems := make([]ssa.Value, n)
	whole := storedTo(alloc)
	if len(whole) == 1 && depth < maxCallDepth {
		if load, ok := whole[0].(*ssa.UnOp); ok && load.Op == token.MUL {
			if src, ok := load.X.(*ssa.Alloc); ok {
				elems = r.arrayElemsAt(src, n, depth+1)
			}
		}
	}
	// Stores are counted per element across every IndexAddr of alloc: each
	// a[i] = v in the source is its own IndexAddr, so an element written on
	// one branch and initialised on another has one store per address.
	stored := make([][]ssa.Value, n)
	for _, ref := range *alloc.Referrers() {
		ia, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		vals := storedTo(ia)
		if len(vals) == 0 {
			continue
		}
		k, ok := ia.Index.(*ssa.Const)
		if !ok {
			return make([]ssa.Value, n)
		}
		if i, ok := constant.Int64Val(k.Value); ok && 0 <= i && int(i) < n {
			stored[i] = append(stored[i], vals...)
		}
	}
	for i, vals := range stored {
		if len(vals) == 0 {
			continue
		}
		elems[i] = nil
		if len(vals) == 1 && len(whole) == 0 {
			elems[i] = vals[0]
		}
	}
	for i, w := range r.aliasWritten(alloc, n) {
		if w {
			elems[i] = nil
		}
	}
	return elems
}

// program is what Argv[0] runs: the constant name of the subprocess.Lookup or
// LookupProgram(...).Path it traces to, or Unresolved.
func (r *reader) program(v ssa.Value) []string {
	if v == nil {
		return []string{Unresolved}
	}
	var out []string
	for _, s := range r.sources(v, 0, map[ssa.Value]bool{}) {
		var name []string
		switch x := s.(type) {
		case *ssa.Extract:
			if call := r.lookupCall(x, "Lookup"); call != nil {
				name = r.constName(call.Call.Args[0])
			}
		case *ssa.Field:
			if st, ok := deref(x.X.Type()).Underlying().(*types.Struct); ok && st.Field(x.Field).Name() == "Path" {
				name = r.programPath([]ssa.Value{x.X})
			}
		case *ssa.UnOp:
			// p.Path of a local p the function takes the address of: a load
			// of &p.Path after a store of the whole Program, when nothing
			// else can write p.
			if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL {
				st, ok := deref(fa.X.Type()).Underlying().(*types.Struct)
				if alloc, isAlloc := fa.X.(*ssa.Alloc); ok && isAlloc && st.Field(fa.Field).Name() == "Path" && wholeOnly(alloc) {
					name = r.programPath(storedTo(alloc))
				}
			}
		}
		if len(name) == 0 {
			name = []string{Unresolved}
		}
		for _, n := range name {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// programPath is the constant name of the subprocess.LookupProgram each of
// programs traces to; nil when one does not.
func (r *reader) programPath(programs []ssa.Value) []string {
	var out []string
	for _, v := range programs {
		for _, src := range r.sources(v, 0, map[ssa.Value]bool{}) {
			e, ok := src.(*ssa.Extract)
			if !ok {
				return nil
			}
			call := r.lookupCall(e, "LookupProgram")
			if call == nil {
				return nil
			}
			out = append(out, r.constName(call.Call.Args[0])...)
		}
	}
	return out
}

// lookupCall is the call of subprocess.<fn> whose first result e extracts.
func (r *reader) lookupCall(e *ssa.Extract, fn string) *ssa.Call {
	call, ok := e.Tuple.(*ssa.Call)
	if !ok || e.Index != 0 || len(call.Call.Args) == 0 {
		return nil
	}
	if callee := call.Call.StaticCallee(); callee != nil && Name(callee) == r.subprocess+"."+fn {
		return call
	}
	return nil
}

func (r *reader) constName(v ssa.Value) []string {
	var out []string
	for _, s := range r.sources(v, 0, map[ssa.Value]bool{}) {
		k, ok := s.(*ssa.Const)
		if !ok || k.Value == nil || k.Value.Kind() != constant.String {
			return []string{Unresolved}
		}
		out = append(out, constant.StringVal(k.Value))
	}
	return out
}

// args are the constant argument prefixes elems can hold: each element's
// constant values, a NonConstant element ending the prefix.
func (r *reader) args(elems []ssa.Value) [][]string {
	out := [][]string{{}}
	for _, e := range elems {
		vals := []string{NonConstant}
		if e != nil {
			vals = nil
			for _, s := range r.sources(e, 0, map[ssa.Value]bool{}) {
				v := NonConstant
				if k, ok := s.(*ssa.Const); ok && k.Value != nil && k.Value.Kind() == constant.String {
					v = constant.StringVal(k.Value)
				}
				if !slices.Contains(vals, v) {
					vals = append(vals, v)
				}
			}
		}
		var next [][]string
		done := true
		for _, prefix := range out {
			if n := len(prefix); n > 0 && prefix[n-1] == NonConstant {
				next = append(next, prefix)
				continue
			}
			done = false
			for _, v := range vals {
				next = append(next, append(slices.Clone(prefix), v))
			}
		}
		out = next
		if len(out) > maxVectors {
			r.overflow = true
			break
		}
		if done {
			break
		}
	}
	return out
}

type define struct{ name, pkg, apply string }

// defines are the cordis.Define calls with a constant name.
func (r *reader) defines() []define {
	var out []define
	r.each(func(fn *ssa.Function, instr ssa.Instruction) {
		call, ok := instr.(ssa.CallInstruction)
		if !ok {
			return
		}
		c := call.Common()
		callee := c.StaticCallee()
		if callee == nil || Name(callee) != CordisPackage+".Define" || len(c.Args) < 2 {
			return
		}
		k, ok := c.Args[0].(*ssa.Const)
		if !ok || k.Value == nil || k.Value.Kind() != constant.String {
			return
		}
		d := define{name: constant.StringVal(k.Value), pkg: packagePath(fn)}
		if apply := r.p.funcValue(c.Args[1]); apply != nil {
			d.apply = Name(apply)
		}
		out = append(out, d)
	})
	return out
}

func signIn(name string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(name, func(r rune) bool { return r == '.' || r == '-' }), func(s string) bool {
		return s == "signin" || s == "login"
	})
}

// credentialKinds are the human/account.Kind constants of the module other
// than KindAPIKey and the WithdrawnAccount refusal name.
func (r *reader) credentialKinds() []Registration {
	account := r.p.Module + "/internal/human/account"
	var out []Registration
	for _, pkg := range r.p.Packages {
		scope := pkg.Types.Scope()
		for _, n := range scope.Names() {
			c, ok := scope.Lookup(n).(*types.Const)
			if !ok {
				continue
			}
			named, ok := types.Unalias(c.Type()).(*types.Named)
			if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != account || named.Obj().Name() != "Kind" {
				continue
			}
			if pkg.PkgPath == account && (n == "KindAPIKey" || n == "WithdrawnAccount") {
				continue
			}
			out = append(out, Registration{Package: pkg.PkgPath, Kind: CredentialKind, Name: constant.StringVal(c.Val())})
		}
	}
	return out
}

// registrars are the packages outside internal/testkit calling
// (*host/web.Routes).Handle, each with the Define names whose function reaches
// the call, and the packages other than host/web calling (*net/http.ServeMux)
// Handle or HandleFunc, with no name.
func (r *reader) registrars(calls []Call, defines []define) []Registrar {
	handle := r.p.Module + "/internal/host/web.Routes.Handle"
	web, testkit := r.p.Module+"/internal/host/web", r.p.Module+"/internal/testkit"
	callers := map[string][]string{}
	mux := map[string]bool{}
	r.each(func(fn *ssa.Function, instr ssa.Instruction) {
		call, ok := instr.(ssa.CallInstruction)
		if !ok {
			return
		}
		callee := call.Common().StaticCallee()
		if callee == nil {
			return
		}
		pkg := packagePath(fn)
		switch Name(callee) {
		case handle:
			if !within(pkg, testkit) && !slices.Contains(callers[pkg], Name(fn)) {
				callers[pkg] = append(callers[pkg], Name(fn))
			}
		case "net/http.ServeMux.Handle", "net/http.ServeMux.HandleFunc":
			if pkg != web {
				mux[pkg] = true
			}
		}
	})
	prev := map[string][]string{}
	for _, c := range calls {
		prev[c.To] = append(prev[c.To], c.From)
	}
	var out []Registrar
	for pkg, fns := range callers {
		reached := map[string]bool{}
		queue := slices.Clone(fns)
		for _, f := range fns {
			reached[f] = true
		}
		for ; len(queue) > 0; queue = queue[1:] {
			for _, p := range prev[queue[0]] {
				if !reached[p] {
					reached[p] = true
					queue = append(queue, p)
				}
			}
		}
		names := []string{}
		for _, d := range defines {
			if d.apply != "" && reached[d.apply] && !slices.Contains(names, d.name) {
				names = append(names, d.name)
			}
		}
		slices.Sort(names)
		out = append(out, Registrar{Package: pkg, Names: names})
	}
	// A raw mux registrar keeps its empty set even when its package also
	// registers visible routes: List() never shows its mux routes.
	for pkg := range mux {
		out = append(out, Registrar{Package: pkg, Names: []string{}})
	}
	slices.SortFunc(out, func(a, b Registrar) int {
		return cmp.Or(strings.Compare(a.Package, b.Package), len(b.Names)-len(a.Names))
	})
	return out
}

func within(pkg, root string) bool {
	return pkg == root || strings.HasPrefix(pkg, root+"/")
}
