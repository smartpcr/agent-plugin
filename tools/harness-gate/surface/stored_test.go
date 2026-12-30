package surface

import (
	"flag"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

var update = flag.Bool("update", false, "rewrite testdata/stored/edges.golden from the direct trace")

// maxStoredVisits bounds the values the trace visits on testdata/stored: one or
// two for each of its 30 call sites, each stored value that leads to others
// once, and a function or constant once for each value that leads to it.
const maxStoredVisits = 100

// TestStoredValuesAreTracedOnce holds the trace to the edges of the direct
// trace it replaced, which followed a stored value anew for every call site,
// and to a number of visits that does not grow with call sites times stored
// values.
func TestStoredValuesAreTracedOnce(t *testing.T) {
	p := loadFixture(t, "stored")
	want, direct := directCalls(p)
	golden := filepath.Join("testdata", "stored", "edges.golden")
	if *update {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI")
		}
		if err := os.WriteFile(golden, []byte(edgeLines(want)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.ReplaceAll(string(data), "\r\n", "\n")
	if got := edgeLines(want); got != lines {
		t.Errorf("edges of the direct trace differ from %s:\n%s", golden, got)
	}
	calls, f := p.calls((*flow).callbacks)
	if got := edgeLines(calls); got != lines {
		t.Errorf("edges differ from %s:\n%s", golden, got)
	}
	// second is stored only to ring.b: ring.a holds it through the cycle.
	if cycle := "example.com/stored.useA1 -> example.com/stored.second\n"; !strings.Contains(lines, cycle) {
		t.Errorf("%s has no edge through the cycle: %s", golden, cycle)
	}
	t.Logf("visits: %d, direct trace %d", f.visits, direct)
	if f.visits > maxStoredVisits {
		t.Errorf("the trace visits %d values, want at most %d", f.visits, maxStoredVisits)
	}
	if direct <= maxStoredVisits {
		t.Errorf("the direct trace visits %d values: the bound %d does not tell it from the trace", direct, maxStoredVisits)
	}
}

// TestTraceEqualsDirectTrace compares both traces on the fixture that has every
// shape of call.
func TestTraceEqualsDirectTrace(t *testing.T) {
	p := loadFixture(t, "calls")
	want, _ := directCalls(p)
	if got := p.Calls(); !slices.Equal(got, want) {
		t.Errorf("edges = %s\nwant %s", edgeLines(got), edgeLines(want))
	}
}

func edgeLines(calls []Call) string {
	lines := make([]string, len(calls))
	for i, c := range calls {
		lines[i] = c.From + " -> " + c.To + "\n"
	}
	slices.Sort(lines)
	return strings.Join(lines, "")
}

// directCalls is Program.Calls by the direct trace, with the number of values
// it visits.
func directCalls(p *Program) ([]Call, int) {
	visits := 0
	calls, _ := p.calls(func(f *flow, from *ssa.Function, v ssa.Value, seen map[callback]bool) {
		d := &directTrace{flow: f, seen: seen}
		d.trace(from, v, false, nil)
		visits += d.visits
	})
	return calls, visits
}

// directTrace is the trace as it was before stored values had nodes
// (stored.go): the reference, kept as it was apart from the visit count. It
// changes only when the rules of flow.step do.
type directTrace struct {
	*flow
	seen   map[callback]bool
	visits int
}

func (f *directTrace) trace(from *ssa.Function, v ssa.Value, stored bool, ctx *frame) {
	key := callback{from, v, stored, ctx}
	if v == nil || f.seen[key] {
		return
	}
	f.seen[key] = true
	f.visits++
	follow := func(vals []ssa.Value, ok, st bool) {
		if !ok {
			f.unresolved(from, v)
			return
		}
		for _, val := range vals {
			f.trace(from, val, st, ctx)
		}
	}
	switch x := v.(type) {
	case *ssa.ChangeType:
		f.trace(from, x.X, stored, ctx)
	case *ssa.MakeInterface:
		if _, ok := x.X.Type().Underlying().(*types.Signature); ok {
			f.trace(from, x.X, stored, ctx)
			return
		}
		f.unresolved(from, x.X)
	case *ssa.MakeClosure:
		f.trace(from, x.Fn, stored, ctx)
	case *ssa.Function:
		if f.p.inModule(x) {
			f.add(from, x)
		}
	case *ssa.Const:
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
		f.results(from, x, 0, stored, ctx)
	case *ssa.Extract:
		call, ok := x.Tuple.(*ssa.Call)
		if !ok {
			f.unresolved(from, v)
			return
		}
		f.results(from, call, x.Index, stored, ctx)
	case *ssa.Parameter:
		fn := x.Parent()
		i := slices.Index(fn.Params, x)
		if i >= 0 && ctx != nil && ctx.fn == fn {
			if a := argAt(ctx.site, i); a != nil {
				f.trace(from, a, stored, ctx.next)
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
				f.trace(owner, a, stored, nil)
			}
		}
		if followed == 0 {
			f.unresolved(from, v)
		}
	default:
		f.unresolved(from, v)
	}
}

func (f *directTrace) results(from *ssa.Function, call *ssa.Call, i int, stored bool, ctx *frame) {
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
				f.trace(from, r.Results[i], stored, in)
			}
		}
	}
	if followed == 0 {
		f.unresolved(from, call)
	}
}
