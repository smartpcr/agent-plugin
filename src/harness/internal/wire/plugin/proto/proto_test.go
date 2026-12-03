package proto

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// The method table and the bindings name the same methods, and a notification is
// exactly a method without a result.
func TestEveryMethodHasItsTypes(t *testing.T) {
	if len(Bindings) != len(plugin.Methods) {
		t.Fatalf("%d bindings for %d methods", len(Bindings), len(plugin.Methods))
	}
	for _, m := range plugin.Methods {
		b, ok := Bindings[m.Method]
		if !ok {
			t.Fatalf("%s has no binding", m.Method)
		}
		if m.Notification != (b.Result == nil) {
			t.Errorf("%s: notification %v but result %v", m.Method, m.Notification, b.Result)
		}
		if m.Needs != "" {
			if _, ok := plugin.LookupCapability(m.Needs); !ok {
				t.Errorf("%s needs %q, which is not in the capability table", m.Method, m.Needs)
			}
		}
	}
	if _, err := Schema(); err != nil {
		t.Fatal(err)
	}
}

func TestChooseTakesTheNewestCommonVersion(t *testing.T) {
	for _, c := range []struct {
		offered, supported []int
		want               int
		ok                 bool
	}{
		{[]int{1}, []int{1}, 1, true},
		{[]int{1, 2, 3}, []int{3, 1}, 3, true},
		{[]int{2}, []int{1}, 0, false},
		{nil, []int{1}, 0, false},
	} {
		if got, ok := Choose(c.offered, c.supported); got != c.want || ok != c.ok {
			t.Errorf("Choose(%v, %v) = %d, %v", c.offered, c.supported, got, ok)
		}
	}
}
