// Package bench is the web product's speed gate (DH-ADR-WEBAPP-7): the budgets
// are constants compiled into this package, the workload is synthetic and
// byte-identical on every run, and a budget is judged on the median of fresh
// samples. Nothing here reads the environment, so no variable can loosen a
// budget; a test proves it (test/bench/web TestBudgetEnvironmentCannotLoosen).
//
// The budget tests are test/bench/web's and the browser half is
// internal/testkit/web's speed lane; both import this package, which holds the
// shared workload, budgets and judgement as test support under internal/
// (design.md §4.2: every implementation package is under internal/).
package bench

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The workload is upstream's long-session benchmark.
const (
	Turns       = 240
	ToolResults = 40
	Fences      = 20
	Deltas      = 120
	DeltaEvery  = 16 * time.Millisecond
	// Samples is how many fresh runs each budget is judged on.
	Samples = 3
	// LongTurns is DH-E-UICONV-7's long session, of the same shape as the
	// 240-turn one, and ReasoningChunks its reasoning stream's chunks.
	LongTurns       = 5000
	ReasoningChunks = 100_000
)

// Counts is how many tool results and code fences the session of turns turns
// holds: every sixth turn, and every twelfth from the second.
func Counts(turns int) (results, fences int) { return turns / 6, (turns + 10) / 12 }

// Budget is one endpoint's ceiling: a median above Ceiling+Above fails. Above
// is the time the paced workload itself takes, which no implementation saves.
type Budget struct {
	Name    string
	Ceiling time.Duration
	Above   time.Duration
}

// Limit is the most the judged median may be.
func (b Budget) Limit() time.Duration { return b.Ceiling + b.Above }

// budgets are the starting ceilings; a first measurement may lower one, and
// raising one above upstream's needs a recorded reason.
var budgets = [...]Budget{
	{Name: "open-session", Ceiling: 1125 * time.Millisecond},
	{Name: "load-earlier-page", Ceiling: 875 * time.Millisecond},
	{Name: "first-trajectory-view", Ceiling: 650 * time.Millisecond},
	{Name: "enter-to-first-reply", Ceiling: 2750 * time.Millisecond},
	{Name: "whole-reply", Ceiling: 2500 * time.Millisecond, Above: 1984 * time.Millisecond},
	{Name: "typing-while-streaming", Ceiling: 1250 * time.Millisecond},
	{Name: "longest-stall", Ceiling: 250 * time.Millisecond},
	{Name: "resume-baseline", Ceiling: 125 * time.Millisecond},
	// launch-to-url has no upstream ceiling: it is set from the first
	// measurement (fresh homes after one untimed launch, medians 0.44-0.95s on
	// a shared development machine), with headroom for a loaded runner.
	{Name: "launch-to-url", Ceiling: 3 * time.Second},
}

// Budgets returns a copy of the compiled budgets.
func Budgets() []Budget { return slices.Clone(budgets[:]) }

// Find returns the compiled budget named name.
func Find(name string) (Budget, bool) {
	for _, b := range budgets {
		if b.Name == name {
			return b, true
		}
	}
	return Budget{}, false
}

// Cap is a size ceiling: a size above Max bytes fails. A size is the same on
// every run, so one measurement is judged.
type Cap struct {
	Name string
	Max  int64
}

// Over reports whether n bytes break c; a cap left at zero is broken by any
// size, so a gate cannot pass by being unset.
func (c Cap) Over(n int64) bool { return c.Max <= 0 || n > c.Max }

// caps have no upstream ceiling; each is set from its first measurement with
// headroom, and raising one needs a recorded reason (DH-ADR-WEBAPP-7).
var caps = [...]Cap{
	// Every file the UI packages embed (internal/ui/...): measured 946,073.
	{Name: "embedded-ui-bytes", Max: 1_152 << 10},
	// The project's own scripts among them, no vendored library or htmx:
	// measured 107,353.
	{Name: "first-party-script-bytes", Max: 128 << 10},
	// The live baseline of the 100,000-delta message: its 688,890 bytes of
	// text and 160 of markup measured.
	{Name: "resume-baseline-bytes", Max: 768 << 10},
}

// Caps returns a copy of the compiled caps.
func Caps() []Cap { return slices.Clone(caps[:]) }

// FindCap returns the compiled cap named name.
func FindCap(name string) (Cap, bool) {
	for _, c := range caps {
		if c.Name == name {
			return c, true
		}
	}
	return Cap{}, false
}

// Turn is one entry of the synthetic session.
type Turn struct {
	N    int    `json:"n"`
	Role string `json:"role"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// Session is the synthetic 240-turn session as JSON lines: every sixth turn is
// a tool result, every twelfth (from the second) is an assistant answer with a
// code fence, and the rest alternate user and assistant. It holds no user data
// and no randomness, so its bytes are the same on every run.
func Session() []byte { return SessionOf(Turns) }

// SessionOf is Session with turns turns.
func SessionOf(turns int) []byte {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	for n := 1; n <= turns; n++ {
		t := Turn{N: n, Role: "user", Kind: "text", Text: fmt.Sprintf("Question %d about the synthetic workspace.", n)}
		switch {
		case n%6 == 0:
			t.Role, t.Kind = "tool", "tool-result"
			t.Text = fmt.Sprintf("read_file src/pkg%02d/file.go: %s", n/6, strings.Repeat("line of output\n", 12))
		case n%12 == 2:
			t.Role, t.Kind = "assistant", "fence"
			t.Text = fmt.Sprintf("Here is change %d:\n```go\nfunc f%d() int { return %d }\n```\n", n, n, n)
		case n%2 == 0:
			t.Role = "assistant"
			t.Text = fmt.Sprintf("Answer %d: %s", n, strings.Repeat("a measured sentence. ", 8))
		}
		_ = enc.Encode(t) // a Turn always encodes
	}
	return []byte(b.String())
}

// Reply is the streamed reply: Deltas pieces, paced DeltaEvery apart.
func Reply() []string {
	out := make([]string, Deltas)
	for i := range out {
		out[i] = fmt.Sprintf("delta %03d of the paced reply. ", i+1)
	}
	return out
}

// Digest is the hex SHA-256 of the session and the reply, so a report names
// the exact workload it measured.
func Digest() string {
	h := sha256.New()
	h.Write(Session())
	h.Write([]byte(strings.Join(Reply(), "")))
	return hex.EncodeToString(h.Sum(nil))
}

// Report is one budget's judgement: the raw samples in run order and the
// median judged against the limit.
type Report struct {
	Budget   string          `json:"budget"`
	Limit    time.Duration   `json:"limitNs"`
	Samples  []time.Duration `json:"samplesNs"`
	Median   time.Duration   `json:"medianNs"`
	Pass     bool            `json:"pass"`
	Workload string          `json:"workload"`
}

// ErrSamples is returned when a budget is judged on other than Samples runs.
var ErrSamples = errors.New("bench: a budget is judged on exactly 3 fresh samples")

// Judge judges b on samples. A budget whose limit is zero fails every
// measurement, so a gate cannot pass by being unset.
func Judge(b Budget, samples []time.Duration) (Report, error) {
	if len(samples) != Samples {
		return Report{}, ErrSamples
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	r := Report{Budget: b.Name, Limit: b.Limit(), Samples: slices.Clone(samples), Median: sorted[Samples/2], Workload: Digest()}
	r.Pass = b.Limit() > 0 && r.Median <= b.Limit()
	return r, nil
}

// String is the report line a run prints: every raw sample, then the median.
func (r Report) String() string {
	parts := make([]string, len(r.Samples))
	for i, s := range r.Samples {
		parts[i] = s.String()
	}
	verdict := "FAIL"
	if r.Pass {
		verdict = "ok"
	}
	return fmt.Sprintf("%s %s samples=[%s] median=%s limit=%s workload=%.12s", verdict, r.Budget, strings.Join(parts, " "), r.Median, r.Limit, r.Workload)
}
