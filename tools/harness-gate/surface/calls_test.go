package surface

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const fixture = "example.com/calls"

func loadFixture(t *testing.T, dir string) *Program {
	t.Helper()
	abs, err := filepath.Abs(filepath.Join("testdata", dir))
	if err != nil {
		t.Fatal(err)
	}
	p, err := Load(context.Background(), abs, append(os.Environ(), "GOWORK=off"), "")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func path(calls []Call, from, to string) []string {
	next := map[string][]string{}
	for _, c := range calls {
		next[c.From] = append(next[c.From], c.To)
	}
	prev := map[string]string{from: ""}
	for queue := []string{from}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		if at == to {
			var p []string
			for ; at != ""; at = prev[at] {
				p = append(p, at)
			}
			slices.Reverse(p)
			return p
		}
		for _, n := range next[at] {
			if _, ok := prev[n]; !ok {
				prev[n] = at
				queue = append(queue, n)
			}
		}
	}
	return nil
}

func TestCallsResolveEveryCallShape(t *testing.T) {
	p := loadFixture(t, "calls")
	if p.Module != fixture {
		t.Fatalf("Module = %q, want %q", p.Module, fixture)
	}
	calls := p.Calls()
	apply := fixture + ".Service.Apply"
	for root, want := range map[string][]string{
		"Root1":  {fixture + ".Root1", fixture + ".viaInterface", apply},
		"Root2":  {fixture + ".Root2", fixture + ".run", apply},
		"Root3":  {fixture + ".Root3", fixture + ".do", fixture + ".Root3$1", apply},
		"Root4":  {fixture + ".Root4", fixture + ".gen", apply},
		"Root5":  {fixture + ".Root5", fixture + ".applyAll", apply},
		"Root6":  {fixture + ".Root6", apply},
		"Root7":  {fixture + ".Root7", fixture + ".Root7$1", apply},
		"Root10": {fixture + ".Root10", fixture + ".applyAll", apply},
		"Root12": {fixture + ".Root12", fixture + ".applyAll", apply},
		"Root13": {fixture + ".Root13", fixture + ".applyAll", apply},
		"Root14": {fixture + ".Root14", fixture + ".applyAll", apply},
		"Root16": {fixture + ".Root16", fixture + ".applyAll", apply},
		"Root18": {fixture + ".Root18", fixture + ".applyAll", apply},
		"Root19": {fixture + ".Root19", fixture + ".applyAll", apply},
		"Root20": {fixture + ".Root20", fixture + ".stringer.String", apply},
		"Root21": {fixture + ".Root21", fixture + ".applyAll", apply},
		"Root23": {fixture + ".Root23", fixture + ".applyAll", apply},
		"Root24": {fixture + ".Root24", fixture + ".applyAll", apply},
		"Root26": {fixture + ".Root26", fixture + ".applyAll", apply},
		"Root27": {fixture + ".Root27", fixture + ".applyAll", apply},
		"Root29": {fixture + ".Root29", fixture + ".applyAll", apply},
		"Root30": {fixture + ".Root30", fixture + ".applyAll", apply},
		"Root32": {fixture + ".Root32", fixture + ".applyAll", apply},
		"Root34": {fixture + ".Root34", fixture + ".applyAll", apply},
	} {
		if got := path(calls, fixture+"."+root, apply); !slices.Equal(got, want) {
			t.Errorf("%s: path to Apply = %v, want %v", root, got, want)
		}
	}
	for _, root := range []string{"Lonely", "Root8", "Root9", "Root11", "Root15", "Root17", "Root22", "Root25", "Root28", "Root31", "Root33", "SeedPending"} {
		if got := path(calls, fixture+"."+root, apply); got != nil {
			t.Errorf("%s reaches Apply: %v", root, got)
		}
	}
	// P-17: a closure keeps its own node, named by its enclosing function plus
	// its $N suffix, init$N at package level; it is never merged into it.
	for _, c := range []Call{{fixture + ".Root8", fixture + ".Register$1"}, {fixture + ".Root9", fixture + ".init$1"}, {fixture + ".Register", apply}} {
		if !slices.Contains(calls, c) {
			t.Errorf("no edge %s -> %s", c.From, c.To)
		}
	}
	for _, c := range calls {
		if c.To == fixture+".Register" || c.To == fixture+".init" {
			t.Errorf("edge %s -> %s: a callback merged into its enclosing function", c.From, c.To)
		}
	}
	if slices.Contains(calls, Call{fixture + ".viaInterface", fixture + ".Other.Apply"}) {
		t.Error("viaInterface -> Other.Apply: VTA must keep only the types flowing to the interface")
	}
	// An import-initialisation edge is dropped; the initialiser's own body
	// stays, so a path still starts there but never at the importer.
	startup := fixture + "/startup"
	if slices.Contains(calls, Call{fixture + ".init", startup + ".init"}) {
		t.Errorf("edge %s.init -> %s.init: an import initialises once, for no caller", fixture, startup)
	}
	if got, want := path(calls, startup+".init", startup+".Store.Apply"), []string{startup + ".init", startup + ".seed", startup + ".Store.Apply"}; !slices.Equal(got, want) {
		t.Errorf("startup.init: path to Store.Apply = %v, want %v", got, want)
	}
	for _, c := range calls {
		if c.From == c.To {
			t.Errorf("self-edge %s", c.From)
		}
		for _, end := range []string{c.From, c.To} {
			if p := packageOf(end); p != fixture && p != startup {
				t.Errorf("edge %s -> %s leaves the module (%s)", c.From, c.To, p)
			}
		}
	}
}

func packageOf(sym string) string {
	slash := max(0, len(sym)-len(filepath.Base(sym)))
	for i := slash; i < len(sym); i++ {
		if sym[i] == '.' {
			return sym[:i]
		}
	}
	return sym
}
