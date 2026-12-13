package surface

import (
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// maxAliases bounds the values aliasWritten follows from one array; past it
// every element counts as written.
const maxAliases = 512

// readOnlyStd are the standard packages whose functions only read a slice
// passed to them; in slices, only readOnlySlices.
var readOnlyStd = map[string]bool{
	"strings": true, "fmt": true, "errors": true, "log": true, "log/slog": true,
	"os/exec": true, "path": true, "path/filepath": true,
}

var readOnlySlices = map[string]bool{
	"Clone": true, "Contains": true, "ContainsFunc": true, "Equal": true, "Index": true, "IndexFunc": true,
}

// view is a value that may alias the array: a slice of it from element off,
// of length at least len and capacity cap (-1 when not known). A length that
// reaches the capacity is exact.
type view struct {
	v             ssa.Value
	off, len, cap int
}

func (w view) full() bool { return w.len >= 0 && w.len == w.cap }

// aliasWritten reports which of the n elements of the array alloc may be
// written other than by a store to an index of alloc itself: through a slice
// of it (argv[2] = x after argv := []string{...}), an append into its spare
// capacity, a callee, or an address that goes where the trace does not follow.
func (r *reader) aliasWritten(alloc *ssa.Alloc, n int) []bool {
	written := make([]bool, n)
	mark := func(from, to int) {
		if from < 0 {
			from = 0
		}
		if to < 0 || to > n {
			to = n
		}
		for i := from; i < to; i++ {
			written[i] = true
		}
	}
	all := func() { mark(0, n) }
	type key struct {
		v             ssa.Value
		off, len, cap int
	}
	seen := map[key]bool{}
	var work []view
	derive := func(w view) {
		if k := (key{w.v, w.off, w.len, w.cap}); !seen[k] {
			seen[k] = true
			work = append(work, w)
		}
	}
	// index marks the element a written index address of a view at off
	// names; direct reports an index of alloc itself, whose stores
	// arrayElemsAt reads.
	index := func(ia *ssa.IndexAddr, off int, direct bool) {
		if !escapes(ia) && (direct || len(storedTo(ia)) == 0) {
			return
		}
		if k, ok := ia.Index.(*ssa.Const); ok && k.Value != nil && off >= 0 {
			if i, ok := constant.Int64Val(constant.ToInt(k.Value)); ok {
				mark(off+int(i), off+int(i)+1)
				return
			}
		}
		all()
	}
	for _, ref := range *alloc.Referrers() {
		switch x := ref.(type) {
		case *ssa.IndexAddr:
			index(x, 0, true)
		case *ssa.Slice:
			derive(sliceView(view{alloc, 0, n, n}, x))
		case *ssa.Store:
			if x.Val == ssa.Value(alloc) {
				all()
			}
		case *ssa.UnOp:
			if x.Op != token.MUL {
				all()
			}
		case *ssa.DebugRef:
		default:
			all()
		}
	}
	for len(work) > 0 {
		if len(seen) > maxAliases {
			all()
			break
		}
		w := work[len(work)-1]
		work = work[:len(work)-1]
		refs := w.v.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			switch x := ref.(type) {
			case *ssa.IndexAddr:
				index(x, w.off, false)
			case *ssa.Slice:
				derive(sliceView(w, x))
			case *ssa.Phi, *ssa.ChangeType:
				derive(view{x.(ssa.Value), w.off, w.len, w.cap})
			case *ssa.BinOp, *ssa.DebugRef:
			case *ssa.Store:
				r.storeAlias(x, w, derive, all)
			case *ssa.MakeInterface:
				if !r.readOnlyInterface(x) {
					all()
				}
			case *ssa.Return:
				r.returnAlias(x, w, derive, all)
			case ssa.CallInstruction:
				r.callAlias(x, w, mark, derive, all)
			default:
				all()
			}
		}
	}
	return written
}

// sliceView is the view s[lo:hi:max] of w.
func sliceView(w view, s *ssa.Slice) view {
	lo, okLo := sliceBound(s.Low, 0)
	hi, okHi := sliceBound(s.High, w.len)
	mx, okMax := sliceBound(s.Max, w.cap)
	out := view{s, -1, -1, -1}
	if okLo && w.off >= 0 {
		out.off = w.off + lo
	}
	if okLo && okHi && hi >= 0 {
		out.len = hi - lo
	}
	if okLo && okMax && mx >= 0 {
		out.cap = mx - lo
	}
	return out
}

// storeAlias follows a view stored to a field, a package variable or a local
// to their loads; a store anywhere else, or to an address that goes elsewhere,
// may let the array be written unseen.
func (r *reader) storeAlias(st *ssa.Store, w view, derive func(view), all func()) {
	if st.Val != w.v {
		return
	}
	var reads []ssa.Value
	switch a := st.Addr.(type) {
	case *ssa.FieldAddr:
		k := keyOf(a)
		if r.escapedFields[k] {
			all()
			return
		}
		reads = r.fieldReads[k]
	case *ssa.Global:
		if r.escapedGlobals[a] {
			all()
			return
		}
		reads = r.globalReads[a]
	case *ssa.Alloc:
		if escapes(a) {
			all()
			return
		}
		for _, ref := range *a.Referrers() {
			if u, ok := ref.(*ssa.UnOp); ok && u.Op == token.MUL {
				reads = append(reads, u)
			}
		}
	default:
		all()
		return
	}
	for _, rd := range reads {
		// subprocess only reads a Spec's Argv: the contract the rules rest on.
		if in, ok := rd.(ssa.Instruction); ok && packagePath(in.Parent()) == r.subprocess {
			continue
		}
		derive(view{rd, w.off, w.len, w.cap})
	}
}

// returnAlias follows a returned view to the results of every call site.
func (r *reader) returnAlias(ret *ssa.Return, w view, derive func(view), all func()) {
	n := r.p.Graph.Nodes[ret.Parent()]
	if n == nil {
		all()
		return
	}
	for i, res := range ret.Results {
		if res != w.v {
			continue
		}
		for _, e := range n.In {
			if e.Site == nil {
				all()
				return
			}
			call := e.Site.Value()
			if call == nil {
				continue
			}
			if len(ret.Results) == 1 {
				derive(view{call, w.off, w.len, w.cap})
				continue
			}
			refs := call.Referrers()
			if refs == nil {
				continue
			}
			for _, ref := range *refs {
				if ex, ok := ref.(*ssa.Extract); ok && ex.Index == i {
					derive(view{ex, w.off, w.len, w.cap})
				}
			}
		}
	}
}

// callAlias follows a view passed to a call: builtins by what they do, a
// module function to its parameter; the subprocess package and readOnlyStd
// only read it; any other callee may write it.
func (r *reader) callAlias(call ssa.CallInstruction, w view, mark func(int, int), derive func(view), all func()) {
	c := call.Common()
	if c.Value == w.v || c.IsInvoke() {
		all()
		return
	}
	if b, ok := c.Value.(*ssa.Builtin); ok {
		switch b.Name() {
		case "len", "cap", "print", "println":
		case "append":
			if c.Args[0] != w.v {
				return
			}
			if !w.full() {
				if w.off >= 0 && w.len >= 0 {
					mark(w.off+w.len, -1)
				} else {
					mark(w.off, -1)
				}
			}
			// The result is the same slice, at least as long, when it is not
			// a new array.
			if v := call.Value(); v != nil {
				derive(view{v, w.off, w.len, w.cap})
			}
		case "copy":
			if c.Args[0] == w.v {
				mark(w.off, -1)
			}
		case "clear":
			mark(w.off, -1)
		default:
			all()
		}
		return
	}
	callee := c.StaticCallee()
	if callee == nil {
		all()
		return
	}
	pkg := packagePath(callee)
	switch {
	case pkg == r.subprocess:
		return
	case readOnlyStd[pkg] || pkg == "slices" && readOnlySlices[declaring(callee).Name()]:
		return
	case callee.Blocks == nil || !r.p.inModule(callee):
		all()
		return
	}
	for j, a := range c.Args {
		if a == w.v && j < len(callee.Params) {
			derive(view{callee.Params[j], w.off, w.len, w.cap})
		}
	}
}

// readOnlyInterface reports whether the interface mi only reaches readOnlyStd
// callees: directly, or as an element of the variadic slice of one (the
// fmt.Errorf("%v", argv) shape).
func (r *reader) readOnlyInterface(mi *ssa.MakeInterface) bool {
	readOnlyCall := func(ref ssa.Instruction) bool {
		call, ok := ref.(ssa.CallInstruction)
		if !ok || call.Common().IsInvoke() {
			return false
		}
		callee := call.Common().StaticCallee()
		return callee != nil && readOnlyStd[packagePath(callee)]
	}
	for _, ref := range *mi.Referrers() {
		if _, ok := ref.(*ssa.DebugRef); ok || readOnlyCall(ref) {
			continue
		}
		st, ok := ref.(*ssa.Store)
		if !ok || st.Val != ssa.Value(mi) {
			return false
		}
		ia, ok := st.Addr.(*ssa.IndexAddr)
		if !ok {
			return false
		}
		arr, ok := ia.X.(*ssa.Alloc)
		if !ok {
			return false
		}
		if _, ok := deref(arr.Type()).Underlying().(*types.Array); !ok {
			return false
		}
		for _, aref := range *arr.Referrers() {
			switch x := aref.(type) {
			case *ssa.IndexAddr:
				if escapes(x) {
					return false
				}
			case *ssa.Slice:
				for _, sref := range *x.Referrers() {
					if _, ok := sref.(*ssa.DebugRef); !ok && !readOnlyCall(sref) {
						return false
					}
				}
			case *ssa.DebugRef:
			default:
				return false
			}
		}
	}
	return true
}
