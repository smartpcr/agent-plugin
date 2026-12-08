package loader

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	. "github.com/smartpcr/agent-plugin/src/go/internal/testkit"
)

func svcEntry(config string) EntryOptions {
	return EntryOptions{ID: "svc", Name: "Values", Config: json.RawMessage(config)}
}

func onlyEntry(t *testing.T, merged []EntryOptions) EntryOptions {
	t.Helper()
	Equal(t, 1, len(merged), "merged entries")
	return merged[0]
}

func sameConflicts(t *testing.T, got []conflict, want ...conflict) {
	t.Helper()
	True(t, slices.Equal(want, got), fmt.Sprintf("conflicts: want %v, got %v", want, got))
}

// Scenario: Edits to different fields both survive
func TestMergeKeepsEditsToDifferentFieldsOfOneEntry(t *testing.T) {
	base := []EntryOptions{svcEntry(`{"a":1,"b":1}`)}

	merged, conflicts := merge(base, []EntryOptions{svcEntry(`{"a":2,"b":1}`)}, []EntryOptions{svcEntry(`{"a":1,"b":3}`)})
	Equal(t, `{"a":2,"b":3}`, string(onlyEntry(t, merged).Config))
	Equal(t, 0, len(conflicts), "edits to different keys conflicted")

	merged, conflicts = merge(base, []EntryOptions{svcEntry(`{"a":2,"b":1}`)}, []EntryOptions{svcEntry(`{"a":5,"b":1}`)})
	Equal(t, `{"a":5,"b":1}`, string(onlyEntry(t, merged).Config), "the file's value did not win")
	sameConflicts(t, conflicts, conflict{ID: "svc", Field: "config.a"})
}

func TestMergeComparesEntryFieldsOneByOne(t *testing.T) {
	base := []EntryOptions{svcEntry(`{"a":1}`)}
	ours := svcEntry(`{"a":1}`)
	ours.Disabled = true
	ours.Inject = []string{"logger"}
	theirs := svcEntry(`{"a":4}`)
	theirs.Name = "Other"

	merged, conflicts := merge(base, []EntryOptions{ours}, []EntryOptions{theirs})
	got := onlyEntry(t, merged)
	Equal(t, "Other", got.Name)
	Equal(t, `{"a":4}`, string(got.Config))
	True(t, got.Disabled, "the runtime's disabled was lost")
	True(t, slices.Equal([]string{"logger"}, got.Inject), "the runtime's inject was lost")
	Equal(t, 0, len(conflicts), "edits to different fields conflicted")

	// both change the name and a key the other side removed: the file wins each
	ours.Name, ours.Config = "Mine", json.RawMessage(`{"a":2}`)
	theirs.Config = json.RawMessage(`{}`)
	merged, conflicts = merge(base, []EntryOptions{ours}, []EntryOptions{theirs})
	got = onlyEntry(t, merged)
	Equal(t, "Other", got.Name)
	Equal(t, `{}`, string(got.Config))
	True(t, got.Disabled, "the runtime's disabled was lost")
	sameConflicts(t, conflicts, conflict{ID: "svc", Field: "name"}, conflict{ID: "svc", Field: "config.a"})
}

func TestMergeKeepsANonObjectConfigWhole(t *testing.T) {
	base := []EntryOptions{svcEntry(`[1]`)}
	merged, conflicts := merge(base, []EntryOptions{svcEntry(`[2]`)}, []EntryOptions{svcEntry(`[3]`)})
	Equal(t, `[3]`, string(onlyEntry(t, merged).Config))
	sameConflicts(t, conflicts, conflict{ID: "svc", Field: "config"})
}

func TestMergeFollowsTheFileWhenOneSideRemovedAnEditedEntry(t *testing.T) {
	base := []EntryOptions{svcEntry(`{"a":1}`)}
	merged, conflicts := merge(base, []EntryOptions{svcEntry(`{"a":2}`)}, nil)
	Equal(t, 0, len(merged), "an entry the file removed came back")
	sameConflicts(t, conflicts, conflict{ID: "svc"})
	Equal(t, `entry "svc" was changed both in "f" and at runtime; the file wins`, conflicts[0].describe(`"f"`))
	Equal(t, `field "name" of entry "svc" was changed both in "f" and at runtime; the file wins`,
		conflict{ID: "svc", Field: "name"}.describe(`"f"`))
}
