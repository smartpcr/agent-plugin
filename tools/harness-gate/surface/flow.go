package surface

import (
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// maxCallbackDepth bounds how many loads of nested struct fields and maps
// fieldsOf and mapValues follow, as the verb reader does, and how many calls a
// frame chain remembers (flow.frame). A deeper call chain is still followed,
// without the frames beyond the bound.
const maxCallbackDepth = 4

type callback struct {
	from   *ssa.Function
	v      ssa.Value
	stored bool
	ctx    *frame
}

// frame is a call whose callee's results the trace is in: a parameter of that
// callee is the argument this site passes, not any other caller's. Frames are
// interned (flow.frame), so one chain of calls is one key of seen.
type frame struct {
	fn   *ssa.Function
	site *ssa.CallCommon
	next *frame
	n    int // frames in the chain, this one included
}

// onChain reports whether fn's results are already being traced in ctx.
func (ctx *frame) onChain(fn *ssa.Function) bool {
	for ; ctx != nil; ctx = ctx.next {
		if ctx.fn == fn {
			return true
		}
	}
	return false
}

type globalField struct {
	g     *ssa.Global
	field int
}

// flow reconstructs, per call site, the module functions a library may call on
// behalf of the module function handing it a value (Program.Calls). A value
// the trace follows to its sources gives exactly the functions it can hold. A
// function or interface value it cannot follow gives none: matching it by type
// to every module function a library calls joins every callback of that type to
// every caller (each func() closure to each tool body), which is the false path
// per-call-site folding exists to prevent; a value of a module type still gives
// the methods of that type a library calls.
type flow struct {
	p   *Program
	add func(from, to *ssa.Function)

	globals      map[*ssa.Global][]ssa.Value // whole stores of a package variable
	globalFields map[globalField][]ssa.Value // stores of one field of a package variable
	escaped      map[*ssa.Global]bool        // package variables whose address is used otherwise
	fields       map[fieldKey][]ssa.Value    // stores of a field, by struct type
	closures     map[*ssa.Function][]*ssa.MakeClosure
	frames       map[frame]*frame

	// The trace of a stored value (stored.go).
	nodes  map[storedKey]*storedNode
	open   []*storedNode
	cur    *storedNode
	visits int // values stepped
	sets   funcSets

	// The methods of each module type a library function calls in the VTA
	// graph.
	libByRecv map[*types.TypeName][]*ssa.Function
}

func (p *Program) newFlow(add func(from, to *ssa.Function)) *flow {
	f := &flow{
		p: p, add: add,
		globals:      map[*ssa.Global][]ssa.Value{},
		globalFields: map[globalField][]ssa.Value{},
		escaped:      map[*ssa.Global]bool{},
		fields:       map[fieldKey][]ssa.Value{},
		closures:     map[*ssa.Function][]*ssa.MakeClosure{},
		frames:       map[frame]*frame{},
		nodes:        map[storedKey]*storedNode{},
		sets:         newFuncSets(),
		libByRecv:    map[*types.TypeName][]*ssa.Function{},
	}
	for fn := range ssautil.AllFunctions(p.SSA) {
		if fn.Blocks == nil || !p.inModule(fn) {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				f.scan(instr)
			}
		}
	}
	for fn, n := range p.Graph.Nodes {
		if fn == nil || !p.inModule(fn) || fn.Signature.Recv() == nil {
			continue
		}
		if !slices.ContainsFunc(n.In, func(e *callgraph.Edge) bool {
			return e.Caller != nil && e.Caller.Func != nil && !p.inModule(e.Caller.Func)
		}) {
			continue
		}
		if tn := typeName(fn.Signature.Recv().Type()); tn != nil {
			f.libByRecv[tn] = append(f.libByRecv[tn], fn)
		}
	}
	return f
}

func (f *flow) scan(instr ssa.Instruction) {
	switch x := instr.(type) {
	case *ssa.Store:
		switch a := x.Addr.(type) {
		case *ssa.Global:
			f.globals[a] = append(f.globals[a], x.Val)
		case *ssa.FieldAddr:
			k := fieldKeyOf(a.X.Type(), a.Field)
			f.fields[k] = append(f.fields[k], x.Val)
			if g, ok := a.X.(*ssa.Global); ok {
				gk := globalField{g, a.Field}
				f.globalFields[gk] = append(f.globalFields[gk], x.Val)
			}
		}
	case *ssa.MakeClosure:
		fn := x.Fn.(*ssa.Function)
		f.closures[fn] = append(f.closures[fn], x)
	}
	escapedGlobals(instr, func(g *ssa.Global) { f.escaped[g] = true })
}

// escapedGlobals calls mark for each package variable instr uses other than as
// the address of a store to it, a load of it, or a field address only stored
// to and loaded from. Such a variable may be written through that address:
// its own stores are not all of its values.
func escapedGlobals(instr ssa.Instruction, mark func(*ssa.Global)) {
	var ops []*ssa.Value
	for _, op := range instr.Operands(ops) {
		g, ok := (*op).(*ssa.Global)
		if !ok {
			continue
		}
		switch x := instr.(type) {
		case *ssa.Store:
			if x.Addr == g && x.Val != ssa.Value(g) {
				continue
			}
		case *ssa.UnOp:
			if x.Op == token.MUL {
				continue
			}
		case *ssa.FieldAddr:
			if !escapes(x) {
				continue
			}
		case *ssa.DebugRef:
			continue
		}
		mark(g)
	}
}

// escapes reports whether addr is used other than as the address of a store or
// a load.
func escapes(addr ssa.Value) bool {
	for _, r := range *addr.Referrers() {
		switch r := r.(type) {
		case *ssa.Store:
			if r.Addr != addr || r.Val == addr {
				return true
			}
		case *ssa.UnOp:
			if r.Op != token.MUL {
				return true
			}
		case *ssa.DebugRef:
		default:
			return true
		}
	}
	return false
}

// callbacks adds an edge from `from` to each module function v may hold when v
// is handed to a library. It follows v through conversions
// (http.HandlerFunc(f)), phis, closures and their bound free variables, loads
// of locals, package variables and struct fields (each field of a local or a
// package variable by its own stores, any other by every store of that field
// of that struct type), lookups in maps built in place, the elements of a
// variadic call's slice, the results of module functions (in the frame of the
// call, whose parameters are the arguments of that call), and parameters. A
// parameter reached directly is each call site of the function, whose caller
// then gets the edge to the value that site passes, so the callback of one
// caller of a forwarding helper never joins another caller's path. A parameter
// of a function neither from nor enclosing it, or one reached through a package
// variable, a non-local struct field or a map (stored: a setter called
// earlier), is each call site's argument too, but the edge stays with from,
// the function handing the value to the library, since the setter's caller
// never invokes it. A concrete value converted to an interface
// gives its type's methods a library calls. A value it cannot follow is
// unresolved.
func (f *flow) callbacks(from *ssa.Function, v ssa.Value, seen map[callback]bool) {
	f.trace(from, v, false, nil, seen)
}

func (f *flow) trace(from *ssa.Function, v ssa.Value, stored bool, ctx *frame, seen map[callback]bool) {
	if v == nil {
		return
	}
	if stored {
		f.traceStored(from, v, ctx, seen)
		return
	}
	key := callback{from, v, stored, ctx}
	if seen[key] {
		return
	}
	seen[key] = true
	f.step(from, v, stored, ctx, seen)
}

// step follows v one step back to the values it can hold: the body of trace
// and of visit, which differ only in what they do with a value already met.
func (f *flow) step(from *ssa.Function, v ssa.Value, stored bool, ctx *frame, seen map[callback]bool) {
	f.visits++
	follow := func(vals []ssa.Value, ok, st bool) {
		if !ok {
			f.unresolved(from, v)
			return
		}
		for _, val := range vals {
			f.trace(from, val, st, ctx, seen)
		}
	}
	switch x := v.(type) {
	case *ssa.ChangeType:
		f.trace(from, x.X, stored, ctx, seen)
	case *ssa.MakeInterface:
		if _, ok := x.X.Type().Underlying().(*types.Signature); ok {
			f.trace(from, x.X, stored, ctx, seen)
			return
		}
		f.unresolved(from, x.X)
	case *ssa.MakeClosure:
		f.trace(from, x.Fn, stored, ctx, seen)
	case *ssa.Function:
		if f.p.inModule(x) {
			f.emit(from, x)
		}
	case *ssa.Const:
		// nil holds no function.
	case *ssa.Phi:
		follow(x.Edges, true, stored)
	case *ssa.FreeVar:
		vals, ok := f.bindings(x)
		follow(vals, ok, stored)
	case *ssa.UnOp:
		if x.Op != token.MUL {
			f.unresolved(from, v)
			return
		}
		vals, ok := f.loads(x.X)
		follow(vals, ok, stored || !local(x.X))
	case *ssa.Field:
		vals, ok := f.fieldValue(x)
		load, isLoad := x.X.(*ssa.UnOp)
		follow(vals, ok, stored || !isLoad || load.Op != token.MUL || !local(load.X))
	case *ssa.Lookup:
		vals, ok := f.mapValues(x.X, 0)
		follow(vals, ok, true)
	case *ssa.Slice:
		vals, ok := elems(x.X)
		follow(vals, ok, stored)
	case *ssa.Call:
		f.results(from, x, 0, stored, ctx, seen)
	case *ssa.Extract:
		call, ok := x.Tuple.(*ssa.Call)
		if !ok {
			f.unresolved(from, v)
			return
		}
		f.results(from, call, x.Index, stored, ctx, seen)
	case *ssa.Parameter:
		fn := x.Parent()
		i := slices.Index(fn.Params, x)
		if i >= 0 && ctx != nil && ctx.fn == fn {
			if a := argAt(ctx.site, i); a != nil {
				f.trace(from, a, stored, ctx.next, seen)
				return
			}
		}
		n := f.p.Graph.Nodes[fn]
		if i < 0 || n == nil {
			f.unresolved(from, v)
			return
		}
		followed := 0
		for _, e := range n.In {
			caller := e.Caller.Func
			if e.Site == nil || caller == nil || !f.p.inModule(caller) {
				continue
			}
			if a := argAt(e.Site.Common(), i); a != nil {
				followed++
				owner := caller
				if stored || !enclosedBy(from, fn) {
					owner = from
				}
				f.trace(owner, a, stored, nil, seen)
			}
		}
		if followed == 0 {
			f.unresolved(from, v)
		}
	default:
		f.unresolved(from, v)
	}
}

// results follows result i of each module function call may call, in the
// frame of call.
func (f *flow) results(from *ssa.Function, call *ssa.Call, i int, stored bool, ctx *frame, seen map[callback]bool) {
	var callees []*ssa.Function
	if fn := call.Call.StaticCallee(); fn != nil {
		callees = append(callees, fn)
	} else if n := f.p.Graph.Nodes[call.Parent()]; n != nil {
		for _, e := range n.Out {
			if e.Site == ssa.CallInstruction(call) && e.Callee != nil && e.Callee.Func != nil {
				callees = append(callees, e.Callee.Func)
			}
		}
	}
	followed := 0
	for _, fn := range callees {
		if !f.p.inModule(fn) || fn.Blocks == nil {
			continue
		}
		followed++
		in := f.frame(fn, &call.Call, ctx)
		for _, b := range fn.Blocks {
			if len(b.Instrs) == 0 {
				continue
			}
			if r, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return); ok && i < len(r.Results) {
				f.trace(from, r.Results[i], stored, in, seen)
			}
		}
	}
	if followed == 0 {
		f.unresolved(from, call)
	}
}

// frame is the interned frame of site calling fn inside next. A call of a
// function whose results the chain is already in (recursion), or one beyond
// maxCallbackDepth frames, gets no frame: its parameters are every call site's
// argument. That keeps every path, at the cost of joining callers, and bounds
// the number of chains, so the trace stays small; an unbounded chain grows
// with every distinct call path through the program.
func (f *flow) frame(fn *ssa.Function, site *ssa.CallCommon, next *frame) *frame {
	n := 1
	if next != nil {
		n = next.n + 1
	}
	if n > maxCallbackDepth || next.onChain(fn) {
		return nil
	}
	k := frame{fn: fn, site: site, next: next, n: n}
	if in, ok := f.frames[k]; ok {
		return in
	}
	in := &k
	f.frames[k] = in
	return in
}

// argAt is the argument site passes for parameter i of its callee; nil for the
// receiver of an interface method call, whose concrete value VTA resolves.
func argAt(site *ssa.CallCommon, i int) ssa.Value {
	if site.IsInvoke() {
		i--
	}
	if i < 0 || i >= len(site.Args) {
		return nil
	}
	return site.Args[i]
}

// enclosedBy reports whether fn is outer or a closure nested in it: a value of
// outer's own call, which outer's caller then hands on (forwarding).
func enclosedBy(fn, outer *ssa.Function) bool {
	for ; fn != nil; fn = fn.Parent() {
		if fn == outer {
			return true
		}
	}
	return false
}

// local reports whether addr is a local variable or a field or element of one,
// whose stores belong to the same call of its function as its loads.
func local(addr ssa.Value) bool {
	switch a := addr.(type) {
	case *ssa.Alloc:
		return true
	case *ssa.FieldAddr:
		return local(a.X)
	case *ssa.IndexAddr:
		return local(a.X)
	}
	return false
}

// bindings are the values the closures of fv's function bind to fv.
func (f *flow) bindings(fv *ssa.FreeVar) ([]ssa.Value, bool) {
	fn := fv.Parent()
	i := slices.Index(fn.FreeVars, fv)
	mcs := f.closures[fn]
	if i < 0 || len(mcs) == 0 {
		return nil, false
	}
	var out []ssa.Value
	for _, mc := range mcs {
		out = append(out, mc.Bindings[i])
	}
	return out, true
}

// loads are the values a load of addr can read; false when they are not all
// known.
func (f *flow) loads(addr ssa.Value) ([]ssa.Value, bool) {
	switch a := addr.(type) {
	case *ssa.Alloc:
		return stores(a), true
	case *ssa.Global:
		if f.escaped[a] {
			return nil, false
		}
		return f.globals[a], true
	case *ssa.FreeVar:
		bound, ok := f.bindings(a)
		if !ok {
			return nil, false
		}
		var out []ssa.Value
		for _, b := range bound {
			vals, ok := f.loads(b)
			if !ok {
				return nil, false
			}
			out = append(out, vals...)
		}
		return out, true
	case *ssa.FieldAddr:
		if vals, ok := f.fieldsOf(a.X, a.Field, 0); ok {
			return vals, true
		}
		vals := f.fields[fieldKeyOf(a.X.Type(), a.Field)]
		return vals, len(vals) > 0
	}
	return nil, false
}

// fieldValue are the values field x of a struct value can hold: the field's
// own stores when the struct is loaded from a local or a package variable,
// else every store of that field of that struct type.
func (f *flow) fieldValue(x *ssa.Field) ([]ssa.Value, bool) {
	if load, ok := x.X.(*ssa.UnOp); ok && load.Op == token.MUL {
		if vals, ok := f.fieldsOf(load.X, x.Field, 0); ok {
			return vals, true
		}
	}
	vals := f.fields[fieldKeyOf(types.NewPointer(x.X.Type()), x.Field)]
	return vals, len(vals) > 0
}

// fieldsOf are the values stored to field of the struct at base, a local or a
// package variable whose address is only stored to and loaded from: the stores
// to that field, and the field of each struct value stored whole (a composite
// literal built in a local). False when they are not all known.
func (f *flow) fieldsOf(base ssa.Value, field, depth int) ([]ssa.Value, bool) {
	var out, whole []ssa.Value
	switch b := base.(type) {
	case *ssa.Alloc:
		for _, r := range *b.Referrers() {
			switch r := r.(type) {
			case *ssa.FieldAddr:
				if escapes(r) {
					return nil, false
				}
				if r.Field == field {
					out = append(out, storedTo(r)...)
				}
			case *ssa.Store:
				if r.Addr != base || r.Val == base {
					return nil, false
				}
				whole = append(whole, r.Val)
			case *ssa.UnOp:
				if r.Op != token.MUL {
					return nil, false
				}
			case *ssa.DebugRef:
			default:
				return nil, false
			}
		}
	case *ssa.Global:
		if f.escaped[b] {
			return nil, false
		}
		out = append(out, f.globalFields[globalField{b, field}]...)
		whole = f.globals[b]
	default:
		return nil, false
	}
	for _, w := range whole {
		load, ok := w.(*ssa.UnOp)
		if !ok || load.Op != token.MUL || depth >= maxCallbackDepth {
			return nil, false
		}
		vals, ok := f.fieldsOf(load.X, field, depth+1)
		if !ok {
			return nil, false
		}
		out = append(out, vals...)
	}
	return out, true
}

// mapValues are the values put in the map m: the updates of each map m is
// made as, through loads of locals and package variables. False when m comes
// from elsewhere.
func (f *flow) mapValues(m ssa.Value, depth int) ([]ssa.Value, bool) {
	switch x := m.(type) {
	case *ssa.MakeMap:
		var out []ssa.Value
		for _, r := range *x.Referrers() {
			switch r := r.(type) {
			case *ssa.MapUpdate:
				out = append(out, r.Value)
			case *ssa.Store:
				if r.Val != ssa.Value(x) {
					return nil, false
				}
			case *ssa.Lookup, *ssa.Range, *ssa.DebugRef:
			default:
				return nil, false
			}
		}
		return out, true
	case *ssa.UnOp:
		if x.Op != token.MUL || depth >= maxCallbackDepth {
			return nil, false
		}
		maps, ok := f.loads(x.X)
		if !ok {
			return nil, false
		}
		var out []ssa.Value
		for _, mm := range maps {
			vals, ok := f.mapValues(mm, depth+1)
			if !ok {
				return nil, false
			}
			out = append(out, vals...)
		}
		return out, true
	}
	return nil, false
}

// elems are the values stored to the elements of a local array (the backing
// array of a variadic call's slice); false when its address goes elsewhere.
func elems(arr ssa.Value) ([]ssa.Value, bool) {
	a, ok := arr.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	var out []ssa.Value
	for _, r := range *a.Referrers() {
		switch r := r.(type) {
		case *ssa.IndexAddr:
			if escapes(r) {
				return nil, false
			}
			out = append(out, storedTo(r)...)
		case *ssa.Slice, *ssa.DebugRef:
		default:
			return nil, false
		}
	}
	return out, true
}

// unresolved adds, for a value the trace cannot follow, an edge to each method
// a library calls of the value's own module type. A function or interface
// value adds none (flow); neither do the types the value's fields or elements
// hold, which a library reaches only through values the trace follows.
func (f *flow) unresolved(from *ssa.Function, v ssa.Value) {
	f.methods(from, v.Type())
}

// methods adds an edge to each method of t's named type that a library calls.
func (f *flow) methods(from *ssa.Function, t types.Type) {
	if tn := typeName(t); tn != nil {
		for _, g := range f.libByRecv[tn] {
			f.emit(from, g)
		}
	}
}

// typeName is the generic origin of t's named type, through one pointer.
func typeName(t types.Type) *types.TypeName {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		return n.Origin().Obj()
	}
	return nil
}

// fieldKeyOf keys field of the struct ptr points to by its type.
func fieldKeyOf(ptr types.Type, field int) fieldKey {
	return fieldKey{types.TypeString(deref(ptr), nil), field}
}
