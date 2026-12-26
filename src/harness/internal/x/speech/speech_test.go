package speech_test

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
)

func TestReasonsAreDeclared(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range speech.Reasons {
		if !r.Valid() || r.Domain() != "speech" || seen[string(r)] {
			t.Errorf("reason %q is not a valid, unique speech reason", r)
		}
		seen[string(r)] = true
	}
}

// Every outcome code has its message in the speech namespace, in English and
// Chinese (area spec sec. 6.1; P-18 for speech/sharing-off).
func TestReasonsHaveMessages(t *testing.T) {
	for _, r := range speech.Reasons {
		if key := msg.Key(strings.Replace(string(r), "/", ".", 1)); !msg.Has(key) {
			t.Errorf("reason %q has no message %q in every language", r, key)
		}
	}
}

func TestInfoAndCatalog(t *testing.T) {
	i := speech.Info{ID: "local", Languages: []string{"auto", "en"}}
	if !i.Supports("en") || i.Supports("zh") {
		t.Fatal("Supports")
	}
	ready := speech.Entry{Info: i, Status: speech.Status{State: speech.StateReady}, Selected: true}
	down := ready
	down.Status.State = speech.StateUnavailable
	for name, tc := range map[string]struct {
		c    speech.Catalog
		want bool
	}{
		"selected and ready":       {speech.Catalog{Selected: "local", Providers: []speech.Entry{ready}}, true},
		"selected but unavailable": {speech.Catalog{Selected: "local", Providers: []speech.Entry{down}}, false},
		"none selected":            {speech.Catalog{Providers: []speech.Entry{{Info: i, Status: ready.Status}}}, false},
		"empty":                    {speech.Catalog{}, false},
	} {
		if got := tc.c.Usable(); got != tc.want {
			t.Errorf("%s: Usable = %v", name, got)
		}
	}
}
