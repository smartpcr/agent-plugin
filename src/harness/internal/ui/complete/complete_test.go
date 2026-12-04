package complete_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/complete"
)

// fake is a source over a fixed catalogue, ranked by complete.Rank on its key.
type fake struct {
	trigger rune
	group   string
	kind    complete.Kind
	items   []string
	err     error
	block   bool // ignores its context and never answers in time
}

func (f fake) Trigger() rune { return f.trigger }
func (f fake) Group() string { return f.group }
func (f fake) Candidates(ctx context.Context, q complete.Query) ([]complete.Candidate, error) {
	if f.block {
		time.Sleep(time.Second)
	}
	if f.err != nil {
		return nil, f.err
	}
	var all []complete.Candidate
	for _, it := range f.items {
		all = append(all, complete.Candidate{Kind: f.kind, Token: string(f.trigger) + it, Label: it})
	}
	return complete.Rank(all, q.Text, func(c complete.Candidate) string { return c.Label }), nil
}

func registry(t *testing.T, cfg complete.Config, srcs ...complete.Source) (*complete.Registry, *cordis.Fiber) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	reg := complete.New(cfg)
	f, err := root.Apply("sources", func(ctx *cordis.Context) error {
		for _, s := range srcs {
			if err := reg.Register(ctx, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	return reg, f
}

// rows renders a menu as "Group: token" lines in display order.
func rows(m complete.Menu) []string {
	var out []string
	for _, g := range m.Groups {
		if g.Failed {
			out = append(out, g.Name+": (failed)")
		}
		for _, c := range g.Candidates {
			out = append(out, g.Name+": "+c.Token)
		}
	}
	return out
}

// Given a fake catalogue of commands, files and sessions, completing "/com" and
// "@src/ma" yields the expected candidates in order: groups in the trigger's
// fixed order whatever the registration order, prefix matches before boundary
// matches before other substrings, non-matching groups left out (TC-29 gate
// half).
//
//dsh:test DH-T-UICHAT-9
func TestCompletionCandidates(t *testing.T) {
	reg, _ := registry(t, complete.Config{},
		fake{trigger: '@', group: complete.GroupSessions, kind: complete.KindSession,
			items: []string{"Docs pass", "Migrate src/main"}},
		fake{trigger: '/', group: complete.GroupCommands, kind: complete.KindCommand,
			items: []string{"help", "recompile", "compact", "git:combine", "commit", "model"}},
		fake{trigger: '@', group: complete.GroupSubagents, kind: complete.KindSubagent, items: []string{"explorer"}},
		fake{trigger: '@', group: complete.GroupFiles, kind: complete.KindFile,
			items: []string{"src/map.go", "README.md", "docs/src/main.md", "src/cmd/main.go", "src/main.go", "src/manifest.json", "src/util/math.go"}},
		fake{trigger: '/', group: complete.GroupAdd, kind: complete.KindCommand, items: []string{"upload", "compare"}},
	)
	for _, tc := range []struct {
		trigger rune
		text    string
		want    []string
	}{
		{'/', "com", []string{"Add: /compare", "Commands: /commit", "Commands: /compact", "Commands: /git:combine", "Commands: /recompile"}},
		{'@', "src/ma", []string{"Files: @src/main.go", "Files: @src/manifest.json", "Files: @src/map.go", "Files: @docs/src/main.md",
			"Sessions: @Migrate src/main"}},
	} {
		m, err := reg.Menu(context.Background(), tc.trigger, complete.Query{Text: tc.text})
		if err != nil {
			t.Fatal(err)
		}
		if got := rows(m); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%c%s:\n got %q\nwant %q", tc.trigger, tc.text, got, tc.want)
		}
	}
}

// A source that fails, and one that ignores its deadline, each become a named,
// empty, failed group in its place; the other groups are unaffected, and the
// menu answers within about one deadline.
//
//dsh:test DH-T-UICHAT-9
func TestFailedSourceIsANamedEmptyGroup(t *testing.T) {
	reg, _ := registry(t, complete.Config{Timeout: 100 * time.Millisecond},
		fake{trigger: '@', group: complete.GroupSessions, block: true, items: []string{"main"}},
		fake{trigger: '@', group: complete.GroupFiles, kind: complete.KindFile, items: []string{"main.go"}},
		fake{trigger: '@', group: complete.GroupSubagents, err: errors.New("down")},
	)
	start := time.Now()
	m, err := reg.Menu(context.Background(), '@', complete.Query{Text: "ma"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Files: @main.go", "Subagents: (failed)", "Sessions: (failed)"}
	if got := rows(m); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("menu waited %v for a source past its deadline", d)
	}
}

// Every group is cut to MaxRows, or to the query's smaller Limit.
func TestRowLimit(t *testing.T) {
	var items []string
	for i := range 30 {
		items = append(items, fmt.Sprintf("f%02d", i))
	}
	reg, _ := registry(t, complete.Config{MaxRows: 20},
		fake{trigger: '@', group: complete.GroupFiles, kind: complete.KindFile, items: items})
	for limit, want := range map[int]int{0: 20, 5: 5, 50: 20} {
		m, err := reg.Menu(context.Background(), '@', complete.Query{Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(m.Candidates()); n != want || m.Candidates()[0].Label != "f00" {
			t.Errorf("limit %d: %d rows, want %d", limit, n, want)
		}
	}
}

// Unloading the owner removes its sources; an unknown trigger and an invalid
// source are refused.
func TestRegisterFollowsTheOwner(t *testing.T) {
	reg, f := registry(t, complete.Config{},
		fake{trigger: '/', group: complete.GroupCommands, kind: complete.KindCommand, items: []string{"commit"}})
	if m, _ := reg.Menu(context.Background(), '/', complete.Query{}); len(m.Candidates()) != 1 {
		t.Fatalf("registered source missing: %+v", m)
	}
	f.Dispose()
	if m, _ := reg.Menu(context.Background(), '/', complete.Query{}); len(m.Groups) != 0 {
		t.Errorf("source outlived its owner: %+v", m)
	}
	if _, err := reg.Menu(context.Background(), '#', complete.Query{}); !errors.Is(err, complete.ErrInvalid) {
		t.Errorf("unknown trigger: %v", err)
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	if err := reg.Register(root, fake{trigger: '#', group: "x"}); !errors.Is(err, complete.ErrInvalid) {
		t.Errorf("source on an unknown trigger: %v", err)
	}
}
