package values_test

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory/values"
)

// Each bound evicts the oldest first, sessions do not share room, a value over its
// own bound is never kept, and a dropped session's values are not-live.
func TestBounds(t *testing.T) {
	s, err := values.New(values.Config{MaxResultsPerSession: 2, MaxValueBytes: 20, MaxBytesPerSession: 30})
	if err != nil {
		t.Fatal(err)
	}
	check := func(sid session.ID, seq event.Seq, want values.Availability, json string) {
		t.Helper()
		if v, got := s.Get(sid, seq); got != want || string(v) != json {
			t.Errorf("value %s/%d is %s %s, want %s %s", sid, seq, got, v, want, json)
		}
	}
	s.Put("a", 1, map[string]int{"n": 1})
	s.Put("a", 2, 2)
	s.Put("b", 1, "b")
	s.Put("a", 3, 3)
	check("a", 1, values.Evicted, "")
	check("a", 2, values.Live, "2")
	check("a", 3, values.Live, "3")
	check("b", 1, values.Live, `"b"`)

	s.Put("a", 4, strings.Repeat("x", 30))
	check("a", 4, values.TooLarge, "")
	check("a", 3, values.Live, "3")
	s.Put("b", 2, strings.Repeat("y", 15))
	s.Put("b", 3, strings.Repeat("z", 15)) // over the session's bytes with b/2
	check("b", 2, values.Evicted, "")
	check("b", 3, values.Live, `"`+strings.Repeat("z", 15)+`"`)

	s.Put("a", 5, nil)
	s.Put("a", 6, func() {})
	check("a", 5, values.NotLive, "")
	check("a", 6, values.NotLive, "")
	s.Drop("a")
	check("a", 3, values.NotLive, "")
	check("a", 1, values.NotLive, "")
	if _, err := values.New(values.Config{MaxValueBytes: -1}); err == nil {
		t.Error("a negative bound is accepted")
	}
}
